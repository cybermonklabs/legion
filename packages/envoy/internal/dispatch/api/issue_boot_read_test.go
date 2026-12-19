package api

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheBootReadAnswersWhatTheFullReadAnswers (check c-boot-read, R3): GET
// /api/v2/issues/{key}?exclude=artifacts answers every member of GET /api/v2/issues/{key} except
// artifacts byte for byte the same (last_seq and inherited priority/components among them), moves
// last_seq by one when an event is appended, refuses the same credentials with the same status and
// code, and answers 404 ISSUE_NOT_FOUND for an unknown key. Its database work is the issue row
// statement and the external links statement with no children count (issueProgressLateral /
// issues_parent_key).
func TestTheBootReadAnswersWhatTheFullReadAnswers(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	options, database := tracedIssueReadOptions(t, counter)
	rig := newBrokerTokenRigOn(t, options)
	ctx := context.Background()

	if created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "BOOT", "name": "Boot Read",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project BOOT: status=%d body=%s", created.Code, created.Body.String())
	}
	for _, statement := range []string{
		`insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
			values ('BOOT', 1, 'acme/arch', 'main', 1, '{"kind":"system","id":"test"}')`,
		`insert into architecture_snapshots (id, project_key, commit, files) values (910, 'BOOT', 'c1', '{}')`,
		`insert into components (project_key, id, title, prose, parent, snapshot_id, source_id) values
			('BOOT', 'platform', 'The platform', '', null, 910, 1),
			('BOOT', 'api', 'Public API', '', 'platform', 910, 1)`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed components: %v", err)
		}
	}

	createIssue := func(body map[string]any) model.Issue {
		t.Helper()
		body["project"] = "BOOT"
		body["force"] = true
		resp := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", body, "alice")
		if resp.Code != http.StatusCreated {
			t.Fatalf("create issue %v: status=%d body=%s", body["title"], resp.Code, resp.Body.String())
		}
		return decodeBody[model.Issue](t, resp)
	}

	parent := createIssue(map[string]any{
		"title":      "Parent issue",
		"priority":   2,
		"components": map[string]any{"mode": "explicit", "ids": []string{"platform"}},
	})
	child := createIssue(map[string]any{
		"title":          "Boot read subject",
		"parent":         parent.Key,
		"external_links": []map[string]string{{"url": "https://example.invalid/boot", "label": "Boot"}},
	})
	// Give child a document and a child of its own so the full read has artifacts and children.
	uploadDocument(t, rig.handler, "/api/v1/issues/"+child.Key, "notes.md", "# Notes\n\nBoot read.\n")
	_ = createIssue(map[string]any{"title": "Grandchild", "parent": child.Key})
	// Second issue with a different last_seq (comment appended on child below).
	other := createIssue(map[string]any{"title": "Other issue"})
	if resp := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+child.Key+"/comments",
		map[string]any{"body": "Advance last_seq on child."}, "alice"); resp.Code != http.StatusCreated {
		t.Fatalf("post comment on %s: status=%d body=%s", child.Key, resp.Code, resp.Body.String())
	}

	compareOK := func(t *testing.T, key string) (boot, full map[string]json.RawMessage, lastSeq int) {
		t.Helper()
		bootResp := dispatchRequest(t, rig.handler, http.MethodGet, issueRowReadPath(key), nil, "alice")
		fullResp := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+key, nil, "alice")
		if bootResp.Code != http.StatusOK || fullResp.Code != http.StatusOK {
			t.Fatalf("%s: boot=%d (%s) full=%d (%s), want 200 in both",
				key, bootResp.Code, bootResp.Body.String(), fullResp.Code, fullResp.Body.String())
		}
		boot = decodeBody[map[string]json.RawMessage](t, bootResp)
		full = decodeBody[map[string]json.RawMessage](t, fullResp)
		if _, has := boot["artifacts"]; has {
			t.Errorf("%s: boot read carried artifacts: %s", key, boot["artifacts"])
		}
		if _, has := full["artifacts"]; !has {
			t.Errorf("%s: full read lacked artifacts", key)
		}
		for _, member := range slices.Sorted(maps.Keys(full)) {
			if member == "artifacts" {
				continue
			}
			got, held := boot[member]
			if !held || !bytes.Equal(got, full[member]) {
				t.Errorf("%s: member %s differs: boot=%s (held=%t) full=%s", key, member, got, held, full[member])
			}
		}
		for _, member := range slices.Sorted(maps.Keys(boot)) {
			if _, held := full[member]; !held {
				t.Errorf("%s: boot read carried extra member %s=%s", key, member, boot[member])
			}
		}
		if err := json.Unmarshal(boot["last_seq"], &lastSeq); err != nil {
			t.Fatalf("%s: decode last_seq %s: %v", key, boot["last_seq"], err)
		}
		return boot, full, lastSeq
	}

	t.Run("readable issue and appended event", func(t *testing.T) {
		_, _, seqBefore := compareOK(t, child.Key)
		if resp := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+child.Key+"/comments",
			map[string]any{"body": "Move last_seq by one."}, "alice"); resp.Code != http.StatusCreated {
			t.Fatalf("append event via comment: status=%d body=%s", resp.Code, resp.Body.String())
		}
		_, _, seqAfter := compareOK(t, child.Key)
		if seqAfter != seqBefore+1 {
			t.Errorf("last_seq moved from %d to %d after one appended event, want %d", seqBefore, seqAfter, seqBefore+1)
		}
	})

	t.Run("ancestor priority and components change", func(t *testing.T) {
		beforeBoot, _, _ := compareOK(t, child.Key)
		if resp := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+parent.Key, map[string]any{
			"priority":   1,
			"components": map[string]any{"mode": "explicit", "ids": []string{"api"}},
		}, "alice"); resp.Code != http.StatusOK {
			t.Fatalf("patch ancestor %s: status=%d body=%s", parent.Key, resp.Code, resp.Body.String())
		}
		afterBoot, _, _ := compareOK(t, child.Key)
		if bytes.Equal(beforeBoot["resolved_priority"], afterBoot["resolved_priority"]) {
			t.Errorf("resolved_priority did not change after ancestor patch: %s", afterBoot["resolved_priority"])
		}
		if bytes.Equal(beforeBoot["components"], afterBoot["components"]) {
			t.Errorf("components did not change after ancestor patch: %s", afterBoot["components"])
		}
	})

	t.Run("two issues with differing last_seq", func(t *testing.T) {
		_, _, childSeq := compareOK(t, child.Key)
		_, _, otherSeq := compareOK(t, other.Key)
		if childSeq == otherSeq {
			t.Fatalf("test setup: %s and %s have the same last_seq %d, want them to differ", child.Key, other.Key, childSeq)
		}
	})

	t.Run("no credential", func(t *testing.T) {
		bootResp := httptest.NewRecorder()
		rig.handler.ServeHTTP(bootResp, httptest.NewRequest(http.MethodGet, issueRowReadPath(child.Key), nil))
		fullResp := httptest.NewRecorder()
		rig.handler.ServeHTTP(fullResp, httptest.NewRequest(http.MethodGet, "/api/v2/issues/"+child.Key, nil))
		bootCode, _ := refusalOf(t, bootResp)
		fullCode, _ := refusalOf(t, fullResp)
		if bootResp.Code != http.StatusUnauthorized || bootResp.Code != fullResp.Code || bootCode != fullCode {
			t.Errorf("no credential: boot=%d %s, full=%d %s; want matching 401 refusal",
				bootResp.Code, bootCode, fullResp.Code, fullCode)
		}
	})

	t.Run("read-only token carrying a cut", func(t *testing.T) {
		// GET /api/v2/issues/{key} answers at a read-only token's cut (INFRA-6278), so the boot read
		// answers what the full read answers at the cut: the same status, and every member but
		// artifacts the same, or the same refusal.
		caller := newBrokerCaller(t)
		cut := asof.CutAt(time.Now().Add(-time.Minute).UTC())
		const cutToken = "boot-read-cut-token"
		sayCutToken(t, rig, caller, cutToken, cut)
		bootResp := rig.serve(caller.presenting(t, http.MethodGet, issueRowReadPath(child.Key), cutToken, nil))
		fullResp := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/issues/"+child.Key, cutToken, nil))
		if bootResp.Code != fullResp.Code {
			t.Fatalf("cut token: boot=%d (%s), full=%d (%s); want the same status",
				bootResp.Code, bootResp.Body.String(), fullResp.Code, fullResp.Body.String())
		}
		if bootResp.Code == http.StatusOK {
			boot := decodeBody[map[string]json.RawMessage](t, bootResp)
			full := decodeBody[map[string]json.RawMessage](t, fullResp)
			delete(full, "artifacts")
			if !maps.EqualFunc(boot, full, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) {
				t.Errorf("cut token: boot=%s, full=%s; want every member but artifacts the same",
					bootResp.Body.String(), fullResp.Body.String())
			}
			return
		}
		bootCode, _ := refusalOf(t, bootResp)
		fullCode, _ := refusalOf(t, fullResp)
		if bootCode == "" || bootCode != fullCode {
			t.Errorf("cut token: boot=%d %s (%s), full=%d %s (%s); want the same refusal",
				bootResp.Code, bootCode, bootResp.Body.String(), fullResp.Code, fullCode, fullResp.Body.String())
		}
	})

	t.Run("unknown key", func(t *testing.T) {
		bootResp := dispatchRequest(t, rig.handler, http.MethodGet, issueRowReadPath("BOOT-9999"), nil, "alice")
		fullResp := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/BOOT-9999", nil, "alice")
		bootCode, _ := refusalOf(t, bootResp)
		fullCode, _ := refusalOf(t, fullResp)
		if bootResp.Code != http.StatusNotFound || fullResp.Code != http.StatusNotFound ||
			bootCode != apicode.IssueNotFound.Name() || fullCode != apicode.IssueNotFound.Name() {
			t.Errorf("unknown key: boot=%d %s, full=%d %s; want 404 %s in both",
				bootResp.Code, bootCode, fullResp.Code, fullCode, apicode.IssueNotFound.Name())
		}
	})

	t.Run("statements carry no children count", func(t *testing.T) {
		// Discard any statements counted during setup.
		counter.takeBatched()
		resp := countedGet(t, rig.handler, issueRowReadPath(child.Key))
		trips, batched := counter.takeBatched()
		if resp.Code != http.StatusOK {
			t.Fatalf("boot read %s: status=%d body=%s", child.Key, resp.Code, resp.Body.String())
		}
		if len(trips) != 1 || len(batched) != 2 {
			t.Fatalf("boot read made %d round trips (%v) with %d batched statements (%v); want 1 batch of [row, external links]",
				len(trips), trips, len(batched), issueReadStatementNames(batched))
		}
		rowSQL, linksSQL := batched[0], batched[1]
		if linksSQL != issueExternalLinksStatement {
			t.Errorf("second statement was %v, want issueExternalLinksStatement", issueReadStatementNames([]string{linksSQL}))
		}
		if !strings.Contains(rowSQL, "from issues i") {
			t.Errorf("first statement does not read the issue row: %v", issueReadStatementNames([]string{rowSQL}))
		}
		if strings.Contains(rowSQL, issueProgressLateral) ||
			strings.Contains(rowSQL, "c.parent_key = i.key") ||
			strings.Contains(rowSQL, "children_done") {
			t.Errorf("boot read's issue row statement still counts children (issueProgressLateral / issues_parent_key term)")
		}
	})
}
