package api

import (
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// The two reasons a CI head read is unread (ciHeadV2.Unread): the copy has no row of the head, or
// it has the head's row and no revision of it.
const (
	ciHeadAbsent  = "absent"
	ciHeadNotHeld = "not_held"
)

// ciHeadV2 is GET /api/v2/ci/heads/{owner}/{repo}/{sha}'s answer: what Dispatch's copy of intake's
// CI evidence holds of one commit of one repository, keyed as the copy keys it (delivery.CIHeadOf).
// Held is whether a revision of the head has been applied. A head that is not held is unread, for
// the reason Unread names, and its revision, its time, its flags, its checks and its statuses are
// null: unknown, never false or none. A held head's Settled is intake's: every check of the record
// had finished and its settlement was ready at that revision, so a head that is not settled may
// have every check finished and its settlement pending. Complete says a whole read of GitHub made
// that revision, so a head that is not complete may lack a run or a status GitHub has.
//
// RevisionAt is when intake's revisions stream stored the newest revision the copy applied, the
// message's JetStream time, since a revision carries no time of its own. Intake made the revision
// at or before then, so the evidence is at least that old, and it is not proven current: the copy
// applies a revision only as it arrives, and its backfill asks intake only for an enrolled head
// that holds no revision, so a revision that never reached the copy leaves an older one standing.
type ciHeadV2 struct {
	Repo       string           `json:"repo"`
	SHA        string           `json:"sha"`
	Held       bool             `json:"held"`
	Unread     *string          `json:"unread" enum:"absent,not_held"`
	Revision   *int64           `json:"revision"`
	RevisionAt *time.Time       `json:"revision_at"`
	Settled    *bool            `json:"settled"`
	Complete   *bool            `json:"complete"`
	Checks     []ciHeadCheckV2  `json:"checks"`
	Statuses   []ciHeadStatusV2 `json:"statuses"`
}

// ciHeadCheckV2 is one check run the copy holds of a head: GitHub's check-run id, which a re-run
// of the check replaces with a higher one, the App that made it, and the fields GitHub gave it, each
// null where GitHub gave none. CheckSuiteID is GitHub's id of the run's check suite, which names no
// workflow. Unresolved says two completed observations of the run differ and no read of GitHub has
// settled them, and Revision is the revision of the head that wrote the run. The run's output text
// is left out.
type ciHeadCheckV2 struct {
	Name          string     `json:"name"`
	AppID         int64      `json:"app_id"`
	AppSlug       *string    `json:"app_slug"`
	CheckRunID    int64      `json:"check_run_id"`
	CheckSuiteID  *int64     `json:"check_suite_id"`
	WorkflowEvent *string    `json:"workflow_event"`
	Status        string     `json:"status"`
	Conclusion    *string    `json:"conclusion"`
	StartedAt     *time.Time `json:"started_at"`
	CompletedAt   *time.Time `json:"completed_at"`
	URL           *string    `json:"url"`
	Unresolved    bool       `json:"unresolved"`
	Revision      int64      `json:"revision"`
}

// ciHeadStatusV2 is one commit status the copy holds of a head, the newest of its context by the
// contract's order (GitHub's created_at, then its id): its state, its target URL and creator, each
// null where GitHub gave none, GitHub's time of it, and the revision of the head that wrote it. Its
// description, text the status's creator wrote, is left out.
type ciHeadStatusV2 struct {
	Context      string    `json:"context"`
	State        string    `json:"state"`
	TargetURL    *string   `json:"target_url"`
	CreatedAt    time.Time `json:"created_at"`
	CreatorLogin *string   `json:"creator_login"`
	CreatorID    *int64    `json:"creator_id"`
	Revision     int64     `json:"revision"`
}

// getCIHead answers what the copy holds of the path's head, read from the copy alone in one
// statement (delivery.ReadCIHead): it asks GitHub and intake nothing, writes nothing and enrolls no
// head, so a head the copy lacks is answered unread and no backfill is asked for it. The path's
// repository is held to the names GitHub allows (githubRepoPath), and its commit to a whole SHA,
// since the copy keys a head by its whole SHA.
func (s *server) getCIHead(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	owner, name, err := githubRepoPath(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	sha := r.PathValue("sha")
	if !resultCommitSHA.MatchString(sha) {
		writeError(w, r, apicode.InvalidCommit, fmt.Sprintf("the path's commit must be a full commit SHA, 40 lowercase hex characters (got %q)", sha))
		return
	}
	head := delivery.CIHeadOf(owner+"/"+name, sha)
	copied, err := delivery.ReadCIHead(r.Context(), s.deps.Store.Pool, head)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, ciHeadAnswer(head, copied))
}

// ciHeadAnswer is what the copy holds of head, copied, as GET /api/v2/ci/heads answers it.
func ciHeadAnswer(head delivery.CIHead, copied delivery.WholeCopiedHead) ciHeadV2 {
	answer := ciHeadV2{Repo: head.Repo, SHA: head.HeadSHA, Held: copied.Held}
	switch {
	case !copied.Known:
		answer.Unread = new(ciHeadAbsent)
		return answer
	case !copied.Held:
		answer.Unread = new(ciHeadNotHeld)
		return answer
	}
	answer.Revision, answer.Settled, answer.Complete = &copied.Revision, &copied.Settled, &copied.Complete
	answer.RevisionAt = timeOrNull(copied.RevisionAt)
	answer.Checks = make([]ciHeadCheckV2, len(copied.Checks))
	for i, check := range copied.Checks {
		answer.Checks[i] = ciHeadCheckV2{
			Name: check.Name, AppID: check.AppID, AppSlug: textOrNull(check.AppSlug), CheckRunID: check.ID,
			CheckSuiteID: idOrNull(check.CheckSuiteID), WorkflowEvent: textOrNull(check.WorkflowEvent),
			Status: string(check.Status), Conclusion: textOrNull(string(check.Conclusion)),
			StartedAt: timeOrNull(check.StartedAt), CompletedAt: timeOrNull(check.CompletedAt), URL: textOrNull(check.URL),
			Unresolved: check.Unresolved, Revision: check.Revision,
		}
	}
	answer.Statuses = make([]ciHeadStatusV2, len(copied.Statuses))
	for i, status := range copied.Statuses {
		answer.Statuses[i] = ciHeadStatusV2{
			Context: status.Context, State: string(status.State), TargetURL: textOrNull(status.TargetURL),
			CreatedAt: status.CreatedAt.UTC(), CreatorLogin: textOrNull(status.CreatorLogin),
			CreatorID: idOrNull(status.CreatorID), Revision: status.Revision,
		}
	}
	return answer
}

// idOrNull and timeOrNull are an id or a time the copy stores as GitHub's empty value, 0 or the
// zero time, answered as null: GitHub gave no value of it.
func idOrNull(id int64) *int64 {
	if id == 0 {
		return nil
	}
	return &id
}

func timeOrNull(at time.Time) *time.Time {
	if at.IsZero() {
		return nil
	}
	at = at.UTC()
	return &at
}
