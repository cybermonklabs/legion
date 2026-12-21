package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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
// broker token. Any other publication on an issue with no verdict, a bearer whose body names the
// daemon's session included, is stored as one that carried no open. Each stored publication
// records who published it.
func TestDesignGatePublicationStoresOpenOnlyFromTheDaemonsOwnToken(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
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
		{legionPersonScopedToken, true, "null", false, "", ""},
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

// Only the daemon of the issue's own project sets its gate verdict. Another project's daemon may
// write the issue's other records as itself (isIssueDaemon), but its publication of the issue's
// design gates stores no open, whatever its body carries.
func TestDesignGatePublicationStoresNoOpenFromAnotherProjectsDaemon(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": legionOtherProject, "name": "Other"}); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", legionOtherProject, created.Code, created.Body.String())
	}
	created := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": legionOtherProject, "title": rig.title(), "force": true})
	if created.Code != http.StatusCreated {
		t.Fatalf("make an issue of %s: status=%d body=%s", legionOtherProject, created.Code, created.Body.String())
	}
	key := decodeBody[model.Issue](t, created).Key
	for _, open := range []bool{true, false} {
		response := rig.credential(t, legionDaemonToken).send(t, http.MethodPut, "/api/v1/issues/"+key+"/design-gates", map[string]any{"gates": []any{}, "open": open})
		if response.Code != http.StatusOK {
			t.Fatalf("another project's daemon publishes the gates of %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
		if stored, present := storedVerdict(t, rig.database, key); stored != "null" || present {
			t.Fatalf("another project's daemon publishing open=%t stored open=%s open_present=%t, want no open", open, stored, present)
		}
	}
	if kind, id := storedPublisher(t, rig.database, key); kind != "session" || id != legionDaemonSessionPrefix+brokerTestProject {
		t.Fatalf("published_by %s %q, want the publishing daemon's session", kind, id)
	}
}

func TestDesignGatePublicationDistinguishesMissingAndNullOpen(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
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

// The merge bot admits a head by its issue's stored verdict, so no write but the daemon's own
// changes it: a later publication by another credential, whatever open it carries, and a PATCH
// /api/v2/issues/{key} of design_gates leave the daemon's closed verdict, its presence and its
// publisher as they were.
func TestOnlyTheDaemonChangesAStoredGateVerdict(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	daemon := legionDaemonSessionPrefix + brokerTestProject
	put := func(credential string, body map[string]any) func(*testing.T, string) *httptest.ResponseRecorder {
		return func(t *testing.T, key string) *httptest.ResponseRecorder {
			return rig.credential(t, credential).send(t, http.MethodPut, "/api/v1/issues/"+key+"/design-gates", body)
		}
	}
	for _, tc := range []struct {
		name  string
		write func(*testing.T, string) *httptest.ResponseRecorder
	}{
		{"shared token, no open", put(legionSharedToken, map[string]any{"gates": []any{}})},
		{"shared token, open false", put(legionSharedToken, map[string]any{"gates": []any{}, "open": false})},
		{"shared token, open true", put(legionSharedToken, map[string]any{"gates": []any{}, "open": true})},
		{"browser sign-in", put(legionBrowserSignIn, map[string]any{"gates": []any{}})},
		{"browser sign-in, v2 patch", func(t *testing.T, key string) *httptest.ResponseRecorder {
			return rig.credential(t, legionBrowserSignIn).send(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"design_gates": []any{}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := publishGates(t, rig, legionDaemonToken, map[string]any{"gates": []any{}, "open": false})
			if response := tc.write(t, key); response.Code != http.StatusOK {
				t.Fatalf("write: %d %s", response.Code, response.Body.String())
			}
			if open, present := storedVerdict(t, rig.database, key); open != "false" || !present {
				t.Fatalf("after the write the stored verdict is open=%s open_present=%t, want the daemon's false true", open, present)
			}
			if kind, id := storedPublisher(t, rig.database, key); kind != "session" || id != daemon {
				t.Fatalf("published_by %s %q, want the daemon's session %q", kind, id, daemon)
			}
		})
	}
}
