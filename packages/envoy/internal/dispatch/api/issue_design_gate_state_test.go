package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// storedVerdict reads the open an issue's design-gate publication stored, spelled true, false or
// null, and whether the row says the publication carried open at all.
func storedVerdict(t *testing.T, database *store.Store, issueKey string) (string, bool) {
	t.Helper()
	var open *bool
	var present bool
	if err := database.Pool.QueryRow(t.Context(), `select open, open_present from design_gate_publications where issue = $1`, issueKey).Scan(&open, &present); err != nil {
		t.Fatalf("read the design-gate publication of %s: %v", issueKey, err)
	}
	return verdictOf(open), present
}

// storedPublisher reads the kind and id of the actor an issue's design-gate publication records.
func storedPublisher(t *testing.T, database *store.Store, issueKey string) (string, string) {
	t.Helper()
	var kind, id string
	if err := database.Pool.QueryRow(t.Context(), `select published_by->>'kind', published_by->>'id' from design_gate_publications where issue = $1`, issueKey).Scan(&kind, &id); err != nil {
		t.Fatalf("read who published the design gates of %s: %v", issueKey, err)
	}
	return kind, id
}

func verdictOf(open *bool) string {
	if open == nil {
		return "null"
	}
	return strconv.FormatBool(*open)
}

// publishGates publishes body as the design gates of a new issue of the rig's project with the
// inventory's credential named credential, and answers the issue's key.
func publishGates(t *testing.T, rig *legionStatusRig, credential string, body map[string]any) string {
	t.Helper()
	key := rig.issue(t, nil, "", "")
	response := rig.credential(t, credential).send(t, http.MethodPut, "/api/v1/issues/"+key+"/design-gates", body)
	if response.Code != http.StatusOK {
		t.Fatalf("publish as %s: %d %s", credential, response.Code, response.Body.String())
	}
	var answer struct {
		Open        *bool      `json:"open"`
		PublishedAt *time.Time `json:"published_at"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if stored, _ := storedVerdict(t, rig.database, key); verdictOf(answer.Open) != stored || answer.PublishedAt == nil || answer.PublishedAt.IsZero() {
		t.Fatalf("answered %s, want the stored open %s and a published_at", response.Body.String(), stored)
	}
	return key
}

// The merge bot admits a head by the open its issue's publication stored
// (mergebotstore.DesignGate), so Dispatch stores open only from the issue's Legion daemon's own
// broker token. Any other publication, a bearer whose body names the daemon's session included,
// is stored as one that carried no open. Every publication records who published it.
func TestDesignGatePublicationStoresOpenOnlyFromTheDaemonsOwnToken(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t, false)
	daemon := legionDaemonSessionPrefix + brokerTestProject
	for _, tc := range []struct {
		credential  string
		open        bool
		wantOpen    string
		wantPresent bool
		// wantKind and wantID are the publisher recorded, unchecked where wantID is empty.
		wantKind, wantID string
	}{
		{legionDaemonToken, true, "true", true, "session", daemon},
		{legionDaemonToken, false, "false", true, "session", daemon},
		{"the shared token naming the daemon's session", true, "null", false, "session", daemon},
		{legionSharedToken, true, "null", false, "session", sessionActor()["id"].(string)},
		{legionProjectBrokerToken, true, "null", false, "", ""},
		{legionBrowserSignIn, true, "null", false, "user", brokerTestPerson},
	} {
		t.Run(tc.credential+" "+strconv.FormatBool(tc.open), func(t *testing.T) {
			key := publishGates(t, rig, tc.credential, map[string]any{"gates": []any{}, "open": tc.open})
			if open, present := storedVerdict(t, rig.database, key); open != tc.wantOpen || present != tc.wantPresent {
				t.Fatalf("stored open=%s open_present=%t, want open=%s open_present=%t", open, present, tc.wantOpen, tc.wantPresent)
			}
			if kind, id := storedPublisher(t, rig.database, key); tc.wantID != "" && (kind != tc.wantKind || id != tc.wantID) {
				t.Fatalf("published_by %s %q, want %s %q", kind, id, tc.wantKind, tc.wantID)
			}
		})
	}
}

func TestDesignGatePublicationDistinguishesMissingAndNullOpen(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t, false)
	for _, tc := range []struct {
		name string
		body map[string]any
		want bool
	}{
		{"legacy", map[string]any{"gates": []any{}}, false},
		{"unknown", map[string]any{"gates": []any{}, "open": nil}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := publishGates(t, rig, legionDaemonToken, tc.body)
			if _, present := storedVerdict(t, rig.database, key); present != tc.want {
				t.Fatalf("publication open_present=%t, want %t", present, tc.want)
			}
		})
	}
}

// PATCH /api/v2/issues/{key} with design_gates carries no open, so it replaces the daemon's
// verdict with a publication that carried none, recorded as the patch's writer.
func TestGatePatchInvalidatesPublishedOpenVerdict(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t, false)
	key := publishGates(t, rig, legionDaemonToken, map[string]any{"gates": []any{}, "open": true})
	if open, present := storedVerdict(t, rig.database, key); open != "true" || !present {
		t.Fatalf("the daemon's publication stored open=%s open_present=%t, want true true", open, present)
	}
	response := rig.credential(t, legionBrowserSignIn).send(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"design_gates": []any{}})
	if response.Code != http.StatusOK {
		t.Fatalf("patch: %d %s", response.Code, response.Body.String())
	}
	if open, present := storedVerdict(t, rig.database, key); open != "null" || present {
		t.Fatalf("the patch stored open=%s open_present=%t, want null false", open, present)
	}
	if kind, id := storedPublisher(t, rig.database, key); kind != "user" || id != brokerTestPerson {
		t.Fatalf("published_by %s %q, want user %q", kind, id, brokerTestPerson)
	}
}
