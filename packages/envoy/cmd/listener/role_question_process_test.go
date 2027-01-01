package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestABuiltListenerAnswersTheRoleServicesQuestionsForADaemonAndDispatch(t *testing.T) {
	t.Parallel()
	const machine, role = "question-process", "legion-infra-infra-31-reviewer"
	hub := startPassHub(t, "listener/"+machine+"/*", passRoleService)
	if err := bustest.Provision(hub.Admin(t), 1); err != nil {
		t.Fatal(err)
	}
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), hub.URL(), machine,
		bus.ServiceTokenFileEnvVar+"="+hub.credential(t, "listener/"+machine+"/*"), bus.AllowRemoteEnvVar+"=1")
	listener.waitHealthy(t)
	listener.WaitForOutput(t, `"msg":"role question subscribed"`)
	service := hub.roleService(t)
	for _, caller := range []native.VerifiedDelegatedCaller{passDaemon("INFRA"), passDispatch()} {
		answer := askRoleQuestion(t, service.service, native.RolePassRead{Role: role, Project: "INFRA", Caller: caller})
		if answer.Result != native.LeaseResultNoLease {
			t.Fatalf("%s's unclaimed role answered %+v", caller.Kind, answer)
		}
	}
	holder := claimRoleThrough(t, listener, role)
	js, err := hub.Admin(t).JetStream()
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	for _, silent := range []bool{false, true} {
		if silent {
			entry, err := sessions.Get(holder)
			if err != nil {
				t.Fatal(err)
			}
			var record map[string]json.RawMessage
			if err := json.Unmarshal(entry.Value(), &record); err != nil {
				t.Fatal(err)
			}
			record["updated_at"], err = json.Marshal(time.Now().Add(-session.LiveWindow - time.Second).UnixMilli())
			if err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := sessions.Put(holder, body); err != nil {
				t.Fatal(err)
			}
		}
		for _, caller := range []native.VerifiedDelegatedCaller{passDaemon("INFRA"), passDispatch()} {
			testwait.Eventually(t, "the question and the listener's route to name the same holder state", func() bool {
				answer := askRoleQuestion(t, service.service, native.RolePassRead{Role: role, Project: "INFRA", Caller: caller})
				_, text := callListener(t, listener.port, http.MethodGet, "/v1/roles/"+role, "")
				var own struct {
					Holder      string `json:"holder"`
					HolderState string `json:"holder_state"`
					HolderEpoch uint64 `json:"holder_epoch"`
				}
				if err := json.Unmarshal([]byte(text), &own); err != nil {
					t.Fatal(err)
				}
				want := "live"
				if silent {
					want = "unresponsive"
				}
				return own.Holder == holder && own.HolderState == want && answer.Holder != nil && answer.Holder.Session == own.Holder && string(answer.Holder.HolderState) == own.HolderState && answer.HolderEpoch == own.HolderEpoch
			})
		}
	}
	if code, text := callListener(t, listener.port, http.MethodGet, "/metrics", ""); code != http.StatusOK || !strings.Contains(text, "envoy_listener_role_question_subscribed 1\n") {
		t.Fatalf("the question gauge: %d %s", code, text)
	}
	if err := listener.Cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	listener.WaitExit(t, "SIGTERM")
	if output := listener.Output.String(); !strings.Contains(output, `"msg":"envoy-listener shutdown complete"`) || strings.Contains(output, "still running at shutdown") {
		t.Fatalf("the listener did not stop its hand-overs in order:\n%s", output)
	}
	if _, err := service.service.RequestWithContext(testwait.Context(t), native.RolePassReadSubject, []byte(`{}`)); !errors.Is(err, nats.ErrNoResponders) {
		t.Fatalf("a question after shutdown returned %v, want no responder", err)
	}
}
