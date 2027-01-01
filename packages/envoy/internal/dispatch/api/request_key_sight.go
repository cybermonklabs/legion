package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

type keptAnswer int

const (
	keptUnstated keptAnswer = iota
	keptIssue
	keptProject
	keptQuestion
	keptNoProject
	keptBroadcast
	keptMarks
	keptCheck
	keptDryRun
	keptRun
	keptAgent
)

// keptAnswers says what the kept success of a write names, for each keyed write whose path names no row of a project
// and whose sight class lets it answer one. keptQuestion names the project that a question was asked of, or none.
// keptNoProject is a write whose answer holds the caller's own things, what the request sent, or rows that every full
// member reads. keptBroadcast is one of these whose refusal names sessions by their titles. keptMarks is one whose request
// names targets that its caller can lose sight of, so each kept answer, a refusal too, goes only to a caller who still
// sees them. keptRun is the caller's own command run, which can be about a project that they no longer see. The path of a
// result names the issue alone, and its check can stand on the issue's parent, in another project: keptCheck names that
// issue, and keptDryRun is the dry run, which doesn't say where its check stands. keptAgent holds what the agent of the
// path said.
var keptAnswers = map[string]keptAnswer{
	"POST /issues":         keptIssue,
	"POST /projects":       keptProject,
	"POST /going-requests": keptQuestion,
	"POST /going-runs":     keptRun,

	"POST /issues/{key}/results":                keptCheck,
	"POST /issues/{key}/results/dry-run":        keptDryRun,
	"POST /issues/{key}/result-carries":         keptCheck,
	"POST /issues/{key}/result-carries/dry-run": keptDryRun,

	"POST /agents/{session_id}/interrupts":     keptAgent,
	"POST /agents/{session_id}/messages":       keptNoProject,
	"POST /broadcasts":                         keptBroadcast,
	"DELETE /credential-grants/{id}":           keptNoProject,
	"POST /credential-grants/{id}/revoke":      keptNoProject,
	"POST /credential-requests/machine-lookup": keptNoProject,
	"POST /credential-requests/{id}/approve":   keptNoProject,
	"POST /credential-requests/{id}/deny":      keptNoProject,
	"POST /credential-requests/{id}/dismiss":   keptNoProject,
	"PUT /credential-requests/{id}/state":      keptNoProject,
	"POST /definitions":                        keptNoProject,
	"POST /deploys":                            keptNoProject,
	"POST /machine-login-lookups":              keptNoProject,
	"POST /me/inbox/dismiss":                   keptNoProject,
	"POST /me/inbox/dismiss-by-type":           keptNoProject,
	"POST /me/inbox/read":                      keptNoProject,
	"POST /me/inbox/read-by-type":              keptNoProject,
	"PATCH /me/marks":                          keptMarks,
	"PATCH /me/marks/{kind}/{id}":              keptMarks,
	"PUT /members/{email}":                     keptNoProject,
	"DELETE /members/{email}":                  keptNoProject,
	"POST /members/{email}/passkey-links":      keptNoProject,
	"DELETE /members/{email}/passkey-set":      keptNoProject,
	"POST /priorities":                         keptNoProject,
	"PATCH /priorities/{id}":                   keptNoProject,
	"DELETE /priorities/{id}":                  keptNoProject,
	"POST /search-records/{id}/opened-hits":    keptNoProject,
	"PUT /settings/delivery":                   keptNoProject,
	"DELETE /settings/new-issue":               keptNoProject,
	"PUT /settings/new-issue":                  keptNoProject,
}

func keptAnswerOf(route core.ApiRoute) keptAnswer {
	names := keptAnswers[route.Method+" "+strings.TrimPrefix(route.Pattern, core.VersionPrefix(route.Version))]
	if names == keptUnstated && apiaccess.SightHoldsNoRow(route.Sight) {
		return keptNoProject
	}
	return names
}

func unstatedKeptAnswers(routes []core.ApiRoute) []string {
	var refused []string
	for _, route := range routes {
		if core.KeyedMethod(route) && !sightReadsPathRow(route.Sight) && keptAnswerOf(route) == keptUnstated {
			refused = append(refused, route.Method+" "+route.Pattern)
		}
	}
	return refused
}

// A lost answer of a write that names an issue or a project passes the rule, since it has no words. A write that answers
// from a record of its own would say them after all.
func recoveredNamingWrites(routes []core.ApiRoute) []string {
	var refused []string
	for _, route := range routes {
		if !core.KeyedMethod(route) {
			continue
		}
		switch keptAnswerOf(route) {
		case keptIssue, keptProject, keptQuestion, keptCheck, keptRun:
			if route.Replay != nil || route.Resumes || route.KeyedFor != nil {
				refused = append(refused, route.Method+" "+route.Pattern)
			}
		}
	}
	return refused
}

var (
	errKeptUnjudged   = errors.New("you may no longer see what it names")
	errKeptForAnother = errors.New("this agent did not write it, and it names no project to judge it by")
)

// The sight gate in front has refused a caller who doesn't see the row of the path, except whoever removed the document
// that it names (ownRemovalFirst), and except where it only marks that row as hidden and leaves the refusal to the handler. There the handler answers the repeat too, in its own words for a
// missing row. An answer to somebody who didn't see the row either goes back as it is, since the kept answer for a row
// that doesn't exist does too, and any difference would tell the two apart. So does a kept 404 of a route whose target
// that gate judges, and of a result: it says only that the row of the path isn't there.
func (s *server) seesKept(w http.ResponseWriter, r *http.Request, mounted core.ApiRoute, route core.KeyedRoute, held core.HeldRequestKey) bool {
	names, refused := keptAnswerOf(mounted), held.Status != nil && !held.Succeeded()
	if names == keptMarks && !(&apiinbox.Server{Server: s.Server}).SeesMarked(&core.ReplayedRefusal{ResponseWriter: w, Hidden: true}, r) {
		return false
	}
	missing := (&apiaccess.Server{Server: s.Server}).MissingTargetAnswer(mounted)
	if missing != nil && !held.AnsweredBeforeReadCheck && hidesPathTarget(r) {
		if prepared := preparedKeyedRequestOf(r); prepared != nil && prepared.handler != nil {
			missing = prepared.handler
		}
		missing(&core.ReplayedRefusal{ResponseWriter: w, Hidden: true}, r)
		return false
	}
	ofResult := names == keptCheck || names == keptDryRun
	notThere := (missing != nil || ofResult) && held.Status != nil && *held.Status == http.StatusNotFound
	var err error
	switch {
	case notThere, route.JudgesStoredSuccess(held):
	case ofResult && (refused || names == keptDryRun):
		err = s.refuseUnplacedCheck(r)
	case sightReadsPathRow(mounted.Sight) && (refused || names == keptUnstated):
	default:
		err = s.refuseKept(r, names, held)
	}
	switch {
	case err == nil:
		return true
	case !errors.Is(err, errKeptUnjudged) && !errors.Is(err, errKeptForAnother):
		if refused := (*apicode.Refused)(nil); errors.As(err, &refused) && refused.Code == apicode.GoingRunNotFound {
			w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
		}
		s.WriteHandlerError(w, r, err)
	case held.Status == nil:
		s.writeKeyCommitted(w, r, route, r.Header.Get(contracts.IdempotencyKeyHeader), held)
	case held.Succeeded() && !held.Committed && names != keptDryRun:
		s.RefuseAnswerSaying(w, r, route, held, fmt.Sprintf("Dispatch ran this request and answered %d, but that answer is not replayed, since %s: "+
			"the request stored nothing in Dispatch and may have acted elsewhere, as a stop of an agent's turn does, so check that before you send it again under a new %s",
			*held.Status, err, contracts.IdempotencyKeyHeader))
	default:
		s.RefuseAnswerNotKept(w, r, route, held, err.Error())
	}
	return false
}

func hidesPathTarget(r *http.Request) bool {
	return access.HidesID(r.Context(), r.PathValue("id")) || access.HidesIssue(r.Context(), r.PathValue("key"))
}

// A refusal can name what its caller saw then, such as a parent or an agent, so it goes back to whoever got it.
// A lost answer has no words to hold back (recoveredNamingWrites).
func (s *server) refuseKept(r *http.Request, names keptAnswer, held core.HeldRequestKey) error {
	refused := held.Status != nil && !held.Succeeded()
	if refused && names == keptBroadcast {
		return s.refuseTitles(r)
	}
	if names == keptNoProject || names == keptBroadcast || names == keptMarks || names == keptRun || names == keptAgent || refused {
		if err := s.refuseOtherWriter(r, held); err != nil || refused {
			return err
		}
		switch {
		case names == keptRun && held.StoredSuccess() != nil:
			return (&apigoing.Server{Server: s.Server}).RequireStartedRun(r, held.Response)
		case names == keptAgent:
			return s.refuseUnseenAgent(r)
		}
		return nil
	}
	ctx := r.Context()
	if !core.ViewerHidesRows(ctx) {
		return nil
	}
	if names == keptUnstated {
		return errKeptUnjudged
	}
	stored := held.StoredSuccess()
	if stored == nil {
		return nil
	}
	if names == keptCheck {
		seen, err := (&apiissues.Server{Server: s.Server}).SeesTheCheckOf(ctx, stored)
		if err == nil && !seen {
			err = errKeptUnjudged
		}
		return err
	}
	var named struct {
		Key     string `json:"key"`
		Project string `json:"project"`
	}
	if err := json.Unmarshal(stored, &named); err != nil {
		return errKeptUnjudged
	}
	project := named.Key
	switch names {
	case keptIssue:
		if named.Key == "" {
			return errKeptUnjudged
		}
		seen, err := core.SeenIssueKeys(ctx, s.Deps.Store.Pool, []string{named.Key})
		if err == nil && len(seen) == 0 {
			err = pgx.ErrNoRows
		}
		return err
	case keptQuestion:
		if named.Project == "" {
			return s.refuseOtherWriter(r, held)
		}
		// A private project's daemon asks by its list, so its repeat is judged by it too, whoever its person is.
		if err := s.holdOwnListedProject(r); err != nil {
			return err
		}
		project = named.Project
	}
	if project == "" {
		return errKeptUnjudged
	}
	if !core.ProjectSeen(ctx)(project) {
		return core.ErrProjectNotFound()
	}
	return nil
}

func (s *server) refuseUnseenAgent(r *http.Request) error {
	session, problem := core.AgentStreamSessionID(r.PathValue("session_id"))
	if problem != "" {
		return errKeptUnjudged
	}
	seen, err := s.SeesAgent(r.Context(), session)
	if err == nil && !seen {
		err = errKeptUnjudged
	}
	return err
}

// The code of a refused result alone tells what kind of check its request named, and the answer of a dry run tells that
// there is one. That check can stand on a parent that the caller doesn't see, and neither says where it stands.
func (s *server) refuseUnplacedCheck(r *http.Request) error {
	misses, err := core.CallerMissesProject(r.Context(), s.Deps.Store.Pool)
	if misses {
		return errKeptUnjudged
	}
	return err
}

// Nobody can tell from a kept refusal which of the sessions that it names by title its caller still sees. A refusal wrote
// nothing, so its caller can send the request again under a new key.
func (s *server) refuseTitles(r *http.Request) error {
	caller, _, admitted := core.AdmittedCallerOf(r)
	if !admitted {
		return core.ErrNoAdmittedCaller
	}
	_, hides, err := s.ViewerHidingRows(r, caller)
	if hides {
		return errKeptUnjudged
	}
	return err
}

// Every agent of a person shares the person's keys, and nobody can tell from such an answer which project its words are
// about. So it goes to the person at their own sign-in, and to an agent only if the agent itself wrote it. A service, a
// CI run and a delegated session have keys of their own (requestKeyLogin). A personal token can name any session as the
// charged one, so that one counts only where the answer holds no mark.
func (s *server) refuseOtherWriter(r *http.Request, held core.HeldRequestKey) error {
	caller, _, admitted := core.AdmittedCallerOf(r)
	if !admitted || caller.Credential == nil || access.AtOwnSignIn(caller) || caller.Credential.Delegated || caller.Owner == nil {
		return nil
	}
	if writer := access.WriterMark(caller); writer != "" && (writer == held.Writer || held.Writer == "" && writer == "session "+held.ChargedSession) {
		return nil
	}
	_, hides, err := s.ViewerHidingRows(r, caller)
	if hides {
		return errKeptForAnother
	}
	return err
}
