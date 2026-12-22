package dispatch

import (
	"strings"

	"github.com/sjawhar/envoy/pullrequestissue"
)

// OpenedForOf reads the import marker from the issue's creator and links, not the actor of its latest event.
func OpenedForOf(createdBy Actor, links []IssueLink, repository string) OpenedFor {
	if !isPullRequestIssueCreator(createdBy) || repository == "" {
		return OpenedFor{}
	}
	var opened OpenedFor
	for _, link := range links {
		repo, number, ok := pullrequestissue.ParseImportURL(link.URL)
		if !ok || !strings.EqualFold(repo, repository) {
			continue
		}
		if opened.Number != 0 {
			return OpenedFor{}
		}
		opened = OpenedFor{Repo: repo, Number: number}
	}
	return opened
}

func isPullRequestIssueCreator(actor Actor) bool {
	return actor.Kind == pullrequestissue.ActorKind && actor.ID == pullrequestissue.ActorID
}
