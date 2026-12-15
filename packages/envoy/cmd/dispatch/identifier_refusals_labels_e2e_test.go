//go:build e2e

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func init() {
	registerIdentifierEntryBuilder(
		"issue-labels-create-v1",
		identifierEntryKey{
			Method:  http.MethodPost,
			Pattern: "/api/v1/issues",
			Field:   "labels[]",
			Branch:  "default",
		},
		[]string{"leading", "interior", "trailing", "only", "ordinary", "lf", "crlf"},
		buildIssueLabelsCreateV1,
	)
}

// identifierIssueCreateTables are the tables an accepted POST /api/v1/issues or /api/v2/issues
// (api.createIssueFrom) changes beyond its issue, spec and near-copy rows: the spec document's
// rows and the triggers its inserts fire, the related-item check's record, and what the workers
// the create starts write, the search index (api.RunSearchItemsWorker), the keyword fill
// (textversions.Run) and the refresh of a new project's term statistics
// (api.ensureSearchTermStats), which also drains the search_term_queue rows the create's triggers
// wrote.
var identifierIssueCreateTables = []string{
	"artifact_versions", "doc_updates", "document_block_versions", "document_indexed_versions",
	"document_search", "embeddings", "issue_resolved", "issue_sessions", "projects",
	"question_document_revisions", "question_owner_revisions", "question_version_revisions",
	"reference_excerpt_freshness", "refs_grammar_owed", "related_checks", "search_coverage_issues",
	"search_items", "search_term_queue", "search_term_stats", "search_term_totals",
	"search_text_versions",
}

func buildIssueLabelsCreateV1(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
	t.Helper()
	const (
		leftTok  = "LBLCRLEFTA"
		rightTok = "LBLCRRIGHTB"
		// The ordinary, LF and CRLF labels carry tokens no lone-CR label shares, which each
		// enforcement build's stop scans its stderr for.
		controlLeft  = "LBLOKLEFTA"
		controlRight = "LBLOKRIGHTB"
	)

	// Isolate each (entry, form, seq) into its own deterministic project so repeated ordinary
	// creates on one stack never collide with the near-copy duplicate gate while B and H keep
	// identical issue keys.
	project := identifierLabelCreateProjectKey(entry.ID, form, env.Seq)
	env.Stack.ensureSeedProject(t, project)

	var label string
	var sideTokens []identifierSideTokenPair
	expectWarn := false
	idemKey := ""

	switch form {
	case "leading":
		label = "\r" + leftTok + "-" + rightTok
		sideTokens = []identifierSideTokenPair{{FieldID: "labels[]", Left: leftTok, Right: rightTok}}
		expectWarn = true
	case "interior":
		label = leftTok + "\r" + rightTok
		sideTokens = []identifierSideTokenPair{{FieldID: "labels[]", Left: leftTok, Right: rightTok}}
		expectWarn = true
	case "trailing":
		label = leftTok + "-" + rightTok + "\r"
		sideTokens = []identifierSideTokenPair{{FieldID: "labels[]", Left: leftTok, Right: rightTok}}
		expectWarn = true
	case "only":
		label = "\r"
		expectWarn = true
		idemKey = fmt.Sprintf("idref-labels-v1-only-%d", env.Seq)
	case "ordinary":
		label = controlLeft + "-clean-" + controlRight
	case "lf":
		label = controlLeft + "\n" + controlRight
	case "crlf":
		label = controlLeft + "\r\n" + controlRight
	default:
		t.Fatalf("buildIssueLabelsCreateV1: unsupported form %q", form)
	}

	payload, err := json.Marshal(map[string]any{
		"project": project,
		"title":   fmt.Sprintf("Identifier label create %s %d", form, env.Seq),
		"labels":  []string{label},
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	if err != nil {
		t.Fatal(err)
	}

	req := identifierBuiltRequest{
		Method:               http.MethodPost,
		Path:                 "/api/v1/issues",
		Body:                 string(payload),
		Credential:           credPersonalPerson,
		IdempotencyKey:       idemKey,
		SideTokens:           sideTokens,
		ExtraTables:          append([]string{"issues", "artifacts", "near_copy_checks"}, identifierIssueCreateTables...),
		ExpectWarning:        expectWarn,
		ExpectedWarningRoute: "POST /api/v1/issues",
		ExpectedWarningField: "labels",
		IDPaths: map[string]string{
			"$.primary_artifact_id": "artifacts.id",
		},
		TimestampPaths: map[string]identifierTimestampBinding{
			"$.created_at": {SourceColumn: "issues.created_at"},
			"$.updated_at": {SourceColumn: "issues.updated_at"},
		},
	}

	switch form {
	case "leading", "interior", "trailing":
		wantStored := strings.TrimSpace(label)
		req.AfterWarningWrite = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
			t.Helper()
			var created struct {
				Key    string   `json:"key"`
				Labels []string `json:"labels"`
			}
			if err := json.Unmarshal(ans.body, &created); err != nil {
				t.Fatalf("decode W created issue: %v", err)
			}
			if created.Key == "" {
				t.Fatalf("W created issue missing key: %s", string(ans.body))
			}
			if !slices.Contains(created.Labels, wantStored) {
				t.Fatalf("W response did not retain expected label for form %s", form)
			}
			var stored []string
			if err := stack.Pool.QueryRow(context.Background(), `SELECT labels FROM issues WHERE key = $1`, created.Key).Scan(&stored); err != nil {
				t.Fatalf("query W stored labels for %s: %v", created.Key, err)
			}
			if !slices.Contains(stored, wantStored) {
				t.Fatalf("W database did not store expected label for %s (%s)", created.Key, form)
			}
		}

	case "ordinary", "lf", "crlf":
		req.AfterComparison = func(t testing.TB, built *identifierBuiltRequest, leftStack, rightStack *identifierRoleStack, leftAns, rightAns httpAnswer, binder *identifierIDBinder) {
			t.Helper()
			type createdResp struct {
				Key               string `json:"key"`
				PrimaryArtifactID string `json:"primary_artifact_id"`
				WriteRecipients   struct {
					EventIDs []int64 `json:"event_ids"`
				} `json:"write_recipients"`
			}
			var l, r createdResp
			if err := json.Unmarshal(leftAns.body, &l); err != nil {
				t.Fatalf("decode B created issue: %v", err)
			}
			if err := json.Unmarshal(rightAns.body, &r); err != nil {
				t.Fatalf("decode H created issue: %v", err)
			}

			var lArtID, rArtID string
			if err := leftStack.Pool.QueryRow(context.Background(), `SELECT id::text FROM artifacts WHERE issue_key = $1 AND is_primary = true`, l.Key).Scan(&lArtID); err != nil {
				t.Fatalf("verify B primary artifact for %s: %v", l.Key, err)
			}
			if err := rightStack.Pool.QueryRow(context.Background(), `SELECT id::text FROM artifacts WHERE issue_key = $1 AND is_primary = true`, r.Key).Scan(&rArtID); err != nil {
				t.Fatalf("verify H primary artifact for %s: %v", r.Key, err)
			}
			if lArtID != l.PrimaryArtifactID || rArtID != r.PrimaryArtifactID {
				t.Fatalf("returned primary_artifact_id does not match DB row")
			}
			if err := binder.BindPair(l.PrimaryArtifactID, r.PrimaryArtifactID, "artifacts.id"); err != nil {
				t.Fatal(err)
			}

			var lCreated, lUpdated, rCreated, rUpdated time.Time
			if err := leftStack.Pool.QueryRow(context.Background(), `SELECT created_at, updated_at FROM issues WHERE key = $1`, l.Key).Scan(&lCreated, &lUpdated); err != nil {
				t.Fatalf("query B timestamps for %s: %v", l.Key, err)
			}
			if err := rightStack.Pool.QueryRow(context.Background(), `SELECT created_at, updated_at FROM issues WHERE key = $1`, r.Key).Scan(&rCreated, &rUpdated); err != nil {
				t.Fatalf("query H timestamps for %s: %v", r.Key, err)
			}
			built.TimestampPaths["$.created_at"] = identifierTimestampBinding{
				SourceColumn:  "issues.created_at",
				LeftExpected:  lCreated,
				RightExpected: rCreated,
			}
			built.TimestampPaths["$.updated_at"] = identifierTimestampBinding{
				SourceColumn:  "issues.updated_at",
				LeftExpected:  lUpdated,
				RightExpected: rUpdated,
			}

			if len(l.WriteRecipients.EventIDs) != len(r.WriteRecipients.EventIDs) {
				t.Fatalf("write_recipients.event_ids length differs: B=%d H=%d", len(l.WriteRecipients.EventIDs), len(r.WriteRecipients.EventIDs))
			}
			for i := range l.WriteRecipients.EventIDs {
				var lExists, rExists bool
				if err := leftStack.Pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM events WHERE id = $1)`, l.WriteRecipients.EventIDs[i]).Scan(&lExists); err != nil || !lExists {
					t.Fatalf("B event_id %d missing in events table: err=%v", l.WriteRecipients.EventIDs[i], err)
				}
				if err := rightStack.Pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM events WHERE id = $1)`, r.WriteRecipients.EventIDs[i]).Scan(&rExists); err != nil || !rExists {
					t.Fatalf("H event_id %d missing in events table: err=%v", r.WriteRecipients.EventIDs[i], err)
				}
				path := fmt.Sprintf("$.write_recipients.event_ids[%d]", i)
				built.IDPaths[path] = "events.id"
				if err := binder.BindPair(strconv.FormatInt(l.WriteRecipients.EventIDs[i], 10), strconv.FormatInt(r.WriteRecipients.EventIDs[i], 10), "events.id"); err != nil {
					t.Fatal(err)
				}
			}
		}
	}

	return req
}

func identifierLabelCreateProjectKey(entryID, form string, seq int64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%d", entryID, form, seq)))
	return "LB" + strings.ToUpper(hex.EncodeToString(sum[:4]))
}
