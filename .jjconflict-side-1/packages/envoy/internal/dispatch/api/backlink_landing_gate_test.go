package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// landingRoute is the dashboard's landing read, whose issue parts answer as the issue read with
// no form does.
const landingRoute = "/api/v1/landing"

// routerServesLanding is whether the route table register mounts holds GET /api/v1/landing.
func routerServesLanding() bool {
	for _, route := range (&server{}).routes() {
		if route.Version == apiV1 && route.Method == http.MethodGet && route.Pattern == landingRoute {
			return true
		}
	}
	return false
}

// landingPart is the issue at path, a list of member names, in the answer of GET target as login,
// which must answer 200: any other answer is the route's, not the absence of one.
func landingPart(t *testing.T, handler http.Handler, target, login string, path ...string) json.RawMessage {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s answered %d %s, want 200", target, login, response.Code, cutBody(response.Body.String()))
	}
	part := json.RawMessage(response.Body.Bytes())
	for _, member := range path {
		var members map[string]json.RawMessage
		if err := json.Unmarshal(part, &members); err != nil {
			t.Fatalf("GET %s as %s: %s is no object: %v", target, login, member, err)
		}
		found, held := members[member]
		if !held {
			t.Fatalf("GET %s as %s answers no %s: %s", target, login, member, cutBody(response.Body.String()))
		}
		part = found
	}
	return part
}

// decodedIssue is an issue's JSON as an object, its numbers kept as written.
func decodedIssue(t *testing.T, what string, issue json.RawMessage) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(issue))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil {
		t.Fatalf("%s is no issue: %v: %s", what, err, cutBody(string(issue)))
	}
	return object
}

// The landing read's two issue parts answer as GET /api/v1/issues/{key} with no form answers the
// same reader: the issue page's (issue.detail, page.issue.issue) and the Inbox's reading column's
// (inbox.opened_reads.issue, page.inbox.opened_reads.issue, with column=1 on the row of a question
// written as a decision block of the issue's spec, which opens that issue). Over an issue whose
// stored count is one below its Q(NULL), with the worker paused and a mark owed, and of which
// alice holds a part of her own, for a child issue reserved for her, each part's referenced_by_count
// and whole issue are the read with no form's, read as alice and as bob, who authors no node. So a
// part that read the live count, or the stored count without its reader's part, would answer
// otherwise. Where the router holds no GET /api/v1/landing, it reads nothing and passes; any answer
// of a route that exists, a 400 among them, is that route's.
func TestTheLandingIssuePartsAnswerAsTheReadWithNoForm(t *testing.T) {
	t.Parallel()
	if !routerServesLanding() {
		t.Logf("the router holds no GET %s: there is no landing part to hold to the read with no form", landingRoute)
		return
	}
	ctx := context.Background()
	raw := storetest.Open(t)
	identity := refs.NewBacklinkIdentity(raw.Pool, "backlink-landing-gate", slog.New(slog.DiscardHandler))
	if err := identity.Refresh(ctx); err != nil {
		t.Fatalf("register the count definition: %v", err)
	}
	definition, ok := identity.Current()
	if !ok {
		t.Fatal("the process registered no count definition over a database its own build migrated")
	}
	handler, _, _ := newTestServer(t, testServerOptions{store: raw, backlinkCounts: identity})
	createReferenceAPIProject(t, handler, "ACME")
	// Each title shares no word with another, so no create is refused as a possible duplicate.
	issue := func(fields map[string]any) model.Issue {
		t.Helper()
		fields["project"] = "ACME"
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", fields, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the issue %v: status=%d body=%s", fields["title"], created.Code, created.Body.String())
		}
		return decodeBody[model.Issue](t, created)
	}
	target := issue(map[string]any{"title": "Counted target", "spec": "# Counted target\n\nWhat the landing opens.\n"})
	reserveForItsAuthor(t, raw, "issue", issue(map[string]any{"title": "Private child", "parent": target.Key}).Key)
	host := issue(map[string]any{"title": "Discussion host"}).Key
	createThreadComment(t, handler, host, map[string]any{"body": "Waits on dispatch://" + target.Key + "."}, "alice")
	awaitSettledDocuments(t, raw)
	worker := &refs.BacklinkWorker{Pool: raw.Pool, Definition: definition.ID, Process: "backlink-landing-gate", Logger: slog.New(slog.DiscardHandler)}
	refstest.SettleBacklinks(t, raw.Pool, func(ctx context.Context) error {
		_, err := worker.Pass(ctx)
		return err
	}, definition.ID)
	// The worker is paused from here: this comment's mark stays owed.
	createThreadComment(t, handler, host, map[string]any{"body": "Still waits on dispatch://" + target.Key + "."}, "alice")
	awaitSettledDocuments(t, raw)
	q := refstest.BacklinkCount(t, raw.Pool, target.Key, nil)
	parts := refstest.StoredBacklinkParts(t, raw.Pool, target.Key, definition.ID)
	if len(parts) != 2 || parts[""] != q-1 {
		t.Fatalf("definition %s stores %s's parts %v, want a first part one below Q(NULL) = %d and alice's part", definition.ID, target.Key, parts, q)
	}
	for part, count := range parts {
		if part != "" && count != 1 {
			t.Fatalf("definition %s stores %s's part %s as %d, want alice's private child alone", definition.ID, target.Key, part, count)
		}
	}
	if untaken, issueMarks := refstest.BacklinkOwed(t, raw.Pool, definition.ID); untaken+issueMarks == 0 {
		t.Fatal("the last comment left no mark owed")
	}

	// A question written as a decision block of the spec, tied to its first block as the landing's
	// own checks tie one: settlement, which indexes a document's ask blocks, never runs here.
	blocks := decodeBody[[]model.ArtifactBlock](t, dispatchRequest(t, handler, http.MethodGet,
		"/api/v1/artifacts/"+target.PrimaryArtifactID+"/blocks", nil, "alice"))
	if len(blocks) == 0 {
		t.Fatalf("the spec %s has no block to write a decision as", target.PrimaryArtifactID)
	}
	asked := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+target.Key+"/asks",
		map[string]any{"question": "Which part reads the count?"}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("create the decision's ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	decision := decodeBody[model.Ask](t, asked).ID
	if _, err := raw.Pool.Exec(ctx, `update asks set block_id = $2, block_artifact_id = $3 where id = $1`,
		decision, blocks[0].ID, target.PrimaryArtifactID); err != nil {
		t.Fatalf("write the decision's ask as the spec's first block: %v", err)
	}

	issuePage := landingRoute + "?" + url.Values{"page": {"issue"}, "key": {target.Key}}.Encode()
	inboxPage := landingRoute + "?" + url.Values{"page": {"inbox"}, "assignee": {"everyone"}, "item": {decision}, "column": {"1"}}.Encode()
	for _, reader := range []string{"alice", "bob"} {
		t.Run(reader, func(t *testing.T) {
			read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+target.Key, nil, reader)
			if read.Code != http.StatusOK {
				t.Fatalf("GET /api/v1/issues/%s as %s answered %d %s", target.Key, reader, read.Code, cutBody(read.Body.String()))
			}
			want := decodedIssue(t, "the read with no form", read.Body.Bytes())
			for _, part := range []struct {
				name string
				got  json.RawMessage
			}{
				{"issue.detail", landingPart(t, handler, issuePage, reader, "page", "issue", "issue")},
				{"inbox.opened_reads.issue", landingPart(t, handler, inboxPage, reader, "page", "inbox", "opened_reads", "issue")},
			} {
				got := decodedIssue(t, part.name, part.got)
				if got["referenced_by_count"] != want["referenced_by_count"] {
					t.Errorf("the landing's %s answers %s referenced_by_count %v, want the read with no form's %v",
						part.name, reader, got["referenced_by_count"], want["referenced_by_count"])
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("the landing's %s answers %s\n%s\nwhere the read with no form answers\n%s",
						part.name, reader, cutBody(string(part.got)), cutBody(read.Body.String()))
				}
			}
		})
	}
}
