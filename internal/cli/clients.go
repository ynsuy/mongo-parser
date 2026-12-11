package cli

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ynsuy/mongo-parser/internal/analyze"
	"github.com/ynsuy/mongo-parser/internal/render"
)

// runClients answers who was connected, who failed to get in, and whose operations the server
// spent its logged time on. Every figure comes from lines MongoDB writes at severity I, which no
// ranking by severity ever shows.
func runClients(root string, args []string) error {
	flags, c := newFlags("clients")
	w := addWindowFlags(flags)
	top := flags.Int("top", 20, "how many clients, addresses and failures to show")
	bucket := flags.String("bucket", "1h", "the length of one row of connection activity: 5m, 1h, 24h")
	color := flags.String("color", "never", "never (default), auto or always")
	if err := parseOnly(flags, args); err != nil {
		return err
	}
	if err := bounded(bound{"top", *top, 1}); err != nil {
		return err
	}
	every, err := time.ParseDuration(*bucket)
	if err != nil || every < time.Minute {
		return fmt.Errorf("--bucket must be a duration of a minute or more, such as 5m or 1h; got %q", *bucket)
	}
	started := time.Now()
	st, err := openStore(root, c.refresh)
	if err != nil {
		return err
	}
	defer st.Close()
	start, end, err := w.resolve(st, time.Time{})
	if err != nil {
		return err
	}
	q, err := readQuality(st)
	if err != nil {
		return err
	}

	connections := analyze.NewConnections(every)
	if err := analyze.Run(st, windowQuery(start, end), connections); err != nil {
		return err
	}
	buckets, ips, failures := connections.Buckets(), connections.IPs(), connections.AuthFailures()
	loads, unattributed := connections.Load()
	totals := connections.Totals()
	if len(buckets) == 0 && len(loads) == 0 {
		return emit(os.Stdout, c.json, "clients", root, clientsJSON(every, totals, buckets, ips, failures, loads, unattributed, q),
			withVersion("no connection, authentication or client line in this window"))
	}

	options := render.TableOptions{Width: outputWidth(c.width), Color: useColor(*color) && !c.json}
	sections := []string{
		renderConnBuckets(buckets, options),
		renderClientLoad(loads, unattributed, *top, options),
		renderClientIPs(ips, *top, options),
		renderAuthFailures(failures, *top, options),
	}
	text := strings.Join(nonEmpty(sections), "\n\n")
	footer := fmt.Sprintf("%s%s\nA client is named by the connection the server logged it on, never by its address alone; operations on connections this log never introduced are counted apart. Answered in %s.",
		askedWindow(start, end), attributionNote(loads, unattributed), time.Since(started).Round(time.Millisecond))
	return emit(os.Stdout, c.json, "clients", root,
		clientsJSON(every, totals, buckets, ips, failures, loads, unattributed, q),
		withVersion(text+"\n\n"+footer))
}

func clientsJSON(every time.Duration, totals analyze.ConnTotals, buckets []analyze.ConnBucket, ips []analyze.ClientIP,
	failures []analyze.AuthFailure, loads []analyze.ClientLoad, unattributed analyze.ClientLoad, q any) map[string]any {
	return map[string]any{
		"bucket": every.String(), "totals": totals, "activity": buckets, "clients": loads,
		"unattributed_slow_operations": unattributed, "client_ips": ips, "auth_failures": failures,
		"quality": q,
	}
}

// attributionNote says how much of the logged slow work could be put to a client, because a large
// share that could not is the normal reading of a shard behind a router and not a missing answer.
func attributionNote(loads []analyze.ClientLoad, unattributed analyze.ClientLoad) string {
	attributed := 0
	for _, load := range loads {
		attributed += load.Count
	}
	total := attributed + unattributed.Count
	if total == 0 {
		return ""
	}
	return fmt.Sprintf("\n%d of %s were written on a connection this log introduced; %d were not. Connections pooled by a router or opened before the log begins are the usual reason.\nThis counts lines, where slow counts operations: a command logged beside the statement it carried is two lines here and one operation there.",
		attributed, plural(total, "slow query line"), unattributed.Count)
}

// renderConnBuckets is connection and authentication activity per node over time.
func renderConnBuckets(rows []analyze.ConnBucket, options render.TableOptions) string {
	if len(rows) == 0 {
		return ""
	}
	text := func(read func(analyze.ConnBucket) string) []string {
		values := make([]string, len(rows))
		for i, row := range rows {
			values[i] = read(row)
		}
		return values
	}
	count := func(read func(analyze.ConnBucket) int) []string {
		return text(func(row analyze.ConnBucket) string {
			if n := read(row); n > 0 {
				return strconv.Itoa(n)
			}
			return "-"
		})
	}
	open := func(read func(analyze.ConnBucket) int) []string {
		return text(func(row analyze.ConnBucket) string {
			if !row.OpenKnown {
				return "-"
			}
			return strconv.Itoa(read(row))
		})
	}
	return "connections and authentication, per node\n" + render.Table([]render.Column{
		{Title: "From", Values: text(func(row analyze.ConnBucket) string { return row.Start.Format("01-02 15:04") })},
		{Title: "Node", Values: text(func(row analyze.ConnBucket) string { return row.Source })},
		{Title: "Accepted", Align: render.AlignRight, Values: count(func(row analyze.ConnBucket) int { return row.Accepted })},
		{Title: "Ended", Align: render.AlignRight, Values: count(func(row analyze.ConnBucket) int { return row.Ended })},
		{Title: "Open max", Align: render.AlignRight, Values: open(func(row analyze.ConnBucket) int { return row.OpenMax })},
		{Title: "Open last", Align: render.AlignRight, Values: open(func(row analyze.ConnBucket) int { return row.OpenLast })},
		{Title: "Auth ok", Align: render.AlignRight, Values: count(func(row analyze.ConnBucket) int { return row.AuthOK })},
		{Title: "Auth failed", Align: render.AlignRight, Values: count(func(row analyze.ConnBucket) int { return row.AuthFailed })},
		{Title: "Refused", Align: render.AlignRight, Values: count(func(row analyze.ConnBucket) int { return row.Refused })},
	}, options)
}

// renderClientLoad ranks the clients by the time their slow operations were logged to have taken.
func renderClientLoad(loads []analyze.ClientLoad, unattributed analyze.ClientLoad, top int, options render.TableOptions) string {
	if len(loads) == 0 {
		return ""
	}
	shown := loads
	if len(shown) > top {
		shown = shown[:top]
	}
	text := func(read func(analyze.ClientLoad) string) []string {
		values := make([]string, len(shown))
		for i, load := range shown {
			values[i] = read(load)
		}
		return values
	}
	table := "slow operations by the client that ran them\n" + render.Table([]render.Column{
		{Title: "User", Values: text(func(l analyze.ClientLoad) string { return userLabel(l) })},
		{Title: "Client", Values: text(func(l analyze.ClientLoad) string { return orDash(l.IP) })},
		{Title: "Application", Values: text(func(l analyze.ClientLoad) string { return orDash(commonest(l.Apps)) })},
		{Title: "Driver", Values: text(func(l analyze.ClientLoad) string { return orDash(commonest(l.Drivers)) })},
		{Title: "Operations", Align: render.AlignRight, Values: text(func(l analyze.ClientLoad) string { return strconv.Itoa(l.Count) })},
		{Title: "Total ms", Align: render.AlignRight, Values: text(func(l analyze.ClientLoad) string { return render.Compact(l.Millis) })},
		{Title: "Namespace", Values: text(func(l analyze.ClientLoad) string { return orDash(commonest(l.Namespaces)) })},
	}, options)
	if len(loads) > len(shown) {
		table += fmt.Sprintf("\n%d more clients not shown; --top takes more.", len(loads)-len(shown))
	}
	return table
}

// renderClientIPs is every address that connected, busiest first.
func renderClientIPs(ips []analyze.ClientIP, top int, options render.TableOptions) string {
	if len(ips) == 0 {
		return ""
	}
	shown := ips
	if len(shown) > top {
		shown = shown[:top]
	}
	text := func(read func(analyze.ClientIP) string) []string {
		values := make([]string, len(shown))
		for i, seen := range shown {
			values[i] = read(seen)
		}
		return values
	}
	table := "addresses that connected\n" + render.Table([]render.Column{
		{Title: "Client", Values: text(func(s analyze.ClientIP) string { return s.IP })},
		{Title: "Accepted", Align: render.AlignRight, Values: text(func(s analyze.ClientIP) string { return strconv.Itoa(s.Accepted) })},
		{Title: "Ended", Align: render.AlignRight, Values: text(func(s analyze.ClientIP) string { return strconv.Itoa(s.Ended) })},
		{Title: "Auth failed", Align: render.AlignRight, Values: text(func(s analyze.ClientIP) string { return strconv.Itoa(s.AuthFailed) })},
		{Title: "Application", Values: text(func(s analyze.ClientIP) string { return orDash(commonest(s.Apps)) })},
		{Title: "Driver", Values: text(func(s analyze.ClientIP) string { return orDash(commonest(s.Drivers)) })},
		{Title: "Nodes", Align: render.AlignRight, Values: text(func(s analyze.ClientIP) string { return strconv.Itoa(len(s.Sources)) })},
	}, options)
	if len(ips) > len(shown) {
		table += fmt.Sprintf("\n%d more addresses not shown; --top takes more.", len(ips)-len(shown))
	}
	return table
}

// renderAuthFailures groups the failures by who failed, where, how and why.
func renderAuthFailures(failures []analyze.AuthFailure, top int, options render.TableOptions) string {
	if len(failures) == 0 {
		return ""
	}
	shown := failures
	if len(shown) > top {
		shown = shown[:top]
	}
	text := func(read func(analyze.AuthFailure) string) []string {
		values := make([]string, len(shown))
		for i, failure := range shown {
			values[i] = read(failure)
		}
		return values
	}
	return "authentication failures\n" + render.Table([]render.Column{
		{Title: "User", Values: text(func(f analyze.AuthFailure) string { return orDash(f.User) })},
		{Title: "Database", Values: text(func(f analyze.AuthFailure) string { return orDash(f.Database) })},
		{Title: "Mechanism", Values: text(func(f analyze.AuthFailure) string { return orDash(f.Mechanism) })},
		{Title: "Error", Values: text(func(f analyze.AuthFailure) string { return f.Error })},
		{Title: "Count", Align: render.AlignRight, Values: text(func(f analyze.AuthFailure) string { return strconv.Itoa(f.Count) })},
		{Title: "First", Values: text(func(f analyze.AuthFailure) string { return f.First.Format("01-02 15:04") })},
		{Title: "Last", Values: text(func(f analyze.AuthFailure) string { return f.Last.Format("01-02 15:04") })},
		{Title: "From", Values: text(func(f analyze.AuthFailure) string { return orDash(commonest(f.IPs)) })},
	}, options)
}

// userLabel is the user and the database it authenticated against, as one word.
func userLabel(l analyze.ClientLoad) string {
	switch {
	case l.User == "":
		return "not logged"
	case l.Database == "":
		return l.User
	}
	return l.User + "@" + l.Database
}

// commonest is the value seen most in a count, for a column that has room for one.
func commonest(counts map[string]int) string {
	best, most := "", 0
	for value, count := range counts {
		if count > most || (count == most && value < best) {
			best, most = value, count
		}
	}
	if len(counts) > 1 {
		return fmt.Sprintf("%s (+%d)", best, len(counts)-1)
	}
	return best
}

func nonEmpty(parts []string) []string {
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if strings.TrimSpace(part) != "" {
			out = append(out, part)
		}
	}
	return out
}
