package contracts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// DispatchReference identifies one counted item and its recorded projection placement.
// Project nil permits historical address inference; an explicit empty project requires an item read.
type DispatchReference struct {
	Kind       string  `json:"kind"`
	ID         string  `json:"id"`
	IssueKey   *string `json:"issue_key,omitempty"`
	ArtifactID *string `json:"artifact_id,omitempty"`
	Ref        string  `json:"ref,omitempty"`
	Project    *string `json:"project,omitempty"`
}

// NamedProject returns a project the entry records or its historical address establishes.
func (reference DispatchReference) NamedProject() string {
	if reference.Project != nil {
		return *reference.Project
	}
	if reference.Kind == "issue" {
		if project, valid := IssueProject(reference.ID); valid {
			return project
		}
	}
	if reference.IssueKey != nil {
		if project, valid := IssueProject(*reference.IssueKey); valid {
			return project
		}
	}
	address, dispatch := strings.CutPrefix(reference.Ref, "dispatch://")
	if !dispatch && reference.Kind == "block" {
		address = reference.ID
	}
	owner, path, found := strings.Cut(address, "/")
	if !found || owner == "agent" {
		return ""
	}
	if project, valid := IssueProject(owner); valid {
		return project
	}
	if strings.HasPrefix(path, "artifact/") && projectKey.MatchString(owner) {
		return owner
	}
	return ""
}

// Item returns the canonical ask or artifact identity used for a current-reader lookup.
func (reference DispatchReference) Item() (kind, id string) {
	switch reference.Kind {
	case "ask", "artifact":
		return reference.Kind, reference.ID
	case "block":
		if reference.ArtifactID != nil {
			return "artifact", *reference.ArtifactID
		}
		key, _, _ := strings.Cut(reference.ID, "#")
		return "artifact_ref", key
	default:
		return reference.Kind, reference.ID
	}
}

// CountedReferenceLimit is how many items of one kind an event names in its references_changed.
const CountedReferenceLimit = 100

const (
	referencesChanged                  = "references_changed"
	referencesChangedTruncated         = "references_changed_truncated"
	referencesChangedTruncatedKinds    = "references_changed_truncated_kinds"
	referencesChangedTruncatedProjects = "references_changed_truncated_projects"
)

// StoredOnlyFields are the members of an event's payload that Dispatch stores for itself alone. No answer of Dispatch and no
// message that it publishes has one.
func StoredOnlyFields() []string { return []string{referencesChangedTruncatedProjects} }

var serverFields = append(ListenerFields(), StoredOnlyFields()...)

// MayHoldReferenceProjects reports whether text, a payload or a message that quotes one, names a member that
// WithoutReferenceProjects takes out or looks into.
func MayHoldReferenceProjects(text []byte) bool {
	return bytes.Contains(text, []byte(referencesChanged)) ||
		slices.ContainsFunc(serverFields, func(name string) bool { return bytes.Contains(text, []byte(name)) })
}

// WithoutReferenceProjects returns an event's payload without what it stores for the servers that
// decide who reads it: the project of each references_changed entry, the ListenerFields and the
// StoredOnlyFields. Every other byte stays.
func WithoutReferenceProjects(payload json.RawMessage) (json.RawMessage, error) {
	if !MayHoldReferenceProjects(payload) || !bytes.HasPrefix(bytes.TrimSpace(payload), []byte("{")) {
		return payload, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	kept, from := []byte(nil), int64(0)
	eachMember := func(visit func(name string, start int64, first bool) error) error {
		if _, err := decoder.Token(); err != nil {
			return err
		}
		for first := true; decoder.More(); first = false {
			start := decoder.InputOffset()
			name, err := decoder.Token()
			if err != nil {
				return err
			}
			if err := visit(name.(string), start, first); err != nil {
				return err
			}
		}
		_, err := decoder.Token()
		return err
	}
	leaveOut := func(start int64, first bool) {
		end := decoder.InputOffset()
		if first {
			rest := bytes.TrimLeft(payload[end:], " \t\r\n")
			if next, more := bytes.CutPrefix(rest, []byte(",")); more {
				end = int64(len(payload) - len(bytes.TrimLeft(next, " \t\r\n")))
			}
		}
		kept = append(kept, payload[from:start]...)
		from = end
	}
	var value json.RawMessage
	err := eachMember(func(name string, start int64, first bool) error {
		if name != referencesChanged {
			err := decoder.Decode(&value)
			if err == nil && slices.Contains(serverFields, name) {
				leaveOut(start, first)
			}
			return err
		}
		if opened, err := decoder.Token(); err != nil || opened != json.Delim('[') {
			return err
		}
		for decoder.More() {
			if err := eachMember(func(name string, start int64, first bool) error {
				if err := decoder.Decode(&value); err != nil || name != "no project" {
					return err
				}
				leaveOut(start, first)
				return nil
			}); err != nil {
				return err
			}
		}
		_, err := decoder.Token()
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", referencesChanged, err)
	}
	if from == 0 {
		return payload, nil
	}
	return append(kept, payload[from:]...), nil
}
