package writerhold

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/holdrecord"
)

// prove is `hold prove` in hub-restore: each target its --restored names is the restored one, on
// the disk named, and every other target must be on its step-1 disk. It is admitted with Moved's
// answer for its own reading of every target, writes its intent before its first restart, runs
// steps 3 to 6 again on the restored servers, and writes its done entry with disk.<target> and
// disk_id.<target> for each restored target. A restored target still on its step-1 disk is refused
// (a restore that did not happen ends with hold abort), and a refusal after the intent writes a
// stop entry, so a corrected prove is admitted. A prove killed after its intent left that intent
// pending: its rerun's exits before its own admission, the probe check among them, write prove's
// stop too (every exit after an intent writes its stop), so `hold abort` is admitted.
func prove(ctx context.Context, records *holdrecord.Client, op *Operator, o options, stdout io.Writer) error {
	if _, err := records.HoldRow(ctx, o.holdID); err != nil {
		return err
	}
	d, _, err := records.Journal(ctx, o.holdID)
	if err != nil {
		return err
	}
	pending := latestIs(d, holdrecord.CommandProve, holdrecord.StateIntent)
	stop := func(cause error) error {
		if !pending {
			return cause
		}
		return appendStop(ctx, records, o.holdID, holdrecord.CommandProve, cause)
	}
	// Each restarted server's refusal of the probe counts only through Probe's check against this
	// hold's admitted-probe record; the prove makes the same check before it writes anything.
	if err := op.useProbeRecord(d); err != nil {
		return stop(err)
	}
	if err := op.probeProven(ctx); err != nil {
		return stop(err)
	}
	restored := map[string]string{}
	for _, pair := range o.restored {
		t, v, _ := strings.Cut(pair, "=")
		restored[t] = v
	}
	read, bindings, err := readDisks(ctx, op)
	if err != nil {
		return stop(err)
	}
	moved, err := holdrecord.Moved(d, read)
	if err != nil {
		return stop(err)
	}
	if _, err := records.Admit(ctx, o.holdID, holdrecord.Request{Command: holdrecord.CommandProve, DisksMoved: moved}, restoreInputs(o)); err != nil {
		return stop(err)
	}
	pending = true
	step1, _ := holdrecord.Step1(d)
	want := map[string]string{}
	var findings []string
	for _, t := range sortedKeys(read) {
		s1 := step1["step1_disk_id."+t]
		disk, isRestored := restored[t]
		switch {
		case !isRestored:
			want[t] = s1
		case read[t] == s1:
			findings = append(findings, fmt.Sprintf("%s is still on its step-1 disk %s: a restore that did not happen ends with hold abort", t, s1))
		case bindings[t].Disk.Name != disk && bindings[t].Volume != disk:
			findings = append(findings, fmt.Sprintf("%s is bound to disk %s (volume %s), not %s", t, bindings[t].Disk.Name, bindings[t].Volume, disk))
		default:
			want[t] = read[t]
		}
	}
	findings = append(findings, unclaimedRestored(restored, read)...)
	if len(findings) > 0 {
		return stop(refusef(StepProof, "%s", strings.Join(findings, "; ")))
	}
	if err := sameDisks(StepProof, "the disk this prove expects", want, read); err != nil {
		return stop(err)
	}
	reading, err := proveServers(ctx, op, o.holdID, bindings, MissingAccepted(d.Workflow))
	if err != nil {
		return stop(err)
	}
	outputs := map[string]string{}
	for t := range restored {
		outputs["disk."+t] = bindings[t].Disk.Name
		outputs["disk_id."+t] = read[t]
	}
	if err := records.AppendDone(ctx, o.holdID, holdrecord.CommandProve, outputs); err != nil {
		return stop(err)
	}
	printReport(stdout, o.holdID, reading)
	return nil
}

// unclaimedRestored names each target of restored, prove's --restored, that is no claim of read,
// the hub's claims as the prove read them, in the targets' sorted order, so the refusal and the stop
// that records it read the same on every run.
func unclaimedRestored(restored, read map[string]string) []string {
	var findings []string
	for _, t := range sortedKeys(restored) {
		if _, found := read[t]; !found {
			findings = append(findings, fmt.Sprintf("--restored names %s, which is no claim of the hub", t))
		}
	}
	return findings
}

// proveServers runs steps 3 to 6 on the hub's servers, each claim held to bindings, for a prove,
// and checks that no server reloaded its configuration between its proof and the report.
func proveServers(ctx context.Context, op *Operator, holdID string, bindings map[string]ClaimBinding, missingAccepted []string) (*ReportReading, error) {
	nc, err := op.Connect(ctx)
	if err != nil {
		return nil, unknownf(StepRestart, err, "connect to the hub as the operator")
	}
	defer func() { nc.Close() }()
	render, err := Precondition(ctx, op.Hub.Host)
	if err != nil {
		return nil, err
	}
	declared, err := Discover(ctx, op.Hub)
	if err != nil {
		return nil, err
	}
	restarted, err := restartProveAndBarrier(ctx, op, nc, render, declared, holdID, bindings, missingAccepted, nil)
	if err != nil {
		return nil, err
	}
	reading, err := Report{Hub: op.Hub, Declared: declared, AuthUser: render.AuthUser, Wait: op.Wait}.Run(ctx, nc)
	if err != nil {
		return nil, err
	}
	if err := checkReportReloads(restarted, reading); err != nil {
		return nil, err
	}
	return reading, nil
}

// checkReportReloads stops the hold when any server in reading reloaded its configuration
// (same server_id, different config_digest) after its proof in restarted.
func checkReportReloads(restarted []Restarted, reading *ReportReading) error {
	for _, server := range reading.Servers {
		for _, r := range restarted {
			if r.Pod == server.Pod {
				if err := CheckReload(StepReport, r.Pod, r.Varz, server.Varz); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// RestartProveAndBarrier runs the hold's steps 3 to 5 on the hub inside hold holdID: every declared
// server restarted, one eviction at a time, and proved (a new server id, the probe refused on it,
// its routes, image, revision and claim on the disk it is bound to now), then the meta barrier. It
// returns the restarted servers, each with its new /varz. A command that must leave nothing a
// server accepted before its own step (a rollback's `restore --finish`) runs it first. It reads
// the hold's admitted-probe record from the hold's signed journal on records and checks the
// probe's token against it before it restarts anything, as Probe does at each dial: without that
// record, or with another token, it is UNKNOWN and restarts nothing.
func RestartProveAndBarrier(ctx context.Context, records *holdrecord.Client, op *Operator, holdID string) (Declared, error) {
	d, _, err := records.Journal(ctx, holdID)
	if err != nil {
		return nil, err
	}
	if err := op.useProbeRecord(d); err != nil {
		return nil, err
	}
	if err := op.probeProven(ctx); err != nil {
		return nil, err
	}
	nc, err := op.Connect(ctx)
	if err != nil {
		return nil, unknownf(StepRestart, err, "connect to the hub as the operator")
	}
	defer func() { nc.Close() }()
	render, err := Precondition(ctx, op.Hub.Host)
	if err != nil {
		return nil, err
	}
	declared, err := Discover(ctx, op.Hub)
	if err != nil {
		return nil, err
	}
	claims, err := ReadClaims(ctx, op.Hub.Host, render)
	if err != nil {
		return nil, err
	}
	restarted, err := restartProveAndBarrier(ctx, op, nc, render, declared, holdID, claims, MissingAccepted(d.Workflow), nil)
	if err != nil {
		return nil, err
	}
	return restartedDeclared(restarted), nil
}

// restartProveAndBarrier is steps 3 to 5 on nc, each claim held to bindings: the restart of every
// declared server with its proof, waiting for no stream of missingAccepted that no member has, then
// the meta barrier, which runs listing inside it (`hold set`'s writer census; nil for none). It
// returns the restarted servers. A declared server whose claim
// bindings does not hold is UNKNOWN before any server is restarted, since its proof would have no
// binding to hold its store to.
func restartProveAndBarrier(ctx context.Context, op *Operator, nc *nats.Conn, render *Render, declared Declared, holdID string, bindings map[string]ClaimBinding, missingAccepted []string, listing func(context.Context) error) ([]Restarted, error) {
	for _, server := range declared {
		if _, ok := bindings[render.Claim(server.Pod)]; !ok {
			return nil, unknownf(StepRestart, nil, "declared server %s's claim %s has no binding its proof can hold its store to, so no server is restarted", server.Pod, render.Claim(server.Pod))
		}
	}
	restart := Restart{Hub: op.Hub, Declared: declared, Limit: op.RestartLimit, MissingAccepted: missingAccepted, probe: op.Probe,
		Bind: func(ctx context.Context, pod string, step1, now Varz) error {
			if err := CheckReload(StepProof, pod, step1, now); err != nil {
				return err
			}
			return render.ProveBinding(ctx, op.Hub.Host, pod, now, bindings[render.Claim(pod)])
		}}
	restarted, err := restart.Run(ctx, nc)
	if err != nil {
		return nil, err
	}
	if err := op.metaBarrier(restartedDeclared(restarted), holdID).Run(ctx, nc, listing); err != nil {
		return nil, err
	}
	return restarted, nil
}

// restartedDeclared is the restarted servers as declared ones, each with its new /varz.
func restartedDeclared(restarted []Restarted) Declared {
	after := make(Declared, len(restarted))
	for i, r := range restarted {
		after[i] = DeclaredServer{Pod: r.Pod, Varz: r.Varz}
	}
	return after
}
