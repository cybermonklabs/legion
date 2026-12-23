package requests

import (
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestEachDecisionAndReleaseRecordsItsRevision(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"automatic", "approval", "denial", "release", "reuse"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			m, enrollment, key, approver := newFixture(t)
			m.Policy = policytest.BoundCurrent(t, fixtureStore(m), m.Store, fixtureService)
			capture := &logtest.Buffer{}
			m.Log = slog.New(slog.NewTextHandler(capture, nil))
			name := "DEEL_API_KEY"
			if row == "automatic" || row == "release" || row == "reuse" {
				name = "AUTO_TOKEN"
			}
			request, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollment), signRequest(t, m, key, "read the fixture", name), "")
			if err != nil {
				t.Fatal(err)
			}
			creation := m.Policy.Get().Head.RevisionString()
			if row == "approval" || row == "denial" {
				fixtureStore(m).Put(policytest.Secret("ANOTHER", "ada@example.com", policy.TierAgent, "v"))
				if err := m.Policy.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
				if _, err := m.ApplyDecision(t.Context(), *request.RecordID, row == "approval", approver); err != nil {
					t.Fatal(err)
				}
			}
			if row == "release" {
				if _, err := m.Values(t.Context(), *request.GrantID, enrollment, ReleaseCall{}); err != nil {
					t.Fatal(err)
				}
			}
			if row == "reuse" {
				again, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollment), signRequest(t, m, key, "read it again", name), "")
				if err != nil || again.ID != request.ID {
					t.Fatalf("reuse=%+v %v", again, err)
				}
			}
			want := m.Policy.Get().Head.RevisionString()
			var revision *string
			if err := m.Store.Pool.QueryRow(t.Context(), `select policy_revision::text from requests where id=$1`, request.ID).Scan(&revision); err != nil {
				t.Fatal(err)
			}
			if revision == nil || *revision != want {
				t.Fatalf("request revision=%v want=%s", revision, want)
			}
			rows, err := m.Store.Pool.Query(t.Context(), `select kind,detail from audit where request_id=$1 and kind in ('request.created','request.granted','request.denied','grant.used') order by id`, request.ID)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			count := 0
			for rows.Next() {
				var kind string
				var raw []byte
				if err := rows.Scan(&kind, &raw); err != nil {
					t.Fatal(err)
				}
				var detail map[string]json.RawMessage
				if err := json.Unmarshal(raw, &detail); err != nil {
					t.Fatal(err)
				}
				expected := want
				if kind == "request.created" {
					expected = creation
				}
				if string(detail["policy_revision"]) != `"`+expected+`"` {
					t.Fatalf("%s revision detail=%s want string %s", kind, raw, expected)
				}
				count++
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			wantRows := 1
			if row == "approval" || row == "denial" || row == "release" {
				wantRows = 2
			}
			if count != wantRows {
				t.Fatalf("audit rows=%d want=%d", count, wantRows)
			}
			// The release's own line, ReleasedMessage, names the revision: the request.created
			// line names one too, so no other line can stand in for it.
			if row == "release" {
				if released := capture.Lines(ReleasedMessage); strings.Count(released, "\n") != 1 || !strings.Contains(released, "policy_revision="+want) {
					t.Fatalf("the release line %q does not name policy_revision=%s; log:\n%s", released, want, capture)
				}
			}
		})
	}
}
