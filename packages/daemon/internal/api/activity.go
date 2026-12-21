package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// activity is a live role's session reporting what it is doing, after each of its turns and
// whenever the report's content changes, so the idle rule can decide whether the
// session's pod may be released. The report is written onto the claim's row alone
// (store.Store.PutClaimActivity), where a machine's own write never carries it and a launch's
// write clears it, and where a report older than the one recorded is dropped rather than written.
// It is written onto the launch whose secret authenticated it — the generation read with the
// capability check — and nowhere else.
//
// The report of a claim whose recorded plugin contract is not this daemon's and which a relaunch
// can move onto the current one (supervise.StaleRefusesCalls), in a turn or not, is handed to the
// claim's machine (supervise.RequestActivity, storeStaleActivity), which writes it in the order of
// its own decisions and fences it by its launch and then its session (supervise's
// recordActivity), and nothing else. The automatic refresh of such a claim waits for the work its
// process reported (supervise.ReplacementHold), so this report is how the end of that work reaches
// the refresh: once it says nothing of the process's own runs, the route raises the claim's refresh
// (Options.RaiseStaleRefresh, trigger `activity`) before it answers, whatever the claim's turn
// state, and reads nothing of the claim after the machine's decision. The daemon raises it only for
// a claim its stale-plugin lane takes by the lane's own rule, so a claim the lane leaves to another
// replacement is raised nothing. It posts the claim's machine a StalePlugin, which the machine
// decides on its own feed: a claim in a turn has its refresh held for that turn's end, and an idle
// one is replaced where nothing it reported runs. So nothing is relaunched inside this request,
// and a refresh the daemon does not raise is left to the next sweep. Every other claim's report
// is written by the route directly (storeActivity) and raises nothing, since it decides nothing
// about the claim.
//
// The rule asks whether the claim's launch installs a plugin only of a claim its cheap terms find
// stale, under the request's own context, and that read can fail: it can read the plan of the
// claim's issue. A read that fails judges the claim as one whose launch installs a plugin, as the
// registration's refusal of a role outside Legion's six does (refusedDeploymentRole): its report
// goes to the machine, which writes any live claim's report in the order of its decisions and
// fences it by its session. Nothing is raised on it, since a read that failed decides nothing: the
// lane's next sweep reads the rule again (refreshStalePlugins). One Warn line names the claim and
// the read's error, unless the caller hung up.
//
// A retired claim answers 409 CLAIM_RETIRED, even after its machine has left memory. Retirement
// clears the capability, so after authentication fails the machine's state decides the refusal,
// or the stored claim does when no machine exists. Other unknown claims and wrong secrets answer
// claim.InvalidSecret, as does a stale claim's report of another session than the claim's or of a
// launch the claim has left. It refuses a blank field with the field's name, and a body it cannot
// decode with 400, from a stale claim as from any other. It answers 204, for a report written and
// for one dropped as older, as ready and exit do. A relaunch can move the claim on after the check,
// while the report is on its way to the store, and what the report is answered then depends on
// when the store's statement began (store.Store.PutClaimActivity). One that began after the launch's write
// committed finds no row at its launch and is refused with claim.InvalidSecret too, since its
// secret was that launch's. One whose update waited behind the row lock that write held writes
// nothing, since the update checks the generation again against the row the launch committed, and
// answers 204, since the store answers from the row as the statement found it. Neither is written
// onto the new launch. A report the daemon cannot write is a 500 the session's next one replaces:
// a claim with no report after its last turn is never released, so nothing lost here costs
// anything but a release.
func (s *server) activity(w http.ResponseWriter, r *http.Request) {
	var req claim.ActivityRequest
	if !s.readBody(w, r, &req, nil) {
		return
	}
	if !s.requireFields(w, r,
		field{"claimToken", string(req.ClaimToken)}, field{"sessionId", req.SessionID}, field{"secret", req.Secret},
	) {
		s.log.Warn("api: refused a session activity report", "claim", req.ClaimToken, "session", req.SessionID, "reason", "a required field is missing")
		return
	}
	if req.Activity.At.IsZero() {
		s.log.Warn("api: refused a session activity report", "claim", req.ClaimToken, "session", req.SessionID, "reason", "activity.at is required")
		s.refuse(w, r, http.StatusBadRequest, "activity.at is required")
		return
	}
	m, held, ok := s.authenticated(req.ClaimToken, req.Secret)
	if !ok {
		reason := s.refuseReportClaim(w, r, req.ClaimToken)
		s.log.Warn("api: refused a session activity report", "claim", req.ClaimToken, "session", req.SessionID, "reason", reason)
		return
	}
	stale, err := supervise.StaleRefusesCalls(r.Context(), held, DaemonAPIVersion(), s.pluginRelaunchable, s.noPluginInstall)
	readFailed := err != nil
	if readFailed {
		if r.Context().Err() == nil {
			s.log.Warn("api: the read of whether this claim's launch installs a plugin failed, so its activity report goes to its machine as a stale claim's and raises no refresh",
				"claim", req.ClaimToken, "pluginContract", held.PluginContract, "daemonApiVersion", DaemonAPIVersion(), "error", err)
		}
		stale = true
	}
	if stale {
		if !s.storeStaleActivity(w, r, m, held.Generation, req) {
			return
		}
		if !readFailed && !req.Activity.BackgroundWork.Running && s.raiseStaleRefresh != nil {
			s.raiseStaleRefresh(r.Context(), req.ClaimToken, "activity")
		}
	} else if !s.storeActivity(w, r, held.Generation, req) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// storeActivity writes req's report onto launch generation of its claim through the store
// (Options.ClaimActivity) and reports whether the store held the claim at that launch, having
// answered the refusal where it did not or where the write failed.
func (s *server) storeActivity(w http.ResponseWriter, r *http.Request, generation uint64, req claim.ActivityRequest) bool {
	if s.claimActivity == nil {
		s.log.Warn("api: refused a session activity report", "claim", req.ClaimToken, "session", req.SessionID, "reason", "the daemon has no store to record session activity in")
		s.refuse(w, r, http.StatusInternalServerError, "the daemon has no store to record session activity in")
		return false
	}
	known, err := s.claimActivity.PutClaimActivity(r.Context(), req.ClaimToken, generation, req.Activity)
	if err != nil {
		s.logRequestFailure(r, err, "api: a session's activity report was not recorded", "claim", req.ClaimToken,
			"session", req.SessionID)
		s.refuse(w, r, http.StatusInternalServerError, "record session activity: "+err.Error())
		return false
	}
	if !known {
		s.log.Warn("api: refused a session activity report", "claim", req.ClaimToken, "session", req.SessionID, "reason", claim.InvalidSecret.Message)
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
		return false
	}
	return true
}

// storeStaleActivity hands req's report to m, the machine of a claim on another plugin contract,
// at launch generation (supervise.RequestActivity), and reports whether the machine wrote it or
// dropped it as older than the one the claim's row holds, having answered the refusal otherwise:
// claim.InvalidSecret for a report the machine's fence finds of another session or of a launch the
// claim has left, or one the store no longer holds at that launch, and the machine's own answer
// for anything else, a 500 for a write the store refused among them (claimFailure). The decision is
// the machine's and runs to its end, behind any decision the machine is in, whether or not the
// caller is still there (decision).
func (s *server) storeStaleActivity(w http.ResponseWriter, r *http.Request, m *supervise.Machine, generation uint64, req claim.ActivityRequest) bool {
	ctx, decided := s.decision(r, req.ClaimToken)
	defer decided()
	err := m.Handle(ctx, supervise.RequestActivity{
		Claim: req.ClaimToken, Generation: generation, Session: req.SessionID, Activity: req.Activity,
	})
	switch {
	case err == nil:
		return true
	case errors.Is(err, claim.InvalidSecret):
		s.log.Warn("api: refused a session activity report", "claim", req.ClaimToken, "session", req.SessionID, "reason", claim.InvalidSecret.Message)
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
	default:
		s.claimFailure(w, r, "activity", req.ClaimToken, err)
	}
	return false
}
