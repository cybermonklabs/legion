package model

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/internal/contracts"
)

func TestPublishedRecordSubjectsMatchTheSharedContract(t *testing.T) {
	t.Parallel()
	path := filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "subject-project.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		RecordSubjects []struct {
			Type string `json:"type"`
		} `json:"recordSubjects"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("read the shared subject fixture: %v", err)
	}
	covered := make(map[string]bool)
	for _, row := range fixture.RecordSubjects {
		covered[row.Type] = true
	}

	if len(RecordEventTypes) == 0 {
		t.Fatal("the publisher declares no record event types")
	}
	const project, issue = "ACME", "ACME-7"
	for _, kind := range RecordEventTypes {
		if !covered[kind] {
			t.Errorf("the shared subject fixture has no accepted record subject for %s", kind)
		}
		public := contracts.DispatchRecordSubject(project, issue, kind)
		private := contracts.PrivateSubject(project, public)
		for _, subject := range []string{public, private} {
			if gotProject, gotIssue, gotKind, ok := contracts.DispatchRecordSubjectParts(subject); !ok || gotProject != project || gotIssue != issue || gotKind != kind {
				t.Errorf("%s parses as %q, %q, %q, %t, want %q, %q, %q, true", subject, gotProject, gotIssue, gotKind, ok, project, issue, kind)
			}
		}
	}
}
