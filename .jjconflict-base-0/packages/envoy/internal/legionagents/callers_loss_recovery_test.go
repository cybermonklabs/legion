package legionagents_test

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each caller answers the loss before reconnect. A later request reads the write that
// landed despite its lost acknowledgement and completes any missing index writes.
func TestEveryAgentBucketCallLostWithItsConnectionRecoversOnTheNextRequest(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"Project", "PutProject", "read", "claim create", "claim update", "putIndexKeys"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hold := testnats.StartReplyHold(t, testnats.URL(t))
			t.Cleanup(hold.Restore)
			client, err := bus.Connect([]string{hold.URL()}, bus.WithReconnectWait(10*time.Millisecond))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			giveUp, _ := testwait.GiveUpAt(t)
			s, err := legionagents.Open(testwait.Context(t), client.Connection(), legionagents.WithReplicas(1), legionagents.WithReadWait(time.Until(giveUp)))
			if err != nil {
				t.Fatal(err)
			}
			ctx := testwait.Context(t)
			entry := agent("infra", "INFRA-8447", "tester", "ses_caller_loss", "2026-10-26T03:15:00Z")
			project := legionagents.Project{Answering: true, UpdatedAt: entry.StartedAt}
			put := func() error { _, err := s.PutAll(ctx, []legionagents.Entry{entry}); return err }
			read := func() error { _, err := s.Get(ctx, entry.SessionID); return err }
			prefix := "$KV." + bus.LegionAgentBucket + "."
			var call func() error
			switch name {
			case "Project", "PutProject":
				if _, err := s.PutProject(ctx, "infra", project); err != nil {
					t.Fatal(err)
				}
				if name == "Project" {
					prefix = "$JS.API.DIRECT.GET.KV_" + bus.LegionAgentBucket + "." + prefix
					call = func() error { _, _, err := s.Project(ctx, "infra"); return err }
				} else {
					call = func() error { _, err := s.PutProject(ctx, "infra", project); return err }
				}
				prefix += "project.infra"
			case "read", "claim update":
				if err := put(); err != nil {
					t.Fatal(err)
				}
				call = put
				if name == "read" {
					prefix = "$JS.API.DIRECT.GET.KV_" + bus.LegionAgentBucket + "." + prefix
					call = read
				}
				prefix += "session." + entry.SessionID
			case "claim create":
				prefix += "session." + entry.SessionID
				call = put
			case "putIndexKeys":
				prefix += "role."
				call = put
			}
			held := hold.Hold(prefix)
			answered := make(chan error, 1)
			go func() { answered <- call() }()
			testwait.Until(t, "a reply withheld on "+prefix, func() (bool, bool) {
				select {
				case <-held.Withheld():
					return true, true
				case err := <-answered:
					t.Fatalf("call returned before its reply was held: %v", err)
				default:
				}
				return false, false
			})
			hold.Cut()
			if err := testwait.Receive(t, "the caller to answer while reconnects are refused", answered); !errors.Is(err, bus.ErrRequestLostWithConnection) {
				t.Fatalf("caller answered %v, want the connection loss", err)
			}
			hold.Restore()
			testwait.Until(t, "the agent client to reconnect", func() (string, bool) {
				return client.Connection().Status().String(), client.Connection().IsConnected()
			})
			if name == "Project" || name == "PutProject" {
				if got, found, err := s.Project(ctx, "infra"); err != nil || !found || got != project {
					t.Fatalf("next project read = %+v, %v, %v; want %+v", got, found, err, project)
				}
			} else {
				if err := put(); err != nil {
					t.Fatalf("next write: %v", err)
				}
				if got, err := s.Get(ctx, entry.SessionID); err != nil || got.SessionID != entry.SessionID || got.RecordedAt == "" {
					t.Fatalf("next read = %+v, %v; want the recorded session", got, err)
				}
				for _, list := range []func() ([]legionagents.Agent, error){
					func() ([]legionagents.Agent, error) { return s.ByRoleToken(ctx, entry.RoleToken) },
					func() ([]legionagents.Agent, error) { return s.ByIssue(ctx, entry.Issue) },
				} {
					if got, err := list(); err != nil || len(got) != 1 || got[0].SessionID != entry.SessionID {
						t.Fatalf("repaired index = %+v, %v; want the session", got, err)
					}
				}
			}
		})
	}
}
