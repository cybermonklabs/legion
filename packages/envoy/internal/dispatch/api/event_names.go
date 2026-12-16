package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// namedRow is the kind of row an event names besides the event's own owner, which
// leaveOutHiddenNames reads: an issue by its key, an ask, a document, a session or a message by its
// id, a role by its name, a person by their login and a project by its key. namedAdvance is a
// priority an issue event's advances say the issue inherits, by the issue's key and the priority's
// id (advanceName), which holdEventAdvances alone marks and hiddenRowNames never reads.
type namedRow int

const (
	namedIssueKey namedRow = iota
	namedAskID
	namedDocumentID
	namedSession
	namedRole
	namedPerson
	namedProject
	namedMessage
	namedAdvance
)

// rowNames is a set of names of each kind of row (namedRow).
type rowNames [9]map[string]bool

func newRowNames() rowNames {
	var names rowNames
	for kind := range names {
		names[kind] = map[string]bool{}
	}
	return names
}

// collect is the hides of a pass that only reads the names it is passed: it adds each one to names
// and hides none. It adds a person's login only where persons is set: access.PersonClause passes
// every person to an open viewer, so only a viewer that is not open has a person to read.
func (names rowNames) collect(persons bool) func(kind namedRow, name string) bool {
	return func(kind namedRow, name string) bool {
		if kind != namedPerson || persons {
			names[kind][name] = true
		}
		return false
	}
}

func (names rowNames) hides(kind namedRow, name string) bool { return names[kind][name] }

func (names rowNames) empty() bool {
	return !slices.ContainsFunc(names[:], func(kind map[string]bool) bool { return len(kind) > 0 })
}

// eventIssueKeyFields are the payload fields whose value is one issue's key: an issue's parent and
// the issue its resolved priority comes from (model.Issue), a child's key on its parent's child.*
// events, the issues a pull request left and reached (issue.pull_request_attribution_changed), and
// the issue a check result was recorded on (result.*, which is appended on the check's own issue,
// so its check_issue, check_artifact_id and check_block_id are the event's own). A field of one of
// these names in another payload holds no issue's key, and so names no issue that could hide.
var eventIssueKeyFields = []string{"parent", "priority_from", "child_key", "from", "to", "issue"}

// eventIssueKeyListFields are the payload fields whose value is a list of issues' keys: an issue's
// blocked_by and needs, and its parent chain (ancestors).
var eventIssueKeyListFields = []string{"blocked_by", "needs", "ancestors"}

// eventPersonFields are the payload fields whose value is one person's login: an issue's and a
// project's assignee, whom an ask waits on and who handed it there (model.Ask), who gave an answer
// (model.AskAnswer), and whose mark user_state.updated, user_thread_state.updated and
// user_agent_state.updated record (login).
var eventPersonFields = []string{"assignee", "asked_of", "asked_of_by", "user", "login"}

// eventPersonListFields are the payload fields whose value is a list of logins: the people whose
// Inbox a write moves (thread_logins) and a document's human editors (artifact.human_edited).
var eventPersonListFields = []string{"thread_logins", "editors"}

// eventNamingKeys are the keys of every payload field leaveOutNames reads of an issue, an ask, a
// document or a message (an ask rewrite's question_message), and of an issue's advances
// (holdEventAdvances), as both spellings of a payload write a key (the database's and
// encoding/json's): its name in quotes and the colon.
var eventNamingKeys = func() [][]byte {
	fields := slices.Concat(eventIssueKeyFields, eventIssueKeyListFields,
		[]string{"forced", model.ReferencesChangedKey, "anchor", "scope_artifact_id", "question_message", "advances"})
	keys := make([][]byte, len(fields))
	for index, field := range fields {
		keys[index] = []byte(`"` + field + `":`)
	}
	return keys
}()

// eventNameMarks are the words every name of a session, a role or a project leaveOutWho reads
// holds, in its field's name or in its value (an actor's kind, a route's session: or role:,
// role.undelivered's role, a project field's name), and eventPersonMarks those every person's login
// holds: a person actor's kind, which is all a payload like artifact.approved's holds of its
// reviewer, or the name of its field, each in quotes. A payload that holds no key of
// eventNamingKeys and none of these names no row a read could leave out, and is not decoded
// (payloadMayNameRows).
var (
	eventNameMarks   = [][]byte{[]byte("session"), []byte("role"), []byte("project")}
	eventPersonMarks = func() [][]byte {
		marks := [][]byte{[]byte(`"user"`)}
		for _, field := range slices.Concat(eventPersonFields, eventPersonListFields) {
			if mark := []byte(`"` + field + `"`); !slices.ContainsFunc(marks, func(held []byte) bool { return bytes.Equal(held, mark) }) {
				marks = append(marks, mark)
			}
		}
		return marks
	}()
)

func payloadMayNameRows(raw json.RawMessage, persons bool) bool {
	holds := func(marks [][]byte) bool {
		return slices.ContainsFunc(marks, func(mark []byte) bool { return bytes.Contains(raw, mark) })
	}
	return holds(eventNamingKeys) || holds(eventNameMarks) || persons && holds(eventPersonMarks)
}

// childEventTypes are the events a parent issue hears of its child (issue_patch.go): the child's
// add, its removal and each move of its status, each naming the child under child_key.
const childEventTypes = `('child.added', 'child.removed', 'child.status')`

// hiddenChildEvent passes an event, under the events alias event, of childEventTypes whose
// child_key names what the viewer bound at viewerParam may not read (issueKeyHiddenSQLIn): a child
// of a project the viewer does not see, and a key no issue holds whose prefix names such a project,
// so the event of a missing child answers as one of a hidden child. A held read leaves such an
// event out in its own statement rather than leaving out its child_key: the event says only that
// the parent has that child and how the child moves, which the parent's progress leaves out, and
// only the statement can keep it out of a page's limit, offset and total. The child is read in
// public, so a read at a cut judges it as it stands now. The test is a one-row subquery behind
// offset 0, so each child event probes issues_pkey and projects_pkey: in the page's own statement
// Postgres may turn an exists into a hash of every issue, built by a scan of issues for every page
// read.
func hiddenChildEvent(event, viewerParam string) string {
	return `(` + event + `.type in ` + childEventTypes + ` and (select ` +
		issueKeyHiddenSQLIn("public.", event+".payload->>'child_key'", viewerParam) + `
		offset 0))`
}

// hiddenNameStatements answer which of the names $1 of one kind the viewer bound at $2 does not
// see: an ask by the issue or the document that owns it (access.OwnedRowClause over the owner it
// joins, ItemOwnerClause's rule), a document by its project or its conversation
// (access.DocumentClause), a session by access.SessionClause (access.HiddenSessions, the statement
// for the viewer's kind), a role by access.RoleClause, a person by access.PersonClause, a project by
// access.ProjectClause and a message by access.MessageClause. An ask, a document, a project or a
// message no row holds is none of them; a session that neither a pair nor a listener record places
// is one while a project is private, since SessionClause then passes it to no viewer but its own.
// An ask, a document or a message is named by its id as text, and an id's text is the lower-case
// hyphenated uuid alone, so hiddenRowNames sends only the names of that spelling (canonicalIDs) and
// each statement probes its table's primary key, reading the list as uuids: an id in a payload of
// any other spelling names no row, and reaches no statement. Each kind is its own statement, sent
// only for a kind the answer names, so a page that names sessions alone plans no clause of the other
// kinds.
//
// An ask, a document and a message are read by their project where one owns them, and otherwise by
// their conversation's parties (access.PartyClause). A statement that binds PartyClause took 0.35
// to 0.5 ms to plan on the measurement database, a prepared one a custom plan at each execution,
// where the project's rule alone plans in hundredths of that. So sql reads the project's rule alone,
// answering each name it hides with false and each of a conversation no project owns with true, and
// only those of a conversation are judged by the whole clause, conversation, in a second batch.
var hiddenNameStatements = []struct {
	kind namedRow
	// byID is set for a kind named by a uuid's text, whose names canonicalIDs narrows first.
	byID              bool
	sql, conversation string
}{
	{namedAskID, true, `select a.id::text, coalesce(ask_issue.project_key, ask_document.project_key) is null from public.asks a
		left join public.issues ask_issue on ask_issue.key = a.issue_key
		left join public.artifacts ask_document on ask_document.id = a.artifact_id
		where a.id = any($1::text[]::uuid[]) and (coalesce(ask_issue.project_key, ask_document.project_key) is null
			or not ` + access.ProjectClause("coalesce(ask_issue.project_key, ask_document.project_key)", "$2") + `)`,
		`select a.id::text from public.asks a
		left join public.issues ask_issue on ask_issue.key = a.issue_key
		left join public.artifacts ask_document on ask_document.id = a.artifact_id
		where a.id = any($1::text[]::uuid[]) and not ` +
			access.OwnedRowClause("coalesce(ask_issue.project_key, ask_document.project_key)", "ask_document.session_id", "$2")},
	{namedDocumentID, true, `select d.id::text, d.project_key is null from public.artifacts d
		where d.id = any($1::text[]::uuid[]) and (d.project_key is null or not ` + access.ProjectClause("d.project_key", "$2") + `)`,
		`select d.id::text from public.artifacts d
		where d.id = any($1::text[]::uuid[]) and not ` + access.DocumentClause("d", "$2")},
	{namedSession, false, "", ""},
	{namedRole, false, `select named_role.name from unnest($1::text[]) as named_role (name)
		where not ` + access.RoleClause("named_role.name", "$2"), ""},
	{namedPerson, false, `select named_person.login from unnest($1::text[]) as named_person (login)
		where not ` + access.PersonClause("named_person.login", "$2"), ""},
	{namedProject, false, `select named_project.key from public.projects named_project
		where named_project.key = any($1::text[]) and not ` + access.ProjectClause("named_project.key", "$2"), ""},
	{namedMessage, true, `select m.id::text, m.issue_key is null from public.messages m
		where m.id = any($1::text[]::uuid[]) and (m.issue_key is null or not ` + access.IssueProjectClause("m.issue_key", "$2") + `)`,
		`select m.id::text from public.messages m
		where m.id = any($1::text[]::uuid[]) and not ` + access.MessageClause("m", "$2")},
}

// canonicalIDs is each of names that is a uuid spelled as an id's text reads, lower case with
// hyphens; a name of any other spelling names no row.
func canonicalIDs(names []string) []string {
	return slices.DeleteFunc(names, func(name string) bool {
		parsed, err := uuid.Parse(name)
		return err != nil || parsed.String() != name
	})
}

// leaveOutHiddenNames leaves out of each of events every name of a row viewer does not see, for a
// handler that holds its rows to viewer (heldViewer) and writes them through WriteJSON. An event
// the caller sees can name a row of a project it does not see: an issue's blocker, parent, child or
// ancestor, the issue a check result or a pull request was recorded on with the result, a node a
// write moved the references of (model.ChangedReference), or the document an ask or a comment
// anchors. It can also name a session (access.SessionClause), a role (access.RoleClause), a person
// (access.PersonClause), a project (access.ProjectClause) or a message (access.MessageClause) the
// caller may not see: as its own actor (leaveOutActor), or in its payload as an author, a target, a
// delivery's recipient, a role's holder, an assignee, a login whose Inbox the write moved, the
// project an actor's token names or the message an ask's rewrite asked its session in
// (leaveOutWho). Each such name is left out (leaveOutNames), and so is each priority an issue
// event's advances say the issue inherits through an issue the caller does not see
// (holdEventAdvances), and every other payload stays as the database returned it. Which rows hide
// is read as it stands now, at a cut too (hiddenIssueKeys), and a name of no row hides nothing but
// an issue key whose prefix names a project the viewer does not see (issueKeyHiddenSQL). The
// project the event's own actor's token names is left to the answer hold (holdAnswers), which
// holds the JSON of every held answer as it is written, payloads included.
func (s *server) leaveOutHiddenNames(ctx context.Context, viewer model.Viewer, events []model.Event) error {
	_, err := leftOutHiddenNames(ctx, s.deps.Store.Pool, viewer, events, false, s.advancesHoldOf(ctx))
	return err
}

// leftOutHiddenNames is leaveOutHiddenNames over q, answering every name it left out by its kind:
// what a held caller's validator of an issue's feed covers beside the page (heldFeedETag). Where
// asBytes is set it leaves out the project each event's own actor's token names too
// (leaveOutActorProject), for an answer written as bytes, as the answer hold does too. hold is how
// the issues' inherited advances are held (holdEventAdvances).
func leftOutHiddenNames(ctx context.Context, q queryer, viewer model.Viewer, events []model.Event, asBytes bool, hold advancesHold) (rowNames, error) {
	payloads := make([]map[string]any, len(events))
	// The priorities the page's issue events say each issue inherits, by the issue's key.
	inherits := map[string]map[string]bool{}
	named := newRowNames()
	collect := named.collect(!viewer.Open)
	// The project an event is of is one the caller sees, or the event would not be read, and
	// nearly every payload names it; reading it as a name would ask the database every time.
	var own string
	collectNamed := func(kind namedRow, name string) bool {
		return (kind != namedProject || name != own) && collect(kind, name)
	}
	for index := range events {
		own = events[index].Project
		leaveOutActor(&events[index].Actor, collectNamed)
		if asBytes {
			leaveOutActorProject(&events[index].Actor, collectNamed)
		}
		raw, ok := events[index].Payload.(json.RawMessage)
		if !ok {
			return rowNames{}, fmt.Errorf("decode %s payload: expected raw JSON", events[index].Type)
		}
		if !payloadMayNameRows(raw, !viewer.Open) {
			continue
		}
		// A number keeps the text it has, so a payload written again reads each one unchanged.
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&payloads[index]); err != nil {
			// A payload that is no object names no row this reads.
			payloads[index] = nil
			continue
		}
		leaveOutNames(events[index].Type, payloads[index], collectNamed)
		if key, entries := issueEventAdvances(events[index].Type, payloads[index]); key != "" {
			for _, entry := range entries {
				if id, inherited := inheritedAdvance(entry); inherited {
					if inherits[key] == nil {
						inherits[key] = map[string]bool{}
					}
					inherits[key][id] = true
				}
			}
		}
	}
	hidden, err := hiddenRowNames(ctx, q, viewer, named)
	if err != nil {
		return hidden, err
	}
	if err := holdEventAdvances(ctx, q, viewer, inherits, hidden, hold); err != nil {
		return rowNames{}, err
	}
	if hidden.empty() {
		return hidden, nil
	}
	for index, payload := range payloads {
		leaveOutActor(&events[index].Actor, hidden.hides)
		if asBytes {
			leaveOutActorProject(&events[index].Actor, hidden.hides)
		}
		if payload == nil {
			continue
		}
		left := leaveOutNames(events[index].Type, payload, hidden.hides)
		if left = leaveOutInheritedAdvances(events[index].Type, payload, hidden.hides) || left; !left {
			continue
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			return rowNames{}, fmt.Errorf("encode %s payload: %w", events[index].Type, err)
		}
		events[index].Payload = json.RawMessage(encoded)
	}
	return hidden, nil
}

// holdEventAdvances adds to hidden, as namedAdvance, each priority of inherits, the priorities a
// page's issue events say each issue inherits by the issue's key, that the issue reaches through
// no issue on the stretch of its parent chain viewer sees (holdInheritedAdvances), in one statement
// for the whole page however many of its events name an issue.
func holdEventAdvances(ctx context.Context, q queryer, viewer model.Viewer, inherits map[string]map[string]bool, hidden rowNames, hold advancesHold) error {
	if len(inherits) == 0 {
		return nil
	}
	keys := slices.Sorted(maps.Keys(inherits))
	lists := make([]*[]model.IssueAdvance, len(keys))
	for index, key := range keys {
		entries := make([]model.IssueAdvance, 0, len(inherits[key]))
		for _, id := range slices.Sorted(maps.Keys(inherits[key])) {
			entries = append(entries, model.IssueAdvance{ID: id, Inherited: true})
		}
		lists[index] = &entries
	}
	if err := holdInheritedAdvances(ctx, q, viewer, keys, lists, hold); err != nil {
		return err
	}
	for index, key := range keys {
		for id := range inherits[key] {
			if !slices.Contains(*lists[index], model.IssueAdvance{ID: id, Inherited: true}) {
				hidden[namedAdvance][advanceName(key, id)] = true
			}
		}
	}
	return nil
}

// issueEventAdvances is the key of the issue an issue event's payload is and the entries of its
// advances, and "" for any other payload: only an issue's advances inherit through its parents.
func issueEventAdvances(eventType string, payload map[string]any) (string, []any) {
	key, _ := payload["key"].(string)
	entries, _ := payload["advances"].([]any)
	if !strings.HasPrefix(eventType, "issue.") || len(entries) == 0 {
		return "", nil
	}
	return key, entries
}

// inheritedAdvance is the priority an entry of an issue's advances names, and whether the issue
// inherits it rather than stating it.
func inheritedAdvance(entry any) (string, bool) {
	fields, _ := entry.(map[string]any)
	id, named := fields["id"].(string)
	return id, named && fields["inherited"] == true
}

// advanceName is the name of a priority issueKey inherits (namedAdvance).
func advanceName(issueKey, id string) string { return issueKey + " " + id }

// leaveOutInheritedAdvances leaves out of an issue event's advances each entry the issue inherits
// that hides answers true for (namedAdvance), and reports whether it left out any.
func leaveOutInheritedAdvances(eventType string, payload map[string]any, hides func(kind namedRow, name string) bool) bool {
	key, entries := issueEventAdvances(eventType, payload)
	if key == "" {
		return false
	}
	kept, dropped := withoutHiddenValues(entries, func(entry any) bool {
		id, inherited := inheritedAdvance(entry)
		return inherited && hides(namedAdvance, advanceName(key, id))
	})
	if dropped {
		payload["advances"] = kept
	}
	return dropped
}

// leaveOutHiddenActors leaves out of each of actors the session and the person viewer may not see,
// as leaveOutHiddenNames leaves them out of an event's own actor (leaveOutActor), and leaves the
// project an actor's token names to the answer hold, as there.
func (s *server) leaveOutHiddenActors(ctx context.Context, viewer model.Viewer, actors []*model.Actor) error {
	named := newRowNames()
	collect := named.collect(!viewer.Open)
	for _, actor := range actors {
		leaveOutActor(actor, collect)
	}
	hidden, err := hiddenRowNames(ctx, s.deps.Store.Pool, viewer, named)
	if err != nil {
		return err
	}
	for _, actor := range actors {
		leaveOutActor(actor, hidden.hides)
	}
	return nil
}

// hiddenRowNames is each of named that names a row viewer does not see, read over q: an issue's key
// by issueKeyHiddenSQL (hiddenIssueKeysStatement), and every other kind by its statement of
// hiddenNameStatements, the kinds named holds sent in one batch, and the names of a conversation
// those answer in one more. More issues than hiddenIssueKeysKeptPlan are read apart, by
// hiddenIssueKeys, under a plan made for their keys, which a statement of a batch cannot ask for.
// Each runs with no cut, so a read at a cut reads each row as it stands now, as hiddenIssueKeys
// does.
func hiddenRowNames(ctx context.Context, q queryer, viewer model.Viewer, named rowNames) (rowNames, error) {
	hidden := newRowNames()
	seen := access.VisibilityArgument(viewer)
	batch := &pgx.Batch{}
	if keys := sortedNames(named[namedIssueKey]); len(keys) > hiddenIssueKeysKeptPlan {
		issues, err := hiddenIssueKeys(ctx, q, viewer, keys)
		if err != nil {
			return rowNames{}, err
		}
		hidden[namedIssueKey] = issues
	} else if len(keys) > 0 {
		queueHiddenNames(batch, hiddenIssueKeysStatement, keys, seen, hidden[namedIssueKey])
	}
	conversations := map[namedRow][]string{}
	for _, statement := range hiddenNameStatements {
		names := sortedNames(named[statement.kind])
		if statement.byID {
			names = canonicalIDs(names)
		}
		if len(names) == 0 {
			continue
		}
		sql, kind := statement.sql, statement.kind
		if kind == namedSession {
			var reads bool
			if sql, reads = access.HiddenSessions(viewer); !reads {
				continue
			}
		}
		if statement.conversation == "" {
			queueHiddenNames(batch, sql, names, seen, hidden[kind])
			continue
		}
		batch.Queue(sql, names, seen).Query(func(rows pgx.Rows) error {
			for rows.Next() {
				var name string
				var conversation bool
				if err := rows.Scan(&name, &conversation); err != nil {
					return err
				}
				if conversation {
					conversations[kind] = append(conversations[kind], name)
				} else {
					hidden[kind][name] = true
				}
			}
			return rows.Err()
		})
	}
	if err := sendHiddenNames(ctx, q, batch); err != nil {
		return rowNames{}, err
	}
	batch = &pgx.Batch{}
	for _, statement := range hiddenNameStatements {
		if names := conversations[statement.kind]; len(names) > 0 {
			queueHiddenNames(batch, statement.conversation, names, seen, hidden[statement.kind])
		}
	}
	if err := sendHiddenNames(ctx, q, batch); err != nil {
		return rowNames{}, err
	}
	return hidden, nil
}

// queueHiddenNames queues sql over names for the viewer bound as seen, adding each name it answers
// to found.
func queueHiddenNames(batch *pgx.Batch, sql string, names []string, seen []byte, found map[string]bool) {
	batch.Queue(sql, names, seen).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				return err
			}
			found[name] = true
		}
		return rows.Err()
	})
}

// sortedNames is the names a statement of hiddenNameStatements reads, in its order: sorted in byte
// order, the order of session_projects_session_c, so a read keyed on them walks its index forward
// once (access.HiddenSessions' statement for an open viewer says what that order costs), and in no
// order a map's iteration left them in, which would make one page's plan unlike the next's.
func sortedNames(names map[string]bool) []string {
	return slices.Sorted(maps.Keys(names))
}

// sendHiddenNames sends batch over q, with no cut, unless it holds no statement.
func sendHiddenNames(ctx context.Context, q queryer, batch *pgx.Batch) error {
	if batch.Len() == 0 {
		return nil
	}
	if err := q.SendBatch(asof.WithoutCut(ctx), batch).Close(); err != nil {
		return fmt.Errorf("read which named rows the caller does not see: %w", err)
	}
	return nil
}

// leaveOutNames passes hides each name payload holds of a row besides its event's own owner, every
// one of them, and leaves out each one hides answers true for. A field that holds one issue's key
// (eventIssueKeyFields) reads maskedField's value; a check result whose issue hides reads no
// result_id either, since the result is that issue's row, while the check's own ids stay; and an
// issue whose priority comes from a hidden issue reads no resolved_priority either, as every issue
// row answers it (keptPriority). A list of keys (eventIssueKeyListFields, a forced create's past)
// and references_changed keep every other entry. An anchor on a hidden document reads null, with
// no anchor_artifact, since its quote is that document's text, and an ask's scope_artifact_id,
// absent from a payload of no document, is left out. So is every name of a session, a role, a
// person, a project or a message, at any depth (leaveOutWho), and role.undelivered's role, the
// name of the role whose copy reached no session, reads "", as its type writes no null there. It
// reports whether it left out any.
func leaveOutNames(eventType string, payload map[string]any, hides func(kind namedRow, name string) bool) bool {
	names := func(kind namedRow, value any) bool {
		name, ok := value.(string)
		return ok && hides(kind, name)
	}
	left, resultHidden, priorityHidden := false, false, false
	for _, field := range eventIssueKeyFields {
		if names(namedIssueKey, payload[field]) {
			payload[field], left = maskedField(eventType, field), true
			resultHidden = resultHidden || field == "issue"
			priorityHidden = priorityHidden || field == "priority_from"
		}
	}
	if _, carried := payload["result_id"]; resultHidden && carried {
		payload["result_id"] = maskedField(eventType, "result_id")
	}
	if _, carried := payload["resolved_priority"]; priorityHidden && carried {
		payload["resolved_priority"] = nil
	}
	issueKey := func(value any) bool { return names(namedIssueKey, value) }
	for _, field := range eventIssueKeyListFields {
		if list, ok := payload[field].([]any); ok {
			if kept, dropped := withoutHiddenValues(list, issueKey); dropped {
				payload[field], left = kept, true
			}
		}
	}
	if forced, ok := payload["forced"].(map[string]any); ok {
		if past, ok := forced["past"].([]any); ok {
			if kept, dropped := withoutHiddenValues(past, issueKey); dropped {
				forced["past"], left = kept, true
			}
		}
	}
	if references, ok := payload[model.ReferencesChangedKey].([]any); ok {
		if kept, dropped := withoutHiddenValues(references, func(value any) bool { return changedReferenceHides(value, names) }); dropped {
			payload[model.ReferencesChangedKey], left = kept, true
		}
	}
	if anchor, ok := payload["anchor"].(map[string]any); ok && names(namedDocumentID, anchor["artifact_id"]) {
		payload["anchor"], left = nil, true
		delete(payload, "anchor_artifact")
	}
	if names(namedDocumentID, payload["scope_artifact_id"]) {
		delete(payload, "scope_artifact_id")
		left = true
	}
	if eventType == "role.undelivered" && names(namedRole, payload["role"]) {
		payload["role"], left = "", true
	}
	return leaveOutWho(eventType, payload, hides) || left
}

// changedReferenceHides reports whether the references_changed entry value names a row names
// answers true for: the node it is, by its kind (an issue by its key, an ask or a document by its
// id, a block by its document's artifact_id), or the issue or the document whose list holds an
// ask's row.
func changedReferenceHides(value any, names func(kind namedRow, value any) bool) bool {
	entry, ok := value.(map[string]any)
	if !ok {
		return false
	}
	hides := false
	switch entry["kind"] {
	case "issue":
		hides = names(namedIssueKey, entry["id"])
	case "ask":
		hides = names(namedAskID, entry["id"])
	case "artifact":
		hides = names(namedDocumentID, entry["id"])
	}
	// Each name is passed whatever the one before it answered, so a pass that reads the names of a
	// page meets every one of them.
	hides = names(namedIssueKey, entry["issue_key"]) || hides
	return names(namedDocumentID, entry["artifact_id"]) || hides
}

// withoutHiddenValues is values with each value hidden answers true for left out, and whether any
// was. It asks hidden of every value, and copies values only once one is left out.
func withoutHiddenValues(values []any, hidden func(any) bool) ([]any, bool) {
	var kept []any
	for index, value := range values {
		switch {
		case hidden(value):
			if kept == nil {
				kept = append(make([]any, 0, len(values)), values[:index]...)
			}
		case kept != nil:
			kept = append(kept, value)
		}
	}
	if kept == nil {
		return values, false
	}
	return kept, true
}

// leaveOutActor passes hides every name actor, an event's own, holds, and leaves out each one hides
// answers true for. A session or a person reads as an actor of its kind with no id: the shape a
// personal token's actor already has (personalTokenActor), where a null would not do, since an
// event's actor is never null. A session's owner is left out, and so is the session an act names,
// which then proves none.
func leaveOutActor(actor *model.Actor, hides func(kind namedRow, name string) bool) {
	switch {
	case actor.ID == "":
	case actor.Kind == "session" && hides(namedSession, actor.ID), actor.Kind == "user" && hides(namedPerson, actor.ID):
		*actor = model.Actor{Kind: actor.Kind}
		return
	}
	if actor.Owner != nil && *actor.Owner != "" && hides(namedPerson, *actor.Owner) {
		actor.Owner = nil
	}
	if actor.Act != nil && actor.Act.Session != "" && hides(namedSession, actor.Act.Session) {
		actor.Act.Session, actor.Act.SessionProven = "", false
	}
}

// leaveOutActorProject leaves out the project actor's token names (model.Actor.Project) where hides
// answers true for it, for an answer written as bytes; the answer hold (holdAnswers) leaves the same
// project out of the JSON of every held answer.
func leaveOutActorProject(actor *model.Actor, hides func(kind namedRow, name string) bool) {
	if actor.Project != nil && *actor.Project != "" && hides(namedProject, *actor.Project) {
		actor.Project = nil
	}
}

// leaveOutWho passes hides every name of a session, a role, a person, a project or a message object
// holds, at any depth, and leaves out each one hides answers true for. A field's name says what it
// names: an actor (kind session or user) by its id, a session actor by its owner too and an act by
// its session, a field whose name ends in session or session_id by a session's id, one whose name
// ends in route or target by a route (session:<id> or role:<name>), one of eventPersonFields by a
// login, one of eventProjectFields (an issue's, a document's, a comment's project_key) by a
// project's key, an ask rewrite's question_message by a message's id, and a list whose name ends in
// sessions or targets, or is one of eventPersonListFields, by ids, routes or logins. An actor is
// read the same wherever it sits, a field's value, a list's entry (a version's authors) or deeper:
// one whose id hides reads as its kind with no id where it is a field's value (leaveOutActor) and
// is left out where it is a list's entry, and every object reached is checked as an actor (kind
// session or user) for an owner, which only a session has, and for the project its token names, so
// a visible actor names no hidden person and no hidden project; each is left out, as the writer
// pass leaves the project out of a model.Actor, which no pass reads in a payload. The act's session
// is left out, and a field reads maskedField. A list leaves out each entry that names one
// (entryHides): an id, a route, a login, an actor, or a record of a session or a role, a delivery
// attempt, a mention, a follower or a role holder. An object whose own session_id or target names
// one is such a record as a whole, a receipt or a follow, so its title and its error, the
// listener's name for the session and its reason, which can spell the session's id or the role's
// name, read "" too, as their types write no null there. A message whose target names one keeps
// none of its deliveries: each is an attempt to that target, and a failed one's error spells it.
// It reports whether it left out any.
func leaveOutWho(eventType string, object map[string]any, hides func(kind namedRow, name string) bool) bool {
	left, record, targeted := false, false, false
	if owner, ok := object["owner"].(string); ok && owner != "" && object["kind"] == "session" && hides(namedPerson, owner) {
		delete(object, "owner")
		left = true
	}
	if project, ok := object["project"].(string); ok && project != "" && (object["kind"] == "session" || object["kind"] == "user") &&
		hides(namedProject, project) {
		delete(object, "project")
		left = true
	}
	for key, value := range object {
		switch value := value.(type) {
		case string:
			if fieldHides(key, value, hides) {
				object[key], left = maskedField(eventType, key), true
				record = record || key == "session_id" || key == "target"
				targeted = targeted || key == "target"
			}
		case map[string]any:
			switch {
			case actorHides(value, hides):
				object[key], left = map[string]any{"kind": value["kind"], "id": ""}, true
			case key == "act":
				if session, ok := value["session"].(string); ok && session != "" && hides(namedSession, session) {
					delete(value, "session")
					delete(value, "session_proven")
					left = true
				}
			default:
				left = leaveOutWho(eventType, value, hides) || left
			}
		case []any:
			kept, dropped := withoutHiddenValues(value, func(entry any) bool { return entryHides(key, entry, hides) })
			if dropped {
				object[key], left = kept, true
			}
			for _, entry := range kept {
				if entry, ok := entry.(map[string]any); ok {
					left = leaveOutWho(eventType, entry, hides) || left
				}
			}
		}
	}
	if record {
		for _, field := range [...]string{"title", "error"} {
			if _, carried := object[field]; carried {
				object[field] = ""
			}
		}
	}
	if _, carried := object["deliveries"].([]any); carried && targeted {
		object["deliveries"] = []any{}
	}
	return left
}

// maskedField is what a field of a payload of eventType reads once its name is left out
// (leaveOutNames, leaveOutWho), so that no reader's contract changes: null where the payload's
// written schema (packages/contracts/src) declares the field nullable, and "" where it declares a
// string that is never null, as an actor's id reads. Nullable: an issue's parent, priority_from,
// route and assignee, a project's default assignee, an ask's asked_of and asked_of_by, a message's
// target (messagePostEventTypes), comment.delivery's and a document's session_id,
// project.controller_changed's session and previous_session, and
// issue.pull_request_attribution_changed's from and to; and suppressed_route_session_id, which no
// written schema declares and Go writes as a pointer. Every other field this masks is a string:
// child.*'s child_key, result.*'s issue and result_id, a receipt's or a follow's session_id and
// target, a thread's target, a suppressed route, a project's key, a login, an answer's user and an
// ask rewrite's question_message.
func maskedField(eventType, key string) any {
	switch key {
	case "parent", "priority_from", "route", "assignee", "asked_of", "asked_of_by", "suppressed_route_session_id":
		return nil
	case "from", "to":
		if eventType == "issue.pull_request_attribution_changed" {
			return nil
		}
	case "session", "previous_session":
		if eventType == "project.controller_changed" {
			return nil
		}
	case "session_id":
		if eventType == "comment.delivery" || strings.HasPrefix(eventType, "artifact.") {
			return nil
		}
	case "target":
		if slices.Contains(messagePostEventTypes, eventType) {
			return nil
		}
	}
	return ""
}

// messagePostEventTypes are the events whose payload is the message itself (model.Message).
var messagePostEventTypes = []string{"message.created", "message.answered", "message.edited", "message.deleted"}

// eventProjectFields are the payload fields whose value is a project's key: an actor's, an issue's
// and a document's project, and a comment's project_key.
var eventProjectFields = []string{"project", "project_key"}

// fieldHides reports whether the field key, holding value, names a session, a role, a person, a
// project or a message hides answers true for, as leaveOutWho reads a field's name. An empty value
// names nothing.
func fieldHides(key, value string, hides func(kind namedRow, name string) bool) bool {
	switch {
	case value == "":
		return false
	case strings.HasSuffix(key, "session"), strings.HasSuffix(key, "session_id"):
		return hides(namedSession, value)
	case strings.HasSuffix(key, "route"), strings.HasSuffix(key, "target"):
		if id, ok := strings.CutPrefix(value, "session:"); ok {
			return id != "" && hides(namedSession, id)
		}
		name, ok := strings.CutPrefix(value, "role:")
		return ok && name != "" && hides(namedRole, name)
	case slices.Contains(eventPersonFields, key):
		return hides(namedPerson, value)
	case slices.Contains(eventProjectFields, key):
		return hides(namedProject, value)
	case key == "question_message":
		return hides(namedMessage, value)
	}
	return false
}

// entryHides reports whether entry, of the list named key, names a session, a role or a person
// hides answers true for: an id in a list whose name ends in sessions, a route in one whose name
// ends in targets, a login in one of eventPersonListFields, an actor that is one, or a record whose
// own session, session_id or target names one. It asks hides of each name the entry holds, whatever
// the one before it answered.
func entryHides(key string, entry any, hides func(kind namedRow, name string) bool) bool {
	switch entry := entry.(type) {
	case string:
		switch {
		case strings.HasSuffix(key, "sessions"):
			return fieldHides("session", entry, hides)
		case strings.HasSuffix(key, "targets"):
			return fieldHides("target", entry, hides)
		case slices.Contains(eventPersonListFields, key):
			return entry != "" && hides(namedPerson, entry)
		}
	case map[string]any:
		hidden := actorHides(entry, hides)
		for _, field := range [...]string{"session", "session_id", "target"} {
			if value, ok := entry[field].(string); ok {
				hidden = fieldHides(field, value, hides) || hidden
			}
		}
		return hidden
	}
	return false
}

// actorHides reports whether value is an actor, a session (kind session) or a person (kind user),
// that hides answers true for.
func actorHides(value map[string]any, hides func(kind namedRow, name string) bool) bool {
	id, ok := value["id"].(string)
	switch {
	case !ok || id == "":
		return false
	case value["kind"] == "session":
		return hides(namedSession, id)
	case value["kind"] == "user":
		return hides(namedPerson, id)
	}
	return false
}
