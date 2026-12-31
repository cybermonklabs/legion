package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type keptAnswer int

const (
	keptUnstated keptAnswer = iota
	keptIssue
	keptProject
	keptQuestion
	keptNoProject
)

// keptAnswers says what the kept success of a write names, for each keyed write whose path names no row of a project
// and whose sight class lets it answer one. keptQuestion names the project that a question was asked of, or none.
// keptNoProject is a write whose answer holds the caller's own things, what the request sent, or rows that every full
// member reads.
var keptAnswers = map[string]keptAnswer{
	"POST /issues":         keptIssue,
	"POST /projects":       keptProject,
	"POST /going-requests": keptQuestion,

	"POST /agents/{session_id}/interrupts":     keptNoProject,
	"POST /agents/{session_id}/messages":       keptNoProject,
	"POST /broadcasts":                         keptNoProject,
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
	"PATCH /me/marks":                          keptNoProject,
	"PATCH /me/marks/{kind}/{id}":              keptNoProject,
	"PUT /members/{email}":                     keptNoProject,
	"POST /priorities":                         keptNoProject,
	"PATCH /priorities/{id}":                   keptNoProject,
	"DELETE /priorities/{id}":                  keptNoProject,
	"POST /search-records/{id}/opened-hits":    keptNoProject,
	"PUT /settings/delivery":                   keptNoProject,
	"DELETE /settings/new-issue":               keptNoProject,
	"PUT /settings/new-issue":                  keptNoProject,
}

func keptAnswerOf(route core.ApiRoute) keptAnswer {
	if sightHoldsNoRow(route.Sight) {
		return keptNoProject
	}
	return keptAnswers[route.Method+" "+strings.TrimPrefix(route.Pattern, core.VersionPrefix(route.Version))]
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

var (
	errKeptUnjudged       = errors.New("you may no longer see what it names")
	errKeptByOtherSession = errors.New("another agent of this person wrote it, and this token lists its projects")
)

// The sight gate in front has refused a caller who doesn't see the row of the path, except where it only marks that row
// as hidden and leaves the refusal to the handler, which a repeat doesn't reach.
func (s *server) seesKept(mounted core.ApiRoute) func(http.ResponseWriter, *http.Request, core.KeyedRoute, core.HeldRequestKey) bool {
	missing := s.missingTargetAnswer(mounted)
	names, gated := keptAnswerOf(mounted), sightReadsPathRow(mounted.Sight)
	return func(w http.ResponseWriter, r *http.Request, route core.KeyedRoute, held core.HeldRequestKey) bool {
		if missing != nil && (access.HidesID(r.Context(), r.PathValue("id")) || access.HidesIssue(r.Context(), r.PathValue("key"))) {
			missing(w, r)
			return false
		}
		if gated {
			return true
		}
		err := s.refuseKept(r, names, held)
		switch {
		case err == nil:
			return true
		case !errors.Is(err, errKeptUnjudged) && !errors.Is(err, errKeptByOtherSession):
			s.WriteHandlerError(w, r, err)
		case held.Status == nil:
			s.writeKeyCommitted(w, r, route, r.Header.Get(contracts.IdempotencyKeyHeader), held)
		default:
			s.RefuseAnswerNotKept(w, r, route, held, err.Error())
		}
		return false
	}
}

// A lost answer has no words to hold back, and the writes that name something have no other way to their answer.
func (s *server) refuseKept(r *http.Request, names keptAnswer, held core.HeldRequestKey) error {
	if names == keptNoProject {
		return s.refuseOtherSession(r, held)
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
			return s.refuseOtherSession(r, held)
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

// Every agent of a person shares the person's keys, and nobody can tell from such an answer which project its words are
// about.
func (s *server) refuseOtherSession(r *http.Request, held core.HeldRequestKey) error {
	caller, _, admitted := core.AdmittedCallerOf(r)
	if !admitted || caller.Credential == nil || len(caller.Credential.Projects) == 0 {
		return nil
	}
	if writer := keyWriter(caller.Credential); writer != "" && (writer == held.Writer || writer == "session "+held.ChargedSession) {
		return nil
	}
	viewer, err := s.RequestViewer(core.RequestWithViewer(r, caller).Context())
	if err == nil && !access.SeesEveryRow(viewer) {
		err = errKeptByOtherSession
	}
	return err
}
