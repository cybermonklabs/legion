package leancopy

import (
	"math"
	"math/rand/v2"
	"reflect"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core/delivery"
)

// Types holds one value of each type of the delivery core; its index is the type number of
// Cores/Delivery/Link.lean's roundtrip.
var Types = []any{
	delivery.Obs{}, delivery.RoleEntry{}, delivery.Facts{}, delivery.Work{}, delivery.Session{},
	delivery.Assignment{}, delivery.Invocation{}, delivery.Task{}, delivery.Attempt{}, delivery.Notice{},
	delivery.Owed{}, delivery.Pending{}, delivery.State{}, delivery.RoleBound{}, delivery.Limits{},
	delivery.TaskReady{}, delivery.Withdrawn{}, delivery.NoticeReady{}, delivery.CompactAsked{},
	delivery.Connected{}, delivery.Turn{}, delivery.Background{}, delivery.PromptResult{},
	delivery.LateRefusal{}, delivery.TurnOutcome{}, delivery.NoticeShown{}, delivery.Rendered{},
	delivery.Prepared{}, delivery.PromptAnswer{}, delivery.AgentState{}, delivery.Published{}, delivery.Up{},
	delivery.Down{}, delivery.AgentFacts{}, delivery.Event{}, delivery.TaskInvocation{}, delivery.Prepare{},
	delivery.Prompt{}, delivery.AgentLaunch{}, delivery.Compact{}, delivery.Publish{}, delivery.TaskEnded{},
	delivery.NoticeCarried{}, delivery.Need{}, delivery.ReplaceAsked{}, delivery.Fail{}, delivery.WaitEnded{},
	delivery.Effect{}, delivery.WorkPoint{}, []delivery.Effect(nil),
}

// The Lean reader takes only UTF-8, so every string is one of these.
var words = []string{"", "a", "task_ready", "T1", "é", "日本", "#1", strings.Repeat("x", 200)}

var edges = []int64{0, 1, -1, 127, 128, math.MaxInt64, math.MinInt64, math.MaxInt64 - 3}

// Values are n values of like's type, every field and every list element filled at random from
// seed; a list is nil or holds one or two elements.
func Values(n int, seed uint64, like any) []any {
	r := rand.New(rand.NewPCG(seed, 0))
	out := make([]any, n)
	for i := range out {
		out[i] = fill(r, reflect.TypeOf(like)).Interface()
	}
	return out
}

func fill(r *rand.Rand, t reflect.Type) reflect.Value {
	v := reflect.New(t).Elem()
	switch t.Kind() {
	case reflect.Int64:
		if r.IntN(2) == 0 {
			v.SetInt(edges[r.IntN(len(edges))])
		} else {
			v.SetInt(int64(r.Uint64()))
		}
	case reflect.Bool:
		v.SetBool(r.IntN(2) == 0)
	case reflect.String:
		v.SetString(words[r.IntN(len(words))])
	case reflect.Slice:
		if n := r.IntN(3); n > 0 {
			s := reflect.MakeSlice(t, n, n)
			for i := range n {
				s.Index(i).Set(fill(r, t.Elem()))
			}
			v.Set(s)
		}
	case reflect.Struct:
		for i := range t.NumField() {
			v.Field(i).Set(fill(r, t.Field(i).Type))
		}
	}
	return v
}
