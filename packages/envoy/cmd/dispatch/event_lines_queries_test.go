package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/linequery"
)

type queryAnswers struct {
	in          linequery.Input
	acks, sends []string
}

func (r *eventLinesRig) queryAnswersOf(lines []keptLine) queryAnswers {
	in := linequery.Input{WindowStart: r.started.Add(-time.Minute), WindowEnd: time.Now().Add(time.Minute)}
	for _, line := range lines {
		in.Entries = append(in.Entries, linequery.Entry{Line: line.raw})
	}
	r.run.mu.Lock()
	defer r.run.mu.Unlock()
	return queryAnswers{in: in, acks: r.run.ackRows("ack"), sends: r.run.sendRows(func(routeFact) int { return 1 })}
}

func queries(t *testing.T, want queryAnswers) {
	for _, file := range []struct {
		name string
		want []string
	}{{"durable_acks.sql", want.acks}, {"role_sends.sql", want.sends}} {
		if got := linequery.Run(t, file.name, want.in); !slices.Equal(got, file.want) {
			t.Errorf("%s answers %q, want %q", file.name, got, file.want)
		}
	}
}

func (r *eventLinesRun) ackRows(outcomes ...string) []string {
	counts := map[string]int{}
	for _, fact := range r.acks {
		if slices.Contains(outcomes, fact.outcome) {
			counts[fmt.Sprintf(`{"durable":%q,"subject_family":%q`, fact.durable, fact.family)]++
		}
	}
	var rows []string
	for _, prefix := range slices.Sorted(maps.Keys(counts)) {
		rows = append(rows, fmt.Sprintf(`%s,"acks":%d}`, prefix, counts[prefix]))
	}
	return rows
}

func (r *eventLinesRun) sendRows(sends func(routeFact) int) []string {
	counts := map[string]int{}
	for _, fact := range r.routes {
		counts[fact.role] += sends(fact)
	}
	var rows []string
	for _, role := range slices.Sorted(maps.Keys(counts)) {
		rows = append(rows, fmt.Sprintf(`{"path":"outbox","role":%q,"caller_class":"dispatch","caller":"dispatch","sends":%d}`, role, counts[role]))
	}
	return rows
}

func (r *eventLinesRig) queryControls(t *testing.T, lines []keptLine, want queryAnswers) {
	r.run.mu.Lock()
	answered := len(r.run.acks) > 0
	_, unresponsive := r.run.routes["unresponsive"]
	givenUpCounted := r.run.ackRows("ack", "give_up")
	everyLineCounted := r.run.sendRows(func(fact routeFact) int { return countRoleSends(lines, fact) })
	r.run.mu.Unlock()
	type queryControl struct {
		name, file, from, to string
		want, copied         []string
	}
	var controls []queryControl
	if answered {
		controls = append(controls, queryControl{"the give_up lines counted as acknowledgements", "durable_acks.sql",
			"payload->>'outcome' = 'ack'", "payload->>'outcome' IN ('ack', 'give_up')", want.acks, givenUpCounted})
	}
	if unresponsive {
		controls = append(controls, queryControl{"every outbox line counted", "role_sends.sql",
			"WHEN 'outbox' THEN ['outbox', payload->>'event_id', payload->>'role_route']",
			"WHEN 'outbox' THEN ['line', payload->>'lifetime_id', payload->>'line']", want.sends, everyLineCounted})
	}
	for _, control := range controls {
		t.Run(control.name, func(t *testing.T) {
			if slices.Equal(control.copied, control.want) {
				t.Fatalf("the run's lines give %s the same answer with %s as without, %q, so no copy can tell the rule is there", control.file, control.name, control.want)
			}
			text := linequery.Query(t, control.file)
			if n := strings.Count(text, control.from); n != 1 {
				t.Fatalf("the control's text %q occurs %d times in %s, not once", control.from, n, control.file)
			}
			rows, err := linequery.Rows(t, strings.Replace(text, control.from, control.to, 1), want.in)
			if err != nil {
				t.Fatalf("the copy of %s with %s does not run: %v", control.file, control.name, err)
			}
			if !slices.Equal(rows, control.copied) {
				t.Errorf("the copy of %s with %s answers %q, want %q", control.file, control.name, rows, control.copied)
			}
		})
	}
}
