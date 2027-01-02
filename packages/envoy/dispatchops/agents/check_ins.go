package agents

import (
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var ListCheckIns = routing.Declare(Operations, routing.Operation[CheckInsInput, CheckInsAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/agents/{session_id}/check-ins",
		Description: "The check-ins that name the session the path names and are not removed, the oldest first: each one's " +
			"issue_key, thread_id and thread_url (dispatch://<issue_key>/comment/<thread_id>), state (active or paused), " +
			"issue_open, interval_hours, the check-in's prompt and next_due_at, which is null while the check-in is paused or " +
			"its issue is closed. now is Dispatch's check-in clock at the read: the session waits next_due_at - now " +
			"and then records with POST /api/v2/issues/{key}/check-in/reminders, using issue_key in the path and id " +
			"as check_in_id in the body. The list includes only check-ins of issues the credential can read. Under a " +
			"bearer credential, for the session itself alone: a credential that proves another session and a person's " +
			"cookie are 403 SESSION_SCOPE. A credential that proves no session reads as the session the path names and is 403 SESSION_SCOPE where session= " +
			"names another. To such a credential, a session that Dispatch's records place in a private project the caller may " +
			"not read answers an empty list, as a session with no check-in does, unless a secrets-broker token proved that " +
			"session last for the caller's own person. Where the credential proves the " +
			"session, a session= that names another is 403 ACTOR_SESSION_MISMATCH. A session_id that is no session id " +
			"is 400 INVALID_SESSION_ID.",
	},
	Policy: routing.Policy{
		Versions:  routing.OnlyV2,
		Resource:  "check-ins",
		Kind:      routing.KindReport,
		Caller:    routing.Caller{Kind: routing.CallerNamedSession, NativeSessionID: true},
		Sight:     routing.SightOwn,
		Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		NoCommand: "program-only:check-ins",
		Refusals: []apicode.Refusal{
			sessionIDMalformed,
			{Condition: apicode.CheckInsNotTheSession, Code: apicode.SessionScope},
			actingSessionMismatch,
		},
	},
})

type CheckInsInput struct {
	routing.Chain
	SessionID string `path:"session_id"`
}

type CheckInsAnswer struct{ Body SessionCheckInsView }

type SessionCheckInView struct {
	ID            string     `json:"id"`
	IssueKey      string     `json:"issue_key"`
	ThreadID      string     `json:"thread_id" description:"The first comment of the thread."`
	ThreadURL     string     `json:"thread_url" description:"dispatch://<issue_key>/comment/<thread_id>, the thread the session answers in."`
	State         string     `json:"state" enum:"active,paused"`
	IssueOpen     bool       `json:"issue_open"`
	IntervalHours int        `json:"interval_hours" enum:"1,2,4,12,24"`
	Prompt        string     `json:"prompt"`
	NextDueAt     *time.Time `json:"next_due_at" description:"Null while the check-in is paused or its issue is closed."`
}

type SessionCheckInsView struct {
	Now      time.Time            `json:"now" description:"Dispatch's check-in clock at the read: wait next_due_at - now, not a time of your own clock."`
	CheckIns []SessionCheckInView `json:"check_ins" nullable:"false"`
}
