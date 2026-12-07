package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/epochfence"
	"github.com/sjawhar/envoy/internal/cipher/machine"
)

// legionEpochRaiseBound is how long a raise of a Legion epoch works before it gives up, its drain
// included: 25 seconds, below the 30 the daemon's client gives each call to the broker
// (packages/daemon/internal/daemon/kubernetes.go, secretsBrokerClient). The handler holds it on its
// own context, taken on the server's clock, which the drain also sleeps on, rather than through
// bounded, whose rows TestEachBoundedRouteEndsBeforeItsCallersGiveUp hold to a caller's timeout
// that a constant of this module names, where the daemon's is another module's.
const legionEpochRaiseBound = 25 * time.Second

// legionEpochRaised is POST /v1/legion-epoch/raise's answer: the fence the caller's account holds
// for the project now, and what the raise revoked and ended of the older epochs.
type legionEpochRaised struct {
	// The project whose fence the raise moved, as the Legion-Epoch header named it.
	Project string `json:"project"`
	// The epoch the caller's fence for the project holds after the raise: the one it sent.
	Epoch int64 `json:"epoch"`
	// The ids of the live grants of a lower epoch of the caller's account and project that the
	// raise revoked; empty for a retry, which revokes nothing.
	GrantsRevoked []string `json:"grants_revoked"`
	// The ids of the pending requests of a lower epoch of the caller's account and project that
	// the raise ended, each cancelled; empty for a retry.
	RequestsEnded []string `json:"requests_ended"`
	// The ids of the airlock's writes of a lower epoch of the caller's account and project that
	// the raise waited for before it answered (epochfence.Drain): the ones registered when its
	// drain began, each answered by its service or 10 s past its cut by the time the raise
	// answers. A retry names those its first raise left open; empty where there were none.
	WaitedFor []string `json:"waited_for"`
}

// raiseLegionEpoch is POST /v1/legion-epoch/raise: a deployment's Legion daemon, logging in as the
// service BROKER_SERVICE_LOGINS names its account (serviceAuth), raises its account's fence for a
// project to the epoch it leads that project at, which its one Legion-Epoch field line names as
// <project>/<epoch> (epochfence.FromHeader). The account is the caller's ServiceAccount,
// <namespace>/<name> (epochfence.Account), the one every fenced write of the daemon's is checked
// under. The class answers before the handler: 401 for the token, 403 ACCOUNT_NOT_LISTED for an
// account the logins do not name, and 403 PERSON_ACCOUNT for an account BROKER_POD_OPERATORS maps
// to a person (serviceCaller), whose pod raises no fence.
//
// A missing header, two field lines, and a value that is not a project key, a slash and a decimal
// epoch from 1 to 2^63-1 are 400 EPOCH_INPUT, and so is a login whose subject is no ServiceAccount;
// none of them moves a fence. A raise below the account's fence for the project is 409
// STALE_EPOCH, naming the project, the sent epoch and the fence's, and moves nothing. A raise to
// the epoch the fence holds is a retry of one that committed: it moves and revokes nothing, and
// answers 200 as the first did, with no grant or request.
//
// Every other raise moves the fence in one transaction (epochfence.Raise) that also revokes each
// live grant and ends each pending request of a lower epoch of that account and project, with the
// audit rows and grant-log lines a session's own revoke and cancel write, under the actor
// legion-epoch:<project>/<epoch>, and one legion_epoch.raised row.
//
// Then, a retry too, it drains the airlock (epochfence.Drain): it waits for each write the
// airlock registered of a lower epoch of that account and project, on any broker process, until
// each is answered by its service or is 10 s past its cut_by, polling every 250 ms on the
// database's clock. No write of a lower epoch registers or renews its cut once the raise has
// committed, and the airlock cuts each by its own clock 10 s after its last renewal, so the drain
// ends within 21 s of the last of them. A cut write may still have applied at its service: the
// airlock answers it unknown, never fenced. The answer is 200 legionEpochRaised, naming the writes
// it waited for. The raise and its drain work for at most 25 seconds (legionEpochRaiseBound): a
// drain that passes it answers 503 EPOCH_DRAIN_INCOMPLETE, naming the writes still open, with the
// fence already moved, and a retry with the same epoch waits for them again; a raise that passes it
// before its drain is a 500, which a retry repeats safely. A raise or a drain whose caller went
// away first is 503 REQUEST_ENDED, writes no line and is counted cancelled
// (answer.Recorder.NoteCallerEnded), as on every other route. Each raise is logged at Info, naming
// the service, the account, the project, the epoch, what it revoked and ended and how many writes
// it waited for, and a drain that passed the bound at Warn, naming the writes still open.
//
// From the raise's commit on, each of the daemon's five fenced writes that sends a lower epoch of
// the project is refused 409 STALE_EPOCH and writes nothing (readEpoch, writeEpochRefusal): a
// credential request (POST /v1/requests), an enrolment and a revoke (POST /v1/enrollments, DELETE
// /v1/enrollments/{id}), and a pod-session registration and release (POST
// /v1/oauth/exchange/pod-sessions and its release). Each checks the fence in its own transaction,
// so none that read the fence before the raise commits after it.
func (s *server) raiseLegionEpoch(w http.ResponseWriter, r *http.Request, caller machine.ServiceAccount) {
	epoch, err := epochfence.FromHeader(r.Header)
	switch {
	case errors.Is(err, epochfence.ErrInput):
		writeError(w, http.StatusBadRequest, "EPOCH_INPUT", err.Error())
		return
	case epoch == nil:
		writeError(w, http.StatusBadRequest, "EPOCH_INPUT", "a raise names the epoch it raises to in one Legion-Epoch field line of <project>/<epoch>")
		return
	}
	account := epochfence.Account(caller.Subject)
	if account == "" {
		writeError(w, http.StatusBadRequest, "EPOCH_INPUT", fmt.Sprintf("the login %s proved no Kubernetes ServiceAccount, so it holds no Legion epoch fence", caller.Subject))
		return
	}
	ctx, cancel := s.clock.WithTimeout(r.Context(), legionEpochRaiseBound)
	defer cancel()
	raised, err := epochfence.Raise(ctx, s.deps.Machine.Store.Pool, account, *epoch, s.deps.Machine)
	var refusal *epochfence.Refusal
	switch {
	case errors.As(err, &refusal):
		writeError(w, http.StatusConflict, "STALE_EPOCH", refusal.Error())
		return
	case err != nil && errors.Is(r.Context().Err(), context.Canceled):
		answer.FromContext(r.Context()).NoteCallerEnded()
		writeError(w, http.StatusServiceUnavailable, "REQUEST_ENDED", "the request ended before the raise finished; send it again")
		return
	case err != nil:
		writeInternal(w, "raise the Legion epoch", err)
		return
	}
	waited, err := epochfence.Drain(ctx, s.deps.Machine.Store.Pool, account, *epoch, epochfence.Clock{Waits: s.clock})
	var incomplete *epochfence.DrainIncomplete
	switch {
	case errors.As(err, &incomplete):
		slog.Warn("broker: a Legion epoch raise's drain reached its bound with older airlock writes still open", "service", caller.Service, "account", account,
			"project", raised.Project, "epoch", raised.Epoch, "retry", raised.Retry, "open", incomplete.Open)
		writeError(w, http.StatusServiceUnavailable, "EPOCH_DRAIN_INCOMPLETE", incomplete.Error())
		return
	case err != nil && errors.Is(r.Context().Err(), context.Canceled):
		answer.FromContext(r.Context()).NoteCallerEnded()
		writeError(w, http.StatusServiceUnavailable, "REQUEST_ENDED", "the request ended before the drain finished; send it again")
		return
	case err != nil:
		writeInternal(w, "drain the airlock's writes of the older epochs", err)
		return
	}
	slog.Info("broker: raised a Legion epoch", "service", caller.Service, "account", account, "project", raised.Project, "epoch", raised.Epoch,
		"retry", raised.Retry, "grants_revoked", len(raised.GrantsRevoked), "requests_ended", len(raised.RequestsEnded), "waited_for", len(waited))
	writeJSON(w, http.StatusOK, legionEpochRaised{
		Project: raised.Project, Epoch: raised.Epoch,
		GrantsRevoked: nonNil(raised.GrantsRevoked), RequestsEnded: nonNil(raised.RequestsEnded),
		WaitedFor: nonNil(waited),
	})
}

// readEpoch reads a fenced write's Legion-Epoch header (epochfence.FromHeader): nil for none, a
// write served as before. A header that is not one field line of a project key, a slash and a
// decimal epoch from 1 to 2^63-1 (an empty value, two field lines, a comma list, a sign, a larger
// number) is answered 400 EPOCH_INPUT, and readEpoch reports false. Each fenced route reads it
// first, before the account its login proved, so a malformed header is refused whatever login
// sent it.
func readEpoch(w http.ResponseWriter, r *http.Request) (*epochfence.Epoch, bool) {
	epoch, err := epochfence.FromHeader(r.Header)
	if err != nil {
		writeError(w, http.StatusBadRequest, "EPOCH_INPUT", err.Error())
		return nil, false
	}
	return epoch, true
}

// writeEpochRefusal answers a fenced write the fence refused (*epochfence.Refusal) 409 under its
// code, STALE_EPOCH for an epoch below the account's fence for the project and EPOCH_NOT_RAISED for
// one above it or for any epoch where the account holds no fence row for it, each naming the
// project, the sent epoch and the fence's, and reports whether err was one. The write wrote
// nothing. Each code is a literal at its call, which cmd/cipher-refgen reads the codes from.
func writeEpochRefusal(w http.ResponseWriter, err error) bool {
	var refusal *epochfence.Refusal
	if !errors.As(err, &refusal) {
		return false
	}
	if refusal.Code == epochfence.StaleEpoch {
		writeError(w, http.StatusConflict, "STALE_EPOCH", refusal.Error())
	} else {
		writeError(w, http.StatusConflict, "EPOCH_NOT_RAISED", refusal.Error())
	}
	return true
}
