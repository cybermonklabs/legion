package api

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

// updateFixtures is this package's one -update flag: a test binary takes one flag of a name, and
// ten tests here write files the repository commits, in nine places:
// TestTheLiveFixturesAreWhatTheDiffWrites (packages/contracts/fixtures/live),
// TestAnAskReplyIsTheSessionsOwnOnlyForItsAskerAndFollowers
// (packages/contracts/fixtures/ask-reply-recipients.json),
// TestAVersionsBlocksCarryTheParentOfATaskBlock and TestAVersionsBlocksCarryTheOwnerOfATaskBlock
// (packages/contracts/fixtures/dispatch-version-blocks), TestRouteCLIMetadataValidationAndEmission
// (packages/contracts/fixtures/dispatch-openapi-v2-cli-members.json),
// TestTheAnswersReadRecordsTheRowsTheDoneViewDraws (packages/contracts/fixtures/dispatch-api/
// my-answers-head.json and my-answers-head-v2.json),
// TestTheApprovalReaderFixturesAreThisBuildsAnswers (packages/contracts/fixtures/approval-readers),
// TestHistoricalTreeFieldInventory (packages/contracts/fixtures/historical-tree),
// TestStatusChangeAnswersMatchTheirFixtures (testdata/status-change) and
// TestTheV1AskAnswersKeepTheirBytes (testdata/v1-ask-bytes).
// packages/daemon separately writes daemon-approval-reads.json under packages/contracts/fixtures/approval-readers.
var updateFixtures = flag.Bool("update", false, "rewrite the files these tests of this package commit: TestTheLiveFixturesAreWhatTheDiffWrites (packages/contracts/fixtures/live), TestAnAskReplyIsTheSessionsOwnOnlyForItsAskerAndFollowers (packages/contracts/fixtures/ask-reply-recipients.json), TestAVersionsBlocksCarryTheParentOfATaskBlock and TestAVersionsBlocksCarryTheOwnerOfATaskBlock (packages/contracts/fixtures/dispatch-version-blocks), TestRouteCLIMetadataValidationAndEmission (packages/contracts/fixtures/dispatch-openapi-v2-cli-members.json), TestTheAnswersReadRecordsTheRowsTheDoneViewDraws (packages/contracts/fixtures/dispatch-api/my-answers-head.json and my-answers-head-v2.json), TestTheApprovalReaderFixturesAreThisBuildsAnswers (packages/contracts/fixtures/approval-readers), TestHistoricalTreeFieldInventory (packages/contracts/fixtures/historical-tree), TestStatusChangeAnswersMatchTheirFixtures (testdata/status-change) and TestTheV1AskAnswersKeepTheirBytes (testdata/v1-ask-bytes)")

// liveJSONField is one JSON field of a struct as encoding/json writes it: its name and type.
type liveJSONField struct {
	name string
	typ  reflect.Type
}

// liveJSONFields lists t's JSON fields: each exported field by its tag's name (or its Go name),
// skipping `json:"-"`, with an untagged embedded struct's fields flattened into its parent's.
func liveJSONFields(t reflect.Type) []liveJSONField {
	var fields []liveJSONField
	for i := range t.NumField() {
		field := t.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		switch {
		case name == "-":
		case field.Anonymous && name == "" && field.Type.Kind() == reflect.Struct:
			fields = append(fields, liveJSONFields(field.Type)...)
		case field.IsExported():
			if name == "" {
				name = field.Name
			}
			fields = append(fields, liveJSONField{name: name, typ: field.Type})
		}
	}
	return fields
}

func TestEveryResponseFieldHasOneClass(t *testing.T) {
	t.Parallel()
	// Every kind whose body is encoded, so a kind added to deliveryLiveKinds or listLiveKinds is
	// held to this at once.
	kinds := everyLiveKind(t)
	for _, kind := range slices.Sorted(maps.Keys(kinds)) {
		classes := kinds[kind]
		classOf := map[string][]string{}
		note := func(class string, names []string) {
			for _, name := range names {
				classOf[name] = append(classOf[name], class)
			}
		}
		note("lists", classes.lists)
		note("maps", classes.maps)
		note("counts", classes.counts)
		note("whole", slices.Collect(maps.Keys(classes.whole)))
		note("withChanges", classes.withChanges)
		note("out", classes.out)

		fields := map[string]reflect.Type{}
		for _, field := range liveJSONFields(classes.body) {
			if _, twice := fields[field.name]; twice {
				t.Errorf("%s: %s writes %q twice", kind, classes.body, field.name)
			}
			fields[field.name] = field.typ
			switch got := classOf[field.name]; len(got) {
			case 0:
				t.Errorf("%s: field %q is in no class", kind, field.name)
			case 1:
			default:
				t.Errorf("%s: field %q is in %d classes: %v", kind, field.name, len(got), got)
			}
		}
		for name, in := range classOf {
			if _, ok := fields[name]; !ok {
				t.Errorf("%s: class %v names %q, which %s does not write", kind, in, name, classes.body)
			}
		}

		// Each class's shape: a count map is two levels of counts, a map is keyed by string, and
		// the subfields a whole field's revision leaves out exist. A list's shape and its id field
		// are TestEveryListOfEveryLiveKindNamesItsIDField's.
		for _, name := range classes.maps {
			if typ := fields[name]; typ == nil || typ.Kind() != reflect.Map || typ.Key().Kind() != reflect.String {
				t.Errorf("%s: map %q is %v, want a map by string", kind, name, typ)
			}
		}
		for _, name := range classes.counts {
			if typ := fields[name]; typ != reflect.TypeFor[map[string]map[string]int]() {
				t.Errorf("%s: counts %q is %v, want map[string]map[string]int", kind, name, typ)
			}
		}
		for name, excluded := range classes.whole {
			if len(excluded) == 0 {
				continue
			}
			sub := map[string]bool{}
			for _, field := range liveJSONFields(fields[name]) {
				sub[field.name] = true
			}
			for _, left := range excluded {
				if !sub[left] {
					t.Errorf("%s: %q's revision leaves out %q, which it does not hold", kind, name, left)
				}
			}
		}
	}
}

// TestEveryLiveKindDeclaresItsBehaviourOnItsEntry: the hub reads a view's kind in one place, its
// entry in deliveryLiveKinds, so a kind added there is parsed, read and refused by its own entry
// rather than by an `if` in each of the hub's files. A new kind with no parse or no read would
// reach a nil call at the first subscription; a new kind that names nothing it reads would tell a
// sub nothing when its deployment is not configured (viewReads.refusal).
func TestEveryLiveKindDeclaresItsBehaviourOnItsEntry(t *testing.T) {
	t.Parallel()
	for _, kind := range slices.Sorted(maps.Keys(deliveryLiveKinds)) {
		classes := deliveryLiveKinds[kind]
		if classes.parse == nil {
			t.Errorf("%s: no parse: a subscription of this kind resolves nothing", kind)
		}
		if classes.read == nil {
			t.Errorf("%s: no read: a view of this kind answers nothing", kind)
		}
		if classes.reads != viewReadsDelivery && classes.reads != viewReadsLegion {
			t.Errorf("%s: reads = %d: a view reads the deployment's delivery rows or one project's daemon", kind, classes.reads)
		}
	}
	if deliveryLiveKinds[legionBoardView].unownedP0 {
		t.Error("the Legion board shows no unowned P0 list, so a P0 write must not mark it by itself")
	}
}

// The fixture world: one deploy repository, one author, sessions and issues by number.

var liveFrom = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)

const liveRepo = "acme/widgets"

// livePR is a window pull request of the deploy repository, merged n hours into the window, by
// octocat in session s-1, naming ACME-1 (a P1 of the ACME/api component), waiting to deploy.
func livePR(n int) delivery.DeliveryPRView {
	merged := liveFrom.Add(time.Duration(n) * time.Hour)
	issue, title, priority, agent := "ACME-1", "First issue", "P1", "s-1"
	return delivery.DeliveryPRView{
		ID: liveRepo + "#" + strconv.Itoa(n), Repo: liveRepo, Number: n, Title: "feat: change " + strconv.Itoa(n),
		URL: "https://github.com/" + liveRepo + "/pull/" + strconv.Itoa(n), Author: "octocat",
		CreatedAt: &merged, MergedAt: &merged, Issue: &issue, IssueTitle: &title, Priority: &priority,
		Components: []string{"ACME/api"}, Sessions: []string{"s-1"}, ParentAgent: &agent,
		DeployedStatus: delivery.DeployedStatusWaiting,
	}
}

// withIssue is pr naming key, titled title.
func withIssue(pr delivery.DeliveryPRView, key, title string) delivery.DeliveryPRView {
	pr.Issue, pr.IssueTitle = &key, &title
	return pr
}

// shippedBy is pr shipped by run at.
func shippedBy(pr delivery.DeliveryPRView, run int64, at time.Time) delivery.DeliveryPRView {
	pr.DeployRun, pr.DeployedAt, pr.DeployedStatus = &run, &at, delivery.DeployedStatusDeployed
	return pr
}

// liveRun is a deploy run started n hours into the window whose production job succeeded an hour
// later, shipping prs.
func liveRun(id int64, n int, prs ...delivery.DeliveryPRView) delivery.DeliveryRunView {
	started := liveFrom.Add(time.Duration(n) * time.Hour)
	completed := started.Add(time.Hour)
	success := delivery.DeliveryJobConclusionSuccess
	runSuccess := delivery.DeliveryRunConclusionSuccess
	shipped := []delivery.DeliveryShippedPRView{}
	for _, pr := range prs {
		shipped = append(shipped, delivery.DeliveryShippedPRView{ID: pr.ID, Title: pr.Title})
	}
	return delivery.DeliveryRunView{
		ID: id, URL: "https://github.com/" + liveRepo + "/actions/runs/" + strconv.FormatInt(id, 10),
		HeadSHA: fmt.Sprintf("%040d", id), HeadAt: started.Add(-10 * time.Minute), StartedAt: started,
		CompletedAt: &completed, Conclusion: &runSuccess,
		Production: &delivery.DeliveryRunProductionView{Conclusion: &success, CompletedAt: &completed},
		FailedJobs: []delivery.DeliveryRunJobView{}, PRs: shipped,
	}
}

// liveTimelineOf is the timeline body for [liveFrom, to) holding prs, waiting and runs, its maps and
// counts computed as the GET route computes them (deliveryFacetCounts and deliveryColorCounts over
// the rows, no selection), its measures counting the runs as deploys.
func liveTimelineOf(to time.Time, prs []delivery.DeliveryPRView, waiting []delivery.DeliveryWaitingPRView, runs []delivery.DeliveryRunView) deliveryTimelineWithMeasures {
	rows := make([]deliveryRow, len(prs))
	issueTitles := map[string]string{}
	components := map[string]delivery.DeliveryComponentView{}
	sessionTitles := map[string]string{}
	sessionPRCounts := map[string]int{}
	for i, pr := range prs {
		rows[i] = newDeliveryRow(pr)
		if pr.Issue != nil {
			issueTitles[*pr.Issue] = *pr.IssueTitle
		}
		for _, component := range pr.Components {
			components[component] = delivery.DeliveryComponentView{Title: strings.TrimPrefix(component, "ACME/")}
		}
		if len(pr.Sessions) > 0 {
			sessionPRCounts[pr.Sessions[0]]++
			sessionTitles[pr.Sessions[0]] = "Session " + pr.Sessions[0]
		}
	}
	window := delivery.DeliveryWindowView{From: liveFrom, To: to}
	freshness := delivery.DeliveryFreshnessView{LastEventAt: &to, LastReconcileAt: &to}
	return deliveryTimelineWithMeasures{
		DeliveryTimelineResponse: delivery.DeliveryTimelineResponse{
			Window: window, PRs: prs, Waiting: waiting, Runs: runs,
			FacetCounts: deliveryFacetCounts(rows, deliverySelection{}), ColorCounts: deliveryColorCounts(rows),
			Components: components, IssueTitles: issueTitles, Freshness: freshness,
			SessionGroups: []delivery.SessionGroup{}, SessionTitles: sessionTitles, SessionPRCounts: sessionPRCounts,
		},
		Measures: liveMeasuresOf(window, to, len(runs)),
	}
}

// liveMeasuresOf is a measures body for window computed at computedAt, counting deploys.
func liveMeasuresOf(window delivery.DeliveryWindowView, computedAt time.Time, deploys int) deliveryMeasuresResponse {
	return deliveryMeasuresResponse{
		Window: window, ComputedAt: computedAt,
		Measures:    measures.Result{DeployFrequency: measures.DeployFrequency{SuccessfulDeploys: deploys}, Daily: []measures.DailyPoint{}},
		FlagsSource: deliveryFlagsSourceNone, UnownedP0: []delivery.UnownedIssue{}, Targets: measures.DefaultTargets,
		Status:    measures.Status{UnownedP0: true},
		Freshness: delivery.DeliveryFreshnessView{LastEventAt: &computedAt},
	}
}

// livePipelineOf is a pipeline body computed at computedAt whose production deploys timed n
// results.
func livePipelineOf(computedAt time.Time, n int) deliveryPipelineResponse {
	empty := measures.Timing{Days: []measures.Day{}}
	return deliveryPipelineResponse{
		Days:       []string{"2026-09-25", "2026-09-26", "2026-09-27", "2026-09-28", "2026-09-29", "2026-09-30", "2026-10-01"},
		ComputedAt: computedAt,
		PRChecks:   deliveryPipelinePRChecks{Run: empty, SlowestJobs: []measures.JobTiming{}, FailingJobs: []measures.FailingJob{}},
		ProductionApply: measures.DeployJobTiming{Job: "deploy / production", Timing: measures.Timing{
			Days: []measures.Day{}, Total: measures.Cell{N: n, Success: n},
		}},
		MergeToProduction: measures.LeadTimeTiming{Days: []measures.LeadTimeDay{}},
		OpenedToMerge:     measures.LeadTimeTiming{Days: []measures.LeadTimeDay{}},
		Targets:           measures.DefaultTargets,
		Freshness:         delivery.DeliveryFreshnessView{LastEventAt: &computedAt},
	}
}

// liveLegionAt is the moment the fixture's Legion board is first answered, which every stored
// moment of it is written from.
var liveLegionAt = liveFrom.Add(48 * time.Hour)

// liveLegionBoard is the Legion board of ACME answered at at, every column legion.Columns draws:
// a root in awaiting_children (ACME-1) blocked on its child at work (ACME-2), whose open values
// grow from the moment of the read at the rates its entry carries, a root in the queue (ACME-3)
// and a closed child of the first tree (ACME-4), the oldest row the board serves. Once started,
// ACME-3 has taken a slot: its card moved from the queue to design and its stored row was
// written again, its values now growing, and ACME-4's row went, so the oldest row the board
// serves, and the header with it, moved. Each card's issue sets its own priority, so its
// ResolvedPriority is that priority and its PriorityFrom is nil, the one pair an issue read
// answers for such an issue (refs.IssuePriorityColumns).
func liveLegionBoard(at time.Time, started bool) legionBoardResponse {
	grown := at.Sub(liveLegionAt).Hours()
	growing := func(column string) *legionBoardGrowth {
		return &legionBoardGrowth{HoursByPhase: map[string]float64{column: 1}, WorkHours: 1, SlotHours: 1, WorkLastAt: 1}
	}
	issues := map[string]legionBoardFacts{
		"ACME-1": {
			OpenedAt: liveLegionAt.Add(-8 * time.Hour), HoursByPhase: map[string]float64{"design": 2}, WorkHours: 2,
			RootKey: "ACME-1", WaitingReason: legion.WaitingBlocked, WorkFirstAt: new(liveLegionAt.Add(-8 * time.Hour)),
			WorkLastAt: new(liveLegionAt.Add(-4 * time.Hour)), UpdatedAt: liveLegionAt.Add(-20 * time.Minute),
		},
		"ACME-2": {
			OpenedAt: liveLegionAt.Add(-6 * time.Hour), HoursByPhase: map[string]float64{"design": 1.5, "implementing": 3 + grown},
			WorkHours: 4.5 + grown, RootKey: "ACME-1", TreeDepth: 1, SlotHours: 3 + grown,
			WorkFirstAt: new(liveLegionAt.Add(-5 * time.Hour)), WorkLastAt: new(at),
			UpdatedAt: liveLegionAt.Add(-10 * time.Minute), AsOf: new(at), Growth: growing(legion.ColumnImplementing),
		},
		"ACME-3": {
			OpenedAt: liveLegionAt.Add(-3 * time.Hour), HoursByPhase: map[string]float64{}, RootKey: "ACME-3",
			WaitingReason: legion.WaitingReady, UpdatedAt: liveLegionAt.Add(-15 * time.Minute),
		},
		"ACME-4": {
			OpenedAt: liveLegionAt.Add(-30 * time.Hour), ClosedAt: new(liveLegionAt.Add(-6 * time.Hour)),
			HoursByPhase: map[string]float64{"implementing": 5, "reviewing": 1.25}, WorkHours: 6.25, ReviewRounds: 1,
			RootKey: "ACME-1", TreeDepth: 1, SlotHours: 5, WorkFirstAt: new(liveLegionAt.Add(-29 * time.Hour)),
			WorkLastAt: new(liveLegionAt.Add(-6 * time.Hour)), UpdatedAt: liveLegionAt.Add(-6 * time.Hour),
		},
	}
	cards := map[string][]legionBoardCard{
		legion.ColumnImplementing: {{
			Key: "ACME-2", Title: "The implementer's child", Priority: new(1), ResolvedPriority: new(1),
			Phase: legion.PhaseImplementing, PhaseSince: new(liveLegionAt.Add(-3 * time.Hour)), Slot: new(0),
			Roles: []string{"implementer"}, BlockedBy: []string{}, Needs: []string{}, SlotUse: new(legion.SlotUseWorking), Tree: "ACME-1",
		}},
		legion.ColumnAwaitingChildren: {{
			Key: "ACME-1", Title: "The parent waiting on its child", Priority: new(1), ResolvedPriority: new(1),
			Phase: legion.PhaseAwaitingChildren, PhaseSince: new(liveLegionAt.Add(-4 * time.Hour)), Roles: []string{},
			BlockedBy: []string{"ACME-2"}, Needs: []string{"ACME-2"},
			Waiting: &legionBoardWaiting{
				Reason: legion.WaitingBlocked, Since: new(liveLegionAt.Add(-4 * time.Hour)),
				BlockedBy: []string{"ACME-2"}, Needs: []string{"ACME-2"},
			},
			Tree: "ACME-1",
		}},
	}
	queued := legionBoardCard{
		Key: "ACME-3", Title: "The queued root", Priority: new(2), ResolvedPriority: new(2),
		Phase: legion.PhaseAdmitted, PhaseSince: new(liveLegionAt.Add(-3 * time.Hour)), Roles: []string{},
		BlockedBy: []string{}, Needs: []string{}, Tree: "ACME-3",
	}
	slots, cursorAge := 1, 12
	if started {
		issues["ACME-3"] = legionBoardFacts{
			OpenedAt: liveLegionAt.Add(-3 * time.Hour), HoursByPhase: map[string]float64{"design": 0.25}, WorkHours: 0.25,
			RootKey: "ACME-3", SlotHours: 0.25, WorkFirstAt: new(at.Add(-15 * time.Minute)), WorkLastAt: new(at),
			UpdatedAt: at.Add(-time.Minute), AsOf: new(at), Growth: growing(legion.ColumnDesign),
		}
		delete(issues, "ACME-4")
		queued.Slot, queued.Roles, queued.SlotUse = new(1), []string{"architect"}, new(legion.SlotUseWorking)
		cards[legion.ColumnDesign] = []legionBoardCard{queued}
		slots, cursorAge = 2, 7
	} else {
		queued.WaitingPlace = new(1)
		queued.Waiting = &legionBoardWaiting{Reason: legion.WaitingReady, Since: new(liveLegionAt.Add(-3 * time.Hour)), BlockedBy: []string{}, Needs: []string{}}
		cards[legion.ColumnQueue] = []legionBoardCard{queued}
	}
	columns := make([]legionBoardColumn, 0, len(legion.Columns))
	for _, column := range legion.Columns {
		held := cards[column.ID]
		if held == nil {
			held = []legionBoardCard{}
		}
		columns = append(columns, legionBoardColumn{ID: column.ID, Label: legionBoardColumnLabels[column.ID], Cards: held})
	}
	header := legionBoardHeader{
		SlotsInUse: slots, SlotCap: new(3), Trees: 2, QueueLength: len(cards[legion.ColumnQueue]),
		ReadAt: new(at.Add(-30 * time.Second)), ReadOK: true, FactsCursorAgeSeconds: new(cursorAge),
	}
	for _, entry := range issues {
		if header.FactsUpdatedAt == nil || entry.UpdatedAt.Before(*header.FactsUpdatedAt) {
			header.FactsUpdatedAt = new(entry.UpdatedAt)
		}
	}
	return legionBoardResponse{
		Project: "ACME", Header: header, Columns: columns, Issues: issues,
		Settings: map[string]json.RawMessage{"max_slots": json.RawMessage(`3`)}, ComputedAt: at,
	}
}

// liveCredentialAt is the moment the fixture's credential requests are first read, which every
// moment of them is written from.
var liveCredentialAt = liveFrom.Add(72 * time.Hour)

// liveCredentialRequest is a secret request of the reader's, asked at liveCredentialAt plus asked,
// in state, its deadline two hours after it was asked, as GET /api/v1/credential-requests answers
// it; or, where machine is set, a machine login naming that machine, which has no approval page,
// no requesting enrollment and no reason.
func liveCredentialRequest(record string, asked time.Duration, state, machine string) wire.PendingEntry {
	requested := liveCredentialAt.Add(asked)
	entry := wire.PendingEntry{
		RecordID: record, Kind: "agent_secret", Identifiers: []string{"GITHUB_TOKEN"}, RequestedAt: requested,
		Session:    wire.RecordSessionResp{Enrollment: new("6f1c2a4e-8b3d-4c5e-9f7a-1b2c3d4e5f60")},
		ApproveURL: "https://broker.internal.example/approve/" + record, State: state,
		ExpiresAt: requested.Add(2 * time.Hour), Reason: "push the fix branch",
	}
	if machine != "" {
		entry.Kind, entry.Identifiers, entry.ApproveURL, entry.Session.Enrollment, entry.Reason = "launcher_credential", []string{machine}, "", nil, ""
	}
	return entry
}

// liveInboxAt is the moment the fixture's Inbox is first read, which every moment of it is written
// from.
var liveInboxAt = liveFrom.Add(72 * time.Hour)

// liveAsker is the session that asks the fixture's questions, and liveAlice the person they wait on.
var (
	liveAsker = model.Actor{Kind: "session", ID: "6f1c2a4e-8b3d-4c5e-9f7a-1b2c3d4e5f60"}
	liveAlice = model.Actor{Kind: "user", ID: "alice@example.com"}
)

// liveInboxAsk is an open question liveAsker asked at created on issue key, held by alice, whose
// own priority is priority, waiting on waitingOn ("human" or "agent"), as GET /api/v1/inbox answers
// it to a browser, with its display trees.
func liveInboxAsk(id, question string, created time.Time, key string, priority int, waitingOn string) inboxAsk {
	return inboxAsk{
		shapedAsk: shapedAsk{
			Ask: model.Ask{
				ID: id, IssueKey: new(key), Author: liveAsker, Kind: "question", Question: question, Urgency: "med",
				State: "open", CreatedAt: created, WaitingOn: waitingOn, WaitingOnPerson: liveAlice.ID,
			},
			QuestionTree: liveTextTree(question),
			Options:      []askOptionRead{},
		},
		Issue:    &inboxIssue{Key: key, Title: "The " + key + " issue", Assignee: new(liveAlice.ID)},
		Priority: new(priority), ResolvedPriority: new(priority),
		Thread: askThread{
			Replies: []shapedComment{}, Edits: []askEditRead{}, Answers: []displaymodel.AskAnswerWithTree{}, Followers: []model.AskFollower{},
		},
	}
}

// withLiveReply is ask with a reply of author's at at, the last of its thread.
func withLiveReply(ask inboxAsk, id string, author model.Actor, body string, at time.Time) inboxAsk {
	reply := shapedComment{
		Comment: model.Comment{
			ID: id, IssueKey: ask.IssueKey, ArtifactID: ask.ArtifactID, Author: author, Body: body, AskID: new(ask.ID),
			CreatedAt: at, Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{},
		},
		BodyTree: liveTextTree(body),
	}
	ask.Thread.Replies = append(slices.Clone(ask.Thread.Replies), reply)
	ask.LastReply = &model.AskLastReply{Author: author, CreatedAt: timestampValue(at)}
	return ask
}

// liveAgentRow is a session's state row as the states read answers it: live, with no last_seen,
// or in another state since lastSeen.
func liveAgentRow(id, name, state string, lastSeen int64, roles ...string) agentStateRow {
	row := agentStateRow{
		SessionID: id, Title: "The " + name + " session", Dir: "/work/" + name, MachineID: "listener-a", Host: "box-" + name,
		Roles: append([]string{}, roles...), Capabilities: []string{"steer"}, State: state,
	}
	if state != envoy.StateLive {
		row.LastSeen = &lastSeen
	}
	return row
}

// liveAgentPane is a pane of window index, in the tmux window named window.
func liveAgentPane(window string, index int) listenerwire.TmuxPlace {
	return listenerwire.TmuxPlace{
		Socket: "/tmp/tmux-1000/default", ServerPID: "4242", SessionName: "work", WindowID: fmt.Sprintf("@%d", index),
		WindowIndex: index, WindowName: window, PaneID: fmt.Sprintf("%%%d", index), Layout: "b25d,200x50,0,0,1",
	}
}

// liveTextTree is text as the display tree of one paragraph.
func liveTextTree(text string) displaymodel.DisplayTree {
	tree, _ := json.Marshal(map[string]any{"type": "doc", "content": []any{map[string]any{
		"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": text}},
	}}})
	return displaymodel.DisplayTree(tree)
}

// liveKindClasses is kind's classes, of a delivery view kind or a list view kind (everyLiveKind).
func liveKindClasses(t *testing.T, kind string) deliveryLiveClasses {
	t.Helper()
	classes, known := everyLiveKind(t)[kind]
	if !known {
		t.Fatalf("no view kind %q", kind)
	}
	return classes
}

func mustEncodeLive(t *testing.T, kind string, body any) deliveryLiveEncoded {
	t.Helper()
	encoded, _, err := encodeDeliveryBody(kind, liveKindClasses(t, kind), body)
	if err != nil {
		t.Fatalf("encode %s body: %v", kind, err)
	}
	return encoded
}

// liveDiff is what a subscriber holding held is sent so that it holds next, after checking the delta
// lands: applied to held's body and revisions, it gives exactly next's (lists compared by their id
// field, the fields out of change detection and the subfields a whole field's revision leaves
// out aside).
func liveDiff(t *testing.T, held, next deliveryLiveEncoded) (DeliveryLiveDelta, bool) {
	t.Helper()
	delta, ok := diffDeliveryBody(next, held.revs)
	if !ok {
		// A field sent only with changes (the window) never makes a delta by itself, so the bodies
		// agree but for it.
		got, want := liveComparable(t, held), liveComparable(t, next)
		for _, field := range next.classes.withChanges {
			delete(got, field)
			delete(want, field)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("no delta, but the bodies differ:\nheld: %v\nnext: %v", got, want)
		}
		return delta, false
	}
	applied := liveApply(t, held, delta)
	if got, want := liveComparable(t, applied), liveComparable(t, next); !reflect.DeepEqual(got, want) {
		t.Fatalf("the delta does not land on the next body:\napplied: %v\nnext:    %v", got, want)
	}
	if got, want := liveFlatRevs(liveApplyRevs(held.revs, delta.Revs)), liveFlatRevs(next.revs); !reflect.DeepEqual(got, want) {
		t.Fatalf("the delta's revisions do not land on the next body's:\napplied: %v\nnext:    %v", got, want)
	}
	return delta, true
}

// liveDecoded is an encoded body's top-level fields decoded generically.
func liveDecoded(t *testing.T, encoded deliveryLiveEncoded) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(encoded.body, &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	return body
}

// liveApplied is a body a delta was applied to, standing in for an encoded one.
type liveApplied struct {
	classes deliveryLiveClasses
	body    map[string]any
}

// liveApply is held's body with delta applied, as a page applies it.
func liveApply(t *testing.T, held deliveryLiveEncoded, delta DeliveryLiveDelta) liveApplied {
	t.Helper()
	body := liveDecoded(t, held)
	var wire struct {
		Set   map[string]any `json:"set"`
		Items map[string]struct {
			Upsert []any
			Remove []string
		} `json:"items"`
		Maps   map[string]map[string]any            `json:"maps"`
		Counts map[string]map[string]map[string]any `json:"counts"`
	}
	raw, err := json.Marshal(delta)
	if err != nil {
		t.Fatalf("encode delta: %v", err)
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("decode delta: %v", err)
	}
	for list, changes := range wire.Items {
		field := held.classes.idField(list)
		byID := liveByID(t, body[list], field)
		for _, id := range changes.Remove {
			delete(byID, id)
		}
		for _, item := range changes.Upsert {
			byID[liveID(t, item, field)] = item
		}
		items := []any{}
		for _, id := range slices.Sorted(maps.Keys(byID)) {
			items = append(items, byID[id])
		}
		body[list] = items
	}
	for name, entries := range wire.Maps {
		held, _ := body[name].(map[string]any)
		for key, value := range entries {
			if value == nil {
				delete(held, key)
			} else {
				held[key] = value
			}
		}
	}
	for name, facets := range wire.Counts {
		held, _ := body[name].(map[string]any)
		for facet, counts := range facets {
			values, _ := held[facet].(map[string]any)
			if values == nil {
				values = map[string]any{}
				held[facet] = values
			}
			for key, count := range counts {
				if count == nil {
					delete(values, key)
				} else {
					values[key] = count
				}
			}
		}
	}
	for name, value := range wire.Set {
		body[name] = value
	}
	return liveApplied{classes: held.classes, body: body}
}

// liveComparable is a body as two bodies a page shows alike compare: lists keyed by their id field,
// and neither the fields out of change detection nor the subfields a whole field's revision leaves
// out.
func liveComparable(t *testing.T, of any) map[string]any {
	t.Helper()
	var classes deliveryLiveClasses
	var body map[string]any
	switch of := of.(type) {
	case deliveryLiveEncoded:
		classes, body = of.classes, liveDecoded(t, of)
	case liveApplied:
		classes, body = of.classes, of.body
	}
	for _, name := range classes.out {
		delete(body, name)
	}
	for name, excluded := range classes.whole {
		if object, ok := body[name].(map[string]any); ok {
			for _, left := range excluded {
				delete(object, left)
			}
		}
	}
	for _, list := range classes.lists {
		body[list] = liveByID(t, body[list], classes.idField(list))
	}
	return body
}

func liveByID(t *testing.T, list any, field string) map[string]any {
	t.Helper()
	byID := map[string]any{}
	items, _ := list.([]any)
	for _, item := range items {
		byID[liveID(t, item, field)] = item
	}
	return byID
}

func liveID(t *testing.T, item any, field string) string {
	t.Helper()
	switch id := item.(map[string]any)[field].(type) {
	case string:
		return id
	case float64:
		return strconv.FormatFloat(id, 'f', -1, 64)
	default:
		t.Fatalf("item without its %s: %v", field, item)
		return ""
	}
}

// liveApplyRevs is held with a delta's revision changes applied, as a page applies them.
func liveApplyRevs(held DeliveryLiveRevs, changes DeliveryLiveRevChanges) DeliveryLiveRevs {
	flat := liveFlatRevs(held)
	for list, revs := range changes.Items {
		for id, rev := range revs {
			liveSetRev(flat, rev, "items", list, id)
		}
	}
	for name, revs := range changes.Maps {
		for key, rev := range revs {
			liveSetRev(flat, rev, "maps", name, key)
		}
	}
	for name, facets := range changes.Counts {
		for facet, revs := range facets {
			for key, rev := range revs {
				liveSetRev(flat, rev, "counts", name, facet, key)
			}
		}
	}
	for name, rev := range changes.Fields {
		flat[liveRevPath("fields", name)] = rev
	}
	return liveUnflatRevs(flat)
}

func liveRevPath(parts ...string) string { return strings.Join(parts, "\x00") }

func liveSetRev(flat map[string]string, rev *string, parts ...string) {
	if rev == nil {
		delete(flat, liveRevPath(parts...))
	} else {
		flat[liveRevPath(parts...)] = *rev
	}
}

// liveFlatRevs is every revision revs holds, by its path, so an empty section and a missing one
// compare alike.
func liveFlatRevs(revs DeliveryLiveRevs) map[string]string {
	flat := map[string]string{}
	for list, items := range revs.Items {
		for id, rev := range items {
			flat[liveRevPath("items", list, id)] = rev
		}
	}
	for name, entries := range revs.Maps {
		for key, rev := range entries {
			flat[liveRevPath("maps", name, key)] = rev
		}
	}
	for name, facets := range revs.Counts {
		for facet, values := range facets {
			for key, rev := range values {
				flat[liveRevPath("counts", name, facet, key)] = rev
			}
		}
	}
	for name, rev := range revs.Fields {
		flat[liveRevPath("fields", name)] = rev
	}
	return flat
}

func liveUnflatRevs(flat map[string]string) DeliveryLiveRevs {
	revs := DeliveryLiveRevs{Items: map[string]map[string]string{}, Maps: map[string]map[string]string{}, Counts: map[string]map[string]map[string]string{}, Fields: map[string]string{}}
	for path, rev := range flat {
		parts := strings.Split(path, "\x00")
		switch parts[0] {
		case "items":
			if revs.Items[parts[1]] == nil {
				revs.Items[parts[1]] = map[string]string{}
			}
			revs.Items[parts[1]][parts[2]] = rev
		case "maps":
			if revs.Maps[parts[1]] == nil {
				revs.Maps[parts[1]] = map[string]string{}
			}
			revs.Maps[parts[1]][parts[2]] = rev
		case "counts":
			if revs.Counts[parts[1]] == nil {
				revs.Counts[parts[1]] = map[string]map[string]string{}
			}
			if revs.Counts[parts[1]][parts[2]] == nil {
				revs.Counts[parts[1]][parts[2]] = map[string]string{}
			}
			revs.Counts[parts[1]][parts[2]][parts[3]] = rev
		case "fields":
			revs.Fields[parts[1]] = rev
		}
	}
	return revs
}

// liveCounts is a delta's count changes as plain values: -1 for a count that left.
func liveCounts(delta DeliveryLiveDelta, name string) map[string]map[string]int {
	out := map[string]map[string]int{}
	for facet, counts := range delta.Counts[name] {
		out[facet] = map[string]int{}
		for key, count := range counts {
			if count == nil {
				out[facet][key] = -1
			} else {
				out[facet][key] = *count
			}
		}
	}
	return out
}

// liveUpsertIDs is the ids of a timeline delta's upserts to list, in order.
func liveUpsertIDs(t *testing.T, delta DeliveryLiveDelta, list string) []string {
	t.Helper()
	ids := []string{}
	for _, raw := range delta.Items[list].Upsert {
		id, err := deliveryLiveItemID(raw, deliveryLiveKinds[deliveryLiveTimeline].idField(list))
		if err != nil {
			t.Fatalf("%s upsert: %v", list, err)
		}
		ids = append(ids, id)
	}
	return ids
}

// liveMapValues is a delta's entries of one map, decoded: nil for a key that left.
func liveMapValues(t *testing.T, delta DeliveryLiveDelta, name string) map[string]any {
	t.Helper()
	out := map[string]any{}
	for key, raw := range delta.Maps[name] {
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatalf("%s[%s]: %v", name, key, err)
		}
		out[key] = value
	}
	return out
}

func liveSections(delta DeliveryLiveDelta) (set, items, maps_, counts []string) {
	return slices.Sorted(maps.Keys(delta.Set)), slices.Sorted(maps.Keys(delta.Items)),
		slices.Sorted(maps.Keys(delta.Maps)), slices.Sorted(maps.Keys(delta.Counts))
}

func TestAnUnchangedBodyDiffsToNothing(t *testing.T) {
	t.Parallel()
	to := liveFrom.Add(48 * time.Hour)
	body := liveTimelineOf(to, []delivery.DeliveryPRView{livePR(1), livePR(2)}, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{liveRun(7, 3)})
	held := mustEncodeLive(t, deliveryLiveTimeline, body)
	again := mustEncodeLive(t, deliveryLiveTimeline, body)
	if _, ok := liveDiff(t, held, again); ok {
		t.Fatal("an unchanged timeline sent a delta")
	}
	if _, ok := diffDeliveryBody(held, held.revs); ok {
		t.Fatal("a body diffed against its own revisions sent a delta")
	}
	measuresBody := mustEncodeLive(t, deliveryLiveMeasures, body.Measures)
	if _, ok := liveDiff(t, measuresBody, mustEncodeLive(t, deliveryLiveMeasures, body.Measures)); ok {
		t.Fatal("unchanged measures sent a delta")
	}
	pipeline := mustEncodeLive(t, deliveryLivePipeline, livePipelineOf(to, 3))
	if _, ok := liveDiff(t, pipeline, mustEncodeLive(t, deliveryLivePipeline, livePipelineOf(to, 3))); ok {
		t.Fatal("an unchanged pipeline sent a delta")
	}
}

func TestOneMergeSendsOnlyTheCountsItMoved(t *testing.T) {
	t.Parallel()
	to := liveFrom.Add(48 * time.Hour)
	// A pull request of another repository, by another author in another session: the merge moves
	// none of its counts.
	elsewhere := livePR(9)
	elsewhere.Repo, elsewhere.ID, elsewhere.Author = "acme/other", "acme/other#9", "hubot"
	elsewhere.Sessions, elsewhere.ParentAgent, elsewhere.DeployedStatus = []string{"s-2"}, new("s-2"), delivery.DeployedStatusNotTracked
	before := []delivery.DeliveryPRView{livePR(1), livePR(2), livePR(3), elsewhere}
	merged := withIssue(livePR(4), "ACME-2", "Second issue")
	after := append(slices.Clone(before), merged)

	held := mustEncodeLive(t, deliveryLiveTimeline, liveTimelineOf(to, before, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{}))
	next := mustEncodeLive(t, deliveryLiveTimeline, liveTimelineOf(to, after, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{}))
	delta, ok := liveDiff(t, held, next)
	if !ok {
		t.Fatal("a merge sent no delta")
	}

	if got := liveUpsertIDs(t, delta, "prs"); !slices.Equal(got, []string{"acme/widgets#4"}) {
		t.Errorf("items.prs.upsert = %v, want the merged pull request alone", got)
	}
	if got := delta.Items["prs"].Remove; len(got) != 0 {
		t.Errorf("items.prs.remove = %v, want none", got)
	}
	// The counts the merge moved, and none it left alone: acme/other, hubot, s-2, ACME-1 and
	// not_tracked keep theirs.
	wantFacets := map[string]map[string]int{
		"repo": {liveRepo: 4}, "parent_agent": {"s-1": 4}, "session": {"s-1": 4}, "issue": {"ACME-2": 1},
		"priority": {"P1": 5}, "component": {"ACME/api": 5}, "author": {"octocat": 4}, "rework": {"value": 5},
		"deployed": {"waiting": 4},
	}
	if got := liveCounts(delta, "facet_counts"); !reflect.DeepEqual(got, wantFacets) {
		t.Errorf("counts.facet_counts = %v, want %v", got, wantFacets)
	}
	wantColors := map[string]map[string]int{
		"repo": {liveRepo: 4}, "author": {"octocat": 4}, "priority": {"P1": 5}, "component": {"ACME/api": 5},
		"parent_agent": {"s-1": 4},
	}
	if got := liveCounts(delta, "color_counts"); !reflect.DeepEqual(got, wantColors) {
		t.Errorf("counts.color_counts = %v, want %v", got, wantColors)
	}
	if got := liveMapValues(t, delta, "session_pr_counts"); !reflect.DeepEqual(got, map[string]any{"s-1": float64(4)}) {
		t.Errorf("maps.session_pr_counts = %v, want the one session", got)
	}
	if got := liveMapValues(t, delta, "issue_titles"); !reflect.DeepEqual(got, map[string]any{"ACME-2": "Second issue"}) {
		t.Errorf("maps.issue_titles = %v, want only the newly named issue", got)
	}
	set, items, mapNames, counts := liveSections(delta)
	if len(set) != 0 || !slices.Equal(items, []string{"prs"}) ||
		!slices.Equal(mapNames, []string{"issue_titles", "session_pr_counts"}) ||
		!slices.Equal(counts, []string{"color_counts", "facet_counts"}) {
		t.Errorf("delta sections: set %v, items %v, maps %v, counts %v; want nothing beyond the merge's", set, items, mapNames, counts)
	}
}

func TestAKeyThatLeftIsNull(t *testing.T) {
	t.Parallel()
	to := liveFrom.Add(48 * time.Hour)
	second := withIssue(livePR(2), "ACME-2", "Second issue")
	second.Author = "hubot"
	held := mustEncodeLive(t, deliveryLiveTimeline, liveTimelineOf(to, []delivery.DeliveryPRView{livePR(1), second}, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{}))
	// #2 re-linked to ACME-1: no pull request names ACME-2 any more.
	relinked := withIssue(second, "ACME-1", "First issue")
	next := mustEncodeLive(t, deliveryLiveTimeline, liveTimelineOf(to, []delivery.DeliveryPRView{livePR(1), relinked}, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{}))
	delta, ok := liveDiff(t, held, next)
	if !ok {
		t.Fatal("a re-linked pull request sent no delta")
	}
	if got := liveCounts(delta, "facet_counts")["issue"]; !reflect.DeepEqual(got, map[string]int{"ACME-1": 2, "ACME-2": -1}) {
		t.Errorf("counts.facet_counts.issue = %v, want ACME-1 2 and ACME-2 null", got)
	}
	if raw := delta.Counts["facet_counts"]["issue"]["ACME-2"]; raw != nil {
		t.Errorf("the count that left is %d, want null", *raw)
	}
	if rev, ok := delta.Revs.Counts["facet_counts"]["issue"]["ACME-2"]; !ok || rev != nil {
		t.Errorf("revs.counts.facet_counts.issue.ACME-2 = %v (present %v), want null", rev, ok)
	}
	if got := liveMapValues(t, delta, "issue_titles"); !reflect.DeepEqual(got, map[string]any{"ACME-2": nil}) {
		t.Errorf("maps.issue_titles = %v, want ACME-2 null", got)
	}
	if rev, ok := delta.Revs.Maps["issue_titles"]["ACME-2"]; !ok || rev != nil {
		t.Errorf("revs.maps.issue_titles.ACME-2 = %v (present %v), want null", rev, ok)
	}
	encoded, err := json.Marshal(delta)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"ACME-2":null`} {
		if !bytes.Contains(encoded, []byte(want)) {
			t.Errorf("the delta's JSON lacks %s: %s", want, encoded)
		}
	}
}

func TestAPullRequestThatLeftTheWindowIsRemoved(t *testing.T) {
	t.Parallel()
	heldTo := liveFrom.Add(48 * time.Hour)
	held := mustEncodeLive(t, deliveryLiveTimeline, liveTimelineOf(heldTo, []delivery.DeliveryPRView{livePR(1), livePR(2), livePR(3)}, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{}))
	// A preset's window moved past #1's merge: the window and its pull requests both moved.
	nextBody := liveTimelineOf(heldTo.Add(90*time.Minute), []delivery.DeliveryPRView{livePR(2), livePR(3)}, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{})
	nextBody.Window.From = liveFrom.Add(90 * time.Minute)
	next := mustEncodeLive(t, deliveryLiveTimeline, nextBody)
	delta, ok := liveDiff(t, held, next)
	if !ok {
		t.Fatal("a pull request leaving the window sent no delta")
	}
	if got := delta.Items["prs"]; !slices.Equal(got.Remove, []string{"acme/widgets#1"}) || len(got.Upsert) != 0 {
		t.Errorf("items.prs = %+v, want #1 removed and nothing upserted", got)
	}
	if rev, ok := delta.Revs.Items["prs"]["acme/widgets#1"]; !ok || rev != nil {
		t.Errorf("revs.items.prs[#1] = %v (present %v), want null", rev, ok)
	}
	if got := liveCounts(delta, "facet_counts")["repo"]; !reflect.DeepEqual(got, map[string]int{liveRepo: 2}) {
		t.Errorf("counts.facet_counts.repo = %v, want 2", got)
	}
	var window delivery.DeliveryWindowView
	if err := json.Unmarshal(delta.Set["window"], &window); err != nil || !window.From.Equal(nextBody.Window.From) {
		t.Errorf("set.window = %s (%v), want the moved window", delta.Set["window"], err)
	}
}

func TestADeployFlipsEveryWaitingPullRequestItShipped(t *testing.T) {
	t.Parallel()
	to := liveFrom.Add(72 * time.Hour)
	prs := make([]delivery.DeliveryPRView, 20)
	for i := range prs {
		prs[i] = livePR(i + 1)
	}
	waitingMerged := liveFrom.Add(-2 * time.Hour)
	waiting := []delivery.DeliveryWaitingPRView{{MergedAt: waitingMerged}, {MergedAt: waitingMerged.Add(time.Hour)}}
	old := liveRun(99, 0)
	held := mustEncodeLive(t, deliveryLiveTimeline, liveTimelineOf(to, prs, waiting, []delivery.DeliveryRunView{old}))

	deployedAt := liveFrom.Add(30 * time.Hour)
	shipped := make([]delivery.DeliveryPRView, len(prs))
	for i, pr := range prs {
		shipped[i] = shippedBy(pr, 100, deployedAt)
	}
	flipped := []delivery.DeliveryWaitingPRView{{MergedAt: waitingMerged, DeployedAt: &deployedAt}, {MergedAt: waitingMerged.Add(time.Hour), DeployedAt: &deployedAt}}
	next := mustEncodeLive(t, deliveryLiveTimeline, liveTimelineOf(to, shipped, flipped, []delivery.DeliveryRunView{old, liveRun(100, 29, shipped...)}))

	delta, ok := liveDiff(t, held, next)
	if !ok {
		t.Fatal("a deploy sent no delta")
	}
	if got := liveUpsertIDs(t, delta, "prs"); len(got) != 20 {
		t.Errorf("items.prs.upsert holds %d pull requests, want the 20 it shipped", len(got))
	}
	if got := liveUpsertIDs(t, delta, "runs"); !slices.Equal(got, []string{"100"}) {
		t.Errorf("items.runs.upsert = %v, want the deploy alone", got)
	}
	set, items, mapNames, counts := liveSections(delta)
	if !slices.Equal(set, []string{"measures", "waiting"}) {
		t.Errorf("set = %v, want waiting whole and the measures the deploy moved", set)
	}
	if !slices.Equal(items, []string{"prs", "runs"}) || len(mapNames) != 0 || !slices.Equal(counts, []string{"facet_counts"}) {
		t.Errorf("items %v, maps %v, counts %v; want prs and runs, no map, the facet counts", items, mapNames, counts)
	}
	if got := liveCounts(delta, "facet_counts"); !reflect.DeepEqual(got, map[string]map[string]int{"deployed": {"deployed": 20, "waiting": -1}}) {
		t.Errorf("counts.facet_counts = %v, want deployed 20 and waiting null", got)
	}
}

func TestAWindowThatMovedAloneSendsNothing(t *testing.T) {
	t.Parallel()
	prs := []delivery.DeliveryPRView{livePR(1), livePR(2)}
	heldTo := liveFrom.Add(48 * time.Hour)
	held := mustEncodeLive(t, deliveryLiveTimeline, liveTimelineOf(heldTo, prs, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{}))
	nextTo := heldTo.Add(time.Minute)
	moved := mustEncodeLive(t, deliveryLiveTimeline, liveTimelineOf(nextTo, prs, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{}))
	if delta, ok := diffDeliveryBody(moved, held.revs); ok {
		t.Fatalf("a window that moved alone sent %+v", delta)
	}
	window := delivery.DeliveryWindowView{From: liveFrom, To: heldTo}
	heldMeasures := mustEncodeLive(t, deliveryLiveMeasures, liveMeasuresOf(window, heldTo, 1))
	window.To = nextTo
	if delta, ok := diffDeliveryBody(mustEncodeLive(t, deliveryLiveMeasures, liveMeasuresOf(window, nextTo, 1)), heldMeasures.revs); ok {
		t.Fatalf("a measures window that moved alone sent %+v", delta)
	}

	// With a change beside it, the window is included.
	retitled := slices.Clone(prs)
	retitled[1].Title = "feat: renamed"
	next := mustEncodeLive(t, deliveryLiveTimeline, liveTimelineOf(nextTo, retitled, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{}))
	delta, ok := liveDiff(t, held, next)
	if !ok {
		t.Fatal("a retitled pull request sent no delta")
	}
	if set, _, _, _ := liveSections(delta); !slices.Equal(set, []string{"window"}) {
		t.Errorf("set = %v, want the window included with the change", set)
	}
	var got delivery.DeliveryWindowView
	if err := json.Unmarshal(delta.Set["window"], &got); err != nil || !got.To.Equal(nextTo) {
		t.Errorf("set.window = %s (%v), want to %s", delta.Set["window"], err, nextTo)
	}
	// A subscriber already holding the moved window is not sent it again.
	afterMove, ok := diffDeliveryBody(next, moved.revs)
	if !ok {
		t.Fatal("a retitled pull request sent no delta to a page holding the moved window")
	}
	if _, included := afterMove.Set["window"]; included {
		t.Error("set.window was sent to a page that already holds it")
	}
}

func TestComputedAtAndFreshnessAloneAreNoChange(t *testing.T) {
	t.Parallel()
	heldAt := liveFrom.Add(48 * time.Hour)
	nextAt := heldAt.Add(5 * time.Minute)
	window := delivery.DeliveryWindowView{From: liveFrom, To: heldAt}
	failure := "rate limited"

	timeline := liveTimelineOf(heldAt, []delivery.DeliveryPRView{livePR(1)}, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{})
	held := mustEncodeLive(t, deliveryLiveTimeline, timeline)
	timeline.Freshness = delivery.DeliveryFreshnessView{LastEventAt: &nextAt, LastError: &failure, UnfetchableCount: 3}
	timeline.Measures.ComputedAt = nextAt
	timeline.Measures.Freshness = timeline.Freshness
	if delta, ok := diffDeliveryBody(mustEncodeLive(t, deliveryLiveTimeline, timeline), held.revs); ok {
		t.Errorf("timeline: freshness and computed_at alone sent %+v", delta)
	}

	measuresBody := liveMeasuresOf(window, heldAt, 1)
	heldMeasures := mustEncodeLive(t, deliveryLiveMeasures, measuresBody)
	measuresBody.ComputedAt, measuresBody.Freshness = nextAt, delivery.DeliveryFreshnessView{LastError: &failure}
	if delta, ok := diffDeliveryBody(mustEncodeLive(t, deliveryLiveMeasures, measuresBody), heldMeasures.revs); ok {
		t.Errorf("measures: freshness and computed_at alone sent %+v", delta)
	}

	pipeline := livePipelineOf(heldAt, 3)
	heldPipeline := mustEncodeLive(t, deliveryLivePipeline, pipeline)
	pipeline.ComputedAt, pipeline.Freshness = nextAt, delivery.DeliveryFreshnessView{LastError: &failure}
	if delta, ok := diffDeliveryBody(mustEncodeLive(t, deliveryLivePipeline, pipeline), heldPipeline.revs); ok {
		t.Errorf("pipeline: freshness and computed_at alone sent %+v", delta)
	}
}

func TestAChangedMeasureSendsTheMeasuresWhole(t *testing.T) {
	t.Parallel()
	at := liveFrom.Add(48 * time.Hour)
	window := delivery.DeliveryWindowView{From: liveFrom, To: at}
	held := mustEncodeLive(t, deliveryLiveMeasures, liveMeasuresOf(window, at, 1))
	nextBody := liveMeasuresOf(window, at.Add(time.Minute), 2)
	next := mustEncodeLive(t, deliveryLiveMeasures, nextBody)
	delta, ok := liveDiff(t, held, next)
	if !ok {
		t.Fatal("a changed measure sent no delta")
	}
	if set, items, mapNames, counts := liveSections(delta); !slices.Equal(set, []string{"measures"}) || len(items)+len(mapNames)+len(counts) != 0 {
		t.Errorf("set %v, items %v, maps %v, counts %v; want the measures alone", set, items, mapNames, counts)
	}
	var sent measures.Result
	if err := json.Unmarshal(delta.Set["measures"], &sent); err != nil || !reflect.DeepEqual(sent, nextBody.Measures) {
		t.Errorf("set.measures = %s (%v), want the new measures whole", delta.Set["measures"], err)
	}

	// An unowned P0 moves unowned_p0 and its status, not the measures.
	nextBody = liveMeasuresOf(window, at, 1)
	nextBody.UnownedP0 = []delivery.UnownedIssue{{Key: "ACME-7", Title: "Outage"}}
	nextBody.Status.UnownedP0 = false
	if delta, ok := liveDiff(t, held, mustEncodeLive(t, deliveryLiveMeasures, nextBody)); !ok {
		t.Error("an unowned P0 sent no delta")
	} else if set, _, _, _ := liveSections(delta); !slices.Equal(set, []string{"status", "unowned_p0"}) {
		t.Errorf("set = %v, want status and unowned_p0", set)
	}

	// On the timeline, the measures are sent whole, their computed_at included.
	prs := []delivery.DeliveryPRView{livePR(1)}
	timeline := liveTimelineOf(at, prs, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{})
	heldTimeline := mustEncodeLive(t, deliveryLiveTimeline, timeline)
	timeline.Measures = liveMeasuresOf(timeline.Window, at.Add(time.Minute), 3)
	delta, ok = liveDiff(t, heldTimeline, mustEncodeLive(t, deliveryLiveTimeline, timeline))
	if !ok {
		t.Fatal("the timeline's changed measures sent no delta")
	}
	var sentWhole deliveryMeasuresResponse
	if err := json.Unmarshal(delta.Set["measures"], &sentWhole); err != nil || !reflect.DeepEqual(sentWhole.Measures, timeline.Measures.Measures) || !sentWhole.ComputedAt.Equal(timeline.Measures.ComputedAt) {
		t.Errorf("set.measures = %s (%v), want the timeline's new measures whole", delta.Set["measures"], err)
	}
}

func TestAPipelineCardThatMovedIsTheOnlyField(t *testing.T) {
	t.Parallel()
	at := liveFrom.Add(12 * time.Hour)
	held := mustEncodeLive(t, deliveryLivePipeline, livePipelineOf(at, 3))
	next := mustEncodeLive(t, deliveryLivePipeline, livePipelineOf(at.Add(time.Minute), 4))
	delta, ok := liveDiff(t, held, next)
	if !ok {
		t.Fatal("a production deploy's timing moved and sent no delta")
	}
	if set, items, mapNames, counts := liveSections(delta); !slices.Equal(set, []string{"production_apply"}) || len(items)+len(mapNames)+len(counts) != 0 {
		t.Errorf("set %v, items %v, maps %v, counts %v; want production_apply alone", set, items, mapNames, counts)
	}
	if got := slices.Sorted(maps.Keys(delta.Revs.Fields)); !slices.Equal(got, []string{"production_apply"}) {
		t.Errorf("revs.fields = %v, want production_apply alone", got)
	}
}

func TestDiffAgainstAPagesRevsAfterReconnect(t *testing.T) {
	t.Parallel()
	to := liveFrom.Add(48 * time.Hour)
	page := mustEncodeLive(t, deliveryLiveTimeline, liveTimelineOf(to, []delivery.DeliveryPRView{livePR(1), livePR(2), livePR(3)}, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{}))

	// While the page was away: #1 left the window, #2 was retitled, #5 merged, and a group formed.
	retitled := livePR(2)
	retitled.Title = "feat: renamed"
	nowBody := liveTimelineOf(to, []delivery.DeliveryPRView{retitled, livePR(3), livePR(5)}, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{})
	nowBody.SessionGroups = []delivery.SessionGroup{{
		ID: "8b1f0e64-58c4-4a3b-9b1e-6f4b2a8d1c11", Name: "Planners", Sessions: []string{"s-1"},
		CreatedBy: model.Actor{Kind: "user", ID: "alice"}, CreatedAt: to, UpdatedBy: model.Actor{Kind: "user", ID: "alice"}, UpdatedAt: to,
	}}
	now := mustEncodeLive(t, deliveryLiveTimeline, nowBody)

	delta, ok := liveDiff(t, page, now)
	if !ok {
		t.Fatal("a reconnecting page was sent nothing")
	}
	if got := liveUpsertIDs(t, delta, "prs"); !slices.Equal(got, []string{"acme/widgets#2", "acme/widgets#5"}) {
		t.Errorf("items.prs.upsert = %v, want #2 and #5 in the body's order", got)
	}
	if got := delta.Items["prs"].Remove; !slices.Equal(got, []string{"acme/widgets#1"}) {
		t.Errorf("items.prs.remove = %v, want #1", got)
	}
	if got := liveUpsertIDs(t, delta, "session_groups"); !slices.Equal(got, []string{nowBody.SessionGroups[0].ID}) {
		t.Errorf("items.session_groups.upsert = %v, want the new group", got)
	}
	if _, sent := delta.Items["runs"]; sent {
		t.Error("items.runs was sent, though no run changed")
	}
	// Once the page holds what it was sent, nothing more.
	if extra, ok := diffDeliveryBody(now, liveApplyRevs(page.revs, delta.Revs)); ok {
		t.Errorf("after the resume's delta the page is sent %+v more", extra)
	}
}

func TestAListWithARepeatedIDIsRefused(t *testing.T) {
	t.Parallel()
	body := liveTimelineOf(liveFrom.Add(time.Hour), []delivery.DeliveryPRView{livePR(1), livePR(1)}, []delivery.DeliveryWaitingPRView{}, []delivery.DeliveryRunView{})
	if _, _, err := encodeDeliveryBody(deliveryLiveTimeline, deliveryLiveKinds[deliveryLiveTimeline], body); err == nil || !strings.Contains(err.Error(), `"acme/widgets#1" twice`) {
		t.Fatalf("encode = %v, want a refusal naming the repeated id", err)
	}
}

// TestAListItemIsKeyedByItsKindsIDField: a credential request carries no id, only its record_id,
// so a credential_requests view's pending list is keyed by the field its classes name, and the
// same rows keyed by id are refused rather than sent under a key no page can merge them by.
func TestAListItemIsKeyedByItsKindsIDField(t *testing.T) {
	t.Parallel()
	const first, second = "2f1b6c0e-4d7a-4b1e-9c3f-8a5d7e6b4c21", "5c8e1a7d-2b4f-4e6a-8d1c-3f9b2a7e5d10"
	body := credentialRequestsLiveBody{
		Pending: []wire.PendingEntry{
			liveCredentialRequest(first, -time.Hour, "pending", ""),
			liveCredentialRequest(second, -2*time.Hour, "pending", ""),
		},
		Total: 2, Broker: "answered",
	}
	encoded := mustEncodeLive(t, credentialRequestsLiveView, body)
	ids := []string{}
	for _, item := range encoded.items["pending"] {
		ids = append(ids, item.id)
	}
	if !slices.Equal(ids, []string{first, second}) {
		t.Errorf("the pending items are %v, want the two rows by record_id, in the body's order", ids)
	}
	if got := slices.Sorted(maps.Keys(encoded.revs.Items["pending"])); !slices.Equal(got, []string{first, second}) {
		t.Errorf("revs.items.pending names %v, want the two rows by record_id", got)
	}

	byID := listLiveKinds[credentialRequestsLiveView]
	byID.ids = nil
	if _, _, err := encodeDeliveryBody(credentialRequestsLiveView, byID, body); err == nil || !strings.Contains(err.Error(), "no id") {
		t.Errorf("the rows keyed by id encode with %v, want a refusal: a credential request has no id", err)
	}
}

// TestTheLiveFixturesAreWhatTheDiffWrites holds packages/contracts/fixtures/live, which the
// contracts' and the dashboard's Bun tests read, to the frames this package writes: a timeline
// snapshot, the delta of one deploy, a merge and a pull request leaving the window, the snapshot
// a page subscribing afterwards gets (applying the delta to the first gives its body, but for the
// freshness a delta never carries), a freshness verdict, an error, the event feed's start, one of
// its events and its end, and an agent view's responder verdict, the one agent frame whose data
// Dispatch writes itself. It writes a `legion` view's snapshot and delta as well
// (liveLegionBoard), which carry the board's issues map: the delta sends the entry whose stored
// row moved, whole, null for the entry that left, and the header and the columns that moved, and
// no entry whose values only grew with the clock. It writes the three list views' frames too, a
// snapshot, a delta and the snapshot a page subscribing afterwards gets: a credential_requests
// view's, keyed by record_id, whose delta sends a row that expired, two new rows and the count,
// and removes a dismissed one; an inbox view's, whose delta sends a new ask and an ask with a new
// reply, and removes an answered one; and the view of every session's with seen, keyed by
// session_id, whose delta sends a session that started, removes one that ended with its seen
// entries, and sends a heartbeat's last_seen and an answered ask's open_asks entry and no row. A
// list view counts its own frames, so each snapshot is seq 1 and the delta seq 2, and it reads no
// change log, so each frame's changed_at is null.
// `go test ./internal/dispatch/api -run TestTheLiveFixturesAreWhatTheDiffWrites -update`
// rewrites them.
func TestTheLiveFixturesAreWhatTheDiffWrites(t *testing.T) {
	// Not parallel: it sets pmdoc's block ID generator for the whole process
	// (pmdoc.SetBlockIDGenerator in liveFixtureEventFrame).
	heldTo := liveFrom.Add(48 * time.Hour)
	second := withIssue(livePR(2), "ACME-2", "Second issue")
	second.Author = "hubot"
	held := mustEncodeLive(t, deliveryLiveTimeline, liveTimelineOf(heldTo,
		[]delivery.DeliveryPRView{livePR(1), second, livePR(3)},
		[]delivery.DeliveryWaitingPRView{{MergedAt: liveFrom.Add(-3 * time.Hour)}},
		[]delivery.DeliveryRunView{liveRun(41, 0)}))

	// Ninety minutes on: #1 left the window, so did hubot and ACME-2 with #2, a deploy shipped #3
	// and the waiting entry, and #4 merged.
	nextTo := heldTo.Add(90 * time.Minute)
	deployedAt := liveFrom.Add(47 * time.Hour)
	shipped := shippedBy(livePR(3), 42, deployedAt)
	nextBody := liveTimelineOf(nextTo,
		[]delivery.DeliveryPRView{shipped, livePR(4)},
		[]delivery.DeliveryWaitingPRView{{MergedAt: liveFrom.Add(-3 * time.Hour), DeployedAt: &deployedAt}},
		[]delivery.DeliveryRunView{liveRun(41, 0), liveRun(42, 46, shipped)})
	nextBody.Window.From = liveFrom.Add(90 * time.Minute)
	nextBody.Measures.Window = nextBody.Window
	next := mustEncodeLive(t, deliveryLiveTimeline, nextBody)

	delta, ok := liveDiff(t, held, next)
	if !ok {
		t.Fatal("the fixture's change sent no delta")
	}
	snapshotAt := heldTo.Add(-time.Minute)
	delta.Sub, delta.Seq, delta.ChangedAt = "timeline-1", "42", &deployedAt

	// Ninety minutes on, ACME-3 took a slot and ACME-4's row went (liveLegionBoard).
	legionHeld := mustEncodeLive(t, legionBoardView, liveLegionBoard(liveLegionAt, false))
	legionNextAt := liveLegionAt.Add(90 * time.Minute)
	// ACME-2's grown values differ between bodies, but the subscriber grows its held entry.
	// Compare the sent sections directly rather than using liveDiff's exact body comparison.
	legionDelta, ok := diffDeliveryBody(mustEncodeLive(t, legionBoardView, liveLegionBoard(legionNextAt, true)), legionHeld.revs)
	if !ok {
		t.Fatal("the Legion board's change sent no delta")
	}
	if sent, set := slices.Sorted(maps.Keys(legionDelta.Maps["issues"])), slices.Sorted(maps.Keys(legionDelta.Set)); !slices.Equal(sent, []string{"ACME-3", "ACME-4"}) ||
		string(legionDelta.Maps["issues"]["ACME-4"]) != "null" || !slices.Equal(set, []string{"columns", "header"}) {
		t.Fatalf("the Legion board's delta sends the issues entries %v and the fields %v, want ACME-3's, ACME-4's null, and the columns and the header: ACME-2's values only grew", sent, set)
	}
	legionSnapshotAt, legionChangedAt := liveLegionAt.Add(-time.Minute), legionNextAt.Add(-time.Minute)
	legionDelta.Sub, legionDelta.Seq, legionDelta.ChangedAt = "legion-1", "42", &legionChangedAt

	// Fifteen minutes on: B's deadline passed, so it expired and stands after the pending rows;
	// the reader dismissed C, which had expired; and a secret request (D) and a machine login (E)
	// were asked.
	const (
		recordA = "2f1b6c0e-4d7a-4b1e-9c3f-8a5d7e6b4c21"
		recordB = "5c8e1a7d-2b4f-4e6a-8d1c-3f9b2a7e5d10"
		recordC = "9a3d5f7b-6e2c-4a8d-b1f4-7c6e8d2a9b35"
		recordD = "c4e7b2a9-8f1d-4c3b-a6e5-2d8f4b7c1e63"
		recordE = "e1d9c6b3-7a4f-4d2e-9b8c-5f3a1e7d2c84"
	)
	credentialsHeld := mustEncodeLive(t, credentialRequestsLiveView, credentialRequestsLiveBody{
		Pending: []wire.PendingEntry{
			liveCredentialRequest(recordA, -time.Hour, "pending", ""),
			liveCredentialRequest(recordB, -110*time.Minute, "pending", ""),
			liveCredentialRequest(recordC, -30*time.Hour, "expired", ""),
		},
		Total: 3, Broker: "answered",
	})
	credentialsNext := mustEncodeLive(t, credentialRequestsLiveView, credentialRequestsLiveBody{
		Pending: []wire.PendingEntry{
			liveCredentialRequest(recordE, 10*time.Minute, "pending", "build-runner-1"),
			liveCredentialRequest(recordD, 5*time.Minute, "pending", ""),
			liveCredentialRequest(recordA, -time.Hour, "pending", ""),
			liveCredentialRequest(recordB, -110*time.Minute, "expired", ""),
		},
		Total: 4, Broker: "answered",
	})
	credentialsDelta, ok := liveDiff(t, credentialsHeld, credentialsNext)
	if !ok {
		t.Fatal("the credential requests' change sent no delta")
	}
	credentialsDelta.Sub, credentialsDelta.Seq = "credential-requests-1", "2"

	// Twenty minutes on: alice answered X, so it left the Inbox; the asker replied on Y, whose
	// newest moment is now that reply's, newer than W, a question asked since on an issue of Y's
	// priority; and Z, a project document's ask waiting on its agent, stands.
	const (
		askW = "5f6a7b8c-9d0e-4f1a-8b2c-3d4e5f6a7b8c"
		askX = "1c2d3e4f-5a6b-4c7d-8e9f-0a1b2c3d4e5f"
		askY = "3e4f5a6b-7c8d-4e9f-8a1b-2c3d4e5f6a7b"
		askZ = "7a8b9c0d-1e2f-4a3b-8c4d-5e6f7a8b9c0d"
	)
	askedX := liveInboxAsk(askX, "Ship the fix to production tonight?", liveInboxAt.Add(-3*time.Hour), "ACME-1", 0, "human")
	askedY := withLiveReply(liveInboxAsk(askY, "Which region takes the replica first?", liveInboxAt.Add(-5*time.Hour), "ACME-2", 1, "human"),
		"0d1e2f3a-4b5c-4d6e-8f7a-8b9c0d1e2f3a", liveAsker, "The replica is ready in both regions.", liveInboxAt.Add(-time.Hour))
	askedZ := liveInboxAsk(askZ, "Does the roadmap keep the March date?", liveInboxAt.Add(-2*time.Hour), "", 0, "agent")
	askedZ.IssueKey, askedZ.Issue, askedZ.Priority, askedZ.ResolvedPriority = nil, nil, nil, nil
	askedZ.ArtifactID, askedZ.Document = new("8e9f0a1b-2c3d-4e5f-9a6b-7c8d9e0f1a2b"), &inboxDocument{Project: "ACME", Slug: "roadmap", Name: "Roadmap"}
	askedZ = withLiveReply(askedZ, "2a3b4c5d-6e7f-4a8b-9c0d-1e2f3a4b5c6d", liveAlice, "Only if the replica ships first.", liveInboxAt.Add(-90*time.Minute))
	inboxHeld := mustEncodeLive(t, inboxLiveView, inboxLiveBody{Asks: []inboxAsk{askedX, askedY, askedZ}, Total: 3})
	repliedY := withLiveReply(askedY, "4c5d6e7f-8a9b-4c0d-9e1f-2a3b4c5d6e7f", liveAsker, "The first region's replica is serving reads.", liveInboxAt.Add(12*time.Minute))
	askedW := liveInboxAsk(askW, "May the deploy skip the staging soak?", liveInboxAt.Add(10*time.Minute), "ACME-3", 1, "human")
	inboxNext := mustEncodeLive(t, inboxLiveView, inboxLiveBody{Asks: []inboxAsk{repliedY, askedW, askedZ}, Total: 3})
	inboxDelta, ok := liveDiff(t, inboxHeld, inboxNext)
	if !ok {
		t.Fatal("the Inbox's change sent no delta")
	}
	inboxDelta.Sub, inboxDelta.Seq = "inbox-1", "2"

	// Two minutes on: B ended, D started in a pane of its own and wrote an event, A sent a
	// heartbeat and its ask was answered, and C, unresponsive, stands.
	const (
		sessionA = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
		sessionB = "1b2c3d4e-5f6a-4b7c-9d8e-0f1a2b3c4d5e"
		sessionC = "2c3d4e5f-6a7b-4c8d-ae9f-1a2b3c4d5e6f"
		sessionD = "3d4e5f6a-7b8c-4d9e-bf0a-2b3c4d5e6f7a"
	)
	seenAt := liveInboxAt.UnixMilli()
	stalledAt := seenAt - 10*60_000
	agentsHeld := mustEncodeLive(t, agentsLiveView, agentsLiveBody{
		Agents: []agentStateRow{
			liveAgentRow(sessionA, "planner", envoy.StateLive, 0, "planner"),
			liveAgentRow(sessionB, "reviewer", envoy.StateLive, 0),
			liveAgentRow(sessionC, "builder", envoy.StateUnresponsive, stalledAt),
		},
		Total: 3, Complete: true, Listener: agentsListenerAnswered,
		LastSeen:     map[string]int64{sessionA: seenAt - 40_000, sessionB: seenAt - 70_000, sessionC: stalledAt},
		LastActivity: map[string]string{sessionA: timestampValue(liveInboxAt.Add(-3 * time.Minute))},
		OpenAsks:     map[string]int{sessionA: 1, sessionB: 0, sessionC: 0},
		TmuxPlace:    map[string]listenerwire.TmuxPlace{sessionA: liveAgentPane("editor", 1)},
	})
	agentsNext := mustEncodeLive(t, agentsLiveView, agentsLiveBody{
		Agents: []agentStateRow{
			liveAgentRow(sessionA, "planner", envoy.StateLive, 0, "planner"),
			liveAgentRow(sessionC, "builder", envoy.StateUnresponsive, stalledAt),
			liveAgentRow(sessionD, "tester", envoy.StateLive, 0),
		},
		Total: 3, Complete: true, Listener: agentsListenerAnswered,
		LastSeen: map[string]int64{sessionA: seenAt + 50_000, sessionC: stalledAt, sessionD: seenAt + 30_000},
		LastActivity: map[string]string{
			sessionA: timestampValue(liveInboxAt.Add(-3 * time.Minute)), sessionD: timestampValue(liveInboxAt.Add(time.Minute)),
		},
		OpenAsks:  map[string]int{sessionA: 0, sessionC: 0, sessionD: 0},
		TmuxPlace: map[string]listenerwire.TmuxPlace{sessionA: liveAgentPane("editor", 1), sessionD: liveAgentPane("shell", 2)},
	})
	agentsDelta, ok := liveDiff(t, agentsHeld, agentsNext)
	if !ok {
		t.Fatal("the roster's change sent no delta")
	}
	agentsDelta.Sub, agentsDelta.Seq = "agents-1", "2"

	event := liveFixtureEventFrame(t)
	frames := map[string]any{
		"snapshot.json":                     held.snapshot("timeline-1", 41, &snapshotAt),
		"delta.json":                        delta,
		"after.json":                        next.snapshot("timeline-1", 42, &deployedAt),
		"legion_snapshot.json":              legionHeld.snapshot("legion-1", 41, &legionSnapshotAt),
		"legion_delta.json":                 legionDelta,
		"credential_requests_snapshot.json": credentialsHeld.snapshot("credential-requests-1", 1, nil),
		"credential_requests_delta.json":    credentialsDelta,
		"credential_requests_after.json":    credentialsNext.snapshot("credential-requests-1", 1, nil),
		"inbox_snapshot.json":               inboxHeld.snapshot("inbox-1", 1, nil),
		"inbox_delta.json":                  inboxDelta,
		"inbox_after.json":                  inboxNext.snapshot("inbox-1", 1, nil),
		"agents_snapshot.json":              agentsHeld.snapshot("agents-1", 1, nil),
		"agents_delta.json":                 agentsDelta,
		"agents_after.json":                 agentsNext.snapshot("agents-1", 1, nil),
		"heartbeat.json":                    liveHeartbeat,
		// The reconcile last ran two hours before the snapshot, past deliveryStaleAfter, so the
		// sources it reconciles are stale.
		"freshness.json": DeliveryLiveFreshness{
			Type:      "freshness",
			Freshness: delivery.DeliveryFreshnessView{LastEventAt: &snapshotAt, LastReconcileAt: new(snapshotAt.Add(-2 * time.Hour))},
			Stale:     deliveryReconciledSources,
		},
		"error.json": LiveError{
			Type: "error", Sub: "timeline-1", Code: "DELIVERY_NOT_CONFIGURED",
			Message: "delivery is not configured; set delivery_settings through PUT /api/v2/settings/delivery",
		},
		"events_start.json": liveEventsStart("events-1", 41, true),
		"event.json":        event,
		"ended.json":        liveEnded("events-1", liveEndedBehind),
		"agent.json":        liveAgentFrame("agent-1", agentEventResponder, responderEvent(true)),
	}
	for name, frame := range frames {
		got, err := json.MarshalIndent(frame, "", "  ")
		if err != nil {
			t.Fatalf("encode %s: %v", name, err)
		}
		got = append(got, '\n')
		path := liveFixturePath(name)
		if *updateFixtures {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, got, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s (run with -update to write it): %v", path, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s differs from the frame the diff writes (run with -update):\n%s", path, got)
		}
	}
}

// liveFixturePath is the path of the fixture name, of packages/contracts/fixtures/live.
func liveFixturePath(name string) string {
	return filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "live", name)
}

// readLiveFixture is the bytes of the fixture name, of packages/contracts/fixtures/live.
func readLiveFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(liveFixturePath(name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return data
}

// TestTheClientLiveFixturesAreFramesTheSocketReads holds the page's frames in
// packages/contracts/fixtures/live, which the contracts' Bun tests hold to LiveSubscribe and
// LiveUnsubscribe key for key, to what the socket reads: each decodes into the struct the socket
// decodes it into, and each subscribe's resume decodes as its view's kind's. The decode here
// refuses a member the struct does not declare, where the socket ignores one
// (decodeSocketClientFrame, so a newer build's page is served): a key the contract gains that the
// server does not read fails here, rather than reaching every page as a member the server quietly
// drops. It reads each list view's snapshot and delta back as the page holds them, and the
// subscribe that resumes the view from them as the socket reads it.
func TestTheClientLiveFixturesAreFramesTheSocketReads(t *testing.T) {
	t.Parallel()
	for name, kind := range map[string]string{
		"subscribe_timeline.json": deliveryLiveTimeline,
		"subscribe_events.json":   liveEventsView,
		"subscribe_agent.json":    liveAgentView,
	} {
		frame := decodeSocketFrameAs[LiveSubscribe](t, readLiveFixture(t, name))
		if frame.Type != "subscribe" || frame.Sub == "" || frame.View.Kind != kind {
			t.Errorf("%s = %+v, want a subscribe to a %s view", name, frame, kind)
			continue
		}
		// Each fixture carries every member its view's kind takes: a delivery or events view its
		// resume, an agent view its session_id and no resume.
		var err error
		complete := false
		switch kind {
		case deliveryLiveTimeline:
			var resume *DeliveryLiveResume
			resume, err = decodeLiveResume[DeliveryLiveResume](frame.Resume)
			complete = resume != nil && frame.View.Window != nil && frame.View.Query != nil
		case liveEventsView:
			var resume *EventsLiveResume
			resume, err = decodeLiveResume[EventsLiveResume](frame.Resume)
			complete = resume != nil
		case liveAgentView:
			complete = !hasLiveResume(frame.Resume) && frame.View.SessionID != nil
		}
		if err != nil || !complete {
			t.Errorf("%s = %+v with resume %s, want every member its view's kind takes, as that kind's (%v)", name, frame, frame.Resume, err)
		}
	}
	unsubscribe := decodeSocketFrameAs[LiveUnsubscribe](t, readLiveFixture(t, "unsubscribe.json"))
	if unsubscribe.Type != "unsubscribe" || unsubscribe.Sub == "" {
		t.Errorf("unsubscribe.json = %+v, want an unsubscribe the socket reads", unsubscribe)
	}
	// A page that applied a list view's snapshot and delta resumes the view with what it holds:
	// the delta's seq, and the snapshot's revisions with the delta's applied, by the rows' own id
	// field, which are the revisions a page subscribing afterwards is sent. The socket reads that
	// subscribe, and its resume as a DeliveryLiveResume.
	for kind, view := range map[string]LiveView{
		agentsLiveView:             {DeliveryLiveView: DeliveryLiveView{Kind: agentsLiveView}, All: json.RawMessage(`true`), Seen: json.RawMessage(`true`)},
		credentialRequestsLiveView: {DeliveryLiveView: DeliveryLiveView{Kind: credentialRequestsLiveView}},
		inboxLiveView:              {DeliveryLiveView: DeliveryLiveView{Kind: inboxLiveView}},
	} {
		snapshot := decodeSocketFrameAs[DeliveryLiveSnapshot](t, readLiveFixture(t, kind+"_snapshot.json"))
		delta := decodeSocketFrameAs[DeliveryLiveDelta](t, readLiveFixture(t, kind+"_delta.json"))
		after := decodeSocketFrameAs[DeliveryLiveSnapshot](t, readLiveFixture(t, kind+"_after.json"))
		resume, err := json.Marshal(DeliveryLiveResume{Seq: delta.Seq, Revs: liveApplyRevs(snapshot.Revs, delta.Revs)})
		if err != nil {
			t.Fatal(err)
		}
		subscribe, err := json.Marshal(LiveSubscribe{Type: "subscribe", Sub: snapshot.Sub, View: view, Resume: resume})
		if err != nil {
			t.Fatal(err)
		}
		frame := decodeSocketFrameAs[LiveSubscribe](t, subscribe)
		held, err := decodeLiveResume[DeliveryLiveResume](frame.Resume)
		if err != nil || held == nil || frame.View.Kind != kind || held.Seq != delta.Seq || !reflect.DeepEqual(liveFlatRevs(held.Revs), liveFlatRevs(after.Revs)) {
			t.Errorf("%s: the page resumes with %s (%v), want seq %s and the revisions of %s_after.json, %v", kind, frame.Resume, err, delta.Seq, kind, after.Revs)
		}
	}
}
