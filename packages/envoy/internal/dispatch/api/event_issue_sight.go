package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A reader reads an event it may read that names an issue it may not read as it would read that
// event where no such issue existed. Row security on events decides which events a reader reads,
// by each event's own owner, and reads nothing of the payload, which can name other issues: the
// child on its parent's child.status, child.added and child.removed, the parent, the ancestors,
// the blockers and the issue the priority comes from on an issue's own issue.created,
// issue.updated and issue.closed, the issues the near-copy refusal named on a forced create, the
// issue a result was recorded on, on the check's issue, the other issue of a pull request's move,
// and the issue of each node a graph write moved (references_changed). An event whose subject is
// the hidden issue - a child.* event of a hidden child, a result recorded on a hidden issue - is
// not served, and every other field reads as it reads where the hidden issue does not exist
// (maskIssueNamingPayload). One statement under the reader's viewer asks which of the keys a page
// names the reader may read (hiddenIssuesOf). With no viewer (the server's own work, the relay's
// page) or a viewer that sees every project (model.Viewer.SeesEveryProject), nothing is read and
// every event is answered as stored. A stored event is never rewritten: the log is the record of
// what happened, and only what is read is masked.

// maskEventsForReader is events as the request's viewer reads them: each event that names an issue
// the viewer may not read as maskHiddenIssueEvents answers it, then each receipt and delivery of a
// session the viewer does not see as maskDeliveryEvents answers it, in events' own order. changed
// reports, for each event answered, whether either rewrote its payload, so a caller holding an
// encoding of the event (the live events socket) encodes that one again; with no viewer, or one that
// sees every project, it answers events as they are, changed nil, and reads nothing. Every read of
// the event log a reader is answered goes through it: the issue's and the document's event feeds,
// the whole log of both versions and the live socket's replay (readEventRows), and the live socket's
// frames (maskRelayedEvents).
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

// maskHiddenIssueEvents is events as the request's viewer reads the issues they name (above), in
// events' own order, with the id of each event whose payload it rewrote. It reads each payload of
// a kind that can name an issue once, asks which of the keys they name the viewer may not read in
// one statement through q, and rewrites only the payloads that name one.
func maskHiddenIssueEvents(ctx context.Context, q queryer, events []model.Event) ([]model.Event, map[int64]bool, error) {
	viewer, ok := store.ViewerFrom(ctx)
	if !ok || viewer.SeesEveryProject() {
		return events, nil, nil
	}
	// The members of each payload read, by the event's place; made at the first, so a page that
	// names no issue allocates nothing for it.
	var members [][]payloadMember
	var keys []string
	named := func(key string) bool {
		keys = append(keys, key)
		return false
	}
	for index, event := range events {
		payload := eventPayloadJSON(event)
		if !eventMayNameIssues(event.Type, payload) {
			continue
		}
		found, err := objectMembers(payload)
		if err != nil {
			return nil, nil, fmt.Errorf("read the payload of %s %d: %w", event.Type, event.ID, err)
		}
		// A pass that counts no key hidden rewrites nothing, and visits every key the payload
		// names in a field that names an issue: the keys the statement below asks of.
		if _, _, _, err := maskIssueNamingPayload(event.Type, found, named); err != nil {
			return nil, nil, fmt.Errorf("read the issues %s %d names: %w", event.Type, event.ID, err)
		}
		if members == nil {
			members = make([][]payloadMember, len(events))
		}
		members[index] = found
	}
	hidden, err := hiddenIssuesOf(ctx, q, keys)
	if err != nil || len(hidden) == 0 {
		return events, nil, err
	}
	isHidden := func(key string) bool { return hidden[key] }
	shown := make([]model.Event, 0, len(events))
	rewritten := map[int64]bool{}
	for index, event := range events {
		if members[index] == nil {
			shown = append(shown, event)
			continue
		}
		masked, changed, drop, err := maskIssueNamingPayload(event.Type, members[index], isHidden)
		if err != nil {
			return nil, nil, fmt.Errorf("mask the issues %s %d names: %w", event.Type, event.ID, err)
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

// hiddenIssuesOf is the set of keys no issue the request's viewer may read holds, read in one
// statement through q, which sends the viewer, so row security decides. It is nil, and reads
// nothing, where keys names none. A key no issue holds is in it too, and its field reads as a
// hidden one's: no write of Dispatch removes an issue or moves its key, so a payload names only
// keys an issue holds, and a key nothing holds reads as one where no such issue exists.
func hiddenIssuesOf(ctx context.Context, q queryer, keys []string) (map[string]bool, error) {
	keys = slices.Compact(slices.Sorted(slices.Values(keys)))
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `select key from issues where key = any($1)`, keys)
	if err != nil {
		return nil, fmt.Errorf("read which issues the events name the reader may read: %w", err)
	}
	defer rows.Close()
	readable := make(map[string]bool, len(keys))
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("scan an issue the events name: %w", err)
		}
		readable[key] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read which issues the events name the reader may read: %w", err)
	}
	var hidden map[string]bool
	for _, key := range keys {
		if !readable[key] {
			if hidden == nil {
				hidden = map[string]bool{}
			}
			hidden[key] = true
		}
	}
	return hidden, nil
}

// The event types whose payloads name an issue beside the event's own, besides references_changed,
// which any payload of a graph write carries (eventMayNameIssues).
var (
	issueRowEventTypes    = map[string]bool{"issue.created": true, "issue.updated": true, "issue.closed": true}
	childEventTypes       = map[string]bool{"child.status": true, "child.added": true, "child.removed": true}
	checkResultEventTypes = map[string]bool{"result.recorded": true, "result.retracted": true}
)

// quotedReferencesChangedName is the member references_changed as a payload writes it: neither
// jsonb nor Go's encoder writes an escape in a name of ASCII letters and underscores.
var quotedReferencesChangedName = []byte(`"` + model.ReferencesChangedKey + `"`)

// eventMayNameIssues reports whether an event of eventType with payload can name an issue other
// than its own in a field maskIssueNamingPayload reads: a type whose payload names one, or any
// payload that holds references_changed.
func eventMayNameIssues(eventType string, payload []byte) bool {
	return issueRowEventTypes[eventType] || childEventTypes[eventType] || checkResultEventTypes[eventType] ||
		eventType == delivery.AttributionEventType || bytes.Contains(payload, quotedReferencesChangedName)
}

// maskIssueNamingPayload is members, an event payload's members, as a reader reads them where each
// key hidden reports names no issue, and whether that changed any of them; drop is an event whose
// subject is a hidden issue, which that reader is not served:
//
//   - child.status, child.added and child.removed of a hidden child_key are dropped, and so are
//     result.recorded and result.retracted of a result recorded on a hidden issue.
//   - issue.pull_request_attribution_changed moved from or to nobody where the other issue is
//     hidden: a hidden from reads null, and a hidden to reads null with the source "none", which
//     is what a pull request now credited to nobody carries.
//   - issue.created, issue.updated and issue.closed read as maskIssueRowPayload says.
//   - On every payload, references_changed names no node of a hidden issue
//     (maskChangedReferences).
//
// A member it rewrites keeps its place, and every other member its bytes, so the payload lists its
// members in the order the stored one does. It reads every key it asks hidden of, so a hidden that
// reports none visits each key the payload names and changes nothing (maskHiddenIssueEvents).
func maskIssueNamingPayload(eventType string, members []payloadMember, hidden func(string) bool) (masked []payloadMember, changed, drop bool, err error) {
	switch {
	case childEventTypes[eventType]:
		if hiddenString(members, "child_key", hidden) {
			return nil, false, true, nil
		}
	case checkResultEventTypes[eventType]:
		if hiddenString(members, "issue", hidden) {
			return nil, false, true, nil
		}
	case eventType == delivery.AttributionEventType:
		if at := memberAt(members, "from"); at >= 0 {
			if changed, err = maskHiddenKey(&members[at], hidden); err != nil {
				return nil, false, false, err
			}
		}
		if at := memberAt(members, "to"); at >= 0 {
			moved, err := maskHiddenKey(&members[at], hidden)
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
		if changed, err = maskIssueRowPayload(members, hidden); err != nil {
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

// maskChangedReferences is members with each node of references_changed that belongs to an issue
// hidden reports left out (changedReferenceIssue), and whether it left any out: the list as the
// write would have named it where that issue does not exist, absent where it names no node then,
// as a write that moved no counted node writes it (model.ReferenceChangesPayload).
func maskChangedReferences(members []payloadMember, hidden func(string) bool) ([]payloadMember, bool, error) {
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
		if key := changedReferenceIssue(node); key != "" && hidden(key) {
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

// changedReferenceIssue is the issue a node of references_changed belongs to: an issue by its own
// key, an ask by the issue whose ask list holds it, and a document or a block by the issue its
// address names (dispatch://<key>/spec, dispatch://<key>/artifact/<slug>, refs.ArtifactRef); ""
// for a node of no issue, a project's document or an agent's file.
func changedReferenceIssue(node model.ChangedReference) string {
	switch node.Kind {
	case "issue":
		return node.ID
	case "ask":
		if node.IssueKey != nil {
			return *node.IssueKey
		}
	case "artifact", "block":
		if address, ok := strings.CutPrefix(node.Ref, "dispatch://"); ok {
			if owner, _, _ := strings.Cut(address, "/"); issueKeyPattern.MatchString(owner) {
				return owner
			}
		}
	}
	return ""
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
	kept := make([]string, 0, len(keys))
	for _, key := range keys {
		if !hidden(key) {
			kept = append(kept, key)
		}
	}
	if len(kept) == len(keys) {
		return false, nil
	}
	member.value = encodeKeys(kept)
	return true, nil
}

// encodeKeys is keys as a JSON list, [] for none.
func encodeKeys(keys []string) json.RawMessage {
	encoded, _ := json.Marshal(append([]string{}, keys...))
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
