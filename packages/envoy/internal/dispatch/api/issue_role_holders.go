package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

// An issue's role holders are the sessions that hold each of its Legion roles, held by session with
// the claim each holds its role by (issue_role_session_holders, migration
// 20261203183106_issue_role_holders_by_session). The v1-shaped routes fold that authoritative set
// to one session per role. A stored copy of the fold (issue_role_holders) remains for older servers,
// which still read it during a roll.
// Two sessions can hold one role. The Legion daemon is the one party that gives a session a role.
// It publishes the set here: when a claim readies, when a claim ends and at each boot. A claim whose idle pod the daemon
// released, or that a project pause's stop suspended, keeps its session and its role, so its
// session stays in the set until the claim ends (packages/daemon's supervise.HoldsRole).
//
// Only a Legion daemon that writes the issue's records publishes its set (isIssueDaemon). The
// actor must name the session of the issue's project's daemon, legion-daemon:<project>, on the
// daemon's own broker token, which holds legion-status and proves that session, or on a bearer
// that proves no session of its own and acts for no person, such as the shared token, which names
// that session in the body (bearerSessionActor); or the session of another project's daemon that
// the request's broker token proves while it holds legion-status and names that project. The
// route refuses any other actor with 403 ROLE_HOLDER_FORBIDDEN before it opens a transaction. A
// credential that acts for a person, a personal token among them, is refused so whatever session
// it names. The project's proven_sessions setting refuses the unproven actor with 403
// ROLE_HOLDER_NOT_PROVEN.
//
// Proof of the publisher belongs to each by-session row. The one-per-role fold cannot tell whether
// a second holder of a role was proved, and its legacy daemon_proven column is not authoritative.
//
// A claim ends when the daemon retires it, fails it or suspends it by any source but the idle
// release. The session of an ended claim leaves the set only when the daemon's next publication
// lands, and until then its row stays. The process of a failed or a suspended claim can still run
// during that window: the daemon lets go of a process whose stop the runtime refused. Such a
// process keeps the pane's bearer, and its session keeps its role, until the publication lands.
// A released claim has not ended: its session holds its role through the release, so a process of
// it whose stop the runtime refused writes as that session in its role, as the resumed agent
// will. The daemon queues the publication in the transaction of each claim write that changes the
// session holding a role, so an end whose claim write failed with an error that the daemon owes
// is published when the daemon makes that write again at the claim's next decision. An end whose
// claim write the store refused is not made, whatever the end is: a suspension, a stop, a failure,
// or a stop's retirement of its round's ask. The daemon reads the claim again from its store and
// builds its memory of the claim again over that row, so its memory and its store both hold the
// claim live, the set follows them, and the session stays listed (packages/daemon's
// fault.ClaimWrite and supervise.settleRefusal).
//
// Each write replaces the issue's whole set under the issue's owner lock (store.LockOwner), which
// a second write of the same issue waits for, so the stored set is always one whole set, and each
// write answers the set that it stored. Two writes of one issue at once that name no revision store
// the set of the one that finishes last. The daemon sends one write of an issue at a time: its
// outbox holds one role_holders_publish row per issue, and a lane runs its issue's rows one at a
// time (packages/daemon's internal/daemon/outbox_lanes.go, the lanes' comment).
//
// The fold has a revision (issueRoleHolders.Revision), which the /api/v1 and role-holder-set routes
// answer. A role-holder write of this build raises it by one, itself, where the fold it answers
// changes a pair (putIssueRoleHoldersFrom). The triggers on issue_role_holders and
// issue_role_session_holders raise it by one for each other transaction that changes a pair of
// either table, the writes of the builds before this one included (migrations
// 20261202231036_issue_role_holder_revisions and 20261222211500_issue_role_session_holder_revisions);
// the /api/v1 route of the build before this one deletes and inserts every pair at each
// publication, so its publication of the stored pairs raises it too. A write of those two routes
// may name expected_revision, the revision of the fold it replaces: a stored fold at another
// revision answers 409 ROLE_HOLDERS_CHANGED and changes nothing (putIssueRoleHoldersFrom). So a
// writer that reads the set, decides, and writes loses no change of the fold made between its read
// and its write. A write of this build that keeps every pair of the fold (such as a change of
// a claim alone, or a repair of the copy in issue_role_holders that a roll left behind the
// by-session set, migration 20261203183106_issue_role_holders_by_session) leaves the revision, so a
// later write of those two routes that names it replaces that write's set with no refusal. The
// daemon names none.
//
// Each write that changes the fold appends one issue event, issue.role_holders_changed
// (issueRoleHoldersChange), in the transaction that stores the set: the fold before the write and
// the fold it stored, each in the order the v1 routes answer, as the daemon's session and at the
// time of the write, which is the event's own time. So the issue's event log says which session
// held each role at a past time, which the fold alone cannot: a reader that judges a comment by the
// role its author held when it wrote it, such as a review gate that counts an approval of a
// parent's architect, reads the newest such event at or before that comment. The log starts at the
// release that writes the event: a change made before it has no event. A write that leaves the fold
// as it stands, as the daemon's publication at each boot does, appends nothing, so a republication
// that does not change the fold moves no issue's sequence or activity feed. The event is quiet (events.Quiet), since it is the
// daemon's own record of what it did: it wakes nobody, and the daemon's intake reads no fact from
// it (packages/daemon's intake.decodeDispatchEvent passes over a type it does not act on). It
// moves the issue's sequence, as every issue event does, so a fenced daemon write that read the
// issue before it is refused ISSUE_CHANGED and read again (packages/daemon's
// dispatch.HTTPClient.SetStatusAt). The write takes a closed issue, because the tester's production
// check runs after the close.

// issueRoleHoldersChange is the payload of issue.role_holders_changed: the issue, the fold this
// write stored and the fold it replaced, each pair with the time Dispatch first stored it.
type issueRoleHoldersChange struct {
	Key             string                  `json:"key"`
	Holders         []issueRoleHolderRecord `json:"holders"`
	PreviousHolders []issueRoleHolderRecord `json:"previous_holders"`
}

// sameRoleHolders reports whether two stored sets, each in workflow order, name the same pairs.
// A pair that did not change keeps its recorded time, so the pairs alone decide.
func sameRoleHolders(a, b []issueRoleHolderRecord) bool {
	return slices.EqualFunc(a, b, func(x, y issueRoleHolderRecord) bool {
		return x.Role == y.Role && x.Session == y.Session
	})
}

// issueRoleHolder is one pair of a /api/v1 publication: a role of the issue and the session that
// holds it. The v1 shape names no claim and no works_step; those live on the /api/v2 set alone
// (issueRoleHolderSetEntry). A role is one of Legion's six, a deployment role or an issue-plan role.
type issueRoleHolder struct {
	Role    string `json:"role" required:"true" pattern:"^[a-z][a-z0-9-]{0,31}$"`
	Session string `json:"session" required:"true"`
}

// issueRoleHolderRecord is one stored pair the /api/v1 and role-holder-set routes answer, with the
// time Dispatch first stored it. A publication that names the same pair again keeps that time. It
// names no claim and no works_step, so a deployed consumer that validates the answer with
// z.strictObject takes it; those live on the /api/v2 set alone (issueRoleHolderSetRecord).
type issueRoleHolderRecord struct {
	Role       string    `json:"role" pattern:"^[a-z][a-z0-9-]{0,31}$"`
	Session    string    `json:"session"`
	RecordedAt time.Time `json:"recorded_at"`
}

// issueRoleHolders is the stored set the /api/v1 and role-holder-set routes answer: the issue and its holders, one
// session per role, Legion's six in the order of legionclaim.Roles, the order of the default steps,
// then every other role by name, including deployment and issue-plan roles. No holder answers [].
// Revision is the fold's revision (issue_role_holder_revisions, migration
// 20261202231036_issue_role_holder_revisions): 0 for a fold that no transaction changed since that
// migration, one more for each write of this build that changed a pair of the fold it answers
// (putIssueRoleHoldersFrom), and one more for each other transaction that changed a pair of
// issue_role_holders or issue_role_session_holders, whose triggers count it. The release before
// this one's /api/v1 route deletes and inserts the whole set at each publication, so its
// publication of the stored pairs raises it too.
type issueRoleHolders struct {
	Issue    string                  `json:"issue"`
	Holders  []issueRoleHolderRecord `json:"holders"`
	Revision int64                   `json:"revision" minimum:"0"`
}

// issueRoleHoldersInput is the body the /api/v1/issues/{key}/role-holders and the role-holder-set PUTs take. Holders is the
// issue's whole set, one entry per role. It is required, and a pointer, so a body that names no
// list is refused rather than read as the empty one: a malformed publication cannot clear the roles
// of an issue, while an explicit [] is the publication of an issue where no session holds a role.
// ExpectedRevision is the revision of the fold the write replaces, as a read answered it. It is a
// pointer, so a body that names no revision differs from one that names 0: a write that names none
// replaces the set whatever its revision (putIssueRoleHoldersFrom).
type issueRoleHoldersInput struct {
	Holders          *[]issueRoleHolder `json:"holders" required:"true"`
	ExpectedRevision *int64             `json:"expected_revision" minimum:"0"`
	Actor            *model.Actor       `json:"actor"`
}

// asSetInput maps a v1-shaped body — the /api/v1/issues/{key}/role-holders and role-holder-set
// PUTs' — to the by-session issueRoleHolderSetInput putIssueRoleHoldersFrom takes, each entry
// naming no claim and works_step false, the shape the release before stored it as.
func (in issueRoleHoldersInput) asSetInput() issueRoleHolderSetInput {
	if in.Holders == nil {
		return issueRoleHolderSetInput{Actor: in.Actor}
	}
	holders := make([]issueRoleHolderSetEntry, len(*in.Holders))
	for index, holder := range *in.Holders {
		holders[index] = issueRoleHolderSetEntry{Role: holder.Role, Session: holder.Session}
	}
	return issueRoleHolderSetInput{Holders: &holders, Actor: in.Actor}
}

// issueRoleHolderSetEntry is one pair of a /api/v2 publication: a role of the issue, the session
// that holds it, the claim it holds the role by and whether that claim works the role's step. Role
// and session are required; claim and works_step are optional and, left out, read as "" and false;
// works_step with no claim is refused 400 INVALID_ROLE_HOLDER (putIssueRoleHoldersFrom).
type issueRoleHolderSetEntry struct {
	Role      string `json:"role" required:"true" pattern:"^[a-z][a-z0-9-]{0,31}$"`
	Session   string `json:"session" required:"true"`
	Claim     string `json:"claim,omitempty"`
	WorksStep bool   `json:"works_step,omitempty"`
}

// issueRoleHolderSetRecord is one stored pair the /api/v2 set route answers: the pair by session,
// its claim and works_step, and the time Dispatch first stored it.
type issueRoleHolderSetRecord struct {
	Role         string    `json:"role" pattern:"^[a-z][a-z0-9-]{0,31}$"`
	Session      string    `json:"session"`
	Claim        string    `json:"claim"`
	WorksStep    bool      `json:"works_step"`
	RecordedAt   time.Time `json:"recorded_at"`
	daemonProven bool
}

// issueRoleHolderSet is the stored set PUT and GET /api/v2/issues/{key}/role-holder-session-set
// answer: each session that holds a role, two sessions of one role among them, ordered by role then
// session. An issue where no session holds a role answers [].
type issueRoleHolderSet struct {
	Issue   string                     `json:"issue"`
	Holders []issueRoleHolderSetRecord `json:"holders"`
}

// issueRoleHolderSetInput is the body PUT /api/v2/issues/{key}/role-holder-session-set takes: the
// issue's whole set by session. Holders is required and a pointer, as issueRoleHoldersInput's is.
type issueRoleHolderSetInput struct {
	Holders *[]issueRoleHolderSetEntry `json:"holders" required:"true"`
	Actor   *model.Actor               `json:"actor"`
}

// sorted is the body in role-then-session order, so putChangesNothing compares it with the stored
// set member by member.
func (in issueRoleHolderSetInput) sorted() issueRoleHolderSetInput {
	if in.Holders == nil {
		return in
	}
	holders := append([]issueRoleHolderSetEntry(nil), *in.Holders...)
	slices.SortFunc(holders, func(a, b issueRoleHolderSetEntry) int {
		return compareRoleHolderOrder(a.Role, a.Session, b.Role, b.Session)
	})
	return issueRoleHolderSetInput{Holders: &holders, Actor: in.Actor}
}

// asInput maps a stored by-session set into the body type its PUT answers it with, its holders in
// the order the set is read in and actor the body's.
func (set issueRoleHolderSet) asInput(actor *model.Actor) issueRoleHolderSetInput {
	holders := make([]issueRoleHolderSetEntry, len(set.Holders))
	for index, holder := range set.Holders {
		holders[index] = issueRoleHolderSetEntry{Role: holder.Role, Session: holder.Session, Claim: holder.Claim, WorksStep: holder.WorksStep}
	}
	return issueRoleHolderSetInput{Holders: &holders, Actor: actor}
}

// roleSession keys a stored pair by its role and the session that holds it, so recorded_at is kept
// by the pair: a session that moves to another role takes the time of the move.
type roleSession struct {
	role, session string
}

// legionProjectOf is the project of the issue key: the key up to its first -, the daemon's own rule
// (packages/daemon's dispatch.DaemonSession). No route moves an issue to another project, so it is
// the issue row's project_key too.
func legionProjectOf(key string) string {
	project, _, _ := strings.Cut(key, "-")
	return project
}

// legionDaemonSessionPrefix is the broker's spelling, so the session a daemon's token proves and
// the one putIssueRoleHolders compares are one string.
const legionDaemonSessionPrefix = ciphertoken.LegionDaemonSessionPrefix

// legionDaemonSessionOf is the session of the Legion daemon of the issue key's project:
// legion-daemon:<legionProjectOf(key)>, the daemon's own rule (packages/daemon's
// dispatch.DaemonSession). A daemon whose broker token proves its own session writes another
// project's issue as that session instead (isIssueDaemon).
func legionDaemonSessionOf(key string) string {
	return legionDaemonSessionPrefix + legionProjectOf(key)
}

// legionRoleTokenOf is the role token of role on the issue key, built from the key alone
// (legionclaim.RoleToken), its Legion project token being legionProjectOf(key) lower-cased. It is
// the token the Legion daemon names its claim of that role by, by the daemon's own rule: the
// daemon's `project` is a Dispatch project key (packages/daemon's config.CheckProjectKey), its
// token is that key lower-cased (claim.ProjectToken, which drops nothing from a key of that
// shape), and it publishes the role holders only of its own project's issues (claim.KeyOfProject,
// which its store's role-holder queue takes). So each pair stored for an issue names a claim of
// the daemon of the project the key names.
func legionRoleTokenOf(key, role string) string {
	return legionclaim.RoleToken(strings.ToLower(legionProjectOf(key)), key, role)
}

// isIssueDaemon reports whether actor writes the records of the issue key: its step records, their
// ratings and experiments, its plans, its role holders and, asked with the issue's own daemon
// session on that daemon's broker token, the step_session of its handoffs (handoffStepSession).
// The Legion daemon of the issue's project
// writes them as legionDaemonSessionOf(key), with one of two credentials: its own broker token,
// which proves that session and holds model.ScopeLegionStatus, the scope the broker grants to a
// daemon's own token alone; or a credential that acts for no person, which names that session in
// the body: the one the deployment configured, such as the shared token, which a daemon with no
// broker token writes with, and also a pod's service-account token, which names a service and no
// person. A credential that acts for a person writes no issue's records as its daemon, whatever
// session it names: a person's sign-in or IAP, whose actor is the person; a broker token that holds
// model.ScopePerson, even one that proves the daemon's session; and a personal token, whose actor
// names its owner (bearerSessionActor) whatever scopes its row holds. A broker token's owner is no
// such mark: the entry of a token scoped to one project names a person, the daemon's own entry
// among them, and the token holds no person scope (brokerTokenActor), so the scope tells a broker
// token that acts for its person. A broker token that proves a daemon's session and holds no
// legion-status, such as a Dispatch sign-in's token whose person did not approve person, is no
// daemon's either. A daemon that runs a claim on another project's issue writes that issue's
// records as itself, legion-daemon:<P>. Only a broker token proves that session, so the request's
// broker token must prove the actor's session, name the project P and hold legion-status. A
// credential that proves no session, such as the shared token, cannot write as another project's
// daemon by naming its session in the body.
func (s *server) isIssueDaemon(r *http.Request, actor model.Actor, key string) bool {
	if actor.Kind != "session" {
		return false
	}
	if actor.ID == legionDaemonSessionOf(key) {
		caller, _, err := s.optionalActor(r)
		switch {
		case err != nil || caller.Credential.Holds(model.ScopePerson):
			return false
		case credentialProvesSession(caller):
			return caller.ID == actor.ID && caller.Credential.Holds(model.ScopeLegionStatus)
		}
		return caller.Owner == nil
	}
	project, daemon := strings.CutPrefix(actor.ID, legionDaemonSessionPrefix)
	if !daemon {
		return false
	}
	session, proved := s.callerSession(r)
	named, ok := s.callerProject(r)
	return proved && session == actor.ID && ok && named == project && s.callerHoldsScope(r, model.ScopeLegionStatus)
}

// provesIssueDaemon is whether credential is the own broker token of the Legion daemon of the
// issue key's project: it holds legion-status, which the broker grants to a daemon's token alone,
// and proves that daemon's session. Such a token's actor is the session it proves. Another
// project's daemon, which isIssueDaemon takes as a writer of the issue's records, does not prove
// it, and neither does a credential that acts for no person, which proves no session: its body
// can name any.
func provesIssueDaemon(credential *model.Credential, key string) bool {
	return credential != nil && credential.Holds(model.ScopeLegionStatus) && credential.Session == legionDaemonSessionOf(key)
}

func unprovenRoleHolderNotice(issue, role, session string) string {
	return fmt.Sprintf("Dispatch has no proof that the daemon published session %s as %s of %s. The daemon must republish %s's role holders with its own credential.", session, role, issue, issue)
}

// roleHolderEligibleSQL tests publication proof. Its project and holder aliases are p and h.
const roleHolderEligibleSQL = `(not p.proven_sessions or h.daemon_proven)`

// issueActorRole is the role an actor can use on an issue. unproven reports that the caller's
// credential does not prove its session; unprovenRole names a held role that lacks publisher proof.
type issueActorRole struct {
	role, project, unprovenRole string
	unproven                    bool
}

// readIssueActorRole reads the project setting and the role together: a proven caller also needs
// a daemon-proven role-holder row when proven sessions are on.
func readIssueActorRole(ctx context.Context, q queryer, issueKey string, actor model.Actor) (issueActorRole, error) {
	session := sessionOf(actor)
	if session == "" {
		return issueActorRole{}, nil
	}
	var held issueActorRole
	var provenSessions, holderEligible bool
	err := q.QueryRow(ctx, `
		select p.key, p.proven_sessions, coalesce(h.role, ''), coalesce(`+roleHolderEligibleSQL+`, false)
		from issues i
		join projects p on p.key = i.project_key
		left join issue_role_session_holders h on h.issue_key = i.key and h.session = $2
		where i.key = $1
	`, issueKey, session).Scan(&held.project, &provenSessions, &held.role, &holderEligible)
	if errors.Is(err, pgx.ErrNoRows) {
		return issueActorRole{}, nil
	}
	if err != nil {
		return issueActorRole{}, err
	}
	switch {
	case provenSessions && !actor.Proven:
		held.role, held.unproven = "", true
	case !holderEligible:
		held.role, held.unprovenRole = "", held.role
	}
	return held, nil
}

// readIssueRoleHolders answers the v1 fold (foldRoleHolders) of issueKey's by-session set with the
// fold's revision, both from one read (readIssueRoleHolderSetRevised), and false when no issue
// carries the key.
func readIssueRoleHolders(ctx context.Context, q queryer, issueKey string) (issueRoleHolders, bool, error) {
	set, revision, found, err := readIssueRoleHolderSetRevised(ctx, q, issueKey)
	if err != nil {
		return issueRoleHolders{}, false, err
	}
	return issueRoleHolders{Issue: set.Issue, Holders: foldRoleHolders(set.Holders), Revision: revision}, found, nil
}

// readLegacyRoleHolders reads the stored copy of the v1 fold in issue_role_holders, in the order
// foldRoleHolders gives (compareRoleHolderOrder): Legion's roles in workflow order, other roles by
// name, then session, each compared by bytes. The orders must agree, because sameRoleHolders
// compares the two by position.
func readLegacyRoleHolders(ctx context.Context, q queryer, issueKey string) ([]issueRoleHolderRecord, error) {
	rows, err := q.Query(ctx, `
		select role, session, recorded_at
		from issue_role_holders
		where issue_key = $1
		order by array_position($2::text[], role) nulls last, role collate "C", session collate "C"
	`, issueKey, legionclaim.Roles)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[issueRoleHolderRecord])
}

// issueRoleHolderSetStatement reads an issue, its fold's revision and its stored by-session set for
// /api/v2, $1 the issue's key and $2 Legion's roles in the order of the default steps, every other
// role after them by name, then session, each compared by bytes (collate "C"): the order of the v1
// set, with the session as the tie-break where two sessions hold one role. The left join answers
// one row with no holder for an issue where no session holds a role, and no row for a key that no
// issue carries. An issue with no row of issue_role_holder_revisions reads revision 0.
const issueRoleHolderSetStatement = `
	select i.key, coalesce((select r.revision from issue_role_holder_revisions r where r.issue_key = i.key), 0),
		h.role, h.session, h.claim, h.works_step, h.recorded_at, coalesce(h.daemon_proven, false)
	from issues i
	left join issue_role_session_holders h on h.issue_key = i.key
	where i.key = $1
	order by array_position($2::text[], h.role) nulls last, h.role collate "C", h.session collate "C"
`

// readIssueRoleHolderSet answers the stored by-session set of issueKey, and false when no issue
// carries the key.
func readIssueRoleHolderSet(ctx context.Context, q queryer, issueKey string) (issueRoleHolderSet, bool, error) {
	set, _, found, err := readIssueRoleHolderSetRevised(ctx, q, issueKey)
	return set, found, err
}

// readIssueRoleHolderSetRevised answers the stored by-session set of issueKey and its fold's
// revision (issueRoleHolders.Revision), both from one statement, and false when no issue carries
// the key.
func readIssueRoleHolderSetRevised(ctx context.Context, q queryer, issueKey string) (issueRoleHolderSet, int64, bool, error) {
	rows, err := q.Query(ctx, issueRoleHolderSetStatement, issueKey, legionclaim.Roles)
	if err != nil {
		return issueRoleHolderSet{}, 0, false, err
	}
	defer rows.Close()
	read := issueRoleHolderSet{Holders: []issueRoleHolderSetRecord{}}
	var revision int64
	found := false
	for rows.Next() {
		var role, session, claim *string
		var worksStep *bool
		var daemonProven bool
		var recordedAt *time.Time
		if err := rows.Scan(&read.Issue, &revision, &role, &session, &claim, &worksStep, &recordedAt, &daemonProven); err != nil {
			return issueRoleHolderSet{}, 0, false, err
		}
		found = true
		if role != nil {
			read.Holders = append(read.Holders, issueRoleHolderSetRecord{
				Role: *role, Session: *session, Claim: *claim, WorksStep: *worksStep, RecordedAt: *recordedAt,
				daemonProven: daemonProven,
			})
		}
	}
	if err := rows.Err(); err != nil {
		return issueRoleHolderSet{}, 0, false, err
	}
	return read, revision, found, nil
}

// writeRoleHoldersIssueNotFound answers 404 ISSUE_NOT_FOUND for a key that no issue carries. The
// daemon ends a publication on this code alone, as it ends a design-gate publication
// (issue_design_gates.go): a Dispatch that does not serve the route answers its router's 404 under
// the code NOT_FOUND for an /api/v1 path or NO_ROUTE for an /api/v2 one, which a publisher must
// read as a wait and send again until the release that serves the route, not as this coded refusal.
func writeRoleHoldersIssueNotFound(w http.ResponseWriter, r *http.Request, key string) {
	writeError(w, r, apicode.IssueNotFound, fmt.Sprintf("no issue %s", key))
}

// writeRoleHoldersNotProven answers 403 ROLE_HOLDER_NOT_PROVEN: project records proven sessions
// (projects.proven_sessions), and the request's credential does not prove the session
// legion-daemon:<project> that a publication of key's role holders must name.
func writeRoleHoldersNotProven(w http.ResponseWriter, r *http.Request, project, key string) {
	daemon := legionDaemonSessionOf(key)
	writeError(w, r, apicode.RoleHolderNotProven, fmt.Sprintf(
		"project %s records proven sessions, so it takes the role holders of %s only on a credential that proves the session it publishes as: session %s, or session legion-daemon:<P> on a broker token that names project P. This request's credential does not prove session %s.",
		project, key, daemon, daemon))
}

// maxRoleHolderSessionBytes is the longest session the route stores. A Legion session id is far
// shorter: Envoy's listener takes a session id of at most 128 bytes. The bound keeps every row
// inside the unique index on (issue_key, session), whose B-tree entry holds at most 2704 bytes, so
// no body reaches the index with a session it cannot hold.
const maxRoleHolderSessionBytes = 256

// v1RoleHoldersAnswer answers a v1 or role-holder-set publication: the stored v1 set, one session
// per role, at the fold's revision.
func v1RoleHoldersAnswer(issue string, revision int64, storedV1 []issueRoleHolderRecord, _ []issueRoleHolderSetRecord) issueRoleHolders {
	return issueRoleHolders{Issue: issue, Holders: storedV1, Revision: revision}
}

// sessionRoleHoldersAnswer answers a role-holder-session-set publication: the stored by-session
// set, each holder with its claim and works_step. It names no revision: the revision is the fold's.
func sessionRoleHoldersAnswer(issue string, _ int64, _ []issueRoleHolderRecord, storedSession []issueRoleHolderSetRecord) issueRoleHolderSet {
	return issueRoleHolderSet{Issue: issue, Holders: storedSession}
}

// roleHolderShape is what a role-holder PUT route decides by its shape: whether it folds to one
// session per role (oneSessionPerRole), and how it answers the set it stored (answer). The two
// travel as one value, so a route cannot fold one way and answer the other.
type roleHolderShape[A any] struct {
	oneSessionPerRole bool
	answer            func(issue string, revision int64, storedV1 []issueRoleHolderRecord, storedSession []issueRoleHolderSetRecord) A
}

// v1RoleHolderShape is the shape the /api/v1/issues/{key}/role-holders and role-holder-set routes
// take: one session per role, answered as the v1 set.
var v1RoleHolderShape = roleHolderShape[issueRoleHolders]{oneSessionPerRole: true, answer: v1RoleHoldersAnswer}

// sessionRoleHolderShape is the shape the role-holder-session-set route takes: a role may hold two
// sessions, answered as the by-session set.
var sessionRoleHolderShape = roleHolderShape[issueRoleHolderSet]{oneSessionPerRole: false, answer: sessionRoleHoldersAnswer}

// putIssueRoleHolders answers PUT /api/v1/issues/{key}/role-holders: the publication
// putIssueRoleHoldersFrom makes of the body it decodes, one entry per role, naming no claim. It
// folds to one session per role, so a role named twice is refused.
func (s *server) putIssueRoleHolders(w http.ResponseWriter, r *http.Request) {
	var input issueRoleHoldersInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	putIssueRoleHoldersFrom(s, w, r, input.asSetInput(), input.ExpectedRevision, v1RoleHolderShape, false)
}

// compareRoleHolderOrder orders holders as the role-holder reads answer them: by role
// (legionclaim.CompareRoles: Legion's roles in the order of legionclaim.Roles first, as
// array_position orders them, every other role after them by name), then session.
func compareRoleHolderOrder(aRole, aSession, bRole, bSession string) int {
	return cmp.Or(legionclaim.CompareRoles(aRole, bRole), strings.Compare(aSession, bSession))
}

// foldWins reports whether a holder beats another for its role's one row in issue_role_holders: the
// holder whose claim works the role's step, else the newest (recorded_at, then session). Sessions
// are unique per issue, so this is a strict order and the records' input order does not matter.
func foldWins(a, b issueRoleHolderSetRecord) bool {
	if a.WorksStep != b.WorksStep {
		return a.WorksStep
	}
	if !a.RecordedAt.Equal(b.RecordedAt) {
		return a.RecordedAt.After(b.RecordedAt)
	}
	return a.Session > b.Session
}

// foldRoleHolders is the v1 fold of a by-session set: one row per role, foldWins' winner, which
// issue_role_holders stores and the v1 routes answer, in the order the v1 set reads
// (compareRoleHolderOrder). Reads, writes and the no-op check call it on the by-session records
// they already hold.
func foldRoleHolders(records []issueRoleHolderSetRecord) []issueRoleHolderRecord {
	winner := make(map[string]int, len(records))
	for index, holder := range records {
		if best, named := winner[holder.Role]; !named || foldWins(holder, records[best]) {
			winner[holder.Role] = index
		}
	}
	fold := make([]issueRoleHolderRecord, 0, len(winner))
	for _, index := range winner {
		fold = append(fold, issueRoleHolderRecord{Role: records[index].Role, Session: records[index].Session, RecordedAt: records[index].RecordedAt})
	}
	slices.SortFunc(fold, func(a, b issueRoleHolderRecord) int {
		return compareRoleHolderOrder(a.Role, a.Session, b.Role, b.Session)
	})
	return fold
}

// putIssueRoleHoldersFrom publishes the session of each role of an issue, input's whole set by
// session (a /api/v1 or role-holder-set body maps to it with asSetInput, naming no claim). It reads
// the request's credential as optionalActor resolved it (requestWriter), and refuses what
// requireActor refuses. An actor that is not a daemon that writes the issue's records
// (isIssueDaemon) is refused 403 ROLE_HOLDER_FORBIDDEN (this file's comment).
//
// The write reaches both tables, and does every read before its first write, so the transaction
// takes its transaction id only at that write and holds it across no read of its own (a daemon
// write's fence step reads the fence after the writes, before the COMMIT): route_xid_window_test.go
// holds every role-holder write route to a window of its writes and the COMMIT. Under the issue's
// owner lock it reads the issue, the by-session set it replaces and the clock, then computes
// in Go the set to store and the fold issue_role_holders keeps (roleHoldersToStore). It then clears
// the by-session table and each pair of the fold the new fold does not hold in one statement,
// inserts the new set and upserts its fold in one statement, and, where the answered fold changed
// a pair, raises the revision once and appends the issue.role_holders_changed event. It sets two
// settings for its transaction (set local). The mirror trigger of migration
// 20261203183106_issue_role_holders_by_session reads legion.role_holders_by_session on each row of
// its own write of issue_role_holders and then mirrors nothing, since the write has written the set
// to issue_role_session_holders itself; a build before the by-session set writes issue_role_holders
// alone, with no setting, so the trigger keeps the new table in step for it. The revision triggers
// on both tables (migrations 20261202231036 and 20261222211500) read legion.role_holder_revision,
// which no earlier build sets, and then raise nothing, so a write that only repairs the copy in
// issue_role_holders leaves the revision, and the write of an earlier build still raises it.
//
// The body is checked whole before the transaction opens: each role is a role of an issue
// (legionclaim.IsRole: Legion's six, deployment roles and issue-plan roles); where the shape folds
// to one session per role (shape.oneSessionPerRole, the /api/v1 and role-holder-set routes), each
// role once; each session is a session id (text.IsSessionID) of at most maxRoleHolderSessionBytes,
// once; each claim a body names is a claim token of the issue, once; and works_step needs a claim.
// A body that fails is 400 INVALID_ROLE_HOLDER and stores nothing. On a project whose proven_sessions
// is on, a write whose credential does not prove its actor's session (isIssueDaemon) is 403
// ROLE_HOLDER_NOT_PROVEN, after those refusals.
//
// expectedRevision, where the body names it (the /api/v1 and role-holder-set routes), is a whole
// number from 0, or the body is 400 INVALID_ROLE_HOLDER too. A write that names it compares it with
// the stored fold's revision under the issue's owner lock, after its read of the stored set and
// before its first write, as writeIssue compares expected_sequence: at another revision it answers
// 409 ROLE_HOLDERS_CHANGED and writes nothing, also where its pairs are the stored ones. So of two
// writes that read one revision and each change the pairs, the one that takes the lock second is
// refused (a first write that keeps the pairs leaves the revision, and the second is stored), where
// a write that names no revision stores the set of the one that finishes last. The
// answer's revision is the one the write leaves: one more than the revision it read where its
// fold's pairs differ from the fold it read, since the write raises it then, else the revision it
// read.
//
// When checkUnchanged is set (the /api/v2 routes), roleHolderSetUnchanged is asked of the stored set
// once the body has passed every check. A matching by-session set whose publisher proof and
// legacy fold match answers the fold or the set it read without writing, once the proof the
// project requires has been checked too.
// The /api/v1 route always runs the write. shape.answer builds the route's response from the set
// this write stored, the v1 fold or the by-session set. checkUnchanged is not asked of a write that
// names expectedRevision, whose answer from pool reads before the owner lock would compare no
// revision under it.
func putIssueRoleHoldersFrom[A any](
	s *server, w http.ResponseWriter, r *http.Request,
	input issueRoleHolderSetInput,
	expectedRevision *int64,
	shape roleHolderShape[A],
	checkUnchanged bool,
) {
	writer, err := s.requestWriter(r, input.Actor)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	key := r.PathValue("key")
	// Whether the actor is a daemon that writes the issue's records: the issue's project's daemon,
	// or another project's daemon whose broker token proves its session and names its project.
	if !s.isIssueDaemon(r, writer.actor, key) {
		writeError(w, r, apicode.RoleHolderForbidden, fmt.Sprintf(
			"only a Legion daemon names the sessions that hold the roles of %s: the daemon of project %s, as session %s on a credential that acts for no person or on its own broker token, which holds %s and proves that session, or another project's daemon, as session legion-daemon:<P> with a broker token that holds %s, names P and proves that session.",
			key, legionProjectOf(key), legionDaemonSessionOf(key), model.ScopeLegionStatus, model.ScopeLegionStatus))
		return
	}
	if input.Holders == nil {
		writeError(w, r, apicode.InvalidRoleHolder, fmt.Sprintf(
			"holders is required: the session of each role of %s, or [] when no session holds a role.", key))
		return
	}
	entries := *input.Holders
	for index, holder := range entries {
		if !legionclaim.IsRole(holder.Role) {
			writeError(w, r, apicode.InvalidRoleHolder, fmt.Sprintf(
				"%s is no role of an issue. A role is a name of %s other than controller: one of %s, a role the deployment defines, or a role the issue's plan defines.",
				holder.Role, legionclaim.RolePattern, strings.Join(legionclaim.Roles, ", ")))
			return
		}
		if shape.oneSessionPerRole && slices.ContainsFunc(entries[:index], func(e issueRoleHolderSetEntry) bool { return e.Role == holder.Role }) {
			writeError(w, r, apicode.InvalidRoleHolder, fmt.Sprintf(
				"%s is named twice. Name each role once.", holder.Role))
			return
		}
		if holder.Claim != "" {
			if _, claimed, _, ok := legionclaim.CutClaimToken(holder.Claim); !ok || claimed != key {
				writeError(w, r, apicode.InvalidRoleHolder, fmt.Sprintf(
					"%s is no claim of %s. A claim is the Legion claim token of an agent of the issue.", holder.Claim, key))
				return
			}
			if slices.ContainsFunc(entries[:index], func(e issueRoleHolderSetEntry) bool { return e.Claim == holder.Claim }) {
				writeError(w, r, apicode.InvalidRoleHolder, fmt.Sprintf(
					"claim %s is named twice. A claim holds one role of an issue.", holder.Claim))
				return
			}
		} else if holder.WorksStep {
			writeError(w, r, apicode.InvalidRoleHolder, fmt.Sprintf(
				"the session of %s sets works_step with no claim. works_step says whether a holder's claim works the role's step, so it names a claim.", holder.Role))
			return
		}
		if strings.TrimSpace(holder.Session) == "" {
			writeError(w, r, apicode.InvalidRoleHolder, fmt.Sprintf(
				"the session of %s is empty.", holder.Role))
			return
		}
		if !text.IsSessionID(holder.Session) || len(holder.Session) > maxRoleHolderSessionBytes {
			writeError(w, r, apicode.InvalidRoleHolder, fmt.Sprintf(
				"the session of %s is not a session id. A session id is at most %d bytes, and it holds no whitespace, no control character and none of / ? # < > \" ' ` [ ] |.",
				holder.Role, maxRoleHolderSessionBytes))
			return
		}
		if slices.ContainsFunc(entries[:index], func(e issueRoleHolderSetEntry) bool { return e.Session == holder.Session }) {
			writeError(w, r, apicode.InvalidRoleHolder, fmt.Sprintf(
				"session %s is named twice. A session holds one role of an issue.", holder.Session))
			return
		}
	}
	if expectedRevision != nil && *expectedRevision < 0 {
		writeError(w, r, apicode.InvalidRoleHolder, fmt.Sprintf(
			"expected_revision %d is no revision: a revision is a whole number from 0, as a read of the role holders of %s answers it.",
			*expectedRevision, key))
		return
	}
	if checkUnchanged && expectedRevision == nil {
		same, stored, err := roleHolderSetUnchanged(r.Context(), s, key, input, writer.actor.Proven, shape)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if same {
			// Only a credential that does not prove its actor's session can meet the proven-sessions
			// refusal, so only its no-op reads the project's setting.
			if !writer.actor.Proven {
				var project string
				var provenSessions bool
				if err := s.deps.Store.Pool.QueryRow(r.Context(), `
					select i.project_key, p.proven_sessions
					from issues i join projects p on p.key = i.project_key where i.key = $1
				`, key).Scan(&project, &provenSessions); err != nil {
					s.writeHandlerError(w, r, err)
					return
				}
				if provenSessions {
					writeRoleHoldersNotProven(w, r, project, key)
					return
				}
			}
			WriteJSON(w, http.StatusOK, stored)
			return
		}
	}

	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	// Mark this transaction as a write of this release for the triggers its writes fire, each on
	// each row: the mirror trigger over issue_role_holders of migration 20261203183106
	// (legion.role_holders_by_session) mirrors nothing of the fold this write stores there, and the
	// revision triggers over both tables of migrations 20261202231036 and 20261222211500
	// (legion.role_holder_revision) raise nothing, since this write raises the revision itself
	// below. The builds since the by-session set set the first setting as well; only this build and
	// later ones set the second, so the triggers still count a write of an earlier build.
	// set_config with is_local true is set local: scoped to the transaction, and taking no
	// transaction id, so it is outside the xid window the first write below opens.
	if _, err := tx.Exec(r.Context(), `select pg_catalog.set_config('legion.role_holders_by_session', 'on', true), pg_catalog.set_config('legion.role_holder_revision', 'on', true)`); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// Every read is here, before the first write, under the issue's owner lock, which a second
	// write of the same issue waits for (store.LockOwner): the issue row, the moment a pair new to
	// the issue takes for its recorded_at and the by-session set this write replaces, from which
	// it derives the previous fold the event names. That moment is the clock read under the lock
	// (clock_timestamp()), not now(), the transaction's start: the transaction begins before it
	// waits for the lock, so two writes of one issue that overlap would otherwise record their pairs
	// out of the order they stored them, and a pair this write replaces could read as taken after the
	// pair that replaced it. The lock and these reads hold no transaction id until the first write,
	// so the xid window holds only the writes below and the COMMIT.
	var issue, project string
	var provenSessions bool
	var now time.Time
	if err := store.LockOwnerAndRead(r.Context(), tx, store.IssueOwner(key), `
		select i.key, i.project_key, p.proven_sessions, clock_timestamp() from issues i join projects p on p.key = i.project_key where i.key = $1
	`, []any{key}, &issue, &project, &provenSessions, &now); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeRoleHoldersIssueNotFound(w, r, key)
			return
		}
		s.writeHandlerError(w, r, err)
		return
	}
	// Another project's daemon passes isIssueDaemon only on a broker token that proves its session,
	// so the one actor this refuses names the issue's project's daemon without proving it.
	if provenSessions && !writer.actor.Proven {
		writeRoleHoldersNotProven(w, r, project, key)
		return
	}
	before, revision, _, err := readIssueRoleHolderSetRevised(r.Context(), tx, issue)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if expectedRevision != nil && *expectedRevision != revision {
		writeError(w, r, apicode.RoleHoldersChanged, fmt.Sprintf(
			"the role holders of %s are at revision %d, not at expected_revision %d, and nothing was stored. Read the set again, and send the set that replaces it with the revision that read answers.",
			issue, revision, *expectedRevision))
		return
	}
	previous := foldRoleHolders(before.Holders)
	storedSession, storedV1 := roleHoldersToStore(entries, before.Holders, now)
	foldRoles := make([]string, len(storedV1))
	foldSessions := make([]string, len(storedV1))
	foldAts := make([]time.Time, len(storedV1))
	for index, record := range storedV1 {
		foldRoles[index], foldSessions[index], foldAts[index] = record.Role, record.Session, record.RecordedAt
	}
	// A write that only repairs the copy in issue_role_holders that a roll left behind the
	// by-session set (TestRoleHolderV2ChecksRepairADriftedFold) changes no pair of the answered fold,
	// so it neither raises the revision nor appends the event.
	foldChanged := !sameRoleHolders(previous, storedV1)

	// The writes, the whole of the xid window. Clear the by-session set and each pair of the fold the
	// new fold does not hold, and raise the revision where the fold changes, in one statement: the
	// delete of issue_role_holders is the main statement, the delete of the by-session set and the
	// raise its data-modifying CTEs, so the raise adds no statement to the window. The mirror trigger
	// and the revision triggers these deletes fire skip, since the transaction set their markers.
	if _, err := tx.Exec(r.Context(), `
		with cleared_sessions as (
			delete from issue_role_session_holders where issue_key = $1
		), revised as (
			insert into issue_role_holder_revisions as r (issue_key, revision, xid)
			select $1::text, 1, pg_current_xact_id() where $4::boolean
			on conflict (issue_key) do update set revision = r.revision + 1, xid = excluded.xid
				where r.xid <> excluded.xid
		)
		delete from issue_role_holders h
		where h.issue_key = $1
			and (h.role, h.session) not in (select f.role, f.session from unnest($2::text[], $3::text[]) as f(role, session))
	`, issue, foldRoles, foldSessions, foldChanged); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// Insert the new by-session set and upsert its fold in one statement, when the body names a
	// holder: the by-session insert is a data-modifying CTE, the fold's upsert the main statement.
	// A pair the fold keeps conflicts on (issue_key, role) with its own row, whose session is the
	// same, and takes the new recorded_at alone. The unnest reads each table's columns in any order,
	// so the sorted records carry to it.
	if len(entries) > 0 {
		sessRoles := make([]string, len(storedSession))
		sessSessions := make([]string, len(storedSession))
		sessClaims := make([]string, len(storedSession))
		sessWorks := make([]bool, len(storedSession))
		sessAts := make([]time.Time, len(storedSession))
		for index, record := range storedSession {
			sessRoles[index], sessSessions[index], sessClaims[index] = record.Role, record.Session, record.Claim
			sessWorks[index], sessAts[index] = record.WorksStep, record.RecordedAt
		}
		if _, err := tx.Exec(r.Context(), `
			with published as (
				insert into issue_role_session_holders (issue_key, role, session, claim, works_step, recorded_at, daemon_proven)
				select $1::text, u.role, u.session, u.claim, u.works_step, u.recorded_at, $10::boolean
				from unnest($2::text[], $3::text[], $4::text[], $5::boolean[], $6::timestamptz[]) as u(role, session, claim, works_step, recorded_at)
			)
			insert into issue_role_holders as h (issue_key, role, session, recorded_at)
			select $1::text, f.role, f.session, f.recorded_at
			from unnest($7::text[], $8::text[], $9::timestamptz[]) as f(role, session, recorded_at)
			on conflict (issue_key, role) do update set recorded_at = excluded.recorded_at
				where h.recorded_at is distinct from excluded.recorded_at
		`, issue, sessRoles, sessSessions, sessClaims, sessWorks, sessAts, foldRoles, foldSessions, foldAts, writer.actor.Proven); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	var changed []model.Event
	if foldChanged {
		revision++
		event, err := s.appendEvent(r.Context(), tx, issueOwner(issue).event("issue.role_holders_changed", writer.actor,
			issueRoleHoldersChange{Key: issue, Holders: storedV1, PreviousHolders: previous}))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		changed = append(changed, event)
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), changed...)
	WriteJSON(w, http.StatusOK, shape.answer(issue, revision, storedV1, storedSession))
}

// roleHoldersToStore computes what a role-holder write stores from the validated body entries, the
// set the write replaces (before, from which a (role, session) a kept pair names keeps its
// recorded_at) and now (a pair new to the issue takes the clock the write read under the issue's
// owner lock): the by-session set in the order the routes answer it and the fold the v1 routes
// answer (foldRoleHolders).
func roleHoldersToStore(entries []issueRoleHolderSetEntry, before []issueRoleHolderSetRecord, now time.Time) ([]issueRoleHolderSetRecord, []issueRoleHolderRecord) {
	kept := make(map[roleSession]time.Time, len(before))
	for _, holder := range before {
		kept[roleSession{holder.Role, holder.Session}] = holder.RecordedAt
	}
	session := make([]issueRoleHolderSetRecord, len(entries))
	for index, holder := range entries {
		at, ok := kept[roleSession{holder.Role, holder.Session}]
		if !ok {
			at = now
		}
		session[index] = issueRoleHolderSetRecord{Role: holder.Role, Session: holder.Session, Claim: holder.Claim, WorksStep: holder.WorksStep, RecordedAt: at}
	}
	slices.SortFunc(session, func(a, b issueRoleHolderSetRecord) int {
		return compareRoleHolderOrder(a.Role, a.Session, b.Role, b.Session)
	})
	return session, foldRoleHolders(session)
}

// getIssueRoleHolders answers the fold of an issue's stored set, one session per role: GET
// /api/v1/issues/{key}/role-holders and GET /api/v2/issues/{key}/role-holder-set. A closed issue
// reads as an open one does.
func (s *server) getIssueRoleHolders(w http.ResponseWriter, r *http.Request) {
	getRoleHolders(s, w, r, readIssueRoleHolders)
}

// getIssueRoleHolderSessionSet answers the stored by-session set of an issue: GET
// /api/v2/issues/{key}/role-holder-session-set, each session that holds a role with its claim and
// works_step. A closed issue reads as an open one does.
func (s *server) getIssueRoleHolderSessionSet(w http.ResponseWriter, r *http.Request) {
	getRoleHolders(s, w, r, readIssueRoleHolderSet)
}

// getRoleHolders is the shared body of the role-holder GET handlers: it reads the stored set that
// read answers and writes it, 404 ISSUE_NOT_FOUND for a key no issue carries.
func getRoleHolders[A any](s *server, w http.ResponseWriter, r *http.Request, read func(ctx context.Context, q queryer, key string) (A, bool, error)) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	set, found, err := read(r.Context(), s.deps.Store.Pool, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !found {
		writeRoleHoldersIssueNotFound(w, r, key)
		return
	}
	WriteJSON(w, http.StatusOK, set)
}
