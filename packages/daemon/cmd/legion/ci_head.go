package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
)

// The three answers of `legion ci-head`, each its own exit status, so a role acts on the status
// and the first word of the first line alike. A usage error exits 2, as every command's does
// (refuse); a role reads any status but these as ciHeadReadGitHub, which keeps an image whose
// `legion` has no ci-head on the read it made before.
const (
	// ciHeadAnswered: Dispatch's copy holds the head with settled, complete evidence, and the
	// lines after the first list each check run it holds. The role reads them in place of GitHub.
	ciHeadAnswered = 0
	// ciHeadReadGitHub: the copy cannot answer for the head, so the role reads GitHub once. A
	// settled head whose evidence is not complete, or holds an unresolved run, is answered so too:
	// no further CI wake may come for it.
	ciHeadReadGitHub = 3
	// ciHeadWait: the copy holds the head and the head has not settled, so its evidence proves no
	// pass yet and its settlement brings the next CI wake. The role waits for that wake and reads
	// nothing again meanwhile.
	ciHeadWait = 4
)

// The fixed words of `legion ci-head`'s output, named so a test reads an answer back from them:
// the first word of each answer's line, and the parts of a check's line.
const (
	ciHeadAnsweredWord   = "answered"
	ciHeadReadGitHubWord = "read-github-once"
	ciHeadWaitWord       = "wait-for-the-wake"
	ciHeadRun            = "run "
	ciHeadApp            = "App "
)

var (
	ciHeadSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)
	// ciHeadReadTime bounds the one `dispatch ci-head` the command runs.
	ciHeadReadTime = 30 * time.Second
)

func init() { programbound.Register(&ciHeadReadTime) }

// ciHead is the answer of `dispatch ci-head --json`, Dispatch's GET /api/v2/ci/heads/{owner}/
// {repo}/{sha} (its ciHeadV2), in the members this command reads. A member the answer leaves out
// decodes to its zero value, and each zero value here reads as no pass: held false, and settled,
// complete, revision and checks null.
type ciHead struct {
	Repo     string        `json:"repo"`
	SHA      string        `json:"sha"`
	Held     bool          `json:"held"`
	Unread   *string       `json:"unread"`
	Revision *int64        `json:"revision"`
	Settled  *bool         `json:"settled"`
	Complete *bool         `json:"complete"`
	Checks   []ciHeadCheck `json:"checks"`
}

// ciHeadCheck is one check run the copy holds of the head (Dispatch's ciHeadCheckV2), in the
// members this command reads: its name, its App, GitHub's check-run id, its status and conclusion,
// and whether two completed observations of it differ (Unresolved).
type ciHeadCheck struct {
	Name       string  `json:"name"`
	AppID      int64   `json:"app_id"`
	CheckRunID int64   `json:"check_run_id"`
	Status     string  `json:"status"`
	Conclusion *string `json:"conclusion"`
	Unresolved bool    `json:"unresolved"`
}

// newCIHeadCommand is `legion ci-head --repo <owner/name> --sha <sha>`: what Dispatch's copy of the
// CI evidence holds of that exact head, as one of three answers a role acts on (ciHeadAnswered,
// ciHeadReadGitHub, ciHeadWait), read through `dispatch ci-head --json`, which asks GitHub nothing.
// A role whose CI settlement wake or message does not answer for the head runs it before any read
// of GitHub (skills/legion-pr-state). It reads no other source and writes nothing.
func newCIHeadCommand(stdout io.Writer) *cobra.Command {
	var repo, sha string
	cmd := &cobra.Command{
		Use:   "ci-head --repo <owner/name> --sha <sha>",
		Short: "read what Dispatch's copy of CI evidence holds of one exact head: use it, read GitHub once, or wait for the next CI wake",
		Args:  noArguments,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if _, err := ghrepo.Parse("--repo", repo); err != nil {
				return usageError{errors.New("--repo needs a GitHub repository as owner/name")}
			}
			if !ciHeadSHA.MatchString(sha) {
				return usageError{errors.New("--sha needs a whole commit SHA, 40 lowercase hex characters")}
			}
			head, err := readCIHead(cmd.Context(), repo, sha)
			if err != nil {
				fmt.Fprintf(stdout, "%s: dispatch ci-head gave no answer to read (%v), and no read of it is a pass\n", ciHeadReadGitHubWord, err)
				return exitCode(ciHeadReadGitHub)
			}
			code, text := ciHeadAnswer(head)
			fmt.Fprint(stdout, text)
			if code != ciHeadAnswered {
				return exitCode(code)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "the head's repository, owner/name")
	cmd.Flags().StringVar(&sha, "sha", "", "the head's whole commit SHA, the pull request's headRefOid")
	return cmd
}

// readCIHead runs `dispatch ci-head --repo <repo> --sha <sha> --json` once, under ciHeadReadTime,
// and decodes its answer. A dispatch that is missing, fails, outlives the bound, or answers what
// is no JSON object of repo and sha, or another repo or sha than the one asked, is an error: the
// command then answers ciHeadReadGitHub, since the copy could not answer and a wait would end at
// no wake, and never answers a pass.
func readCIHead(ctx context.Context, repo, sha string) (ciHead, error) {
	ctx, cancel := context.WithTimeout(ctx, programbound.Of(&ciHeadReadTime))
	defer cancel()
	cmd := exec.CommandContext(ctx, "dispatch", "ci-head", "--repo", repo, "--sha", sha, "--json")
	killed := procgroup.Configure(cmd)
	var output bytes.Buffer
	cmd.Stdout = &output
	if err := procgroup.Run(cmd, procgroup.NoReaper); err != nil {
		if killed() {
			return ciHead{}, fmt.Errorf("it ran past %s", programbound.Of(&ciHeadReadTime))
		}
		if ending := procgroup.Ended(err).String(); ending != "" {
			return ciHead{}, errors.New(ending)
		}
		return ciHead{}, errors.New("it could not run")
	}
	var head ciHead
	if err := json.Unmarshal(output.Bytes(), &head); err != nil {
		return ciHead{}, errors.New("its answer is no JSON object of a head")
	}
	if head.Repo != repo || head.SHA != sha {
		return ciHead{}, fmt.Errorf("its answer names %q at %q, not the head asked", head.Repo, head.SHA)
	}
	return head, nil
}

// ciHeadAnswer is the answer to head and its text. A head the copy does not hold (held false, or no
// revision or checks) is ciHeadReadGitHub, with Dispatch's reason (unread). A held head that is
// settled and complete, with no unresolved run, is ciHeadAnswered, and its text lists each check
// run, one a line: the name quoted, its conclusion (its status where it has none), its check-run id
// and its App. A held head that has not settled (settled false) is ciHeadWait: a check had not
// finished at its revision, and the settlement that ends that brings the next CI wake. Every other
// held head is ciHeadReadGitHub, since no further wake may come for it: a settled head whose
// evidence is not complete (a partial view may lack a run GitHub has) or holds a run whose
// completed observations differ (unresolved), and a head whose settlement the copy does not know.
func ciHeadAnswer(head ciHead) (int, string) {
	if !head.Held || head.Revision == nil || head.Checks == nil {
		unread := "no reason given"
		if head.Unread != nil {
			unread = *head.Unread
		}
		return ciHeadReadGitHub, fmt.Sprintf("%s: Dispatch's copy does not hold %s@%s (%s)\n", ciHeadReadGitHubWord, head.Repo, head.SHA, unread)
	}
	if head.Settled != nil && !*head.Settled {
		return ciHeadWait, fmt.Sprintf("%s: %s@%s revision %d has not settled: a check had not finished at its revision\n",
			ciHeadWaitWord, head.Repo, head.SHA, *head.Revision)
	}
	var unproven []string
	if head.Settled == nil {
		unproven = append(unproven, "the copy does not know whether it settled")
	}
	if head.Complete == nil || !*head.Complete {
		unproven = append(unproven, "not complete: a partial view may lack a run GitHub has")
	}
	for _, check := range head.Checks {
		if check.Unresolved {
			unproven = append(unproven, fmt.Sprintf("%s %s%d unresolved: two completed observations of it differ", strconv.Quote(check.Name), ciHeadRun, check.CheckRunID))
		}
	}
	if len(unproven) > 0 {
		return ciHeadReadGitHub, fmt.Sprintf("%s: %s@%s revision %d proves no pass, and no further CI wake may come for it: %s\n",
			ciHeadReadGitHubWord, head.Repo, head.SHA, *head.Revision, strings.Join(unproven, "; "))
	}
	lines := []string{fmt.Sprintf("%s: %s@%s revision %d, settled and complete", ciHeadAnsweredWord, head.Repo, head.SHA, *head.Revision)}
	checks := slices.Clone(head.Checks)
	slices.SortStableFunc(checks, func(a, b ciHeadCheck) int { return strings.Compare(a.Name, b.Name) })
	for _, check := range checks {
		word := check.Status
		if check.Conclusion != nil {
			word = *check.Conclusion
		}
		lines = append(lines, fmt.Sprintf("%s %s (%s%d, %s%d)", strconv.Quote(check.Name), word, ciHeadRun, check.CheckRunID, ciHeadApp, check.AppID))
	}
	return ciHeadAnswered, strings.Join(lines, "\n") + "\n"
}
