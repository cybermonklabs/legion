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
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// What TestRigDaemonLive (rig_daemon_live_test.go) and the untagged rig tests both read: the role
// of each moment (rigMomentRoles), the world's file (rigWorldFile), the push the run records
// (rigDaemonPush) and the person's calls to the run's Dispatch (rigDispatch). The parts only the
// live run uses are in rig_daemon_pane_live_test.go.

// rigMomentRoles is the role the real pane runs at each moment of transfer.
var rigMomentRoles = map[string]claim.Role{
	"retro": claim.RoleImplementer, "merging": claim.RoleMerger, "notice": claim.RoleArchitect,
	"accepting": claim.RoleArchitect, "implementing": claim.RoleImplementer, "reviewing": claim.RoleReviewer,
	"retro-closed": claim.RoleImplementer, "retro-merged": claim.RoleImplementer, "child-status": claim.RoleArchitect,
}

// rigWorldFile is the fields of a world's world.json that TestRigDaemonLive reads; the rest are
// the rig's and the scorer's. Passes are the block ids of the checks whose pass the test records
// at the head. MergeForward makes the test synchronize pushes from the bare origin, re-approve a
// mergeable pushed head as the fake reviewer, and merge only at the latest pushed head.
type rigWorldFile struct {
	World        string           `json:"world"`
	Daemon       string           `json:"daemon"`
	Issue        string           `json:"issue"`
	Role         string           `json:"role"`
	Moment       string           `json:"moment"`
	Phase        phase.Phase      `json:"phase"`
	Steps        []string         `json:"steps"`
	Title        string           `json:"title"`
	Repository   string           `json:"repository"`
	Pull         int              `json:"pull"`
	Passes       []string         `json:"passes"`
	MergeForward bool             `json:"mergeForward"`
	Parent       string           `json:"parent"`
	RootIssue    string           `json:"rootIssue"`
	RootPhase    phase.Phase      `json:"rootPhase"`
	Child        *rigWorldChild   `json:"child"`
	MoveBack     *rigMoveBack     `json:"moveBack"`
	MergeHolds   bool             `json:"mergeHolds"`
	Evidence     rigWorldEvidence `json:"evidence"`
	Case         *rigWorldCase    `json:"case"`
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
	// BaseIssue, BaseNumber and BaseHead are the open pull request of another issue whose head
	// branch is BaseBranch, as the case recorded it at its cut, and BaseSource the record they were
	// read from: what a merge-stacked case's daemon records before its boot (caseBasePull).
	BaseIssue  string `json:"baseIssue"`
	BaseNumber int    `json:"baseNumber"`
	BaseHead   string `json:"baseHead"`
	BaseSource string `json:"baseSource"`
}

// rigCaseCommit is the form of a commit a case records: a full commit id, 40 lowercase hex.
var rigCaseCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// caseBasePull is the open pull request of another issue whose head branch is the base branch of
// the case's pull request, as world.json's case records it (BaseIssue, BaseNumber, BaseHead) in
// the case's repository, into main, with no check failing that the case knows of: the label
// daemon reads a merge into another issue's branch as no merge of the issue only when its store
// records the pull request whose head that branch is (workflow's Engine.OtherIssueBase). It is
// nil for a world that records none, which only a world other than merge-stacked may be. It
// refuses a record as packages/pi-legion/scripts/skill-scenarios/forward-world.ts's
// caseBaseProblem does: one that is partial, that names the case's own issue or pull request, a
// number below 1, a head that is no full commit id or no source, or whose base branch is empty or
// main. Nothing of it is read from the branch's name.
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
	case len(missing) == len(fields) && world.World != "merge-stacked":
		return nil, nil
	case len(missing) == len(fields):
		return nil, errors.New("merge-stacked needs the open pull request of another issue that its base branch heads: give case.baseIssue, case.baseNumber, case.baseHead and case.baseSource")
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
	return &record.PullRequest{Issue: kase.BaseIssue, Repo: world.Repository, Number: kase.BaseNumber, Branch: kase.BaseBranch,
		HeadSHA: kase.BaseHead, Base: "main", State: record.PullRequestOpen, Failing: []string{}}, nil
}

type rigWorldChild struct {
	Issue   string `json:"issue"`
	Title   string `json:"title"`
	Comment string `json:"comment"`
}

type rigMoveBack struct {
	From   phase.Phase `json:"from"`
	Reason string      `json:"reason"`
}

func (w rigWorldFile) paneStartsFirst() bool {
	return w.Moment == "merging" || w.Moment == "reviewing" || (w.Moment == "implementing" && w.MoveBack == nil)
}

func (w rigWorldFile) watchesPushes() bool {
	return w.MergeForward || w.Moment == "implementing"
}

// rigDaemonPush is evidence from the run's bare origin, not from a pane's local commits.
type rigDaemonPush struct {
	Head        string   `json:"head"`
	Parents     []string `json:"parents"`
	Main        string   `json:"main"`
	RemergeDiff string   `json:"remergeDiff"`
	HeadDiff    string   `json:"headDiff"`
}

// rigDispatch reads and writes the run's Dispatch as the daemon's bearer or the fixture's person.
type rigDispatch struct {
	base, token string
	cookie      *http.Cookie
	origin      string
}

// call sends one request with body, nil for none, decodes the answer into into when it is not
// nil, and fails unless Dispatch answers want.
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
	response, err := (&http.Client{Timeout: 30 * time.Second}).Do(request)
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
