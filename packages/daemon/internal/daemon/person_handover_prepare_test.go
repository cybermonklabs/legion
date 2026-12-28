package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type eventLogDispatch struct {
	chainDispatch
	logs     map[string][]json.RawMessage
	logErrs  map[string]error
	logReads map[string]int
}

func (d *eventLogDispatch) EventsAfter(_ context.Context, key string, _ int64) ([]json.RawMessage, error) {
	if d.logReads == nil {
		d.logReads = map[string]int{}
	}
	d.logReads[key]++
	if err := d.logErrs[key]; err != nil {
		return nil, err
	}
	return d.logs[key], nil
}

func (d *eventLogDispatch) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	if err := d.logErrs[key]; err != nil {
		return nil, false, err
	}
	return storedEvent(d.logs[key], key, id)
}

func issueLogEvent(key string, seq int, typ, kind string, labels ...string) json.RawMessage {
	quoted := make([]string, len(labels))
	for i, label := range labels {
		quoted[i] = fmt.Sprintf("%q", label)
	}
	return json.RawMessage(fmt.Sprintf(`{"id":%d,"issue_key":%q,"seq":%d,"type":%q,"actor":{"kind":%q,"id":"%s-1"},"notify":true,"payload":{"key":%q,"status":"triage","title":%q,"labels":[%s]}}`,
		seq, key, seq, typ, kind, kind, key, key, strings.Join(quoted, ",")))
}

func labelledBy(key, kind string) []json.RawMessage {
	return []json.RawMessage{issueLogEvent(key, 1, "issue.created", "user"), issueLogEvent(key, 2, "issue.updated", kind, "legion")}
}

func TestPrepareIssueDecidesTheLabelOfAnUnrecordedTriageRootFromItsRowAndReadsNoEventLog(t *testing.T) {
	t.Parallel()
	const key = "LEGION-755"
	triageRoot := intake.DispatchIssue{Key: key, Seq: 2, Type: "issue.updated", Status: "triage", Title: key, Rank: "A", HandedOver: true, ResolvedRepo: "acme/widgets"}
	row := func(status string, labelled bool, statusSeq, labelSeq int64, by string) dispatch.Issue {
		issue := shownUnder(key, status, "", labelled)
		issue.LastSeq, issue.StatusSeq, issue.LegionLabelSeq, issue.LegionLabelBy = max(statusSeq, labelSeq, 1), statusSeq, labelSeq, by
		if labelled {
			issue.Labels = []string{dispatch.LegionLabel}
		}
		return issue
	}
	pool := isolatedOutboxPool(t)
	for _, tc := range []struct {
		name     string
		event    func(issue intake.DispatchIssue) intake.DispatchIssue
		recorded bool
		row      dispatch.Issue
		failing  bool
		reads    int
		want     dispatch.LabelHandover
		fails    string
	}{
		{name: "a person's label with no status move since", event: func(i intake.DispatchIssue) intake.DispatchIssue { return i },
			row: row("triage", true, 1, 2, "user"), reads: 1, want: dispatch.LabelOwed},
		{name: "a person's label and the status from one event", event: func(i intake.DispatchIssue) intake.DispatchIssue { return i },
			row: row("triage", true, 1, 1, "user"), reads: 1, want: dispatch.LabelOwed},
		{name: "a person's label a later status move answered", event: func(i intake.DispatchIssue) intake.DispatchIssue { return i },
			row: row("triage", true, 4, 2, "user"), reads: 1, want: dispatch.LabelAnswered},
		{name: "a label Dispatch now shows off", event: func(i intake.DispatchIssue) intake.DispatchIssue { return i },
			row: row("triage", false, 1, 0, ""), reads: 1, want: dispatch.LabelAnswered},
		{name: "a root Dispatch now shows in todo", event: func(i intake.DispatchIssue) intake.DispatchIssue { return i },
			row: row("todo", true, 3, 2, "user"), reads: 1, want: dispatch.LabelAnswered},
		{name: "a session's label", event: func(i intake.DispatchIssue) intake.DispatchIssue { return i },
			row: row("triage", true, 1, 2, "session"), reads: 1, want: dispatch.LabelNotAPersons},
		{name: "a label whose setter Dispatch does not know", event: func(i intake.DispatchIssue) intake.DispatchIssue { return i },
			row: row("triage", true, 1, 0, dispatch.LegionLabelByUnknown), reads: 1, want: dispatch.LabelUnknown},
		{name: "a person's label whose last status move Dispatch does not know", event: func(i intake.DispatchIssue) intake.DispatchIssue { return i },
			row: row("triage", true, 0, 2, "user"), reads: 1, want: dispatch.LabelUnknown},
		{name: "a history Dispatch could not read whole", event: func(i intake.DispatchIssue) intake.DispatchIssue { return i },
			row: row("triage", true, 0, 0, dispatch.LegionLabelByUnknown), reads: 1, want: dispatch.LabelUnknown},
		{name: "a Dispatch that serves no facts", event: func(i intake.DispatchIssue) intake.DispatchIssue { return i },
			row: row("triage", true, 0, 0, ""), reads: 1, want: dispatch.LabelUnknown},
		{name: "an unlabelled triage root", event: func(i intake.DispatchIssue) intake.DispatchIssue { i.HandedOver = false; return i },
			row: row("triage", true, 1, 2, "user")},
		{name: "a labelled triage child", event: func(i intake.DispatchIssue) intake.DispatchIssue { i.Parent = "LEGION-700"; return i },
			row: row("triage", true, 1, 2, "user")},
		{name: "a labelled todo root", event: func(i intake.DispatchIssue) intake.DispatchIssue { i.Status = "todo"; return i },
			row: row("todo", true, 3, 2, "user"), reads: 1, want: dispatch.LabelAnswered},
		{name: "a recorded root a person moved back to triage", event: func(i intake.DispatchIssue) intake.DispatchIssue { return i }, recorded: true,
			row: row("triage", true, 1, 2, "user")},
		{name: "a failed read of the row", event: func(i intake.DispatchIssue) intake.DispatchIssue { return i },
			row: row("triage", true, 1, 2, "user"), failing: true, reads: 1, fails: "Dispatch is restarting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := pool.Exec(context.Background(), "delete from issues"); err != nil {
				t.Fatalf("clear the recorded issues: %v", err)
			}
			records := record.NewStore()
			if tc.recorded {
				putOutboxIssue(t, pool, records, recordedOn(key, key, "triage"))
			}
			repos := newRepositories("LEGION", ghrepo.Renames{})
			repos.fill(ghrepo.MustParse("acme/widgets"))
			branches := newDefaultBranches(roleTokens{}, repos, "", defaultBranchTTL, time.Now)
			branches.read["acme/widgets"] = defaultBranchRead{repository: ghbranch.Repository{Name: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, at: time.Now()}
			client := &eventLogDispatch{logs: map[string][]json.RawMessage{key: labelledBy(key, "user")}}
			client.issues = map[string]dispatch.Issue{key: tc.row}
			if tc.failing {
				client.failing = key
			}
			w := &workflowRuntime{pool: pool, records: records, dispatch: client, repositories: repos, defaultBranches: branches, log: quietLogger()}

			got, err := w.prepareRepository(context.Background(), tc.event(triageRoot))
			if client.logReads[key] != 0 {
				t.Fatalf("the event log of %s was read %d times, want none: Dispatch's row holds who added the label and when the status last moved", key, client.logReads[key])
			}
			if client.reads[key] != tc.reads {
				t.Fatalf("%s was read %d times, want %d", key, client.reads[key], tc.reads)
			}
			if tc.fails != "" {
				if err == nil || !strings.Contains(err.Error(), tc.fails) || !strings.Contains(err.Error(), key) {
					t.Fatalf("prepareRepository = %#v, %v; want the failed read to fail the preparation, naming %s and %q", got, err, key, tc.fails)
				}
				return
			}
			if err != nil {
				t.Fatalf("prepareRepository: %v", err)
			}
			if got.LabelHandover != tc.want {
				t.Fatalf("LabelHandover = %v, want %v", got.LabelHandover, tc.want)
			}
		})
	}
}

func TestPrepareArtifactReadsTheParkedListingOnlyForAPersonsOwnApproval(t *testing.T) {
	t.Parallel()
	const project, key, other = "LEGION", "LEGION-755", "LEGION-100"
	person := dispatch.Actor{Kind: "user", ID: "sami"}
	approval := intake.DispatchArtifact{Key: key, ArtifactID: "art-1", Kind: intake.DispatchArtifactApproved, Version: 9, Actor: person,
		Mark: record.EventMark{Seq: 9}}
	shown := dispatch.Issue{Key: key, Status: "backlog", Title: key, Rank: "A", HandedOver: true, Labels: []string{dispatch.LegionLabel},
		PrimaryArtifactID: "art-1", LastSeq: 40}
	otherRoot := dispatch.Issue{Key: other, Status: "icebox", Title: other, Rank: "B", HandedOver: true, Labels: []string{dispatch.LegionLabel},
		PrimaryArtifactID: "art-2", LastSeq: 12}
	for _, tc := range []struct {
		name       string
		fact       func(fact intake.DispatchArtifact) intake.DispatchArtifact
		status     string
		unlabelled bool
		failing    bool
		listings   int
		listed     bool
		fails      bool
	}{
		{name: "a person's approval", fact: func(a intake.DispatchArtifact) intake.DispatchArtifact { return a }, listings: 1, listed: true},
		{name: "a person's approval with a reason of their own", fact: func(a intake.DispatchArtifact) intake.DispatchArtifact { a.Reason = "Ship it."; return a },
			listings: 1, listed: true},
		{name: "a session's approval", fact: func(a intake.DispatchArtifact) intake.DispatchArtifact {
			a.Actor = dispatch.Actor{Kind: "session", ID: "architect-1"}
			return a
		}},
		{name: "an App's approval", fact: func(a intake.DispatchArtifact) intake.DispatchArtifact {
			a.Actor = dispatch.Actor{Kind: "github_app", ID: "legion-implement"}
			return a
		}},
		{name: "an approval naming nobody", fact: func(a intake.DispatchArtifact) intake.DispatchArtifact {
			a.Actor = dispatch.Actor{}
			return a
		}},
		{name: "a user with no id", fact: func(a intake.DispatchArtifact) intake.DispatchArtifact {
			a.Actor = dispatch.Actor{Kind: "user"}
			return a
		}},
		{name: "a plan review by the person", fact: func(a intake.DispatchArtifact) intake.DispatchArtifact {
			a.ReviewKind = new("plan_review")
			return a
		}},
		{name: "a person's approval of kind person", fact: func(a intake.DispatchArtifact) intake.DispatchArtifact {
			a.ReviewKind = new("person")
			return a
		}, listings: 1, listed: true},
		{name: "a carried approval, whatever its reason", fact: func(a intake.DispatchArtifact) intake.DispatchArtifact {
			a.CarriesVersion, a.CarryKnown, a.Reason = new(8), true, "Kept from version 8"
			return a
		}},
		{name: "a person's approval in the carry's old words, carries_version null", fact: func(a intake.DispatchArtifact) intake.DispatchArtifact {
			a.CarryKnown, a.Reason = true, "Carried forward from the approval of version 2: the answer to the open ask was the whole change"
			return a
		}, listings: 1, listed: true},
		{name: "a person's changes request", fact: func(a intake.DispatchArtifact) intake.DispatchArtifact {
			a.Kind, a.Reason = intake.DispatchArtifactChangesRequested, "Name the limit."
			return a
		}},
		{name: "a version", fact: func(a intake.DispatchArtifact) intake.DispatchArtifact {
			a.Kind, a.Actor = intake.DispatchArtifactVersion, dispatch.Actor{}
			return a
		}},
		{name: "a failed read of the listing", fact: func(a intake.DispatchArtifact) intake.DispatchArtifact { return a }, failing: true, listings: 1, fails: true},
		{name: "a person's approval of a root Dispatch shows in todo", fact: func(a intake.DispatchArtifact) intake.DispatchArtifact { return a }, status: "todo",
			listings: 1},
		{name: "a person's approval of a parked root with no label", fact: func(a intake.DispatchArtifact) intake.DispatchArtifact { return a }, unlabelled: true,
			listings: 1},
		{name: "a person's approval with sequence 0", fact: func(a intake.DispatchArtifact) intake.DispatchArtifact { a.Mark = record.EventMark{}; return a },
			listings: 1, listed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := shown
			if tc.status != "" {
				view.Status = tc.status
			}
			if tc.unlabelled {
				view.HandedOver, view.Labels = false, nil
			}
			client := &eventLogDispatch{}
			client.issues = map[string]dispatch.Issue{key: view, other: otherRoot}
			if tc.failing {
				client.failing = key
			}
			w := &workflowRuntime{dispatch: client, log: quietLogger()}
			fact := tc.fact(approval)

			got, err := w.prepareArtifact(context.Background(), fact)
			switch {
			case tc.fails && (err == nil || !strings.Contains(err.Error(), key)):
				t.Fatalf("prepareArtifact = %#v, %v; want the failed read to fail the preparation, naming %s", got, err, key)
			case !tc.fails && err != nil:
				t.Fatalf("prepareArtifact: %v", err)
			}
			if client.reads[key] != 0 {
				t.Fatalf("%s was read alone %d times, want none: the listing holds what the decision reads", key, client.reads[key])
			}
			if client.parkedReads[project] != tc.listings {
				t.Fatalf("the parked labelled issues of %s were read %d times, want %d", project, client.parkedReads[project], tc.listings)
			}
			if client.logReads[key] != 0 {
				t.Fatalf("the event log of %s was read %d times, want none: the listing's row holds when the status last moved", key, client.logReads[key])
			}
			if tc.fails {
				return
			}
			if !tc.listed {
				if got.Issue != nil {
					t.Fatalf("Issue = %#v, want no view for a review that queues nothing", *got.Issue)
				}
				if got != fact {
					t.Fatalf("prepareArtifact = %#v, want the fact unchanged, %#v", got, fact)
				}
				return
			}
			if got.Issue == nil || got.Issue.Key != key || got.Issue.Status != view.Status || got.Issue.PrimaryArtifactID != view.PrimaryArtifactID ||
				!got.Issue.HandedOver || got.Issue.Parent != nil {
				t.Fatalf("Issue = %#v, want the listing's row of %s", got.Issue, key)
			}
			got.Issue = nil
			if got != fact {
				t.Fatalf("prepareArtifact = %#v, want the fact as decoded apart from its view, %#v", got, fact)
			}
		})
	}
}

func TestBootReconcileDecidesTheLabelOfAnUnrecordedTriageRootFromItsListedRow(t *testing.T) {
	t.Parallel()
	const unrecorded, recorded, unlabelled, child, answered = "CAPTURE-755", "CAPTURE-589", "CAPTURE-526", "CAPTURE-756", "CAPTURE-757"
	const unknown, incomplete, unknownMove, session = "CAPTURE-758", "CAPTURE-759", "CAPTURE-760", "CAPTURE-763"
	legion := []string{dispatch.LegionLabel}
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	conn := testnats.Connect(t, workflowNATS(t))
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	log := quietLogger()
	consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{
		Project: "CAPTURE", Repositories: []ghrepo.Repository{ghrepo.MustParse("acme/widgets")}, AckWait: time.Second, NakDelay: time.Millisecond, Logger: log,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the boot reconcile's consumers"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the boot reconcile's consumers"),
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	records := record.NewStore()
	back := recordedOn(recorded, recorded, "triage")
	back.Project, back.LastDispatchSeq = "CAPTURE", 5
	putOutboxIssue(t, pool, records, back)
	under := func(key string) *string { return &key }
	client := &eventLogDispatch{logs: map[string][]json.RawMessage{
		unrecorded:  labelledBy(unrecorded, "user"),
		answered:    labelledBy(answered, "user"),
		recorded:    labelledBy(recorded, "user"),
		unlabelled:  labelledBy(unlabelled, "user"),
		child:       labelledBy(child, "user"),
		unknown:     labelledBy(unknown, "user"),
		incomplete:  labelledBy(incomplete, "user"),
		unknownMove: labelledBy(unknownMove, "user"),
		session:     labelledBy(session, "session"),
	}}
	client.listed = []dispatch.IssueSummary{
		{Key: unrecorded, ResolvedRepo: "acme/widgets", Title: unrecorded, Status: "triage", Rank: "A", HandedOver: true, Labels: legion, LastSeq: 2,
			StatusSeq: 1, LegionLabelSeq: 2, LegionLabelBy: "user"},
		{Key: answered, ResolvedRepo: "acme/widgets", Title: answered, Status: "triage", Rank: "E", HandedOver: true, Labels: legion, LastSeq: 4,
			StatusSeq: 4, LegionLabelSeq: 2, LegionLabelBy: "user"},
		{Key: recorded, ResolvedRepo: "acme/widgets", Title: recorded, Status: "triage", Rank: "B", HandedOver: true, Labels: legion, LastSeq: 5,
			StatusSeq: 5, LegionLabelSeq: 2, LegionLabelBy: "user"},
		{Key: unlabelled, ResolvedRepo: "acme/widgets", Title: unlabelled, Status: "triage", Rank: "C", LastSeq: 2, StatusSeq: 1},
		{Key: child, ResolvedRepo: "acme/widgets", Title: child, Status: "triage", Rank: "D", Parent: under(unrecorded), HandedOver: true, Labels: legion, LastSeq: 2,
			StatusSeq: 1, LegionLabelSeq: 2, LegionLabelBy: "user"},
		{Key: unknown, ResolvedRepo: "acme/widgets", Title: unknown, Status: "triage", Rank: "F", HandedOver: true, Labels: legion, LastSeq: 2,
			StatusSeq: 1, LegionLabelBy: dispatch.LegionLabelByUnknown},
		{Key: incomplete, ResolvedRepo: "acme/widgets", Title: incomplete, Status: "triage", Rank: "G", HandedOver: true, Labels: legion, LastSeq: 2,
			LegionLabelBy: dispatch.LegionLabelByUnknown},
		{Key: unknownMove, ResolvedRepo: "acme/widgets", Title: unknownMove, Status: "triage", Rank: "H", HandedOver: true, Labels: legion, LastSeq: 2,
			LegionLabelSeq: 2, LegionLabelBy: "user"},
		{Key: session, ResolvedRepo: "acme/widgets", Title: session, Status: "triage", Rank: "J", HandedOver: true, Labels: legion, LastSeq: 2,
			StatusSeq: 1, LegionLabelSeq: 2, LegionLabelBy: "session"},
	}
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 2, "CAPTURE", log)
	w := &workflowRuntime{
		pool: pool, records: records, admission: admission, engine: engine, handlers: []intake.Handler{engine, admission}, repositories: newRepositories("CAPTURE", ghrepo.Renames{}),
		dispatch: client, dispatchProject: "CAPTURE", bootID: "handover-boot", log: log, consumers: consumers,
	}

	if err := w.reconcile(ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(client.logReads) != 0 {
		t.Fatalf("the boot read the event logs %v, want none: each listed row holds who added its label and when its status last moved", client.logReads)
	}
	if len(client.reads) != 0 {
		t.Fatalf("the boot read %v from Dispatch, want no read of an issue alone: its listing shows every row it prepares", client.reads)
	}
	for key, want := range map[string]int{unrecorded: 1, answered: 0, unlabelled: 0, unknown: 0, incomplete: 0, unknownMove: 0, session: 0} {
		if rows := outboxRowsOf(t, pool, key); rows != want {
			t.Fatalf("%s has %d outbox rows after the boot, want %d: only the person's label no status move answered is handed over, and a label "+
				"whose facts Dispatch does not know queues no todo and no notice", key, rows, want)
		}
	}
}

const labelledRoot, listedTodo = "CAPTURE-755", "CAPTURE-761"

const leftOutLine = "workflow: the listing leaves out of admission an issue whose Dispatch event log cannot be read"

const notRecovered = "workflow: the issues of the repositories to recover were not recovered from Dispatch's listing"

func handoverBoard(t *testing.T) (*workflowRuntime, *syncBuffer) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	consumers := bootClaimConsumers(t, pool)
	logs := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	records := record.NewStore()
	client := &eventLogDispatch{logs: map[string][]json.RawMessage{}, logErrs: map[string]error{}}
	client.listed = []dispatch.IssueSummary{
		{Key: labelledRoot, ResolvedRepo: "acme/widgets", Title: labelledRoot, Status: "triage", Rank: "A", HandedOver: true, Labels: []string{dispatch.LegionLabel},
			LastSeq: 2, StatusSeq: 1, LegionLabelSeq: 2, LegionLabelBy: "user"},
		{Key: listedTodo, ResolvedRepo: "acme/widgets", Title: listedTodo, Status: "todo", Rank: "C", HandedOver: true, LastSeq: 1},
	}
	repos := newRepositories("CAPTURE", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("acme/widgets"))
	branches := newDefaultBranches(roleTokens{}, repos, "", defaultBranchTTL, time.Now)
	branches.read["acme/widgets"] = defaultBranchRead{repository: ghbranch.Repository{Name: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, at: time.Now()}
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 2, "CAPTURE", log)
	return &workflowRuntime{
		pool: pool, records: records, admission: admission, engine: engine, handlers: []intake.Handler{engine, admission},
		repositories: repos, defaultBranches: branches, dispatch: client, dispatchProject: "CAPTURE", bootID: "handover-boot",
		log: log, consumers: consumers,
	}, logs
}

const heldTodo = "CAPTURE-762"

var heldWrite = record.OwnWriteAsker{Issue: heldTodo, ReadingSeq: 7, Status: "todo", Requester: claim.RoleController,
	Operation: "legion:set_status:" + heldTodo + ":unsettled"}

func heldBoard(t *testing.T, heldLog []json.RawMessage, readErr error) (*workflowRuntime, *syncBuffer) {
	t.Helper()
	w, logs := handoverBoard(t)
	client := w.dispatch.(*eventLogDispatch)
	client.listed = append(client.listed, dispatch.IssueSummary{Key: heldTodo, ResolvedRepo: "acme/widgets", Title: heldTodo, Status: "todo",
		Rank: "D", HandedOver: true, LastSeq: 9})
	client.logs[heldTodo] = heldLog
	client.logErrs[heldTodo] = readErr
	recordOwnWriteIn(t, w.pool, heldWrite)
	return w, logs
}

func heldEvent(seq int, typ, payload string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"id":%d,"issue_key":%q,"seq":%d,"type":%q,"actor":{"kind":"user","id":"user-1"},"notify":true,"payload":%s}`,
		seq, heldTodo, seq, typ, payload))
}

var heldComment = heldEvent(8, "comment.created", `{"id":"comment-1","body":"Read the export again."}`)

type heldOutcome int

const (
	heldLeftOut heldOutcome = iota
	heldDecided
	heldFailed
)

type heldLog struct {
	name    string
	log     []json.RawMessage
	readErr error
	outcome heldOutcome
	event   int
	seq     int64
	cause   string
}

var heldLogs = []heldLog{
	{name: "an issue event that does not decode", log: []json.RawMessage{heldComment, heldEvent(9, "issue.updated", "null")},
		event: 2, seq: 9, cause: "decode the issue.updated event 2 of 2 of " + heldTodo},
	{name: "an event that does not decode as a Dispatch event", log: []json.RawMessage{heldComment, json.RawMessage(`[9]`)},
		event: 2, seq: 0, cause: "read event 2 of 2 of " + heldTodo + ": json: cannot unmarshal array"},
	{name: "a page whose seq does not ascend", readErr: &dispatch.EventLogError{Event: 2, Seq: 9,
		Err: errors.New("page issue events for " + heldTodo + ": non-ascending sequence 9 after 9")},
		event: 2, seq: 9, cause: "non-ascending sequence 9 after 9"},
	{name: "500 INTERNAL", readErr: &dispatch.Error{Status: http.StatusInternalServerError, Code: "INTERNAL",
		Message: "the stored payload of an ask event cannot be read"}, cause: "the stored payload of an ask event cannot be read"},
	{name: "a comment whose payload does not decode", log: []json.RawMessage{heldEvent(8, "comment.created", `{"ask_id":7}`)},
		outcome: heldDecided},
	{name: "404 no route", readErr: &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND",
		Message: "no route for GET /api/v1/issues/" + heldTodo + "/events"}, outcome: heldFailed},
	{name: "no answer", readErr: &dispatch.TransientError{Err: errors.New("dial tcp 10.0.0.7:443: connect: connection refused")},
		outcome: heldFailed},
}

func heldApplied(t *testing.T, w *workflowRuntime, logs *syncBuffer, tc heldLog) {
	t.Helper()
	held := []string{ownWriteRowText(heldWrite.ReadingSeq, heldWrite.Status, heldWrite.Requester, "")}
	rows := ownWriteRowsIn(t, w.pool, heldTodo)
	lines := loggedMessages(t, logs.String(), unreadableOwnWriteLog)
	if decided := readIssue(t, w.pool, listedTodo) != nil; decided == (tc.outcome == heldFailed) {
		t.Fatalf("%s is recorded %t after the listing, want %t: the listing decides it unless it failed", listedTodo, decided, !decided)
	}
	if recorded := readIssue(t, w.pool, heldTodo) != nil; recorded != (tc.outcome == heldDecided) {
		t.Fatalf("%s is recorded %t after the listing, want %t", heldTodo, recorded, !recorded)
	}
	if tc.outcome == heldDecided {
		if len(rows) != 0 || len(lines) != 0 {
			t.Fatalf("the rows of %s = %q and the lines %v after the listing, want none: its log settled its write as never landed", heldTodo, rows, lines)
		}
		return
	}
	if !slices.Equal(rows, held) {
		t.Fatalf("the rows of %s after the listing = %q, want %q kept", heldTodo, rows, held)
	}
	if tc.outcome == heldFailed {
		if len(lines) != 0 {
			t.Fatalf("the failed listing logged %v, want no issue left out", lines)
		}
		return
	}
	if len(lines) != 1 {
		t.Fatalf("the listing logged %d lines %q, want one:\n%s", len(lines), unreadableOwnWriteLog, logs.String())
	}
	line := lines[0]
	event, hasEvent := line["event"]
	seq, hasSeq := line["seq"]
	named := hasEvent && hasSeq && event == float64(tc.event) && seq == float64(tc.seq)
	if tc.event == 0 {
		named = !hasEvent && !hasSeq
	}
	if line["level"] != "ERROR" || line["issue"] != heldTodo || !named || !strings.Contains(fmt.Sprint(line["error"]), tc.cause) {
		t.Fatalf("the line leaving %s out = %v, want ERROR naming it, event %d and seq %d (none for event 0), and the error %q", heldTodo, line, tc.event, tc.seq, tc.cause)
	}
}

func TestBootReconcileLeavesOutAnIssueWhoseOwnWriteLogCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, tc := range heldLogs {
		t.Run(tc.name, func(t *testing.T) {
			w, logs := heldBoard(t, tc.log, tc.readErr)
			err := w.reconcile(context.Background())
			switch {
			case tc.outcome == heldFailed && (err == nil || !strings.Contains(err.Error(), heldTodo)):
				t.Fatalf("the boot's listing = %v; want it to fail, naming %s", err, heldTodo)
			case tc.outcome != heldFailed && err != nil:
				t.Fatalf("the boot's listing = %v; want it to go on past %s's event log", err, heldTodo)
			}
			heldApplied(t, w, logs, tc)
		})
	}
}

func TestARepositoryRecoveryLeavesOutAnIssueWhoseOwnWriteLogCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, tc := range heldLogs {
		t.Run(tc.name, func(t *testing.T) {
			w, logs := heldBoard(t, tc.log, tc.readErr)
			w.recovering = map[string]bool{"acme/widgets": true}
			w.recoverRepositories(context.Background())
			warnings := loggedMessages(t, logs.String(), notRecovered)
			kept := w.recovering["acme/widgets"]
			switch {
			case tc.outcome == heldFailed && (len(warnings) != 1 || !strings.Contains(fmt.Sprint(warnings[0]["error"]), heldTodo) || !kept):
				t.Fatalf("the pass logged %v and kept acme/widgets to recover %t; want one warning naming %s, and the repository kept for the next pass",
					warnings, kept, heldTodo)
			case tc.outcome != heldFailed && (len(warnings) != 0 || kept):
				t.Fatalf("the pass logged %v and kept acme/widgets to recover %t; want no warning past %s's event log, and the repository recovered",
					warnings, kept, heldTodo)
			}
			heldApplied(t, w, logs, tc)
		})
	}
}
