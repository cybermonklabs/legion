package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

type checkedPlanItem struct {
	ID      string `json:"item_id"`
	Block   string `json:"block_id"`
	Kind    string `json:"kind"`
	State   string `json:"state"`
	Holder  string `json:"holder_session"`
	Version int64  `json:"revision"`
	Decided *struct {
		Confirmed bool `json:"confirmed"`
	} `json:"decided_by"`
}

func TestPlanDropUsesTheLinkedArtifactVersionAuthor(t *testing.T) {
	t.Parallel()
	const blockBound = 8
	rig := newPrivateProjectRig(t, testServerOptions{issueCreateScope: true, settle: pastTheRun, deferBlockIndexBlocks: blockBound})
	issue := rig.issue(t, brokerTestProject, "An owner needs a decision to drop an item", nil)
	createIssueDocument(t, rig.handler, issue, "plan.md",
		":::plan_task{#alice}\nAlice's job.\n:::\n\n:::plan_task{#bob}\nBob's job.\n:::\n")
	const original = "Alice decided to cancel."
	const replacement = "Bob decided to keep the job."
	const standing = ":::callout{#standing kind=\"note\" title=\"\"}\nAlice's note does not change.\n:::\n"
	decision := createIssueDocument(t, rig.handler, issue, "decision.md", shipIt(original)+"\n\n"+standing)
	uploads := "/api/v1/issues/" + issue + "/artifacts"
	revised := dispatchRequest(t, rig.handler, http.MethodPost, uploads, map[string]any{
		"name": "decision.md", "content": shipIt(replacement) + "\n\n" + standing,
		"precondition": uploadBaseNamed(t, rig.handler, uploads, "decision.md"),
	}, "bob")
	if revised.Code != http.StatusCreated {
		t.Fatalf("Bob's upload: %d %s", revised.Code, revised.Body)
	}
	if got := decodeBody[uploadedArtifact](t, revised); got.Artifact.ID != decision.ID || got.Version.Number != 2 {
		t.Fatalf("Bob's upload wrote %s version %d, want %s version 2", got.Artifact.ID, got.Version.Number, decision.ID)
	}
	for _, version := range []struct {
		number, writer, content string
	}{{"1", "alice", original}, {"2", "bob", replacement}} {
		read := rig.asPerson(t, http.MethodGet, "/api/v1/artifacts/"+decision.ID+"/versions/"+version.number, nil)
		if read.Code != http.StatusOK {
			t.Fatalf("read version %s: %d %s", version.number, read.Code, read.Body)
		}
		got := decodeBody[artifactVersionText](t, read)
		if !strings.Contains(got.Markdown, version.content) || len(got.Authors) != 1 ||
			got.Authors[0].Kind != "user" || got.Authors[0].ID != version.writer || !got.Authors[0].Proven {
			t.Fatalf("version %s stores %q by %+v, want %q by proven user %s", version.number, got.Markdown, got.Authors, version.content, version.writer)
		}
	}
	deferred := createIssueDocument(t, rig.handler, issue, "deferred.md", shipIt(original)+"\n")
	requireIndexedAt(t, rig.database, deferred.ID, 1)
	revised = dispatchRequest(t, rig.handler, http.MethodPost, uploads, map[string]any{
		"name": "deferred.md", "content": shipIt(replacement) + "\n\n" + strings.Repeat("- More context.\n", blockBound),
		"precondition": uploadBaseNamed(t, rig.handler, uploads, "deferred.md"),
	}, "bob")
	if revised.Code != http.StatusCreated || decodeBody[uploadedArtifact](t, revised).Version.Number != 2 {
		t.Fatalf("Bob's deferred upload: %d %s", revised.Code, revised.Body)
	}
	if indexed := blockIndexVersion(t, rig.database, deferred.ID); indexed != nil {
		t.Fatalf("Bob's rewrite indexed version %d, want it to owe its index", *indexed)
	}
	deferredBlock := "dispatch://" + issue + "/artifact/" + deferred.Slug + "#b-ship%5Fit"
	private := createProjectDocument(t, rig.handler, privateTestProject, "decision.md", original+"\n")
	rig.makePrivate(t)
	privateAlias := testServerURL + "/projects/" + privateTestProject + "/documents/" + private.Slug + "?version=1"
	ref := "dispatch://" + issue + "/artifact/" + decision.Slug
	block := ref + "#b-ship%5Fit"
	dashboard := testServerURL + "/issues/" + issue + "/artifacts/" + decision.Slug
	base := "/api/v2/issues/" + issue
	item := func(t *testing.T, blockID string) checkedPlanItem {
		t.Helper()
		read := rig.asPerson(t, http.MethodGet, base+"/items", nil)
		if read.Code != http.StatusOK {
			t.Fatalf("read item: %d %s", read.Code, read.Body)
		}
		got := decodeBody[struct {
			Items []checkedPlanItem `json:"items"`
		}](t, read).Items
		for _, item := range got {
			if item.Block == blockID && item.Version >= 1 {
				return item
			}
		}
		t.Fatalf("read items = %+v, want the %s item", got, blockID)
		return checkedPlanItem{}
	}
	for _, row := range []struct {
		name, link, requester, decider string
		browser, confirmed             bool
	}{
		{name: "version 1 by Alice", link: ref + "@v1", requester: "alice", decider: "alice", confirmed: true},
		{name: "version 2 is not by Alice", link: ref + "@v2", requester: "alice", decider: "alice"},
		{name: "version 2 by Bob", link: ref + "@v2", requester: "bob", decider: "bob", confirmed: true},
		{name: "pinned block does not prove its original author's decision", link: block + "@v1", requester: "alice", decider: "alice"},
		{name: "pinned block in version 2 is not by Alice", link: block + "@v2", requester: "alice", decider: "alice"},
		{name: "pinned block does not borrow the author of another block", link: ref + "#b-standing@v2", requester: "bob", decider: "bob"},
		{name: "pinned block version does not exist", link: block + "@v42", requester: "alice", decider: "alice"},
		{name: "requester differs from author", link: ref + "@v2", requester: "alice", decider: "bob"},
		{name: "version does not exist", link: ref + "@v42", requester: "alice", decider: "alice"},
		{name: "version exceeds the column", link: ref + "@v2147483648", requester: "alice", decider: "alice"},
		{name: "malformed dashboard version", link: dashboard + "?v=1&v=2", requester: "bob", decider: "bob"},
		{name: "dashboard version 1", link: dashboard + "?v=1", requester: "alice", decider: "alice", confirmed: true},
		{name: "dashboard version 2", link: dashboard + "?v=2", requester: "alice", decider: "alice"},
		{name: "live text is not by Alice", link: ref, requester: "alice", decider: "alice"},
		{name: "live text by Bob", link: ref, requester: "bob", decider: "bob", confirmed: true},
		{name: "live block rewritten by Bob is not Alice's", link: block, requester: "alice", decider: "alice"},
		{name: "live block by Bob", link: block, requester: "bob", decider: "bob", confirmed: true},
		{name: "unchanged live block keeps Alice's earlier authorship", link: ref + "#b-standing", requester: "alice", decider: "alice", confirmed: true},
		{name: "live block whose index is owed is not confirmed for Alice", link: deferredBlock, requester: "alice", decider: "alice"},
		{name: "live block is confirmed for Bob after indexing", link: deferredBlock, requester: "bob", decider: "bob", confirmed: true},
		{name: "project dashboard hidden", link: privateAlias, requester: "alice", decider: "alice"},
		{name: "project dashboard visible", link: privateAlias, requester: "alice", decider: "alice", browser: true, confirmed: true},
		{name: "unsettled live text", link: ref, requester: "bob", decider: "bob"},
		{name: "unsettled live block", link: block, requester: "bob", decider: "bob"},
		{name: "version with two authors", link: ref + "@v3", requester: "alice", decider: "alice"},
	} {
		t.Run(row.name, func(t *testing.T) {
			switch row.name {
			case "live block is confirmed for Bob after indexing":
				reconcileBlockIndexPass(t, rig.deps)
				requireIndexedAt(t, rig.database, deferred.ID, 2)
			case "unsettled live text":
				pending := shipIt("Alice wrote another decision that has not settled.") + "\n"
				if _, err := replaceDocumentText(rig.database, rig.deps.Docs, decision.ID, pending, model.Actor{Kind: "user", ID: "alice", Proven: true}); err != nil {
					t.Fatal(err)
				}
				read := rig.asPerson(t, http.MethodGet, "/api/v1/artifacts/"+decision.ID+"/text", nil)
				if read.Code != http.StatusOK {
					t.Fatalf("read the unsettled text: %d %s", read.Code, read.Body)
				}
				if got := decodeBody[artifactText](t, read); !got.Unsettled || got.Version == nil || *got.Version != 2 {
					t.Fatalf("read the unsettled text: %s", read.Body)
				}
			case "version with two authors":
				bob := model.Actor{Kind: "user", ID: "bob", Proven: true}
				if _, err := replaceDocumentText(rig.database, rig.deps.Docs, decision.ID, shipIt("Bob edited the unsettled decision.")+"\n", bob); err != nil {
					t.Fatal(err)
				}
				saved, err := settleDocumentVersion(rig.database, rig.deps.Docs, decision.ID, bob)
				if err != nil || !saved.Wrote || saved.Version.Number != 3 || len(saved.Version.Authors) != 2 {
					t.Fatalf("settle the two authors' edits: %+v, %v", saved, err)
				}
			}
			before := item(t, row.requester)
			body := map[string]any{
				"note": "Record the linked decision.",
				"changes": []map[string]any{{
					"item_id": before.ID, "revision": before.Version, "state": "dropped", "reason": "Retire the job",
					"requested_by": map[string]string{"person": row.requester, "link": row.link},
					"decided_by":   map[string]string{"person": row.decider, "link": row.link},
				}},
			}
			path := base + "/plan-updates"
			var request *http.Request
			if row.browser {
				request = newDispatchRequest(t, http.MethodPost, path, body, "alice")
			} else {
				request = rig.caller.presenting(t, http.MethodPost, path, scopedToken, body)
			}
			request.Header.Set(contracts.IdempotencyKeyHeader, "artifact-decision-"+before.ID+"-"+strconv.FormatInt(before.Version, 10))
			if wrote := rig.serve(request); wrote.Code != http.StatusOK {
				t.Fatalf("drop referencing %s: %d %s", row.link, wrote.Code, wrote.Body)
			}
			got := item(t, row.requester)
			if got.State != "dropped" || got.Version != before.Version+1 || got.Decided == nil || got.Decided.Confirmed != row.confirmed {
				t.Errorf("drop referencing %s (%s requested, %s decided) = %+v, decision %+v; want dropped and confirmed=%t",
					row.link, row.requester, row.decider, got, got.Decided, row.confirmed)
			}
		})
	}
}

func TestPlanDropConfirmsTheFirstRequester(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{issueCreateScope: true})
	issue := rig.issue(t, brokerTestProject, "Retire a job at the requester's decision", nil)
	createIssueDocument(t, rig.handler, issue, "plan.md", ":::plan_task{#cancel}\nCancel the old job.\n:::\n")
	decision := createIssueDocument(t, rig.handler, issue, "decision.md", "Alice decided to cancel.\n")
	link := "dispatch://" + issue + "/artifact/" + decision.Slug + "@v1"
	base := "/api/v2/issues/" + issue
	type itemWithRequester struct {
		checkedPlanItem
		Requested *struct {
			Person string `json:"person"`
		} `json:"requested_by"`
	}
	read := func() itemWithRequester {
		t.Helper()
		resp := rig.asPerson(t, http.MethodGet, base+"/items", nil)
		requireTaken(t, "read the cancellation item", resp, http.StatusOK)
		items := decodeBody[struct {
			Items []itemWithRequester `json:"items"`
		}](t, resp).Items
		if len(items) != 1 || items[0].Block != "cancel" {
			t.Fatalf("read items = %+v, want the cancel item", items)
		}
		return items[0]
	}
	write := func(key string, change map[string]any) {
		t.Helper()
		before := read()
		change["item_id"], change["revision"] = before.ID, before.Version
		req := newDispatchRequest(t, http.MethodPost, base+"/plan-updates", map[string]any{
			"note": "Record the requester or decision.", "changes": []map[string]any{change},
		}, "alice")
		req.Header.Set(contracts.IdempotencyKeyHeader, key)
		requireTaken(t, key, rig.serve(req), http.StatusOK)
	}
	for _, requester := range []string{"alice", "bob"} {
		write("request-"+requester, map[string]any{
			"requested_by": map[string]string{"person": requester, "link": "https://example.com/request"},
		})
		if got := read(); got.Requested == nil || got.Requested.Person != requester {
			t.Fatalf("latest requester = %+v, want %s", got.Requested, requester)
		}
	}
	write("alice-drops", map[string]any{
		"state": "dropped", "reason": "Retire the job.",
		"decided_by": map[string]string{"person": "alice", "link": link},
	})
	if got := read(); got.State != "dropped" || got.Decided == nil || !got.Decided.Confirmed {
		t.Fatalf("the original requester Alice's own decision was not confirmed: %+v", got.Decided)
	}
}

func TestPlanDropDoesNotConfirmAStaleBlockAuthor(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name     string
		deferred bool
	}{
		{name: "index_reconciled_after_author_read", deferred: true},
		{name: "new_version_after_author_read"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			const blockBound = 8
			// Match the block author read in both the split and guarded implementations.
			held := newHeldStatement(t, "changed.authors")
			defer held.let()
			rig := newPrivateProjectRig(t, testServerOptions{
				issueCreateScope: true, settle: pastTheRun, deferBlockIndexBlocks: blockBound, tracer: held,
			})
			issue := rig.issue(t, brokerTestProject, "Retire a job", nil)
			source := rig.issue(t, brokerTestProject, "Decide whether to retire the job", nil)
			createIssueDocument(t, rig.handler, issue, "plan.md",
				":::plan_task{#alice}\nAlice's job.\n:::\n\n:::plan_task{#bob}\nBob's job.\n:::\n")
			decision := createIssueDocument(t, rig.handler, source, "decision.md", shipIt("Alice decided to cancel.")+"\n")
			requireIndexedAt(t, rig.database, decision.ID, 1)
			link := "dispatch://" + source + "/artifact/" + decision.Slug + "#b-ship%5Fit"
			uploads := "/api/v1/issues/" + source + "/artifacts"
			upload := func(extra string) time.Time {
				t.Helper()
				revised := dispatchRequest(t, rig.handler, http.MethodPost, uploads, map[string]any{
					"name": "decision.md", "content": shipIt("Bob decided to keep the job.") + "\n" + extra,
					"precondition": uploadBaseNamed(t, rig.handler, uploads, "decision.md"),
				}, "bob")
				if revised.Code != http.StatusCreated {
					t.Fatalf("Bob's upload: %d %s", revised.Code, revised.Body)
				}
				got := decodeBody[uploadedArtifact](t, revised)
				if got.Artifact.ID != decision.ID || got.Version.Number != 2 {
					t.Fatalf("Bob's upload wrote %s version %d, want %s version 2", got.Artifact.ID, got.Version.Number, decision.ID)
				}
				return got.Version.CreatedAt
			}
			var commitIndex func()
			if scenario.deferred {
				versionAt := upload("\n" + strings.Repeat("- More context.\n", blockBound))
				if indexed := blockIndexVersion(t, rig.database, decision.ID); indexed != nil {
					t.Fatalf("Bob's rewrite indexed version %d, want it to owe its index", *indexed)
				}
				versionRead := rig.asPerson(t, http.MethodGet, "/api/v1/artifacts/"+decision.ID+"/versions/2?blocks=true", nil)
				requireTaken(t, "read stored version 2", versionRead, http.StatusOK)
				version := decodeBody[versionBlocksAnswer](t, versionRead)
				if version.Blocks == nil || len(*version.Blocks) == 0 {
					t.Fatal("the version to index has no blocks")
				}
				// Index this document in its owner's transaction. A whole-store pass might
				// also need the check-in's unrelated issue lock.
				ctx := testwait.Context(t)
				index, err := rig.database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer index.Rollback(t.Context())
				if err := store.LockOwner(ctx, index, store.IssueOwner(source)); err != nil {
					t.Fatal(err)
				}
				_, won, stated, err := refs.IndexBlocks(ctx, index, decision.ID, 2, versionAt,
					version.Markdown, *version.Blocks, nil, nil, text.Origins{}, refs.TypedFacts{})
				if err != nil || !won {
					t.Fatalf("prepare index for version 2: won=%t, err=%v", won, err)
				}
				if err := graphstore.Caused(ctx, index, stated, graphstore.NoEvent); err != nil {
					t.Fatal(err)
				}
				commitIndex = func() {
					if err := index.Commit(ctx); err != nil {
						t.Fatalf("publish the linked document's index while check-in is held: %v", err)
					}
				}
			}
			if blocks, _ := readIndexedBlocks(t, rig.database, decision.ID); blocks["ship_it"].ChangedVersion != 1 {
				t.Fatalf("block before check-in = %+v, want Alice's version 1", blocks["ship_it"])
			}

			base := "/api/v2/issues/" + issue
			item := func(blockID string) checkedPlanItem {
				t.Helper()
				read := rig.asPerson(t, http.MethodGet, base+"/items", nil)
				if read.Code != http.StatusOK {
					t.Fatalf("read item: %d %s", read.Code, read.Body)
				}
				items := decodeBody[struct {
					Items []checkedPlanItem `json:"items"`
				}](t, read).Items
				for _, item := range items {
					if item.Block == blockID {
						return item
					}
				}
				t.Fatalf("read items = %+v, want the %s item", items, blockID)
				return checkedPlanItem{}
			}
			drop := func(person string) *http.Request {
				t.Helper()
				before := item(person)
				decision := map[string]string{"person": person, "link": link}
				request := newDispatchRequest(t, http.MethodPost, base+"/plan-updates", map[string]any{
					"note": "Record the linked decision.",
					"changes": []map[string]any{{
						"item_id": before.ID, "revision": before.Version, "state": "dropped", "reason": "Retire the job",
						"requested_by": decision, "decided_by": decision,
					}},
				}, "alice")
				request.Header.Set(contracts.IdempotencyKeyHeader, "block-decision-"+person)
				return request.WithContext(testwait.Context(t))
			}
			check := func(response *httptest.ResponseRecorder, person string, confirmed bool) {
				t.Helper()
				if response.Code != http.StatusOK {
					t.Fatalf("drop for %s: %d %s", person, response.Code, response.Body)
				}
				got := item(person)
				if got.State != "dropped" || got.Decided == nil || got.Decided.Confirmed != confirmed {
					t.Errorf("drop for %s: state=%q decision=%+v, want dropped and confirmed=%t", person, got.State, got.Decided, confirmed)
				}
			}

			request := drop("alice")
			held.armed.Store(true)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- rig.serve(request) }()
			testwait.Until(t, "the linked block author query to finish", func() (string, bool) {
				select {
				case <-held.reached:
					return "held", true
				case response := <-answered:
					t.Fatalf("check-in answered before the block author query stopped: %d %s", response.Code, response.Body)
				default:
				}
				return "not yet held", false
			})
			if scenario.deferred {
				commitIndex()
			} else {
				upload("")
			}
			requireIndexedAt(t, rig.database, decision.ID, 2)
			held.let()
			check(awaitAnswer(t, answered, "the check-in for Alice"), "alice", false)
			check(rig.serve(drop("bob")), "bob", true)
		})
	}
}

func TestPlanCheckInIsAtomicAndDoesNotWriteThePlan(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	issue := createPlainIssue(t, rig.handler, brokerTestProject)
	const planText = ":::plan_task{#review}\nReview the draft.\n:::\n\n" +
		":::plan_task{#ship}\nShip the draft.\n:::\n\n:::plan_task{#cancel}\nCancel the old job.\n:::\n"
	plan := createIssueDocument(t, rig.handler, issue, "plan.md", planText)
	comment := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]string{"body": "Retire the old job."})
	if comment.Code != http.StatusCreated {
		t.Fatalf("decision comment: %d %s", comment.Code, comment.Body)
	}
	decision := "dispatch://" + issue + "/comment/" + decodeBody[model.Comment](t, comment).ID
	caller := newBrokerCaller(t)
	cred := liveNamedToken(caller.jkt)
	rig.broker.Says("check-in", cred)
	foreign := newBrokerCaller(t)
	foreignCred := liveNamedToken(foreign.jkt)
	foreignCred.Session = "unrelated-session"
	rig.broker.Says("foreign", foreignCred)
	base := "/api/v2/issues/" + issue
	items := func() map[string]checkedPlanItem {
		t.Helper()
		result := rig.asPerson(t, http.MethodGet, base+"/items", nil)
		if result.Code != http.StatusOK {
			t.Fatalf("items: %d %s", result.Code, result.Body)
		}
		read := decodeBody[struct {
			Items []checkedPlanItem `json:"items"`
		}](t, result)
		byBlock := make(map[string]checkedPlanItem, len(read.Items))
		for _, item := range read.Items {
			byBlock[item.Block] = item
		}
		return byBlock
	}
	before := items()
	if len(before) != 3 {
		t.Fatalf("initial items: %+v", before)
	}
	for name, item := range before {
		if item.ID == "" || item.Version < 1 || item.Kind != "owner" || item.State != "open" {
			t.Fatalf("before %s: %+v", name, item)
		}
	}
	change := func(name string, fields map[string]any) map[string]any {
		fields["item_id"] = before[name].ID
		fields["revision"] = before[name].Version
		return fields
	}
	send := func(key string, note string, changes ...map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		req := caller.presenting(t, http.MethodPost, base+"/plan-updates", "check-in", map[string]any{"note": note, "changes": changes})
		req.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.serve(req)
	}
	const versionCount = `select count(*) from artifact_versions where artifact_id = $1`
	ctx := context.Background()
	versions := func() int {
		t.Helper()
		var count int
		if err := rig.database.Pool.QueryRow(ctx, versionCount, plan.ID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	events := func() int64 {
		t.Helper()
		return countRows(t, rig.database, "select count(*) from events where type = 'plan.updated'")
	}
	originalVersions := versions()
	writeHead(t, rig.database, "acme/widget", 78, newHeadCommit, "open", "")
	moves := []map[string]any{
		change("review", map[string]any{"state": "waiting", "holder_session": cred.Session, "waits_on": map[string]string{"kind": "pull_request", "ref": "https://github.com/Acme/Widget/pull/78"}, "check_at": time.Now().UTC().Add(time.Hour)}),
		change("ship", map[string]any{"state": "done", "evidence_url": "https://example.com/review"}),
		change("cancel", map[string]any{"state": "dropped", "reason": "No longer needed", "requested_by": map[string]string{"person": brokerTestPerson, "link": decision}, "decided_by": map[string]string{"person": "else@example.com", "link": decision}}),
	}
	note := strings.Repeat("a", 500)
	if refused := send("bad-note", note+"a", moves...); refused.Code != http.StatusBadRequest {
		t.Fatalf("long note: %d %s", refused.Code, refused.Body)
	}
	if refused := send("bad-batch", "atomic control", moves[0], change("ship", map[string]any{"state": "done"})); refused.Code != http.StatusBadRequest {
		t.Fatalf("missing evidence: %d %s", refused.Code, refused.Body)
	}
	if refused := send("late-check", "late wait", change("review", map[string]any{
		"state": "waiting", "waits_on": map[string]string{"kind": "time"}, "check_at": time.Now().UTC().Add(25 * time.Hour),
	})); refused.Code != http.StatusBadRequest {
		t.Fatalf("check more than 24 hours ahead: %d %s", refused.Code, refused.Body)
	}
	if after := items(); after["review"].State != "open" || after["review"].Version != before["review"].Version || events() != 0 {
		t.Fatalf("refused batch changed state: %+v", after)
	}
	for range 2 {
		if got := send("check-in-once", note, moves...); got.Code != http.StatusOK {
			t.Fatalf("check-in or replay: %d %s", got.Code, got.Body)
		}
	}
	after := items()
	if after["review"].State != "waiting" || after["review"].Holder != cred.Session || after["ship"].State != "done" || after["cancel"].State != "dropped" || after["cancel"].Decided == nil || after["cancel"].Decided.Confirmed {
		t.Fatalf("check-in changes or decision provenance: %+v", after)
	}
	if got := events(); got != 1 {
		t.Fatalf("replayed check-in wrote %d events", got)
	}
	var notify, settled bool
	if err := rig.database.Pool.QueryRow(ctx, `select notify, published_at is not null from events where type = 'plan.updated'`).Scan(&notify, &settled); err != nil || notify || !settled {
		t.Fatalf("check-in entered delivery: notify=%v settled=%v err=%v", notify, settled, err)
	}
	if got := versions(); got != originalVersions {
		t.Fatalf("check-in wrote document versions: before=%d after=%d", originalVersions, got)
	}
	if stale := send("stale", "stale control", moves[0]); stale.Code != http.StatusConflict {
		t.Fatalf("stale revision: %d %s", stale.Code, stale.Body)
	}
	body := map[string]any{"note": "foreign control", "changes": []map[string]any{{"item_id": after["review"].ID, "revision": after["review"].Version, "state": "open"}}}
	req := foreign.presenting(t, http.MethodPost, base+"/plan-updates", "foreign", body)
	req.Header.Set(contracts.IdempotencyKeyHeader, "foreign")
	if got := rig.serve(req); got.Code != http.StatusForbidden {
		t.Fatalf("foreign holder: %d %s", got.Code, got.Body)
	}
	if got := events(); got != 1 {
		t.Fatalf("refused updates wrote %d events", got)
	}
	history := func(query string) planCheckInPage {
		t.Helper()
		got := rig.asPerson(t, http.MethodGet, base+"/plan-updates"+query, nil)
		if got.Code != http.StatusOK {
			t.Fatalf("check-in history: %d %s", got.Code, got.Body)
		}
		return decodeBody[planCheckInPage](t, got)
	}
	first := history("")
	if len(first.Items) != 1 || first.Items[0].Note != note || !first.Items[0].Actor.Proven ||
		first.Items[0].Actor.ID != cred.Session || len(first.Items[0].Changes) != 3 ||
		first.Items[0].Changes[0].From.State != "open" || first.Items[0].Changes[0].To.State != "waiting" {
		t.Fatalf("first history row lost its change or actor: %+v", first)
	}
	if wait := first.Items[0].Changes[0].To.WaitsOn; wait == nil || wait.Ref != "acme/widget#78" {
		t.Fatalf("check-in did not normalize the pull request wait: %+v", wait)
	}
	if wrote := send("confirmed-drop", "Link the actual decision", map[string]any{
		"item_id": after["cancel"].ID, "revision": after["cancel"].Version,
		"decided_by": map[string]string{"person": brokerTestPerson, "link": decision},
	}); wrote.Code != http.StatusOK {
		t.Fatalf("record the actual decision: %d %s", wrote.Code, wrote.Body)
	}
	if got := items()["cancel"]; got.Decided == nil || !got.Decided.Confirmed {
		t.Fatalf("author probe did not confirm the person's own decision: %+v", got)
	}
	newest := history("?limit=1")
	if len(newest.Items) != 1 || newest.Items[0].Note != "Link the actual decision" ||
		newest.Total != 2 || newest.Limit != 1 || newest.Offset != 0 ||
		newest.NextBefore == nil || *newest.NextBefore != newest.Items[0].Seq {
		t.Fatalf("first page: %+v", newest)
	}
	prev := history("?before=" + strconv.Itoa(*newest.NextBefore) + "&limit=1")
	if len(prev.Items) != 1 || prev.Items[0].Seq != first.Items[0].Seq || prev.Total != 1 || prev.NextBefore != nil {
		t.Fatalf("second page: %+v", prev)
	}
	filtered := history("?after=" + strconv.Itoa(first.Items[0].Seq) + "&offset=1&limit=1")
	if len(filtered.Items) != 0 || filtered.Total != 1 || filtered.Offset != 1 || filtered.NextBefore != nil {
		t.Fatalf("offset after a lower sequence: %+v", filtered)
	}
	latest := decodeBody[issueItems](t, rig.asPerson(t, http.MethodGet, base+"/items", nil)).LatestCheckIn
	if latest == nil || latest.Seq != *newest.NextBefore {
		t.Fatalf("latest summary disagrees with the history: %+v", latest)
	}
	if wrote := issueDocumentUpload(t, rig.handler, issue, "plan.md", strings.Replace(planText, "Review the draft.", "Review the changed draft.", 1)); wrote.Code != http.StatusCreated {
		t.Fatalf("document version control: %d %s", wrote.Code, wrote.Body)
	}
	if got := versions(); got <= originalVersions {
		t.Fatalf("version probe did not see document edit: %d", got)
	}
}

func TestPlanCheckInCannotWriteLegionTaskState(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	parent := createPlainIssue(t, rig.handler, brokerTestProject)
	if patched := rig.asPerson(t, http.MethodPatch, "/api/v2/issues/"+parent, map[string]any{"labels": []string{"legion"}}); patched.Code != http.StatusOK {
		t.Fatalf("label the parent: %d %s", patched.Code, patched.Body)
	}
	child := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]string{"project": brokerTestProject, "parent": parent, "title": "Check the selected plan"})
	if child.Code != http.StatusCreated {
		t.Fatalf("create child: %d %s", child.Code, child.Body)
	}
	issue := decodeBody[model.Issue](t, child).Key
	const stage = ":::plan_task{#build steps=\"implementer\"}\nBuild it.\n:::\n"
	const owned = ":::plan_task{#organize}\nOrganize a review.\n:::\n"
	plan := createIssueDocument(t, rig.handler, issue, "plan.md", stage+"\n"+owned)
	base := "/api/v2/issues/" + issue
	read := func() issueItems {
		t.Helper()
		got := rig.asPerson(t, http.MethodGet, base+"/items", nil)
		if got.Code != http.StatusOK {
			t.Fatalf("read plan items: %d %s", got.Code, got.Body)
		}
		return decodeBody[issueItems](t, got)
	}
	before := read()
	if !before.LegionManaged || len(before.Items) != 2 || before.Items[0].Kind != "owner" || before.Items[0].BlockID != "build" {
		t.Fatalf("before selecting a plan: %+v", before)
	}
	caller := newBrokerCaller(t)
	rig.broker.Says("daemon", liveDaemonToken(caller.jkt))
	path := "/api/v1/issues/" + issue + "/plans/cea96600-f8bc-44bd-93dd-6414f2d02110"
	selectPlan := func(version int) {
		t.Helper()
		saved := rig.serve(caller.presenting(t, http.MethodPut, path, "daemon", map[string]any{
			"generation": 3, "source": "owner", "artifact_id": plan.ID, "version": version,
			"tasks": []map[string]any{{"id": "build", "steps": []string{"implementer"}}},
		}))
		if saved.Code != http.StatusOK {
			t.Fatalf("register the selected plan: %d %s", saved.Code, saved.Body)
		}
	}
	selectPlan(1)
	after := read()
	if len(after.Items) != 2 || after.Items[0].Kind != "legion" || after.Items[0].BlockID != "build" ||
		after.Items[0].Steps == nil || len(*after.Items[0].Steps) != 1 || (*after.Items[0].Steps)[0].State != "not started" {
		t.Fatalf("selected plan and steps: %+v", after)
	}
	try := func(id string, selector string, value string, revision int64) *httptest.ResponseRecorder {
		t.Helper()
		req := withPerson(brokerRequest(t, http.MethodPost, base+"/plan-updates", map[string]any{
			"note": "State change", "changes": []map[string]any{{selector: value, "revision": revision, "state": "open"}},
		}, "", ""), brokerTestPerson)
		req.Header.Set(contracts.IdempotencyKeyHeader, id)
		return rig.serve(req)
	}
	if got := try("legion-block", "block_id", "build", 1); got.Code != http.StatusConflict || !strings.Contains(got.Body.String(), "PLAN_ITEM_LEGION") {
		t.Fatalf("change selected task by block id: %d %s", got.Code, got.Body)
	}
	if got := try("legion-id", "item_id", after.Items[0].ItemID, 1); got.Code != http.StatusConflict || !strings.Contains(got.Body.String(), "PLAN_ITEM_LEGION") {
		t.Fatalf("change selected task by item id: %d %s", got.Code, got.Body)
	}
	stepsPath := "/api/v1/issues/" + issue + "/steps"
	selectedBefore := rig.asPerson(t, http.MethodGet, stepsPath, nil)
	if got := try("owner-id", "item_id", after.Items[1].ItemID, after.Items[1].Revision); got.Code != http.StatusOK {
		t.Fatalf("change owner item on a Legion issue: %d %s", got.Code, got.Body)
	}
	if got := rig.asPerson(t, http.MethodGet, stepsPath, nil); got.Code != http.StatusOK || got.Body.String() != selectedBefore.Body.String() {
		t.Fatalf("check-in changed the plan Legion selected: before=%s after=%s", selectedBefore.Body, got.Body)
	}
	if wrote := issueDocumentUpload(t, rig.handler, issue, "plan.md", owned); wrote.Code != http.StatusCreated {
		t.Fatalf("remove the source block: %d %s", wrote.Code, wrote.Body)
	}
	dropped := read()
	if len(dropped.Items) != 2 || dropped.Items[0].Kind != "legion" || dropped.Items[0].RemovedAt != nil {
		t.Fatalf("removing selected work made another owner item: %+v", dropped)
	}
	if wrote := issueDocumentUpload(t, rig.handler, issue, "plan.md", stage+"\n"+owned); wrote.Code != http.StatusCreated {
		t.Fatalf("restore the source block: %d %s", wrote.Code, wrote.Body)
	}
	selectPlan(3)
	if got := rig.asPerson(t, http.MethodGet, stepsPath, nil); got.Code != http.StatusOK || got.Body.String() == selectedBefore.Body.String() {
		t.Fatalf("selected-plan probe missed a real selection change: %d %s", got.Code, got.Body)
	}
}

func TestPlanItemsReadOnlyTheSelectedGeneration(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	issue := createPlainIssue(t, rig.handler, brokerTestProject)
	v2 := "/api/v2/issues/" + issue
	if got := rig.asPerson(t, http.MethodPatch, v2, map[string]any{"labels": []string{"legion"}}); got.Code != http.StatusOK {
		t.Fatalf("label the issue: %d %s", got.Code, got.Body)
	}
	caller := newBrokerCaller(t)
	rig.broker.Says("daemon", liveDaemonToken(caller.jkt))
	v1 := "/api/v1/issues/" + issue
	write := func(path string, body map[string]any) string {
		t.Helper()
		id := uuid.NewString()
		if got := rig.serve(caller.presenting(t, http.MethodPut, v1+path+id, "daemon", body)); got.Code != http.StatusOK {
			t.Fatalf("write %s%s: %d %s", path, id, got.Code, got.Body)
		}
		return id
	}
	plan := func(generation int, steps ...string) string {
		return write("/plans/", map[string]any{
			"generation": generation, "source": "default",
			"tasks": []map[string]any{{"id": "default", "steps": steps}},
		})
	}
	selected := plan(2, "implementer:main", "reviewer+tester")
	plan(1, "implementer", "reviewer")
	run := func(generation, place, minute int, role, result string) string {
		body := map[string]any{
			"generation": generation, "task": "default", "step": place, "kind": "step", "role": role, "started_at": at(minute),
		}
		if result != "" {
			body["result"], body["ended_at"] = result, at(minute+1)
		}
		if result == "failed" {
			body["returned_to"] = 1
		}
		return write("/steps/", body)
	}
	older := run(1, 2, 0, "reviewer", "passed")
	retry := run(2, 1, 4, "implementer", "")
	first := run(2, 1, 2, "implementer", "failed")
	newer := run(3, 3, 6, "tester", "passed")
	want := []model.PlannedStep{
		{Step: 1, Name: "implementer:main", State: "running"},
		{Step: 2, Name: "reviewer", State: "not started"},
		{Step: 3, Name: "tester", State: "not started"},
	}
	history := readSteps(t, rig.handler, issue).Tasks
	if len(history) != 1 || !slices.Equal(history[0].Planned, want) {
		t.Fatalf("historical reader's planned steps: %+v, want %v", history, want)
	}
	var ids []string
	for _, step := range history[0].Steps {
		ids = append(ids, step.ID)
	}
	if !slices.Equal(ids, []string{older, first, retry, newer}) || history[0].Steps[2].Attempt != 2 {
		t.Fatalf("historical runs or retry attempt changed: %+v", history[0].Steps)
	}

	// Make decoding either unselected generation fail without changing its generation.
	tag, err := rig.database.Pool.Exec(context.Background(), `
		update workflow_nodes set made_by = '"not an actor"'::jsonb where kind = 'step' and id in ($1, $2)
	`, older, newer)
	if err != nil || tag.RowsAffected() != 2 {
		t.Fatalf("inject two unreadable runs: %v, %v", tag, err)
	}
	if got := dispatchRequest(t, rig.handler, http.MethodGet, v1+"/steps", nil, "alice"); got.Code != http.StatusInternalServerError {
		t.Fatalf("historical reader did not detect the unreadable runs: %d %s", got.Code, got.Body)
	}
	got := rig.asPerson(t, http.MethodGet, v2+"/items", nil)
	if got.Code != http.StatusOK {
		t.Fatalf("read plan items without decoding unselected runs: %d %s", got.Code, got.Body)
	}
	items := decodeBody[issueItems](t, got).Items
	if len(items) != 1 || items[0].ItemID != selected+"/default" || items[0].Kind != "legion" ||
		items[0].BlockID != "" || items[0].Steps == nil || !slices.Equal(*items[0].Steps, want) {
		t.Fatalf("selected plan's items: %+v, want %s/default with %v", items, selected, want)
	}
}

func TestAcceptanceReusedBlockRefusesTheFormerItemsRevision(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	issue := createPlainIssue(t, rig.handler, brokerTestProject)
	const original = ":::plan_task{#review}\nReview the draft.\n:::\n"
	const replacement = ":::plan_task{#review}\nReview the published report.\n:::\n"
	createIssueDocument(t, rig.handler, issue, "plan.md", original)
	base := "/api/v2/issues/" + issue
	read := func() planItem {
		t.Helper()
		got := rig.asPerson(t, http.MethodGet, base+"/items", nil)
		if got.Code != http.StatusOK {
			t.Fatalf("read items: %d %s", got.Code, got.Body)
		}
		items := decodeBody[issueItems](t, got).Items
		if len(items) != 1 || items[0].BlockID != "review" || items[0].ItemID == "" {
			t.Fatalf("did not read the review item: %s", got.Body)
		}
		return items[0]
	}
	before := read()
	caller := newBrokerCaller(t)
	rig.broker.Says("review-session", liveNamedToken(caller.jkt))
	checkIn := func(key, field, selector string, revision int64, want int) {
		t.Helper()
		r := caller.presenting(t, http.MethodPost, base+"/plan-updates", "review-session", map[string]any{
			"note": "The review passed.", "changes": []map[string]any{{field: selector, "revision": revision,
				"state": "done", "evidence_url": "https://example.com/old-draft-review"}},
		})
		r.Header.Set(contracts.IdempotencyKeyHeader, key)
		got := rig.serve(r)
		if got.Code != want {
			t.Fatalf("%s check-in: got HTTP %d, want %d: %s", key, got.Code, want, got.Body)
		}
	}
	checkIn("initial", "item_id", before.ItemID, before.Revision, http.StatusOK)
	for _, markdown := range []string{"No review is pending.\n", replacement} {
		if got := issueDocumentUpload(t, rig.handler, issue, "plan.md", markdown); got.Code != http.StatusCreated {
			t.Fatalf("write plan: %d %s", got.Code, got.Body)
		}
	}
	after := read()
	if after.ItemID == before.ItemID || after.State != "open" {
		t.Fatalf("the fixture did not create distinct open work: %+v", after)
	}
	checkIn("old-item", "item_id", before.ItemID, before.Revision, http.StatusConflict)
	checkIn("old-block", "block_id", before.BlockID, before.Revision, http.StatusConflict)
	if item := read(); item.ItemID != after.ItemID || item.Revision != after.Revision || item.State != after.State {
		t.Fatalf("the stale write modified the new item: before=%+v after=%+v", after, item)
	}
}
