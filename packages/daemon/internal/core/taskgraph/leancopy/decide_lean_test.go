//go:build leancopy

package leancopy_test

import (
	"bytes"
	"cmp"
	"fmt"
	"iter"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/lean/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/lean/leanlink"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph/leancopy"
)

type decideFunc func(taskgraph.Issue) []taskgraph.Action

var kinds = map[string]taskgraph.ActionKind{
	"SelectDefault": taskgraph.SelectDefault, "Launch": taskgraph.Launch,
	"Release": taskgraph.Release, "RequestClose": taskgraph.RequestClose, "Return": taskgraph.Return,
}

func put(w *leancodec.Writer, v reflect.Value) {
	switch v.Kind() {
	case reflect.Bool:
		w.Bool(v.Bool())
	case reflect.Uint8:
		w.Len(int(v.Uint()))
	case reflect.String:
		w.String(v.String())
	case reflect.Pointer:
		w.Bool(!v.IsNil())
		if !v.IsNil() {
			put(w, v.Elem())
		}
	case reflect.Map:
		keys := v.MapKeys()
		slices.SortFunc(keys, func(a, b reflect.Value) int { return cmp.Compare(a.String(), b.String()) })
		w.Len(len(keys))
		for _, key := range keys {
			put(w, key)
			put(w, v.MapIndex(key))
		}
	case reflect.Slice:
		w.Len(v.Len())
		for i := range v.Len() {
			put(w, v.Index(i))
		}
	case reflect.Struct:
		for i := range v.NumField() {
			put(w, v.Field(i))
		}
	default:
		panic(fmt.Sprintf("the Lean copy has no value of Go type %s", v.Type()))
	}
}

func encoded(v any) []byte {
	var w leancodec.Writer
	put(&w, reflect.ValueOf(v))
	return w.Bytes()
}

func readStrings(r *leancodec.Reader) []string {
	return leancodec.ReadList(r, (*leancodec.Reader).String)
}

func copyDecides(issue taskgraph.Issue) ([]taskgraph.Action, error) {
	answer, err := leancopy.TaskGraph.RoundTrip(0, encoded(issue))
	if err != nil {
		return nil, fmt.Errorf("the copy does not read the fields of this issue: %w", err)
	}
	r := leancodec.NewReader(answer)
	actions := leancodec.ReadList(r, func(r *leancodec.Reader) taskgraph.Action {
		action := taskgraph.Action{Kind: kinds[r.String()], Task: r.String(), Attempt: r.String()}
		if r.Bool() {
			action.Retry = &taskgraph.Retry{Round: r.String(), Findings: readStrings(r), CI: readStrings(r)}
		}
		return action
	})
	return actions, r.Done()
}

func shown(actions []taskgraph.Action) string {
	texts := make([]string, len(actions))
	for i, action := range actions {
		retry := action.Retry
		action.Retry = nil
		texts[i] = fmt.Sprintf("%+v", action)
		if retry != nil {
			texts[i] += fmt.Sprintf(" for %+v", *retry)
		}
	}
	return fmt.Sprint(texts)
}

func firstDifference(decide decideFunc, groups iter.Seq[[]taskgraph.Issue]) (compared int, seen map[taskgraph.ActionKind]int, err error) {
	seen = make(map[taskgraph.ActionKind]int)
	for issues := range groups {
		leanlink.Batch("task graph comparison", func() {
			for _, issue := range issues {
				var lean []taskgraph.Action
				if lean, err = copyDecides(issue); err != nil {
					err = fmt.Errorf("%+v: %w", issue, err)
					return
				}
				actions := decide(issue)
				if !bytes.Equal(encoded(actions), encoded(lean)) {
					err = fmt.Errorf("%+v: Go decides %s and the copy %s", issue, shown(actions), shown(lean))
					return
				}
				for _, action := range actions {
					seen[action.Kind]++
				}
				compared++
			}
		})
		if err != nil {
			break
		}
	}
	return compared, seen, err
}

func everyFlag[T any](values ...T) []T {
	for i := range reflect.TypeFor[T]().NumField() {
		if reflect.TypeFor[T]().Field(i).Type.Kind() != reflect.Bool {
			continue
		}
		for _, v := range slices.Clone(values) {
			reflect.ValueOf(&v).Elem().Field(i).SetBool(true)
			values = append(values, v)
		}
	}
	return values
}

func smallIssues(yield func([]taskgraph.Issue) bool) {
	var slots []taskgraph.Slot
	for _, key := range []string{"", "a"} {
		for _, role := range []string{"tester", "retro"} {
			for _, team := range []string{"", "ours", "theirs"} {
				slots = append(slots, taskgraph.Slot{Key: key, Role: role, TeamRun: team, Attempt: "1"})
			}
		}
	}
	slots = everyFlag(slots...)
	lists := [][]taskgraph.Slot{nil}
	for _, slot := range slots {
		lists = append(lists, []taskgraph.Slot{slot})
	}
	var pairs [][]taskgraph.Slot
	for _, first := range everyFlag(taskgraph.Slot{Key: "a", TeamRun: "ours", Attempt: "1"}) {
		for _, second := range []taskgraph.Slot{
			{Key: "b", TeamRun: "ours", Attempt: "2", LaunchReady: true},
			{Key: "b", TeamRun: "ours", Attempt: "2", Cancelled: true},
		} {
			pairs = append(pairs, []taskgraph.Slot{first, second}, []taskgraph.Slot{second, first})
		}
	}
	var works [][]taskgraph.TaskSettlement
	for _, first := range everyFlag(taskgraph.TaskSettlement{}) {
		works = append(works, []taskgraph.TaskSettlement{first})
		for _, second := range everyFlag(taskgraph.TaskSettlement{}) {
			works = append(works, []taskgraph.TaskSettlement{first, second})
		}
	}
	for _, issue := range everyFlag(taskgraph.Issue{}, taskgraph.Issue{TeamRun: "ours"}) {
		var group []taskgraph.Issue
		add := func(slots []taskgraph.Slot, work []taskgraph.TaskSettlement) {
			issue.Slots, issue.SelectedWork = slots, work
			group = append(group, issue)
		}
		for _, slots := range slices.Concat(lists, pairs) {
			add(slots, nil)
			add(slots, []taskgraph.TaskSettlement{{Finished: true}})
		}
		for _, work := range works {
			add(nil, work)
		}
		if !yield(group) {
			return
		}
	}
}

func returnIssues(yield func([]taskgraph.Issue) bool) {
	running := taskgraph.Issue{
		Runnable: true, Admitted: true, Selected: true, TeamRun: "ours",
		Slots:        []taskgraph.Slot{{Key: "a", TeamRun: "ours", Attempt: "1", LaunchReady: true}},
		SelectedWork: []taskgraph.TaskSettlement{{Finished: true}},
	}
	stands := taskgraph.FailureAttempt{Receipt: "result", Current: true}
	failed := taskgraph.FailureAttempt{Receipt: "finding", Decision: "fail", Failed: []string{"1"}}
	named := taskgraph.FailureRound{ID: "round", Members: []string{"m"}, Failed: []string{"1"}, Reports: []string{"finding"}}
	group := []taskgraph.Issue{running}
	add := func(round taskgraph.FailureRound, attempts map[string]taskgraph.FailureAttempt) {
		for _, failures := range []map[string][]string{nil, {"1": {"build"}}} {
			issue := running
			issue.FailureAttempts = attempts
			issue.FailureRounds = []taskgraph.FailureRound{round}
			issue.CIFailures = failures
			group = append(group, issue)
		}
	}
	for _, result := range everyFlag(taskgraph.FailureAttempt{}, taskgraph.FailureAttempt{Receipt: "result"}) {
		add(named, map[string]taskgraph.FailureAttempt{"1": result, "m": failed})
	}
	if !yield(group) {
		return
	}
	var rounds []taskgraph.FailureRound
	for _, id := range []string{"", "round"} {
		for _, members := range [][]string{{"m"}, {"m", "unknown"}, {"m", "next"}} {
			for _, names := range [][]string{nil, {"1"}} {
				for _, reports := range [][]string{nil, {"finding"}} {
					for _, released := range [][]string{nil, {"m"}, {"m", "next"}} {
						rounds = append(rounds, taskgraph.FailureRound{ID: id, Members: members, Failed: names, Reports: reports, Released: released})
					}
				}
			}
		}
	}
	for _, round := range everyFlag(rounds...) {
		group = nil
		for _, receipt := range []string{"", "finding"} {
			for _, decision := range []string{"pass", "fail", "waiting"} {
				for _, next := range []string{"", "next"} {
					for _, names := range [][]string{nil, {"1"}} {
						for _, member := range []taskgraph.FailureAttempt{{}, {Excused: true}, {LeftHead: true}} {
							member.Receipt, member.Decision, member.Selected, member.Failed = receipt, decision, next, names
							add(round, map[string]taskgraph.FailureAttempt{"1": stands, "m": member})
							if slices.Contains(round.Members, "next") {
								add(round, map[string]taskgraph.FailureAttempt{"1": stands, "m": member, "next": failed})
							}
						}
					}
				}
			}
		}
		if !yield(group) {
			return
		}
	}
}

func fill(v reflect.Value, draw func(n int) int) {
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(draw(2) == 1)
	case reflect.String:
		v.SetString([]string{"", "a", "b", "retro", "ours", "père"}[draw(6)])
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), draw(6), 6))
		for i := range v.Len() {
			fill(v.Index(i), draw)
		}
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
		for range draw(6) {
			key, value := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
			fill(key, draw)
			fill(value, draw)
			v.SetMapIndex(key, value)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).Name == "Decision" {
				v.Field(i).SetString([]string{"", "pass", "fail", "waiting"}[draw(4)])
				continue
			}
			fill(v.Field(i), draw)
		}
	default:
		panic(fmt.Sprintf("no value is drawn for Go type %s", v.Type()))
	}
}

func drawnIssue(draw func(n int) int) (issue taskgraph.Issue) {
	fill(reflect.ValueOf(&issue).Elem(), draw)
	return issue
}

func drawnIssues(yield func([]taskgraph.Issue) bool) {
	draw := rand.New(rand.NewPCG(6532, 1)).IntN
	for range 100 {
		group := make([]taskgraph.Issue, 1000)
		for i := range group {
			group[i] = drawnIssue(draw)
		}
		if !yield(group) {
			return
		}
	}
}

func drawnReturns(yield func([]taskgraph.Issue) bool) {
	draw := rand.New(rand.NewPCG(6532, 2)).IntN
	for range 100 {
		group := make([]taskgraph.Issue, 1000)
		for i := range group {
			issue := taskgraph.Issue{
				Runnable: true, Admitted: true, Selected: true, TeamRun: "ours",
				Slots: []taskgraph.Slot{
					{Key: "a", TeamRun: "ours", Attempt: "a"},
					{Key: "b", TeamRun: "ours", Attempt: "b", LaunchReady: true},
				},
				SelectedWork: []taskgraph.TaskSettlement{{Finished: true}},
			}
			fill(reflect.ValueOf(&issue.FailureRounds).Elem(), draw)
			fill(reflect.ValueOf(&issue.FailureAttempts).Elem(), draw)
			fill(reflect.ValueOf(&issue.CIFailures).Elem(), draw)
			for _, slot := range issue.Slots {
				result := issue.FailureAttempts[slot.Attempt]
				result.Current, result.Delivered, result.ReturnHeld, result.InputsChanged = true, false, false, false
				result.Receipt = cmp.Or(result.Receipt, slot.Attempt)
				issue.FailureAttempts[slot.Attempt] = result
			}
			group[i] = issue
		}
		if !yield(group) {
			return
		}
	}
}

func each(sources ...iter.Seq[[]taskgraph.Issue]) iter.Seq[[]taskgraph.Issue] {
	return func(yield func([]taskgraph.Issue) bool) {
		for _, source := range sources {
			for group := range source {
				if !yield(group) {
					return
				}
			}
		}
	}
}

func requireLean(tb testing.TB) {
	tb.Helper()
	if leanlink.Available {
		return
	}
	if leanlink.Expected() {
		tb.Fatal("no Lean copy is linked, though this run expects one: build with the tags leancopy and cgo and the entry's archive, as the entry test does")
	}
	tb.Skip("built without the tags leancopy and cgo: no Lean copy is linked")
}

// Decide and its Lean copy give the same actions in the same order for the issues of smallIssues,
// which hold each slot over the values that Decide tells apart, for those of returnIssues, which hold one
// result that may go back over its own facts and those of a round that names it, and for drawn issues with
// up to five of each list and up to six attempts. Each planted change of Decide makes the two differ.
func TestDecideAgreesWithLean(t *testing.T) {
	requireLean(t)
	for name, issues := range map[string]iter.Seq[[]taskgraph.Issue]{
		"small": each(smallIssues, returnIssues), "drawn": each(drawnIssues, drawnReturns),
	} {
		compared, seen, err := firstDifference(taskgraph.Decide, issues)
		if err != nil {
			t.Fatal(err)
		}
		for kind, action := range kinds {
			if seen[action] == 0 {
				t.Errorf("no %s issue reached %s, so the comparison says nothing of it", name, kind)
			}
		}
		t.Logf("%d %s issues decided alike, with %v actions of each kind", compared, name, seen)
	}
	for _, planted := range []struct {
		name   string
		decide decideFunc
	}{
		{"launches go before releases", func(issue taskgraph.Issue) []taskgraph.Action {
			actions := taskgraph.Decide(issue)
			slices.SortStableFunc(actions, func(a, b taskgraph.Action) int { return cmp.Compare(a.Kind, b.Kind) })
			return actions
		}},
		{"no close beside another action", func(issue taskgraph.Issue) []taskgraph.Action {
			actions := taskgraph.Decide(issue)
			if n := len(actions); n > 1 && actions[n-1].Kind == taskgraph.RequestClose {
				return actions[:n-1]
			}
			return actions
		}},
		{"a return is a launch", func(issue taskgraph.Issue) []taskgraph.Action {
			actions := taskgraph.Decide(issue)
			for i := range actions {
				if actions[i].Kind == taskgraph.Return {
					actions[i].Kind, actions[i].Retry = taskgraph.Launch, nil
				}
			}
			return actions
		}},
	} {
		t.Run(planted.name, func(t *testing.T) {
			compared, _, err := firstDifference(planted.decide, each(returnIssues, smallIssues))
			if err == nil {
				t.Fatalf("the planted change agrees with the copy on all %d small issues", compared)
			}
			t.Logf("the comparison failed as planted: %v", err)
		})
	}
}

func FuzzDecideAgreesWithLean(f *testing.F) {
	f.Fuzz(func(t *testing.T, input []byte) {
		requireLean(t)
		defer func() {
			if t.Failed() {
				t.Logf("leancopy fuzz input: []byte(%q)", input)
			}
		}()
		rest := input
		issue := drawnIssue(func(n int) int {
			if len(rest) == 0 {
				return 0
			}
			v := int(rest[0]) % n
			rest = rest[1:]
			return v
		})
		if _, _, err := firstDifference(taskgraph.Decide, slices.Values([][]taskgraph.Issue{{issue}})); err != nil {
			t.Fatal(err)
		}
	})
}
