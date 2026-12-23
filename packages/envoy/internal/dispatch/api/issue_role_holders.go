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

type issueRoleHoldersChange struct {
	Key             string                  `json:"key"`
	Holders         []issueRoleHolderRecord `json:"holders"`
	PreviousHolders []issueRoleHolderRecord `json:"previous_holders"`
}

func sameRoleHolders(a, b []issueRoleHolderRecord) bool {
	return slices.EqualFunc(a, b, func(x, y issueRoleHolderRecord) bool {
		return x.Role == y.Role && x.Session == y.Session
	})
}

type issueRoleHolder struct {
	Role    string `json:"role" required:"true" pattern:"^[a-z][a-z0-9-]{0,31}$"`
	Session string `json:"session" required:"true"`
}

type issueRoleHolderRecord struct {
	Role       string    `json:"role" pattern:"^[a-z][a-z0-9-]{0,31}$"`
	Session    string    `json:"session"`
	RecordedAt time.Time `json:"recorded_at"`
}

// The fold has a revision (issueRoleHolders.Revision), which the /api/v1 and role-holder-set routes
// answer. A role-holder write of this build raises it by one, itself, where the fold it answers
// changes a pair (putIssueRoleHoldersFrom). The triggers on issue_role_holders and
// issue_role_session_holders raise it by one for each other transaction that changes a pair of
// either table, the writes of the builds before this one included (migrations
// 20261202231036_issue_role_holder_revisions and 20261222211500_issue_role_session_holder_revisions).
// The /api/v1 route of the build before this one deletes and inserts every pair at each
// publication, so its publication of the stored pairs raises it too. A write that only repairs
// the legacy copy or changes a claim leaves the answered fold and its revision unchanged.
// Revision is 0 for a fold that no transaction changed since migration 20261202231036, one more
// for each write of this build that changed a pair of the fold it answers
// (putIssueRoleHoldersFrom), and one more for each other transaction that changed a pair of
// issue_role_holders or issue_role_session_holders, whose triggers count it.
type issueRoleHolders struct {
	Issue    string                  `json:"issue"`
	Holders  []issueRoleHolderRecord `json:"holders"`
	Revision int64                   `json:"revision" minimum:"0"`
}

// ExpectedRevision is the revision of the fold the write replaces, as a read answered it. It is a
// pointer, so a body that names no revision differs from one that names 0: a write that names none
// replaces the set whatever its revision (putIssueRoleHoldersFrom).
type issueRoleHoldersInput struct {
	Holders          *[]issueRoleHolder `json:"holders" required:"true"`
	ExpectedRevision *int64             `json:"expected_revision" minimum:"0"`
	Actor            *model.Actor       `json:"actor"`
}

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

type issueRoleHolderSetEntry struct {
	Role      string `json:"role" required:"true" pattern:"^[a-z][a-z0-9-]{0,31}$"`
	Session   string `json:"session" required:"true"`
	Claim     string `json:"claim,omitempty"`
	WorksStep bool   `json:"works_step,omitempty"`
}

type issueRoleHolderSetRecord struct {
	Role         string    `json:"role" pattern:"^[a-z][a-z0-9-]{0,31}$"`
	Session      string    `json:"session"`
	Claim        string    `json:"claim"`
	WorksStep    bool      `json:"works_step"`
	RecordedAt   time.Time `json:"recorded_at"`
	daemonProven bool
}

type issueRoleHolderSet struct {
	Issue   string                     `json:"issue"`
	Holders []issueRoleHolderSetRecord `json:"holders"`
}

type issueRoleHolderSetInput struct {
	Holders *[]issueRoleHolderSetEntry `json:"holders" required:"true"`
	Actor   *model.Actor               `json:"actor"`
}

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

func (set issueRoleHolderSet) asInput(actor *model.Actor) issueRoleHolderSetInput {
	holders := make([]issueRoleHolderSetEntry, len(set.Holders))
	for index, holder := range set.Holders {
		holders[index] = issueRoleHolderSetEntry{Role: holder.Role, Session: holder.Session, Claim: holder.Claim, WorksStep: holder.WorksStep}
	}
	return issueRoleHolderSetInput{Holders: &holders, Actor: actor}
}

type roleSession struct {
	role, session string
}

func legionProjectOf(key string) string {
	project, _, _ := strings.Cut(key, "-")
	return project
}

const legionDaemonSessionPrefix = ciphertoken.LegionDaemonSessionPrefix

func legionDaemonSessionOf(key string) string {
	return legionDaemonSessionPrefix + legionProjectOf(key)
}

func legionRoleTokenOf(key, role string) string {
	return legionclaim.RoleToken(strings.ToLower(legionProjectOf(key)), key, role)
}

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

func provesIssueDaemon(credential *model.Credential, key string) bool {
	return credential != nil && credential.Holds(model.ScopeLegionStatus) && credential.Session == legionDaemonSessionOf(key)
}

func unprovenRoleHolderNotice(issue, role, session string) string {
	return fmt.Sprintf("Dispatch has no proof that the daemon published session %s as %s of %s. The daemon must republish %s's role holders with its own credential.", session, role, issue, issue)
}

const roleHolderEligibleSQL = `(not p.proven_sessions or h.daemon_proven)`

type issueActorRole struct {
	role, project, unprovenRole string
	unproven                    bool
}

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

func readIssueRoleHolders(ctx context.Context, q queryer, issueKey string) (issueRoleHolders, bool, error) {
	set, revision, found, err := readIssueRoleHolderSetRevised(ctx, q, issueKey)
	if err != nil {
		return issueRoleHolders{}, false, err
	}
	return issueRoleHolders{Issue: set.Issue, Holders: foldRoleHolders(set.Holders), Revision: revision}, found, nil
}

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

const issueRoleHolderSetStatement = `
	select i.key, coalesce((select r.revision from issue_role_holder_revisions r where r.issue_key = i.key), 0),
		h.role, h.session, h.claim, h.works_step, h.recorded_at, coalesce(h.daemon_proven, false)
	from issues i
	left join issue_role_session_holders h on h.issue_key = i.key
	where i.key = $1
	order by array_position($2::text[], h.role) nulls last, h.role collate "C", h.session collate "C"
`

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

func writeRoleHoldersIssueNotFound(w http.ResponseWriter, r *http.Request, key string) {
	writeError(w, r, apicode.IssueNotFound, fmt.Sprintf("no issue %s", key))
}

func writeRoleHoldersNotProven(w http.ResponseWriter, r *http.Request, project, key string) {
	daemon := legionDaemonSessionOf(key)
	writeError(w, r, apicode.RoleHolderNotProven, fmt.Sprintf(
		"project %s records proven sessions, so it takes the role holders of %s only on a credential that proves the session it publishes as: session %s, or session legion-daemon:<P> on a broker token that names project P. This request's credential does not prove session %s.",
		project, key, daemon, daemon))
}

const maxRoleHolderSessionBytes = 256

func v1RoleHoldersAnswer(issue string, revision int64, storedV1 []issueRoleHolderRecord, _ []issueRoleHolderSetRecord) issueRoleHolders {
	return issueRoleHolders{Issue: issue, Holders: storedV1, Revision: revision}
}

func sessionRoleHoldersAnswer(issue string, _ int64, _ []issueRoleHolderRecord, storedSession []issueRoleHolderSetRecord) issueRoleHolderSet {
	return issueRoleHolderSet{Issue: issue, Holders: storedSession}
}

type roleHolderShape[A any] struct {
	oneSessionPerRole bool
	answer            func(issue string, revision int64, storedV1 []issueRoleHolderRecord, storedSession []issueRoleHolderSetRecord) A
}

var v1RoleHolderShape = roleHolderShape[issueRoleHolders]{oneSessionPerRole: true, answer: v1RoleHoldersAnswer}

var sessionRoleHolderShape = roleHolderShape[issueRoleHolderSet]{oneSessionPerRole: false, answer: sessionRoleHoldersAnswer}

func (s *server) putIssueRoleHolders(w http.ResponseWriter, r *http.Request) {
	var input issueRoleHoldersInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	putIssueRoleHoldersFrom(s, w, r, input.asSetInput(), input.ExpectedRevision, v1RoleHolderShape, false)
}

func compareRoleHolderOrder(aRole, aSession, bRole, bSession string) int {
	return cmp.Or(legionclaim.CompareRoles(aRole, bRole), strings.Compare(aSession, bSession))
}

func foldWins(a, b issueRoleHolderSetRecord) bool {
	if a.WorksStep != b.WorksStep {
		return a.WorksStep
	}
	if !a.RecordedAt.Equal(b.RecordedAt) {
		return a.RecordedAt.After(b.RecordedAt)
	}
	return a.Session > b.Session
}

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

// expectedRevision, where the body names it (the /api/v1 and role-holder-set routes), is a whole
// number from 0, or the body is 400 INVALID_ROLE_HOLDER too. A write that names it compares it with
// the stored fold's revision under the issue's owner lock, after its read of the stored set and
// before its first write, as writeIssue compares expected_sequence: at another revision it answers
// 409 ROLE_HOLDERS_CHANGED and writes nothing, also where its pairs are the stored ones. So of two
// writes that read one revision and each change the pairs, the one that takes the lock second is
// refused (a first write that keeps the pairs leaves the revision, and the second is stored), where
// a write that names no revision stores the set of the one that finishes last.
// checkUnchanged is not asked of a write that names expectedRevision, whose answer from pool reads
// before the owner lock would compare no revision under it.
//
// The write does every read before its first write. It clears the by-session table and each pair
// of the fold the new fold does not hold in one statement, then inserts the new set and upserts
// its fold in one statement, and, where the answered fold changed a pair, raises the revision once
// and appends the issue.role_holders_changed event. The revision triggers on both tables
// (migrations 20261202231036 and 20261222211500) skip a transaction that set
// legion.role_holder_revision, as this write does and no earlier build's does. That leaves a
// repair of the legacy copy uncounted, while earlier builds' writes are still counted. The answer
// is one more than the revision it read where its fold's pairs differ from the fold it read, since
// the write raises it then, else the revision it read.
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
				"%s is no role of an issue. A role is a name of %s other than controller: one of %s, or a role the issue's plan defines.",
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
	// Only this build sets the revision marker, so older builds' writes still raise the revision
	// through the triggers; this write raises it once where the answered fold changes.
	if _, err := tx.Exec(r.Context(), `select pg_catalog.set_config('legion.role_holders_by_session', 'on', true), pg_catalog.set_config('legion.role_holder_revision', 'on', true)`); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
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

func (s *server) getIssueRoleHolders(w http.ResponseWriter, r *http.Request) {
	getRoleHolders(s, w, r, readIssueRoleHolders)
}

func (s *server) getIssueRoleHolderSessionSet(w http.ResponseWriter, r *http.Request) {
	getRoleHolders(s, w, r, readIssueRoleHolderSet)
}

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
