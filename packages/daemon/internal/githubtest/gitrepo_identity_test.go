package githubtest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAnIdentifiedGitRepositoryAnswersWithGitHubsIDs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		id   int64
	}{
		{"identified", 81},
		{"control: an unidentified repository keeps the answers without IDs", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := GitRepository(t, "acme", "widgets", "main")
			if tc.id > 0 {
				// An interface, so the test builds against a stand-in that cannot be identified.
				identified, ok := any(g).(interface{ Identify(int64) })
				if !ok {
					t.Fatal("the Git repository stand-in has no Identify: it cannot answer with GitHub's ids")
				}
				identified.Identify(tc.id)
			}
			g.Commit(t, "topic", map[string]string{"topic.txt": "topic\n"}, "Topic work")
			call := func(method, path, body string, want int) map[string]any {
				t.Helper()
				recorder := httptest.NewRecorder()
				if !g.Handler(recorder, httptest.NewRequest(method, path, strings.NewReader(body))) {
					t.Fatalf("%s %s was not served", method, path)
				}
				var answer map[string]any
				if recorder.Code != want || json.Unmarshal(recorder.Body.Bytes(), &answer) != nil {
					t.Fatalf("%s %s answered HTTP %d %s, want %d", method, path, recorder.Code, recorder.Body, want)
				}
				return answer
			}
			repository := call(http.MethodGet, "/repos/acme/widgets", "", http.StatusOK)
			opened := call(http.MethodPost, "/repos/acme/widgets/pulls", `{"head":"topic","base":"main","title":"t","body":"b"}`, http.StatusCreated)
			read := call(http.MethodGet, "/repos/acme/widgets/pulls/1", "", http.StatusOK)
			wantID := func(label string, object map[string]any, want int64) {
				t.Helper()
				got, present := object["id"]
				if want == 0 && present || want > 0 && got != float64(want) {
					t.Errorf("%s carries id %v (present %t), want %d", label, got, present, want)
				}
			}
			pullID := tc.id*10000 + 1
			if tc.id == 0 {
				pullID = 0
			}
			wantID("the repository", repository, tc.id)
			for label, pull := range map[string]map[string]any{"the opened pull": opened, "the read pull": read} {
				wantID(label, pull, pullID)
				for _, side := range []string{"base", "head"} {
					ref, _ := pull[side].(map[string]any)
					repo, _ := ref["repo"].(map[string]any)
					wantID(label+"'s "+side+" repository", repo, tc.id)
				}
			}
		})
	}
}
