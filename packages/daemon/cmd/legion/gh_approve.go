package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
)

type ghDirectApproval struct {
	actor, repository, pull, head string
}

func runGhApproveDirect(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) != 6 {
		fmt.Fprintln(stderr, "usage: gh approve-direct REPOSITORY REVIEWER_ID REPOSITORY_ID PULL_REQUEST_ID COMMIT BODY")
		return 2
	}
	repo, err := ghrepo.Parse("the repository being reviewed", args[0])
	approval := ghDirectApproval{actor: args[1], repository: args[2], pull: args[3], head: args[4]}
	if err != nil || approval.actor == "" || approval.repository == "" || approval.pull == "" || !commitid.Valid(approval.head) {
		fmt.Fprintln(stderr, "approval requires a repository, the original reviewer and target IDs, and a full commit ID")
		return 2
	}
	return runGhWithPolicy(ctx, []string{"api", "graphql", "--hostname", "github.com", "-f", "query=" + githubrest.ApprovalMutation,
		"-f", "owner=" + repo.Owner(), "-f", "pull=" + approval.pull, "-f", "head=" + approval.head, "-f", "body=" + args[5]},
		stdout, stderr, &ghCallPolicy{approval: &approval})
}

func (a ghDirectApproval) verify(relay *ghRelay, request *http.Request) bool {
	if request.Method != http.MethodPost || request.URL.Host != "api.github.com" || request.URL.Path != "/graphql" ||
		strings.TrimSpace(request.Header.Get("Authorization")) == "" || request.GetBody == nil {
		return false
	}
	body, err := request.GetBody()
	if err != nil {
		return false
	}
	defer body.Close()
	var mutation struct {
		Query     string
		Variables struct{ Pull, Head string }
	}
	if json.NewDecoder(body).Decode(&mutation) != nil || mutation.Query != githubrest.ApprovalMutation ||
		mutation.Variables.Pull != a.pull || mutation.Variables.Head != a.head {
		return false
	}
	query, err := json.Marshal(map[string]any{"query": githubrest.ApprovalTargetQuery, "variables": map[string]string{"pull": a.pull}})
	if err != nil {
		return false
	}
	response, err := ghKeyedRead(relay, request, http.MethodPost, "/graphql", query)
	if err != nil {
		return false
	}
	var answer struct {
		Data struct {
			Viewer struct{ ID string }
			Node   struct {
				ID, HeadRefOID, State string
				Repository            struct{ ID string }
			}
		}
		Errors []json.RawMessage
	}
	if json.Unmarshal(response, &answer) != nil || len(answer.Errors) != 0 {
		return false
	}
	node := answer.Data.Node
	return answer.Data.Viewer.ID == a.actor && node.ID == a.pull && node.Repository.ID == a.repository &&
		node.HeadRefOID == a.head && node.State == "OPEN"
}
