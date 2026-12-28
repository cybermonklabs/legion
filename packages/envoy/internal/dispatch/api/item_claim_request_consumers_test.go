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
	f := newAccessFixture(t, testServerOptions{})
	rig := itemConsumerFixture{accessFixture: f, visible: f.project(t, "ITEMOPEN"), hidden: f.project(t, "ITEMHIDE"),
		at: time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)}
	seedExec(t, f.database, "set both canonical issue repositories", `update projects set default_repo=$1 where key in ('ITEMOPEN','ITEMHIDE')`, itemConsumerRepo)
	wantStatus(t, "list the limited reader on visible work", f.send(t, http.MethodPut,
		"/api/v2/projects/ITEMOPEN/access/persons/"+accessRestricted, nil, accessOwner), http.StatusOK)
	for _, number := range itemConsumerNumbers {
		source, branch := "external_link", "work"
		if number == 7101 {
			source, branch = "branch", "legion/"+rig.visible
		}
		seedExec(t, f.database, "store a visibly attributed pull request", `insert into pull_request_heads
			(repo,number,head_sha,head_ref,base_ref,state,issue_key,attribution_source,attribution_complete,title,url,event_at,checked_at)
			values($1,$2,$3,$4,'main','open',$5,$6,true,'Visible work',$7,$8,$8)`,
			itemConsumerRepo, number, fmt.Sprintf("%040d", number), branch, rig.visible, source,
			fmt.Sprintf("https://github.com/%s/pull/%d", itemConsumerRepo, number), rig.at)
		seedExec(t, f.database, "link visible work to its pull request", `insert into issue_external_links(issue_key,url,kind) values($1,$2,'url')`,
			rig.visible, fmt.Sprintf("https://github.com/%s/pull/%d", itemConsumerRepo, number))
		pr := delivery.DeliveryPullRequest{Repo: itemConsumerRepo, Number: number, Title: "Visible work",
			URL: fmt.Sprintf("https://github.com/%s/pull/%d", itemConsumerRepo, number), Author: "octocat", IssueKey: &rig.visible}
		if err := delivery.UpsertPullRequest(t.Context(), f.database.Pool, pr); err != nil {
			t.Fatal(err)
		}
		if number != 7104 {
			body, commit := "", "Complete commit without an issue key"
			if number == 7102 {
				body = "Closes https://github.com/acme/widgets/issues/60."
			}
			if number == 7103 {
				commit = "Complete commit for " + rig.hidden
			}
			parsed := attributiontext.ReadBody(itemConsumerRepo, body)
			inputs := delivery.AttributionInputs{
				TitleOnlyKeys: attributiontext.Keys(pr.Title), TitleKeys: attributiontext.Keys(pr.Title, body),
				CitedIssues: parsed.Cites, BranchKeys: attributiontext.Keys(strings.ToUpper(branch)),
				CommitKeys: attributiontext.Keys(commit), BodyTrailerKeys: attributiontext.TrailerKeys(parsed.Trailers...),
				CommitTrailerKeys: []string{}, HeadRepo: new(itemConsumerRepo),
			}
			var listed time.Time
			if err := f.database.Pool.QueryRow(t.Context(), `select updated_at from delivery_pull_requests where repo=$1 and number=$2`,
				itemConsumerRepo, number).Scan(&listed); err != nil {
				t.Fatal(err)
			}
			if err := delivery.StoreAttributionInputs(t.Context(), f.database.Pool, itemConsumerRepo, number, listed, inputs, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, address := range []string{"https://github.com/acme/widgets/pull/7105/files", "https://github.com/acme/widgets/issues/60", "https://github.com/acme/widgets/pull/7101/files"} {
		seedExec(t, f.database, "store an additional hidden claim", `insert into issue_external_links(issue_key,url,kind) values($1,$2,'url')`, rig.hidden, address)
	}
	group := mergebot.Group{Repo: itemConsumerRepo, ID: uuid.Must(uuid.NewV7()), PassAt: rig.at,
		Judgement: storetest.Judgement(t, f.database.Pool, rig.at), BaseSHA: "base", Size: len(itemConsumerNumbers), Mode: mergebot.ModePrint}
	for _, number := range itemConsumerNumbers {
		group.Members = append(group.Members, mergebot.Member{Number: number, Head: fmt.Sprintf("%040d", number),
			Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: rig.visible, Project: "ITEMOPEN"}})
	}
	if recorded, err := mergebotstore.New(f.database.Pool).RecordGroup(t.Context(), group); err != nil || !recorded {
		t.Fatalf("record real merge-bot group: %t, %v", recorded, err)
	}
	return rig
}

func (f itemConsumerFixture) checkIssueReaders(t *testing.T, login string, want []int) {
	t.Helper()
	var revision string
	for offset := 0; offset <= len(want); offset++ {
		target := fmt.Sprintf("/api/v2/issues/%s/pull-requests?limit=1&offset=%d", f.visible, offset)
		response := f.send(t, http.MethodGet, target, nil, login)
		requireTaken(t, "read item-filtered credited page", response, http.StatusOK)
		answer := decodeBody[pageOfIssuePullRequestV2](t, response)
		var numbers []int
		for _, item := range answer.Items {
			numbers = append(numbers, item.Number)
		}
		expected := want[offset:min(offset+1, len(want))]
		if answer.Total != len(want) || !slices.Equal(numbers, expected) || answer.Revision == "" {
			t.Errorf("credited page as %s offset %d = %s; want total %d and %v", login, offset, response.Body, len(want), expected)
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
		if version == "v1" && (answer.PullRequest == nil || answer.PullRequest.Number != want[len(want)-1]) {
			t.Errorf("primary pull request as %s on %s = %+v; want #%d", login, version, answer.PullRequest, want[len(want)-1])
		}
		var numbers []int
		for _, pull := range answer.Evidence.PullRequests {
			numbers = append(numbers, pull.Number)
		}
		if version == "v2" && !slices.Equal(numbers, want) {
			t.Errorf("blocker evidence as %s on %s = %v; want %v", login, version, numbers, want)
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

func TestItemClaimRequestConsumersProtectTheirRealAnswersBeforeAndAfterFill(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	f := newItemConsumerFixture(t)
	t.Run("no private projects", func(t *testing.T) {
		f.checkIssueReaders(t, accessFull, itemConsumerNumbers)
		f.checkMergeBot(t, accessFull, itemConsumerNumbers)
		f.checkGoingWriter(t, accessFull, itemConsumerNumbers)
	})
	reader := model.BrowserActor(accessFull)
	everyProject, err := access.Resolve(t.Context(), f.database.Pool, reader)
	if err != nil || !everyProject.Open || !everyProject.EveryProject {
		t.Fatalf("the full member's view before a project is private = %+v, %v; want every project", everyProject, err)
	}
	f.makePrivate(t, "ITEMHIDE")
	t.Run("a viewer read before the project became private", func(t *testing.T) {
		served := directServer(f.deps)
		served.deps.Store = storetest.Request(t, f.database)
		ctx := store.WithOwnerRules(withReadViewer(served.requestContext(t.Context()), &lazyViewer{caller: reader, viewer: everyProject}),
			"GET /api/v1/issues/{key}", []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerReadsIssueInheritance, store.OwnerReadsRepositoryReferences})
		read, err := served.readIssueParts(ctx, reader, f.visible, issueReadParts{pullRequest: true})
		if err != nil {
			t.Fatal(err)
		}
		if got := read.pullRequest; got == nil || got.Number != 7101 {
			t.Fatalf("the pull request read after the project became private = %+v; want #7101, the one that names no hidden item", got)
		}
	})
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
		t.Run(phase, func(t *testing.T) {
			for _, reader := range []struct {
				login string
				want  []int
			}{{accessFull, []int{7101}}, {accessRestricted, []int{7101}}, {accessOwner, itemConsumerNumbers}} {
				t.Run(reader.login, func(t *testing.T) {
					f.checkIssueReaders(t, reader.login, reader.want)
					f.checkMergeBot(t, reader.login, reader.want)
					f.checkGoingWriter(t, reader.login, reader.want)
				})
			}
		})
	}
}

func TestGoingPullRequestEnrichmentRetainsUnreadAndKnownCopyProtection(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	f := newItemConsumerFixture(t)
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
		if err := delivery.UpsertPullRequest(t.Context(), f.database.Pool, delivery.DeliveryPullRequest{
			Repo: itemConsumerRepo, Number: number, Title: fmt.Sprintf("Delivery %d", number),
			URL: fmt.Sprintf("https://github.com/%s/pull/%d", itemConsumerRepo, number), Author: "octocat",
			CreatedAt: new(merged.Add(-time.Hour)), MergedAt: &merged, FirstCommitAt: new(merged.Add(-time.Hour)), IssueKey: &f.visible,
		}); err != nil {
			t.Fatal(err)
		}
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
