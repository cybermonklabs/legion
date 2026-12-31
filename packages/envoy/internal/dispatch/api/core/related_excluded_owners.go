package core

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func relatedExcludedOwners(owners int) string {
	return fmt.Sprintf(`coalesce(case when owner_artifact_id is null then 'issue:' || issue_key
                     else 'document:' || owner_artifact_id end, '') = any($%[1]d::text[])
      or (kind = 'document' and 'document:' || id = any($%[1]d::text[]))
      or (kind = 'ask' and 'ask:' || id = any($%[1]d::text[]))`, owners)
}

func (source suggestionSource) owns(result displaymodel.SearchResult) bool {
	if source.askID != "" && result.Kind == "ask" && result.ID == source.askID {
		return true
	}
	if source.issueKey != "" {
		return ownedByIssue(result, source.issueKey)
	}
	if source.artifactID != "" {
		return (result.Kind == "document" && result.ID == source.artifactID) ||
			(result.Owner.Kind == "document" && result.Owner.ArtifactID == source.artifactID)
	}
	return false
}

func ownedByIssue(result displaymodel.SearchResult, key string) bool {
	return (result.Kind == "issue" && result.ID == key) || (result.Owner.Kind == "issue" && result.Owner.Key == key)
}

func (input RelatedInput) excludes(result displaymodel.SearchResult) bool {
	if input.source.owns(result) {
		return true
	}
	if input.ExcludeIssue != "" && ownedByIssue(result, input.ExcludeIssue) {
		return true
	}
	for _, key := range input.ExcludeIssues {
		if ownedByIssue(result, key) {
			return true
		}
	}
	return false
}

func (input RelatedInput) excluded() []string {
	owners := make([]string, 0, len(input.ExcludeIssues)+3)
	if input.source.askID != "" {
		owners = append(owners, "ask:"+input.source.askID)
	}
	if input.source.issueKey != "" {
		owners = append(owners, "issue:"+input.source.issueKey)
	}
	if input.source.artifactID != "" {
		owners = append(owners, "document:"+input.source.artifactID)
	}
	if input.ExcludeIssue != "" {
		owners = append(owners, "issue:"+input.ExcludeIssue)
	}
	for _, key := range input.ExcludeIssues {
		owners = append(owners, "issue:"+key)
	}
	if len(owners) == 0 {
		return nil
	}
	return owners
}
