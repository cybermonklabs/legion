package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAnOlderBuildsApprovalTodoIsRetiredAtUpgrade(t *testing.T) {
	t.Parallel()
	r := newPersonHandoverRig(t, 3)
	ctx := t.Context()
	// The rig normally clones the current schema. Use a separate empty database
	// so this boot genuinely upgrades from the older migration set.
	r.cfg.PostgresDSN = testdb.Database(t, "approval_upgrade")
	raw, err := pgxpool.New(ctx, r.cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	r.pool = store.NewPool(raw)
	t.Cleanup(r.pool.Close)
	migrateBeforeApprovalRetirement(t, r)

	person := scratchActor{Kind: "user", ID: "smoke"}
	labelled := map[string]any{"labels": []string{"legion"}}
	approved := r.create(asSession, "Beacon calibration", labelled)
	approved = r.setStatus(approved.Key, "backlog")
	review := r.approve(approved.PrimaryArtifactID)
	approvalEvent := r.newestEvent(approved.Key, "artifact.approved", func(e scratchEvent) bool { return e.version() == review.Version })
	if approvalEvent.Actor != person || approvalEvent.Seq <= approved.LastSeq || review.CarriesVersion != nil || review.CreatedAt.IsZero() {
		t.Fatalf("approval on %s = %+v, review %+v; want the person's own approval after the park", approved.Key, approvalEvent, review)
	}

	triage := r.create(asPerson, "Harbor dredging", nil)
	triage = r.addLabel(triage.Key, asPerson, "legion")
	labelEvent := r.newestEvent(triage.Key, "issue.updated", func(e scratchEvent) bool { return e.Seq == triage.LastSeq })
	if triage.Status != "triage" || triage.Parent != nil || labelEvent.Actor != person {
		t.Fatalf("label on %s at %s = %+v; want the person's label on a root still in triage", triage.Key, triage.Status, labelEvent)
	}

	answered := r.create(asSession, "Orchard irrigation", labelled)
	answered = r.setStatus(answered.Key, "backlog")
	for _, root := range []scratchIssue{approved, answered} {
		if root.Parent != nil || root.Status != "backlog" || !slices.Contains(root.Labels, "legion") {
			t.Fatalf("fixture %s = %+v; want a labelled backlog root", root.Key, root)
		}
	}
	var ask scratchAsk
	dispatchCallAs(t, r.baseURL, http.MethodPost, "/api/v1/issues/"+answered.Key+"/asks",
		map[string]any{"question": "Which rows need water first?"}, &ask, asSession)
	dispatchCallAs(t, r.baseURL, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer",
		map[string]any{"text": "Start with the north rows.", "expected_edited_at": nil}, nil, asPerson)
	answerEvent := r.newestEvent(answered.Key, "ask.answered", nil)
	var answer struct {
		ID     string `json:"id"`
		Answer struct {
			At time.Time `json:"at"`
		} `json:"answer"`
	}
	if err := json.Unmarshal(answerEvent.Payload, &answer); err != nil {
		t.Fatalf("decode the answer on %s: %v", answered.Key, err)
	}
	if ask.ID == "" || answer.ID != ask.ID || answer.Answer.At.IsZero() || answerEvent.Actor != person || answerEvent.Seq <= answered.LastSeq {
		t.Fatalf("answer on %s = %+v, payload %s; want the person's answer to %s after the park", answered.Key, answerEvent, answerEvent.Payload, ask.ID)
	}
	kept := record.ParkedDecision{Issue: answered.Key, Ref: "dispatch://" + answered.Key + "/ask/" + ask.ID,
		Decision: record.DecisionAskAnswered, Actor: "user:smoke", At: answer.Answer.At}
	approvalMark := record.EventMark{Seq: approvalEvent.Seq, At: review.CreatedAt}

	var approvalRow, triageRow int64
	records := record.NewStore()
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, root := range []scratchIssue{approved, answered} {
			if _, err := seedIssueAt(ctx, tx, records, record.Issue{
				Key: root.Key, Tree: root.Key, Project: r.cfg.Project, Title: root.Key, Generation: 1,
				Status: "backlog", DispatchStatus: "backlog", Rank: "U", HandedOver: true, LastDispatchSeq: root.LastSeq,
				Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
			}, phase.Done); err != nil {
				return err
			}
		}
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: approved.Key, Step: record.DesignStepSpec,
			ArtifactID: approved.PrimaryArtifactID, LatestVersion: review.Version, ApprovedVersion: &review.Version,
			ApprovedMark: approvalMark, EverOpened: true}); err != nil {
			return err
		}
		if err := records.AddParkedDecision(ctx, tx, kept); err != nil {
			return err
		}
		// Redelivery must not rebuild any of the rows whose survival this boot tests.
		for _, event := range []scratchEvent{approvalEvent, labelEvent, answerEvent} {
			if _, err := records.MarkProcessed(ctx, tx, "dispatch", event.factID()); err != nil {
				return err
			}
		}
		// Use the stored JSON so a stricter enqueue check cannot hide a missing migration.
		const insert = `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('dispatch_status', $1, $2::jsonb, 0, now(), '') returning id`
		if err := tx.QueryRow(ctx, insert, approved.Key, `{"kind":"person-handover","status":"todo","observedStatus":"backlog"}`).Scan(&approvalRow); err != nil {
			return err
		}
		return tx.QueryRow(ctx, insert, triage.Key, `{"kind":"person-handover","status":"todo","observedStatus":"triage"}`).Scan(&triageRow)
	}); err != nil {
		t.Fatalf("seed the parked issues and pending status writes: %v", err)
	}

	var ranTriageRow atomic.Bool
	r.tune = func(o *overrides) {
		// The boot listing can queue a replacement if the migration deletes the triage row.
		o.beforeOutboxStatusWrite = func(row record.OutboxRow) {
			if row.ID == triageRow {
				ranTriageRow.Store(true)
			}
		}
	}
	r.boot()
	// The executor commits the Dispatch write before removing its row. Read Dispatch only once
	// boot or the executor has settled both rows, not while a forbidden write could still land.
	testwait.Eventually(t, "both historical status rows to settle", func() bool {
		var pending bool
		if err := r.pool.QueryRow(ctx, `select exists (select 1 from outbox where id in ($1, $2))`, approvalRow, triageRow).Scan(&pending); err != nil {
			t.Fatalf("read the two historical status rows: %v", err)
		}
		return !pending
	})
	isTodo := func(e scratchEvent) bool { return e.Type == "issue.updated" && e.status() == "todo" }
	triageTodos := slices.DeleteFunc(r.issueEvents(triage.Key), func(e scratchEvent) bool { return !isTodo(e) })
	daemonActor := scratchActor{Kind: "session", ID: dispatch.DaemonSession(triage.Key)}
	if !ranTriageRow.Load() || len(triageTodos) != 1 || triageTodos[0].Actor != daemonActor || triageTodos[0].Seq <= labelEvent.Seq {
		t.Fatalf("triage row %d reached the executor: %t; Dispatch todo events: %+v; want one todo by %s after the person's label",
			triageRow, ranTriageRow.Load(), triageTodos, daemonActor.ID)
	}
	for _, event := range r.issueEvents(approved.Key) {
		if isTodo(event) {
			t.Fatalf("Dispatch recorded a todo for approved backlog root %s during upgrade (actor %+v, sequence %d); want no todo before the person's write",
				approved.Key, event.Actor, event.Seq)
		}
	}
	for _, root := range []scratchIssue{approved, answered} {
		if got := r.issue(root.Key).Status; got != "backlog" {
			t.Fatalf("Dispatch shows %s at %s after upgrade; want backlog", root.Key, got)
		}
	}
	gate := r.gates(approved.Key)[record.DesignStepSpec]
	if gate.ArtifactID != approved.PrimaryArtifactID || gate.ApprovedVersion == nil || *gate.ApprovedVersion != review.Version ||
		gate.ApprovedMark.Seq != approvalMark.Seq || !gate.ApprovedMark.At.Equal(approvalMark.At) || !record.GateOpen(gate) {
		t.Fatalf("the upgraded gate of %s = %+v; want the same open gate with approval of version %d", approved.Key, gate, review.Version)
	}

	// A current approval is read at gate registration. Revise the spec so that the first start
	// itself must tell the architect which version the person approved.
	latest := r.revise(approved.PrimaryArtifactID, "behind a flag", "only for opted-in accounts")
	if latest <= review.Version {
		t.Fatalf("revising the approved spec returned version %d, want a version after %d", latest, review.Version)
	}
	testwait.Eventually(t, "the gate to settle the revised spec without a new approval", func() bool {
		gate := r.gates(approved.Key)[record.DesignStepSpec]
		return gate.LatestVersion == latest && !record.GateOpen(gate) && !record.ToldStanding(gate)
	})

	firstTask := func(root scratchIssue) (storedTask, string) {
		t.Helper()
		r.handovers.hold(root.Key, 2)
		r.admit(root.Key)
		if moved := r.newestEvent(root.Key, "issue.updated", isTodo); moved.Actor != person {
			t.Fatalf("todo for %s = %+v; want the person's own write", root.Key, moved)
		}
		held := r.heldStartTask(root.Key)
		var text string
		if err := r.pool.QueryRow(ctx, `select task from pending_task_deliveries where claim_token = $1 and delivery_id = $2`,
			string(r.architectToken(root.Key)), held.ID).Scan(&text); err != nil {
			t.Fatalf("read the first architect task of %s: %v", root.Key, err)
		}
		return held, text
	}
	held, text := firstTask(approved)
	wantApproval := record.KeptApproval{Step: record.DesignStepSpec, Artifact: approved.PrimaryArtifactID, Approved: review.Version, Latest: latest}
	wantReview := fmt.Sprintf("A person approved version %d of the primary document, and the primary document is now at version %d.", review.Version, latest)
	if held.Kept.KeptApproval != wantApproval || !strings.Contains(text, wantReview) {
		t.Errorf("first architect task of %s keeps %+v and says %q; want approval %+v named in the task", approved.Key, held.Kept.KeptApproval, text, wantApproval)
	}
	held, text = firstTask(answered)
	decisions := held.Kept.Decisions
	if len(decisions) != 1 || decisions[0].Ref != kept.Ref || decisions[0].Issue != kept.Issue || decisions[0].Decision != kept.Decision ||
		decisions[0].Actor != kept.Actor || !decisions[0].At.Equal(kept.At) || !strings.Contains(text, kept.Ref+" (ask-answered by user:smoke)") {
		t.Errorf("first architect task of %s keeps %+v and says %q; want the saved answer at %s named in the task", answered.Key, decisions, text, kept.Ref)
	}
}

func migrateBeforeApprovalRetirement(t *testing.T, r *personHandoverRig) {
	t.Helper()
	st, err := store.Open(t.Context(), r.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the database for the old schema: %v", err)
	}
	defer st.Close()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read daemon migrations: %v", err)
	}
	applyMigrationsByHand(t, st, slices.DeleteFunc(all, func(m migrations.Migration) bool {
		return strings.HasSuffix(m.Name, "_retire_approval_handover.up.sql")
	}))
}
