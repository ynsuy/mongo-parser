package classify

import (
	"sort"
	"time"

	"github.com/ynsuy/mongo-parser/internal/label"
)

// Match is one classifier found true for one node.
type Match struct {
	Name   string `json:"name"`
	Title  string `json:"title"`
	Doc    string `json:"doc"`
	Source string `json:"source"`
	// Together is when every one of the classifier's conditions held at the same time. A
	// classifier is a statement about a combination, so without this the match would be no more
	// than each label's own worst moment, whenever that was.
	Together Window `json:"together"`
	// Because is which label, and instance when it has one, met each of the classifier's
	// conditions, and at what.
	Because []Evidence `json:"because"`
}

// Window is the minutes every condition of a match held at once: the first and the last of them,
// and how many there were. The minutes need not run unbroken between From and To; Minutes says how
// many of them there were.
type Window struct {
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	Minutes int       `json:"minutes"`
}

// Evidence is the label that met one of a classifier's conditions, and how: the window it was read
// over travels with it, so the match does not have to be read beside the label a second time to
// know when, or how far past its usual level.
type Evidence struct {
	Label    string `json:"label"`
	Instance string `json:"instance,omitempty"`
	Unit     string `json:"unit"`
	Band     string `json:"band"`
	// Usual is the label's own median minute over the window it was read, and P95 its 95th
	// percentile minute; Peak is its worst minute, and PeakAt when.
	Usual  float64   `json:"usual"`
	P95    float64   `json:"p95"`
	Peak   float64   `json:"peak"`
	PeakAt time.Time `json:"peak_at"`
	// Together is this label's worst minute among the minutes every condition held at once, and
	// TogetherAt when. It is the reading that supports the match; Peak is the label's own worst
	// minute anywhere in the window, which may be another moment entirely.
	Together   float64   `json:"together"`
	TogetherAt time.Time `json:"together_at"`
	// Next is the command that opens this label up, filled in by whoever has the bundle path and
	// the flags; empty until then.
	Next string `json:"next,omitempty"`
}

// Classify finds every classifier that matches, node by node: every one of its conditions met at
// once, on the same instance when the conditions name instanced labels — disk.busy and disk.await
// must agree on which disk, not each pick whichever device suits it.
func Classify(results []label.Result) []Match {
	bySource := map[string][]label.Result{}
	order := make([]string, 0, 8)
	for _, r := range results {
		if bySource[r.Source] == nil {
			order = append(order, r.Source)
		}
		bySource[r.Source] = append(bySource[r.Source], r)
	}
	out := make([]Match, 0, 8)
	for _, source := range order {
		for _, c := range Classifiers {
			for _, m := range evaluate(c, bySource[source]) {
				m.Source = source
				out = append(out, m)
			}
		}
	}
	return out
}

// evaluate is every way a classifier matches a node: once for each instance that satisfies every
// instanced condition together, or once, instance-less, when none of its conditions are instanced.
// Two disks that are each, on their own, the whole pattern are two matches, not one blended from
// both.
//
// "Together" is the whole of what a classifier claims, so the conditions must also have held in the
// same minutes. A disk busy during the night's backup and a CPU in I/O wait at noon are two
// readings of one node, not the pattern the classifier names, and before the minutes were compared
// they matched it.
func evaluate(c Classifier, node []label.Result) []Match {
	instances := candidateInstances(c, node)
	if len(instances) == 0 {
		instances = []string{""}
	}
	out := make([]Match, 0, 1)
	for _, instance := range instances {
		picks := make([]pick, 0, len(c.When))
		ok := true
		for _, w := range c.When {
			p, found := worstMeeting(node, w, instance)
			if !found {
				ok = false
				break
			}
			picks = append(picks, p)
		}
		if !ok {
			continue
		}
		moments := shared(picks)
		if len(moments) == 0 {
			continue
		}
		because := make([]Evidence, 0, len(picks))
		for _, p := range picks {
			because = append(because, p.evidence(moments))
		}
		out = append(out, Match{Name: c.Name, Title: c.Title, Doc: c.Doc,
			Together: Window{From: time.Unix(moments[0], 0).UTC(),
				To: time.Unix(moments[len(moments)-1], 0).UTC(), Minutes: len(moments)},
			Because: because})
	}
	return out
}

// pick is the result chosen for one condition, with the minutes it met that condition in.
type pick struct {
	result  label.Result
	meeting map[int64]float64
}

// shared is every minute in which all of the picks met their conditions, in order. Labels are
// folded into the same minutes by the same clock, so two of them elevated in one event are
// elevated in the same minutes; nothing is allowed either side of a minute, because a minute of
// one label beside the next minute of another is how a night's backup and a noon load come to be
// read as one pattern.
func shared(picks []pick) []int64 {
	if len(picks) == 0 {
		return nil
	}
	out := make([]int64, 0, 8)
	for at := range picks[0].meeting {
		together := true
		for _, p := range picks[1:] {
			if _, met := p.meeting[at]; !met {
				together = false
				break
			}
		}
		if together {
			out = append(out, at)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// evidence is what this pick says about the match: its own levels over the whole window, and its
// worst reading among the minutes every condition held at once.
func (p pick) evidence(moments []int64) Evidence {
	r, lowest := p.result, p.result.Rule().Direction == "down"
	e := Evidence{Label: r.Label, Instance: r.Instance, Unit: r.Unit,
		Usual: r.Typical, P95: r.P95, Peak: r.Peak, PeakAt: r.PeakAt}
	e.Band, _ = r.Rule().Strongest(r.Peak)
	first := true
	for _, at := range moments {
		v, met := p.meeting[at]
		if !met {
			continue
		}
		if first || (lowest && v < e.Together) || (!lowest && v > e.Together) {
			e.Together, e.TogetherAt, first = v, time.Unix(at, 0).UTC(), false
		}
	}
	if !first {
		// The band the match rests on is the one the shared minutes reached, not the one the
		// label's own worst minute, somewhere else in the window, reached.
		e.Band, _ = r.Rule().Strongest(e.Together)
	}
	return e
}

// candidateInstances is every instance worth trying a classifier's conditions against: every
// distinct instance among the results of the labels it names. Empty when none of them have
// instances of their own.
func candidateInstances(c Classifier, node []label.Result) []string {
	names := make(map[string]bool, len(c.When))
	for _, w := range c.When {
		names[w.Label] = true
	}
	seen := map[string]bool{}
	out := make([]string, 0, 4)
	for _, r := range node {
		if names[r.Label] && r.Instance != "" && !seen[r.Instance] {
			seen[r.Instance] = true
			out = append(out, r.Instance)
		}
	}
	return out
}

// worstMeeting is the result of the condition's label that meets it most, when any does: the
// highest peak, or the lowest for a label whose trouble is a low value. instance, when set, is the
// only instance considered; a label with no instances of its own is read regardless of it.
func worstMeeting(node []label.Result, w Condition, instance string) (pick, bool) {
	var best *label.Result
	for i := range node {
		r := &node[i]
		if r.Label != w.Label || !r.Rule().AtLeast(r.Peak, w.AtLeast) {
			continue
		}
		if r.Instance != "" && instance != "" && r.Instance != instance {
			continue
		}
		if best == nil || moreExtreme(*r, *best) {
			best = r
		}
	}
	if best == nil {
		return pick{}, false
	}
	return pick{result: *best, meeting: meetingMinutes(*best, w.AtLeast)}, true
}

// meetingMinutes is every minute the result spent at or past the band, by the Unix second the
// minute began, with what it read.
func meetingMinutes(r label.Result, band string) map[int64]float64 {
	rule := r.Rule()
	out := make(map[int64]float64, 16)
	for _, m := range r.MinuteSeries() {
		if v := m.Value(rule); rule.AtLeast(v, band) {
			out[m.At.Unix()] = v
		}
	}
	return out
}

func moreExtreme(a, b label.Result) bool {
	if a.Rule().Direction == "down" {
		return a.Peak < b.Peak
	}
	return a.Peak > b.Peak
}
