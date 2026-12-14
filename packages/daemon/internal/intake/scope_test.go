package intake

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// scopeCase is one fact of a type and the scope ScopeOf must answer for it.
type scopeCase struct {
	name string
	fact Fact
	want treelock.Scope
}

const (
	scopeIssue = "ACME-1"
	scopeRepo  = "acme/widgets"
)

// wantScopes is the scope of every fact type, by its name: the plan's §2 table. A type a fact
// names its issue by takes that issue's tree; a pull request event takes its pull request's tree;
// a push takes its issue's tree or its linked head's trees; a listener's role message takes its
// claim's tree; every other type runs exclusive.
func wantScopes() map[string][]scopeCase {
	pr := treelock.ForPullRequests(treelock.PullRequestRef{Repo: scopeRepo, Number: 7})
	// A synchronize takes its pull request's tree where it is recorded and no tree where it is
	// not, which its handler reads again in its transaction.
	ifRecorded := treelock.ForPullRequestIfRecorded(treelock.PullRequestRef{Repo: scopeRepo, Number: 7})
	issue := treelock.ForIssues(scopeIssue)
	// A labelled update reads before its take whether its issue is recorded (an admission grant where
	// it is not), and every update whether it moves its issue between trees (a parent set, changed or
	// removed, a child first recorded under a tree, a re-read, a labelled todo out of an ended tree).
	moveOf := func(status string, labelled bool, parent string) *treelock.MoveRef {
		return &treelock.MoveRef{Issue: scopeIssue, Parent: parent, Todo: status == "todo", LabelledTodo: labelled && status == "todo"}
	}
	labelled := func(status string) treelock.Scope {
		scope := treelock.ForIssues(scopeIssue)
		scope.Admits, scope.Moves = scopeIssue, moveOf(status, true, "")
		return scope
	}
	restingOnIssue := func(status string) treelock.Scope {
		return treelock.Scope{Kind: treelock.KindTrees, Issues: []string{scopeIssue}, Admits: scopeIssue,
			Resting: &treelock.RestingRef{Issues: []string{scopeIssue}}, Moves: moveOf(status, true, "")}
	}
	exclusive := treelock.Exclusive()
	claims := treelock.Scope{Kind: treelock.KindTrees, OptionalIssues: []string{scopeIssue}, ClaimsOfIssues: []string{scopeIssue}, IssueKeys: []string{scopeIssue}}
	issueBranchPush := treelock.ForOwnIssueIfRecorded(scopeIssue)
	issueBranchPush.OptionalHeads = []treelock.HeadRef{{Repo: scopeRepo, Branch: "legion/" + scopeIssue}}
	issueBranchPush.Base = &treelock.BaseRef{Repo: scopeRepo, Branch: "legion/" + scopeIssue}
	one := func(fact Fact, want treelock.Scope) []scopeCase { return []scopeCase{{fact: fact, want: want}} }
	return map[string][]scopeCase{
		// The ten pull request events, each by its repository and number.
		"PullRequestOpened":       one(PullRequestOpened{Repo: scopeRepo, Number: 7}, pr),
		"PullRequestSynchronized": one(PullRequestSynchronized{Repo: scopeRepo, Number: 7}, ifRecorded),
		// A review takes its pull request's tree; an approval reads before any lock whether its
		// issue stands in reviewing, where its move owes the issue's slot (an admission grant), and
		// runs exclusive there (treelock.ForApproval).
		"PullRequestReview": {
			{name: "a comment", fact: PullRequestReview{Repo: scopeRepo, Number: 7, State: "commented"}, want: pr},
			{name: "a change request", fact: PullRequestReview{Repo: scopeRepo, Number: 7, State: "changes_requested"}, want: pr},
			{name: "an approval", fact: PullRequestReview{Repo: scopeRepo, Number: 7, State: "approved"}, want: treelock.ForApproval(scopeRepo, 7)},
			{name: "an approval in GitHub's case", fact: PullRequestReview{Repo: scopeRepo, Number: 7, State: "APPROVED"}, want: treelock.ForApproval(scopeRepo, 7)},
		},
		"PullRequestChecks":           one(PullRequestChecks{Repo: scopeRepo, Number: 7}, pr),
		"PullRequestMergeability":     one(PullRequestMergeability{Repo: scopeRepo, Number: 7}, pr),
		"PullRequestMergeStateUnread": one(PullRequestMergeStateUnread{Repo: scopeRepo, Number: 7}, pr),
		"PullRequestReviewRequests":   one(PullRequestReviewRequests{Repo: scopeRepo, Number: 7}, pr),
		// A merge holds its pull request's tree and those of the pull requests its reads touch,
		// read before its take; its base is the merged branch (treelock.ForMergedPullRequest).
		"PullRequestMerged": one(PullRequestMerged{Repo: scopeRepo, Number: 7, Base: "main"}, treelock.ForMergedPullRequest(scopeRepo, 7, "main")),
		// A close and a dequeue take their pull request's tree; an unrecorded one raises LGT03 and
		// runs exclusive, until the replay of an unrecorded pull request's facts lands.
		"PullRequestClosed":   one(PullRequestClosed{Repo: scopeRepo, Number: 7}, pr),
		"PullRequestDequeued": one(PullRequestDequeued{Repo: scopeRepo, Number: 7}, pr),
		// A push to an issue's branch takes that issue's tree where it is recorded; a push to any
		// other branch is a linked head's, which takes every tree with a pull request on it and
		// allows the read of the open pull requests based on it.
		"Push": {
			// An issue's branch takes the issue's tree where recorded, and the trees of the pull
			// requests recorded on the branch, which the push writes (workflow's pushedTo).
			{name: "an issue's branch", fact: Push{Repo: scopeRepo, Branch: "legion/" + scopeIssue}, want: issueBranchPush},
			{name: "a linked head", fact: Push{Repo: scopeRepo, Branch: "fix/foo"}, want: treelock.ForPullRequestHeadIfRecorded(scopeRepo, "fix/foo", scopeRepo)},
			{name: "a linked head sent in another repository", fact: Push{Repo: scopeRepo, Branch: "fix/foo", BaseRepo: "acme/old-widgets"},
				want: treelock.ForPullRequestHeadIfRecorded(scopeRepo, "fix/foo", "acme/old-widgets")},
		},
		"ListenerWake": {
			{name: "a role message", fact: ListenerWake{Kind: ListenerWakeRole, Role: "role-token"}, want: treelock.ForClaims("role-token")},
			{name: "an agent message", fact: ListenerWake{Kind: ListenerWakeAgent, Session: "ses_1"}, want: treelock.ForSessions("ses_1")},
			{name: "a followed topic", fact: ListenerWake{Kind: ListenerWakeFollowed, Session: "ses_1"}, want: treelock.ForSessions("ses_1")},
			// It writes only the project's listener_reports row, which takes no barrier to read
			// and keeps itself by its greatest() upsert (record's open class).
			{name: "the listener's ready", fact: ListenerWake{Kind: ListenerWakeReady}, want: treelock.None()},
			// The handler reads any other kind as a role message (workflow's listenerWake), so the
			// scope is the claim its role names.
			{name: "a wake of no known kind", fact: ListenerWake{Role: "role-token"}, want: treelock.ForClaims("role-token")},
		},
		// The facts that name their issue.
		"DefectReport":     one(DefectReport{Issue: scopeIssue}, issue),
		"DefectWithdrawal": one(DefectWithdrawal{Issue: scopeIssue}, issue),
		// A move between trees runs exclusive (spec R2).
		"Handover": one(Handover{Issue: scopeIssue}, exclusive),
		// An update of an issue that carries the legion label takes its tree; an update of an
		// issue without the label takes its tree where it is recorded and its own issue key, under
		// which the leave cue's read of the steps resting on it is allowed (the ancestor guard). An
		// update that shows its issue leaving is a cue that writes onto the steps of other trees
		// resting on it, so it holds their trees too (treelock.Scope.Resting).
		"DispatchIssue": {
			{name: "a labelled issue at work", fact: DispatchIssue{Key: scopeIssue, Status: "in_progress", HandedOver: true}, want: labelled("in_progress")},
			{name: "a labelled issue in todo", fact: DispatchIssue{Key: scopeIssue, Status: "todo", HandedOver: true}, want: labelled("todo")},
			{name: "an issue without the label", fact: DispatchIssue{Key: scopeIssue, Status: "in_progress"},
				want: treelock.Scope{Kind: treelock.KindTrees, OptionalIssues: []string{scopeIssue}, IssueKeys: []string{scopeIssue},
					Resting: &treelock.RestingRef{Issues: []string{scopeIssue}}, Moves: moveOf("in_progress", false, "")}},
			{name: "an issue under a parent, with a re-read", fact: DispatchIssue{Key: scopeIssue, Parent: "ACME-2", Status: "todo",
				Reread: map[string][]string{"ACME-3": {"ACME-2"}}},
				want: treelock.Scope{Kind: treelock.KindTrees, OptionalIssues: []string{scopeIssue}, IssueKeys: []string{scopeIssue},
					Resting: &treelock.RestingRef{Issues: []string{scopeIssue}},
					Moves:   &treelock.MoveRef{Issue: scopeIssue, Parent: "ACME-2", Todo: true, Reread: true}}},
			{name: "a labelled issue Dispatch shows done", fact: DispatchIssue{Key: scopeIssue, Status: "done", HandedOver: true}, want: restingOnIssue("done")},
			{name: "a labelled issue Dispatch shows in retro", fact: DispatchIssue{Key: scopeIssue, Status: "retro", HandedOver: true}, want: restingOnIssue("retro")},
		},
		// An artifact event reads the steps of other roots resting on the document, which the
		// ancestor guard allows under the document's issue's key, and writes onto them.
		"DispatchArtifact": one(DispatchArtifact{Key: scopeIssue, ArtifactID: "doc-1"},
			treelock.Scope{Kind: treelock.KindTrees, OptionalIssues: []string{scopeIssue}, IssueKeys: []string{scopeIssue},
				Resting: &treelock.RestingRef{Artifacts: []string{"doc-1"}}}),
		"GateAboveDispatch": one(GateAboveDispatch{Read: DispatchArtifact{Key: scopeIssue}}, issue),
		// The read of an ancestor's approval request ends or opens a step resting on that ancestor,
		// so it holds the ancestor's key too: its tree where recorded, and its own issue key.
		"PendingBasisRead": {
			{name: "a seed that names no ancestor", fact: PendingBasisRead{Issue: scopeIssue}, want: issue},
			{name: "a seed of an ancestor of another tree", fact: PendingBasisRead{Issue: scopeIssue, Ancestor: "ACME-9"},
				want: treelock.Scope{Kind: treelock.KindTrees, Issues: []string{scopeIssue}, OptionalIssues: []string{"ACME-9"}, IssueKeys: []string{"ACME-9"}}},
		},
		// It tells the architect of its step's basis ancestor, of another tree (workflow's
		// tellBasisChanges): it holds that tree, read before the take.
		"BasisChangesRead": one(BasisChangesRead{Issue: scopeIssue}, treelock.Scope{Kind: treelock.KindTrees,
			Issues: []string{scopeIssue}, Resting: &treelock.RestingRef{StepsOf: []string{scopeIssue}}}),
		"ReparentRead": one(ReparentRead{Issue: scopeIssue}, exclusive),
		// An ask's events write only its root's mirror row, and nothing where the record holds no
		// root (workflow's recordedRoot): the issue's tree where it is recorded, and no tree where
		// it is not.
		"DispatchAskOpened":   one(DispatchAskOpened{Key: scopeIssue}, treelock.ForIssueIfRecorded(scopeIssue)),
		"DispatchAskRestored": one(DispatchAskRestored{Key: scopeIssue}, treelock.ForIssueIfRecorded(scopeIssue)),
		// A request's close writes onto the steps pending on it.
		"DispatchAskClosed": one(DispatchAskClosed{Key: scopeIssue, Ask: "ask-1"},
			treelock.Scope{Kind: treelock.KindTrees, OptionalIssues: []string{scopeIssue}, Resting: &treelock.RestingRef{Asks: []string{"ask-1"}}}),
		"DispatchAskReply":      one(DispatchAskReply{Key: scopeIssue}, treelock.ForIssueIfRecorded(scopeIssue)),
		"DispatchApprovalMoved": one(DispatchApprovalMoved{Key: scopeIssue}, treelock.ForIssueIfRecorded(scopeIssue)),
		"DispatchClaim":         one(DispatchClaim{Key: scopeIssue}, issue),
		"DispatchResultChanged": one(DispatchResultChanged{Key: scopeIssue}, issue),
		"MergeQueueReadDone":    one(MergeQueueReadDone{Issue: scopeIssue}, issue),
		"CloseChecksRead":       one(CloseChecksRead{Issue: scopeIssue}, issue),
		"MergeSnapshotRead":     one(MergeSnapshotRead{Issue: scopeIssue}, issue),
		"ForwardMergeComputed":  one(ForwardMergeComputed{Issue: scopeIssue}, issue),
		"MergeRead":             one(MergeRead{Issue: scopeIssue}, issue),
		"ConflictConfirmDone":   one(ConflictConfirmDone{Issue: scopeIssue}, issue),
		// A link read that shows the linked pull request merged applies the merge (workflow's
		// linkReadOf), so it takes the merge's scope beside its issue's tree.
		"PullRequestLinkReadDone": {
			{name: "a read of an open pull request", fact: PullRequestLinkReadDone{Issue: scopeIssue}, want: issue},
			{name: "a read that shows the merge", fact: PullRequestLinkReadDone{Issue: scopeIssue, Repo: scopeRepo, Number: 7,
				State: record.PullRequestMerged, Base: "main", Branch: "fix/foo"},
				want: treelock.Scope{Kind: treelock.KindTrees, Issues: []string{scopeIssue},
					Merged: &treelock.MergedRef{Repo: scopeRepo, Number: 7, Base: "main", Branch: "fix/foo"}}},
		},
		"PullRequestBranchReadDone": one(PullRequestBranchReadDone{Issue: scopeIssue}, issue),
		"PullRequestMissing":        one(PullRequestMissing{Issue: scopeIssue}, issue),
		"HandoffComplete":           one(HandoffComplete{Issue: scopeIssue}, issue),
		"BackwardMove":              one(BackwardMove{Issue: scopeIssue}, issue),
		"RetryOrEscalate":           one(RetryOrEscalate{Issue: scopeIssue}, issue),
		"RestartPhase":              one(RestartPhase{Issue: scopeIssue}, issue),
		// A sign-off that accepts reads the news told in its tree (record.TreeTold), which counts the
		// credits standing deliveries of other trees' claims carry: its scope takes those trees too.
		"SignOff":        one(SignOff{Issue: scopeIssue}, treelock.Scope{Kind: treelock.KindTrees, Issues: []string{scopeIssue}, NewsOfIssues: []string{scopeIssue}}),
		"GateRegistered": one(GateRegistered{Issue: scopeIssue}, issue),
		// A claim fact writes its claim's rows: the claims' trees of its issue, read before the take,
		// and the issue's tree where it is recorded (an operator tree's root is not).
		"PlanGiven":         one(PlanGiven{Issue: scopeIssue}, claims),
		"TaskStopped":       one(TaskStopped{Issue: scopeIssue}, issue),
		"CloseRoot":         one(CloseRoot{Issue: scopeIssue}, issue),
		"ClaimFailed":       one(ClaimFailed{Issue: scopeIssue}, claims),
		"SessionLost":       one(SessionLost{Issue: scopeIssue}, issue),
		"SessionStoreFault": one(SessionStoreFault{Issue: scopeIssue}, issue),
		"ClaimWriteRefused": one(ClaimWriteRefused{Issue: scopeIssue}, issue),
		"MemoryGuardKill":   one(MemoryGuardKill{Issue: scopeIssue}, issue),
		"VolumeNearFull":    one(VolumeNearFull{Issue: scopeIssue}, issue),
		"ClaimLaunched":     one(ClaimLaunched{Issue: scopeIssue}, claims),
		"ClaimReady":        one(ClaimReady{Issue: scopeIssue}, claims),
		"TaskConfirmed":     one(TaskConfirmed{Issue: scopeIssue}, issue),
		"GateRequestFound":  one(GateRequestFound{Issue: scopeIssue}, issue),
		// The end of a root's catch-up runs admission's promotion pass in its own transaction.
		"CatchUpApplied":          one(CatchUpApplied{Issue: scopeIssue}, exclusive),
		"LingerExpired":           one(LingerExpired{Issue: scopeIssue}, issue),
		"CheckReport":             one(CheckReport{Issue: scopeIssue}, issue),
		"CheckWakeDue":            one(CheckWakeDue{Issue: scopeIssue}, issue),
		"CheckLookEnded":          one(CheckLookEnded{Issue: scopeIssue}, issue),
		"CheckBound":              one(CheckBound{Issue: scopeIssue}, issue),
		"RetroReport":             one(RetroReport{Issue: scopeIssue}, issue),
		"RetroBoundEnded":         one(RetroBoundEnded{Issue: scopeIssue}, issue),
		"PodBackstopDue":          one(PodBackstopDue{Issue: scopeIssue}, issue),
		"WorkerSilent":            one(WorkerSilent{Issue: scopeIssue}, issue),
		"WorkerBackgroundStalled": one(WorkerBackgroundStalled{Issue: scopeIssue}, issue),
		// The end of a task's join writes its task and starts the step waiting for it, in its issue's
		// plan; a declared wait, its news and its timer write the wait of a run of their issue, and the
		// timer queues that run's start: each takes the tree of the issue it names.
		"TaskJoined": one(TaskJoined{Issue: scopeIssue}, issue),
		"WaitNews":   one(WaitNews{Issue: scopeIssue}, issue),
		"WaitDue":    one(WaitDue{Issue: scopeIssue}, issue),
		// A declaration takes its run's issue's tree where the record holds it, and its claim's tree;
		// the zero run names issue "", so the row names the claim.
		"WaitDeclared": one(WaitDeclared{Claim: "claim-1"}, treelock.Scope{Kind: treelock.KindTrees, OptionalIssues: []string{""}, Claims: []string{"claim-1"}}),
		// The facts that span trees, run an admission pass or are the daemon's own: exclusive.
		"ChildAdoption":            one(ChildAdoption{}, exclusive),
		"DispatchConsumerPosition": one(DispatchConsumerPosition{}, exclusive),
		"ControllerTick":           one(ControllerTick{}, exclusive),
		"EntrySweep":               one(EntrySweep{}, exclusive),
		"LingerDeadline":           one(LingerDeadline{}, exclusive),
		"OwedPass":                 one(OwedPass{}, exclusive),
		"ProjectResumed":           one(ProjectResumed{}, exclusive),
		"SignalDeadline":           one(SignalDeadline{}, exclusive),
		"P0BoundChanged":           one(P0BoundChanged{}, exclusive),
		// Its one write is the project's own controller notice of the kill, of no tree.
		"ControllerMemoryGuardKill": one(ControllerMemoryGuardKill{}, treelock.None()),
		"DaemonBooted":              one(DaemonBooted{}, exclusive),
		"CutoverMergerRepair":       one(CutoverMergerRepair{}, exclusive),
		"OwnersAcceptanceRepair":    one(OwnersAcceptanceRepair{}, exclusive),
		"ProjectUpdated":            one(ProjectUpdated{}, exclusive),
		// A rank input of another project's issue: admission observes its rank (open class).
		"ForeignIssue":     one(ForeignIssue{}, treelock.None()),
		"RankDecisionRead": one(RankDecisionRead{}, exclusive),
		"RankExpired":      one(RankExpired{}, exclusive),
		// A base push takes no tree, and may read the open pull requests based on its branch; its
		// handler runs it again exclusive where it finds one.
		"BasePush": one(BasePush{Repo: scopeRepo, Branch: "main"}, treelock.ForBase(scopeRepo, "main")),
	}
}

// factTypes is every type of this package's production files with a namedIssue method, the
// method every Fact has.
func factTypes(t *testing.T) []string {
	t.Helper()
	dir, err := testcheckout.Path(".")
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var names []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		source, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, name, source, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			function, ok := decl.(*ast.FuncDecl)
			if !ok || function.Recv == nil || function.Name.Name != "namedIssue" || len(function.Recv.List) != 1 {
				continue
			}
			receiver := function.Recv.List[0].Type
			if star, ok := receiver.(*ast.StarExpr); ok {
				receiver = star.X
			}
			if ident, ok := receiver.(*ast.Ident); ok {
				names = append(names, ident.Name)
			}
		}
	}
	slices.Sort(names)
	return names
}

// Every fact type takes the scope §2 of the plan gives it (ScopeOf): the walk of the package's
// source finds every type with a namedIssue method, and each must be in wantScopes, whose facts
// ScopeOf must answer as it says. A type added without a row fails here, so its scope is decided
// rather than left to the default. The control is that the walk finds at least 80 types.
func TestEveryFactTypeHasItsScope(t *testing.T) {
	t.Parallel()
	types := factTypes(t)
	if len(types) < 80 {
		t.Fatalf("the walk found %d fact types, want at least 80: it cannot see the package's facts", len(types))
	}
	want := wantScopes()
	for _, name := range types {
		cases, ok := want[name]
		if !ok {
			t.Errorf("fact type %s has no row in wantScopes: decide its scope", name)
			continue
		}
		for _, c := range cases {
			if got := reflect.TypeOf(c.fact).Name(); got != name {
				t.Errorf("the row of %s holds a %s", name, got)
			}
			if got := ScopeOf(c.fact); !reflect.DeepEqual(got, c.want) {
				t.Errorf("ScopeOf(%s %s) = %+v, want %+v", name, c.name, got, c.want)
			}
		}
	}
	for name := range want {
		if !slices.Contains(types, name) {
			t.Errorf("wantScopes holds %s, which the walk did not find as a fact type", name)
		}
	}
}

// A scope override answers its scope for the facts it accepts and leaves every other fact to
// ScopeOf's own rule, and its restore puts the rule back.
func TestAScopeOverrideAnswersOnlyTheFactsItAccepts(t *testing.T) {
	// Not parallel: UseScopeOverride sets the process's one override.
	restore := UseScopeOverride(func(fact Fact) (treelock.Scope, bool) {
		if _, ok := fact.(Push); ok {
			return treelock.Exclusive(), true
		}
		return treelock.Scope{}, false
	})
	if got := ScopeOf(Push{Repo: scopeRepo, Branch: "legion/" + scopeIssue}); !reflect.DeepEqual(got, treelock.Exclusive()) {
		t.Errorf("ScopeOf(Push) under the override = %+v, want exclusive", got)
	}
	if got, want := ScopeOf(DispatchIssue{Key: scopeIssue, Status: "in_progress", HandedOver: true}), typeScope(DispatchIssue{Key: scopeIssue, Status: "in_progress", HandedOver: true}); !reflect.DeepEqual(got, want) || got.Admits != scopeIssue {
		t.Errorf("ScopeOf(DispatchIssue) under the override = %+v, want its own rule", got)
	}
	restore()
	if got := ScopeOf(Push{Repo: scopeRepo, Branch: "legion/" + scopeIssue}); !reflect.DeepEqual(got, typeScope(Push{Repo: scopeRepo, Branch: "legion/" + scopeIssue})) {
		t.Errorf("ScopeOf(Push) after the restore = %+v, want its own rule", got)
	}
}
