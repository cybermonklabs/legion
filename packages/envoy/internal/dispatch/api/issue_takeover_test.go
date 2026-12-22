package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
)

func TestIssueTakeoverReplaysItsReceiptAfterTheRequestKeyExpires(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		transfer string
	}{
		{name: "receiving architect replaced"},
		{name: "descendant transferred separately", transfer: "child"},
		{name: "selected issue transferred again", transfer: "issue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newIssueTakeInRig(t, true, true)
			root := rig.issue(t, []string{"legion"}, "", "in_progress")
			issue := rig.issue(t, nil, "", "in_progress")
			child := rig.issue(t, nil, issue, "triage")
			rig.publishRoles(t, root, architectOf(childStatusArchitect))
			send := issueTakeInKeyedDaemon(t, rig)
			path := "/api/v2/issues/" + issue + "/takeovers"
			body := issueTakeoverTestBody(root, root, childStatusArchitect, true, 0)
			first := send(t, path, body)
			requireTaken(t, "commit a parent-changing takeover", first, http.StatusOK)
			raw := decodeBody[map[string]json.RawMessage](t, first)
			firstAnswer := decodeBody[issueTakeoverAnswer](t, first)
			if !slices.Equal(firstAnswer.TakenOver.Issues, []string{issue, child}) {
				t.Fatalf("the original receipt names %v, want the selected issue %s and its child %s",
					firstAnswer.TakenOver.Issues, issue, child)
			}

			rig.publishRoles(t, root, architectOf(foreignTakeInArchitect))
			keys := []string{issue, child, root}
			if tc.transfer != "" {
				nextRoot := rig.issue(t, []string{"legion"}, "", "in_progress")
				rig.publishRoles(t, nextRoot, architectOf(childStatusArchitect))
				subject := issue
				if tc.transfer == "child" {
					subject = child
				}
				next := issueTakeoverTestBody(nextRoot, nextRoot, childStatusArchitect, subject == issue, 1, foreignTakeInArchitect)
				requireTaken(t, "commit a later takeover", send(t, "/api/v2/issues/"+subject+"/takeovers", next), http.StatusOK)
				requireIssueManager(t, rig, subject, nextRoot, nextRoot, 2, next["operation"].(string))
				keys = append(keys, nextRoot)
			}

			if tag, err := rig.database.Pool.Exec(t.Context(), `update request_keys set created_at = now() - interval '2 days'
				where idempotency_key = $1`, body["operation"]); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("age the committed request key: %v; %v", tag, err)
			}
			if err := sweepRequestKeys(t.Context(), rig.database.Pool); err != nil {
				t.Fatal(err)
			}
			if count := countRows(t, rig.database, `select count(*) from request_keys where idempotency_key = $1`, body["operation"]); count != 0 {
				t.Fatalf("request key still exists after sweeping: %d rows", count)
			}

			before := childStatusSnapshotOf(t, rig, keys...)
			replayed := send(t, path, body)
			requireTaken(t, "read the stored takeover despite changed authority", replayed, http.StatusOK)
			answer := decodeBody[map[string]json.RawMessage](t, replayed)
			if string(answer["taken_over"]) != string(raw["taken_over"]) || string(answer["changed"]) != "false" {
				t.Fatalf("replay did not answer the original receipt %s without a write: %s", raw["taken_over"], replayed.Body.String())
			}
			requireChildStatusUnchanged(t, rig, before, keys...)

			stale := issueTakeoverTestBody(nil, root, foreignTakeInArchitect, true, 0)
			requireRefused(t, send(t, path, stale), http.StatusConflict, "ISSUE_CHANGED")
			requireChildStatusUnchanged(t, rig, before, keys...)
		})
	}
}
