//go:build testhooks

package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestZZReleasedClient(t *testing.T) {
	for _, row := range []struct {
		name          string
		before, acted roles.Group
	}{
		{"moving from listener", onListener(), movingFrom(roles.GroupListener)},
		{"moving from service", onService(), movingFrom(roles.GroupService)},
		{"service", onService(), onService()},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newSidesRig(t, onListener(sidesSmall), row.before)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.Host = "127.0.0.1:9020"
				rig.shared.ServeHTTP(w, r)
			}))
			defer server.Close()
			run := func(phase string) {
				command := exec.Command("bun", "run", os.Getenv("DRIVE_TS"))
				command.Env = append(os.Environ(), "PHASE="+phase, "URL_LISTENER="+server.URL, "TOKEN="+privShared, "ROLE=legion-infra-infra-7-reviewer")
				out, err := command.CombinedOutput()
				t.Logf("%s, %s: %v\n%s", row.name, phase, err, out)
				if err != nil {
					t.Fail()
				}
			}
			run("before")
			if row.acted.Side != row.before.Side {
				rig.serve(t, onListener(sidesSmall), row.acted)
			}
			run("acts")
			if row.acted.Side != row.before.Side {
				rig.serveAtOnce(t, onListener(sidesSmall), row.before)
			}
			run("after")
		})
	}
}

func TestZZReleasedClientAfterAnUnsettledClaim(t *testing.T) {
	const role, a, b = "legion-infra-infra-7-reviewer", "ses_released_a", "ses_released_b"
	for _, overtaken := range []bool{false, true} {
		t.Run(map[bool]string{false: "nobody claims in between", true: "B claims in between"}[overtaken], func(t *testing.T) {
			rig := onlyService(t)
			swapped := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/set-if-holder") {
					testwait.Receive(t, "the real service to be back", swapped)
				}
				r.Host = "127.0.0.1:9020"
				rig.shared.ServeHTTP(w, r)
			}))
			defer server.Close()
			run := func(phase string) {
				command := exec.Command("bun", "run", os.Getenv("DRIVE_TS"))
				command.Env = append(os.Environ(), "PHASE="+phase, "PROC=epoch-1", "URL_LISTENER="+server.URL, "TOKEN="+privShared, "ROLE="+role)
				out, err := command.CombinedOutput()
				t.Logf("unsettled, %s: %v\n%s", phase, err, out)
				if err != nil {
					t.Fail()
				}
			}
			run("before")
			epoch := rig.claimsDirectly(t, a, role)
			rig.stopService(t)
			conn := testnats.Connect(t, rig.url)
			answers := map[string][]byte{}
			answers[native.RoleCallVerbRead], _ = native.EncodeRoleLeaseRead(native.RoleLeaseRead{Result: native.LeaseResultNoLease})
			answers[native.RoleCallVerbClaim], _ = native.EncodeRoleClaimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: 1000})
			var once sync.Once
			for verb, answer := range answers {
				if _, err := conn.Subscribe(native.RoleServicePrefix+verb+".listener.>", func(call *natsgo.Msg) {
					_ = call.Respond(answer)
					if verb == native.RoleCallVerbClaim {
						once.Do(func() {
							go func() {
								conn.Close()
								rig.startService(t)
								if overtaken {
									epoch = rig.claimsDirectly(t, b, role)
								}
								swapped <- struct{}{}
							}()
						})
					}
				}); err != nil {
					t.Fatal(err)
				}
			}
			if err := conn.Flush(); err != nil {
				t.Fatal(err)
			}
			run("lost")
			name, err := contracts.RoleClaimOf(role)
			if err != nil {
				t.Fatal(err)
			}
			read, err := rig.deps.sides.service.holder(testwait.Context(t), &roleCaller{
				Kind: native.RoleCallerSession, Identity: a, Session: a,
				Scope: native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{name.Project}, OnBehalfOf: "person:outside@example.com"},
			}, name)
			want := map[bool]string{false: a, true: b}[overtaken]
			if err != nil || read.Holder == nil || read.Holder.Session != want || read.HolderEpoch != epoch {
				t.Errorf("the lease is %+v (%+v): %v, want %s with epoch %d", read, read.Holder, err, want, epoch)
			}
			t.Logf("LEASE holder %s epoch kept %t", want, read.HolderEpoch == epoch)
		})
	}
}
