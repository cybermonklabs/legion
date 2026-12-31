//go:build testhooks

package apitest

import (
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var DuplicateWords = []string{
	"zymurgy", "astrolabe", "gnomon", "weighbridge", "quorvex", "tanbrim", "velduct", "harnolo",
	"pelmaris", "corvanth", "dulrique", "mirabant", "sellowy", "framtoss", "glovence", "pardwell",
	"thrinbeck", "ulvarone", "wexlimb", "yarrowstan", "zepharine", "brantwick", "clovermast",
	"driftkell",
}

type duplicateVocabularyTest struct {
	Project   string
	Candidate model.Issue
	Title     string
	Spec      string
	Score     float64
}

func NewDuplicateVocabulary(t *testing.T, handler http.Handler, project string, target float64) duplicateVocabularyTest {
	t.Helper()
	CreateDuplicateTestProject(t, handler, project)
	total := len(DuplicateWords)
	shared := int(math.Round(target * float64(total)))
	if shared < 1 || shared > total {
		t.Fatalf("target share %v needs %d of %d words", target, shared, total)
	}
	candidate := RequireCreatedIssue(t, CreateIssueRequest(t, handler, map[string]any{
		"project": project, "title": "Candidate " + DuplicateWords[0],
		"spec": strings.Join(DuplicateWords[:shared], " ") + ".", "force": true,
	}))
	chunk := max(1, shared-1)
	for start := shared; start < total; start += chunk {
		rest := DuplicateWords[start:min(start+chunk, total)]
		RequireCreatedIssue(t, CreateIssueRequest(t, handler, map[string]any{
			"project": project, "title": "Other " + rest[0],
			"spec": strings.Join(rest, " ") + ".", "force": true,
		}))
	}
	return duplicateVocabularyTest{
		Project:   project,
		Candidate: candidate,
		Title:     "New " + DuplicateWords[0],
		Spec:      strings.Join(DuplicateWords, " ") + ".",
		Score:     float64(shared) / float64(total),
	}
}

func RawCreatedPayload(t *testing.T, handler http.Handler, key string) map[string]any {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/events?after=0&limit=50", nil, "alice")
	var events []struct {
		Type    string         `json:"type"`
		Payload map[string]any `json:"payload"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &events); err != nil {
		t.Fatalf("decode %s's events: %v", key, err)
	}
	for _, event := range events {
		if event.Type == "issue.created" {
			return event.Payload
		}
	}
	t.Fatalf("%s has no issue.created event", key)
	return nil
}
