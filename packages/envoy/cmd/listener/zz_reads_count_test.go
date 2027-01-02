package main

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

func TestZZCountOfReads(t *testing.T) {
	for _, where := range []string{"listener", "service"} {
		t.Run(where, func(t *testing.T) {
			rest := onListener()
			if where == "service" {
				rest = onService()
			}
			rig := newSidesRig(t, onListener(sidesSmall), rest)
			token, sender := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
			calls := make(chan *natsgo.Msg, 4096)
			sub, err := rig.admin.ChanSubscribe("$JS.API.>", calls)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = sub.Unsubscribe() }()
			flush := func() {
				if err := rig.admin.Flush(); err != nil {
					t.Fatal(err)
				}
			}
			count := func(what string, do func()) {
				time.Sleep(700 * time.Millisecond)
				flush()
				for len(calls) > 0 {
					<-calls
				}
				do()
				time.Sleep(50 * time.Millisecond)
				flush()
				found, total := map[string]int{}, 0
				for len(calls) > 0 {
					call := <-calls
					by, _, _ := strings.Cut(strings.TrimPrefix(call.Reply, "_INBOX"), ".")
					found[fmt.Sprintf("%s|%s|%s", call.Subject, by, strings.TrimSpace(string(call.Data)))]++
					total++
				}
				lines := []string{}
				for name, times := range found {
					lines = append(lines, fmt.Sprintf("    %dx %s", times, name))
				}
				slices.Sort(lines)
				fmt.Printf("COUNT %s/%s: %d\n%s\n", where, what, total, strings.Join(lines, "\n"))
			}
			count("idle", func() {})
			count("heartbeat without a role", func() { rig.heartbeat(t, token, sidesHolder, "epoch-1") })
			rig.takes(t, token, sidesHolder, sidesRole)
			count("heartbeat with one role", func() { rig.heartbeat(t, token, sidesHolder, "epoch-1") })
			for i := range 4 {
				rig.takes(t, token, sidesHolder, fmt.Sprintf("%s-more-%d", sidesRole, i))
			}
			count("heartbeat with five roles", func() { rig.heartbeat(t, token, sidesHolder, "epoch-1") })
			count("send", func() {
				requireStatus(t, rig.publish(t, sender, sidesOther, sidesRole, "counted"), http.StatusOK, "the send")
			})
		})
	}
}
