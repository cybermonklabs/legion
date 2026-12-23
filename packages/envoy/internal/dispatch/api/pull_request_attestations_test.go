package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func namedAttestationPath(prefix, issue, pair string) string {
	if pair == "" {
		return prefix + "/issues/" + issue + "/attestations/1/a/c/1"
	}
	return prefix + "/issues/" + issue + "/pull-request-attestations/1/a/c/1/" + pair
}

func listedAttestations(t *testing.T, handler http.Handler, prefix, issue string) []model.AttestationRecord {
	t.Helper()
	got := dispatchRequest(t, handler, http.MethodGet, prefix+"/issues/"+issue+"/attestations", nil, "alice")
	if got.Code != http.StatusOK {
		t.Fatalf("GET attestations: %d %s", got.Code, got.Body.String())
	}
	return decodeBody[model.IssueAttestations](t, got).Attestations
}

func namedAttestation(t *testing.T, handler http.Handler, prefix, issue, pair string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return sessionRequest(t, handler, http.MethodPut, namedAttestationPath(prefix, issue, pair), body)
}

func requireAttestationResponse(t *testing.T, got *httptest.ResponseRecorder) model.AttestationRecord {
	t.Helper()
	if got.Code != http.StatusOK {
		t.Fatalf("PUT attestation returned %d, want 200: %s", got.Code, got.Body.String())
	}
	return decodeBody[model.AttestationRecord](t, got)
}

func attestationsByNumber(t *testing.T, records []model.AttestationRecord, repo string, number int) model.AttestationRecord {
	t.Helper()
	for _, row := range records {
		if number == 0 && row.PullRequest == nil && row.Repo == nil || number != 0 && row.PullRequest != nil && row.Repo != nil && *row.PullRequest == number && *row.Repo == repo {
			return row
		}
	}
	t.Fatalf("attestations do not list %s #%d: %s", repo, number, asJSON(t, records))
	return model.AttestationRecord{}
}

func createAttestationIssue(t *testing.T, handler http.Handler, title string) string {
	t.Helper()
	return requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "LEG", "title": title, "force": true,
	})).Key
}

func TestAVerdictIsStoredUnderTheAttestedTasksPullRequestAtItsPassedHead(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	createTestProject(t, handler, "LEG")
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix[1:], func(t *testing.T) {
			issue := createAttestationIssue(t, handler, "Task a's passed head")
			head, other := hexOf("c"), hexOf("d")
			seedExec(t, db, "pull requests with stored heads", `
				insert into pull_request_heads (repo, number, head_sha, state, issue_key)
				values ('acme/widgets', 12, $2, 'open', $1), ('acme/widgets', 13, $3, 'open', $1),
					('acme/gadgets', 12, $3, 'open', $1)
				on conflict (repo, number) do update set issue_key = excluded.issue_key
			`, issue, head, other)
			write := func(t *testing.T, pair, readHead string, attempt int) model.AttestationRecord {
				t.Helper()
				body := attestationBody(daemonSessionOf("LEG"), uuid.NewString(), "pass")
				body["read_head"], body["source_head"], body["attempt"] = readHead, readHead, attempt
				response := namedAttestation(t, handler, prefix, issue, pair, body)
				if response.Code == http.StatusNotFound {
					stored := listedAttestations(t, handler, prefix, issue)
					t.Logf("older route response: %d; stored attestation count: %d", response.Code, len(stored))
					if len(stored) != 0 {
						t.Fatalf("missing route stored %d records", len(stored))
					}
				}
				return requireAttestationResponse(t, response)
			}
			check := func(t *testing.T, repo string, number int, wantHead string) {
				t.Helper()
				rows := listedAttestations(t, handler, prefix, issue)
				row := attestationsByNumber(t, rows, repo, number)
				if row.ReadHead != wantHead || row.Verdict != "pass" {
					t.Fatalf("%s #%d reads %s at %s, want pass at %s", repo, number, row.Verdict, row.ReadHead, wantHead)
				}
				stored, err := workflowstore.IssueAttestations(context.Background(), db.Pool, issue)
				if err != nil || len(stored) != len(rows) {
					t.Fatalf("store read: %v (%d records), want %d records", err, len(stored), len(rows))
				}
				for i := range rows {
					if !reflect.DeepEqual(stored[i].Record(), rows[i]) {
						t.Fatalf("store record %d differs from GET", i)
					}
				}
			}
			if !t.Run("own-pull-request", func(t *testing.T) {
				row := write(t, "acme/widgets/12", head, 1)
				if row.Repo == nil || *row.Repo != "acme/widgets" || row.PullRequest == nil || *row.PullRequest != 12 || row.ReadHead != head {
					t.Fatalf("write lost the task's pull request or passed head: %s", asJSON(t, row))
				}
				check(t, "acme/widgets", 12, head)
			}) {
				return
			}
			t.Run("another-pull-request", func(t *testing.T) {
				write(t, "acme/widgets/13", other, 2)
				check(t, "acme/widgets", 12, head)
				check(t, "acme/widgets", 13, other)
			})
			t.Run("another-repository", func(t *testing.T) {
				write(t, "acme/gadgets/12", other, 3)
				check(t, "acme/widgets", 12, head)
				check(t, "acme/gadgets", 12, other)
			})
			t.Run("case", func(t *testing.T) {
				write(t, "AcMe/WidGets/12", other, 4)
				check(t, "acme/widgets", 12, other)
			})
			t.Run("no-pull-request", func(t *testing.T) {
				write(t, "", head, 5)
				check(t, "", 0, head)
				rows := listedAttestations(t, handler, prefix, issue)
				if len(rows) != 4 || rows[0].Repo != nil || rows[0].PullRequest != nil {
					t.Fatalf("unnamed record must precede three named records: %s", asJSON(t, rows))
				}
			})
			t.Run("earlier-record", func(t *testing.T) {
				legacy := createAttestationIssue(t, handler, "Legacy attestation")
				body := attestationBody(daemonSessionOf("LEG"), uuid.NewString(), "pass")
				requireAttestationResponse(t, namedAttestation(t, handler, prefix, legacy, "", body))
				removeAttestationRuns(t, db.Pool, legacy)
				rows := listedAttestations(t, handler, prefix, legacy)
				if len(rows) != 1 || rows[0].Repo != nil || rows[0].PullRequest != nil || rows[0].Step != body["step"] {
					t.Fatalf("earlier record did not survive with null pull request: %s", asJSON(t, rows))
				}
			})
			t.Run("unknown-pull-request", func(t *testing.T) {
				write(t, "acme/widgets/99", head, 6)
				check(t, "acme/widgets", 99, head)
			})
		})
	}
}

func TestAnAttestationRefusesAnInvalidPullRequest(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createTestIssue(t, handler, "LEG", "Invalid PR path does not write")
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, pair := range []string{"%20/widgets/12", "%E2%84%AAcme/widgets/12", "acme/widgets/0", "acme/widgets/-1", "acme/widgets/1.5"} {
			response := namedAttestation(t, handler, prefix, issue, pair, attestationBody(daemonSessionOf("LEG"), uuid.NewString(), "pass"))
			if response.Code != http.StatusBadRequest {
				t.Errorf("%s %s: got %d %s, want 400 STEP_INPUT", prefix, pair, response.Code, response.Body.String())
				continue
			}
			if code, _ := refusalOf(t, response); code != apicode.StepInput.V1Name() {
				t.Errorf("%s %s: got %d %s, want 400 STEP_INPUT", prefix, pair, response.Code, response.Body.String())
			}
		}
		if rows := listedAttestations(t, handler, prefix, issue); len(rows) != 0 {
			t.Fatalf("invalid PR paths stored %d records", len(rows))
		}
	}
}

func TestALaterVerdictIsPublishedUnderEveryEarlierPullRequest(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	createTestProject(t, handler, "LEG")
	const prefix = "/api/v2"
	type fact struct {
		number, attempt, entry int
		verdict, head          string
	}
	a := func(n int, v string) fact { return fact{12, n, 1, v, hexOf("a")} }
	b := func(n int, v string) fact { return fact{13, n, 1, v, hexOf("b")} }
	u := func(n int, v string) fact { return fact{0, n, 1, v, hexOf("c")} }
	const p, f, r = "pass", "fail", "read"
	same := b(5, p)
	same.head = hexOf("a")
	for _, tc := range []struct {
		name    string
		writes  []fact
		wantA   []int
		absentA bool
	}{
		{"revoke", []fact{a(3, p), b(5, f)}, []int{0, 1}, false},
		{"read", []fact{a(3, p), b(5, r)}, []int{0, 1}, false},
		{"unnamed", []fact{a(3, p), b(4, p), u(5, f)}, []int{0, 0, 2}, false},
		{"unnamed/revoked", []fact{u(3, p), b(5, f)}, []int{-1, -1}, false},
		{"older", []fact{a(3, p), {13, 3, 0, f, hexOf("b")}}, []int{0, 0}, false},
		{"reversed", []fact{b(5, f), a(3, p), a(6, p)}, []int{-1, 0, 2}, false},
		{"same-commit", []fact{a(2, f), same}, []int{0, 0}, false},
		{"same-commit/no-source", []fact{same}, []int{-1}, true},
		{"equal-pass-first", []fact{a(4, p), b(4, f)}, []int{0, 1}, false},
		{"equal-fail-first", []fact{b(4, f), a(4, p)}, []int{-1, 0}, false},
		{"equal-own", []fact{a(4, f), a(4, p)}, []int{0, 1}, false},
		{"equal-three", []fact{b(4, f), a(4, f), a(4, p)}, []int{-1, 0, 0}, false},
		{"equal-three-reversed", []fact{b(4, f), a(4, p), a(4, f)}, []int{-1, 0, 0}, false},
		{"correction-withdraws", []fact{a(4, p), b(4, f), b(4, p)}, []int{0, 1, 0}, false},
		{"correction-withdraws/reversed", []fact{b(4, f), b(4, p), a(4, p)}, []int{-1, -1, 2}, false},
		{"correction-withdraws/older-run", []fact{a(4, p), b(4, f), b(7, p), b(4, p)}, []int{0, 1, 1, 0}, false},
		{"new-run-keeps", []fact{b(5, f), b(7, p), a(3, p), a(5, p), a(6, p)}, []int{-1, -1, 0, 0, 4}, false},
		{"delayed-older-fail", []fact{b(5, f), b(5, p), b(3, f), a(2, p), a(4, p)}, []int{-1, -1, -1, 2, 4}, false},
		{"legacy-fail", []fact{u(5, f), a(3, p), a(6, p)}, []int{-1, 0, 2}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := createAttestationIssue(t, handler, tc.name)
			var steps []string
			pairs := map[int]string{12: "acme/widgets/12", 13: "acme/widgets/13"}
			for i, write := range tc.writes {
				steps = append(steps, uuid.NewString())
				body := attestationBody(daemonSessionOf("LEG"), steps[i], write.verdict)
				body["entry"], body["attempt"], body["read_head"], body["source_head"] = write.entry, write.attempt, write.head, write.head
				if tc.name == "correction-withdraws/older-run" && i == 3 {
					installAttestationWakeProbe(t, db)
				}
				requireAttestationResponse(t, namedAttestation(t, handler, prefix, issue, pairs[write.number], body))
				if tc.name == "legacy-fail" && i == 0 {
					removeAttestationRuns(t, db.Pool, issue)
				}
				rows := listedAttestations(t, handler, prefix, issue)
				if tc.name == "unnamed/revoked" && i == 1 {
					if got := attestationsByNumber(t, rows, "", 0); got.Step != steps[i] || got.Verdict != f {
						t.Fatalf("the named failure did not revoke the unnamed pass: %s", asJSON(t, got))
					}
				}
				if tc.name == "equal-three" && i == 2 {
					var distinct int
					err := db.Pool.QueryRow(t.Context(), `
						select count(distinct attributes->>'pull_request') from workflow_nodes
						where kind = 'attestation_run' and attributes->>'issue' = $1
					`, issue).Scan(&distinct)
					if err != nil || distinct != 2 {
						t.Fatalf("the equal run must keep both source nodes: got %d, error %v", distinct, err)
					}
				}
				if tc.name == "correction-withdraws/older-run" && i == 3 {
					if got := attestationsByNumber(t, rows, "acme/widgets", 13); got.Step != steps[2] {
						t.Fatalf("correcting a prior run changed B's current fact: %s", asJSON(t, got))
					}
					var count int
					var kind, key string
					err := db.Pool.QueryRow(t.Context(), `
						select count(*), coalesce(min(kind), ''), coalesce(min(issue), '') from test_attestation_wakes
					`).Scan(&count, &kind, &key)
					if err != nil || count != 1 || kind != "attestation_run" || key != issue {
						t.Errorf("correcting B's prior run woke %d nodes of kind %q for issue %q: %v", count, kind, key, err)
					}
				}
				j := tc.wantA[i]
				if j < 0 {
					for _, row := range rows {
						if row.PullRequest != nil && *row.PullRequest == 12 {
							t.Fatalf("write %d created a record for source A", i)
						}
					}
					if tc.absentA && len(rows) != 1 {
						t.Fatalf("write %d produced %d records, want one", i, len(rows))
					}
					continue
				}
				row := attestationsByNumber(t, rows, "acme/widgets", 12)
				want := tc.writes[j]
				if row.Verdict != want.verdict || row.ReadHead != want.head || row.SourceHead != want.head || row.Step != steps[j] || row.Attempt != int64(want.attempt) || row.Entry != int64(want.entry) || row.Writer.ID != "legion-daemon:LEG" || row.WrittenAt.IsZero() {
					t.Fatalf("after write %d, A reads %+v; want write %d's %s at %s", i, row, j, want.verdict, want.head)
				}
				if tc.name == "unnamed" && i == 2 {
					if b := attestationsByNumber(t, rows, "acme/widgets", 13); b.Step != steps[j] {
						t.Fatalf("B did not take the unnamed fail: %s", asJSON(t, b))
					}
					if u := attestationsByNumber(t, rows, "", 0); u.Step != steps[j] {
						t.Fatalf("unnamed fact differs: %s", asJSON(t, u))
					}
				}
				if tc.name == "same-commit" && i == 1 || tc.name == "revoke" && i == 1 {
					if b := attestationsByNumber(t, rows, "acme/widgets", 13); b.Step != steps[i] {
						t.Fatalf("B did not keep its fact: %s", asJSON(t, b))
					}
				}
			}
		})
	}
}

func installAttestationWakeProbe(t *testing.T, db *store.Store) {
	t.Helper()
	seedExec(t, db, "observe the verification writer's workflow-node input", `
		create table test_attestation_wakes (kind text, issue text);
		create function test_capture_attestation_wake() returns trigger language plpgsql as $$
		begin
			insert into test_attestation_wakes values (new.kind, new.attributes->>'issue');
			return new;
		end $$;
		create trigger test_capture_attestation_wake after update on workflow_nodes
		for each row when (new.kind in ('attestation', 'pull_request_attestation', 'attestation_run'))
		execute function test_capture_attestation_wake();
	`)
}

func removeAttestationRuns(t *testing.T, pool *store.Pool, issue string) {
	t.Helper()
	// Keep the attestation and its tuples as a pre-upgrade build would have written them.
	_, err := pool.Exec(context.Background(), `
		with removed as (
			delete from workflow_nodes where kind = 'attestation_run' and attributes->>'issue' = $1 returning id
		)
		delete from workflow_tuples using removed where from_kind = 'attestation_run' and from_id = removed.id
	`, issue)
	if err != nil {
		t.Fatal(err)
	}
}
