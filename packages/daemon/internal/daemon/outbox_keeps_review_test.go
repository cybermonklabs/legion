package daemon

import (
	"strconv"
	"strings"
)

type keepsReview struct {
	sender, token, body, head string
	id                        int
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
