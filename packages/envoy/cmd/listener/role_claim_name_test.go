package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestARoleClaimTakesANameThatEveryReplyPrefixReads(t *testing.T) {
	t.Parallel()
	const (
		longestName      = 255
		longestMachineID = 246
	)
	machine := strings.Repeat("m", longestMachineID)
	if bus.CheckListenerMachineID(machine) != nil || bus.CheckListenerMachineID(machine+"m") == nil {
		t.Fatalf("control: want %d bytes the longest machine id that Dispatch runs as", longestMachineID)
	}
	name := strings.Repeat("r", longestName)
	for _, row := range []struct{ name, role string }{
		{"a name alone", name},
		{"a name after its project", "NAME." + name},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const sessionID = "ses_role_name_bound"
			rig := newConditionalClaimRig(t, sessionID)
			if recorder := rig.claim(fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, row.role)); recorder.Code != http.StatusOK {
				t.Fatalf("the claim of a name of %d bytes: status %d, body %s; want 200", longestName, recorder.Code, recorder.Body.String())
			}
			path, err := bus.DialReplyPath([]string{testnats.URL(t)}, natsgrant.DispatchOutboxInbox(machine), nil, bus.WithName(t.Name()))
			if err != nil {
				t.Fatalf("dial the reply path of the longest machine id: %v", err)
			}
			t.Cleanup(path.Close)
			reader, err := path.OpenKeyReader(testwait.Context(t), bus.RoleClaimBucket)
			if err != nil {
				t.Fatalf("open the role bucket on the reply path: %v", err)
			}
			entry, err := reader.Get(row.role)
			if err != nil || !strings.Contains(string(entry.Value()), sessionID) {
				t.Fatalf("the reply path of the longest machine id reads the claim of a name of %d bytes as %v, %v; want the claim of %s", longestName, entry, err, sessionID)
			}

			longer := row.role + "r"
			recorder := rig.claim(fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, longer))
			var refusal listenerwire.APIError
			if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("decode the answer to the claim of a name of %d bytes: %v; body %s", longestName+1, err, recorder.Body.String())
			}
			if recorder.Code != http.StatusBadRequest || !strings.Contains(refusal.Error, fmt.Sprintf("%d bytes", longestName)) || !slices.Equal(refusal.Expected, []string{"role"}) {
				t.Fatalf("the claim of a name of %d bytes: status %d, error %q, expected %v; want 400 naming the bound of %d bytes and the field role",
					longestName+1, recorder.Code, refusal.Error, refusal.Expected, longestName)
			}
			if revision := rig.bucketRevision(longer); revision != 0 {
				t.Fatalf("the refused claim of a name of %d bytes stands at revision %d, want none written", longestName+1, revision)
			}
		})
	}
	t.Run("a stored claim of a longer name", func(t *testing.T) {
		t.Parallel()
		const sessionID = "ses_longer_role_name"
		longer := strings.Repeat("s", longestName+45)
		rig := newRoleClaimRenewalRigOn(t)
		rig.seed(longer, lapsedClaimAt(sessionID, holdingProcess, rig.clock.Now()))
		rig.clock.Advance(contracts.SessionHeartbeat)

		rig.register(sessionID, holdingProcess)

		if renewed, want := rig.stored(longer).RenewedAt, rig.clock.Now().UnixMilli(); renewed != want {
			t.Fatalf("a registration renewed the claim of a name of %d bytes at %d, want its own moment, %d", len(longer), renewed, want)
		}
		routes := http.NewServeMux()
		registerV1Routes(routes, rig.deps, "test-machine", logging.New("test"))
		recorder := httptest.NewRecorder()
		routes.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/unsubscribe",
			strings.NewReader(fmt.Sprintf(`{"session_id":%q,"topics":[%q],"client_instance_id":%q}`, sessionID, contracts.RoleTopicPrefix+longer, holdingProcess))))
		if recorder.Code != http.StatusOK {
			t.Fatalf("the release of a name of %d bytes: status %d, body %s; want 200", len(longer), recorder.Code, recorder.Body.String())
		}
		if holder := rig.stored(longer).HolderSessionID; holder != "" {
			t.Fatalf("after its release a name of %d bytes is held by %q, want nobody", len(longer), holder)
		}
	})
}
