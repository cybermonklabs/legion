package api

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheCheckRowsAgreeWithResultCommitSHA(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	for _, check := range []string{"check_results_commit_sha_check", "spec_check_results_commit_sha_check", "deploys_commit_sha_check"} {
		holdStringCheckRows(t, db, check, "commit_sha", resultCommitSHA.MatchString,
			strings.Repeat("a", 39), strings.Repeat("a", 40), strings.Repeat("a", 41),
			"0123456789abcdef0123456789abcdef01234567", strings.Repeat("A", 40), strings.Repeat("g", 40), strings.Repeat("0", 39)+"-", strings.Repeat("a", 40)+"\n")
	}
}

func TestTheCheckRowsAgreeWithDeployProgram(t *testing.T) {
	t.Parallel()
	holdStringCheckRows(t, storetest.Open(t), "deploys_program_check", "program", deployProgram.MatchString,
		"", "a", "-", "0", "qa-2", strings.Repeat("a", 64), strings.Repeat("a", 65), "Qa", "qa_2", "qa/2", "qa\n")
}

func TestTheCheckRowsAgreeWithDeployInput(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	generations := []storetest.CheckRow{{Name: "null", Values: map[string]any{"generation": nil}, Go: true}}
	for _, generation := range []int64{math.MinInt64, -1, 0, 1, 2, math.MaxInt64} {
		generations = append(generations, storetest.CheckRow{Name: strconv.FormatInt(generation, 10), Values: map[string]any{"generation": generation}, Go: validDeployGeneration(generation)})
	}
	storetest.HoldCheckRows(t, db, "deploys_generation_check", generations)
	digest := strings.Repeat("a", 64)
	holdStringCheckRows(t, db, "deploys_image_digest_check", "image_digest", deployImageDigest.MatchString,
		"sha256:"+digest, "sha256:"+digest[1:], "sha256:"+digest+"a", "sha256:"+strings.ToUpper(digest), "sha512:"+digest, digest, "", "sha256:"+digest+"\n")
	holdStringCheckRows(t, db, "deploys_config_fingerprint_check", "config_fingerprint", validDeployFingerprint,
		"", " ", "a", strings.Repeat("a", deployFingerprintMax), strings.Repeat("a", deployFingerprintMax+1),
		strings.Repeat("é", deployFingerprintMax), strings.Repeat("é", deployFingerprintMax+1))
}

func TestTheCheckRowsAgreeWithValidDelivery(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	for _, check := range []string{"comment_mentions_delivery_check", "comment_deliveries_delivery_check", "message_deliveries_delivery_check"} {
		holdStringCheckRows(t, db, check, "delivery", validDelivery, "btw", "aside", "steer", "", "Btw", "normal")
	}
}

func TestTheCheckRowsAgreeWithValidMessageUrgency(t *testing.T) {
	t.Parallel()
	holdStringCheckRows(t, storetest.Open(t), "message_deliveries_urgency_check", "urgency", validMessageUrgency,
		"low", "med", "high", "blocking", "", "Low", "medium")
}

func TestTheCheckRowsAgreeWithParseIssuePriority(t *testing.T) {
	t.Parallel()
	rows := make([]storetest.CheckRow, 0, 7)
	for _, value := range []int{-1, 0, 1, 2, 3, 4} {
		raw := strconv.Itoa(value)
		_, _, err := parseIssuePriority(json.RawMessage(raw))
		rows = append(rows, storetest.CheckRow{Name: raw, Values: map[string]any{"priority": value}, Go: err == nil})
	}
	_, _, err := parseIssuePriority(json.RawMessage("null"))
	rows = append(rows, storetest.CheckRow{Name: "null", Values: map[string]any{"priority": nil}, Go: err == nil})
	storetest.HoldCheckRows(t, storetest.Open(t), "issues_priority_check", rows)
}

func TestTheCheckRowsAgreeWithCheckResultInput(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	valid := checkResultInput{Check: "done", Commit: headCommit, Verdict: "fail"}
	holdStringCheckRows(t, db, "check_results_verdict_check", "verdict", func(value string) bool {
		input := valid
		input.Verdict = value
		return input.refusal() == nil
	}, "pass", "fail", "", "Pass", "could_not_run")
	for _, column := range []string{"failed", "skipped", "excluded"} {
		var rows []storetest.CheckRow
		for _, value := range []int{-1, 0, 1, 2147483647} {
			input := valid
			switch column {
			case "failed":
				input.Failed = value
			case "skipped":
				input.Skipped = value
			case "excluded":
				input.Excluded = value
			}
			rows = append(rows, storetest.CheckRow{Name: strconv.Itoa(value), Values: map[string]any{column: value}, Go: input.refusal() == nil})
		}
		storetest.HoldCheckRows(t, db, "check_results_"+column+"_check", rows)
	}
	var rows []storetest.CheckRow
	for _, verdict := range []string{"pass", "fail"} {
		for _, counts := range [][3]int{{0, 0, 0}, {1, 0, 0}, {0, 1, 0}, {0, 0, 1}} {
			input := valid
			input.Verdict, input.Failed, input.Skipped, input.Excluded = verdict, counts[0], counts[1], counts[2]
			rows = append(rows, storetest.CheckRow{
				Name:   fmt.Sprintf("%s failed=%d skipped=%d excluded=%d", verdict, counts[0], counts[1], counts[2]),
				Values: map[string]any{"verdict": verdict, "failed": counts[0], "skipped": counts[1], "excluded": counts[2]},
				Go:     input.refusal() == nil,
			})
		}
	}
	storetest.HoldCheckRows(t, db, "check_results_check", rows)
}

func TestTheCheckRowsAgreeWithValidSpecCheckResultInput(t *testing.T) {
	t.Parallel()
	holdStringCheckRows(t, storetest.Open(t), "spec_check_results_verdict_check", "verdict", func(verdict string) bool {
		input := specCheckResultInput{Check: "done", Commit: headCommit, Verdict: verdict}
		return validSpecCheckResultInput(input, []byte(`{}`)) == nil
	}, "pass", "fail", "could_not_run", "", "Pass", "skipped")
}

// The CHECKs bound the stored, sorted, distinct list, not the raw request or the viewer's
// membership. Give tokenProjects that same list and a viewer that sees every key in it.
func TestTheCheckRowsAgreeWithTokenProjects(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	var rows []storetest.CheckRow
	for _, count := range []int{0, 1, 16, 17} {
		projects := make([]string, count)
		for index := range projects {
			projects[index] = fmt.Sprintf("CHECK%02d", index)
		}
		requested := slices.Clone(projects)
		response := httptest.NewRecorder()
		stored, accepted := tokenProjects(response, httptest.NewRequest(http.MethodPost, "/api/v1/me/agent-tokens", nil),
			model.Viewer{Sees: projects}, &requested)
		if accepted && !slices.Equal(stored, projects) {
			t.Fatalf("%d normalized keys: tokenProjects stored %v, want %v", count, stored, projects)
		}
		rows = append(rows, storetest.CheckRow{
			Name: fmt.Sprintf("%d normalized keys", count), Values: map[string]any{"projects": projects}, Go: accepted,
		})
	}
	for _, check := range []string{"agent_tokens_projects_check", "agent_read_tokens_projects_check"} {
		storetest.HoldCheckRows(t, db, check, rows)
	}
}

func holdStringCheckRows(t *testing.T, db *store.Store, check, column string, accepts func(string) bool, values ...string) {
	t.Helper()
	storetest.HoldCheckRows(t, db, check, storetest.StringCheckRows(column, accepts, values...))
}
