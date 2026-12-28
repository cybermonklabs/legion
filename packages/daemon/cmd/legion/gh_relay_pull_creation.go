package main

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/programbound"
)

var scopedPullReadBound = 2 * time.Second

func init() {
	programbound.Register(&scopedPullReadBound)
}

var ghPullCreateMutation = regexp.MustCompile(`^\s*mutation(?:\s+[_A-Za-z][_A-Za-z0-9]*)?\s*\(\s*\$input\s*:\s*CreatePullRequestInput!\s*\)\s*\{\s*createPullRequest\s*\(\s*input\s*:\s*\$input\s*\)\s*\{\s*pullRequest\s*\{\s*[A-Za-z_][A-Za-z_0-9,\s]*\}\s*\}\s*\}\s*$`)

type ghPullRefusal struct {
	status  int
	message string
}

var (
	ghPullUnverified  = ghPullRefusal{http.StatusForbidden, "Cannot verify the scoped pull request's repository, branches, or credential."}
	ghPullUnavailable = ghPullRefusal{http.StatusServiceUnavailable, "Could not read the current branch preparation from the Legion daemon."}
	ghPullPending     = ghPullRefusal{http.StatusConflict, api.RetainedPullPending + ": Opening this pull request requires the current saved review's changed comparison."}
	ghPullNotCurrent  = ghPullRefusal{http.StatusConflict, "PULL_CREATION_NOT_CURRENT: This pull request does not match the launch's current branch preparation."}
)

type ghPullCreation struct {
	Head           string `json:"head"`
	Base           string `json:"base"`
	HeadRepository string `json:"head_repo"`
	Query          string `json:"query"`
	Variables      struct {
		Input struct {
			Head             string `json:"headRefName"`
			Base             string `json:"baseRefName"`
			RepositoryID     string `json:"repositoryId"`
			HeadRepositoryID string `json:"headRepositoryId"`
		} `json:"input"`
	} `json:"variables"`
}

func (r *ghRelay) authorizeScopedPull(request *http.Request) *ghPullRefusal {
	scope := r.pullScope
	env := r.owner.call.env
	if scope.Branch == "" || scope.Repository == "" || request.Method != http.MethodPost ||
		!strings.EqualFold(request.URL.Host, "api.github.com") && !strings.EqualFold(request.URL.Host, "api.github.com:443") {
		return nil
	}
	graphql := request.URL.Path == "/graphql"
	if !graphql && !strings.EqualFold(strings.TrimSuffix(request.URL.Path, "/"), "/repos/"+scope.Repository+"/pulls") {
		return nil
	}
	var pull ghPullCreation
	if request.GetBody == nil || request.URL.RawQuery != "" {
		return &ghPullUnverified
	}
	body, err := request.GetBody()
	if err != nil {
		return &ghPullUnverified
	}
	defer body.Close()
	if jsonv2.UnmarshalRead(body, &pull) != nil || graphql && pull.Query == "" {
		return &ghPullUnverified
	}
	if graphql {
		if !strings.Contains(pull.Query, "createPullRequest") {
			return nil
		}
		if !ghPullCreateMutation.MatchString(pull.Query) {
			return &ghPullUnverified
		}
		pull.Head, pull.Base = pull.Variables.Input.Head, pull.Variables.Input.Base
	}
	owner, repository, _ := strings.Cut(scope.Repository, "/")
	headOwner, branch, prefixed := strings.Cut(pull.Head, ":")
	if !prefixed {
		headOwner, branch = owner, pull.Head
	}
	if branch != scope.Branch || !strings.EqualFold(headOwner, owner) {
		return nil
	}
	if pull.HeadRepository != "" && !strings.EqualFold(pull.HeadRepository, repository) || !r.usesRoutedGitHubToken(request) {
		return &ghPullUnverified
	}
	if refusal := ghReadPullCreation(request.Context(), env, scope.Repository, scope.Branch, pull.Base); refusal != nil {
		return refusal
	}
	if graphql {
		input := pull.Variables.Input
		if input.RepositoryID == "" || input.HeadRepositoryID != "" && input.HeadRepositoryID != input.RepositoryID {
			return &ghPullUnverified
		}
		data, err := ghKeyedRead(r, request, http.MethodGet, "/repos/"+scope.Repository, nil)
		var repo struct {
			Name   string `json:"full_name"`
			NodeID string `json:"node_id"`
		}
		if err != nil || json.Unmarshal(data, &repo) != nil || !strings.EqualFold(repo.Name, scope.Repository) || repo.NodeID != input.RepositoryID {
			return &ghPullUnverified
		}
	}
	if r.kind == ghKindRun && r.owner.call.command == "pr create" &&
		strings.EqualFold(r.owner.call.repository, scope.Repository) && r.branch.Token != "" {
		request.Header.Set("Authorization", "token "+r.branch.Token)
	}
	return nil
}

func (r *ghRelay) usesRoutedGitHubToken(request *http.Request) bool {
	header := request.Header.Values("Authorization")
	if len(header) != 1 {
		return false
	}
	scheme, supplied, ok := strings.Cut(header[0], " ")
	if !ok || !strings.EqualFold(scheme, "token") && !strings.EqualFold(scheme, "bearer") {
		return false
	}
	data, err := ghconfig.ReadRegular(filepath.Join(envValue(r.environ, "GH_CONFIG_DIR"), ghconfig.HostsFile))
	if err != nil {
		return false
	}
	wanted, err := ghconfig.TokenFromHosts(data)
	return err == nil && supplied == wanted
}

func ghReadPullCreation(ctx context.Context, env map[string]string, repository, branch, base string) *ghPullRefusal {
	address := strings.TrimRight(env["LEGION_DAEMON_URL"], "/")
	generation, err := strconv.ParseUint(env["LEGION_GENERATION"], 10, 64)
	if err != nil || generation == 0 || address == "" {
		return &ghPullUnavailable
	}
	token, err := os.ReadFile(env["LEGION_BOOT_TOKEN_FILE"])
	if err != nil || strings.TrimSpace(string(token)) == "" {
		return &ghPullUnavailable
	}
	payload, err := json.Marshal(api.PullCreationRequest{BootToken: strings.TrimSpace(string(token)),
		Generation: generation, Repository: repository, Branch: branch, Base: base})
	if err != nil {
		return &ghPullUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, programbound.Of(&scopedPullReadBound))
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address+api.PullCreationRoute, bytes.NewReader(payload))
	if err != nil {
		return &ghPullUnavailable
	}
	request.Header.Set("Content-Type", "application/json")
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return &ghPullUnavailable
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 4097))
	if err != nil || len(data) > 4096 {
		return &ghPullUnavailable
	}
	switch response.StatusCode {
	case http.StatusOK:
		var answer api.PullCreationResponse
		if json.Unmarshal(data, &answer) == nil && answer.PreparesBranch {
			return nil
		}
	case http.StatusConflict:
		var refusal api.Failure
		if json.Unmarshal(data, &refusal) == nil && refusal.Code == api.RetainedPullPending {
			return &ghPullPending
		}
		return &ghPullNotCurrent
	case http.StatusUnauthorized, http.StatusForbidden:
		return &ghPullNotCurrent
	}
	return &ghPullUnavailable
}
