//go:build basebuild

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type legacyCoverageFixture struct {
	State, Issue, Spec, SpecKey, Verification, VerificationKey string
	Result                                                     model.CheckResult
	Checks                                                     int
	Pass                                                       string
}

type legacyCoverageResults struct {
	Checks []model.CheckBlock `json:"checks"`
}

// legacyCoverageState checks a fixture's state independently of the tree and the other build.
// In particular an older passing verdict is not evidence that a pass currently stands.
func legacyCoverageState(f legacyCoverageFixture, checks []model.CheckBlock) error {
	if f.State == "no-check" {
		if len(checks) != 0 {
			return fmt.Errorf("C01 no-check: got %d checks", len(checks))
		}
		return nil
	}
	if len(checks) != 1 || checks[0].BlockID != "c1" {
		return fmt.Errorf("C01 %s check identity: got %+v", f.State, checks)
	}
	check := checks[0]
	if check.PassStands.Answer != f.Pass {
		return fmt.Errorf("C01 %s standing verdict: got %s, want %s", f.State, check.PassStands.Answer, f.Pass)
	}
	if f.State == "current-pass" && !slices.Equal(check.PassStands.Roles, []string{"tester"}) {
		return fmt.Errorf("C01 current-pass standing role: got %v, want [tester]", check.PassStands.Roles)
	}
	if len(check.ComparedWith) != 1 || check.ComparedWith[0].Kind != "pull_request" || check.ComparedWith[0].Commit != strings.Repeat("a", 40) {
		return fmt.Errorf("C01 %s comparison basis: %+v", f.State, check.ComparedWith)
	}
	if f.State == "no-result" {
		if len(check.Results) != 0 {
			return fmt.Errorf("C01 no-result: got %+v", check.Results)
		}
		return nil
	}
	if len(check.Results) != 1 || check.Results[0].ID != f.Result.ID {
		return fmt.Errorf("C01 %s one result identity: got %+v, want %s", f.State, check.Results, f.Result.ID)
	}
	result := check.Results[0]
	if result.CommitStands == nil || result.CommitStands.Answer != "at_basis" || result.CheckWordsMoved == nil {
		return fmt.Errorf("C01 %s separate commit/words facts: %+v", f.State, result)
	}
	if f.State == "older" {
		if !*result.CheckWordsMoved || result.Currency != "older" {
			return fmt.Errorf("C01 older passing result counts for nothing: words_moved=%v currency=%q", result.CheckWordsMoved, result.Currency)
		}
	} else if *result.CheckWordsMoved {
		return fmt.Errorf("C01 %s unchanged check words: %+v", f.State, result)
	}
	if f.State == "retracted" {
		if result.Retracted == nil || result.Retracted.Reason != "The run was against the wrong input." || result.Retracted.Actor.ID != "alice" || result.Retracted.CreatedAt.IsZero() {
			return fmt.Errorf("C01 retracted result retains its actual retraction: %+v", result.Retracted)
		}
	} else if result.Retracted != nil {
		return fmt.Errorf("C01 %s has unexpected retraction: %+v", f.State, result.Retracted)
	}
	if f.State == "failed" {
		if result.Verdict != "fail" || result.Failed != 2 || result.Skipped != 1 || result.Excluded != 1 {
			return fmt.Errorf("C01 failed result retains its verdict/counts: %+v", result)
		}
	} else if result.Verdict != "pass" {
		return fmt.Errorf("C01 %s recorded verdict: %s", f.State, result.Verdict)
	}
	if result.CheckArtifactID != f.Verification || result.CheckBlockID != "c1" || result.CheckIssueKey != f.Issue || result.IssueKey != f.Issue || result.CheckSHA256 == "" || result.CheckVersion < 1 || result.Role != "tester" || result.Session != "tree-recorder" || result.Actor.ID != "tree-recorder" || result.Run != "go test ./tree" || result.Surface != "api" || result.Observed != "The real process answered." || result.NegativeControl == "" || len(result.Screenshots) != 1 || !slices.Equal(result.Screenshots, f.Result.Screenshots) || result.CreatedAt.IsZero() || result.EventSeq == nil {
		return fmt.Errorf("C03 complete legacy provenance: %+v", result)
	}
	return nil
}

func legacyCoverageCount(f legacyCoverageFixture, read model.IssueTreeRead) error {
	for _, node := range read.Nodes {
		if node.Kind == "block" && node.ID == f.SpecKey+"#r1" {
			if node.Role != "context" || node.Checks == nil || *node.Checks != f.Checks {
				return fmt.Errorf("C01 legacy serves count: role=%s checks=%v, want context and %d", node.Role, node.Checks, f.Checks)
			}
			return nil
		}
	}
	return fmt.Errorf("C01 legacy serves count: missing requirement %s#r1", f.SpecKey)
}

// TestNodeReadCoverage supplies only the legacy/count C01 subset. The node-mode, approval-digest,
// deferred-version and placement rows belong to their producers; this test claims none of them.
func TestNodeReadCoverage(t *testing.T) {
	builds := prepareNamedBuilds(t)
	if builds.evidence == "" {
		couldNotRun(t, "EVIDENCE_DIR is required")
	}
	databaseURL := storetest.Empty(t)
	builds.start(t, baselineBuild, databaseURL, dispatchOptions{SettleDelay: time.Hour})
	builds.start(t, headBuild, databaseURL, dispatchOptions{SettleDelay: time.Hour})
	conn, err := pgx.Connect(context.Background(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	baseline := treeBuildSender(t, builds, baselineBuild, false)
	head := treeBuildSender(t, builds, headBuild, false)
	apitest.TreeRequire(t, baseline, http.MethodPost, "/api/v1/projects", map[string]any{"key": "NCOVER", "name": "Legacy coverage"}, "", 201)
	apitest.TreeRequire(t, baseline, http.MethodPut, "/api/v1/projects/NCOVER/default-repository", map[string]any{"repo": "example/tree"}, "", 200)
	for index, state := range []string{"no-check", "no-result", "failed", "retracted", "older", "current-pass"} {
		t.Run("legacy-count/"+state, func(t *testing.T) {
			f := legacyCoverageFixture{State: state, Pass: "no"}
			if state == "current-pass" {
				f.Pass = "yes"
			}
			created := apitest.TreeRequire(t, baseline, http.MethodPost, "/api/v1/issues", map[string]any{"project": "NCOVER", "title": "Legacy " + state, "spec": ":::requirement{#r1}\nA requirement remains visible.\n:::\n", "force": true}, "", 201)
			f.Issue, f.Spec = apitest.TreeCreatedIssue(t, created)
			f.SpecKey = apitest.TreeRefKey(t, conn, f.Spec)
			if _, err := conn.Exec(context.Background(), `insert into pull_request_heads
				(repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at)
				values ('example/tree', $1, $2, 'legion/proof', 'main', 'open', $3, $4, $4)`, index+1, strings.Repeat("a", 40), f.Issue, time.Date(2026, 1, 1, 0, 0, index, 0, time.UTC)); err != nil {
				t.Fatal(err)
			}
			if state != "no-check" {
				f.Checks = 1
				f.Verification = apitest.TreeUploadedDocument(t, baseline, f.Issue, "verification.md", ":::check{#c1 serves=\"dispatch://"+f.Issue+"/spec#b-r1\" when=\"before_merge\" surface=\"api\" run=\"go test ./tree\"}\nThe original check words.\n:::\n")
				f.VerificationKey = apitest.TreeRefKey(t, conn, f.Verification)
				if state != "no-result" {
					verdict := "pass"
					if state == "failed" {
						verdict = "fail"
					}
					f.Result = apitest.TreeRecordResult(t, baseline, f.Issue, "c1", verdict, strings.Repeat("a", 40))
				}
				if state == "retracted" {
					apitest.TreeRequire(t, baseline, http.MethodPost, "/api/v1/results/"+f.Result.ID+"/retract", map[string]any{"reason": "The run was against the wrong input."}, "", 201)
				}
				if state == "older" {
					apitest.TreeRequire(t, baseline, http.MethodPost, "/api/v1/artifacts/"+f.Verification+"/edits", map[string]any{"ops": []map[string]string{{"op": "replace", "find": "The original check words.", "with": "The changed check words."}}}, "", 200)
				}
			}
			keepTreeFixture(t, builds, "legacy-count-"+state+"-fixture", f)
			var current legacyCoverageResults
			for _, path := range []string{"/api/v1/issues/" + f.Issue + "/coverage", "/api/v1/issues/" + f.Issue + "/results"} {
				old := apitest.TreeRequire(t, baseline, http.MethodGet, path, nil, "", 200)
				now := apitest.TreeRequire(t, head, http.MethodGet, path, nil, "", 200)
				if !bytes.Equal(old.Body, now.Body) {
					t.Errorf("C01 retained legacy answer differs at %s: baseline %s head %s", path, old.Body, now.Body)
				}
				if strings.HasSuffix(path, "/results") {
					if err := json.Unmarshal(now.Body, &current); err != nil {
						t.Fatal(err)
					}
					if err := legacyCoverageState(f, current.Checks); err != nil {
						t.Fatal(err)
					}
				} else {
					var coverage model.IssueCoverage
					if err := json.Unmarshal(now.Body, &coverage); err != nil {
						t.Fatal(err)
					}
					if len(coverage.Requirements) != 1 || coverage.Requirements[0].BlockID != "r1" || coverage.Requirements[0].Checks != f.Checks {
						t.Errorf("C01 independent legacy coverage count: %+v, want %d", coverage, f.Checks)
					}
					wantGaps := []string{}
					if state == "no-check" {
						wantGaps = []string{"r1 has no check"}
					}
					if !slices.Equal(coverage.Gaps, wantGaps) {
						t.Errorf("C01 independent coverage gaps: got %v, want %v", coverage.Gaps, wantGaps)
					}
				}
			}
			read := apitest.TreeJSON(t, head(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?view=verification", nil, ""))
			if err := legacyCoverageCount(f, read); err != nil {
				t.Error(err)
			}
			members := []string{}
			if f.Verification != "" {
				members = append(members, "block:"+f.VerificationKey+"#c1")
			}
			if f.Result.ID != "" {
				members = append(members, "result:"+f.Result.ID)
			}
			apitest.TreeSelection(t, read, "query", members, []string{"issue:" + f.Issue, "block:" + f.SpecKey + "#r1"})
			for _, node := range read.Nodes {
				if node.ID == f.VerificationKey+"#c1" && f.Verification != "" {
					check := current.Checks[0]
					if node.Check == nil || node.Check.TextSHA256 != check.SHA256 || node.Check.ChangedVersion != check.Version || !reflect.DeepEqual(node.Check.ComparedWith, check.ComparedWith) || node.Check.ComparedNothing != check.ComparedNothing || !reflect.DeepEqual(node.Check.PassStands, check.PassStands) || !reflect.DeepEqual(node.Check.CI, check.CI) {
						t.Errorf("C01 complete tree check answer differs from the legacy reader: %+v versus %+v", node.Check, check)
					}
				}
				if f.Result.ID != "" && node.ID == f.Result.ID {
					if node.Result == nil || !reflect.DeepEqual(node.Result, &current.Checks[0].Results[0]) {
						t.Errorf("C03 tree retains every result/provenance/retraction field: %+v versus %+v", node.Result, current.Checks[0].Results[0])
					}
				}
			}
			wantApprovalGaps := []string{}
			if state == "no-check" {
				wantApprovalGaps = []string{"r1 has no check"}
			}
			for _, req := range []struct {
				name   string
				call   apitest.TreeSend
				status int
			}{
				{"baseline", baseline, http.StatusCreated}, {"head", head, http.StatusOK},
			} {
				requested := apitest.TreeRequire(t, req.call, http.MethodPost, "/api/v1/artifacts/"+f.Spec+"/approval-requests", map[string]any{}, "coverage-agent", req.status)
				var approval struct {
					Coverage       []string `json:"coverage"`
					CoverageUnread bool     `json:"coverage_unread"`
				}
				if err := json.Unmarshal(requested.Body, &approval); err != nil {
					t.Fatal(err)
				}
				if approval.CoverageUnread || !slices.Equal(approval.Coverage, wantApprovalGaps) {
					t.Errorf("C01 %s approval coverage: got unread=%v gaps=%v, want false and %v", req.name, approval.CoverageUnread, approval.Coverage, wantApprovalGaps)
				}
			}
			for _, role := range []buildRole{baselineBuild, headBuild} {
				process := builds.build(t, role).process
				for _, command := range []string{"read", "results"} {
					out := runCurrentCLI(t, process, t.TempDir(), command, "--issue", f.Issue)
					keepTreeFixture(t, builds, "legacy-count-"+state+"-"+role.name+"-cli-"+command, struct {
						ServerCommit   string
						Port           int
						Args           []string
						Exit           int
						Stdout, Stderr string
					}{builds.build(t, role).Commit, process.port, []string{command, "--issue", f.Issue}, out.code, out.stdout, out.stderr})
					if out.code != 0 {
						t.Fatalf("C01 real CLI %s against %s: %s", command, role.name, out)
					}
					if command == "read" {
						if strings.Contains(out.stdout, "Coverage: unavailable") || (state == "no-check") != strings.Contains(out.stdout, "Coverage: r1 has no check") {
							t.Errorf("C01 real CLI coverage disagrees with the independent count: %s", out)
						}
					} else {
						want := "A pass stands: " + f.Pass
						if state == "no-check" {
							want = "has no Verification document"
						}
						if !strings.Contains(out.stdout, want) {
							t.Errorf("C01 real CLI result state lacks %q: %s", want, out)
						}
						if state == "no-result" && !strings.Contains(out.stdout, "No result is recorded for this check.") {
							t.Errorf("C01 real CLI no-result distinction: %s", out)
						}
						if state == "older" && !strings.Contains(out.stdout, "The check's words moved after this result") {
							t.Errorf("C01 real CLI older words distinction: %s", out)
						}
						if state == "retracted" && !strings.Contains(out.stdout, "Retracted by") {
							t.Errorf("C01 real CLI retraction distinction: %s", out)
						}
						if f.Result.ID != "" && !strings.Contains(out.stdout, f.Result.ID) {
							t.Errorf("C01 real CLI result identity missing: %s", out)
						}
					}
				}
			}
			if state == "older" {
				t.Run("control-stale-pass", func(t *testing.T) {
					fault := slices.Clone(current.Checks)
					fault[0].PassStands.Answer = "yes"
					if err := legacyCoverageState(f, fault); err == nil || !strings.Contains(err.Error(), "C01 older standing verdict") {
						t.Fatalf("stale-pass control must fail its independent verdict assertion: %v", err)
					}
				})
			}
			if state == "current-pass" {
				t.Run("control-placement-derived-count", func(t *testing.T) {
					fault := read
					fault.Nodes = slices.Clone(read.Nodes)
					for index := range fault.Nodes {
						if fault.Nodes[index].ID == f.SpecKey+"#r1" {
							fault.Nodes[index].Checks = new(0)
						}
					}
					if err := legacyCoverageCount(f, fault); err == nil || !strings.Contains(err.Error(), "C01 legacy serves count") {
						t.Fatalf("placement-count control must fail the independent serves assertion: %v", err)
					}
				})
			}
		})
	}
}
