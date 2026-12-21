package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testenvoy"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestVerificationBranchEntryNoticeAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	const input, sink, check = "wire-parser", "ship-parser", "input-only-check"
	const otherCheckText = "The command prints its version."

	bus := testnats.URL(t)
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: bus})
	testbuild.ProvisionFixtureBuckets(t, bus)
	listener := testenvoy.Start(t, testbuild.EnvoyBinary(t, "./cmd/listener"), bus, testenvoy.Options{})
	proof := newLiveProofWith(t, bus, false, true)
	proof.cfg.EnvoyURL, proof.cfg.EnvoyTokenFile = listener.BaseURL(), listener.TokenFile(t)
	r := newOwnerStepsRig(t, proof, scratch, 1, config.Project{}, func(r *ownerStepsRig) {
		owner, name, _ := strings.Cut(liveRepo, "/")
		r.github.serveRepository(githubtest.GitRepository(t, owner, name, "main"))
	})
	architect := r.worker(claim.RoleArchitect)
	registerBranchEntryNoticeRecipient(t, listener, architect)
	stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}

	plan := r.document("plan.md", textPlan(input, "implementer", "Implement the parser.")+
		fmt.Sprintf("\n:::plan_task{#%s needs=\"dispatch://%s/artifact/plan-md#b-%s\" steps=\"reviewer acceptance:owner\"}\nReview and accept the parser.\n:::\n", sink, r.key, input))
	if status, body := r.registerPlan(plan, 1); status != http.StatusOK {
		t.Fatalf("register plan before creating Verification: %d %s", status, body)
	}
	r.openGate(phase.Implementing)
	r.worker(claim.RoleImplementer)
	awaitBranchEntryOutbox(t, r, "starting the implementer")
	stored := r.storedPlan(r.key, 1)
	if stored == nil || stored.Version.ArtifactID != plan || stored.Version.Version != 1 || len(stored.Tasks) != 2 || !stored.TaskAttestations {
		t.Fatalf("expected the registered two-task plan with task attestations enabled, got %+v", stored)
	}
	branch := "legion/" + r.key + "." + input
	inputTask, _ := stored.TaskOf(input)
	sinkTask, _ := stored.TaskOf(sink)
	merging, _ := stored.MergingTask()
	if inputTask.Branch != branch || inputTask.State != record.TaskRunning || sinkTask.State != record.TaskWaiting ||
		!slices.Equal(sinkTask.Needs, []string{input}) || merging != sink {
		t.Fatalf("expected %s running on %s and only its waiting dependent %s to merge; tasks %+v, merging %q", input, branch, sink, stored.Tasks, merging)
	}
	a, b := stored.Steps[input], stored.Steps[sink]
	if len(a) != 1 || a[0].Role != "implementer" || len(b) != 2 ||
		b[0].Role != "reviewer" || b[1].Role != "acceptance" || b[1].AgentKey != "owner" {
		t.Fatalf("expected implementer on %s and reviewer then acceptance:owner on %s; got %v and %v", input, sink, a, b)
	}
	before := readBranchEntryWorkflow(t, r)
	if before.phase != string(phase.Implementing) || before.openSteps != 1 {
		t.Fatalf("before Verification: phase %q, %d open steps; want implementing with one open step", before.phase, before.openSteps)
	}
	var firstNoticeSequence uint64
	assertStanding := func(label string, want int) {
		t.Helper()
		awaitBranchEntryOutbox(t, r, label)
		notices := branchEntryNotices(t, stream, architect)
		if len(notices) != want {
			t.Fatalf("%s: architect received %d branch-entry notices, want %d: %+v", label, len(notices), want, notices)
		}
		if want == 1 {
			if firstNoticeSequence == 0 {
				firstNoticeSequence = notices[0].sequence
			} else if notices[0].sequence != firstNoticeSequence {
				t.Fatalf("%s replaced the first notice at stream sequence %d with one at %d", label, firstNoticeSequence, notices[0].sequence)
			}
			reason := notices[0].reason
			if !strings.Contains(reason, check) || !strings.Contains(reason, branch) ||
				!strings.Contains(strings.ReplaceAll(reason, branch, ""), input) {
				t.Fatalf("%s: notice %q does not identify check %s, branch %s, and task %s", label, reason, check, branch, input)
			}
		}
		if after := readBranchEntryWorkflow(t, r); after != before {
			t.Fatalf("%s changed the recorded plan, steps or phase:\nbefore: %+v\nafter:  %+v", label, before, after)
		}
		t.Logf("%s: %d branch-entry notice(s); recorded plan, steps and phase unchanged", label, want)
	}

	verification := r.document("verification.md", fmt.Sprintf(`# Verification

:::check{#%s surface="api" branches="%s"}
The parser returns an error for invalid input.
:::

:::check{#version-output surface="api"}
%s
:::
`, check, branch, otherCheckText))
	branchEntryDelivery(t, r, stream, verification, "artifact.created", 1)
	assertStanding("first Verification draft", 0)

	approve := func(version int) *jetstream.RawStreamMsg {
		t.Helper()
		var review scratchReview
		r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, &review)
		if review.State != "approved" || review.Version != version || review.Actor.Kind != "user" {
			t.Fatalf("expected a person's approval of Verification v%d, got %+v", version, review)
		}
		return branchEntryDelivery(t, r, stream, verification, "artifact.approved", version)
	}
	first := approve(1)
	assertStanding("first Verification approval", 1)

	r.restart()
	registerBranchEntryNoticeRecipient(t, listener, architect)
	r.editPlan(verification, map[string]any{"op": "replace", "find": otherCheckText, "with": "The command prints its version and build date."}, 2)
	branchEntryDelivery(t, r, stream, verification, "artifact.version", 2)
	assertStanding("second Verification draft", 1)

	// Check the new approval before replaying anything so a duplicate here can only come from this approval.
	approve(2)
	assertStanding("second Verification approval", 1)

	// Do not send the original NATS message ID: the intake, not the broker, must see the replay.
	replay, err := r.js.Publish(t.Context(), first.Subject, first.Data)
	if err != nil {
		t.Fatalf("redeliver first Verification approval: %v", err)
	}
	if replay.Duplicate || replay.Sequence <= first.Sequence {
		t.Fatalf("the broker did not store a new delivery of the first approval: %+v", replay)
	}
	dispatchHandled(t, r.js, r.cfg.Project, replay.Sequence)
	assertStanding("redelivery of first Verification approval", 1)

	// Queue the daemon's normal approval reader without registering a Verification gate or moving a step.
	seed := record.GateSeed{ArtifactID: verification, Step: record.DesignStepCriteria, Version: 2, Generation: stored.Version.Generation}
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		added, err := record.EnqueueGateSeed(ctx, tx, r.records, r.key, seed, time.Now().UTC())
		if err == nil && !added {
			return errors.New("approval reread was not queued")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("gate-seed:%s:%d:%s:%s:%s:2:%%", r.key, seed.Generation, seed.Step, verification, intake.DispatchArtifactApproved)
	testwait.Eventually(t, "the gate seed to apply its own read of the second approval", func() bool {
		var applied bool
		if err := r.st.Pool().QueryRow(t.Context(), `select exists (select 1 from processed_events where source = 'outbox' and event_id like $1)`, id).Scan(&applied); err != nil {
			t.Fatal(err)
		}
		return applied
	})
	assertStanding("reread of second Verification approval", 1)
}

func registerBranchEntryNoticeRecipient(t *testing.T, listener *testenvoy.Listener, architect *stepClaimant) {
	t.Helper()
	post := func(path string, value any) {
		t.Helper()
		status, body := dispatchAnswerWith(t, listener.BaseURL(), http.MethodPost, path, value, bearing(listener.Token()))
		if status != http.StatusOK {
			t.Fatalf("register architect %s at %s: %d %s", architect.session, path, status, body)
		}
	}
	post("/v1/interests/subscribe", listenerwire.SubscribeRequest{
		SessionID: architect.session, Dir: t.TempDir(), Topics: []string{}, SelfSubscribed: true,
		Capabilities: []string{"prompt_async"}, Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: architect.session},
	})
	post("/v1/roles/set", map[string]string{"session_id": architect.session, "role": string(architect.token)})
	if holder, state, err := notify.New(listener.BaseURL(), listener.Token()).RoleHolder(t.Context(), string(architect.token)); err != nil || holder != architect.session || state != notify.StateLive {
		t.Fatalf("architect role holder = %q (%s), error %v; want live session %q", holder, state, err, architect.session)
	}
}

func branchEntryDelivery(t *testing.T, r *ownerStepsRig, stream jetstream.Stream, artifact, kind string, version int) *jetstream.RawStreamMsg {
	t.Helper()
	var delivered *jetstream.RawStreamMsg
	var event scratchEvent
	testwait.Eventually(t, fmt.Sprintf("Dispatch to publish %s for Verification v%d", kind, version), func() bool {
		msg, err := stream.GetLastMsgForSubject(t.Context(), dispatchSubject(r.key, kind))
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		var envelope listenerwire.Envelope
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(envelope.Payload), &event); err != nil {
			t.Fatal(err)
		}
		var payload struct {
			ArtifactID string `json:"artifact_id"`
			Artifact   struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		switch kind {
		case "artifact.created":
			if payload.Artifact.ID != artifact {
				return false
			}
		case "artifact.version":
			var edit struct {
				Version struct {
					Number int `json:"number"`
				} `json:"version"`
			}
			if err := json.Unmarshal(event.Payload, &edit); err != nil {
				t.Fatal(err)
			}
			if payload.ArtifactID != artifact || edit.Version.Number != version {
				return false
			}
		default:
			if payload.ArtifactID != artifact || event.version() != version || event.Actor.Kind != "user" {
				return false
			}
		}
		delivered = msg
		return true
	})
	dispatchHandled(t, r.js, r.cfg.Project, delivered.Sequence)
	if kind != "artifact.created" {
		applied, err := intake.Applied(t.Context(), r.st.Pool(), "dispatch", []string{event.factID()})
		if err != nil || !applied[event.factID()] {
			t.Fatalf("acknowledged %s without applying it: %v", event.factID(), err)
		}
	}
	return delivered
}

func awaitBranchEntryOutbox(t *testing.T, r *ownerStepsRig, label string) {
	t.Helper()
	// Core points are timed obligations, not work queued by the approval or its reader.
	var pending []string
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool {
		if err := r.st.Pool().QueryRow(t.Context(), `select array_agg(distinct kind order by kind) from outbox
			where issue = $1 and kind <> 'core_point'`, r.key).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		return len(pending) == 0
	}) {
		t.Fatalf("%s: the outbox still has %v for %s", label, pending, r.key)
	}
}

type branchEntryNoticeReceipt struct {
	sequence uint64
	reason   string
}

func branchEntryNotices(t *testing.T, stream jetstream.Stream, architect *stepClaimant) []branchEntryNoticeReceipt {
	t.Helper()
	var notices []branchEntryNoticeReceipt
	for seq := uint64(1); ; {
		msg, err := stream.GetMsg(t.Context(), seq, jetstream.WithGetMsgSubject("notifications.agent."+architect.session))
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return notices
		}
		if err != nil {
			t.Fatal(err)
		}
		seq = msg.Sequence + 1
		var envelope listenerwire.Envelope
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			t.Fatal(err)
		}
		if envelope.Topic != notify.RoleTopicPrefix+string(architect.token) {
			continue
		}
		var notice record.Notice
		if json.Unmarshal([]byte(envelope.Payload), &notice) == nil && notice.Kind == "verification-branch-entry" {
			notices = append(notices, branchEntryNoticeReceipt{sequence: msg.Sequence, reason: notice.Reason})
		}
	}
}

type branchEntryWorkflow struct {
	phase     string
	openSteps int
	rows      string
}

func readBranchEntryWorkflow(t *testing.T, r *ownerStepsRig) branchEntryWorkflow {
	t.Helper()
	var state branchEntryWorkflow
	err := r.st.Pool().QueryRow(t.Context(), `select i.phase,
		(select count(*) from step_starts where issue = i.key and generation = i.generation and run = 'open'),
		jsonb_build_object('issue', jsonb_build_array(i.generation, i.status, i.issue_state, i.held_from, i.hold_reason),
			'plans', (select jsonb_agg(to_jsonb(p) order by p.generation, p.version) from issue_plans p where p.issue = i.key),
			'tasks', (select jsonb_agg(to_jsonb(p) order by p.generation, p.task) from plan_tasks p where p.issue = i.key),
			'plan steps', (select jsonb_agg(to_jsonb(p) order by p.generation, p.task, p.position) from plan_steps p where p.issue = i.key),
			'phases', (select jsonb_agg(jsonb_build_array(p.role, p.step_task, p.step_place, p.entry, p.completed_at) order by to_jsonb(p))
				from phases p where p.issue = i.key),
			'step runs', (select jsonb_agg(jsonb_build_array(s.generation, s.task, s.kind, s.place, s.starts, s.run, s.started_at, s.end_commit)
				order by s.generation, s.task, s.kind, s.place, s.starts) from step_starts s where s.issue = i.key))::text
		from issues i where i.key = $1`, r.key).Scan(&state.phase, &state.openSteps, &state.rows)
	if err != nil {
		t.Fatalf("read recorded plan and step state of %s: %v", r.key, err)
	}
	return state
}
