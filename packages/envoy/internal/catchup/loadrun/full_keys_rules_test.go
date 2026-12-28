//go:build catchupload

package loadrun

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

// TestFullOwnSlices takes the owner keys from a store that answers none until each of those that go together has come, and
// that of slice 1 later than all others. A key that goes alone is answered after a while, in which no other may come.
func TestFullOwnSlices(t *testing.T) {
	const count = 4
	for _, row := range []struct {
		name              string
		together, refused bool
	}{
		{"one after the other", false, false},
		{"together", true, false},
		{"one after the other, and one is refused", false, true},
		{"together, and one is refused", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := fullRulesConfig()
			c.Slices, c.KeysTogether = count, row.together
			nc := fullRulesConn(t, fullRulesServer(t, false))
			w := fullRulesWriter(t, c, nc, t.TempDir(), "writer02")
			slice := func(subject string) int { return must(strconv.Atoi(strings.TrimPrefix(subject, "fan.o."))) }
			must(nc.Subscribe("$JS.API.STREAM.MSG.GET."+fullFanout, func(msg *natsgo.Msg) {
				var asked struct {
					Last string `json:"last_by_subj"`
				}
				must(0, json.Unmarshal(msg.Data, &asked))
				_ = msg.Respond(encodePlain(map[string]any{"message": map[string]any{"seq": 40 + slice(asked.Last), "data": encodePlain(fullOwner{"writer01", 1})}}))
			}))
			var mu sync.Mutex
			var open []*natsgo.Msg
			most, answered := 0, 0
			answer := func(msg *natsgo.Msg) {
				mu.Lock()
				defer mu.Unlock()
				i := slice(msg.Subject)
				said := map[string]any{"seq": 100 + i}
				if got := msg.Header.Get(natsgo.ExpectedLastSubjSeqHdr); got != strconv.Itoa(40+i) || row.refused && i == 1 {
					said = map[string]any{"error": plainAPIError{400, fullWrongLast, "wrong last sequence: 41, on the condition " + got}}
				}
				answered++
				open = open[1:]
				_ = msg.Respond(encodePlain(said))
			}
			must(nc.Subscribe("fan.o.*", func(msg *natsgo.Msg) {
				mu.Lock()
				defer mu.Unlock()
				open = append(open, msg)
				most = max(most, len(open))
				switch {
				case !row.together:
					time.AfterFunc(50*time.Millisecond, func() { answer(msg) })
				case len(open) == count:
					for _, msg := range open {
						var late time.Duration
						if slice(msg.Subject) == 1 {
							late = 200 * time.Millisecond
						}
						time.AfterFunc(late, func() { answer(msg) })
					}
				}
			}))
			must(0, nc.Flush())
			ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
			defer stop()
			owned, err := w.ownSlices(ctx, 2)
			mu.Lock()
			defer mu.Unlock()
			if refusal := fullRefusal(err); (err != nil) != row.refused || row.refused && refusal != fullWrongLast {
				t.Errorf("the owner keys are taken with %v", err)
			}
			if want := map[bool]int{false: 1, true: count}[row.together]; most != want {
				t.Errorf("%d owner keys were under way at once, want %d", most, want)
			}
			if row.refused {
				return
			}
			if answered != count {
				t.Errorf("the slices are owned after %d answers, want %d", answered, count)
			}
			for i, slice := range owned {
				if slice.number != i || slice.revision != uint64(100+i) {
					t.Errorf("slice %d is owned as %d with revision %d, want %d", i, slice.number, slice.revision, 100+i)
				}
			}
		})
	}
}
