package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// activationTimeout bounds one attempt to activate. The attempt locks policy_replicas against the
// beat of every process, so it is shorter than replicaLiveFor: a longer one could leave each row
// silent.
const activationTimeout = 2 * replicaBeat

const (
	policyActivationCommittedMessage  = "broker: this process committed a policy activation"
	policyActivationFoundMessage      = "broker: this activation request had already committed"
	policyActivationNoReceiptMessage  = "broker: the committed policy is the one the activation request names, and the database holds no receipt of that request"
	policyActivationUnreadMessage     = "broker: no activation request to act on; this process prepares its candidate and activates nothing"
	policyActivationUnpreparedMessage = "broker: the activation request names a candidate this process has not prepared; each beat tries again"
	policyActivationWaitingMessage    = "broker: this process has not seen the activation request commit; each beat tries again"
	policyActivationRefusedMessage    = "broker: the activation request is refused, and this process does not try it again"
	policyActivationReceiptMessage    = "broker: reading the receipt of a committed activation failed; each beat tries again"
)

type activationStore interface {
	PolicyPreparedFor(ctx context.Context, request policyrev.ActivationRequest) (ready bool, snapshot string, waiting []string, err error)
	ActivatePolicy(ctx context.Context, request policyrev.ActivationRequest, candidate policyrev.Candidate) (receipt policyrev.ActivationReceipt, committed bool, err error)
	ReadPolicyActivation(ctx context.Context, id string) (policyrev.ActivationReceipt, bool, error)
	PolicyIdentity(ctx context.Context) (policyrev.Head, error)
}

// activationRequests acts on the activation request the deployment publishes at file. Only the
// switch goroutine of a registered, serving process runs it (policyReplica.follow), so it needs no
// lock.
type activationRequests struct {
	file   string
	store  activationStore
	policy servedPolicy
	adopt  func(ctx context.Context, head policyrev.Head)
	log    *slog.Logger
	// settled is each request this process is done with (asked): committed, or refused for good.
	settled map[string]bool
	// logged is each cause already written, so one that lasts writes one line and not one a beat.
	logged map[string]bool
	// waits is whether a request names the candidate this process holds and has not committed, which
	// policyReplica.wantsListing reads from another goroutine.
	waits atomic.Bool
}

func newActivationRequests(file string, st activationStore, current servedPolicy, adopt func(context.Context, policyrev.Head)) *activationRequests {
	return &activationRequests{file: file, store: st, policy: current, adopt: adopt, log: slog.Default(), settled: map[string]bool{}, logged: map[string]bool{}}
}

// asked tells request from the others this process has met. A conversion that is checked again over a
// later head can keep its request_id and is another request.
func asked(request policyrev.ActivationRequest) string {
	if request.CheckedHead == (policyrev.CheckedHead{}) {
		return request.ID
	}
	return request.ID + " checked over " + request.CheckedHead.String()
}

func (a *activationRequests) beat(ctx context.Context, head policyrev.Head) {
	waits := false
	defer func() { a.waits.Store(waits) }()
	request, err := readActivationRequest(a.file)
	if err != nil {
		a.once(slog.LevelInfo, policyActivationUnreadMessage, err.Error(), "error", err)
		return
	}
	asked := asked(request)
	if a.settled[asked] {
		return
	}
	if generation, err := request.Generation(); err == nil && head.Exactly(generation, request.ProfileFileDigest, request.ConfigurationDigest) {
		// Every process that finds the activation reports it, since the one that committed it may
		// have ended before it could.
		a.settled[asked] = a.reportFound(ctx, request.ID, head)
		return
	}
	candidate, err := a.policy.CandidateRequest(request)
	if err != nil {
		a.once(slog.LevelWarn, policyActivationUnpreparedMessage, asked+err.Error(), "request_id", request.ID, "error", err)
		return
	}
	waits = true
	bounded, cancel := context.WithTimeout(ctx, activationTimeout)
	defer cancel()
	receipt, committed, err := a.activate(bounded, request, candidate)
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return
	case errors.Is(err, policyrev.ErrActivationSuperseded), errors.Is(err, policyrev.ErrActivationRequest), errors.Is(err, policyrev.ErrCheckedHead):
		a.settled[asked] = true
		waits = false
		a.log.Warn(policyActivationRefusedMessage, "request_id", request.ID, "error", err)
		return
	default:
		a.once(slog.LevelInfo, policyActivationWaitingMessage, asked+waitingFor(err), "request_id", request.ID, "error", err)
		return
	}
	a.settled[asked] = true
	waits = false
	message := policyActivationFoundMessage
	if committed {
		message = policyActivationCommittedMessage
	}
	a.report(message, receipt)
	// The receipt holds no validation of the head, which approvals and releases need. Where this
	// read fails, the next beat reads the head and switches.
	if activated, err := a.store.PolicyIdentity(bounded); err == nil {
		a.adopt(ctx, activated)
	}
}

// activate activates candidate where every process holds it. A conversion whose request names no
// checked head is refused before anything is read. It asks whether every process is ready without a
// lock first: an attempt locks the policy head, which every create, approval, reuse and release reads
// for share, and a request that waits for one dead process would take that lock from every pod at
// every beat. ActivatePolicy decides again under its locks. It writes the line of a conversion that
// this attempt committed, and no other process writes one.
func (a *activationRequests) activate(ctx context.Context, request policyrev.ActivationRequest, candidate policyrev.Candidate) (policyrev.ActivationReceipt, bool, error) {
	if err := request.RequireCheckedHead(candidate); err != nil {
		return policyrev.ActivationReceipt{}, false, err
	}
	ready, snapshot, waiting, err := a.store.PolicyPreparedFor(ctx, request)
	if err != nil {
		return policyrev.ActivationReceipt{}, false, err
	}
	if ready && snapshot != candidate.SnapshotDigest {
		waiting = append(waiting, fmt.Sprintf("this process holds snapshot %s, and its row and every other's %s", candidate.SnapshotDigest, snapshot))
	}
	if !ready || len(waiting) > 0 {
		return policyrev.ActivationReceipt{}, false, fmt.Errorf("%w: %s", policyrev.ErrActivationIncomplete, strings.Join(waiting, "; "))
	}
	receipt, committed, err := a.store.ActivatePolicy(ctx, request, candidate)
	if err == nil && committed {
		policy.NoteConversion(candidate, receipt.Revision)
	}
	return receipt, committed, err
}

// reportFound reports the receipt of request id, whose policy head is, and answers false where it
// could not be read.
func (a *activationRequests) reportFound(ctx context.Context, id string, head policyrev.Head) bool {
	bounded, cancel := context.WithTimeout(ctx, replicaBeat)
	defer cancel()
	receipt, found, err := a.store.ReadPolicyActivation(bounded, id)
	switch {
	case err != nil && ctx.Err() == nil:
		a.once(slog.LevelWarn, policyActivationReceiptMessage, id, "request_id", id, "error", err)
	case err != nil:
	case found:
		a.report(policyActivationFoundMessage, receipt)
	default:
		a.log.Warn(policyActivationNoReceiptMessage, "request_id", id, "revision", head.Revision, "generation", head.ProfileGeneration)
	}
	return err == nil
}

func (a *activationRequests) report(message string, receipt policyrev.ActivationReceipt) {
	apply := receipt.Request.Apply
	a.log.Info(message, "request_id", receipt.Request.ID, "generation", receipt.Request.ProfileGeneration,
		"profile_file", receipt.Request.ProfileFileDigest, "configuration", receipt.Request.ConfigurationDigest,
		"snapshot", receipt.SnapshotDigest, "revision", receipt.Revision, "addresses", receipt.Request.Addresses, "processes", receipt.Processes,
		"apply_repository", apply.Repository, "apply_commit", apply.Commit, "apply_workflow_run", apply.WorkflowRun, "apply_attempt", apply.Attempt)
}

// waitingFor is the kind of cause an activation waits for. The error's own text changes from beat
// to beat, with a candidate's age or the processes that hold it, so it cannot say what was logged.
func waitingFor(err error) string {
	for _, refusal := range []error{policyrev.ErrActivationIncomplete, policyrev.ErrActivationAddresses, policyrev.ErrActivationStale,
		policyrev.ErrHeadMoved, policyrev.ErrIncomplete} {
		if errors.Is(err, refusal) {
			return refusal.Error()
		}
	}
	return "another cause"
}

func (a *activationRequests) once(level slog.Level, message, cause string, fields ...any) {
	if key := message + cause; !a.logged[key] {
		a.logged[key] = true
		a.log.Log(context.Background(), level, message, fields...)
	}
}
