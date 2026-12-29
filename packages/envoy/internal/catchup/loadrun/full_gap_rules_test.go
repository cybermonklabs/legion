//go:build catchupload

package loadrun

import (
	"strings"
	"testing"
	"time"
)

type fullPlayGap struct {
	session int
	gap     fullGap
}

func TestFullGapCutJudge(t *testing.T) {
	p := newFullPlay(t, 0, 10)
	for range 7 {
		p.store(fullPlayMissing, false)
	}
	p.deal(5000, 2)
	for range 30 {
		p.store(fullPlayMissing, false)
		p.deal(100, 2)
	}
	p.first = 2000
	p.alone(fullPlayMissing + 1)
	p.play(10 * time.Second)
	r := fullRulesRun(t)
	r.sessionOf = p.own
	for _, notice := range p.notices {
		gap := notice.gap
		r.currentRows().row("gaps", r.c.name(notice.session), gap.at, gap.place, gap.gone, gap.first)
	}
	r.judgeGaps("cut", time.Time{}, map[int]int{fullPlayMissing: 7})
	if broken := r.brokenBounds(); len(broken) != 0 {
		t.Errorf("cut notices failed the gap judge: %v", broken)
	}
}

func TestFullGapKinds(t *testing.T) {
	for _, row := range []struct {
		name string
		gaps []fullGap
		want [3]int
	}{
		{"same loss twice", []fullGap{{place: 1, gone: 3, first: 8}, {place: 2, gone: 5, first: 8}}, [3]int{1, 0, 0}},
		{"one ended stretch twice", []fullGap{{place: 1, gone: 3, first: 8}, {place: 3, gone: 7, first: 8}}, [3]int{0, 1, 0}},
		{"next loss ended later", []fullGap{{place: 1, gone: 3, first: 5}, {place: 3, gone: 7, first: 8}}, [3]int{0, 0, 1}},
		{"kept copy at first lowest", []fullGap{{place: 1, gone: 3, first: 5}, {place: 3, gone: 5, first: 8}}, [3]int{0, 0, 1}},
		{"read between losses", []fullGap{{place: 1, gone: 3, first: 8}, {place: 5, gone: 7, first: 8}}, [3]int{0, 0, 1}},
		{"each later notice is judged", []fullGap{{place: 1, gone: 3, first: 5}, {place: 3, gone: 5, first: 8}, {place: 5, gone: 7, first: 8}}, [3]int{0, 1, 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := fullRulesRun(t)
			r.sessionOf = []int32{-1, 1, 0, 1, 0, 1, 0, 1}
			at := time.Now()
			for i, gap := range row.gaps {
				r.currentRows().row("gaps", r.c.name(1), at.Add(time.Duration(i)*time.Millisecond), gap.place, gap.gone, gap.first)
			}
			r.judgeGaps(row.name, at, map[int]int{1: 3})
			labels := []string{"same loss twice", "one ended stretch twice", "true second losses"}
			for i, label := range labels {
				found := false
				for _, check := range r.checks {
					if !strings.HasSuffix(check.What, ": "+label) {
						continue
					}
					found = true
					if check.Got != float64(row.want[i]) || check.Judged != (i != 2) || i != 2 && check.Pass != (row.want[i] == 0) {
						t.Errorf("%s: %+v, want %d and judged %t", label, check, row.want[i], i != 2)
					}
				}
				if !found {
					t.Errorf("no report for %s", label)
				}
			}
		})
	}
}

func TestFullGapPageFirst(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	m := newFullOldMail(100, 100, 100, func(string, string) {})
	m.first = 8
	var got []fullOldAnswer
	answer := func(page fullOldAnswer) { got = append(got, page) }
	w := &fullOldSession{ready: []fullOldCopy{{fullText: fullText{Number: 3}, lost: true}, {fullText: fullText{Number: 9, Before: 3}}}, question: answer}
	m.goesOut(now, w)
	m.first = 12
	w.question = answer
	m.sends(now.Add(time.Second), w)
	if len(got) != 2 {
		t.Fatalf("got %d pages, want the original page and its resend", len(got))
	}
	for _, page := range got {
		if page.Gone != 3 || page.First != 8 || len(page.Texts) != 1 || page.Texts[0].Number != 9 {
			t.Errorf("page %+v, want loss 3 and copy 9 with the original lowest number 8", page)
		}
	}
}

func TestFullDistanceProportion(t *testing.T) {
	for _, row := range []struct {
		name     string
		scale    float64
		often    int
		unjudged int
		missing  int
		what     string
	}{
		{"small wave", 0.005, 2000, 3, 0, "filling"},
		{"small default", 0.005, 0, 0, 3, "filling"},
		{"small proportional override", 0.005, 3, 0, 3, "filling"},
		{"large default", 1, 0, 0, 3, "filling"},
		{"large override", 1, 2000, 0, 3, "filling"},
		{"load with a small wave", 0.005, 2000, 0, 3, "load"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := fullRulesRun(t)
			r.c.Scale, r.c.Often = row.scale, row.often
			r.who = &fullRecipients{groups: []*fullGroup{{share: 0.92}}}
			r.judgeDistances(row.what, fullDistances{c: r.c, copies: 1_000_000})
			if r.unjudged != row.unjudged || len(r.missing) != row.missing || len(r.checks) != 4 {
				t.Errorf("unjudged %d, missing %v, reports %d; want %d, %d and 4", r.unjudged, r.missing, len(r.checks), row.unjudged, row.missing)
			}
		})
	}
}
