package analyze

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ynsuy/mongo-parser/internal/store"
)

// A log says who was connected and who failed to authenticate, and it says it in lines nobody
// ranks: every one of them is severity I. A count of slow queries answers what the server spent
// its time on; it does not answer whose time it was. These do.
//
// Nothing here is attributed by address alone. MongoDB logs the client's address and its driver on
// one line, the user it authenticated as on another, and the slow operations it ran on a third;
// what ties the three together is the connection the server was logging them under — ctx
// "conn188052" — and when that connection ends, the context is dropped, because the next conn188052
// is a different client. An operation whose connection was opened before the log begins has no
// context to join, and is counted apart rather than guessed at.

// Connections is the connection, authentication and client activity of a window.
type Connections struct {
	bucket   time.Duration
	rows     map[bucketKey]*ConnBucket
	ips      map[string]*ClientIP
	failures map[string]*AuthFailure
	contexts map[string]*connContext
	loads    map[string]*ClientLoad
	// Unattributed is the slow operations whose connection was never introduced in this log.
	unattributed ClientLoad
}

// connContext is what one connection of one node said about itself while it was open.
type connContext struct {
	ip, app, driver, user, database string
}

// ConnBucket is one node's connection activity over one bucket of time.
type ConnBucket struct {
	Start  time.Time `json:"start"`
	Source string    `json:"source"`
	// Accepted and Ended are connections the log says were opened and closed in this bucket. Ended
	// can exceed Accepted: a connection opened before the log begins still ends inside it.
	Accepted int `json:"accepted"`
	Ended    int `json:"ended"`
	// OpenMax and OpenLast are the connectionCount the server stamped on those lines: how many
	// connections were open at that moment, not a count this parser kept. Unknown when no line in
	// the bucket carried one.
	OpenMax    int  `json:"open_max,omitempty"`
	OpenLast   int  `json:"open_last,omitempty"`
	OpenKnown  bool `json:"open_known"`
	AuthOK     int  `json:"auth_ok"`
	AuthFailed int  `json:"auth_failed"`
	// Refused is connections the server turned away because it had no room for them.
	Refused int `json:"refused"`

	lastAt time.Time
}

// ClientIP is one address, and what it did on every node that logged it.
type ClientIP struct {
	IP         string         `json:"ip"`
	Accepted   int            `json:"accepted"`
	Ended      int            `json:"ended"`
	AuthFailed int            `json:"auth_failed"`
	Apps       map[string]int `json:"applications,omitempty"`
	Drivers    map[string]int `json:"drivers,omitempty"`
	Sources    map[string]int `json:"sources"`
	First      time.Time      `json:"first_at"`
	Last       time.Time      `json:"last_at"`
}

// AuthFailure is one way authentication failed, counted over the window. The error's name is kept
// and its text is not: the name says what went wrong, and the text carries the user's own data.
type AuthFailure struct {
	User      string         `json:"user"`
	Database  string         `json:"db"`
	Mechanism string         `json:"mechanism,omitempty"`
	Error     string         `json:"error"`
	Count     int            `json:"count"`
	First     time.Time      `json:"first_at"`
	Last      time.Time      `json:"last_at"`
	IPs       map[string]int `json:"client_ips,omitempty"`
	Sources   map[string]int `json:"sources"`
}

// ClientLoad is the slow operations of one user from one address: what the server logged, with the
// connection that ran it named by the log rather than inferred from the address.
type ClientLoad struct {
	User       string         `json:"user,omitempty"`
	Database   string         `json:"db,omitempty"`
	IP         string         `json:"ip,omitempty"`
	Apps       map[string]int `json:"applications,omitempty"`
	Drivers    map[string]int `json:"drivers,omitempty"`
	Count      int            `json:"slow_operations"`
	Millis     float64        `json:"logged_ms"`
	Namespaces map[string]int `json:"namespaces,omitempty"`
	Sources    map[string]int `json:"sources,omitempty"`
	First      time.Time      `json:"first_at,omitzero"`
	Last       time.Time      `json:"last_at,omitzero"`
}

// NewConnections reads the window in buckets of the given length.
func NewConnections(bucket time.Duration) *Connections {
	if bucket <= 0 {
		bucket = time.Hour
	}
	return &Connections{bucket: bucket, rows: map[bucketKey]*ConnBucket{}, ips: map[string]*ClientIP{},
		failures: map[string]*AuthFailure{}, contexts: map[string]*connContext{}, loads: map[string]*ClientLoad{}}
}

// connAttributes are the fields these lines carry. MongoDB has written the same fact under more
// than one name — the address is "remote" on a connection line and "client" on an authentication
// one — so each is read under every name it has been seen under.
type connAttributes struct {
	Remote          string          `json:"remote"`
	Client          string          `json:"client"`
	ConnectionCount *int            `json:"connectionCount"`
	Doc             json.RawMessage `json:"doc"`
	User            string          `json:"user"`
	PrincipalName   string          `json:"principalName"`
	Database        string          `json:"db"`
	AuthDatabase    string          `json:"authenticationDatabase"`
	Mechanism       string          `json:"mechanism"`
	Error           string          `json:"error"`
	ErrName         string          `json:"errName"`
	Result          *int            `json:"result"`
	Namespace       string          `json:"ns"`
	DurationMillis  float64         `json:"durationMillis"`
	AppName         string          `json:"appName"`
}

// metadataDoc is the client's own description of itself.
type metadataDoc struct {
	Driver struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"driver"`
	Application struct {
		Name string `json:"name"`
	} `json:"application"`
}

// describe reads the client's own description of itself: the application it named and the driver
// it connects with, as one word each. Both the "client metadata" line and, from 5.0, the
// authentication lines carry the same document.
//
// It is walked rather than decoded for the same reason the connection lines are: on a busy server
// every connection writes one of these and authenticates, and that is millions of documents.
func describe(doc string) (app, driver string) {
	if doc == "" {
		return "", ""
	}
	parts, ok := store.Fields(doc, "driver", "application")
	if !ok {
		var decoded metadataDoc
		if json.Unmarshal([]byte(doc), &decoded) != nil {
			return "", ""
		}
		return decoded.Application.Name, withVersion(decoded.Driver.Name, decoded.Driver.Version)
	}
	if named, good := store.Fields(parts[0], "name", "version"); good {
		driver = withVersion(unquoted(named[0]), unquoted(named[1]))
	}
	if named, good := store.Fields(parts[1], "name"); good {
		app = unquoted(named[0])
	}
	return app, driver
}

// withVersion is a driver and the version it reported, as one word.
func withVersion(name, version string) string {
	name = strings.TrimSpace(name)
	if name != "" && version != "" {
		return name + " " + version
	}
	return name
}

// Add counts one line.
//
// The id is read first and nothing else is looked at when it answers, because this runs over every
// line of the bundle — tens of millions of them — and a connection log is mostly these lines. The
// words are compared without folding the message to lower case for the same reason: a new string
// for every line is the most expensive thing this function could do.
func (c *Connections) Add(record Record) {
	switch record.LogID {
	case idConnectionAccept:
		c.accepted(record)
		return
	case idConnectionEnded:
		c.ended(record)
		return
	case idClientMetadata:
		c.metadata(record)
		return
	case idAuthSucceeded:
		c.authenticated(record, true)
		return
	// 5.0 renamed the failure: "Authentication failed" became "Failed to authenticate", under a
	// new id. Both are read, so a bundle of mixed versions counts them all.
	case idAuthFailed, idAuthFailedModern:
		c.authenticated(record, false)
		return
	case idConnRefused:
		c.bucketAt(record).Refused++
		return
	case idSlowQuery:
		c.slow(record)
		return
	}
	switch {
	case strings.EqualFold(record.Msg, "Connection accepted"):
		c.accepted(record)
	case strings.EqualFold(record.Msg, "Connection ended"):
		c.ended(record)
	case strings.EqualFold(record.Msg, "client metadata"):
		c.metadata(record)
	case strings.EqualFold(record.Msg, "Successfully authenticated"), strings.EqualFold(record.Msg, "Authentication succeeded"):
		c.authenticated(record, true)
	case strings.EqualFold(record.Msg, "Authentication failed"), strings.EqualFold(record.Msg, "Failed to authenticate"):
		c.authenticated(record, false)
	case strings.HasPrefix(record.Msg, "Connection refused"):
		c.bucketAt(record).Refused++
	case record.Msg == "Slow query":
		c.slow(record)
	}
}

// bucketKey is one node's row for one bucket of time. It is a value rather than a formatted
// string because the row is looked up once per connection line, and formatting a time for every
// one of them costs more than everything else here together.
type bucketKey struct {
	source string
	start  int64
}

// bucketAt is the row this line belongs in.
func (c *Connections) bucketAt(record Record) *ConnBucket {
	start := record.At.Truncate(c.bucket)
	key := bucketKey{record.Source, start.Unix()}
	row := c.rows[key]
	if row == nil {
		row = &ConnBucket{Start: start, Source: record.Source}
		c.rows[key] = row
	}
	return row
}

// openCount records what the server said was open at this moment, which is the only count of open
// connections there is: a bundle rarely holds the whole life of every connection.
func (row *ConnBucket) openCount(at time.Time, count *int) {
	if count == nil {
		return
	}
	row.OpenKnown = true
	if *count > row.OpenMax {
		row.OpenMax = *count
	}
	if !at.Before(row.lastAt) {
		row.OpenLast, row.lastAt = *count, at
	}
}

func (c *Connections) accepted(record Record) {
	remote, count := connectionFields(record)
	row := c.bucketAt(record)
	row.Accepted++
	row.openCount(record.At, count)
	if ip := address(remote); ip != "" {
		c.client(ip, record).Accepted++
	}
}

func (c *Connections) ended(record Record) {
	remote, count := connectionFields(record)
	row := c.bucketAt(record)
	row.Ended++
	row.openCount(record.At, count)
	if ip := address(remote); ip != "" {
		c.client(ip, record).Ended++
	}
	// The connection is over; the next one under this name is somebody else.
	delete(c.contexts, contextKey(record))
}

// connectionFields reads the two fields an accepted or ended line is counted from. These are the
// commonest lines in a connection log — millions of them in a bundle — so they are walked for
// those two fields rather than decoded whole, and the slower way is kept for a line this scanner
// cannot walk.
func connectionFields(record Record) (remote string, open *int) {
	attr := record.AttrText()
	values, ok := store.Fields(attr, "remote", "connectionCount", "client")
	if !ok {
		var a connAttributes
		record.DecodeAttributes(&a)
		return firstNonEmpty(a.Remote, a.Client), a.ConnectionCount
	}
	if count, err := strconv.Atoi(strings.TrimSpace(values[1])); err == nil && values[1] != "" {
		open = &count
	}
	return firstNonEmpty(unquoted(values[0]), unquoted(values[2])), open
}

// slowFields is the same for a slow line, whose attributes carry the whole command document and
// are the most expensive in the bundle to decode.
func slowFields(record Record) (namespace string, millis float64, app string) {
	values, ok := store.Fields(record.AttrText(), "ns", "durationMillis", "appName")
	if !ok {
		var a connAttributes
		record.DecodeAttributes(&a)
		return a.Namespace, a.DurationMillis, a.AppName
	}
	millis, _ = strconv.ParseFloat(strings.TrimSpace(values[1]), 64)
	return unquoted(values[0]), millis, unquoted(values[2])
}

// unquoted is a JSON string value as its text. A value with an escape in it is handed to the
// decoder, which is the only thing that reads one correctly.
func unquoted(value string) string {
	if len(value) < 2 || value[0] != '"' {
		return ""
	}
	if !strings.Contains(value, "\\") {
		return value[1 : len(value)-1]
	}
	var text string
	if json.Unmarshal([]byte(value), &text) != nil {
		return ""
	}
	return text
}

func (c *Connections) metadata(record Record) {
	values, ok := store.Fields(record.AttrText(), "remote", "client", "doc")
	var ip, app, driver string
	if ok {
		ip = address(unquoted(values[0]), unquoted(values[1]))
		app, driver = describe(values[2])
	} else {
		var a connAttributes
		record.DecodeAttributes(&a)
		ip = address(a.Remote, a.Client)
		app, driver = describe(string(a.Doc))
	}
	if record.Ctx != "" {
		known := c.contexts[contextKey(record)]
		if known == nil {
			known = &connContext{}
			c.contexts[contextKey(record)] = known
		}
		known.ip, known.app, known.driver = ip, app, driver
	}
	if ip == "" {
		return
	}
	seen := c.client(ip, record)
	if app != "" {
		seen.Apps[app]++
	}
	if driver != "" {
		seen.Drivers[driver]++
	}
}

func (c *Connections) authenticated(record Record, ok bool) {
	auth := authFields(record)
	row := c.bucketAt(record)
	user, database, ip := auth.user, auth.database, address(auth.client, auth.remote)
	if ok {
		row.AuthOK++
		if record.Ctx != "" && user != "" {
			known := c.contexts[contextKey(record)]
			if known == nil {
				known = &connContext{}
				c.contexts[contextKey(record)] = known
			}
			known.user, known.database = user, database
			if known.ip == "" {
				known.ip = ip
			}
			// From 5.0 the authentication line carries the client's own description as well, so a
			// connection whose "client metadata" line was rotated away is still described. The
			// document is read only when the connection has not already said who it is.
			if known.app == "" || known.driver == "" {
				app, driver := describe(auth.doc)
				if known.app == "" {
					known.app = app
				}
				if known.driver == "" {
					known.driver = driver
				}
			}
		}
		return
	}
	row.AuthFailed++
	if ip != "" {
		c.client(ip, record).AuthFailed++
	}
	name := errorName(auth.errName, auth.err, auth.result)
	key := strings.Join([]string{user, database, auth.mechanism, name}, "\x00")
	failure := c.failures[key]
	if failure == nil {
		failure = &AuthFailure{User: user, Database: database, Mechanism: auth.mechanism, Error: name,
			First: record.At, IPs: map[string]int{}, Sources: map[string]int{}}
		c.failures[key] = failure
	}
	failure.Count++
	failure.Last = record.At
	if record.At.Before(failure.First) {
		failure.First = record.At
	}
	if ip != "" {
		failure.IPs[ip]++
	}
	failure.Sources[record.Source]++
}

// slow attributes one slow operation to the client that ran it, when the log introduced that
// connection, and counts it apart when it did not.
func (c *Connections) slow(record Record) {
	namespace, millis, appName := slowFields(record)
	known := c.contexts[contextKey(record)]
	if known == nil {
		c.unattributed.Count++
		c.unattributed.Millis += millis
		return
	}
	key := strings.Join([]string{known.user, known.database, known.ip}, "\x00")
	load := c.loads[key]
	if load == nil {
		load = &ClientLoad{User: known.user, Database: known.database, IP: known.ip,
			Apps: map[string]int{}, Drivers: map[string]int{}, Namespaces: map[string]int{},
			Sources: map[string]int{}, First: record.At}
		c.loads[key] = load
	}
	load.Count++
	load.Millis += millis
	load.Last = record.At
	if record.At.Before(load.First) {
		load.First = record.At
	}
	if known.app != "" {
		load.Apps[known.app]++
	} else if appName != "" {
		load.Apps[appName]++
	}
	if known.driver != "" {
		load.Drivers[known.driver]++
	}
	if namespace != "" {
		load.Namespaces[namespace]++
	}
	load.Sources[record.Source]++
}

func (c *Connections) client(ip string, record Record) *ClientIP {
	seen := c.ips[ip]
	if seen == nil {
		seen = &ClientIP{IP: ip, Apps: map[string]int{}, Drivers: map[string]int{},
			Sources: map[string]int{}, First: record.At}
		c.ips[ip] = seen
	}
	if record.At.Before(seen.First) {
		seen.First = record.At
	}
	if record.At.After(seen.Last) {
		seen.Last = record.At
	}
	seen.Sources[record.Source]++
	return seen
}

// authLine is what one authentication line said, read field by field rather than decoded: these
// are as many as the connections themselves.
type authLine struct {
	user, database, mechanism, client, remote, err, errName, doc string
	result                                                       *int
}

func authFields(record Record) authLine {
	names := []string{"user", "principalName", "db", "authenticationDatabase", "mechanism",
		"client", "remote", "error", "errName", "result", "doc"}
	values, ok := store.Fields(record.AttrText(), names...)
	if !ok {
		var a connAttributes
		record.DecodeAttributes(&a)
		return authLine{user: firstNonEmpty(a.User, a.PrincipalName),
			database: firstNonEmpty(a.Database, a.AuthDatabase), mechanism: a.Mechanism,
			client: a.Client, remote: a.Remote, err: a.Error, errName: a.ErrName,
			doc: string(a.Doc), result: a.Result}
	}
	line := authLine{
		user:      firstNonEmpty(unquoted(values[0]), unquoted(values[1])),
		database:  firstNonEmpty(unquoted(values[2]), unquoted(values[3])),
		mechanism: unquoted(values[4]),
		client:    unquoted(values[5]),
		remote:    unquoted(values[6]),
		err:       unquoted(values[7]),
		errName:   unquoted(values[8]),
		doc:       values[10],
	}
	if code, err := strconv.Atoi(strings.TrimSpace(values[9])); err == nil && values[9] != "" {
		line.result = &code
	}
	return line
}

// Buckets is every node's activity, in time order.
func (c *Connections) Buckets() []ConnBucket {
	out := make([]ConnBucket, 0, len(c.rows))
	for _, row := range c.rows {
		out = append(out, *row)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Start.Equal(out[j].Start) {
			return out[i].Start.Before(out[j].Start)
		}
		return out[i].Source < out[j].Source
	})
	return out
}

// IPs is every client address, the busiest first.
func (c *Connections) IPs() []ClientIP {
	out := make([]ClientIP, 0, len(c.ips))
	for _, seen := range c.ips {
		out = append(out, *seen)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Accepted != out[j].Accepted {
			return out[i].Accepted > out[j].Accepted
		}
		return out[i].IP < out[j].IP
	})
	return out
}

// AuthFailures is every way authentication failed, the commonest first.
func (c *Connections) AuthFailures() []AuthFailure {
	out := make([]AuthFailure, 0, len(c.failures))
	for _, failure := range c.failures {
		out = append(out, *failure)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].User < out[j].User
	})
	return out
}

// Load is the slow operations attributed to a client, the costliest first, and what could not be
// attributed to one.
func (c *Connections) Load() ([]ClientLoad, ClientLoad) {
	out := make([]ClientLoad, 0, len(c.loads))
	for _, load := range c.loads {
		out = append(out, *load)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Millis != out[j].Millis {
			return out[i].Millis > out[j].Millis
		}
		return out[i].Count > out[j].Count
	})
	return out, c.unattributed
}

// ConnTotals is the whole window's counts. OpenMax is the most the server ever said was open, in
// any one bucket, and not a sum: open connections are a level and levels do not add up.
type ConnTotals struct {
	Accepted   int  `json:"accepted"`
	Ended      int  `json:"ended"`
	AuthOK     int  `json:"auth_ok"`
	AuthFailed int  `json:"auth_failed"`
	Refused    int  `json:"refused"`
	OpenMax    int  `json:"open_max,omitempty"`
	OpenKnown  bool `json:"open_known"`
	Buckets    int  `json:"buckets"`
	Nodes      int  `json:"nodes"`
}

// Totals is the whole window's counts, for a header that says what the rows add up to.
func (c *Connections) Totals() ConnTotals {
	total := ConnTotals{Buckets: len(c.rows)}
	nodes := map[string]bool{}
	for _, row := range c.rows {
		nodes[row.Source] = true
		total.Accepted += row.Accepted
		total.Ended += row.Ended
		total.AuthOK += row.AuthOK
		total.AuthFailed += row.AuthFailed
		total.Refused += row.Refused
		if row.OpenKnown {
			total.OpenKnown = true
			if row.OpenMax > total.OpenMax {
				total.OpenMax = row.OpenMax
			}
		}
	}
	total.Nodes = len(nodes)
	return total
}

// contextKey names one connection of one node: the same conn number on two nodes is two clients.
func contextKey(record Record) string { return record.Source + "\x00" + record.Ctx }

// address is the first of the fields that carried one, without the port: a client is a machine,
// and its ephemeral port changes with every connection it opens.
func address(candidates ...string) string {
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		if at := strings.LastIndex(candidate, ":"); at > 0 && !strings.Contains(candidate[at+1:], ":") {
			return candidate[:at]
		}
		return candidate
	}
	return ""
}

// errorName keeps what went wrong and drops what it says about the data: MongoDB writes
// "UserNotFound: Could not find user \"bob\" for db \"admin\"", and only the name before the colon
// is kept.
func errorName(name, text string, code *int) string {
	if name != "" {
		return name
	}
	if at := strings.Index(text, ":"); at > 0 {
		return strings.TrimSpace(text[:at])
	}
	if text != "" {
		return "failed"
	}
	if code != nil {
		return "code " + strconv.Itoa(*code)
	}
	return "failed"
}
