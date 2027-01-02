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

// NamedProjects returns every project that the entry gives or that one of its addresses shows. It holds "" where the entry says
// that its item has no project, and where nothing shows one: then the item alone tells who may see it.
func (reference DispatchReference) NamedProjects() []string {
	var named []string
	if reference.Project != nil {
		named = append(named, *reference.Project)
	}
	var issues []string
	if reference.IssueKey != nil {
		issues = append(issues, *reference.IssueKey)
	}
	var addresses []string
	switch reference.Kind {
	case "issue":
		issues = append(issues, reference.ID)
	case "block":
		addresses = append(addresses, reference.ID)
	}
	if address, dispatch := strings.CutPrefix(reference.Ref, "dispatch://"); dispatch {
		addresses = append(addresses, address)
	}
	for _, key := range issues {
		if project, valid := IssueProject(key); valid {
			named = append(named, project)
		}
	}
	for _, address := range addresses {
		if project := addressProject(address); project != "" {
			named = append(named, project)
		}
	}
	if len(named) == 0 {
		return []string{""}
	}
	return named
}

func addressProject(address string) string {
	owner, path, found := strings.Cut(address, "/")
	if !found {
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

// DecidingItem is the item whose reader may see an entry that names no project: a question, or a document for the document itself
// and for a block of it. It is "" twice where the entry gives none.
func (reference DispatchReference) DecidingItem() (kind, id string) {
	switch {
	case reference.Kind == "ask", reference.Kind == "artifact":
		return reference.Kind, reference.ID
	case reference.Kind == "block" && reference.ArtifactID != nil:
		return "artifact", *reference.ArtifactID
	}
	return "", ""
}

// Audience is the same for two entries only where whoever may see the one may see the other: it holds their kind and the projects
// that they name, and, where an entry names no project, its DecidingItem.
func (reference DispatchReference) Audience() string {
	projects := reference.NamedProjects()
	if slices.Contains(projects, "") {
		_, item := reference.DecidingItem()
		projects = append(projects, item)
	}
	slices.Sort(projects)
	return strings.Join(append([]string{reference.Kind}, slices.Compact(projects)...), "\x00")
}

// CountedReferenceLimit is how many items of one kind a reader's copy of an event names in its references_changed. A copy with more
// names none of the kind, and says that the kind was cut. An event is stored with one more than that for each Audience, so that
// WithoutReferenceProjects can count, for each reader, what that reader may see.
const CountedReferenceLimit = 100

const (
	referencesChanged                  = "references_changed"
	referencesChangedTruncated         = "references_changed_truncated"
	referencesChangedTruncatedKinds    = "references_changed_truncated_kinds"
	referencesChangedTruncatedProjects = "references_changed_truncated_projects"
)

// ReferenceListFields are the members that list the references a write changed, and that say which kinds of them were cut. The
// answers of Dispatch carry them. A message to the hub does not: its size decides whether its text arrives, so it holds nothing
// that grows with what a text names.
func ReferenceListFields() []string {
	return []string{referencesChanged, referencesChangedTruncated, referencesChangedTruncatedKinds}
}

// StoredOnlyFields are the members of an event's payload that Dispatch stores for itself alone. No answer of Dispatch and no
// message that it publishes has one.
func StoredOnlyFields() []string { return []string{referencesChangedTruncatedProjects} }

var serverFields = append(ListenerFields(), StoredOnlyFields()...)

// ProtectedProjectsField is the member of a Dispatch event, beside project, that lists the private projects and those being
// prepared that protect the event's item. Dispatch adds them to each copy for one session or one role. Whoever gets the copy
// must see every project listed, and no agent is shown the list. The list can also hold one entry, on a copy for a topic too,
// that asks for a login which names one of some projects (native.LoginEntry). Where there is nothing to list, the member is
// absent.
const ProtectedProjectsField = "protected_projects"

// MayHoldReferenceProjects reports whether text, a payload or a message that quotes one, names a member that
// WithoutReferenceProjects takes out or looks into.
func MayHoldReferenceProjects(text []byte) bool {
	return bytes.Contains(text, []byte(referencesChanged)) ||
		slices.ContainsFunc(serverFields, func(name string) bool { return bytes.Contains(text, []byte(name)) })
}

// WithoutReferenceProjects returns an event's payload without what it stores for the servers that
// decide who reads it: the project of each references_changed entry, the ListenerFields and the
// StoredOnlyFields. It also cuts each kind past the CountedReferenceLimit, so it comes after everything
// that its reader may not see is out (DispatchEventProjection.Apply). The members keep their order, and
// a payload with none of it comes back as it is.
func WithoutReferenceProjects(payload json.RawMessage) (json.RawMessage, error) {
	if !MayHoldReferenceProjects(payload) || !bytes.HasPrefix(bytes.TrimSpace(payload), []byte("{")) {
		return payload, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return nil, fmt.Errorf("read a payload that holds fields for the servers: %w", err)
	}
	named := map[string]int{}
	changed, err := rewriteObjects(fields, referencesChanged, func(entry map[string]json.RawMessage) (bool, error) {
		named[string(entry["kind"])]++
		_, held := entry["project"]
		delete(entry, "project")
		return held, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", referencesChanged, err)
	}
	cut, err := cutReferences(fields, named)
	if err != nil {
		return nil, fmt.Errorf("cut %s: %w", referencesChanged, err)
	}
	changed = changed || cut
	for _, name := range serverFields {
		if _, held := fields[name]; held {
			delete(fields, name)
			changed = true
		}
	}
	if !changed {
		return payload, nil
	}
	return EncodeInStoredOrder(payload, fields)
}

func cutReferences(fields map[string]json.RawMessage, named map[string]int) (bool, error) {
	var past []string
	for _, kind := range []string{"issue", "ask", "artifact", "block"} {
		if named[`"`+kind+`"`] > CountedReferenceLimit {
			past = append(past, kind)
		}
	}
	if len(past) == 0 {
		return false, nil
	}
	var entries, kept []json.RawMessage
	if err := json.Unmarshal(fields[referencesChanged], &entries); err != nil {
		return false, err
	}
	for _, entry := range entries {
		var reference DispatchReference
		if err := json.Unmarshal(entry, &reference); err != nil {
			return false, err
		}
		if !slices.Contains(past, reference.Kind) {
			kept = append(kept, entry)
		}
	}
	delete(fields, referencesChanged)
	if len(kept) > 0 {
		list, err := json.Marshal(kept)
		if err != nil {
			return false, err
		}
		fields[referencesChanged] = list
	}
	kinds, err := json.Marshal(past)
	if err != nil {
		return false, err
	}
	fields[referencesChangedTruncated], fields[referencesChangedTruncatedKinds] = json.RawMessage("true"), kinds
	return true, nil
}
