package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A reader reads an event it may read that names an issue it may not read as it would read that
// event where no such issue existed. Row security on events decides which events a reader reads,
// by each event's own owner, and reads nothing of the payload, which can name other issues: the
// child on its parent's child.status, child.added and child.removed, the parent, the ancestors,
// the blockers and the issue the priority comes from on an issue's own issue.created,
// issue.updated and issue.closed, the issues the near-copy refusal named on a forced create, the
// issue a result was recorded on, on the check's issue, the other issue of a pull request's move,
// and each node a graph write moved (references_changed): an issue, a document, an ask or a block
// of a document. An event whose subject is the hidden issue - a child.* event of a hidden child, a
// result recorded on a hidden issue - or a message.accepted event of a session the reader does not
// see is not served: each statement that pages the log leaves it out (servedEventsCondition), so a
// page's limit, its cursor and its count hold only the events the reader is served, and the masks
// drop it from the live socket's frames, which no statement pages. Every other field reads as it
// reads where the hidden issue does not exist, and
// references_changed keeps only the nodes whose own rows the reader may read
// (maskIssueNamingPayload). One statement under the reader's viewer reads which of the issues,
// documents and asks a page names the reader may read (readableRowsOf), and a row it does not
// answer reads as hidden. With no viewer (the server's own work, the relay's page) or a viewer
// that sees every project (model.Viewer.SeesEveryProject), nothing is read or left out and every
// event is answered as stored. A stored event is never rewritten: the log is the record of what
// happened, and only what is read is masked.

// maskEventsForReader is events as the request's viewer reads them: each event that names an issue
// or another row the viewer may not read as maskHiddenIssueEvents answers it, then each receipt
// and delivery of a session the viewer does not see as maskDeliveryEvents answers it, in events'
// own order. changed reports, for each event answered, whether either rewrote its payload, so a
// caller holding an encoding of the event (the live events socket) encodes that one again; with no
// viewer, or one that sees every project, it answers events as they are, changed nil, and reads
// nothing. Every read of the event log a reader is answered goes through it: the issue's and the
// document's event feeds, the whole log of both versions and the live socket's replay
// (readEventRows), and the live socket's frames (maskRelayedEvents).
func (s *server) maskEventsForReader(ctx context.Context, q queryer, events []model.Event) ([]model.Event, []bool, error) {
	shown, rewritten, err := maskHiddenIssueEvents(ctx, q, events)
	if err != nil {
		return nil, nil, err
	}
	masked, changed, err := s.maskDeliveryEvents(ctx, q, shown)
	if err != nil || len(rewritten) == 0 {
		return masked, changed, err
	}
	if changed == nil {
		changed = make([]bool, len(masked))
	}
	for index, event := range masked {
		changed[index] = changed[index] || rewritten[event.ID]
	}
	return masked, changed, nil
}

// maskHiddenIssueEvents is events as the request's viewer reads the rows they name (above), in
// events' own order, with the id of each event whose payload it rewrote. It reads each payload of
// a kind that can name a row once, reads which of the rows they name the viewer may read in one
// statement through q (readableRowsOf), and rewrites only the payloads that name one it may not.
func maskHiddenIssueEvents(ctx context.Context, q queryer, events []model.Event) ([]model.Event, map[int64]bool, error) {
	if readerReadsEveryIssue(ctx) {
		return events, nil, nil
	}
	// The members of each payload read, by the event's place; made at the first, so a page that
	// names no row allocates nothing for it.
	var members [][]payloadMember
	var named pageRows
	for index, event := range events {
		payload := eventPayloadJSON(event)
		if !eventMayNameIssues(event.Type, payload) {
			continue
		}
		found, err := objectMembers(payload)
		if err != nil {
			return nil, nil, fmt.Errorf("read the payload of %s %d: %w", event.Type, event.ID, err)
		}
		// A sight that reports no row hidden rewrites nothing, and is asked of every row the
		// payload names in a field the mask reads: the rows the statement below reads.
		if _, _, _, err := maskIssueNamingPayload(event.Type, found, named.add); err != nil {
			return nil, nil, fmt.Errorf("read the rows %s %d names: %w", event.Type, event.ID, err)
		}
		if members == nil {
			members = make([][]payloadMember, len(events))
		}
		members[index] = found
	}
	if members == nil {
		return events, nil, nil
	}
	readable, err := readableRowsOf(ctx, q, named)
	// Where the viewer may read every row the first pass was asked of, the second is asked of
	// the same rows and answers each as the first did, so it rewrites nothing.
	if err != nil || readable.every {
		return events, nil, err
	}
	shown := make([]model.Event, 0, len(events))
	rewritten := map[int64]bool{}
	for index, event := range events {
		if members[index] == nil {
			shown = append(shown, event)
			continue
		}
		masked, changed, drop, err := maskIssueNamingPayload(event.Type, members[index], readable.hidden)
		if err != nil {
			return nil, nil, fmt.Errorf("mask the rows %s %d names: %w", event.Type, event.ID, err)
		}
		if drop {
			continue
		}
		if changed {
			event.Payload = encodeObjectMembers(masked)
			rewritten[event.ID] = true
		}
		shown = append(shown, event)
	}
	return shown, rewritten, nil
}

// The kinds of row a payload names that readableRowsOf reads, each spelled as a node of
// references_changed spells its kind (model.ChangedReference): an issue by its key, and a document
// or a file (artifact) and an ask by its id.
const (
	rowIssue    = "issue"
	rowArtifact = "artifact"
	rowAsk      = "ask"
)

// rowSight reports whether the reader may not read the row of kind (rowIssue, rowArtifact or
// rowAsk) whose key or id is id. A mask asks it of each row a payload names in a field it reads.
type rowSight func(kind, id string) bool

// pageRows is every row a page's payloads name in a field the mask reads, by kind, as the first
// pass of maskHiddenIssueEvents was asked of them (add): the statement readableRowsOf sends reads
// these.
type pageRows struct {
	issues, artifacts, asks []string
	// other is that a row of another kind was asked of, which no statement reads and which reads
	// as hidden.
	other bool
}

// add is the first pass's rowSight: it records the row and reports it readable, so the pass
// rewrites nothing and is asked of every row the payload names.
func (rows *pageRows) add(kind, id string) bool {
	switch kind {
	case rowIssue:
		rows.issues = append(rows.issues, id)
	case rowArtifact:
		rows.artifacts = append(rows.artifacts, id)
	case rowAsk:
		rows.asks = append(rows.asks, id)
	default:
		rows.other = true
	}
	return false
}

// readableRows is the rows of a pageRows the request's viewer may read, by kind, as
// readableRowsOf read them.
type readableRows struct {
	issues, artifacts, asks map[string]bool
	// every is that the viewer may read every row the statement was asked of, and no row of
	// another kind was named.
	every bool
}

// hidden is the rowSight of the rows the viewer may read: a row is hidden unless the statement
// answered it. A row it was not asked of - one a pass that collected the page's rows did not
// visit, an id that is no uuid, a kind it does not read - reads as hidden, so a field the mask
// reads that the first pass did not visit is never served as readable.
func (rows readableRows) hidden(kind, id string) bool {
	switch kind {
	case rowIssue:
		return !rows.issues[id]
	case rowArtifact:
		return !rows.artifacts[id]
	case rowAsk:
		return !rows.asks[id]
	}
	return true
}

// readableRowsOf is which of named the request's viewer may read, read in one statement through
// q, which sends the viewer, so row security decides each by its own row: an issue by its key, a
// document or a file by its artifacts row (whose rule holds a conversation's file to its session's
// sight, as every read of an agent's files is held), and an ask by its asks row. It reads nothing
// where named names no row. A key no issue holds reads as hidden: no write of Dispatch removes an
// issue or moves its key, so a payload names only keys an issue holds, and a key nothing holds
// reads as one where no such issue exists; so does an id no row holds.
func readableRowsOf(ctx context.Context, q queryer, named pageRows) (readableRows, error) {
	var readable readableRows
	var parts []string
	var arguments []any
	asked := 0
	if keys := slices.Compact(slices.Sorted(slices.Values(named.issues))); len(keys) > 0 {
		asked += len(keys)
		readable.issues = make(map[string]bool, len(keys))
		arguments = append(arguments, keys)
		parts = append(parts, fmt.Sprintf(`select '%s', key from issues where key = any($%d)`, rowIssue, len(arguments)))
	}
	for _, kind := range []struct {
		name, table string
		ids         []string
		readable    *map[string]bool
	}{{rowArtifact, "artifacts", named.artifacts, &readable.artifacts}, {rowAsk, "asks", named.asks, &readable.asks}} {
		ids := slices.Compact(slices.Sorted(slices.Values(kind.ids)))
		asked += len(ids)
		// The uuid key is compared with uuids, which keeps its primary key: an id that is no uuid
		// names no row and is not asked of.
		keys := make([]uuid.UUID, 0, len(ids))
		for _, id := range ids {
			if key, err := uuid.Parse(id); err == nil {
				keys = append(keys, key)
			}
		}
		if len(keys) > 0 {
			*kind.readable = make(map[string]bool, len(keys))
			arguments = append(arguments, keys)
			parts = append(parts, fmt.Sprintf(`select '%s', id::text from %s where id = any($%d)`, kind.name, kind.table, len(arguments)))
		}
	}
	if len(parts) == 0 {
		readable.every = asked == 0 && !named.other
		return readable, nil
	}
	rows, err := q.Query(ctx, strings.Join(parts, " union all "), arguments...)
	if err != nil {
		return readableRows{}, fmt.Errorf("read which of the rows named the reader may read: %w", err)
	}
	defer rows.Close()
	read := 0
	for rows.Next() {
		var kind, id string
		if err := rows.Scan(&kind, &id); err != nil {
			return readableRows{}, fmt.Errorf("scan a row named: %w", err)
		}
		switch kind {
		case rowIssue:
			readable.issues[id] = true
		case rowArtifact:
			readable.artifacts[id] = true
		case rowAsk:
			readable.asks[id] = true
		}
		read++
	}
	if err := rows.Err(); err != nil {
		return readableRows{}, fmt.Errorf("read which of the rows named the reader may read: %w", err)
	}
	readable.every = read == asked && !named.other
	return readable, nil
}

// issueRowEventTypes are the event types whose payload is an issue's row, which names other issues
// (maskIssueRowPayload).
var issueRowEventTypes = map[string]bool{"issue.created": true, "issue.updated": true, "issue.closed": true}

// eventSubjectMembers is, for each event type whose subject is an issue other than the event's own,
// the payload member that names that issue: the child of a child.* event, and the issue a check's
// result was recorded on. A reader who may not read the issue is not served the event: each
// statement that pages the log leaves it out (servedEventsCondition), and maskIssueNamingPayload
// drops it from what no statement pages.
var eventSubjectMembers = map[string]string{
	"child.status": "child_key", "child.added": "child_key", "child.removed": "child_key",
	"result.recorded": "issue", "result.retracted": "issue",
}

// servedEventsSQL is the condition servedEventsCondition adds, for a statement over events e: for
// each member of eventSubjectMembers, an event of a type it names whose member is a string other
// than "", as hiddenString reads it, that names no issue the statement's viewer may read is left
// out, and so is a message.accepted event whose session_id is a string other than "", as
// deliverymask.ReadPosted reads it, that names a session the statement's viewer does not see
// (public.dispatch_session_visible, the access.SessionClause rule hiddenDeliverySessions asks). A
// part that is null - a payload with no such member, or one that is no string - is no subject, so
// the whole is "is not true" rather than "not". The members and the types are this file's
// constants.
var servedEventsSQL = func() string {
	// nonEmptyString is the test that the payload's member is a string other than "".
	nonEmptyString := func(member string) string {
		name := sqlStringList([]string{member})
		return "jsonb_typeof(e.payload->" + name + ") = 'string' and e.payload->>" + name + " <> ''"
	}
	types := map[string][]string{}
	for eventType, member := range eventSubjectMembers {
		types[member] = append(types[member], eventType)
	}
	var subjects []string
	for _, member := range slices.Sorted(maps.Keys(types)) {
		name := sqlStringList([]string{member})
		subjects = append(subjects, "(e.type in ("+sqlStringList(slices.Sorted(slices.Values(types[member])))+")"+
			" and "+nonEmptyString(member)+
			" and not exists (select 1 from issues subject where subject.key = e.payload->>"+name+"))")
	}
	subjects = append(subjects, "(e.type = 'message.accepted'"+
		" and "+nonEmptyString("session_id")+
		" and not public.dispatch_session_visible(e.payload->>'session_id'))")
	return "\n\t\tand (" + strings.Join(subjects, " or ") + ") is not true"
}()

// servedEventsCondition is the condition a statement that pages the event log, over events e, adds
// to its where clause: it leaves out each event whose subject is an issue the request's viewer may
// not read (eventSubjectMembers), under that viewer's row security, as maskIssueNamingPayload drops
// it, and each message.accepted event of a session the viewer does not see
// (public.dispatch_session_visible), as maskDeliveryEvents drops it, so that a page's limit, its
// cursor and a count of its events count only the events the page serves, and a page holds limit
// events wherever more follow. With no viewer (the relay's page on the system store), or one that
// sees every project (readerReadsEveryIssue), it is "", as neither mask drops anything then.
func servedEventsCondition(ctx context.Context) string {
	if readerReadsEveryIssue(ctx) {
		return ""
	}
	return servedEventsSQL
}

// quotedReferencesChangedName is the member references_changed as a payload writes it: neither
// jsonb nor Go's encoder writes an escape in a name of ASCII letters and underscores.
var quotedReferencesChangedName = []byte(`"` + model.ReferencesChangedKey + `"`)

// eventMayNameIssues reports whether an event of eventType with payload can name a row other than
// its own in a field maskIssueNamingPayload reads: a type whose payload names an issue, or any
// payload that holds references_changed.
func eventMayNameIssues(eventType string, payload []byte) bool {
	return issueRowEventTypes[eventType] || eventSubjectMembers[eventType] != "" ||
		eventType == delivery.AttributionEventType || bytes.Contains(payload, quotedReferencesChangedName)
}

// maskIssueNamingPayload is members, an event payload's members, as a reader reads them where each
// row hidden reports is one no such row holds, and whether that changed any of them; drop is an
// event whose subject is a hidden issue, which that reader is not served:
//
//   - child.status, child.added and child.removed of a hidden child_key are dropped, and so are
//     result.recorded and result.retracted of a result recorded on a hidden issue
//     (eventSubjectMembers).
//   - issue.pull_request_attribution_changed moved from or to nobody where the other issue is
//     hidden: a hidden from reads null, and a hidden to reads null with the source "none", which
//     is what a pull request now credited to nobody carries.
//   - issue.created, issue.updated and issue.closed read as maskIssueRowPayload says.
//   - On every payload, references_changed keeps only the nodes whose own row the reader may read
//     (maskChangedReferences).
//
// A member it rewrites keeps its place, and every other member its bytes, so the payload lists its
// members in the order the stored one does. A hidden that reports no row hidden is asked of each
// row the payload names and changes nothing, which is how maskHiddenIssueEvents finds the rows.
func maskIssueNamingPayload(eventType string, members []payloadMember, hidden rowSight) (masked []payloadMember, changed, drop bool, err error) {
	issue := func(key string) bool { return hidden(rowIssue, key) }
	switch {
	case eventSubjectMembers[eventType] != "":
		if hiddenString(members, eventSubjectMembers[eventType], issue) {
			return nil, false, true, nil
		}
	case eventType == delivery.AttributionEventType:
		if at := memberAt(members, "from"); at >= 0 {
			if changed, err = maskHiddenKey(&members[at], issue); err != nil {
				return nil, false, false, err
			}
		}
		if at := memberAt(members, "to"); at >= 0 {
			moved, err := maskHiddenKey(&members[at], issue)
			if err != nil {
				return nil, false, false, err
			}
			if moved {
				if source := memberAt(members, "source"); source >= 0 {
					members[source].value = json.RawMessage(`"none"`)
				}
				changed = true
			}
		}
	case issueRowEventTypes[eventType]:
		if changed, err = maskIssueRowPayload(members, issue); err != nil {
			return nil, false, false, err
		}
	}
	members, moved, err := maskChangedReferences(members, hidden)
	if err != nil {
		return nil, false, false, err
	}
	return members, changed || moved, false, nil
}

// maskIssueRowPayload masks the issue row an issue.created, issue.updated or issue.closed payload
// holds, in members, as the issue reads where each key hidden reports names no issue, and reports
// whether it changed any member:
//
//   - a hidden parent reads as none, null;
//   - ancestors, parent first, end before the first hidden one, so a hidden parent leaves [], a
//     root's;
//   - blocked_by and forced.past leave out each hidden key;
//   - a priority the issue takes from a hidden issue, or from one above a hidden one, reads as none:
//     priority_from and resolved_priority null. That is what the issue's own read answers it, whose
//     climb up the parent chain (refs.IssuePriorityTerms) reads each parent under the reader's row
//     security and so stops below the hidden issue.
func maskIssueRowPayload(members []payloadMember, hidden func(string) bool) (bool, error) {
	changed, parentHidden := false, false
	if at := memberAt(members, "parent"); at >= 0 {
		moved, err := maskHiddenKey(&members[at], hidden)
		if err != nil {
			return false, err
		}
		changed, parentHidden = moved, moved
	}
	var above []string
	if at := memberAt(members, "ancestors"); at >= 0 {
		var ancestors []string
		if err := json.Unmarshal(members[at].value, &ancestors); err != nil {
			return false, fmt.Errorf("read ancestors: %w", err)
		}
		end := len(ancestors)
		for index, key := range ancestors {
			if hidden(key) || (index == 0 && parentHidden) {
				end = index
				break
			}
		}
		if end < len(ancestors) {
			above = ancestors[end:]
			members[at].value = encodeKeys(ancestors[:end])
			changed = true
		}
	}
	if at := memberAt(members, "blocked_by"); at >= 0 {
		moved, err := leaveOutHiddenKeys(&members[at], hidden)
		if err != nil {
			return false, fmt.Errorf("read blocked_by: %w", err)
		}
		changed = changed || moved
	}
	if at := memberAt(members, "priority_from"); at >= 0 {
		var from *string
		if err := json.Unmarshal(members[at].value, &from); err != nil {
			return false, fmt.Errorf("read priority_from: %w", err)
		}
		if from != nil && (hidden(*from) || parentHidden || slices.Contains(above, *from)) {
			members[at].value = json.RawMessage("null")
			if resolved := memberAt(members, "resolved_priority"); resolved >= 0 {
				members[resolved].value = json.RawMessage("null")
			}
			changed = true
		}
	}
	if at := memberAt(members, "forced"); at >= 0 && !bytes.Equal(members[at].value, []byte("null")) {
		forced, err := objectMembers(members[at].value)
		if err != nil {
			return false, fmt.Errorf("read forced: %w", err)
		}
		if past := memberAt(forced, "past"); past >= 0 {
			moved, err := leaveOutHiddenKeys(&forced[past], hidden)
			if err != nil {
				return false, fmt.Errorf("read forced.past: %w", err)
			}
			if moved {
				members[at].value = encodeObjectMembers(forced)
				changed = true
			}
		}
	}
	return changed, nil
}

// maskChangedReferences is members with each node of references_changed whose own row hidden
// reports left out (changedReferenceRow), and whether it left any out: the list as the write would
// have named it where that row does not exist, absent where it names no node then, as a write that
// moved no counted node writes it (model.ReferenceChangesPayload). A node's ref, the address its
// write spelled, decides nothing.
func maskChangedReferences(members []payloadMember, hidden rowSight) ([]payloadMember, bool, error) {
	at := memberAt(members, model.ReferencesChangedKey)
	if at < 0 {
		return members, false, nil
	}
	var nodes []json.RawMessage
	if err := json.Unmarshal(members[at].value, &nodes); err != nil {
		return nil, false, fmt.Errorf("read %s: %w", model.ReferencesChangedKey, err)
	}
	kept := make([][]byte, 0, len(nodes))
	for _, raw := range nodes {
		var node model.ChangedReference
		if err := json.Unmarshal(raw, &node); err != nil {
			return nil, false, fmt.Errorf("read a node of %s: %w", model.ReferencesChangedKey, err)
		}
		if hidden(changedReferenceRow(node)) {
			continue
		}
		kept = append(kept, raw)
	}
	if len(kept) == len(nodes) {
		return members, false, nil
	}
	if len(kept) == 0 {
		return slices.Delete(members, at, at+1), true, nil
	}
	members[at].value = json.RawMessage("[" + string(bytes.Join(kept, []byte(","))) + "]")
	return members, true, nil
}

// changedReferenceRow is the kind and the key or id of the row a node of references_changed is
// judged by, for every kind refs.CountedChanges names: an issue by its key, a document or a file
// (artifact) and an ask by its own id, and a block by the document it is in (ArtifactID), or by
// the id "", which no row holds, where it names no document. A node of any other kind is answered
// as its own kind, which readableRows reads as hidden.
func changedReferenceRow(node model.ChangedReference) (kind, id string) {
	if node.Kind != "block" {
		return node.Kind, node.ID
	}
	if node.ArtifactID == nil {
		return rowArtifact, ""
	}
	return rowArtifact, *node.ArtifactID
}

// hiddenString reports whether the string member key of members names an issue hidden reports; a
// payload with no such member, or a null one, names none.
func hiddenString(members []payloadMember, key string, hidden func(string) bool) bool {
	at := memberAt(members, key)
	if at < 0 {
		return false
	}
	var value string
	return json.Unmarshal(members[at].value, &value) == nil && value != "" && hidden(value)
}

// maskHiddenKey sets member, a key or null, to null where it names an issue hidden reports, and
// reports whether it did.
func maskHiddenKey(member *payloadMember, hidden func(string) bool) (bool, error) {
	var key *string
	if err := json.Unmarshal(member.value, &key); err != nil {
		return false, fmt.Errorf("read %s: %w", member.key, err)
	}
	if key == nil || !hidden(*key) {
		return false, nil
	}
	member.value = json.RawMessage("null")
	return true, nil
}

// leaveOutHiddenKeys sets member, a list of keys, to the list with each key hidden reports left
// out, in its order, and reports whether it left any out.
func leaveOutHiddenKeys(member *payloadMember, hidden func(string) bool) (bool, error) {
	var keys []string
	if err := json.Unmarshal(member.value, &keys); err != nil {
		return false, err
	}
	all := len(keys)
	kept := slices.DeleteFunc(keys, hidden)
	if len(kept) == all {
		return false, nil
	}
	member.value = encodeKeys(kept)
	return true, nil
}

// encodeKeys is keys as a JSON list, [] for none.
func encodeKeys(keys []string) json.RawMessage {
	if keys == nil {
		keys = []string{}
	}
	encoded, _ := json.Marshal(keys)
	return encoded
}

// payloadMember is one member of a JSON object: its key, decoded, and its value's own bytes.
type payloadMember struct {
	key   string
	value json.RawMessage
}

// objectMembers is each member of object, the text of one JSON object, in the order it lists them.
func objectMembers(object []byte) ([]payloadMember, error) {
	decoder := json.NewDecoder(bytes.NewReader(object))
	if token, err := decoder.Token(); err != nil {
		return nil, err
	} else if token != json.Delim('{') {
		return nil, fmt.Errorf("a JSON object begins with {, not %v", token)
	}
	members := []payloadMember{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		// A token where an object's key stands is the key, a string.
		key, _ := token.(string)
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		members = append(members, payloadMember{key: key, value: value})
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("more text follows a JSON object")
	}
	return members, nil
}

// memberAt is the index of the last member of members whose key is key, the one a JSON reader
// takes where an object lists a key twice, or -1 for none.
func memberAt(members []payloadMember, key string) int {
	for index := len(members) - 1; index >= 0; index-- {
		if members[index].key == key {
			return index
		}
	}
	return -1
}

// encodeObjectMembers is the JSON object of members, in their order, each value as its own bytes.
func encodeObjectMembers(members []payloadMember) json.RawMessage {
	var out bytes.Buffer
	out.WriteByte('{')
	for index, member := range members {
		if index > 0 {
			out.WriteByte(',')
		}
		key, _ := json.Marshal(member.key)
		out.Write(key)
		out.WriteByte(':')
		out.Write(member.value)
	}
	out.WriteByte('}')
	return out.Bytes()
}
