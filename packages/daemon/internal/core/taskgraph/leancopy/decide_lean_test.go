//go:build leancopy

package leancopy_test

import (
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
	"Release": taskgraph.Release, "RequestClose": taskgraph.RequestClose,
}

func put(w *leancodec.Writer, v reflect.Value) {
	switch v.Kind() {
	case reflect.Bool:
		w.Bool(v.Bool())
	case reflect.String:
		w.String(v.String())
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

func copyDecides(issue taskgraph.Issue) ([]taskgraph.Action, error) {
	var w leancodec.Writer
	put(&w, reflect.ValueOf(issue))
	answer, err := leancopy.TaskGraph.RoundTrip(0, w.Bytes())
	if err != nil {
		return nil, fmt.Errorf("the copy does not read the fields of this issue: %w", err)
	}
	r := leancodec.NewReader(answer)
	actions := leancodec.ReadList(r, func(r *leancodec.Reader) taskgraph.Action {
		return taskgraph.Action{Kind: kinds[r.String()], Task: r.String(), Attempt: r.String()}
	})
	return actions, r.Done()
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
				if !slices.Equal(actions, lean) {
					err = fmt.Errorf("%+v: Go decides %+v and the copy %+v", issue, actions, lean)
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
	case reflect.Struct:
		for i := range v.NumField() {
			fill(v.Field(i), draw)
		}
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
// which hold each slot over the values that Decide tells apart, and for drawn issues with up to five
// slots and selected tasks. Each planted change of Decide makes the two differ.
func TestDecideAgreesWithLean(t *testing.T) {
	requireLean(t)
	for name, issues := range map[string]iter.Seq[[]taskgraph.Issue]{"small": smallIssues, "drawn": drawnIssues} {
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
	} {
		t.Run(planted.name, func(t *testing.T) {
			compared, _, err := firstDifference(planted.decide, smallIssues)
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
