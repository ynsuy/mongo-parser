package cli

import (
	"fmt"
	"github.com/ynsuy/mongo-parser/internal/analyze"
	"sort"
	"strings"
	"time"

	"github.com/ynsuy/mongo-parser/internal/classify"
	"github.com/ynsuy/mongo-parser/internal/funnel"
	"github.com/ynsuy/mongo-parser/internal/label"
	"github.com/ynsuy/mongo-parser/internal/render"
)

// renderStall is the first look at a bundle's labels, in the two stages an investigation is built
// from: Classification, the composite patterns several labels made together, and Feature Extraction,
// every label on its own — ranked highest band first, a count of the ordinary rest, and how alike
// the things that should be alike were.
func renderStall(stall funnel.Stall, root string, options render.TableOptions, cluster *analyze.Cluster) string {
	parts := make([]string, 0, 2)
	if text := renderClassified(stall.Classified, options); text != "" {
		parts = append(parts, "Classification\n"+text)
	}
	fe := make([]string, 0, 6)
	// Open and Notice are the rule's own ranking of a label, not two separate outputs: a label
	// worth opening sorts ahead of one merely worth noticing, in the one Feature Extraction list.
	items := make([]funnel.Item, 0, len(stall.Open)+len(stall.Notice))
	items = append(items, stall.Open...)
	items = append(items, stall.Notice...)
	if len(items) > 0 {
		fe = append(fe, stallTable(items, options))
	}
	if text := memberNote(items, cluster); text != "" {
		fe = append(fe, text)
	}
	if len(items) > 0 {
		fe = append(fe, fmt.Sprintf("Open one, second by second, beside the logs of the same minutes:\n  mongo-parser label %s <label> --source <node>", root))
	}
	if line := ordinaryLine(stall.Ordinary); line != "" {
		fe = append(fe, line)
	}
	if text := renderImbalances(stall.Imbalances, options); text != "" {
		fe = append(fe, text)
	}
	if text := skippedNote(stall.Skipped); text != "" {
		fe = append(fe, text)
	}
	if len(fe) > 0 {
		heading := "Feature Extraction"
		if len(items) > 0 {
			heading = fmt.Sprintf("Feature Extraction (%d)", len(items))
		}
		parts = append(parts, heading+"\n"+strings.Join(fe, "\n\n"))
	}
	return strings.Join(parts, "\n\n")
}

func stallTable(items []funnel.Item, options render.TableOptions) string {
	text := func(read func(funnel.Item) string) []string {
		values := make([]string, len(items))
		for i, item := range items {
			values[i] = read(item)
		}
		return values
	}
	return render.Table([]render.Column{
		{Title: "Node", Values: text(func(i funnel.Item) string { return i.Source }), Elastic: true},
		{Title: "Label", Values: text(func(i funnel.Item) string { return strings.TrimSpace(i.Label + " " + i.Instance) })},
		{Title: "Usual", Values: text(func(i funnel.Item) string { return levelReading(i.Result, i.Typical) })},
		{Title: "Worst minute", Values: text(func(i funnel.Item) string { return levelReading(i.Result, i.Peak) })},
		{Title: "Worst second", Values: text(worstSecond)},
		{Title: "When", Values: text(func(i funnel.Item) string { return when(i.Result) })},
		{Title: "Why", Values: text(func(i funnel.Item) string { return strings.Join(i.Why, "; ") })},
	}, options)
}

// memberNote says which replica set member each numbered instance above is, and which members the
// config has besides: an arbiter or a member no label is about still decides what a majority is.
func memberNote(items []funnel.Item, cluster *analyze.Cluster) string {
	lines, seen := make([]string, 0, 8), map[string]bool{}
	named := map[string]map[string]bool{}
	for _, i := range items {
		key := i.Source + " " + i.Instance
		if i.Member == "" || seen[key] {
			continue
		}
		seen[key] = true
		if named[i.Source] == nil {
			named[i.Source] = map[string]bool{}
		}
		named[i.Source][i.Member] = true
		lines = append(lines, fmt.Sprintf("  %s instance %s = %s", i.Source, i.Instance, i.Member))
	}
	if len(lines) == 0 {
		return ""
	}
	sort.Strings(lines)
	var rest []string
	if cluster != nil {
		for source, members := range named {
			for _, m := range cluster.ConfigMembers(source) {
				if !members[m.String()] {
					rest = append(rest, fmt.Sprintf("  %s config also has %s", source, m))
				}
			}
		}
	}
	sort.Strings(rest)
	return "Members, from the node's logged replica set config:\n" + strings.Join(append(lines, rest...), "\n")
}

// ordinaryLine counts the labels that did nothing remarkable, node by node.
func ordinaryLine(counts []funnel.NodeCount) string {
	if len(counts) == 0 {
		return ""
	}
	parts := make([]string, 0, len(counts))
	for _, n := range counts {
		parts = append(parts, fmt.Sprintf("%s %d", n.Source, n.Count))
	}
	return "Ordinary — stayed in their lowest band and did nothing remarkable: " + strings.Join(parts, ", ") +
		". Every one, with what its bands mean, is in --json."
}

// levelReading is a value in the label's unit with the band it belongs to most.
func levelReading(r label.Result, value float64) string {
	band, _ := r.Rule().Strongest(value)
	return strings.TrimSpace(amount(value, r.Unit) + " " + band)
}

// worstSecond is the signal at its most extreme single second, and for a time view how many
// seconds of the window were past the threshold in all.
func worstSecond(i funnel.Item) string {
	if i.PeakSecondAt.IsZero() {
		return "-"
	}
	text := secondAt(i.PeakSecond, i.SignalUnit, i.PeakSecondAt)
	if i.Rule().Timed() && i.PastSeconds > 0 {
		text += fmt.Sprintf(", %s past in all", duration(int64(i.PastSeconds)*1000))
	}
	return text
}

// secondAt is a signal's value at one second. An indicator's value is a code, not an amount, so
// only the moment is printed.
func secondAt(value float64, unit string, at time.Time) string {
	stamp := at.Format("01-02 15:04:05")
	if unit == "state" || unit == "running" {
		return "at " + stamp
	}
	return amount(value, unit) + " at " + stamp
}

func amount(value float64, unit string) string {
	switch unit {
	case "%", "% available":
		if value < 10 {
			return fmt.Sprintf("%.1f%s", value, unit)
		}
		return fmt.Sprintf("%.0f%s", value, unit)
	case label.TimeUnit:
		return fmt.Sprintf("%.0f %s", value, unit)
	case "":
		return render.Compact(value)
	}
	return render.Compact(value) + " " + unit
}

// when is the moment a reader lines up against the log: the start of the largest episode, the
// moment of a step, or the worst minute.
func when(r label.Result) string {
	const stamp = "01-02 15:04"
	switch {
	case r.Periodic != nil:
		p := r.Periodic
		return fmt.Sprintf("every %s, %d times, %s to %s", p.Every, p.Occurrences, p.First.Format(stamp), p.Last.Format(stamp))
	case r.Change != nil:
		return fmt.Sprintf("%s %s → %s", r.Change.At.Format(stamp), amount(r.Change.Before, r.Unit), amount(r.Change.After, r.Unit))
	case len(r.Episodes) > 0:
		e := r.Episodes[0]
		held := fmt.Sprintf("%dm", e.Minutes)
		if e.Open {
			held += "+"
		}
		more := ""
		if len(r.Episodes) > 1 {
			more = fmt.Sprintf(" (+%d more)", len(r.Episodes)-1)
		}
		return fmt.Sprintf("%s for %s at %s, usually %s%s", e.Start.Format(stamp), held, amount(e.Mean, r.Unit), amount(e.Baseline, r.Unit), more)
	}
	return "worst " + r.PeakAt.Format(stamp)
}

// renderImbalances lists what was not alike: one disk of several, one node of a set.
func renderImbalances(found []label.Imbalance, options render.TableOptions) string {
	if len(found) == 0 {
		return ""
	}
	text := func(read func(label.Imbalance) string) []string {
		values := make([]string, len(found))
		for i, im := range found {
			values[i] = read(im)
		}
		return values
	}
	return "Not alike:\n" + render.Table([]render.Column{
		{Title: "Label", Values: text(func(im label.Imbalance) string { return im.Label })},
		{Title: "Across", Values: text(func(im label.Imbalance) string {
			if im.Source != "" {
				return fmt.Sprintf("%d devices on %s", im.Count, im.Source)
			}
			if im.Peers != "" {
				return fmt.Sprintf("%d nodes, each %s", im.Count, im.Peers)
			}
			return fmt.Sprintf("%d nodes", im.Count)
		})},
		{Title: "Hottest", Values: text(func(im label.Imbalance) string { return im.Hottest })},
		{Title: "p95", Align: render.AlignRight, Values: text(func(im label.Imbalance) string { return render.Compact(im.Value) })},
		{Title: "Others", Align: render.AlignRight, Values: text(func(im label.Imbalance) string { return render.Compact(im.Others) })},
		{Title: "Ratio", Values: text(func(im label.Imbalance) string { return fmt.Sprintf("%.1fx (%s)", im.Ratio, im.Comparison) })},
	}, options)
}

// renderClassified lists every composite symptom pattern found: several labels at or past their own
// bands together, on the same node.
func renderClassified(found []classify.Match, options render.TableOptions) string {
	if len(found) == 0 {
		return ""
	}
	text := func(read func(classify.Match) string) []string {
		values := make([]string, len(found))
		for i, m := range found {
			values[i] = read(m)
		}
		return values
	}
	because := func(m classify.Match) string {
		parts := make([]string, len(m.Because))
		for i, e := range m.Because {
			name := strings.TrimSpace(e.Label + " " + e.Instance)
			// The reading printed is the one from the shared minutes, because that is what the
			// match rests on; the label's own worst minute, wherever it was, is in its own row.
			parts[i] = fmt.Sprintf("%s %s (usual %s, p95 %s, together %s)",
				name, e.Band, amount(e.Usual, e.Unit), amount(e.P95, e.Unit), secondAt(e.Together, e.Unit, e.TogetherAt))
		}
		return strings.Join(parts, "; ")
	}
	return render.Table([]render.Column{
		{Title: "Node", Values: text(func(m classify.Match) string { return m.Source })},
		{Title: "Pattern", Values: text(func(m classify.Match) string { return m.Title })},
		{Title: "Together", Values: text(func(m classify.Match) string { return togetherWindow(m.Together) })},
		{Title: "Because", Values: text(because), Elastic: true},
	}, options)
}

// togetherWindow says when every condition of a match held at once: the first and last of those
// minutes, and how many there were, because they need not run unbroken between the two.
func togetherWindow(w classify.Window) string {
	if w.Minutes == 0 {
		return "-"
	}
	if w.Minutes == 1 {
		return w.From.Format("01-02 15:04") + " (1 min)"
	}
	return fmt.Sprintf("%s-%s (%d min)", w.From.Format("01-02 15:04"), w.To.Format("15:04"), w.Minutes)
}

// skippedNote says which labels a node could not have and why, grouped by reason, so a missing label
// is never read as a quiet metric.
func skippedNote(skipped []label.Skip) string {
	if len(skipped) == 0 {
		return ""
	}
	byReason := map[string][]string{}
	order := make([]string, 0, 8)
	for _, s := range skipped {
		key := s.Source + ": " + s.Reason
		if byReason[key] == nil {
			order = append(order, key)
		}
		byReason[key] = append(byReason[key], s.Label)
	}
	lines := make([]string, 0, len(order)+1)
	lines = append(lines, fmt.Sprintf("Not labelled (%d):", len(skipped)))
	for _, key := range order {
		lines = append(lines, "  "+key+" — "+strings.Join(byReason[key], ", "))
	}
	return strings.Join(lines, "\n")
}

// openCommand is the command that opens one label on one node.
func openCommand(root string) func(label.Result) string {
	return func(r label.Result) string {
		command := fmt.Sprintf("mongo-parser label %s %s --source %s", root, r.Label, r.Source)
		if r.Instance != "" {
			command += " --instance " + r.Instance
		}
		return command
	}
}
