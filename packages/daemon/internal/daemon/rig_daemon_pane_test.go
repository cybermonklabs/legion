package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var rigMomentRoles = map[string]claim.Role{
	"retro": claim.RoleImplementer, "merging": claim.RoleMerger, "notice": claim.RoleArchitect,
	"accepting": claim.RoleArchitect, "implementing": claim.RoleImplementer, "reviewing": claim.RoleReviewer,
	"retro-closed": claim.RoleImplementer, "retro-merged": claim.RoleImplementer, "child-status": claim.RoleArchitect,
}

type rigWorldFile struct {
	World       string           `json:"world"`
	Daemon      string           `json:"daemon"`
	Issue       string           `json:"issue"`
	Role        string           `json:"role"`
	Moment      string           `json:"moment"`
	Phase       phase.Phase      `json:"phase"`
	Steps       []string         `json:"steps"`
	Title       string           `json:"title"`
	Repository  string           `json:"repository"`
	Pull        int              `json:"pull"`
	Passes      []string         `json:"passes"`
	UpdatesHead bool             `json:"mergeForward"`
	Parent      string           `json:"parent"`
	RootIssue   string           `json:"rootIssue"`
	RootPhase   phase.Phase      `json:"rootPhase"`
	Child       *rigWorldChild   `json:"child"`
	MergeHolds  bool             `json:"mergeHolds"`
	Evidence    rigWorldEvidence `json:"evidence"`
	Case        *rigWorldCase    `json:"case"`
}

type rigWorldEvidence struct {
	ChangedTextPath string               `json:"changedTextPath"`
	ProgramNames    []rigWorldProgramRef `json:"programNames"`
}

type rigWorldProgramRef struct {
	Name         string `json:"name"`
	DefiningPath string `json:"definingPath"`
}

type rigWorldCase struct {
	ID         string `json:"id"`
	Commit     string `json:"commit"`
	HeadCommit string `json:"headCommit"`
	BaseCommit string `json:"baseCommit"`
	BaseBranch string `json:"baseBranch"`
	HeadBranch string `json:"headBranch"`
	BaseIssue  string `json:"baseIssue"`
	BaseNumber int    `json:"baseNumber"`
	BaseHead   string `json:"baseHead"`
	BaseSource string `json:"baseSource"`
	BaseState  string `json:"baseState"`
}

var rigCaseCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

func caseBasePull(world rigWorldFile) (*record.PullRequest, error) {
	var kase rigWorldCase
	if world.Case != nil {
		kase = *world.Case
	}
	fields := []struct {
		name  string
		given bool
	}{
		{"baseIssue", kase.BaseIssue != ""}, {"baseNumber", kase.BaseNumber != 0}, {"baseHead", kase.BaseHead != ""}, {"baseSource", kase.BaseSource != ""},
	}
	var missing []string
	for _, field := range fields {
		if !field.given {
			missing = append(missing, field.name)
		}
	}
	switch {
	case len(missing) == len(fields) && kase.BaseState == "":
		if world.World != "merge-stacked" {
			return nil, nil
		}
		return nil, errors.New("merge-stacked needs the recorded pull request of another issue that its base branch heads: give case.baseIssue, case.baseNumber, case.baseHead and case.baseSource")
	case len(missing) > 0:
		return nil, fmt.Errorf("case.baseIssue, case.baseNumber, case.baseHead and case.baseSource come together, and the record lacks %s", strings.Join(missing, ", "))
	case !claim.IsIssueKey(kase.BaseIssue):
		return nil, fmt.Errorf("case.baseIssue %q is no issue key", kase.BaseIssue)
	case kase.BaseIssue == world.Issue:
		return nil, fmt.Errorf("case.baseIssue %s is the case's own issue, and the base pull request is another issue's", kase.BaseIssue)
	case kase.BaseNumber < 1:
		return nil, fmt.Errorf("case.baseNumber %d is no pull request number", kase.BaseNumber)
	case kase.BaseNumber == world.Pull:
		return nil, fmt.Errorf("case.baseNumber %d is the case's own pull request", kase.BaseNumber)
	case !rigCaseCommit.MatchString(kase.BaseHead):
		return nil, fmt.Errorf("case.baseHead %q is no full commit id", kase.BaseHead)
	case strings.TrimSpace(kase.BaseSource) == "":
		return nil, errors.New("case.baseSource names no record the base pull request was read from")
	case kase.BaseBranch == "" || kase.BaseBranch == "main":
		return nil, fmt.Errorf("the base branch %q is no branch of another issue's pull request: it is empty or the default branch main", kase.BaseBranch)
	}
	state := record.PullRequestOpen
	switch kase.BaseState {
	case "", string(record.PullRequestOpen):
	case string(record.PullRequestClosed):
		state = record.PullRequestClosed
	default:
		return nil, fmt.Errorf("case.baseState %q is not open or closed", kase.BaseState)
	}
	return &record.PullRequest{Issue: kase.BaseIssue, Repo: world.Repository, Number: kase.BaseNumber, Branch: kase.BaseBranch,
		HeadSHA: kase.BaseHead, Base: "main", State: state, Failing: []string{}}, nil
}

func TestRigRecordsAnUnmergedClosedBasePullRequest(t *testing.T) {
	t.Parallel()
	world := rigWorldFile{
		World: "merge-stacked", Issue: "EXAMPLE-2", Pull: 2, Repository: "example/widgets",
		Case: &rigWorldCase{
			BaseIssue: "EXAMPLE-1", BaseNumber: 1, BaseHead: strings.Repeat("a", 40),
			BaseBranch: "feature/base", BaseSource: "recorded pull request 1", BaseState: "closed",
		},
	}
	base, err := caseBasePull(world)
	if err != nil {
		t.Fatal(err)
	}
	if base.State != record.PullRequestClosed {
		t.Fatalf("base pull request state = %s, want closed", base.State)
	}
	github := newDoneByChecksGitHub(t)
	github.seedRigBasePull(*base)
	pull, ok := github.pullRequest(base.Number)
	if !ok {
		t.Fatal("base pull request was not seeded")
	}
	answer := github.pullAnswer(&pull)
	if answer["state"] != "closed" || answer["merged"] != false || answer["merge_commit_sha"] != nil {
		t.Fatalf("base pull request response = %+v, want closed without a merge", answer)
	}
}

type rigWorldChild struct {
	Issue   string `json:"issue"`
	Title   string `json:"title"`
	Comment string `json:"comment"`
}

func (w rigWorldFile) paneStartsFirst() bool {
	return w.Moment == "merging" || w.Moment == "reviewing" || w.Moment == "implementing"
}

func (w rigWorldFile) watchesPushes() bool {
	return w.UpdatesHead || w.Moment == "implementing"
}

type rigDaemonPush struct {
	Head        string   `json:"head"`
	Parents     []string `json:"parents"`
	Main        string   `json:"main"`
	RemergeDiff string   `json:"remergeDiff"`
	HeadDiff    string   `json:"headDiff"`
}

type rigDispatch struct {
	base, token string
	cookie      *http.Cookie
	origin      string
	transport   http.RoundTripper
}

func (d rigDispatch) call(method, path string, body, into any, want int) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, d.base+path, reader)
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	if d.cookie == nil {
		request.Header.Set("Authorization", "Bearer "+d.token)
	} else {
		request.AddCookie(d.cookie)
		request.Header.Set("Origin", d.origin)
	}
	response, err := (&http.Client{Timeout: 30 * time.Second, Transport: d.transport}).Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	if response.StatusCode != want {
		return fmt.Errorf("%s %s = %d %s, want %d", method, path, response.StatusCode, answer, want)
	}
	if into == nil {
		return nil
	}
	return json.Unmarshal(answer, into)
}
