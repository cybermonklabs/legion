package contracts

import (
	"encoding/json"
	"fmt"
	"strconv"
)

// GitHubDefaultBranchChange is a repository's default-branch change as GitHub's `repository`
// `edited` event names it: the delivery, the repository's name and immutable ID, the branch it
// changed from (`changes.default_branch.from`) and the branch it changed to
// (`repository.default_branch`).
type GitHubDefaultBranchChange struct {
	Delivery     string
	Repo         string
	RepositoryID int64
	From, To     string
}

const githubRepositoryEdited = "edited"

// githubDefaultBranchPayload is the payload of a `repository` `edited` event that changes the
// default branch, nil for any other edit or one that names no repository ID or branch. It keeps
// kind `repository` and action `edited`, an action no authority event has, so the authority
// decoder (DecodeGitHubAuthorityEvent) ends nothing for it.
func githubDefaultBranchPayload(event, repo string, body map[string]any) map[string]string {
	if event != GitHubAuthorityKindRepository || stringValue(body["action"]) != githubRepositoryEdited {
		return nil
	}
	from, to := nestedString(body, "changes", "default_branch", "from"), nestedString(body, "repository", "default_branch")
	id := githubAuthorityID(nested(body, "repository", "id"))
	if from == "" || to == "" || id == "" || repo == "" {
		return nil
	}
	return map[string]string{
		"kind": GitHubAuthorityKindRepository, "action": githubRepositoryEdited, "repo": repo, "repository_id": id,
		"default_branch": to, "default_branch_from": from, "installation_id": githubAuthorityID(nested(body, "installation", "id")),
	}
}

// DecodeGitHubDefaultBranchChange reads a default-branch change from an envelope GitHub's webhook
// sent (Source "github"); any other envelope, and any other payload, is no change. A change that
// names no positive repository ID or no branch it changed to is an error.
func DecodeGitHubDefaultBranchChange(item Envelope) (GitHubDefaultBranchChange, bool, error) {
	if item.Source != "github" {
		return GitHubDefaultBranchChange{}, false, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(item.Payload), &fields); err != nil {
		return GitHubDefaultBranchChange{}, false, nil
	}
	read := func(key string) string {
		var value string
		_ = json.Unmarshal(fields[key], &value)
		return value
	}
	if read("kind") != GitHubAuthorityKindRepository || read("action") != githubRepositoryEdited {
		return GitHubDefaultBranchChange{}, false, nil
	}
	change := GitHubDefaultBranchChange{Delivery: item.SourceEventID, Repo: read("repo"), From: read("default_branch_from"), To: read("default_branch")}
	id, err := strconv.ParseInt(read("repository_id"), 10, 64)
	if err != nil || id <= 0 {
		return GitHubDefaultBranchChange{}, false, fmt.Errorf("a repository edited payload's repository_id %q is not a positive id", read("repository_id"))
	}
	if change.To == "" {
		return GitHubDefaultBranchChange{}, false, fmt.Errorf("a repository edited payload of repository %d names no default branch", id)
	}
	change.RepositoryID = id
	return change, true, nil
}
