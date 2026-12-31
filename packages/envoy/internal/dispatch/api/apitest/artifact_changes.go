//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"
)

type ServedChanges struct {
	ArtifactID   string           `json:"artifact_id"`
	From         int              `json:"from"`
	To           int              `json:"to"`
	DecisionOnly bool             `json:"decision_only"`
	Unchanged    bool             `json:"unchanged"`
	Sections     []ServedSection  `json:"sections"`
	Blocks       []ServedBlockRef `json:"blocks"`
}

type ServedSection struct {
	Heading         string  `json:"heading"`
	Occurrence      int     `json:"occurrence"`
	Change          string  `json:"change"`
	Place           string  `json:"place,omitempty"`
	AfterHeading    *string `json:"after_heading,omitempty"`
	AfterOccurrence *int    `json:"after_occurrence,omitempty"`
}

// String is the entry as the route's JSON spells it, so a failure prints the place a run stands
// at rather than the addresses its pointers hold.
func (section ServedSection) String() string {
	encoded, err := json.Marshal(section)
	if err != nil {
		return fmt.Sprintf("unencodable section %q: %v", section.Heading, err)
	}
	return string(encoded)
}

func RunBeforeTheFirstSection(change string) ServedSection {
	return ServedSection{Heading: "", Occurrence: 0, Change: change, Place: "before_first_section"}
}

type ServedBlockRef struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	Change string `json:"change"`
}

func ChangesPath(artifactID string, from, to int) string {
	return fmt.Sprintf("/api/v2/artifacts/%s/changes?version_from=%d&version_to=%d", artifactID, from, to)
}

func UploadVersionsTo(t *testing.T, handler http.Handler, issueKey, name string, texts ...string) string {
	t.Helper()
	var artifactID string
	for index, text := range texts {
		uploaded := UploadDocument(t, handler, "/api/v2/issues/"+issueKey, name, text)
		if uploaded.Version.Number != index+1 {
			t.Fatalf("upload %d of %s = version %d, want %d", index+1, name, uploaded.Version.Number, index+1)
		}
		artifactID = uploaded.Artifact.ID
	}
	return artifactID
}

func RequireChanges(t *testing.T, changes ServedChanges, sections []ServedSection, blocks []ServedBlockRef) {
	t.Helper()
	if changes.DecisionOnly || changes.Unchanged {
		t.Fatalf("decision_only = %t, unchanged = %t, want both false for a change set that names what changed: %+v",
			changes.DecisionOnly, changes.Unchanged, changes)
	}
	if !reflect.DeepEqual(changes.Sections, sections) {
		t.Fatalf("sections = %v, want %v", changes.Sections, sections)
	}
	if !reflect.DeepEqual(changes.Blocks, blocks) {
		t.Fatalf("blocks = %+v, want %+v", changes.Blocks, blocks)
	}
}
