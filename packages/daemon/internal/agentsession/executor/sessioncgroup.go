//go:build linux

package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// The session_cgroup fallback: what an executor may say about an incarnation whose reaper it
// cannot reach.
//
// The normal path is the reaper's. It holds the pinned leaves, it kills them, and it reads
// emptiness from inside the instance under a challenge. When its reaper is gone, that evidence
// cannot be collected — and the processes may still be running, which is the case this exists for.
// The executor may then act, but only on an instance it can prove is the recorded one:
//
//  1. the loss is recorded, so the log knows the reaper will not answer;
//  2. the exact delegated instance is retired, which revokes its rights and makes the log capture
//     the head H under the session lock and persist it in that retirement row;
//  3. the drain is taken afresh against H, and refuses while any outside right of the instance
//     could still fork;
//  4. only the pinned session group is killed — never a path, never a process group;
//  5. emptiness is read by this process from the pinned descriptor, not inferred from the kill;
//  6. the evidence names the instance exactly and echoes H.
//
// An instance this executor cannot identify, and a shared cgroup, produce no evidence at all and
// the incarnation stays owing. A shared cgroup holds this executor and every other session it
// serves: killing it would end work no stop asked about, and reading it empty would be a lie
// about processes that are not the session's.

// ErrNotThisMachine is an incarnation whose recorded instance this executor cannot find among the
// cgroups it can see. It is a refusal to guess, not a failure: another machine's instance is not
// this executor's to retire, and a path that merely looks right is not the recorded instance.
var ErrNotThisMachine = errors.New("executor: no cgroup here carries that incarnation's recorded instance")

// coverLost makes the session_cgroup evidence for one lost incarnation, or leaves it owing. It
// answers the outcome the caller reports and never an error for a case that simply stays pending:
// an incarnation this executor cannot cover is the log's to keep waiting on.
func (e *Executor) coverLost(ctx context.Context, r command.EndProcesses, wait sessionlog.EvidenceWait) (command.IncarnationOutcome, error) {
	out := command.IncarnationOutcome{Incarnation: wait.Incarnation.Incarnation, Status: command.OutcomeLost}
	if e.cfg.CgroupRoot == "" {
		// This executor has no delegated subtree, so every session it serves sits in the cgroup
		// it is itself in. There is nothing here it may retire or kill.
		e.cfg.Logf("executor: incarnation %s stays owing: this executor has no delegated subtree", out.Incarnation)
		return out, nil
	}
	if wait.Evidence != EvidenceReaper {
		// Only an incarnation that registered reaper evidence placed its sessions in leaves of a
		// delegated subtree of their own. Any other instance it recorded is the cgroup that
		// executor itself was in, shared with work no stop asked about, and that stays so even
		// when the cgroup now sits under this executor's delegated root.
		e.cfg.Logf("executor: incarnation %s stays owing: it registered %q evidence, so no instance it recorded is a session's own", out.Incarnation, wait.Evidence)
		return out, nil
	}
	reporter, err := e.credential()
	if err != nil {
		return out, err
	}
	// A cgroup's kernel identity is unique only within one running kernel: another machine, or
	// this one after a reboot, can give the same number to an unrelated cgroup. The instance is
	// acted on only when the lost incarnation registered this very host and boot, which a host
	// reference names and a pod reference does not.
	own, err := e.cfg.Log.IncarnationPlacement(ctx, reporter.ExecutorID, reporter.Incarnation)
	if err != nil {
		return out, fmt.Errorf("executor: read where this incarnation registered: %w", err)
	}
	if !strings.HasPrefix(wait.HostRef, "host:") || wait.HostRef != own.HostRef {
		e.cfg.Logf("executor: incarnation %s stays owing: it registered on %q, this incarnation on %q", out.Incarnation, wait.HostRef, own.HostRef)
		return out, nil
	}
	head, err := e.cfg.Log.Head(ctx, r.Session)
	if err != nil {
		return out, fmt.Errorf("executor: read the session to find %s's instances: %w", out.Incarnation, err)
	}
	instances := recordedInstances(head, wait)
	if len(instances) == 0 {
		e.cfg.Logf("executor: incarnation %s stays owing: the log records no cgroup instance for it", out.Incarnation)
		return out, nil
	}
	for _, instance := range instances {
		if err := e.coverInstance(ctx, r, reporter, wait, instance); err != nil {
			// A failure here leaves the incarnation owing, which is the safe state: the stop
			// waits rather than completing on evidence nobody collected.
			e.cfg.Logf("executor: incarnation %s stays owing for instance %d: %v", out.Incarnation, instance, err)
			return out, nil
		}
	}
	out.Status = command.OutcomeEnded
	return out, nil
}

// recordedInstances is every cgroup instance the log recorded for this incarnation's generations,
// taken from the log rather than from this process's memory: the incarnation being covered is one
// this executor did not run, so its own state says nothing about it.
func recordedInstances(head sessionlog.Head, wait sessionlog.EvidenceWait) []uint64 {
	state, named := head.Reapers[wait.Incarnation.ExecutorID+"/"+wait.Incarnation.Incarnation.String()]
	if !named {
		return nil
	}
	seen := map[uint64]bool{}
	var out []uint64
	for _, instance := range state.CgroupIDs {
		if instance == 0 || seen[instance] {
			continue
		}
		seen[instance] = true
		out = append(out, instance)
	}
	return out
}

// recordedInstance is the cgroup instance the log recorded for the generation wait names, 0 for
// none. It is the identity the log checks a generation's report against.
func recordedInstance(head sessionlog.Head, wait sessionlog.EvidenceWait) uint64 {
	return head.Reapers[wait.Incarnation.ExecutorID+"/"+wait.Incarnation.Incarnation.String()].CgroupIDs[wait.Generation]
}

func (e *Executor) coverInstance(ctx context.Context, r command.EndProcesses, reporter sessionlog.ExecutorCredential, wait sessionlog.EvidenceWait, instance uint64) error {
	pinned, err := e.pinRecorded(instance)
	if err != nil {
		return err
	}
	defer func() { _ = pinned.Close() }()

	lost, err := event.New(event.KindProcessesLost, event.AuthorExecutor, event.ProcessesLost{
		Incarnation: wait.Incarnation,
		Generation:  wait.Generation,
		Reason:      "the reaper of this incarnation does not answer",
	})
	if err != nil {
		return err
	}
	if _, err := e.cfg.Log.AppendEvidence(ctx, r.Session, reporter, lost); err != nil {
		return fmt.Errorf("record the loss: %w", err)
	}
	// The retirement revokes the instance's rights and is where the log captures H under the
	// session lock and persists it. The cutoff is deliberately not set here: a head this process
	// read would be a later one, and the rule is the head at retirement.
	retired, err := event.New(event.KindCgroupRetired, event.AuthorExecutor, event.CgroupRetired{
		Incarnation: wait.Incarnation,
		CgroupID:    instance,
		RequestSeq:  r.RequestSeq,
	})
	if err != nil {
		return err
	}
	if _, err := e.cfg.Log.AppendEvidence(ctx, r.Session, reporter, retired); err != nil {
		return fmt.Errorf("retire instance %d: %w", instance, err)
	}
	// A fresh challenge for this instance, against the head the retirement persisted. It refuses
	// while any outside right of the instance can still fork, which is the drain the rule asks
	// for before the kill.
	drain, err := e.cfg.Log.ConfirmDrained(ctx, r.Session, reporter,
		groupDrain(r.RequestSeq, wait.Incarnation.Incarnation, wait.Generation, instance))
	if err != nil {
		return fmt.Errorf("the group challenge for instance %d: %w", instance, err)
	}
	// Only this instance: the kill goes through the pinned descriptor's own cgroup.kill, so it
	// cannot reach a cgroup the path has since come to name, and it is not a process group.
	if err := pinned.Kill(); err != nil {
		return fmt.Errorf("kill instance %d: %w", instance, err)
	}
	// The kill returns when the signals are sent, not when the processes are gone, so the
	// instance is given a bounded time to empty. The emptiness that counts is then read here,
	// from the pinned descriptor under the challenge, rather than assumed from the kill or the
	// wait: a held or stopped child is exactly the case that distinguishes the two.
	if err := waitEmpty(ctx, pinned, emptyWithin); err != nil {
		return fmt.Errorf("instance %d: %w", instance, err)
	}
	seen, err := pinned.Observe(reaper.Challenge{
		DrainID:    drain.DrainID.String(),
		Cutoff:     drain.Cutoff,
		Generation: drain.Generation,
		RequestSeq: drain.RequestSeq,
		InstanceID: instance,
	}, drain.Generation, r.RequestSeq)
	if err != nil {
		return fmt.Errorf("observe instance %d: %w", instance, err)
	}
	if !seen.Empty {
		return fmt.Errorf("instance %d is still populated after its group kill", instance)
	}
	ended, err := event.New(event.KindProcessesEnded, event.AuthorExecutor, event.ProcessesEnded{
		Incarnation: wait.Incarnation,
		Generation:  wait.Generation,
		Cutoff:      drain.Cutoff,
		Scope:       scopeSessionCgroup,
		CgroupID:    instance,
		RequestSeq:  r.RequestSeq,
		DrainID:     &drain.DrainID,
	})
	if err != nil {
		return err
	}
	if _, err := e.cfg.Log.AppendEvidence(ctx, r.Session, reporter, ended); err != nil {
		return fmt.Errorf("submit the evidence for instance %d: %w", instance, err)
	}
	return nil
}

// emptyWithin bounds how long a killed instance may take to empty before the incarnation is left
// owing. SIGKILL is delivered at once, but the exit of every process in the instance is not.
const emptyWithin = 5 * time.Second

// waitEmpty polls the pinned instance's population until it reads empty, the bound passes, or the
// request is cancelled. It establishes nothing by itself; it only keeps a slow exit from being read
// as a survivor.
func waitEmpty(ctx context.Context, pinned *reaper.Instance, within time.Duration) error {
	deadline := time.Now().Add(within)
	for {
		empty, err := pinned.Empty()
		if err != nil {
			return err
		}
		if empty {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("still populated %s after its group kill", within)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// scopeSessionCgroup names evidence collected by this executor about a whole session instance,
// rather than by a reaper about its own generation's calls. The log holds it to the stricter
// rules: a pending stop, a retirement of that exact instance, and the head that retirement kept.
const scopeSessionCgroup = "session_cgroup"

// pinRecorded finds the cgroup whose kernel identity is the recorded instance, under this
// executor's delegated root, and pins it. The identity is the kernel's, never the path: a path
// that looks like a session's may name a cgroup made since, and retiring or killing that would
// end work no stop asked about.
//
// A recovered instance's directory is left in place once its evidence is in. An overlapping
// request may still be working from an older reading of the log, and a directory removed under
// it could never be pinned again, leaving an obligation nothing can discharge.
func (e *Executor) pinRecorded(instance uint64) (*reaper.Instance, error) {
	entries, err := os.ReadDir(e.cfg.CgroupRoot)
	if err != nil {
		return nil, fmt.Errorf("read the delegated root: %w", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pinned, err := reaper.Pin(filepath.Join(e.cfg.CgroupRoot, entry.Name()))
		if err != nil {
			continue
		}
		if pinned.KernelID == instance {
			return pinned, nil
		}
		_ = pinned.Close()
	}
	return nil, fmt.Errorf("%w: instance %d", ErrNotThisMachine, instance)
}
