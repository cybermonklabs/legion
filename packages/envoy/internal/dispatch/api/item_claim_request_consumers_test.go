package api

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const itemConsumerRepo = "acme/widgets"

var itemConsumerNumbers = []int{7101, 7102, 7103, 7104, 7105}

type itemConsumerFixture struct {
	accessFixture
	visible string
	hidden  string
	at      time.Time
}

func newItemConsumerFixture(t *testing.T) itemConsumerFixture {
	t.Helper()
	return newItemConsumerFixtureOn(t, testServerOptions{})
}

func newItemConsumerFixtureOn(t *testing.T, options testServerOptions) itemConsumerFixture {
	t.Helper()
	f := newAccessFixture(t, options)
	rig := itemConsumerFixture{accessFixture: f, visible: f.project(t, "ITEMOPEN"), hidden: f.project(t, "ITEMHIDE"),
		at: time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)}
	seedExec(t, f.database, "set both canonical issue repositories", `update projects set default_repo=$1 where key in ('ITEMOPEN','ITEMHIDE')`, itemConsumerRepo)
	wantStatus(t, "list the limited reader on visible work", f.send(t, http.MethodPut,
		"/api/v2/projects/ITEMOPEN/access/persons/"+accessRestricted, nil, accessOwner), http.StatusOK)
	for _, number := range itemConsumerNumbers {
		source := "external_link"
		if number == 7101 {
			source = "branch"
		}
		seedExec(t, f.database, "store a visibly attributed pull request", `insert into pull_request_heads
			(repo,number,head_sha,head_ref,base_ref,state,issue_key,attribution_source,attribution_complete,title,url,event_at,checked_at)
			values($1,$2,$3,$4,'main','open',$5,$6,true,'Visible work',$7,$8,$8)`,
			itemConsumerRepo, number, fmt.Sprintf("%040d", number), rig.branch(number), rig.visible, source,
			fmt.Sprintf("https://github.com/%s/pull/%d", itemConsumerRepo, number), rig.at)
		seedExec(t, f.database, "link visible work to its pull request", `insert into issue_external_links(issue_key,url,kind) values($1,$2,'url')`,
			rig.visible, fmt.Sprintf("https://github.com/%s/pull/%d", itemConsumerRepo, number))
		rig.deliver(t, delivery.DeliveryPullRequest{Number: number, Title: "Visible work"})
	}
	for _, address := range []string{"https://github.com/acme/widgets/pull/7105/files", "https://github.com/acme/widgets/issues/60"} {
		seedExec(t, f.database, "store an additional hidden claim", `insert into issue_external_links(issue_key,url,kind) values($1,$2,'url')`, rig.hidden, address)
	}
	rig.recordGroup(t, rig.at, itemConsumerNumbers...)
	return rig
}

func (f itemConsumerFixture) branch(number int) string {
	if number == 7101 {
		return "legion/" + f.visible
	}
	return "work"
}

// deliver stores the delivery row of pr and, for each pull request but #7104, the words that Dispatch read of it. A new
// title makes the store forget the words that the row held.
func (f itemConsumerFixture) deliver(t *testing.T, pr delivery.DeliveryPullRequest) {
	t.Helper()
	pr.Repo, pr.Author, pr.IssueKey = itemConsumerRepo, "octocat", &f.visible
	pr.URL = fmt.Sprintf("https://github.com/%s/pull/%d", itemConsumerRepo, pr.Number)
	if err := delivery.UpsertPullRequest(t.Context(), f.database.Pool, pr); err != nil {
		t.Fatal(err)
	}
	if pr.Number == itemConsumerUnread {
		return
	}
	body, commit := "", "Complete commit without an issue key"
	if pr.Number == 7102 {
		body = "Closes https://github.com/acme/widgets/issues/60."
	}
	if pr.Number == 7103 {
		commit = "Complete commit for " + f.hidden
	}
	parsed := attributiontext.ReadBody(itemConsumerRepo, body)
	inputs := delivery.AttributionInputs{
		TitleOnlyKeys: attributiontext.Keys(pr.Title), TitleKeys: attributiontext.Keys(pr.Title, body),
		CitedIssues: parsed.Cites, BranchKeys: attributiontext.Keys(strings.ToUpper(f.branch(pr.Number))),
		CommitKeys: attributiontext.Keys(commit), BodyTrailerKeys: attributiontext.TrailerKeys(parsed.Trailers...),
		CommitTrailerKeys: []string{}, HeadRepo: new(itemConsumerRepo),
	}
	var listed time.Time
	if err := f.database.Pool.QueryRow(t.Context(), `select updated_at from delivery_pull_requests where repo=$1 and number=$2`,
		itemConsumerRepo, pr.Number).Scan(&listed); err != nil {
		t.Fatal(err)
	}
	if err := delivery.StoreAttributionInputs(t.Context(), f.database.Pool, itemConsumerRepo, pr.Number, listed, inputs, pr.Sessions); err != nil {
		t.Fatal(err)
	}
}

func (f itemConsumerFixture) recordGroup(t *testing.T, at time.Time, numbers ...int) {
	t.Helper()
	group := mergebot.Group{Repo: itemConsumerRepo, ID: uuid.Must(uuid.NewV7()), PassAt: at,
		Judgement: storetest.Judgement(t, f.database.Pool, at), BaseSHA: "base", Size: len(itemConsumerNumbers), Mode: mergebot.ModePrint}
	for _, number := range numbers {
		group.Members = append(group.Members, mergebot.Member{Number: number, Head: fmt.Sprintf("%040d", number),
			Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: f.visible, Project: "ITEMOPEN"}})
	}
	if recorded, err := mergebotstore.New(f.database.Pool).RecordGroup(t.Context(), group); err != nil || !recorded {
		t.Fatalf("record real merge-bot group: %t, %v", recorded, err)
	}
}

// checkIssueReaders takes the pull requests whose stored heads the reader may read as credited, and those that Dispatch
// admits from their present claims as evidence.
func (f itemConsumerFixture) checkIssueReaders(t *testing.T, login string, credited, evidence []int) {
	t.Helper()
	var revision string
	for offset := 0; offset <= len(credited); offset++ {
		target := fmt.Sprintf("/api/v2/issues/%s/pull-requests?limit=1&offset=%d", f.visible, offset)
		response := f.send(t, http.MethodGet, target, nil, login)
		requireTaken(t, "read item-filtered credited page", response, http.StatusOK)
		answer := decodeBody[pageOfIssuePullRequestV2](t, response)
		var numbers []int
		for _, item := range answer.Items {
			numbers = append(numbers, item.Number)
		}
		expected := credited[offset:min(offset+1, len(credited))]
		if answer.Total != len(credited) || !slices.Equal(numbers, expected) || answer.Revision == "" {
			t.Errorf("credited page as %s offset %d = %s; want total %d and %v", login, offset, response.Body, len(credited), expected)
		}
		if offset == 0 {
			revision = answer.Revision
		} else if answer.Revision != revision {
			t.Errorf("credited pages changed revision without a write: %q, %q", revision, answer.Revision)
		}
	}
	for _, version := range []string{"v1", "v2"} {
		target := "/api/" + version + "/issues/" + f.visible
		if version == "v2" {
			target += "?exclude=artifacts&include=blocker_evidence"
		}
		response := f.send(t, http.MethodGet, target, nil, login)
		requireTaken(t, "read the primary pull request and blocker evidence", response, http.StatusOK)
		answer := decodeBody[struct {
			PullRequest *issuePullRequest `json:"pull_request"`
			Evidence    struct {
				PullRequests []issueBlockerPull `json:"pull_requests"`
			} `json:"blocker_evidence"`
		}](t, response)
		if version == "v1" {
			primary, expected := 0, 0
			if answer.PullRequest != nil {
				primary = answer.PullRequest.Number
			}
			if len(credited) != 0 {
				expected = credited[len(credited)-1]
			}
			if primary != expected {
				t.Errorf("primary pull request as %s on %s = #%d; want #%d, where 0 is none", login, version, primary, expected)
			}
		}
		var numbers []int
		for _, pull := range answer.Evidence.PullRequests {
			numbers = append(numbers, pull.Number)
		}
		if version == "v2" && !slices.Equal(numbers, evidence) {
			t.Errorf("blocker evidence as %s on %s = %v; want %v", login, version, numbers, evidence)
		}
	}
	response := f.send(t, http.MethodGet, "/api/v2/issues/"+f.visible+"/pull-requests?limit=0", nil, login)
	if response.Code != http.StatusBadRequest {
		t.Errorf("invalid pull request page = %d %s; want 400", response.Code, response.Body)
	}
}

func (f itemConsumerFixture) checkMergeBot(t *testing.T, login string, want []int) {
	t.Helper()
	response := f.send(t, http.MethodGet, "/api/v2/merge-bot/groups?repo=acme/widgets&day=2026-12-07", nil, login)
	if login == accessRestricted {
		assertRankRouteRefusal(t, response, http.StatusForbidden, "RESTRICTED_MEMBER")
		return
	}
	requireTaken(t, "read item-filtered merge-bot members", response, http.StatusOK)
	answer := decodeBody[mergeBotGroupsV2](t, response)
	var numbers []int
	for _, group := range answer.Groups {
		for _, member := range group.Members {
			numbers = append(numbers, member.Number)
		}
	}
	if !slices.Equal(numbers, want) {
		t.Errorf("merge-bot members as %s = %v; want %v: %s", login, numbers, want, response.Body)
	}
}

func (f itemConsumerFixture) checkGoingWriter(t *testing.T, login string, want []int) {
	t.Helper()
	served := directServer(f.deps)
	ctx := served.requestContext(t.Context())
	caller := model.BrowserActor(login)
	question, err := served.recordGoingRequest(store.WithSystemWork(t.Context()), caller, "ITEMOPEN", "Explain visible pull requests")
	if err != nil {
		t.Fatal(err)
	}
	served.deps.Store = storetest.Request(t, f.database)
	hit := going.Hit{Kind: "issue", ID: f.visible, Href: "/issues/" + f.visible}
	texts, err := served.goingBodies(question.ID, caller)(ctx, []going.Hit{hit})
	if err != nil {
		t.Fatal(err)
	}
	fields := texts[hit.Key()].Fields
	for _, number := range itemConsumerNumbers {
		if strings.Contains(fields, fmt.Sprintf("#%d", number)) != slices.Contains(want, number) {
			t.Errorf("Going writer as %s = %q; want PR identities %v", login, fields, want)
		}
	}
	if _, err := appendGoingEvent(store.WithSystemWork(t.Context()), f.database.Pool, question.ID, going.Text(fields)); err != nil {
		t.Fatal(err)
	}
	if _, err := endGoingRun(store.WithSystemWork(t.Context()), f.database.Pool, question.ID, going.End(1, 1)); err != nil {
		t.Fatal(err)
	}
}

// makePrivateDuringARead makes the hidden project private once a read of the visible issue has read its caller's
// projects. That read may answer for the access before or after, but for one of them: it holds both the hidden issue that
// waits for the visible one and the pull request that the hidden project claims, or neither.
func (f itemConsumerFixture) makePrivateDuringARead(t *testing.T) {
	t.Helper()
	requireTaken(t, "have the hidden issue wait for the visible one", f.send(t, http.MethodPatch, "/api/v1/issues/"+f.hidden,
		map[string]any{"blocked_by": []string{f.visible}}, accessOwner), http.StatusOK)
	commits := storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL")
	handler, _, _ := newTestServer(t, testServerOptions{store: storetest.TracedStore(t, f.database, commits)})
	commits.Arm(func() { f.makePrivate(t, "ITEMHIDE") })
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+f.visible, nil, accessFull)
	if !commits.Fired() {
		t.Fatal("no project turned private while the issue was read")
	}
	requireTaken(t, "read the issue while a project turns private", response, http.StatusOK)
	answer := decodeBody[struct {
		PullRequest *issuePullRequest `json:"pull_request"`
		Blocks      []string          `json:"blocks"`
	}](t, response)
	if answer.PullRequest == nil {
		t.Fatalf("the read names no pull request, want #7101 or #7105: %s", response.Body)
	}
	if (answer.PullRequest.Number == 7105) != slices.Contains(answer.Blocks, f.hidden) {
		t.Errorf("one read names #%d and the blocked issues %v, which mixes the access before the project turned private with the access after",
			answer.PullRequest.Number, answer.Blocks)
	}
}

const itemConsumerUnread = 7104

// wordsRead leaves out the pull request whose words are unread, of which nothing is copied while somebody is limited.
func wordsRead(numbers []int) []int {
	return slices.DeleteFunc(slices.Clone(numbers), func(number int) bool { return number == itemConsumerUnread })
}

// admitEveryone makes the limited member of the fixture a full one, so that nothing is hidden from anybody.
func (f itemConsumerFixture) admitEveryone(t *testing.T) {
	t.Helper()
	seedMember(t, f.database, f.deps, accessRestricted, "full", "")
}

const linkedUnread = 7106

// linkUnreadPullRequest files a visible issue that links a pull request whose words Dispatch has not read, so they can
// name any project. Its head is formerC, and formerA and formerB were its heads before.
func (f itemConsumerFixture) linkUnreadPullRequest(t *testing.T) string {
	t.Helper()
	issue := createdIssue(t, "file the work of an unread pull request", f.send(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "ITEMOPEN", "title": "Work of an unread pull request", "force": true}, accessOwner)).Key
	address := fmt.Sprintf("https://github.com/%s/pull/%d", itemConsumerRepo, linkedUnread)
	seedExec(t, f.database, "store a pull request with unread words", `insert into pull_request_heads
		(repo,number,head_sha,head_ref,base_ref,state,issue_key,attribution_source,attribution_complete,title,url,event_at,checked_at)
		values($1,$2,$3,'work','main','open',$4,'external_link',true,'Unread work',$5,$6,$6)`,
		itemConsumerRepo, linkedUnread, formerC, issue, address, f.at)
	for _, former := range []string{formerA, formerB} {
		seedExec(t, f.database, "store a former head", `insert into pull_request_former_heads(repo,number,head_sha,event_at) values($1,$2,$3,$4)`,
			itemConsumerRepo, linkedUnread, former, f.at)
	}
	seedExec(t, f.database, "link it from the visible issue", `insert into issue_external_links(issue_key,url,kind) values($1,$2,'url')`, issue, address)
	f.settleClaims(t)
	return issue
}

// refuseWords stores GitHub's answer that it does not give the words of the linked pull request, as the reconcile does.
func (f itemConsumerFixture) refuseWords(t *testing.T) {
	t.Helper()
	refused, err := f.database.Pool.Exec(t.Context(), `update pull_request_items set item_claims_gone_since = now()
		where repo = $1 and number = $2`, itemConsumerRepo, linkedUnread)
	if err != nil || refused.RowsAffected() != 1 {
		t.Fatalf("store that GitHub gives no words of #%d: %d rows, %v; want its one item", linkedUnread, refused.RowsAffected(), err)
	}
	seedExec(t, f.database, "settle the refused item", `select refresh_pull_request_item_claims($1, $2)`, itemConsumerRepo, linkedUnread)
}

func TestItemClaimRequestConsumersProtectTheirRealAnswersBeforeAndAfterFill(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	f := newItemConsumerFixture(t)
	f.recordGroup(t, f.at.Add(time.Minute), 7101)
	bothGroups := append(slices.Clone(itemConsumerNumbers), 7101)
	t.Run("no private projects", func(t *testing.T) {
		f.checkIssueReaders(t, accessFull, itemConsumerNumbers, itemConsumerNumbers)
		f.checkMergeBot(t, accessFull, bothGroups)
		f.checkGoingWriter(t, accessFull, wordsRead(itemConsumerNumbers))
	})
	f.makePrivateDuringARead(t)
	for _, phase := range []string{"before fill", "after fill"} {
		if phase == "after fill" {
			if err := f.database.FillKeys(t.Context(), slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
				t.Fatal(err)
			}
			if done, err := f.database.KeyFillsDone(t.Context()); err != nil || !done {
				t.Fatalf("completed key fill = %t, %v", done, err)
			}
		} else {
			seedExec(t, f.database, "retain legacy unfilled item targets", `alter table pull_request_heads disable trigger user;
				update pull_request_heads set target_project_keys=null,target_owner_required=null,target_parties=null where repo='acme/widgets';
				alter table pull_request_heads enable trigger user`)
		}
		// Full members alone read a head whose keys are not filled.
		limited := []int{7101}
		if phase == "before fill" {
			limited = nil
		}
		t.Run(phase, func(t *testing.T) {
			for _, reader := range []struct {
				login                       string
				credited, admitted, grouped []int
			}{
				// The group of all five lists hidden pull requests, so it is hidden whole; the group of #7101 is not.
				{accessFull, []int{7101}, []int{7101}, []int{7101}},
				{accessRestricted, limited, []int{7101}, nil},
				{accessOwner, itemConsumerNumbers, itemConsumerNumbers, bothGroups},
			} {
				t.Run(reader.login, func(t *testing.T) {
					f.checkIssueReaders(t, reader.login, reader.credited, reader.admitted)
					f.checkMergeBot(t, reader.login, reader.grouped)
					f.checkGoingWriter(t, reader.login, wordsRead(reader.admitted))
				})
			}
		})
	}
}

func TestGoingPullRequestEnrichmentRetainsUnreadAndKnownCopyProtection(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	f := newItemConsumerFixture(t)
	f.admitEveryone(t)
	served := directServer(f.deps)
	caller := model.BrowserActor(accessFull)
	ctx := store.WithSystemWork(t.Context())
	question, err := served.recordGoingRequest(ctx, caller, "ITEMOPEN", "Explain all linked pull requests")
	if err != nil {
		t.Fatal(err)
	}
	served.deps.Store = storetest.Request(t, f.database)
	hit := going.Hit{Kind: "issue", ID: f.visible, Href: "/issues/" + f.visible}
	texts, err := served.goingBodies(question.ID, caller)(served.requestContext(t.Context()), []going.Hit{hit})
	if err != nil {
		t.Fatal(err)
	}
	var copied []string
	if err := f.database.Pool.QueryRow(ctx, `select copied_project_keys from going_requests where id=$1::uuid`, question.ID).Scan(&copied); err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{"*", "ITEMHIDE", "ITEMOPEN"} {
		if !slices.Contains(copied, required) {
			t.Errorf("Going copied targets = %v; missing %s", copied, required)
		}
	}
	if _, err := appendGoingEvent(ctx, f.database.Pool, question.ID, going.Text(texts[hit.Key()].Fields)); err != nil {
		t.Fatal(err)
	}
	if _, err := endGoingRun(ctx, f.database.Pool, question.ID, going.End(1, 1)); err != nil {
		t.Fatal(err)
	}
	path := "/api/v2/going-requests/" + question.ID + "/stream"
	requireTaken(t, "read copied public pull requests", f.send(t, http.MethodGet, path, nil, accessFull), http.StatusOK)
	seedExec(t, f.database, "remove live claim without replacing copied words", `delete from issue_external_links where issue_key=$1`, f.hidden)
	seedExec(t, f.database, "decide live attribution without replacing copied words", `update pull_request_heads
		set issue_key=$1,attribution_source='branch',head_ref='legion/' || $1 where repo='acme/widgets'`, f.visible)
	f.makePrivate(t, "ITEMHIDE")
	hidden := f.send(t, http.MethodGet, path, nil, accessFull)
	missing := f.send(t, http.MethodGet, "/api/v2/going-requests/"+missingResult+"/stream", nil, accessFull)
	if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
		t.Errorf("copied PR stream = %d %s; missing = %d %s", hidden.Code, hidden.Body, missing.Code, missing.Body)
	}
}

// TestACopyOfUnreadWordsIsForAReaderOfEveryProject: a visible issue links a pull request whose words Dispatch has not
// read, so they can name any project. The run of the command bar and the carried result that copied it are read by a
// member who sees every project, and not once one is hidden from them. Control: let existingProjects leave out
// store.EveryProjectTarget, and that member still reads both.
func TestACopyOfUnreadWordsIsForAReaderOfEveryProject(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	f := newItemConsumerFixture(t)
	f.admitEveryone(t)
	issue := f.linkUnreadPullRequest(t)

	served := directServer(f.deps)
	caller, system := model.BrowserActor(accessFull), store.WithSystemWork(t.Context())
	question, err := served.recordGoingRequest(system, caller, "ITEMOPEN", "Which pull request does this work have?")
	if err != nil {
		t.Fatal(err)
	}
	served.deps.Store = storetest.Request(t, f.database)
	hit := going.Hit{Kind: "issue", ID: issue, Href: "/issues/" + issue}
	texts, err := served.goingBodies(question.ID, caller)(served.requestContext(t.Context()), []going.Hit{hit})
	if err != nil {
		t.Fatal(err)
	}
	words := texts[hit.Key()].Fields
	if !strings.Contains(words, fmt.Sprintf("#%d", linkedUnread)) {
		t.Fatalf("the run copied %q, want the pull request in it", words)
	}
	if _, err := appendGoingEvent(system, f.database.Pool, question.ID, going.Text(words)); err != nil {
		t.Fatal(err)
	}
	if _, err := endGoingRun(system, f.database.Pool, question.ID, going.End(1, 1)); err != nil {
		t.Fatal(err)
	}

	uploadDocument(t, f.handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	requireTaken(t, "record the source pass", f.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/results",
		resultBody("k1", "pass", formerA, map[string]any{"role": "", "run": "go test source.go"}), accessFull), http.StatusCreated)
	carry := f.send(t, http.MethodPost, "/api/v2/issues/"+issue+"/result-carries",
		map[string]any{"check": "k1", "commit": formerB, "carried_from": formerA, "reason": carryReason}, accessFull)
	requireTaken(t, "carry the pass between the pull request's heads", carry, http.StatusCreated)
	carried := decodeBody[recordedResult](t, carry).Result.ID

	for table, id := range map[string]string{"going_requests": question.ID, "check_results": carried} {
		var copied []string
		if err := f.database.Pool.QueryRow(t.Context(), `select copied_project_keys from `+table+` where id=$1::uuid`, id).Scan(&copied); err != nil {
			t.Fatal(err)
		}
		slices.Sort(copied)
		if want := []string{store.EveryProjectTarget, "ITEMOPEN"}; !slices.Equal(copied, want) {
			t.Errorf("the copy in %s keeps the projects %q, want %q", table, copied, want)
		}
	}
	requireCopies := func(when string, shown bool) {
		t.Helper()
		status := http.StatusNotFound
		if shown {
			status = http.StatusOK
		}
		if run := f.send(t, http.MethodGet, "/api/v2/going-requests/"+question.ID+"/stream", nil, accessFull); run.Code != status {
			t.Errorf("%s: the run answers %d %s, want %d", when, run.Code, run.Body, status)
		}
		checks := f.send(t, http.MethodGet, "/api/v2/issues/"+issue+"/checks?at="+formerB, nil, accessFull)
		requireTaken(t, when+": read the checks", checks, http.StatusOK)
		if strings.Contains(checks.Body.String(), carried) != shown {
			t.Errorf("%s: the checks show the carried result: %t, want %t: %s", when, !shown, shown, checks.Body)
		}
	}
	requireCopies("while every project is public", true)
	f.makePrivate(t, "ITEMHIDE")
	requireCopies("once a project is hidden", false)
	wantStatus(t, "show the member the private project", f.send(t, http.MethodPut,
		"/api/v2/projects/ITEMHIDE/access/persons/"+accessFull, nil, accessOwner), http.StatusOK)
	requireCopies("with every project in sight again", true)
}

// TestAShortAnswerLeavesOutAPullRequestWithUnreadWords: with nothing hidden from anybody the command bar's copy of an
// issue names the linked pull request and keeps the key of what a reader of every project alone reads. Once anything is
// hidden from somebody the question is still answered, without the pull request and without that key. Control: let
// goingItemBodies ignore leavesUnread, and each later state names the pull request.
func TestAShortAnswerLeavesOutAPullRequestWithUnreadWords(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	f := newItemConsumerFixture(t)
	f.admitEveryone(t)
	issue := f.linkUnreadPullRequest(t)
	served, caller := directServer(f.deps), model.BrowserActor(accessOwner)
	served.deps.Store = storetest.Request(t, f.database)
	hit := going.Hit{Kind: "issue", ID: issue, Href: "/issues/" + issue}
	for _, state := range []struct {
		name  string
		enter func()
		pulls string
		keeps []string
	}{
		{"nothing is hidden", func() {}, fmt.Sprintf("pull requests: #%d (open)", linkedUnread), []string{store.EveryProjectTarget, "ITEMOPEN"}},
		{"a person is limited", func() { seedMember(t, f.database, f.deps, accessRestricted, "restricted", "") }, "pull requests: none", []string{"ITEMOPEN"}},
		{"a project is private", func() {
			f.admitEveryone(t)
			f.makePrivate(t, "ITEMHIDE")
		}, "pull requests: none", []string{"ITEMOPEN"}},
		{"GitHub does not give the words", func() { f.refuseWords(t) }, "pull requests: none", []string{"ITEMOPEN"}},
	} {
		state.enter()
		question, err := served.recordGoingRequest(store.WithSystemWork(t.Context()), caller, "ITEMOPEN", "Which pull request does this work have?")
		if err != nil {
			t.Fatal(err)
		}
		texts, err := served.goingBodies(question.ID, caller)(served.requestContext(t.Context()), []going.Hit{hit})
		if err != nil {
			t.Errorf("while %s, the question fails: %v", state.name, err)
			continue
		}
		if fields := texts[hit.Key()].Fields; !strings.HasSuffix(fields, state.pulls) {
			t.Errorf("while %s, the copy reads %q, want it to end with %q", state.name, fields, state.pulls)
		}
		var kept []string
		if err := f.database.Pool.QueryRow(t.Context(), `select copied_project_keys from going_requests where id = $1::uuid`, question.ID).Scan(&kept); err != nil {
			t.Fatal(err)
		}
		if slices.Sort(kept); !slices.Equal(kept, state.keeps) {
			t.Errorf("while %s, the copy keeps the projects %q, want %q", state.name, kept, state.keeps)
		}
	}
}

func TestDeliveryLiveReadersOmitAdditionalHiddenPullRequestClaims(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	f := newItemConsumerFixture(t)
	f.makePrivate(t, "ITEMHIDE")
	settings := pipelineSettings()
	if _, err := delivery.PutSettings(t.Context(), f.database.Pool, settings, model.BrowserActor(accessOwner)); err != nil {
		t.Fatal(err)
	}
	for _, number := range itemConsumerNumbers {
		merged := f.at.Add(-2 * time.Hour)
		f.deliver(t, delivery.DeliveryPullRequest{Number: number, Title: fmt.Sprintf("Delivery %d", number),
			CreatedAt: new(merged.Add(-time.Hour)), MergedAt: &merged, FirstCommitAt: new(merged.Add(-time.Hour))})
		started := f.at.Add(-time.Hour)
		seedPipelineRun(t, f.database.Pool, delivery.DeliveryRun{RunID: int64(number), PRNumber: new(number),
			Kind: delivery.DeliveryRunKindPRChecks, StartedAt: started, CreatedAt: &started,
			CompletedAt: new(started.Add(time.Minute)), Conclusion: new(delivery.DeliveryRunConclusionFailure), Event: new("pull_request")},
			[]pipelineFixtureJob{{name: *settings.PRChecksRollupJobName, conclusion: "failure", start: started, end: started.Add(time.Minute)}})
	}
	for _, reader := range []struct {
		login string
		want  int
	}{{accessFull, 1}, {accessRestricted, 1}, {accessOwner, 5}} {
		t.Run(reader.login, func(t *testing.T) {
			for _, view := range []DeliveryLiveView{timelineRange(f.at.Add(-24*time.Hour), f.at.Add(time.Hour), ""), measuresRange(f.at.Add(-24*time.Hour), f.at.Add(time.Hour), ""), livePipelineView(&f.at)} {
				if reader.login == accessRestricted {
					assertRelationshipDeliveryViewRefusal(t, f.handler, view, reader.login)
					continue
				}
				raw := readRelationshipDeliveryView(t, f.handler, view, reader.login)
				if view.Kind == deliveryLivePipeline {
					var answer deliveryPipelineResponse
					if err := json.Unmarshal(raw, &answer); err != nil {
						t.Fatal(err)
					}
					if answer.PRChecks.Run.Total.N != reader.want {
						t.Errorf("live pipeline as %s has %d checks; want %d: %s", reader.login, answer.PRChecks.Run.Total.N, reader.want, raw)
					}
				} else if reader.want == 1 {
					for _, number := range []int{7102, 7103, 7104, 7105} {
						if strings.Contains(string(raw), fmt.Sprint(number)) {
							t.Errorf("live %s as %s disclosed hidden PR %d: %s", view.Kind, reader.login, number, raw)
						}
					}
					if view.Kind == deliveryLiveTimeline && !strings.Contains(string(raw), "7101") {
						t.Errorf("live timeline lost the own-source positive: %s", raw)
					}
				}
			}
		})
	}
}
