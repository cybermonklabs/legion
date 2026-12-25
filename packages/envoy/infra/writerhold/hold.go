package writerhold

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/infra/writerhold/internal/dialobserve"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/natsgrant"
)

// Operator is a hold command's reach of the hub: its declared servers through the Hub's Host, the
// operator's NATS connection and the probe's, and the Kubernetes client its reads of the daemon
// stores' addresses take.
type Operator struct {
	// Hub reaches the declared servers through its Host: KubeHub in a real run. hub-restore's disk
	// reads also need that Host to be a DiskHost with disks (Operator.disks).
	Hub Hub
	// Kube is the operator's Kubernetes client, which reads the daemon Deployments and ConfigMap
	// RetiredStoresConfigMap (daemonDeployments) for the census and hub-restore's abort: a real
	// run's is the client its KubeHub reads the hub with. With none, those reads fail, and a census
	// or an abort that needs them is UNKNOWN.
	Kube kubernetes.Interface
	// Connect dials the hub as the operator, on a connection made with
	// nats.CustomInboxPrefix(natsgrant.OperatorInbox). The auth service decides it under the hold
	// row's phase at that moment, so a command that moves the row connects again.
	Connect func(ctx context.Context) (*nats.Conn, error)
	// ProbeToken reads the probe's credential file: the raw platform token a probe dial presents,
	// read again at each dial.
	ProbeToken func() (string, error)
	// probeDial is a test's dial of the probe in place of the real one (dialProbe). It is
	// unexported, so no caller outside writerhold reads a refusal of the probe without Probe's check.
	probeDial func(ctx context.Context, url, token string) error
	// URLs are the hub's client URLs, which the probe dials as the hub.
	URLs []string
	// Wait waits d, ending early with ctx's error; a sleep when nil.
	Wait func(ctx context.Context, d time.Duration) error
	// RestartLimit is each pod's restart limit, PodRestartLimit when zero.
	RestartLimit time.Duration
	// probe is this hold's admitted-probe record, read from its signed journal (useProbeRecord):
	// what Probe counts a refusal against. Nil until a command reads one.
	probe *ProbeCredential
	// probeKeys are the recorded issuer's published keys, read at the first dial whose token is
	// not the admitted one, and kept for the command's other dials.
	probeKeys probeKeys
	// observer is available only through a host's internal harness capability.
	observer *dialobserve.Observer
	// waits are production's when zero: a test of a hub that never answers sets a shorter one.
	waits holdWaits
}

// holdWaits are the hold's waits for an answer a broken hub never gives.
type holdWaits struct {
	// barrier bounds each wait of the meta barrier, barrierWithin when zero.
	barrier time.Duration
	// replies is the window in which every reply to one STREAM.INFO is read (streamInfoReplies),
	// streams.RequestWait when zero.
	replies time.Duration
}

// orProduction is w with production's wait in place of each zero one.
func (w holdWaits) orProduction() holdWaits {
	return holdWaits{barrier: cmp.Or(w.barrier, barrierWithin), replies: cmp.Or(w.replies, streams.RequestWait)}
}

func (op *Operator) wait(ctx context.Context, d time.Duration) error {
	if op.Wait != nil {
		return op.Wait(ctx, d)
	}
	return pause(ctx, d)
}

// pause waits d, ending early with ctx's error.
func pause(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// expectedAbsent are the protected streams a workflow's preflight records as expected absence when
// the server answers `stream not found`: the selection bucket for the cutover's first create-bucket
// and for selection-recovery, and every protected stream for streams-update, which creates each
// one absent. A buckets workflow's target is the buckets command's, which it passes itself.
func expectedAbsent(w holdrecord.Workflow, extra []string) []string {
	out := append([]string{}, extra...)
	switch w {
	case holdrecord.WorkflowCutover, holdrecord.WorkflowSelectionRecovery:
		out = append(out, kvStreamPrefix+bus.SessionConsumersBucket)
	case holdrecord.WorkflowStreamsUpdate:
		out = append(out, streamset.HoldStreams()...)
	}
	return out
}

// MissingAccepted are the streams whose `missing` entry in STREAM.LIST the writer census of a hold
// of workflow w accepts (TakeCensus), each only while STREAM.INFO answers it absent: the
// selection-recovery workflow's selection bucket, which a `create-bucket --after-loss` that died
// during its snapshot restore leaves as a stream assignment the server keeps for explicit cleanup
// (nats-server jetstream_cluster.go:9277-9278), and which that command's rerun deletes under the
// hold. Every other workflow accepts none.
func MissingAccepted(w holdrecord.Workflow) []string {
	if w == holdrecord.WorkflowSelectionRecovery {
		return []string{kvStreamPrefix + bus.SessionConsumersBucket}
	}
	return nil
}

// startHold moves a released row to prepare under a new hold id and inserts the hold's journal
// (its done record) for workflow, with the limit ledger of the hold before it
// (holdrecord.PreviousLimits) and the step-1 map: for hub-restore, each claim's disk id and
// volume, read before the row turns held, so every later comparison with a target's step-1 disk
// reads this record and never a fresh read, and for a recovery what checkSessionBuilds found. A
// claim it cannot read is UNKNOWN, with the row still released, and so is a ledger the broker does
// not answer. A second hold is refused: a prepare is accepted only from released. The id comes back
// with the error of a move whose answer was lost too, since the broker can have made that move.
//
// checkSessionBuilds runs before the move, so its refusal takes no hold id and needs no abort.
func startHold(ctx context.Context, records *holdrecord.Client, op *Operator, w holdrecord.Workflow, reason string, report io.Writer) (string, error) {
	row, err := releasedRow(ctx, records)
	if err != nil {
		return "", err
	}
	limits, err := records.PreviousLimits(ctx, row)
	if err != nil {
		return "", unknownf(StepPreflight, err, "the limits the hold before this one recorded")
	}
	step1 := map[string]string{}
	if w == holdrecord.WorkflowHubRestore {
		if step1, err = readStep1(ctx, op); err != nil {
			return "", err
		}
	}
	sessions, err := checkSessionBuilds(ctx, op, w, report)
	if err != nil {
		return "", err
	}
	maps.Copy(step1, sessions)
	id, err := prepareRow(ctx, records, op, row.Gen, reason, report)
	if err != nil {
		return id, err
	}
	writing, cancel := uninterrupted(ctx, recordWithin)
	defer cancel()
	if err := records.StartJournal(writing, id, w, step1, limits); err != nil {
		return id, fmt.Errorf("hold %s is prepared, and its journal was not written (hold abort --hold %s releases it): %w", id, id, err)
	}
	return id, nil
}

// retirementWindowWait is how long a hold's start asks again while the broker's retirement window
// holds it off. The window does so for at most 13 minutes: its 2-minute life, and the 11 that its
// writer's user can outlive it.
const retirementWindowWait = 30 * time.Minute

// prepareRow moves the released row at gen to prepare under a new hold id, which it returns. A move
// that the retirement window holds off is sent again after each wait the broker names, for
// retirementWindowWait; the broker stores nothing of such a move, so its error comes with no id.
func prepareRow(ctx context.Context, records *holdrecord.Client, op *Operator, gen uint64, reason string, report io.Writer) (string, error) {
	id := newHoldID()
	for waited := time.Duration(0); ; {
		writing, cancel := uninterrupted(ctx, recordWithin)
		_, err := records.MoveRow(writing, gen, natsgrant.OperatorPhasePrepare, id, reason)
		cancel()
		var refused *holdrecord.RouteError
		if !errors.As(err, &refused) || refused.Code != holdrecord.CodeRetirementWindow || refused.RetryAfter <= 0 {
			return id, err
		}
		if waited >= retirementWindowWait {
			return "", refusef(StepPreflight, "the broker's retirement window still holds the hold off after %s, so none is prepared%s", waited, brokerSays(err))
		}
		fmt.Fprintf(report, "the broker's retirement window holds the hold off, asking again in %s%s\n", refused.RetryAfter, brokerSays(err))
		if err := op.wait(ctx, refused.RetryAfter); err != nil {
			return "", err
		}
		waited += refused.RetryAfter
	}
}

// releasedRow reads the hold row and refuses it unless it is released: a second hold is refused,
// since a hold is prepared only from released. startHold checks it before its move.
func releasedRow(ctx context.Context, records *holdrecord.Client) (holdrecord.Row, error) {
	row, err := records.Row(ctx)
	if err != nil {
		return row, err
	}
	if row.Phase != natsgrant.OperatorPhaseReleased {
		return row, refusef(StepPreflight, "the hold row is %s under hold %s (gen %d): a second hold is refused, since a hold is prepared only from released", row.Phase, row.HoldID, row.Gen)
	}
	return row, nil
}

// readStep1 reads every claim's disk for the step-1 map: step1_disk_id.<claim> and
// step1_volume.<claim>.
func readStep1(ctx context.Context, op *Operator) (map[string]string, error) {
	_, claims, err := readDisks(ctx, op)
	if err != nil {
		return nil, err
	}
	step1 := map[string]string{}
	for _, b := range claims {
		step1["step1_disk_id."+b.Claim] = b.DiskID
		step1["step1_volume."+b.Claim] = b.Volume
	}
	return step1, nil
}

// prepare is `hold prepare` (startHold): the row read, and refused unless released, then moved from
// released to prepare with a new hold id and the hold's journal inserted for its workflow. Clients
// are still admitted. It prints the hold id alone on stdout, so a runbook's `id=$(envoy-infra hold
// prepare …)` takes it, and the start's report on stderr.
func prepare(ctx context.Context, records *holdrecord.Client, op *Operator, o options, stdout, stderr io.Writer) error {
	id, err := startHold(ctx, records, op, holdrecord.Workflow(o.workflow), o.reason, stderr)
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, id)
	return nil
}

// recordWithin bounds one journal entry or row move that an interrupt does not end: its reads and its
// write, each up to the client's 30 seconds, and one try more.
const recordWithin = 2 * time.Minute

// uninterrupted is ctx past its cancellation, for within. A write to the broker that an interrupt
// cuts short can still have landed, and a command's intent with no stop after it refuses the abort
// that ends its hold.
func uninterrupted(ctx context.Context, within time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), within)
}

// appendStop writes command's stop entry in hold holdID, cause its reason, whether or not ctx has
// ended, and returns cause, joined with the write's own error when the stop was not written.
func appendStop(ctx context.Context, records *holdrecord.Client, holdID, command string, cause error) error {
	ctx, cancel := uninterrupted(ctx, recordWithin)
	defer cancel()
	if err := records.AppendStop(ctx, holdID, command, cause.Error()); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

// latestIs reports whether command's latest entry in d is in state (holdrecord's Done.Latest).
func latestIs(d holdrecord.Done, command, state string) bool {
	e, ok := d.Latest(command)
	return ok && e.State == state
}

// holdEnded reports whether the hold has ended: a done `hold release` or `hold abort`
// (holdrecord's EndIsFinal), after which the table admits no command in it.
func holdEnded(d holdrecord.Done) bool {
	_, released := d.Latest(holdrecord.CommandRelease, holdrecord.StateDone)
	_, aborted := d.Latest(holdrecord.CommandAbort, holdrecord.StateDone)
	return released || aborted
}

// hasJournal reports whether hold holdID has a journal: false when the broker lists no record of
// the journal's kind (holdrecord.JournalKind) for it, which startHold leaves when its journal
// insert after the row's move did not land. A journal the broker has seen and that is gone outside
// its routes reads below its floor, holdrecord.ErrUnknown, never as none.
func hasJournal(ctx context.Context, records *holdrecord.Client, holdID string) (bool, error) {
	found, err := records.Records(ctx, holdID, holdrecord.JournalKind)
	if err != nil {
		return false, err
	}
	return len(found) > 0, nil
}

// readDisks is every claim's disk id now, by target (claim name), with the claims' bindings, on a
// hub whose Host has persistent disks (Operator.disks), UNKNOWN on any other. It reads the claims
// through the render's precondition, whose refusal it answers as a renderFinding: a finding in the
// render, never a disk's change.
func readDisks(ctx context.Context, op *Operator) (map[string]string, map[string]ClaimBinding, error) {
	if _, err := op.disks(); err != nil {
		return nil, nil, err
	}
	r, err := Precondition(ctx, op.Hub.Host)
	var refused *Refusal
	if errors.As(err, &refused) {
		return nil, nil, &renderFinding{refusal: refused}
	}
	if err != nil {
		return nil, nil, err
	}
	claims, err := ReadClaims(ctx, op.Hub.Host, r)
	if err != nil {
		return nil, nil, err
	}
	read := map[string]string{}
	byClaim := map[string]ClaimBinding{}
	for _, b := range claims {
		read[b.Claim] = b.DiskID
		byClaim[b.Claim] = b
	}
	return read, byClaim, nil
}

// disks is the persistent disks behind the hub's claims: its Host's, when that Host is a DiskHost
// with disks (KubeHub, with ComputeDisks in a real run). hub-restore records, compares and looks up
// each claim's disk by its id, so on a Host with none every such reading is UNKNOWN, before the
// command that needs it writes an entry or moves the row: no empty reading of the disks compares
// equal to another.
func (op *Operator) disks() (Disks, error) {
	if disks, ok := persistentDisks(op.Hub.Host); ok {
		return disks, nil
	}
	return nil, unknownf(StepPreflight, nil, "the hub's host has no persistent disks: hub-restore records and compares each claim's disk id, which this host cannot read")
}

// renderFinding is the render precondition's refusal met while reading the disks (readDisks): it
// reads as the refusal itself, and disksAfterMove names it as a render finding, not a disk change.
type renderFinding struct{ refusal *Refusal }

func (f *renderFinding) Error() string { return f.refusal.Error() }

func (f *renderFinding) Unwrap() error { return f.refusal }

// sameDisks refuses, in step, a target whose disk id read differs from want, and is UNKNOWN when
// the two do not name the same targets.
func sameDisks(step, what string, want, read map[string]string) error {
	if len(want) != len(read) {
		return unknownf(step, nil, "the targets read (%s) are not the journal's (%s)", strings.Join(sortedKeys(read), ", "), strings.Join(sortedKeys(want), ", "))
	}
	var moved []string
	for _, t := range sortedKeys(want) {
		got, found := read[t]
		if !found {
			return unknownf(step, nil, "target %s is in the journal and was not read", t)
		}
		if got != want[t] {
			moved = append(moved, fmt.Sprintf("%s is on disk %s, not %s (%s)", t, got, want[t], what))
		}
	}
	if len(moved) > 0 {
		return refusef(step, "%s", strings.Join(moved, "; "))
	}
	return nil
}

// release is `hold release`. Its admission (holdrecord.Admit) is its decision: the record holds no
// entry but hold set's and its own, or it is complete for its workflow, or every stop in it left
// nothing changed, else ErrOutOfOrder. In hub-restore, before its PUT, every claim must be on the
// disk the latest done prove records for it, and every other target on its step-1 disk
// (holdrecord.Expected); a refusal of that check writes a stop entry, which keeps the completion.
// Last before its PUT it removes the barrier key from every bucket (see purgeBarriers).
// Its PUT moves the row to released, and its done entry after it ends the hold: from then the
// table admits no command in it (holdrecord's EndIsFinal). In hub-restore it reads the disks once
// more after the move, as abort does: a restore that lands
// between its check and its move is a restore outside any hold (the model's assumption A1), which
// it names, exiting 1 with the hold released. Run again on a row already released under its hold
// id, it sends no PUT, and writes the done entry a release killed between its PUT and its done left
// unwritten. On a released row whose hold has not ended and has no release intent, a row restored
// released from prepare, it is refused, naming `hold abort`, which ends that hold.
func release(ctx context.Context, records *holdrecord.Client, op *Operator, o options, stdout io.Writer) error {
	row, err := records.Row(ctx)
	if err != nil {
		return err
	}
	if row.HoldID != o.holdID {
		return refusef(StepPreflight, "the hold row is %s under hold %s, not %s", row.Phase, row.HoldID, o.holdID)
	}
	if row.Phase == natsgrant.OperatorPhaseReleased {
		// A row released under this hold's id: release's own rerun writes the done entry its
		// killed run left; an ended hold is already released; anything else is a row restored
		// released from prepare, whose journal (if any) only `hold abort` ends.
		const fromPrepare = "a row restored released from prepare is ended by `hold abort --hold %s`, not by release"
		journaled, err := hasJournal(ctx, records, o.holdID)
		if err != nil {
			return err
		}
		if !journaled {
			return refusef(StepPreflight, "hold %s's row reads released (gen %d) and the hold has no journal: "+fromPrepare, o.holdID, row.Gen, o.holdID)
		}
		d, _, err := records.Journal(ctx, o.holdID)
		if err != nil {
			return err
		}
		switch {
		case latestIs(d, holdrecord.CommandRelease, holdrecord.StateIntent):
			if err := records.AppendDone(ctx, o.holdID, holdrecord.CommandRelease, nil); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "hold %s was released (row gen %d) and its release's done entry is now written\n", o.holdID, row.Gen)
			return nil
		case !holdEnded(d):
			return refusef(StepPreflight, "hold %s's row reads released (gen %d) and its journal has not ended (no done %s or %s): "+fromPrepare, o.holdID, row.Gen, holdrecord.CommandRelease, holdrecord.CommandAbort, o.holdID)
		}
		fmt.Fprintf(stdout, "hold %s is already released (row gen %d); its record's hold_gen is %d\n", o.holdID, row.Gen, d.HoldGen)
		return nil
	}
	if row.Phase != natsgrant.OperatorPhaseHeld {
		return refusef(StepPreflight, "hold %s is %s, not held: a prepared hold is ended by hold abort", o.holdID, row.Phase)
	}
	w, err := records.Admit(ctx, o.holdID, holdrecord.Request{Command: holdrecord.CommandRelease}, nil)
	if err != nil {
		return err
	}
	// Every exit after the intent and before the row move writes release's stop. After the move the
	// intent stays pending on purpose: release's own rerun is admitted on it and, reading the row
	// released, writes the done entry the move left.
	stop := func(cause error) error { return appendStop(ctx, records, o.holdID, holdrecord.CommandRelease, cause) }
	d, _, err := records.Journal(ctx, o.holdID)
	if err != nil {
		return stop(err)
	}
	if w == holdrecord.WorkflowHubRestore {
		if err := onExpectedDisks(ctx, op, d); err != nil {
			return stop(err)
		}
	}
	if err := removeBarriers(ctx, op); err != nil {
		return stop(err)
	}
	moved, err := records.MoveRow(ctx, row.Gen, natsgrant.OperatorPhaseReleased, o.holdID, o.reason)
	if err != nil {
		return err
	}
	var changed error
	if w == holdrecord.WorkflowHubRestore {
		changed = onExpectedDisks(ctx, op, d)
	}
	if err := records.AppendDone(ctx, o.holdID, holdrecord.CommandRelease, nil); err != nil {
		return fmt.Errorf("hold %s is released (row gen %d), and its done entry was not written: run the same hold release command again: %w", o.holdID, moved.Gen, err)
	}
	fmt.Fprintf(stdout, "released hold %s: row gen %d; the record's hold_gen is %d\n", o.holdID, moved.Gen, d.HoldGen)
	return disksAfterMove("release", changed)
}

// disksAfterMove is command's verdict on its read of the disks after its row move, with the hold
// released: nil when every target is where its check left it; a refusal (exit 1) naming the change
// when the read saw one, a restore outside any hold; a refusal naming the render's finding when the
// render's precondition refused the read (renderFinding), which is no disk change; and UNKNOWN
// (exit 2) when the read could not be made whole, which claims no change it did not see.
func disksAfterMove(command string, err error) error {
	var render *renderFinding
	var refused *Refusal
	switch {
	case err == nil:
		return nil
	case errors.As(err, &render):
		return fmt.Errorf("the hold is released, and the render's precondition refused %s's read of the disks after its row move, so no disk was compared: %w", command, err)
	case errors.As(err, &refused):
		return fmt.Errorf("the hold is released, and a disk changed after %s's last check, outside any hold: %w", command, err)
	default:
		return unknownf(StepPostcheck, err, "the hold is released, and %s could not read the disks again after its row move", command)
	}
}

// onExpectedDisks refuses unless every target is on its expected disk (holdrecord.Expected).
func onExpectedDisks(ctx context.Context, op *Operator, d holdrecord.Done) error {
	want, ok := holdrecord.Expected(d)
	if !ok {
		return unknownf(StepPreflight, nil, "the hold's journal holds no step-1 map")
	}
	read, _, err := readDisks(ctx, op)
	if err != nil {
		return err
	}
	return sameDisks(StepPreflight, "the disk the latest prove, or step 1, records", want, read)
}

// set is `hold set`: with --workflow, a hold with no prepare step, it first prepares one
// (startHold) and runs the preflight at once; with --hold, it sets the prepared hold (settable).
// Either reads what would refuse the run anyway before it reaches the hub: the row, released for
// --workflow, and with --hold the row and the hold's journal. Its steps, each a reading of the
// hub itself: the preflight under the prepare grant, with the probe's first
// run, which must be admitted, and, last before its intent, the serving broker's read
// (servingBroker, of o's selection), its intent with the row still prepare, the row moved to held,
// then, under the held grant, the probe's refusal, the writer census, the restart of every declared
// server with its proof, the meta barrier and the census inside it, and the report; then its done
// entry. A refusal after its intent writes a stop entry, so `hold set`'s rerun, `hold abort` in
// hub-restore, or `hold release` with nothing changed is admitted. A rerun that finds the row held
// under its hold id is admitted again (Set), writes a new intent and runs the held steps again.
func set(ctx context.Context, records *holdrecord.Client, op *Operator, o options,
	servingBroker func(context.Context, BrokerSelection) (BrokerReading, error), stdout io.Writer) error {
	id := o.holdID
	if id == "" {
		w := holdrecord.Workflow(o.workflow)
		var err error
		if id, err = startHold(ctx, records, op, w, o.reason, stdout); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "prepared hold %s (%s)\n", id, w)
	} else if err := settable(ctx, records, id); err != nil {
		return err
	}
	broker := func(ctx context.Context) error {
		reading, err := servingBroker(ctx, o.broker)
		if err != nil {
			return err
		}
		printBrokerReading(stdout, reading)
		return nil
	}
	reading, err := Set(ctx, records, op, id, o.reason, nil, restoreInputs(o), broker)
	if err != nil {
		return err
	}
	printReport(stdout, id, reading)
	return nil
}

// restoreInputs are hub-restore's inputs, which hold set's intent carries: disk.<target> and
// snapshot.<target> for each restored target.
func restoreInputs(o options) map[string]string {
	if len(o.restored) == 0 && len(o.snapshots) == 0 {
		return nil
	}
	in := map[string]string{}
	for _, pair := range o.restored {
		t, v, _ := strings.Cut(pair, "=")
		in["disk."+t] = v
	}
	for _, pair := range o.snapshots {
		t, v, _ := strings.Cut(pair, "=")
		in["snapshot."+t] = v
	}
	return in
}

// settableRow refuses row unless it is prepare or held under holdID: the only rows Set runs on.
func settableRow(row holdrecord.Row, holdID string) error {
	if row.HoldID != holdID || (row.Phase != natsgrant.OperatorPhasePrepare && row.Phase != natsgrant.OperatorPhaseHeld) {
		return refusef(StepPreflight, "the hold row is %s under hold %s, not prepared or held under %s", row.Phase, row.HoldID, holdID)
	}
	return nil
}

// settable reads the row and hold holdID's journal, and refuses what Set would refuse later anyway
// (a row that is not prepare or held under holdID, or a hold whose set is already done), before
// anything reaches the hub: a rerun of a done set dials no probe and reads nothing of the hub
// before its refusal. `hold set --hold` runs it.
func settable(ctx context.Context, records *holdrecord.Client, holdID string) error {
	row, err := records.Row(ctx)
	if err != nil {
		return err
	}
	if err := settableRow(row, holdID); err != nil {
		return err
	}
	d, _, err := records.Journal(ctx, holdID)
	if err != nil {
		return err
	}
	if latestIs(d, holdrecord.CommandSet, holdrecord.StateDone) {
		return refusef(StepPreflight, "hold %s's %s is done, and a hold is set once (%v)", holdID, holdrecord.CommandSet, holdrecord.ErrAlreadyDone)
	}
	return nil
}

// Set runs hold set's steps on the hold holdID, prepared already, and returns the report's clean
// reading. absent are the protected streams its one command's targets may be missing (a buckets
// create's), which step 1 records as expected absence beside those its workflow names
// (expectedAbsent); nil for `hold set`. inputs are its intent's (hub-restore's restore inputs).
// broker is `hold set`'s read of the serving broker, which its preflight makes last before its
// intent, a refusal or UNKNOWN there stopping it as any step-1 reading does; nil for the set of a
// held command's own hold, which takes no selection. `envoy-infra buckets` and the streams words
// run it for the hold of their one command. Unless its own intent is pending (the rerun of a set
// that crashed), it is admitted through holdrecord.Admit before anything changes, whatever the
// row's phase: the first run with the row prepare, and the rerun after its own stop with the row
// held, so the rerun takes the one-command lock and writes a new intent before it restarts any
// server, and its done entry follows that intent. A set already done is refused there.
func Set(ctx context.Context, records *holdrecord.Client, op *Operator, holdID, reason string, absent []string, inputs map[string]string, broker func(context.Context) error) (*ReportReading, error) {
	row, err := records.Row(ctx)
	if err != nil {
		return nil, err
	}
	// heldAt is when the row was known held: at this read on a rerun that finds it held, else
	// right after this run's move. Step 2's wait is timed from it.
	var heldAt time.Time
	if row.Phase == natsgrant.OperatorPhaseHeld {
		heldAt = time.Now()
	}
	if err := settableRow(row, holdID); err != nil {
		return nil, err
	}
	d, _, err := records.Journal(ctx, holdID)
	if err != nil {
		return nil, err
	}
	pending := latestIs(d, holdrecord.CommandSet, holdrecord.StateIntent)
	stop := func(cause error) error {
		if !pending {
			return cause
		}
		return appendStop(ctx, records, holdID, holdrecord.CommandSet, cause)
	}
	// A rerun on a held row runs no probe outside the hold: each refusal of its probe counts as the
	// hold's only through Probe's check against this hold's admitted-probe record, which the rerun
	// makes first too, so it changes nothing without that record. A crashed set's rerun that the
	// check refuses writes set's stop (every exit after an intent writes its stop), so `hold abort`
	// is admitted.
	if err := op.useProbeRecord(d); err != nil {
		return nil, stop(err)
	}
	if row.Phase == natsgrant.OperatorPhaseHeld {
		if err := op.probeProven(ctx); err != nil {
			return nil, stop(err)
		}
	}

	// Step 1, under the prepare grant (or the held one on a rerun), mutating nothing.
	nc, err := op.Connect(ctx)
	if err != nil {
		return nil, stop(unknownf(StepPreflight, err, "connect to the hub as the operator"))
	}
	defer func() { nc.Close() }()
	var probeRecord map[string]string
	if row.Phase == natsgrant.OperatorPhasePrepare {
		if probeRecord, err = probeAdmitted(ctx, op); err != nil {
			return nil, stop(err)
		}
	}
	render, err := Precondition(ctx, op.Hub.Host)
	if err != nil {
		return nil, stop(err)
	}
	declared, err := Discover(ctx, op.Hub)
	if err != nil {
		return nil, stop(err)
	}
	claims, err := ReadClaims(ctx, op.Hub.Host, render)
	if err != nil {
		return nil, stop(err)
	}
	streams, err := ReadProtectedStreams(ctx, nc, expectedAbsent(d.Workflow, absent))
	if err != nil {
		return nil, stop(err)
	}
	present := presentStreams(streams)
	if broker != nil {
		if err := broker(ctx); err != nil {
			return nil, stop(err)
		}
	}

	if !pending {
		admitted := maps.Clone(inputs)
		if admitted == nil {
			admitted = map[string]string{}
		}
		maps.Copy(admitted, probeRecord)
		writing, cancel := uninterrupted(ctx, recordWithin)
		_, err := records.Admit(writing, holdID, holdrecord.Request{Command: holdrecord.CommandSet}, admitted)
		cancel()
		if err != nil {
			return nil, err
		}
		pending = true
		// The record the intent holds now is what each later dial of the probe counts against.
		if d, _, err = records.Journal(ctx, holdID); err != nil {
			return nil, stop(err)
		}
		if err := op.useProbeRecord(d); err != nil {
			return nil, stop(err)
		}
	}
	if row.Phase == natsgrant.OperatorPhasePrepare {
		writing, cancel := uninterrupted(ctx, recordWithin)
		_, err := records.MoveRow(writing, row.Gen, natsgrant.OperatorPhaseHeld, holdID, reason)
		cancel()
		if err != nil {
			return nil, stop(err)
		}
		heldAt = time.Now()
	}

	// Step 2: under the held grant, one authorization timeout after the row was held, so a decision
	// that started before the row was written has ended.
	nc.Close()
	if nc, err = op.Connect(ctx); err != nil {
		return nil, stop(unknownf(StepProbe, err, "connect to the hub as the operator under the held grant"))
	}
	if left := declared.AuthTimeout() - time.Since(heldAt); left > 0 {
		if err := op.wait(ctx, left); err != nil {
			return nil, stop(err)
		}
	}
	if err := probeRefused(ctx, op, strings.Join(op.URLs, ","), "the hub"); err != nil {
		return nil, stop(err)
	}
	if err := op.wholeCensus(ctx, nc, present, MissingAccepted(d.Workflow)); err != nil {
		return nil, stop(err)
	}

	// Steps 3 to 5: every declared server restarted and proved, one at a time, then the meta
	// barrier, with the writer census again inside it, since the restart.
	restarted, err := restartProveAndBarrier(ctx, op, nc, render, declared, holdID, claims, func(ctx context.Context) error {
		return op.wholeCensus(ctx, nc, present, MissingAccepted(d.Workflow))
	})
	if err != nil {
		return nil, stop(err)
	}

	// Step 6: the report, against step 1's server ids: every server must have restarted since.
	report := Report{Hub: op.Hub, Declared: declared, AuthUser: render.AuthUser, Wait: op.Wait}
	reading, err := report.Run(ctx, nc)
	if err != nil {
		return nil, stop(err)
	}
	if err := checkReportReloads(restarted, reading); err != nil {
		return nil, stop(err)
	}
	outputs := map[string]string{}
	for _, r := range restarted {
		outputs["server_id."+r.Pod] = r.Varz.ServerID
		outputs["exit."+r.Pod] = r.Exit.String()
	}
	writing, cancel := uninterrupted(ctx, recordWithin)
	defer cancel()
	if err := records.AppendDone(writing, holdID, holdrecord.CommandSet, outputs); err != nil {
		return nil, stop(err)
	}
	return reading, nil
}

// censusReadings bounds how many times the writer census is read while its answer is not whole,
// and censusPause is the pause between two readings.
const (
	censusReadings = 10
	censusPause    = 3 * time.Second
)

// wholeCensus is the hold's writer census, read until one answer is whole (wholeCensusIn, step
// StepCensus), pausing through op's wait.
func (op *Operator) wholeCensus(ctx context.Context, nc *nats.Conn, present, missingAccepted []string) error {
	return wholeCensusIn(ctx, nc, StepCensus, op.waits.orProduction().replies, present, missingAccepted, op.wait)
}

// wholeCensusIn is the writer census in step (takeCensus) read until one answer is whole: a server
// just restarted lists a stream whose leader it has not heard yet under `missing`, and a listing
// right after a command recreated a stream can still lack it while its STREAM.INFO finds it; each
// is a reading that is not whole, never a clean one, so it is read again after censusPause (wait),
// censusReadings times at most, after which the step is UNKNOWN at once, with no pause after the
// last reading. A finding stops it at once.
func wholeCensusIn(ctx context.Context, nc *nats.Conn, step string, window time.Duration, present, missingAccepted []string, wait func(context.Context, time.Duration) error) error {
	var err error
	for reading := 1; ; reading++ {
		if _, err = takeCensus(ctx, nc, step, window, present, missingAccepted); err == nil {
			return nil
		}
		var unknown *Unknown
		if !errors.As(err, &unknown) || reading == censusReadings {
			return err
		}
		if waitErr := wait(ctx, censusPause); waitErr != nil {
			return errors.Join(err, waitErr)
		}
	}
}

// probeRefused connects the probe to url and requires the refusal: an error wrapping
// nats.ErrAuthorization, which Probe answers only for a refusal that is the hold's. An admitted
// probe stops the hold; Probe's own UNKNOWN is answered as it is, and any other error is UNKNOWN.
func probeRefused(ctx context.Context, op *Operator, url, what string) error {
	err := op.Probe(ctx, url)
	var unknown *Unknown
	switch {
	case err == nil:
		return refusef(StepProbe, "%s admitted the hold's probe under a held row: the auth service does not refuse clients during the hold", what)
	case errors.Is(err, nats.ErrAuthorization):
		return nil
	case errors.As(err, &unknown):
		return err
	}
	return unknownf(StepProbe, err, "the probe's connect to %s", what)
}

// presentStreams are the names of the step-1 readings of streams that are present.
func presentStreams(readings []StreamReading) []string {
	var out []string
	for _, r := range readings {
		if !r.Absent {
			out = append(out, r.Name)
		}
	}
	return out
}

// printReport prints the report's clean reading: the hold's record of who remained.
func printReport(stdout io.Writer, holdID string, reading *ReportReading) {
	fmt.Fprintf(stdout, "hold %s: only the operator (server %s, cid %d) and the auth service remain, read %d times\n",
		holdID, reading.Caller.ServerID, reading.Caller.CID, reading.Readings)
	for _, s := range reading.Servers {
		fmt.Fprintf(stdout, "  %s %s (%s): %d connections\n", s.Pod, s.Varz.ServerName, s.Varz.ServerID, len(s.Connections))
		for _, c := range s.Connections {
			fmt.Fprintf(stdout, "    cid %d name %q user %q\n", c.CID, c.Name, c.AuthorizedUser)
		}
	}
}
