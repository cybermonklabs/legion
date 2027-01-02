package issuekit

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

const ownRepoLabelFixturePath = "../../../../../../contracts/fixtures/own-repo-label.json"

func TestOwnRepoLabelAnswersTheSharedCases(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(ownRepoLabelFixturePath)
	if err != nil {
		t.Fatalf("read the shared cases: %v", err)
	}
	var cases []struct {
		Name   string   `json:"name"`
		Labels []string `json:"labels"`
		Links  []string `json:"links"`
		Own    string   `json:"own"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("parse %s: %v", ownRepoLabelFixturePath, err)
	}
	if len(cases) == 0 {
		t.Fatalf("%s holds no case", ownRepoLabelFixturePath)
	}
	for _, shared := range cases {
		links := make([]model.ExternalLink, len(shared.Links))
		for index, url := range shared.Links {
			links[index] = model.ExternalLink{URL: url}
		}
		if own := ownRepoLabel(shared.Labels, links); own != shared.Own {
			t.Errorf("%s: the issue's own label is %q, want %q", shared.Name, own, shared.Own)
		}
	}
}
