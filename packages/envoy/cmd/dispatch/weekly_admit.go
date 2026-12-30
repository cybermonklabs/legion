package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var weeklyRepoName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func weeklyAdmitCommand(ctx context.Context, args []string, env settingValues, out, errOut io.Writer) int {
	flags := flag.NewFlagSet("weekly-admit", flag.ContinueOnError)
	flags.SetOutput(errOut)
	repo := flags.String("repo", "", "repository as owner/name")
	pr := flags.Int("pr", 0, "pull request number")
	head := flags.String("head", "", "exact pull request head SHA")
	base := flags.String("base", "", "exact tested main SHA")
	admin := flags.Bool("admin", false, "preserve the TRAIN administrator route's merge option")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || !weeklyRepoName.MatchString(*repo) || *pr <= 0 || !weeklyOID(*head) || !weeklyOID(*base) {
		fmt.Fprintln(errOut, "weekly-admit requires --repo, --pr, --head and --base")
		return 2
	}
	request := mergebot.WeeklyExternal{Repo: strings.ToLower(*repo), Number: *pr, Branch: "main", Head: *head, Base: *base}
	request.Tree = func(ctx context.Context) (string, error) { return weeklyJoinTree(ctx, request.Base, request.Head) }
	request.Write = func(ctx context.Context) error { return weeklySquash(ctx, out, errOut, request, *admin) }
	request.WriteReserved = func(ctx context.Context) error { return weeklyReservedSquash(ctx, request, *admin) }
	if err := coordinateTrainMerge(ctx, env, request); err != nil {
		fmt.Fprintf(errOut, "weekly-admit: %v\n", err)
		return 1
	}
	return 0
}

func coordinateTrainMerge(ctx context.Context, env settingValues, request mergebot.WeeklyExternal) error {
	if strings.TrimSpace(env.get(mergeBotWeeklyRedSetting)) == "" {
		return request.Write(ctx)
	}
	boot, err := resolveBootConfig(env)
	if err != nil {
		return err
	}
	config, configured := boot.MergeBotWeeklyRed[request.Repo]
	if !configured {
		return request.Write(ctx)
	}
	if err := runWeeklyTrainMerge(ctx, boot, env, request); err != nil {
		var before *weeklyBeforeLease
		if !config.enforce && errors.As(err, &before) {
			slog.Warn("dispatch: TRAIN shadow weekly admission would hold", "repo", request.Repo, "pr", request.Number, "reason", err)
			return request.Write(ctx)
		}
		return err
	}
	return nil
}

type weeklyBeforeLease struct{ error }

func runWeeklyTrainMerge(ctx context.Context, boot bootConfig, env settingValues, request mergebot.WeeklyExternal) error {
	dataDir, err := defaultDataDir()
	if err != nil {
		return &weeklyBeforeLease{err}
	}
	app, _, err := loadAppCredentials(env, dataDir)
	if err != nil {
		return &weeklyBeforeLease{err}
	}
	github, err := githubapp.New(app, boot.GitHubAPIBase)
	if err != nil {
		return &weeklyBeforeLease{err}
	}
	if github == nil {
		return &weeklyBeforeLease{errors.New("no GitHub App for weekly admission reads")}
	}
	database, err := store.Open(ctx, boot.DatabaseURL)
	if err != nil {
		return &weeklyBeforeLease{err}
	}
	defer database.Pool.Close()
	records := mergebotstore.New(database.Pool)
	gates := mergeBotWeeklyRedGates(boot.MergeBotWeeklyRed, records, nil)
	gate := gates[request.Repo]
	if gate.Enforce {
		broker, err := openBroker(boot, slog.Default())
		if err != nil {
			return &weeklyBeforeLease{err}
		}
		if broker == nil {
			return &weeklyBeforeLease{errors.New("no Dispatch broker for weekly required checks")}
		}
		statusClient, err := githubapp.New(app, boot.GitHubAPIBase, githubapp.WithHTTPClient(broker.HTTPClient()))
		if err != nil {
			return &weeklyBeforeLease{err}
		}
		gate.Publish = mergebotgithub.NewLandWrites(statusClient, database.Pool, broker).PostCheck
	}
	reads := mergebotgithub.New(github).WithWriterApp(brokertokens.WriterAppID, brokertokens.WriterAppSlug).ForStaging(slog.Default())
	evaluator := mergewindow.Evaluator{Log: slog.Default()}
	ran, err := evaluator.LeasedPass(ctx, database.Pool, func(ctx context.Context) error {
		return gate.MergeExternal(ctx, records, &reads, request)
	})
	if !ran && err == nil {
		return &weeklyBeforeLease{errors.New("the merge-window lease is held; retry before writing main")}
	}
	return err
}

func weeklyOID(value string) bool {
	if len(value) != 40 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func weeklyJoinTree(ctx context.Context, base, head string) (string, error) {
	output, err := exec.CommandContext(ctx, "git", "merge-tree", "--write-tree", base, head).Output()
	tree, _, _ := strings.Cut(string(output), "\n")
	if err != nil || !weeklyOID(tree) {
		return "", errors.New("could not establish the exact main and pull request join tree")
	}
	return tree, nil
}

func weeklySquashArgs(request mergebot.WeeklyExternal, admin bool) []string {
	args := []string{"pr", "merge", strconv.Itoa(request.Number), "--repo", request.Repo, "--squash", "--match-head-commit", request.Head}
	if admin {
		args = append(args, "--admin")
	}
	return args
}

func weeklySquash(ctx context.Context, out, errOut io.Writer, request mergebot.WeeklyExternal, admin bool) error {
	command := exec.CommandContext(ctx, "gh", weeklySquashArgs(request, admin)...)
	command.Stdout, command.Stderr = out, errOut
	if err := command.Start(); err != nil {
		return &mergebot.MergeNotSent{Reason: err.Error()}
	}
	return command.Wait()
}

type trainMergeState struct {
	State, HeadRefOid, BaseRefOid, BaseRefName, MergeStateStatus string
	IsInMergeQueue, IsMergeQueueEnabled                          *bool
}

const trainMergeStateQuery = `query($owner:String!, $name:String!, $number:Int!) {
 repository(owner:$owner, name:$name) { pullRequest(number:$number) {
  state headRefOid baseRefOid baseRefName mergeStateStatus isInMergeQueue isMergeQueueEnabled
 } }
}`

// An admitted write uses the same inherited GitHub grant as the route's gh pr
// merge. gh api exposes the response to the single synchronous, SHA-pinned
// squash, so a policy refusal is distinguishable from a lost reply.
func weeklyReservedSquash(ctx context.Context, request mergebot.WeeklyExternal, admin bool) error {
	owner, name, _ := strings.Cut(request.Repo, "/")
	read := exec.CommandContext(ctx, "gh", "api", "--hostname", "github.com", "graphql", "-f", "query="+trainMergeStateQuery,
		"-f", "owner="+owner, "-f", "name="+name, "-F", "number="+strconv.Itoa(request.Number))
	output, err := read.Output()
	if err != nil {
		return &mergebot.MergeNotSent{Reason: fmt.Sprintf("read TRAIN pull request before submission: %v", err)}
	}
	var view struct {
		Data struct {
			Repository struct {
				PullRequest trainMergeState
			}
		}
	}
	if err := json.Unmarshal(output, &view); err != nil {
		return &mergebot.MergeNotSent{Reason: "could not decode TRAIN pull request before submission"}
	}
	if err := view.Data.Repository.PullRequest.allows(request, admin); err != nil {
		return &mergebot.MergeNotSent{Reason: err.Error()}
	}

	endpoint := fmt.Sprintf("repos/%s/pulls/%d/merge", request.Repo, request.Number)
	write := exec.CommandContext(ctx, "gh", "api", "--hostname", "github.com", "--include", "--method", "PUT", endpoint,
		"-f", "merge_method=squash", "-f", "sha="+request.Head)
	var response strings.Builder
	write.Stdout = &response
	if err := write.Start(); err != nil {
		return &mergebot.MergeNotSent{Reason: err.Error()}
	}
	waitErr := write.Wait()
	return weeklySquashResponse(response.String(), waitErr)
}

func (current trainMergeState) allows(request mergebot.WeeklyExternal, admin bool) error {
	if current.State != "OPEN" || current.HeadRefOid != request.Head || current.BaseRefOid != request.Base ||
		current.BaseRefName != request.Branch || current.MergeStateStatus == "" ||
		current.IsInMergeQueue == nil || current.IsMergeQueueEnabled == nil {
		return errors.New("TRAIN's pull request no longer matches the admitted head, base and branch")
	}
	if *current.IsInMergeQueue || *current.IsMergeQueueEnabled && !admin {
		return errors.New("the TRAIN pull request would use GitHub's asynchronous merge queue")
	}
	switch current.MergeStateStatus {
	case "DIRTY":
		return errors.New("TRAIN's pull request has a merge conflict")
	case "BLOCKED", "BEHIND":
		if !admin {
			return fmt.Errorf("GitHub does not allow an ordinary TRAIN squash in state %s", current.MergeStateStatus)
		}
	}
	return nil
}

func weeklySquashResponse(output string, waitErr error) error {
	line, _, _ := strings.Cut(output, "\n")
	fields := strings.Fields(line)
	if len(fields) >= 2 && strings.HasPrefix(fields[0], "HTTP/") {
		status, _ := strconv.Atoi(fields[1])
		switch status {
		case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
			http.StatusMethodNotAllowed, http.StatusConflict, http.StatusUnprocessableEntity, http.StatusTooManyRequests:
			return &mergebot.MergeRefusal{Reason: fmt.Sprintf("GitHub refused the TRAIN squash (HTTP %d)", status)}
		case http.StatusOK:
			_, body, found := strings.Cut(strings.ReplaceAll(output, "\r\n", "\n"), "\n\n")
			var result struct {
				Merged *bool  `json:"merged"`
				SHA    string `json:"sha"`
			}
			if found && json.Unmarshal([]byte(body), &result) == nil && result.Merged != nil {
				if !*result.Merged {
					return &mergebot.MergeRefusal{Reason: "GitHub confirmed it did not merge the TRAIN pull request"}
				}
				if weeklyOID(result.SHA) {
					return nil
				}
			}
		}
	}
	if waitErr != nil {
		return fmt.Errorf("TRAIN squash outcome unknown: %w", waitErr)
	}
	return errors.New("TRAIN squash outcome unknown: GitHub's response did not establish whether it merged")
}
