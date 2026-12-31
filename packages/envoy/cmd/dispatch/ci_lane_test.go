package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

type laneRig struct {
	*backfillRig
	beforePublish func()
}

func newLaneRig(t *testing.T) *laneRig {
	t.Helper()
	r := &laneRig{backfillRig: newBackfillRig(t, time.Now().UTC())}
	r.exec(`delete from ci_lane_controls`)
	r.startIntake()
	return r
}

func (r *laneRig) lane(stdin string, args ...string) (int, string, string) {
	r.t.Helper()
	var out, errOut bytes.Buffer
	code := runCILane(r.t.Context(), args, envGetter(r.env), strings.NewReader(stdin), &out, &errOut, r.beforePublish)
	return code, out.String(), errOut.String()
}

type laneRow struct {
	generation int64
	op, id     string
	digest     string
}

func (r *laneRig) controls() []laneRow {
	r.t.Helper()
	rows, err := r.db.Pool.Query(context.Background(), `select generation, op, id, digest from ci_lane_controls order by generation`)
	if err != nil {
		r.t.Fatalf("read ci_lane_controls: %v", err)
	}
	defer rows.Close()
	var got []laneRow
	for rows.Next() {
		var row laneRow
		if err := rows.Scan(&row.generation, &row.op, &row.id, &row.digest); err != nil {
			r.t.Fatalf("read ci_lane_controls: %v", err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read ci_lane_controls: %v", err)
	}
	return got
}

func (r *laneRig) published() uint64 {
	r.t.Helper()
	subject := contracts.CILaneControlSubject()
	info, err := r.js.StreamInfo(testnatsstream.NotificationsStream, &nats.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		r.t.Fatalf("read %s's subjects: %v", testnatsstream.NotificationsStream, err)
	}
	return info.State.Subjects[subject]
}

func (r *laneRig) evidenceFile(evidence contracts.LaneEvidence) string {
	r.t.Helper()
	data, err := json.Marshal(evidence)
	if err != nil {
		r.t.Fatal(err)
	}
	path := filepath.Join(r.t.TempDir(), "evidence.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		r.t.Fatal(err)
	}
	return path
}

func laneEvidence() contracts.LaneEvidence {
	return contracts.LaneEvidence{
		ObservedAt: time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC),
		Receivers: []contracts.LaneReceiver{{
			Name: "github-webhooks", Platform: "gke",
			Endpoints: []string{"listener-0", "listener-1"},
			Replicas:  []contracts.LaneReplica{{ID: "listener-0", Copies: true}, {ID: "listener-1", Copies: true}},
		}},
	}
}

func laneActivation(generation int64, id string, evidence contracts.LaneEvidence) contracts.CILaneControl {
	return contracts.CILaneControl{Op: contracts.LaneActivate, Generation: generation, ID: id, Evidence: &evidence}
}

func laneSuspension(generation int64, id string) contracts.CILaneControl {
	return contracts.CILaneControl{Op: contracts.LaneSuspend, Generation: generation, ID: id}
}

func laneDigest(t *testing.T, c contracts.CILaneControl) string {
	t.Helper()
	d, err := c.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func (r *laneRig) wantRows(what string, want ...contracts.CILaneControl) {
	r.t.Helper()
	got := r.controls()
	wanted := make([]laneRow, len(want))
	for i, c := range want {
		wanted[i] = laneRow{generation: c.Generation, op: c.Op, id: c.ID, digest: laneDigest(r.t, c)}
	}
	if fmt.Sprint(got) != fmt.Sprint(wanted) {
		r.t.Errorf("%s: ci_lane_controls holds %v, want %v", what, got, wanted)
	}
}

func (r *laneRig) wantPublished(what string, n uint64) {
	r.t.Helper()
	if got := r.published(); got != n {
		r.t.Errorf("%s: the stream holds %d lane control messages, want %d", what, got, n)
	}
}

func (r *laneRig) wantState(what, want string) string {
	r.t.Helper()
	code, out, errOut := r.lane("", "status")
	if code != 0 {
		r.t.Fatalf("%s: ci-lane status exited %d:\n%s%s", what, code, out, errOut)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if last := lines[len(lines)-1]; last != "ci-lane: "+want {
		r.t.Errorf("%s: ci-lane status ends %q, want %q:\n%s", what, last, "ci-lane: "+want, out)
	}
	return out
}

// An activation of generation 1 with a valid evidence record is published once, applied by the
// intake and read back: one row whose digest is the request's, and status reads the lane active.
// The same command again finds its row and publishes nothing; an activation of generation 2 while
// active is refused before it is published.
// Mutants: the command stubbed to succeed (no row; fails); the check that skips the op order (the
// activation of generation 2 is published; fails).
func TestCILaneActivationAppliesOnceAndARepeatPublishesNothing(t *testing.T) {
	rig := newLaneRig(t)
	evidence := rig.evidenceFile(laneEvidence())
	first := laneActivation(1, "act-1", laneEvidence())
	want := laneDigest(t, first)

	code, out, errOut := rig.lane("", "activate", "--generation", "1", "--id", "act-1", "--evidence", evidence)
	if code != 0 {
		t.Fatalf("activate generation 1 exited %d:\n%s%s", code, out, errOut)
	}
	for _, part := range []string{"activate", "generation 1", "act-1", want, "applied"} {
		if !strings.Contains(out, part) {
			t.Errorf("activate's line does not name %q:\n%s", part, out)
		}
	}
	rig.wantRows("after activate generation 1", first)
	rig.wantPublished("after activate generation 1", 1)
	status := rig.wantState("after activate generation 1", "active since generation 1")
	if !strings.Contains(status, "act-1") || !strings.Contains(status, want) {
		t.Errorf("status does not print generation 1's row with its id and digest:\n%s", status)
	}

	code, out, errOut = rig.lane("", "activate", "--generation", "1", "--id", "act-1", "--evidence", evidence)
	if code != 0 {
		t.Fatalf("the same activation again exited %d:\n%s%s", code, out, errOut)
	}
	rig.wantRows("after the same activation again", first)
	rig.wantPublished("after the same activation again", 1)

	code, out, errOut = rig.lane("", "activate", "--generation", "2", "--id", "act-2", "--evidence", evidence)
	if code != 2 {
		t.Errorf("activate generation 2 while active exited %d, want 2:\n%s%s", code, out, errOut)
	}
	rig.wantRows("after activate generation 2 while active", first)
	rig.wantPublished("after activate generation 2 while active", 1)
}

// Status reads the lane not active before any control; a suspension of generation 2 after the
// activation applies and status reads it suspended; an activation of generation 3, its evidence on
// standard input, applies and status reads it active again, every row newest first.
// Mutant: the command stubbed to succeed (status reads no state; fails).
func TestCILaneSuspensionThenActivationEachApply(t *testing.T) {
	rig := newLaneRig(t)
	var out, errOut bytes.Buffer
	if code := runSubcommand(t.Context(), []string{"ci-lane", "status"}, envGetter(rig.env), &out, &errOut); code != 0 ||
		strings.TrimSpace(out.String()) != "ci-lane: not active" {
		t.Errorf("envoy-dispatch ci-lane status before any control exited %d and printed %q (%s), want 0 and %q",
			code, out.String(), errOut.String(), "ci-lane: not active")
	}

	evidence := rig.evidenceFile(laneEvidence())
	if code, out, errOut := rig.lane("", "activate", "--generation", "1", "--id", "act-1", "--evidence", evidence); code != 0 {
		t.Fatalf("activate generation 1 exited %d:\n%s%s", code, out, errOut)
	}
	if code, out, errOut := rig.lane("", "suspend", "--generation", "2", "--id", "susp-2"); code != 0 {
		t.Fatalf("suspend generation 2 exited %d:\n%s%s", code, out, errOut)
	}
	rig.wantState("after suspend generation 2", "suspended at generation 2")

	stdin, err := json.Marshal(laneEvidence())
	if err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := rig.lane(string(stdin), "activate", "--generation", "3", "--id", "act-3", "--evidence", "-"); code != 0 {
		t.Fatalf("activate generation 3 from standard input exited %d:\n%s%s", code, out, errOut)
	}
	status := rig.wantState("after activate generation 3", "active since generation 3")
	rig.wantRows("after activate generation 3", laneActivation(1, "act-1", laneEvidence()), laneSuspension(2, "susp-2"), laneActivation(3, "act-3", laneEvidence()))
	rig.wantPublished("after activate generation 3", 3)
	third, second, first := strings.Index(status, "act-3"), strings.Index(status, "susp-2"), strings.Index(status, "act-1")
	if third < 0 || second < third || first < second {
		t.Errorf("status does not print the rows newest first:\n%s", status)
	}
}

// An evidence record the contract refuses (contracts.CILaneControl.Validate) is refused before
// anything is published: a terminating replica, a replica that does not copy, an endpoint that
// names no replica, a receiver with no replicas.
// Mutant: the command stubbed to succeed (exit 0; fails).
func TestCILaneRefusesEvidenceOfTheWrongShape(t *testing.T) {
	rig := newLaneRig(t)
	for _, tc := range []struct {
		name   string
		change func(*contracts.LaneEvidence)
	}{
		{"a terminating replica", func(e *contracts.LaneEvidence) { e.Receivers[0].Replicas[1].Terminating = true }},
		{"a replica that does not copy", func(e *contracts.LaneEvidence) { e.Receivers[0].Replicas[0].Copies = false }},
		{"an endpoint that names no replica", func(e *contracts.LaneEvidence) {
			e.Receivers[0].Endpoints = append(e.Receivers[0].Endpoints, "listener-9")
		}},
		{"a receiver with no replicas", func(e *contracts.LaneEvidence) { e.Receivers[0].Replicas = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evidence := laneEvidence()
			tc.change(&evidence)
			code, out, errOut := rig.lane("", "activate", "--generation", "1", "--id", "act-1", "--evidence", rig.evidenceFile(evidence))
			if code != 2 {
				t.Errorf("activate with %s exited %d, want 2:\n%s%s", tc.name, code, out, errOut)
			}
			rig.wantPublished("after activate with "+tc.name, 0)
			rig.wantRows("after activate with " + tc.name)
		})
	}
}

// A control whose generation the lane does not take next is refused before it is published: a
// suspension while nothing is active, generation 1 again under another id, a skipped generation
// (5), and a suspension under the id of the applied activation.
// Mutants: the command stubbed to succeed (each exits 0; fails); the retry that accepts a different
// digest at the same generation (generation 1 again under another id exits 0; fails).
func TestCILaneRefusesAStaleOrSkippedGeneration(t *testing.T) {
	rig := newLaneRig(t)
	if code, out, errOut := rig.lane("", "suspend", "--generation", "1", "--id", "susp-1"); code != 2 {
		t.Errorf("suspend generation 1 while nothing is active exited %d, want 2:\n%s%s", code, out, errOut)
	}
	rig.wantPublished("after suspend while nothing is active", 0)

	evidence := rig.evidenceFile(laneEvidence())
	if code, out, errOut := rig.lane("", "activate", "--generation", "1", "--id", "act-1", "--evidence", evidence); code != 0 {
		t.Fatalf("activate generation 1 exited %d:\n%s%s", code, out, errOut)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"generation 1 again under another id", []string{"activate", "--generation", "1", "--id", "act-1-again", "--evidence", evidence}},
		{"a skipped generation", []string{"suspend", "--generation", "5", "--id", "susp-5"}},
		{"the id of the applied activation", []string{"suspend", "--generation", "2", "--id", "act-1"}},
	} {
		code, out, errOut := rig.lane("", tc.args...)
		if code != 2 {
			t.Errorf("%s exited %d, want 2:\n%s%s", tc.name, code, out, errOut)
		}
		rig.wantPublished("after "+tc.name, 1)
	}
	rig.wantRows("after the refused controls", laneActivation(1, "act-1", laneEvidence()))
}

// A competing control of the same generation, applied by the intake between the command's check
// and its publish, leaves the command's own control parked as poison: the read-back finds the
// parked copy and the command exits 3 with its reason and error text.
// Mutants: the command stubbed to succeed (exit 0; fails); the read-back that succeeds once the CI
// cursor passes the message (exit 0; fails); the read-back that accepts another digest at the
// generation (exit 0; fails).
func TestCILaneReadBackReportsTheIntakesParkedControl(t *testing.T) {
	rig := newLaneRig(t)
	evidence := rig.evidenceFile(laneEvidence())
	if code, out, errOut := rig.lane("", "activate", "--generation", "1", "--id", "act-1", "--evidence", evidence); code != 0 {
		t.Fatalf("activate generation 1 exited %d:\n%s%s", code, out, errOut)
	}
	competing := laneSuspension(2, "susp-other")
	rig.beforePublish = func() {
		envelope, err := contracts.GithubLaneControlEnvelope(competing)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rig.js.Publish(contracts.CILaneControlSubject(), data, nats.MsgId(competing.MessageID())); err != nil {
			t.Fatalf("publish the competing control: %v", err)
		}
		testwait.Until(t, "the intake to apply the competing control", func() (int, bool) {
			rows := rig.controls()
			return len(rows), len(rows) == 2
		})
	}

	code, out, errOut := rig.lane("", "suspend", "--generation", "2", "--id", "susp-mine")
	if code != 3 {
		t.Errorf("suspend generation 2 after a competing control applied exited %d, want 3:\n%s%s", code, out, errOut)
	}
	for _, part := range []string{"poison", "generation 2 holds another request"} {
		if !strings.Contains(errOut, part) {
			t.Errorf("the refusal does not name the parked reason and error %q:\n%s", part, errOut)
		}
	}
	rig.wantRows("after the competing control", laneActivation(1, "act-1", laneEvidence()), competing)
	rig.wantPublished("after the competing control and the command's own", 3)
}

// ci-lane reads its NATS credential through Dispatch's settings table: an empty seed file gets the
// table's refusal, which names no path, a blank seed, seed file or token file setting is set but
// empty, and nothing is published.
// Mutants: the connection reads the environment's credential (the refusal names the file's path;
// fails); a blank setting read as unset (the activation connects and applies; fails).
func TestCILaneReadsTheCredentialThroughTheSettingsTable(t *testing.T) {
	empty := writeFile(t, "empty.seed", "")
	for name, row := range map[string]struct{ variable, value, want string }{
		"an empty seed file":                        {"NATS_NKEY_SEED_FILE", empty, "NATS_NKEY_SEED_FILE names a file that is empty, and NATS_NKEY_SEED is not read in its place"},
		"a blank seed file setting":                 {"NATS_NKEY_SEED_FILE", "   ", "NATS_NKEY_SEED_FILE is set but empty"},
		"a blank seed":                              {"NATS_NKEY_SEED", "", "NATS_NKEY_SEED is set but empty"},
		"a token file setting of white space alone": {"NATS_SERVICE_TOKEN_FILE", "   ", "NATS_SERVICE_TOKEN_FILE is set but empty"},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newLaneRig(t)
			rig.env[row.variable] = row.value
			code, out, errOut := rig.lane("", "activate", "--generation", "1", "--id", "act-1", "--evidence", rig.evidenceFile(laneEvidence()))
			if code == 0 || !strings.Contains(errOut, row.want) {
				t.Fatalf("activate with %s exited %d, want non-zero and %q:\n%s%s", name, code, row.want, out, errOut)
			}
			if strings.Contains(out+errOut, empty) {
				t.Errorf("ci-lane wrote the seed file's path %q:\n%s%s", empty, out, errOut)
			}
			rig.wantPublished("after the refused activation", 0)
		})
	}
}
