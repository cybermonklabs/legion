// packages/envoy/internal/cipher/requests/created_detail_test.go
// The request.created detail freezes what the judge's project and target checks read of a request
// when it is made: the projects the requester's credential names, and the target's locations, so a
// replay of the request reads the facts it had then.
package requests

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
)

// detailList is the list member key of a request.created detail, decoded, and whether the detail
// holds the key at all.
func detailList(t *testing.T, detail map[string]any, key string) ([]string, bool) {
	t.Helper()
	raw, held := detail[key]
	if !held {
		return nil, false
	}
	items, ok := raw.([]any)
	if !ok {
		t.Fatalf("the request.created detail's %s = %#v; want a list", key, raw)
	}
	out := make([]string, len(items))
	for i, item := range items {
		if out[i], ok = item.(string); !ok {
			t.Fatalf("the request.created detail's %s holds %#v; want strings", key, item)
		}
	}
	return out, true
}

// TestRequestCreatedFreezesProjectsAndTarget: every request.created row carries projects, the
// projects the requester's credential names, and target_locations, the target's locations, each
// [] where there are none, and keeps target the string the weekly approval count reads. Rows: a
// session whose enrollment names two projects asking with a target; the same session asking with
// none; another session naming no project.
//
// The named revert: leave either member out where it is empty, and the rows with no target or no
// project fail; write the enrollment's projects from anything but credentialProjects, and the
// first two rows fail.
func TestRequestCreatedFreezesProjectsAndTarget(t *testing.T) {
	t.Parallel()
	m, enrollmentID, key := targetFixture(t, policy.TierHuman, "")
	if _, err := m.Store.Pool.Exec(t.Context(), `update enrollments set projects = $2 where id = $1`, enrollmentID, []string{"ACME", "WIDGETS"}); err != nil {
		t.Fatalf("name the session's projects: %v", err)
	}
	targeted, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, "APP_KEY", "https://github.com/ada/proofs", "https://github.com/ada/lean"), "")
	if err != nil || targeted.State != "pending" {
		t.Fatalf("Create(APP_KEY with a target) = %+v, %v; want it pending", targeted, err)
	}
	plain, err := m.Create(t.Context(), enrollmentID, signRequest(t, m, key, "read", "DEEL_API_KEY"), "")
	if err != nil {
		t.Fatalf("Create(DEEL_API_KEY): %v", err)
	}
	other, otherKey := newEnrollment(t, m.Store, "session", "box-b-"+t.Name(), new(fixtureOperator), nil)
	unnamed, err := m.Create(t.Context(), other, signRequest(t, m, otherKey, "read", "DEEL_API_KEY"), "")
	if err != nil {
		t.Fatalf("Create(DEEL_API_KEY) from a session naming no project: %v", err)
	}
	for _, row := range []struct {
		name      string
		requestID string
		projects  []string
		locations []string
	}{
		{"a target from a session naming two projects", targeted.ID, []string{"ACME", "WIDGETS"}, []string{"https://github.com/ada/lean", "https://github.com/ada/proofs"}},
		{"no target from the same session", plain.ID, []string{"ACME", "WIDGETS"}, []string{}},
		{"a session naming no project", unnamed.ID, []string{}, []string{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			detail := createdDetail(t, m, row.requestID)
			projects, held := detailList(t, detail, "projects")
			if !held || !slices.Equal(projects, row.projects) {
				t.Errorf("projects = %v (held %v); want %v, written for none too", projects, held, row.projects)
			}
			locations, held := detailList(t, detail, "target_locations")
			if !held || !slices.Equal(locations, row.locations) {
				t.Errorf("target_locations = %v (held %v); want %v, written for none too", locations, held, row.locations)
			}
			if _, isString := detail["target"].(string); !isString {
				t.Errorf("target = %#v; want the string the weekly approval count reads", detail["target"])
			}
		})
	}
}

// TestTheGuidanceDigestIsTheJudgesDigest: the guidance digest the held answer and the scopes route
// carry is "sha256:" and the lowercase hex of the SHA-256 of the guidance's exact bytes, on the
// literal vectors of c-replay-gate that package judge's Digest is held to
// (judge/digest_test.go's TestTheGuidanceDigestIsOfTheExactBytes), a trailing space and a
// non-ASCII guidance among them, so the two give one string for one guidance.
func TestTheGuidanceDigestIsTheJudgesDigest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ guidance, want string }{
		{"abc", "sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"},
		{"abc ", "sha256:5488613c42b0d34d60f7aa9e94be317a3ee102a2bbd91ccc73cc79fbc2269955"},
		{"résumé", "sha256:e9f7b5b696661e938834cbc285688cfa43371150ee5261b47b7d60f6ed73a6f5"},
	} {
		if got := GuidanceDigest(row.guidance); got != row.want {
			t.Errorf("GuidanceDigest(%q) = %s; want %s", row.guidance, got, row.want)
		}
	}
}
