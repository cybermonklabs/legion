package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type keepsReview struct {
	sender, token, body, head string
	id                        int
}

// servePull answers the isolated pull request: open at its head, from the same repository, and
// its reviews, which each sender may list and post.
func (g *keepsGitHub) servePull(repo string, number int, head string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull := fmt.Sprintf("pulls/%d", number)
	g.extra = func(w http.ResponseWriter, r *http.Request, sender, owner, name, tail string) bool {
		if !strings.EqualFold(owner+"/"+name, repo) {
			return false
		}
		switch {
		case r.Method == http.MethodGet && tail == "":
			_, _ = fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main","private":true,"visibility":"private"}`, owner+"/"+name)
		case r.Method == http.MethodGet && tail == pull:
			_, _ = fmt.Fprintf(w, `{"number":%d,"id":%d,"state":"open","merged":false,"user":{"login":"someone"},`+
				`"head":{"sha":%q,"ref":"isolated","repo":{"full_name":%q,"id":11}},"base":{"sha":%q,"ref":"main","repo":{"full_name":%q,"id":11}}}`,
				number, 7000+number, head, repo, keepsHead, repo)
		case r.Method == http.MethodGet && tail == pull+"/reviews":
			g.mu.Lock()
			listed := g.listed(repo, number)
			g.mu.Unlock()
			_ = json.NewEncoder(w).Encode(listed)
		case r.Method == http.MethodPost && tail == pull+"/reviews":
			var body struct {
				CommitID string `json:"commit_id"`
				Event    string `json:"event"`
				Body     string `json:"body"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return true
			}
			g.mu.Lock()
			token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			key := strings.ToLower(repo) + "#" + strconv.Itoa(number)
			id := 4200 + len(g.reviews[key])
			g.reviews[key] = append(g.reviews[key], map[string]any{"id": id, "user": map[string]string{"login": "legion-review[bot]"},
				"body": body.Body, "state": "COMMENTED", "commit_id": body.CommitID, "submitted_at": time.Now().UTC().Format(time.RFC3339),
				"sender": sender, "token": token})
			review := g.reviews[key][len(g.reviews[key])-1]
			g.mu.Unlock()
			_ = json.NewEncoder(w).Encode(review)
		default:
			return false
		}
		return true
	}
}

func (g *keepsGitHub) listed(repo string, number int) []map[string]any {
	listed := []map[string]any{}
	for _, review := range g.reviews[strings.ToLower(repo)+"#"+strconv.Itoa(number)] {
		shown := map[string]any{}
		for name, value := range review {
			if name != "sender" && name != "token" {
				shown[name] = value
			}
		}
		listed = append(listed, shown)
	}
	return listed
}

func (g *keepsGitHub) reviewsOf(repo string, number int) []keepsReview {
	g.mu.Lock()
	defer g.mu.Unlock()
	var found []keepsReview
	for _, review := range g.reviews[strings.ToLower(repo)+"#"+strconv.Itoa(number)] {
		found = append(found, keepsReview{sender: review["sender"].(string), token: review["token"].(string),
			body: review["body"].(string), head: review["commit_id"].(string), id: review["id"].(int)})
	}
	return found
}
