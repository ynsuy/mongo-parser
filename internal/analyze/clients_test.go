package analyze

import (
	"encoding/json"
	"testing"
	"time"
)

// line is one log line of a node, on a connection.
func line(c *Connections, when time.Time, source, ctx string, id int, msg, attr string) {
	r := at(when, msg, attr)
	r.LogID = id
	r.Ctx = ctx
	r.Source = source
	c.Add(r)
}

// A slow operation belongs to the user and the client the server logged on that connection, not to
// whichever address was busy at the time.
func TestSlowOperationsAreAttributedByConnection(t *testing.T) {
	c := NewConnections(time.Hour)
	when := time.Date(2026, 9, 3, 10, 0, 0, 0, time.UTC)
	line(c, when, "n", "listener", idConnectionAccept, "Connection accepted", `{"remote":"10.0.0.7:51112","connectionCount":41}`)
	line(c, when, "n", "conn9", idClientMetadata, "client metadata",
		`{"remote":"10.0.0.7:51112","doc":{"driver":{"name":"mongo-go-driver","version":"1.12"},"application":{"name":"orders-api"}}}`)
	line(c, when, "n", "conn9", 5286306, "Successfully authenticated", `{"client":"10.0.0.7:51112","mechanism":"SCRAM-SHA-256","user":"orders","db":"admin"}`)
	line(c, when.Add(time.Minute), "n", "conn9", idSlowQuery, "Slow query", `{"ns":"shop.orders","durationMillis":2500}`)
	// Another connection, never introduced: its operation is counted apart, not guessed at.
	line(c, when.Add(2*time.Minute), "n", "conn4000", idSlowQuery, "Slow query", `{"ns":"shop.orders","durationMillis":900}`)

	loads, unattributed := c.Load()
	if len(loads) != 1 {
		t.Fatalf("want one client: %+v", loads)
	}
	got := loads[0]
	if got.User != "orders" || got.Database != "admin" || got.IP != "10.0.0.7" {
		t.Errorf("the connection said who this was: %+v", got)
	}
	if got.Count != 1 || got.Millis != 2500 || got.Apps["orders-api"] != 1 || got.Drivers["mongo-go-driver 1.12"] != 1 {
		t.Errorf("the operation did not carry the client's own description: %+v", got)
	}
	if unattributed.Count != 1 || unattributed.Millis != 900 {
		t.Errorf("an operation on a connection this log never introduced is not nobody's: %+v", unattributed)
	}
}

// Connection numbers come round again. Once a connection has ended, the next operation under that
// name belongs to whoever opened it, and to nobody until they say who they are.
func TestAConnectionNumberIsNotReusedAcrossClients(t *testing.T) {
	c := NewConnections(time.Hour)
	when := time.Date(2026, 9, 3, 10, 0, 0, 0, time.UTC)
	line(c, when, "n", "conn9", idClientMetadata, "client metadata", `{"remote":"10.0.0.7:51112","doc":{"application":{"name":"orders-api"}}}`)
	line(c, when, "n", "conn9", 5286306, "Successfully authenticated", `{"client":"10.0.0.7:51112","user":"orders","db":"admin"}`)
	line(c, when.Add(time.Minute), "n", "conn9", idConnectionEnded, "Connection ended", `{"remote":"10.0.0.7:51112","connectionCount":40}`)
	line(c, when.Add(2*time.Minute), "n", "conn9", idSlowQuery, "Slow query", `{"ns":"shop.orders","durationMillis":1000}`)

	loads, unattributed := c.Load()
	if len(loads) != 0 || unattributed.Count != 1 {
		t.Fatalf("the ended connection should not lend its name: %+v %+v", loads, unattributed)
	}
}

// Authentication failures are grouped by who failed, where, how and why; the error's name is kept
// and the text that names the user's own data is not.
func TestAuthFailuresAreGroupedAndTheirTextDropped(t *testing.T) {
	c := NewConnections(time.Hour)
	when := time.Date(2026, 9, 3, 10, 0, 0, 0, time.UTC)
	for i := range 3 {
		line(c, when.Add(time.Duration(i)*time.Second), "n", "conn1", idAuthFailed, "Authentication failed",
			`{"mechanism":"SCRAM-SHA-1","principalName":"reporting","authenticationDatabase":"admin","remote":"10.9.9.9:4000","error":"AuthenticationFailed: SCRAM authentication failed for reporting"}`)
	}
	failures := c.AuthFailures()
	if len(failures) != 1 || failures[0].Count != 3 {
		t.Fatalf("three of one failure is one row: %+v", failures)
	}
	f := failures[0]
	if f.User != "reporting" || f.Database != "admin" || f.Mechanism != "SCRAM-SHA-1" || f.Error != "AuthenticationFailed" {
		t.Errorf("lost or kept the wrong part of the failure: %+v", f)
	}
	if f.IPs["10.9.9.9"] != 3 {
		t.Errorf("the address that failed is part of the answer: %+v", f)
	}
	rows := c.Buckets()
	if len(rows) != 1 || rows[0].AuthFailed != 3 {
		t.Errorf("the bucket should count them too: %+v", rows)
	}
}

// What the server said was open is reported as the server's own count, and the bucket says when it
// has none.
func TestBucketsCountConnectionsAndWhatWasOpen(t *testing.T) {
	c := NewConnections(time.Hour)
	when := time.Date(2026, 9, 3, 10, 30, 0, 0, time.UTC)
	line(c, when, "n", "listener", idConnectionAccept, "Connection accepted", `{"remote":"10.0.0.7:1","connectionCount":10}`)
	line(c, when.Add(time.Minute), "n", "listener", idConnectionAccept, "Connection accepted", `{"remote":"10.0.0.8:2","connectionCount":12}`)
	line(c, when.Add(2*time.Minute), "n", "conn2", idConnectionEnded, "Connection ended", `{"remote":"10.0.0.8:2","connectionCount":11}`)
	line(c, when.Add(time.Hour), "n", "listener", idConnectionAccept, "Connection accepted", `{"remote":"10.0.0.9:3"}`)
	rows := c.Buckets()
	if len(rows) != 2 {
		t.Fatalf("want one row per hour: %+v", rows)
	}
	if rows[0].Accepted != 2 || rows[0].Ended != 1 || rows[0].OpenMax != 12 || rows[0].OpenLast != 11 || !rows[0].OpenKnown {
		t.Errorf("first hour: %+v", rows[0])
	}
	if rows[1].OpenKnown {
		t.Errorf("no line in the second hour said how many were open: %+v", rows[1])
	}
	if ips := c.IPs(); len(ips) != 3 {
		t.Errorf("three addresses connected: %+v", ips)
	}
}

// 5.0 renamed the failure and gave it a new id, and put the client's own description on the
// success. Both spellings are counted, and a connection introduced only by its authentication
// line is still described.
func TestModernAuthLinesAreReadAndDescribeTheClient(t *testing.T) {
	c := NewConnections(time.Hour)
	when := time.Date(2026, 9, 3, 10, 0, 0, 0, time.UTC)
	line(c, when, "n", "conn9", idAuthSucceeded, "Successfully authenticated",
		`{"client":"10.0.0.7:51112","mechanism":"SCRAM-SHA-256","user":"orders","db":"admin","result":0,"doc":{"driver":{"name":"mongo-go-driver","version":"1.17"},"application":{"name":"orders-api"}}}`)
	line(c, when.Add(time.Minute), "n", "conn9", idSlowQuery, "Slow query", `{"ns":"shop.orders","durationMillis":1200}`)
	line(c, when.Add(2*time.Minute), "n", "conn10", idAuthFailedModern, "Failed to authenticate",
		`{"client":"10.9.9.9:4000","mechanism":"SCRAM-SHA-256","user":"etl","db":"admin","error":"AuthenticationFailed: SCRAM authentication failed","result":18}`)
	line(c, when.Add(3*time.Minute), "n", "listener", idConnRefused, "Connection refused because there are too many open connections", `{"connectionCount":1000}`)

	loads, _ := c.Load()
	if len(loads) != 1 || loads[0].Apps["orders-api"] != 1 || loads[0].Drivers["mongo-go-driver 1.17"] != 1 {
		t.Fatalf("the authentication line describes the client too: %+v", loads)
	}
	failures := c.AuthFailures()
	if len(failures) != 1 || failures[0].User != "etl" || failures[0].Error != "AuthenticationFailed" {
		t.Fatalf("the renamed failure was not read: %+v", failures)
	}
	rows := c.Buckets()
	if len(rows) != 1 || rows[0].AuthOK != 1 || rows[0].AuthFailed != 1 || rows[0].Refused != 1 {
		t.Fatalf("bucket: %+v", rows)
	}
}

// Reading a field by walking the attributes is only worth doing if it answers what decoding them
// answers: an escaped string, a field that is not a string at all, a number written as a float,
// and attributes this scanner cannot walk all have to come back the same either way.
func TestWalkedFieldsSayWhatDecodingSays(t *testing.T) {
	attrs := []string{
		`{"remote":"10.0.0.7:51112","connectionCount":41}`,
		`{"remote":"10.0.0.7:51112"}`,
		`{"connectionCount":0,"remote":""}`,
		`{"remote":"[::1]:27017","connectionCount":1}`,
		`{"ns":"shop.orders","durationMillis":2500,"appName":"orders-api"}`,
		`{"ns":"shop.o\"dd","durationMillis":1.5,"appName":"a\\b"}`,
		`{"user":"orders","db":"admin","mechanism":"SCRAM-SHA-256","client":"10.0.0.7:51112"}`,
		`{"principalName":"bob","authenticationDatabase":"admin","errName":"AuthenticationFailed","result":18}`,
		`{"user":"bob","error":"UserNotFound: no user \"bob\""}`,
		`  {"remote":"10.0.0.7:5111" ,  "connectionCount" : 7 }  `,
	}
	for _, attr := range attrs {
		record := at(time.Now(), "Connection accepted", attr)
		var decoded connAttributes
		record.DecodeAttributes(&decoded)

		remote, open := connectionFields(record)
		if want := firstNonEmpty(decoded.Remote, decoded.Client); remote != want {
			t.Errorf("%s: remote %q, decoding says %q", attr, remote, want)
		}
		if (open == nil) != (decoded.ConnectionCount == nil) ||
			(open != nil && *open != *decoded.ConnectionCount) {
			t.Errorf("%s: connectionCount %v, decoding says %v", attr, open, decoded.ConnectionCount)
		}

		namespace, millis, app := slowFields(record)
		if namespace != decoded.Namespace || millis != decoded.DurationMillis || app != decoded.AppName {
			t.Errorf("%s: slow fields %q %v %q, decoding says %q %v %q",
				attr, namespace, millis, app, decoded.Namespace, decoded.DurationMillis, decoded.AppName)
		}

		auth := authFields(record)
		if auth.user != firstNonEmpty(decoded.User, decoded.PrincipalName) ||
			auth.database != firstNonEmpty(decoded.Database, decoded.AuthDatabase) ||
			auth.mechanism != decoded.Mechanism || auth.errName != decoded.ErrName ||
			auth.err != decoded.Error || auth.client != decoded.Client {
			t.Errorf("%s: authentication fields %+v, decoding says %+v", attr, auth, decoded)
		}
		if (auth.result == nil) != (decoded.Result == nil) ||
			(auth.result != nil && *auth.result != *decoded.Result) {
			t.Errorf("%s: result %v, decoding says %v", attr, auth.result, decoded.Result)
		}
	}
}

// The client's description of itself is read the same way, walked or decoded.
func TestWalkedMetadataSaysWhatDecodingSays(t *testing.T) {
	docs := []string{
		`{"driver":{"name":"mongo-go-driver","version":"1.12"},"application":{"name":"orders-api"}}`,
		`{"driver":{"name":"PyMongo|c","version":"4.13.2"}}`,
		`{"application":{"name":"o\"ps"}}`,
		`{"driver":{"name":"nodejs"},"application":{}}`,
		`{}`,
	}
	for _, doc := range docs {
		app, driver := describe(doc)
		var decoded metadataDoc
		if json.Unmarshal([]byte(doc), &decoded) != nil {
			t.Fatalf("%s: not a document", doc)
		}
		if app != decoded.Application.Name || driver != withVersion(decoded.Driver.Name, decoded.Driver.Version) {
			t.Errorf("%s: %q %q, decoding says %q %q", doc, app, driver,
				decoded.Application.Name, withVersion(decoded.Driver.Name, decoded.Driver.Version))
		}
	}
}
