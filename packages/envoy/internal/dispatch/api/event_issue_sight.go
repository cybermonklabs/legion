package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/deliverymask"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// An event's payload names issues the server checked or derived, and a reader reads each one it
// does not see as an issue that does not exist (issue_sight.go), in its event feeds and on the
// live socket alike. Each field, by event type:
//
//   - issue.created, issue.updated and issue.closed: parent reads null; ancestors ends before the
//     first issue the reader does not see, as the reader's own walk up the chain does;
//     priority_from and resolved_priority read null where priority_from is not on that visible
//     chain, since the walk under the reader's viewer stops where the chain does and finds no
//     priority below it; each blocked_by entry the reader does not see is left out. The other
//     fields that name an issue name one of the event's own project: components.inherited_from
//     (the component walk climbs only within the project) and forced.past (the near-copy gate
//     reads only the project's issues), which every reader of the event sees.
//   - child.added, child.removed and child.status: the event is not answered where the reader
//     does not see its child_key, since a child that does not exist was never added, removed or
//     moved.
//   - result.recorded and result.retracted: the event is not answered where the reader does not
//     see the issue the result was recorded on (issue), which the results read leaves out with the
//     result (check_results' policy reads that issue).
//   - issue.pull_request_attribution_changed: from or to reads null, as for a pull request that
//     reached the event's issue from no issue, or left it for none.
//   - every event that carries references_changed: each entry whose issue, ask or document
//     (a block's by its document) the reader does not see is left out, and a list left empty is
//     left out with its key, as a write that moved no reference writes none.
//
// The masked payload is written in jsonb's key order (deliverymask.Canonical), as a stored one is,
// so its order tells nothing of the mask. A payload that names nothing the reader does not see is
// answered as it was read.

// issueStateEventTypes are the events whose payload is the whole issue (model.IssueEventPayload).
var issueStateEventTypes = map[string]bool{"issue.created": true, "issue.updated": true, "issue.closed": true}

// childEventTypes are the events a write of a child appends on its parent, naming it as child_key.
var childEventTypes = map[string]bool{"child.added": true, "child.removed": true, "child.status": true}

// resultEventTypes are the events of a result, appended on its check's issue, naming the issue
// the result was recorded on as issue.
var resultEventTypes = map[string]bool{"result.recorded": true, "result.retracted": true}

// quotedReferencesChanged is the member references_changed as a payload writes its name.
var quotedReferencesChanged = []byte(`"` + model.ReferencesChangedKey + `"`)

// issueEventRead is what one event's payload names that a reader may not see, read once
// (readIssueEventNames): its members, nil for a payload that names none, and the keys and ids
// they name.
type issueEventRead struct {
	members                   map[string]json.RawMessage
	issues, asks, artifacts   []string
	references                []model.ChangedReference
	referencesRaw             []json.RawMessage
	parent, priorityFrom      *string
	ancestors, blockedBy      []string
	hasAncestors, hasBlockers bool
}

// readIssueEventNames reads what event's payload names (issueEventRead): the payload of an issue
// state, child, result or attribution event, and of any event that carries references_changed.
func readIssueEventNames(event model.Event) (issueEventRead, error) {
	payload := eventPayloadJSON(event)
	named := issueStateEventTypes[event.Type] || childEventTypes[event.Type] || resultEventTypes[event.Type] ||
		event.Type == delivery.AttributionEventType
	if !named && !bytes.Contains(payload, quotedReferencesChanged) {
		return issueEventRead{}, nil
	}
	if trimmed := bytes.TrimSpace(payload); len(trimmed) == 0 || trimmed[0] != '{' {
		return issueEventRead{}, nil
	}
	read := issueEventRead{}
	if err := json.Unmarshal(payload, &read.members); err != nil {
		return issueEventRead{}, err
	}
	key := func(member string) (*string, error) {
		raw, held := read.members[member]
		if !held {
			return nil, nil
		}
		var value *string
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, fmt.Errorf("read %s: %w", member, err)
		}
		if value != nil {
			read.issues = append(read.issues, *value)
		}
		return value, nil
	}
	keys := func(member string) ([]string, bool, error) {
		raw, held := read.members[member]
		if !held {
			return nil, false, nil
		}
		var values []string
		if err := json.Unmarshal(raw, &values); err != nil {
			return nil, false, fmt.Errorf("read %s: %w", member, err)
		}
		read.issues = append(read.issues, values...)
		return values, true, nil
	}
	var err error
	switch {
	case issueStateEventTypes[event.Type]:
		if read.parent, err = key("parent"); err != nil {
			return issueEventRead{}, err
		}
		if read.priorityFrom, err = key("priority_from"); err != nil {
			return issueEventRead{}, err
		}
		if read.ancestors, read.hasAncestors, err = keys("ancestors"); err != nil {
			return issueEventRead{}, err
		}
		if read.blockedBy, read.hasBlockers, err = keys("blocked_by"); err != nil {
			return issueEventRead{}, err
		}
	case childEventTypes[event.Type]:
		_, err = key("child_key")
	case resultEventTypes[event.Type]:
		_, err = key("issue")
	case event.Type == delivery.AttributionEventType:
		if _, err = key("from"); err == nil {
			_, err = key("to")
		}
	}
	if err != nil {
		return issueEventRead{}, err
	}
	if raw, held := read.members[model.ReferencesChangedKey]; held {
		if err := json.Unmarshal(raw, &read.referencesRaw); err != nil {
			return issueEventRead{}, fmt.Errorf("read %s: %w", model.ReferencesChangedKey, err)
		}
		read.references = make([]model.ChangedReference, len(read.referencesRaw))
		for index, entry := range read.referencesRaw {
			if err := json.Unmarshal(entry, &read.references[index]); err != nil {
				return issueEventRead{}, fmt.Errorf("read %s: %w", model.ReferencesChangedKey, err)
			}
			reference := read.references[index]
			switch reference.Kind {
			case "issue":
				read.issues = append(read.issues, reference.ID)
			case "ask":
				read.asks = append(read.asks, reference.ID)
			case "artifact":
				read.artifacts = append(read.artifacts, reference.ID)
			case "block":
				if reference.ArtifactID != nil {
					read.artifacts = append(read.artifacts, *reference.ArtifactID)
				}
			}
		}
	}
	return read, nil
}

// hidesReference reports whether sight hides what reference names: an issue, an ask, a document,
// or a block by its document. A kind no write names (refs' countedKinds) is answered as written.
func (sight referenceSight) hidesReference(reference model.ChangedReference) bool {
	switch reference.Kind {
	case "issue":
		return sight.issues[reference.ID]
	case "ask":
		return sight.asks[reference.ID]
	case "artifact":
		return sight.artifacts[reference.ID]
	case "block":
		return reference.ArtifactID != nil && sight.artifacts[*reference.ArtifactID]
	}
	return false
}

// mask is the payload of event as a reader with sight reads it: rewritten, with the payload in
// jsonb's key order, where it names something sight hides; drop where the event itself is one the
// reader reads as never written (the child and result events above).
func (read issueEventRead) mask(eventType string, sight referenceSight) (payload json.RawMessage, rewritten, drop bool, err error) {
	if read.members == nil {
		return nil, false, false, nil
	}
	set := map[string]json.RawMessage{}
	removed := map[string]bool{}
	null := json.RawMessage("null")
	hides := func(member string) bool {
		raw, held := read.members[member]
		if !held {
			return false
		}
		var value *string
		return json.Unmarshal(raw, &value) == nil && sight.hidesIssueOf(value)
	}
	switch {
	case childEventTypes[eventType]:
		if hides("child_key") {
			return nil, false, true, nil
		}
	case resultEventTypes[eventType]:
		if hides("issue") {
			return nil, false, true, nil
		}
	case eventType == delivery.AttributionEventType:
		for _, member := range []string{"from", "to"} {
			if hides(member) {
				set[member] = null
			}
		}
	case issueStateEventTypes[eventType]:
		if sight.hidesIssueOf(read.parent) {
			set["parent"] = null
		}
		// The chain the reader's walk climbs: up to the first issue it does not see.
		var chain []string
		if read.hasAncestors {
			seen := slices.IndexFunc(read.ancestors, sight.hidesIssue)
			if seen >= 0 {
				chain = read.ancestors[:seen]
				if set["ancestors"], err = json.Marshal(chain); err != nil {
					return nil, false, false, err
				}
			} else {
				chain = read.ancestors
			}
		} else if read.parent != nil && !sight.hidesIssue(*read.parent) {
			chain = []string{*read.parent}
		}
		if read.priorityFrom != nil && !slices.Contains(chain, *read.priorityFrom) {
			set["priority_from"] = null
			if _, held := read.members["resolved_priority"]; held {
				set["resolved_priority"] = null
			}
		}
		if read.hasBlockers {
			kept := slices.DeleteFunc(slices.Clone(read.blockedBy), sight.hidesIssue)
			if len(kept) != len(read.blockedBy) {
				if set["blocked_by"], err = json.Marshal(kept); err != nil {
					return nil, false, false, err
				}
			}
		}
	}
	if read.references != nil {
		kept := make([]json.RawMessage, 0, len(read.referencesRaw))
		for index, reference := range read.references {
			if !sight.hidesReference(reference) {
				kept = append(kept, read.referencesRaw[index])
			}
		}
		switch {
		case len(kept) == len(read.referencesRaw):
		case len(kept) == 0:
			removed[model.ReferencesChangedKey] = true
		default:
			if set[model.ReferencesChangedKey], err = json.Marshal(kept); err != nil {
				return nil, false, false, err
			}
		}
	}
	if len(set) == 0 && len(removed) == 0 {
		return nil, false, false, nil
	}
	members := make(map[string]json.RawMessage, len(read.members))
	for member, value := range read.members {
		if removed[member] {
			continue
		}
		if replaced, held := set[member]; held {
			value = replaced
		}
		members[member] = value
	}
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(members); err != nil {
		return nil, false, false, err
	}
	ordered, err := deliverymask.Canonical(encoded.Bytes())
	if err != nil {
		return nil, false, false, err
	}
	return ordered, true, false, nil
}

// maskIssueEvents is events as the request's viewer reads them: each field that names an issue,
// an ask or a document the viewer does not see read as above, and each child or result event of
// an issue it does not see left out, in events' own order, in one read through q
// (hiddenReferences). changed is, for each of events, whether an earlier mask rewrote its payload
// (maskDeliveryEvents), nil for none; the answer's is the same for each event answered, or
// whether this mask rewrote it. With no viewer, or one that sees every project, it answers events
// and changed as they are and reads nothing. A stored event is never rewritten.
func (s *server) maskIssueEvents(ctx context.Context, q queryer, events []model.Event, changed []bool) ([]model.Event, []bool, error) {
	viewer, ok := store.ViewerFrom(ctx)
	if !ok || viewer.SeesEveryProject() {
		return events, changed, nil
	}
	reads := make([]issueEventRead, len(events))
	var issues, asks, artifacts []string
	for index, event := range events {
		read, err := readIssueEventNames(event)
		if err != nil {
			return nil, nil, fmt.Errorf("read the issues %s %d names: %w", event.Type, event.ID, err)
		}
		reads[index] = read
		issues = append(issues, read.issues...)
		asks = append(asks, read.asks...)
		artifacts = append(artifacts, read.artifacts...)
	}
	sight, err := hiddenReferences(ctx, q, issues, asks, artifacts)
	if err != nil {
		return nil, nil, err
	}
	if sight.hidesNothing() {
		return events, changed, nil
	}
	masked := make([]model.Event, 0, len(events))
	maskedChanged := make([]bool, 0, len(events))
	for index, event := range events {
		payload, rewritten, drop, err := reads[index].mask(event.Type, sight)
		if err != nil {
			return nil, nil, fmt.Errorf("mask %s %d: %w", event.Type, event.ID, err)
		}
		if drop {
			continue
		}
		if rewritten {
			event.Payload = payload
		}
		masked = append(masked, event)
		maskedChanged = append(maskedChanged, rewritten || (changed != nil && changed[index]))
	}
	return masked, maskedChanged, nil
}
