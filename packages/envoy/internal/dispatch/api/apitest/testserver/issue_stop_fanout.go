//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// issueIn writes an issue in the named project. legionStatusRig.issue always writes in
// brokerTestProject.
func (rig *LegionStatusRig) IssueIn(t *testing.T, project, parent, status string, labels ...string) string {
	t.Helper()
	body := map[string]any{"project": project, "title": rig.Title(), "force": true}
	if len(labels) > 0 {
		body["labels"] = labels
	}
	if parent != "" {
		body["parent"] = parent
	}
	created := rig.AsPerson(t, http.MethodPost, "/api/v2/issues", body)
	if created.Code != http.StatusCreated {
		t.Fatalf("make an issue in %s: status=%d body=%s", project, created.Code, created.Body.String())
	}
	key := apitest.DecodeBody[model.Issue](t, created).Key
	if status != "" && status != model.IssueStatusTriage {
		rig.MoveAsPerson(t, key, status)
	}
	return key
}

func (rig *LegionStatusRig) MoveAsPerson(t *testing.T, key, status string) model.Issue {
	t.Helper()
	moved := rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"status": status})
	if moved.Code != http.StatusOK {
		t.Fatalf("move %s to %s: status=%d body=%s", key, status, moved.Code, moved.Body.String())
	}
	return apitest.DecodeBody[model.Issue](t, moved)
}

func (rig *LegionStatusRig) LastSeqOf(t *testing.T, key string) int64 {
	t.Helper()
	var seq int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, key).Scan(&seq); err != nil {
		t.Fatalf("read the sequence of %s: %v", key, err)
	}
	return seq
}
