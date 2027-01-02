package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
)

func githubStackCommand() subcommand {
	command := newSubcommand("github-stack", `Checks that a GitHub App lands a group of one plain pull request and a native GitHub stack at their tested heads. A separate author opens the pull requests. The reviewer token approves their tested heads and the bot token posts the configured check and makes the pinned squash calls. The checker reads the squash history, stack closure, and final tree, as well as GitHub's decisions in the missing merge method, missing lower-layer check, and moved-head cases.
Rules: linear history, squash alone, no merge queue or up-to-date requirement, one approving review with a code owner's review, no code owner on the files the run writes, and the required checks of the profile cutover: ci from --ci-app-id, the configured check from the configured App and the window's check from --window-app-id, and no other check. ci is the check --ci-check names, ci by default. Each required_status_checks rule must list its checks. Classic branch protection must require no status check. When its answer leaves required_status_checks out, the run reads them from their own endpoint.
Required checks: The run posts only the configured check. Before it posts the configured check for a merge call, it reads the check runs of each head the call needs, in passes, until one pass shows ci and the window's check passed at every head from their Apps, for up to 10 minutes, and records each read. After each list it reads the head's check-suite count: GitHub lists check runs from at most 1,000 check suites, so a head with more stops the run. A negative case whose last read of each head before its call does not show both passed, or has no count or a count over 1,000, is UNKNOWN, since GitHub may have refused it for one of those checks.
Refusals: A negative case passes only when GitHub's refusal gives its one reason: merge commits not allowed for the missing merge method, the configured check for the missing lower-layer check, and the pin for the moved head. A refusal that gives another reason as well, such as another required check, a review or the pin, is UNKNOWN. Each sentence of the refusal must give one of those reasons or be GitHub's framing, such as "Repository rule violations found": a sentence the checker does not know counts as another reason. A --moved-layer record whose group call GitHub did not refuse is UNKNOWN, since it does not show the pin.
Faults: --no-merge-method, --lower-unposted, --moved-layer or --wrong-staging plants one fault in the group and opens no negative case. --moved-layer readies the moved head as the route would (approved, ci and the window's check passed, the configured check posted) before the call at the tested head, so a refusal shows the pin. A record that names a fault it does not show is UNKNOWN.
Cleanup: When GitHub does not merge a call, or the run stops after a post or during one, the run posts the configured check failed on each head it posted on, on a context of its own with a budget for each post, so GitHub cannot merge those heads later.
Tokens: GH_AUTHOR_TOKEN holds the separate author's token, GH_REVIEWER_TOKEN holds the configured App's reviewer token, and GH_TOKEN holds its installation token. The installation token must read current_user_can_bypass never on each applicable ruleset.
Writes to the scratch repository.`,
		collectGithubStack, checkGithubStack)
	command.flags = func(fs *flag.FlagSet, o *options) {
		// A live run's default is three layers. A replay that names no --layers judges the
		// record by the layer count the record holds, so a two-layer record needs no flag.
		o.layers = 3
		fs.Func("layers", "number of stack layers, 2 through 30 (3)", func(value string) error {
			n, err := strconv.Atoi(value)
			if err != nil {
				return errors.New("--layers must be a number from 2 through 30")
			}
			o.layers, o.layersGiven = n, true
			return nil
		})
		fs.Int64Var(&o.stackTarget.AppID, "merge-bot-app-id", 0, "GitHub App ID of the bot and reviewer")
		fs.StringVar(&o.stackTarget.CheckName, "merge-bot-check", "", "required check name posted by the bot")
		fs.Int64Var(&o.stackTarget.CIAppID, "ci-app-id", 0, "GitHub App ID that posts ci; main's rules must require ci from this App")
		fs.StringVar(&o.stackTarget.CICheck, "ci-check", stackCICheck, "the name of ci, the check the branch requires from --ci-app-id")
		fs.Int64Var(&o.stackTarget.WindowAppID, "window-app-id", 0, "GitHub App ID that posts the window's check, the check --window-check names; main's rules must require it from this App")
		fs.StringVar(&o.stackTarget.WindowCheck, "window-check", checknames.MergeWindowCheck, "the name of the window's check")
		fs.StringVar(&o.stackTarget.MainRef, "main-ref", "", "default branch of the scratch repository")
		fs.StringVar(&o.stackTarget.ProductionRepo, "production-repo", "", "the operator's production repository, owner/repository, which the run refuses to write to")
		fs.Func("profile", "cutover (the default): linear history, squash alone, one approving review with a code owner's review, and the required checks ci, the configured check and the window's check, each from its App, and no other", func(profile string) error {
			if profile != stackProfileCutover {
				return fmt.Errorf("github-stack has one profile, %s, not %q", stackProfileCutover, profile)
			}
			return nil
		})
		for _, fault := range stackFaults {
			fs.BoolFunc(fault, "plant the fault "+fault+" in a live run's group, alone; the check must then fail", func(string) error {
				if o.fault != "" && o.fault != fault {
					return fmt.Errorf("a run plants one fault at most, and --%s is set", o.fault)
				}
				o.fault = fault
				return nil
			})
		}
	}
	command.args = func(o *options) error {
		if o.layers < 2 || o.layers > 30 {
			return errors.New("--layers must be from 2 through 30: a stack has two layers or more, and the merge window walks at most 30 (mergewindow.maxChain)")
		}
		return nil
	}
	command.liveArgs = func(o *options, fs *flag.FlagSet) error {
		if !suppliedFlag(fs, "repo") {
			return errors.New("github-stack requires --repo naming a scratch repository")
		}
		if err := o.stackTarget.validate(); err != nil {
			return err
		}
		if strings.EqualFold(o.repo, o.stackTarget.ProductionRepo) {
			return fmt.Errorf("github-stack requires --repo naming a scratch repository, not the production repository %s", o.stackTarget.ProductionRepo)
		}
		return nil
	}
	command.replayArgs = func(o *options, fs *flag.FlagSet) error {
		t := o.stackTarget
		return validateReplayArguments(fs,
			replayArgument{"merge-bot-app-id", t.AppID > 0, "be a positive GitHub App ID"},
			replayArgument{"merge-bot-check", strings.TrimSpace(t.CheckName) != "", "name the required check"},
			replayArgument{"merge-bot-check", t.CheckName != t.CICheck, "name the bot's check, not ci"},
			replayArgument{"ci-check", validCICheck(t.CICheck, t.WindowCheck) == nil, "name a check other than " + checknames.MergeBotCheck + " and the window's check"},
			replayArgument{"ci-app-id", t.CIAppID > 0, "be a positive GitHub App ID"},
			replayArgument{"window-app-id", t.WindowAppID > 0, "be a positive GitHub App ID"},
			replayArgument{"window-check", strings.TrimSpace(t.WindowCheck) != "", "name the window's check"},
			replayArgument{"window-check", t.WindowCheck != t.CICheck, "name the window's check, not ci"},
			replayArgument{"window-check", t.WindowCheck != t.CheckName, "name a check other than the one --merge-bot-check names"},
			replayArgument{"main-ref", validStackMainRef(t.MainRef), "name a literal branch without refs/heads/"},
			replayArgument{"production-repo", repoName.MatchString(t.ProductionRepo), "name the operator's production repository as owner/repository"},
		)
	}
	command.prepare = func(data any, o options, fs *flag.FlagSet) error {
		if o.fromFile == "" {
			return nil
		}
		r := data.(*githubStackRecord)
		if r.Target == nil {
			return nil
		}
		flags, target := o.stackTarget, *r.Target
		for _, field := range []struct {
			name, recorded, supplied string
			hasRecord                bool
		}{
			{"merge-bot-app-id", strconv.FormatInt(target.AppID, 10), strconv.FormatInt(flags.AppID, 10), target.AppID != 0},
			{"merge-bot-check", target.CheckName, flags.CheckName, target.CheckName != ""},
			{"ci-app-id", strconv.FormatInt(target.CIAppID, 10), strconv.FormatInt(flags.CIAppID, 10), target.CIAppID != 0},
			{"ci-check", target.CICheck, flags.CICheck, target.CICheck != ""},
			{"window-app-id", strconv.FormatInt(target.WindowAppID, 10), strconv.FormatInt(flags.WindowAppID, 10), target.WindowAppID != 0},
			{"window-check", target.WindowCheck, flags.WindowCheck, target.WindowCheck != ""},
			{"main-ref", target.MainRef, flags.MainRef, target.MainRef != ""},
		} {
			if field.hasRecord && suppliedFlag(fs, field.name) && field.supplied != field.recorded {
				return fmt.Errorf("--%s %s does not match the record's %s", field.name, field.supplied, field.recorded)
			}
		}
		if suppliedFlag(fs, "production-repo") && target.ProductionRepo != "" && !strings.EqualFold(flags.ProductionRepo, target.ProductionRepo) {
			return fmt.Errorf("--production-repo=%q differs from recorded %q", flags.ProductionRepo, target.ProductionRepo)
		}
		return nil
	}
	return command
}

func (t githubStackTarget) validate() error {
	switch {
	case t.AppID <= 0:
		return errors.New("--merge-bot-app-id must be positive")
	case strings.TrimSpace(t.CheckName) == "":
		return errors.New("--merge-bot-check must name the required check")
	case !repoName.MatchString(t.ProductionRepo):
		return errors.New("--production-repo must name the operator's production repository as owner/repository")
	case t.MainRef == "":
		return errors.New("--main-ref must name the scratch repository's default branch")
	case !validStackMainRef(t.MainRef):
		return errors.New("--main-ref must name a literal branch without refs/heads/")
	case t.CIAppID <= 0:
		return errors.New("--ci-app-id must be a positive GitHub App ID")
	case t.WindowAppID <= 0:
		return errors.New("--window-app-id must be a positive GitHub App ID")
	case strings.TrimSpace(t.WindowCheck) == "":
		return errors.New("--window-check must name the window's check")
	case t.WindowCheck == t.CheckName:
		return fmt.Errorf("--window-check names %s, the check --merge-bot-check names, not the window's", t.WindowCheck)
	case t.WindowCheck == t.CICheck:
		return fmt.Errorf("--window-check and --ci-check both name %s: the window's check and ci are two checks", t.WindowCheck)
	case t.CheckName == t.CICheck:
		return fmt.Errorf("--merge-bot-check and --ci-check both name %s: the bot's check and ci are two checks", t.CheckName)
	}
	return validCICheck(t.CICheck, t.WindowCheck)
}

func validStackMainRef(ref string) bool {
	if strings.HasPrefix(ref, "refs/") || strings.HasPrefix(ref, "-") ||
		strings.Contains(ref, "..") || strings.Contains(ref, "@{") ||
		strings.ContainsAny(ref, " ~^:?*[\\\t\r\n") {
		return false
	}
	for part := range strings.SplitSeq(ref, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".") || strings.HasSuffix(part, ".lock") || part == "@" {
			return false
		}
	}
	return true
}

// recordedStackTarget returns the target a record was collected under. A target field the record
// does not hold comes from its flag, and a flag that names another value than the record is
// refused, so a replay judges the record by the settings of its own run.
func recordedStackTarget(r *githubStackRecord, o options) (githubStackTarget, error) {
	if err := replayRepo(r.Repo, o); err != nil {
		return githubStackTarget{}, err
	}
	flags := o.stackTarget
	t := flags
	if r.Target != nil {
		t = *r.Target
		t.AppID = cmp.Or(t.AppID, flags.AppID)
		t.CheckName = cmp.Or(t.CheckName, flags.CheckName)
		t.CIAppID = cmp.Or(t.CIAppID, flags.CIAppID)
		t.CICheck = cmp.Or(t.CICheck, flags.CICheck)
		t.WindowAppID = cmp.Or(t.WindowAppID, flags.WindowAppID)
		t.WindowCheck = cmp.Or(t.WindowCheck, flags.WindowCheck)
		t.MainRef = cmp.Or(t.MainRef, flags.MainRef)
		t.ProductionRepo = cmp.Or(t.ProductionRepo, flags.ProductionRepo)
	}
	if err := t.validate(); err != nil {
		return githubStackTarget{}, fmt.Errorf("the record's target is incomplete, so its run's settings are unknown: %w", err)
	}
	return t, nil
}

type githubStackClient struct {
	*apiClient
	target githubStackTarget
}

const mergeAsyncWait = 5 * time.Minute

var (
	requiredChecksWait = 10 * time.Minute
	githubStackPoll    = 5 * time.Second
)

const (
	reviewerTokenEnv = "GH_REVIEWER_TOKEN"
	authorTokenEnv   = "GH_AUTHOR_TOKEN"
)

func collectGithubStack(ctx context.Context, c *apiClient, o options, r *githubStackRecord) error {
	target := o.stackTarget
	r.Repo, r.Layers, r.Fault, r.Target = o.repo, o.layers, o.fault, &target
	if c.githubToken == "" {
		return fmt.Errorf("GH_TOKEN is required for scratch repository writes")
	}
	reviewToken, authorToken := os.Getenv(reviewerTokenEnv), os.Getenv(authorTokenEnv)
	if reviewToken == "" {
		return fmt.Errorf("%s is required: App %d's reviewer token approves each pull request at its tested head before its %s post", reviewerTokenEnv, target.AppID, target.CheckName)
	}
	if authorToken == "" {
		return fmt.Errorf("%s is required: another App opens each pull request, since App %d cannot approve its own", authorTokenEnv, target.AppID)
	}
	if err := c.guardScratchRepository(ctx, o.repo, target.MainRef, target.ProductionRepo); err != nil {
		return err
	}
	c.http.Transport = &writeRecorder{base: cmp.Or(c.http.Transport, http.DefaultTransport), writes: &r.Writes}
	author, reviewer := *c, *c
	author.githubToken, reviewer.githubToken = authorToken, reviewToken
	bot := &githubStackClient{apiClient: c, target: target}
	source := "/repos/" + o.repo + "/rules/branches/" + url.PathEscape(target.MainRef)
	read, err := c.readListPages(ctx, listRead{source: source}, source)
	if err != nil {
		return err
	}
	rules, problems := listRows[branchRule](read, false)
	if len(problems) > 0 {
		return fmt.Errorf("GitHub %s: %s %s", source, problems[0].path, problems[0].reason)
	}
	r.MainRules = &rules
	protection, err := readBranchProtection(ctx, c, o.repo, target.MainRef)
	if err != nil {
		return err
	}
	r.MainProtection = &protection
	if protection.HTTPStatus == http.StatusOK && protection.RequiredStatusChecks == nil {
		checks, err := readStatusChecks(ctx, c, o.repo, target.MainRef)
		if err != nil {
			return err
		}
		r.MainStatusChecks = &checks
	}
	var unmet result
	checkStackRules(&unmet, r.MainRules, target)
	checkStackProtection(&unmet, r.MainProtection, r.MainStatusChecks, target)
	if len(unmet.unknown) > 0 {
		return fmt.Errorf("the rules on %s are not the route's: %s", target.MainRef, strings.Join(unmet.unknown, "; "))
	}
	if err := c.readStackBypass(ctx, o.repo, rules, &r.RulesetBypass); err != nil {
		return err
	}
	checkStackBypass(&unmet, r.MainRules, r.RulesetBypass)
	if len(unmet.unknown) > 0 {
		return fmt.Errorf("the bot's token may bypass main's rules: %s", strings.Join(unmet.unknown, "; "))
	}
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	prefix := "merge-bot-stack-" + hex.EncodeToString(nonce[:])
	if _, owners := codeOwnerReview(r.MainRules); owners {
		if r.CodeOwners, err = c.readCodeOwners(ctx, o.repo, stackPaths(prefix, o.layers, o.fault), target.MainRef); err != nil {
			return err
		}
		checkCodeOwners(&unmet, r.MainRules, r.CodeOwners, target)
		if len(unmet.unknown) > 0 {
			return fmt.Errorf("the run's files must have no code owner, since main's rules require a code owner's review: %s", strings.Join(unmet.unknown, "; "))
		}
	}
	r.Group = &stackGroup{}
	if err := bot.landGroup(ctx, &author, &reviewer, o, prefix+"/group", r); err != nil {
		return err
	}
	if o.fault != "" {
		return nil
	}
	for _, name := range negativeCases {
		r.Negatives = append(r.Negatives, negativeCase{Name: name})
		if err := bot.runNegative(ctx, &author, &reviewer, o.repo, prefix+"/"+name, &r.Negatives[len(r.Negatives)-1]); err != nil {
			return err
		}
	}
	return nil
}

func (c *apiClient) readStackBypass(ctx context.Context, repo string, rules []branchRule, reads *[]rulesetBypass) error {
	for _, id := range routeRulesets(rules) {
		var answer struct {
			CurrentUserCanBypass string `json:"current_user_can_bypass"`
		}
		err := c.get(ctx, fmt.Sprintf("/repos/%s/rulesets/%d", repo, id), &answer)
		*reads = append(*reads, rulesetBypass{RulesetID: id, Value: answer.CurrentUserCanBypass})
		if err != nil {
			return fmt.Errorf("the bot's token cannot read current_user_can_bypass on ruleset %d: %w", id, err)
		}
	}
	return nil
}

type writeRecorder struct {
	base   http.RoundTripper
	writes *[]writeRequest
}

func (w *writeRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := w.base.RoundTrip(req)
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		*w.writes = append(*w.writes, writeRequest{Method: req.Method, Path: req.URL.Path, At: time.Now().UTC(), HTTPStatus: status})
	}
	return resp, err
}

func (c *githubStackClient) landGroup(ctx context.Context, author, reviewer *apiClient, o options, prefix string, r *githubStackRecord) error {
	repo, g := o.repo, r.Group
	base, baseTree, err := c.mainHead(ctx, repo, c.target.MainRef)
	if err != nil {
		return err
	}
	g.TestedMain = base
	g.MainReads = append(g.MainReads, headRead{At: time.Now().UTC(), SHA: base})
	plainChange := stackBlob(prefix+"/plain.txt", "the measured group's plain pull request\n")
	plain, _, err := author.openStackPull(ctx, repo, prefix+"/plain", base, baseTree, c.target.MainRef, "test: the measured group's plain pull request", plainChange)
	if err != nil {
		return err
	}
	g.Plain = &plain
	stack, number, changes, err := author.openStack(ctx, repo, prefix, base, baseTree, c.target.MainRef, o.layers)
	g.Stack, g.StackNumber = stack, number
	if err != nil {
		return err
	}
	staged := append([]any{plainChange}, changes...)
	if o.fault == faultWrongStaging {
		g.StagingOnly = prefix + "/staging-only.txt"
		staged = append(staged, stackBlob(g.StagingOnly, "a file only the staging holds\n"))
	}
	if g.Staging, err = c.stage(ctx, repo, prefix+"/staging", base, baseTree, staged); err != nil {
		return err
	}
	pulls := append([]pullRequest{plain.pullRequest}, testedPulls(g.Stack)...)
	g.Reviews = []stackReview{}
	for _, pr := range pulls {
		if err := reviewer.approve(ctx, repo, pr.Number, pr.Head, &g.Reviews); err != nil {
			return err
		}
	}
	if err := c.awaitRequired(ctx, repo, []pullHead{{Number: plain.Number, Head: plain.Head}}, &g.RequiredReads); err != nil {
		return err
	}
	post, err := c.postAfterRead(ctx, repo, base, plain.Number, plain.Head, &g.MainReads)
	if err != nil {
		return c.abandon(ctx, repo, []mergeBotPost{post}, &g.FailurePosts, err)
	}
	g.Posts = append(g.Posts, post)
	if r.App, err = c.checkApp(ctx, repo, post.Check.ID); err != nil {
		return c.abandon(ctx, repo, g.Posts, &g.FailurePosts, err)
	}
	if g.PlainMerge, err = c.mergePull(ctx, repo, plain.Number, plain.Head); err != nil {
		return c.abandon(ctx, repo, g.Posts, &g.FailurePosts, err)
	}
	if !g.PlainMerge.Merged {
		g.FailurePosts, err = c.failStanding(ctx, repo, g.Posts)
		return errors.Join(err, c.readGroupEnd(ctx, repo, g))
	}
	layerHeads := make([]pullHead, len(g.Stack))
	for i, layer := range g.Stack {
		layerHeads[i] = pullHead{Number: layer.Number, Head: layer.Head}
	}
	if err := c.awaitRequired(ctx, repo, layerHeads, &g.RequiredReads); err != nil {
		return err
	}
	var layerPosts []mergeBotPost
	for i, layer := range g.Stack {
		if i == 0 && o.fault == faultLowerUnposted {
			continue
		}
		post, err := c.postAfterRead(ctx, repo, g.PlainMerge.MergeSHA, layer.Number, layer.Head, &g.MainReads)
		if err != nil {
			return c.abandon(ctx, repo, append(layerPosts, post), &g.FailurePosts, err)
		}
		layerPosts = append(layerPosts, post)
		g.Posts = append(g.Posts, post)
	}
	top := g.Stack[len(g.Stack)-1]
	if o.fault == faultMovedLayer {
		if err := c.plantMovedLayer(ctx, author, reviewer, repo, prefix, g, &layerPosts); err != nil {
			return c.abandon(ctx, repo, layerPosts, &g.FailurePosts, err)
		}
	}
	method := "squash"
	if o.fault == faultNoMergeMethod {
		method = ""
	}
	if g.MergeAsync, err = c.mergeAsync(ctx, repo, top.Number, top.Head, method); err != nil {
		return c.abandon(ctx, repo, layerPosts, &g.FailurePosts, err)
	}
	if err := c.awaitMergeAsync(ctx, repo, g.MergeAsync); err != nil {
		return c.abandon(ctx, repo, layerPosts, &g.FailurePosts, err)
	}
	if g.MergeAsync.Result != "merged" {
		if g.FailurePosts, err = c.failStanding(ctx, repo, layerPosts); err != nil {
			return err
		}
	}
	return c.readGroupEnd(ctx, repo, g)
}

// plantMovedLayer moves the top layer after its test and readies the moved head as the route
// would: the reviewer approves it, the run waits until ci and the window's check pass on every
// layer at its current head, and it posts the configured check on the moved head. The group's call
// still pins the tested head, so GitHub has only the pin left to refuse it for.
func (c *githubStackClient) plantMovedLayer(ctx context.Context, author, reviewer *apiClient, repo, prefix string, g *stackGroup, posts *[]mergeBotPost) error {
	top := g.Stack[len(g.Stack)-1]
	var err error
	if g.MovedHead, g.MovedHeadRead, err = c.moveTopLayer(ctx, author, repo, prefix, g.Stack); err != nil {
		return err
	}
	if err := reviewer.approve(ctx, repo, top.Number, g.MovedHead, &g.Reviews); err != nil {
		return err
	}
	heads := make([]pullHead, len(g.Stack))
	for i, layer := range g.Stack {
		heads[i] = pullHead{Number: layer.Number, Head: layer.Head}
	}
	heads[len(heads)-1].Head = g.MovedHead
	if err := c.awaitRequired(ctx, repo, heads, &g.RequiredReads); err != nil {
		return err
	}
	post, err := c.postAfterRead(ctx, repo, g.PlainMerge.MergeSHA, top.Number, g.MovedHead, &g.MainReads)
	if err != nil {
		*posts = append(*posts, post)
		return err
	}
	*posts = append(*posts, post)
	g.Posts = append(g.Posts, post)
	return nil
}

func (c *apiClient) moveTopLayer(ctx context.Context, author *apiClient, repo, prefix string, stack []stackPull) (string, *headRead, error) {
	top := stack[len(stack)-1]
	moved, err := author.moveHead(ctx, repo, fmt.Sprintf("%s/layer-%d", prefix, len(stack)), top.Head, prefix+"/moved.txt")
	if err != nil {
		return moved, nil, err
	}
	read, err := c.awaitPullHead(ctx, repo, top.Number, moved)
	return moved, read, err
}

func (c *githubStackClient) runNegative(ctx context.Context, author, reviewer *apiClient, repo, prefix string, n *negativeCase) error {
	base, baseTree, err := c.mainHead(ctx, repo, c.target.MainRef)
	if err != nil {
		return err
	}
	n.TestedMain = base
	n.MainReads = append(n.MainReads, headRead{At: time.Now().UTC(), SHA: base})
	stack, number, _, err := author.openStack(ctx, repo, prefix, base, baseTree, c.target.MainRef, 2)
	n.Stack, n.StackNumber = stack, number
	if err != nil {
		return err
	}
	n.Reviews = []stackReview{}
	for _, layer := range n.Stack {
		if err := reviewer.approve(ctx, repo, layer.Number, layer.Head, &n.Reviews); err != nil {
			return err
		}
	}
	lower, top := n.Stack[0], n.Stack[1]
	heads := []string{lower.Head, top.Head}
	if n.Name == caseMovedHead {
		if n.MovedHead, n.MovedHeadRead, err = c.moveTopLayer(ctx, author, repo, prefix, n.Stack); err != nil {
			return err
		}
		heads[1] = n.MovedHead
		if err := reviewer.approve(ctx, repo, top.Number, n.MovedHead, &n.Reviews); err != nil {
			return err
		}
	}
	posting := []int{0, 1}
	if n.Name == caseLowerUnchecked {
		posting = []int{1}
	}
	needed := []pullHead{{Number: lower.Number, Head: lower.Head}, {Number: top.Number, Head: heads[1]}}
	if err := c.awaitRequired(ctx, repo, needed, &n.RequiredReads); err != nil {
		return err
	}
	for _, i := range posting {
		post, err := c.postAfterRead(ctx, repo, base, n.Stack[i].Number, heads[i], &n.MainReads)
		if err != nil {
			return c.abandon(ctx, repo, append(n.Posts, post), &n.FailurePosts, err)
		}
		n.Posts = append(n.Posts, post)
	}
	if n.MergeAsync, err = c.mergeAsync(ctx, repo, top.Number, top.Head, negativeMethod(n.Name)); err != nil {
		return c.abandon(ctx, repo, n.Posts, &n.FailurePosts, err)
	}
	if err := c.awaitMergeAsync(ctx, repo, n.MergeAsync); err != nil {
		return c.abandon(ctx, repo, n.Posts, &n.FailurePosts, err)
	}
	if n.MergeAsync.Result != "merged" {
		if n.FailurePosts, err = c.failStanding(ctx, repo, n.Posts); err != nil {
			return err
		}
	}
	return c.readPullsEnd(ctx, repo, n.Stack, &n.MergeCommits)
}

func testedPulls(stack []stackPull) []pullRequest {
	prs := make([]pullRequest, len(stack))
	for i, layer := range stack {
		prs[i] = layer.pullRequest
	}
	return prs
}

// postAfterRead posts the configured check passed on head once main reads expected. When the post
// returns an error, GitHub may still have made the check, so the post names head and the caller
// fails it. When main has moved, it returns no post.
func (c *githubStackClient) postAfterRead(ctx context.Context, repo, expected string, number int, head string, reads *[]headRead) (mergeBotPost, error) {
	sha, err := c.mainSHA(ctx, repo, c.target.MainRef)
	if err != nil {
		return mergeBotPost{}, err
	}
	*reads = append(*reads, headRead{At: time.Now().UTC(), SHA: sha})
	if sha != expected {
		return mergeBotPost{}, fmt.Errorf("%s is %s, not %s, before %s on #%d, so the run stops", c.target.MainRef, sha, expected, c.target.CheckName, number)
	}
	post, err := c.postMergeBot(ctx, repo, number, head, "success")
	if err != nil {
		post.Check.HeadSHA = head
	}
	return post, err
}

// awaitRequired reads the check runs of every head a merge call needs, in passes, until one pass
// shows ci and the window's check passed at each head from their Apps, and records every read.
// The run posts only the configured check, and GitHub refuses a merge while a required check has
// not passed, so the run waits for the other two before it posts for the call: a refusal it reads
// after that is not theirs. A head whose checks passed and then changed is read again in the pass
// that ends the wait.
func (c *githubStackClient) awaitRequired(ctx context.Context, repo string, heads []pullHead, reads *[]requiredRead) error {
	bounded, cancel := context.WithTimeout(ctx, requiredChecksWait)
	defer cancel()
	unmet, at := c.target.besideChecks()[0].String(), heads[0]
	for {
		passed := true
		for _, h := range heads {
			runs, err := pageList[checkRun](bounded, c.apiClient, "/repos/"+repo+"/commits/"+url.PathEscape(h.Head)+"/check-runs?filter=all", "check_runs")
			if err != nil {
				if bounded.Err() == nil {
					return fmt.Errorf("#%d: the read of ci and %s at head %s: %w", h.Number, c.target.WindowCheck, h.Head, err)
				}
				passed = false
				break
			}
			read := requiredRead{Head: h.Head, At: time.Now().UTC(), Runs: []checkRun{}}
			for _, run := range runs {
				if run.Name == c.target.CICheck || run.Name == c.target.WindowCheck {
					read.Runs = append(read.Runs, run)
				}
			}
			if read.CheckSuites, err = c.checkSuiteCount(bounded, repo, h.Head); err != nil {
				if bounded.Err() == nil {
					return fmt.Errorf("#%d: the check-suite count at head %s: %w", h.Number, h.Head, err)
				}
				passed = false
				break
			}
			*reads = append(*reads, read)
			if read.CheckSuites > maxListedSuites {
				return fmt.Errorf("#%d: head %s has %d check suites, more than the 1,000 GitHub lists check runs from, so the run cannot read the newest ci and %s runs there", h.Number, h.Head, read.CheckSuites, c.target.WindowCheck)
			}
			if miss := read.unpassed(c.target); miss != "" && passed {
				passed, unmet, at = false, miss, h
			}
		}
		if passed {
			return nil
		}
		select {
		case <-bounded.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("#%d: %s has not passed at head %s within %s, so the run stops before it posts %s for its merge call", at.Number, unmet, at.Head, requiredChecksWait, c.target.CheckName)
		case <-time.After(githubStackPoll):
		}
	}
}

// checkSuiteCount reads how many check suites GitHub holds for head. The run reads it after it
// lists head's check runs: suites are never removed, so a count of 1,000 or fewer then shows that
// the list, which covers at most 1,000 suites, covered them all.
func (c *apiClient) checkSuiteCount(ctx context.Context, repo, head string) (int, error) {
	var answer struct {
		TotalCount *int `json:"total_count"`
	}
	if err := c.get(ctx, "/repos/"+repo+"/commits/"+url.PathEscape(head)+"/check-suites?per_page=1", &answer); err != nil {
		return 0, err
	}
	if answer.TotalCount == nil {
		return 0, errors.New("GitHub's answer holds no total_count")
	}
	return *answer.TotalCount, nil
}

func (c *githubStackClient) postMergeBot(ctx context.Context, repo string, number int, head, conclusion string) (mergeBotPost, error) {
	post := mergeBotPost{Number: number, PostedAt: time.Now().UTC()}
	at := time.Now().UTC()
	var answer checkRun
	err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/check-runs", map[string]any{"name": c.target.CheckName, "head_sha": head, "status": "completed", "conclusion": conclusion, "completed_at": at.Format(time.RFC3339Nano), "output": map[string]string{"title": c.target.CheckName + " tested tree", "summary": "The checker's result for a commit whose tree its passing staging run tested."}}, &answer)
	if err != nil {
		return post, err
	}
	if answer.ID <= 0 || answer.Name != c.target.CheckName || answer.HeadSHA != head || answer.App.ID != c.target.AppID || answer.Conclusion != conclusion || answer.Status != "completed" {
		return post, fmt.Errorf("the posted check run does not show %q from App %d with conclusion %s at %s", c.target.CheckName, c.target.AppID, conclusion, head)
	}
	if answer.CompletedAt.IsZero() {
		answer.CompletedAt = at
	}
	post.Check = answer
	return post, nil
}

// standingCleanupBudget bounds each call that fails one of a run's standing posts. Tests shorten it.
var standingCleanupBudget = 30 * time.Second

// failStanding posts the configured check failed on each post's head, so GitHub cannot merge a
// head the run stopped on. It runs on a context of its own, since the run's context may have
// ended, which is when cleanup matters most, and gives each post its own budget, so a post that
// hangs leaves the next their time. It tries every post before it reports errors, and skips a
// post that names no head.
func (c *githubStackClient) failStanding(ctx context.Context, repo string, posts []mergeBotPost) ([]mergeBotPost, error) {
	var failed []mergeBotPost
	var errs []error
	for _, post := range posts {
		if post.Check.HeadSHA == "" {
			continue
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), standingCleanupBudget)
		failure, err := c.postMergeBot(cleanup, repo, post.Number, post.Check.HeadSHA, "failure")
		cancel()
		if err != nil {
			errs = append(errs, err)
			continue
		}
		failed = append(failed, failure)
	}
	return failed, errors.Join(errs...)
}

// abandon fails the posts a run leaves standing when it stops on cause, records the failure
// posts, and returns cause joined with any error from failing them.
func (c *githubStackClient) abandon(ctx context.Context, repo string, posts []mergeBotPost, failed *[]mergeBotPost, cause error) error {
	done, err := c.failStanding(ctx, repo, posts)
	*failed = append(*failed, done...)
	return errors.Join(cause, err)
}

// readStatusChecks reads main's required status checks from classic branch protection. GitHub
// answers 404 "Required status checks not enabled" when the protection requires none.
func readStatusChecks(ctx context.Context, c *apiClient, repo, branch string) (statusChecksRead, error) {
	path := "/repos/" + repo + "/branches/" + url.PathEscape(branch) + "/protection/required_status_checks"
	body, _, status, err := c.requestWithStatus(ctx, http.MethodGet, path, nil)
	var refused *statusError
	switch {
	case errors.As(err, &refused):
		return statusChecksRead{HTTPStatus: refused.status, statusChecksResponse: statusChecksResponse{Message: refused.message}}, nil
	case err != nil:
		return statusChecksRead{}, fmt.Errorf("main_status_checks: %w", err)
	}
	answer, err := decodeRequiredSetResponse[statusChecksResponse]("main_status_checks", body)
	return statusChecksRead{HTTPStatus: status, statusChecksResponse: answer}, err
}

func (c *githubStackClient) checkApp(ctx context.Context, repo string, id int64) (*appIdentity, error) {
	var run struct {
		ID   int64       `json:"id"`
		Name string      `json:"name"`
		App  appIdentity `json:"app"`
	}
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/check-runs/%d", repo, id), &run); err != nil {
		return nil, err
	}
	if run.ID != id || run.Name != c.target.CheckName || run.App.ID != c.target.AppID || run.App.Slug == "" {
		return &run.App, fmt.Errorf("check run %d does not identify %q from App %d", id, c.target.CheckName, c.target.AppID)
	}
	return &run.App, nil
}

func (c *apiClient) mainSHA(ctx context.Context, repo, refName string) (string, error) {
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := c.get(ctx, "/repos/"+repo+"/git/ref/heads/"+url.PathEscape(refName), &ref); err != nil {
		return "", err
	}
	if ref.Object.SHA == "" {
		return "", fmt.Errorf("%s has no readable head", refName)
	}
	return ref.Object.SHA, nil
}

func stackPaths(prefix string, layers int, fault string) []string {
	group := prefix + "/group"
	paths := []string{group + "/plain.txt"}
	for k := 1; k <= layers; k++ {
		paths = append(paths, fmt.Sprintf("%s/layer-%d.txt", group, k))
	}
	switch fault {
	case "":
	case faultMovedLayer:
		return append(paths, group+"/moved.txt")
	case faultWrongStaging:
		return append(paths, group+"/staging-only.txt")
	default:
		return paths
	}
	for _, name := range negativeCases {
		paths = append(paths, fmt.Sprintf("%s/%s/layer-1.txt", prefix, name), fmt.Sprintf("%s/%s/layer-2.txt", prefix, name))
	}
	return append(paths, prefix+"/"+caseMovedHead+"/moved.txt")
}

func (c *apiClient) openStack(ctx context.Context, repo, prefix, base, baseTree, branch string, layers int) ([]stackPull, int, []any, error) {
	var stack []stackPull
	var changes []any
	var numbers []int
	parent, parentTree, baseRef := base, baseTree, branch
	for k := 1; k <= layers; k++ {
		branch := fmt.Sprintf("%s/layer-%d", prefix, k)
		change := stackBlob(fmt.Sprintf("%s/layer-%d.txt", prefix, k), fmt.Sprintf("stack measurement layer %d\n", k))
		pr, tree, err := c.openStackPull(ctx, repo, branch, parent, parentTree, baseRef, fmt.Sprintf("test: measure stack layer %d", k), change)
		if err != nil {
			return stack, 0, changes, err
		}
		stack = append(stack, pr)
		changes = append(changes, change)
		numbers = append(numbers, pr.Number)
		parent, parentTree, baseRef = pr.Head, tree, branch
	}
	var created struct {
		Number int `json:"number"`
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/stacks", map[string]any{"pull_requests": numbers}, &created); err != nil {
		return stack, 0, changes, err
	}
	for i := range stack {
		read, err := c.stackPull(ctx, repo, stack[i].Number)
		if err != nil {
			return stack, created.Number, changes, err
		}
		stack[i].Stack = read.Stack
		if s := read.Stack; s == nil || s.Number != created.Number || s.Position != i+1 || s.Size != layers || s.Base.Ref != branch {
			return stack, created.Number, changes, fmt.Errorf("layer #%d's stack object does not place it at layer %d of %d of stack %d on %s", stack[i].Number, i+1, layers, created.Number, branch)
		}
	}
	return stack, created.Number, changes, nil
}

func (c *apiClient) openStackPull(ctx context.Context, repo, branch, parent, parentTree, base, title string, change map[string]any) (stackPull, string, error) {
	tree, err := c.newTree(ctx, repo, parentTree, []any{change})
	if err != nil {
		return stackPull{}, "", err
	}
	commit, err := c.newCommit(ctx, repo, title, tree, parent)
	if err != nil {
		return stackPull{}, "", err
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/git/refs", map[string]any{"ref": "refs/heads/" + branch, "sha": commit}, nil); err != nil {
		return stackPull{}, "", err
	}
	var opened struct {
		Number int `json:"number"`
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/pulls", map[string]any{"title": title, "head": branch, "base": base, "body": "One-file pull request for the stack measurement."}, &opened); err != nil {
		return stackPull{}, "", err
	}
	pr, err := c.stackPull(ctx, repo, opened.Number)
	if err != nil {
		return stackPull{}, "", err
	}
	if pr.Head != commit {
		return pr, tree, fmt.Errorf("#%d's head %s is not the commit %s the run created", pr.Number, pr.Head, commit)
	}
	return pr, tree, nil
}

func (c *apiClient) stage(ctx context.Context, repo, branch, base, baseTree string, changes []any) (*mergeCommit, error) {
	tree, err := c.newTree(ctx, repo, baseTree, changes)
	if err != nil {
		return nil, err
	}
	commit, err := c.newCommit(ctx, repo, "test: stage the measured group", tree, base)
	if err != nil {
		return nil, err
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/git/refs", map[string]any{"ref": "refs/heads/" + branch, "sha": commit}, nil); err != nil {
		return nil, err
	}
	return &mergeCommit{SHA: commit, Tree: tree, Parents: []string{base}}, nil
}

func (c *apiClient) moveHead(ctx context.Context, repo, branch, head, path string) (string, error) {
	tree, err := c.tree(ctx, repo, head)
	if err != nil {
		return "", err
	}
	moved, err := c.newTree(ctx, repo, tree, []any{stackBlob(path, "a commit after the layer's test\n")})
	if err != nil {
		return "", err
	}
	commit, err := c.newCommit(ctx, repo, "test: move the top layer after its test", moved, head)
	if err != nil {
		return "", err
	}
	return commit, c.send(ctx, http.MethodPatch, "/repos/"+repo+"/git/refs/heads/"+branch, map[string]any{"sha": commit, "force": false}, nil)
}

func (c *apiClient) newCommit(ctx context.Context, repo, message, tree, parent string) (string, error) {
	var commit struct {
		SHA string `json:"sha"`
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/git/commits", map[string]any{"message": message, "tree": tree, "parents": []string{parent}}, &commit); err != nil {
		return "", err
	}
	return commit.SHA, nil
}

func (c *apiClient) newTree(ctx context.Context, repo, baseTree string, entries []any) (string, error) {
	var tree struct {
		SHA string `json:"sha"`
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/git/trees", map[string]any{"base_tree": baseTree, "tree": entries}, &tree); err != nil {
		return "", err
	}
	return tree.SHA, nil
}

func stackBlob(path, content string) map[string]any {
	return map[string]any{"path": path, "mode": "100644", "type": "blob", "content": content}
}

func (c *apiClient) measuredWrite(ctx context.Context, method, path string, body any) (int, []byte, error) {
	req, err := c.newRequest(ctx, method, path, body)
	if err != nil {
		return 0, nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, requestFailed(method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 500 {
		return resp.StatusCode, nil, fmt.Errorf("GitHub %s %s: HTTP %d", method, path, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, inputLimit+1))
	if err != nil || len(b) > inputLimit {
		return resp.StatusCode, nil, fmt.Errorf("GitHub %s %s: response unreadable or exceeds %d bytes", method, path, inputLimit)
	}
	return resp.StatusCode, b, nil
}

func (c *apiClient) mergePull(ctx context.Context, repo string, number int, sha string) (*pullMerge, error) {
	m := &pullMerge{Number: number, SHA: sha, MergeMethod: "squash", CalledAt: time.Now().UTC()}
	status, b, err := c.measuredWrite(ctx, http.MethodPut, fmt.Sprintf("/repos/%s/pulls/%d/merge", repo, number), map[string]string{"merge_method": m.MergeMethod, "sha": sha})
	m.AnsweredAt, m.HTTPStatus = time.Now().UTC(), status
	if err != nil {
		return m, err
	}
	var answer struct {
		SHA     string `json:"sha"`
		Merged  bool   `json:"merged"`
		Message string `json:"message"`
	}
	if json.Unmarshal(b, &answer) == nil {
		m.Merged, m.MergeSHA, m.Message = answer.Merged && status == http.StatusOK, answer.SHA, answer.Message
	}
	return m, nil
}

func (c *apiClient) approve(ctx context.Context, repo string, number int, head string, reviews *[]stackReview) error {
	status, b, err := c.measuredWrite(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/pulls/%d/reviews", repo, number), map[string]string{"commit_id": head, "event": "APPROVE"})
	if err != nil {
		return err
	}
	var answer struct {
		ID   int64 `json:"id"`
		User struct {
			Login string `json:"login"`
		} `json:"user"`
		State       string    `json:"state"`
		CommitID    string    `json:"commit_id"`
		SubmittedAt time.Time `json:"submitted_at"`
		Message     string    `json:"message"`
		Errors      []any     `json:"errors"`
	}
	decodeErr := json.Unmarshal(b, &answer)
	if status != http.StatusOK {
		return fmt.Errorf("GitHub refused the approval of #%d at %s: HTTP %d %s %v", number, head, status, answer.Message, answer.Errors)
	}
	if decodeErr != nil {
		return fmt.Errorf("GitHub's answer to the approval of #%d at %s is unreadable", number, head)
	}
	*reviews = append(*reviews, stackReview{Number: number, ID: answer.ID, Login: answer.User.Login, State: answer.State, CommitID: answer.CommitID, SubmittedAt: answer.SubmittedAt})
	return nil
}

func (c *apiClient) awaitPullHead(ctx context.Context, repo string, number int, head string) (*headRead, error) {
	bounded, cancel := context.WithTimeout(ctx, requiredChecksWait)
	defer cancel()
	for {
		pr, err := c.stackPull(bounded, repo, number)
		if err == nil && pr.Head == head {
			return &headRead{At: time.Now().UTC(), SHA: pr.Head}, nil
		}
		if err != nil && bounded.Err() == nil {
			return nil, err
		}
		select {
		case <-bounded.Done():
			return nil, fmt.Errorf("#%d still answers head %s, not its moved head %s, after %s", number, pr.Head, head, requiredChecksWait)
		case <-time.After(githubStackPoll):
		}
	}
}

func (c *apiClient) mergeAsync(ctx context.Context, repo string, number int, sha, method string) (*mergeAsyncCall, error) {
	call := &mergeAsyncCall{Number: number, SHA: sha, MergeMethod: method}
	body := map[string]string{"sha": sha}
	if method != "" {
		body["merge_method"] = method
	}
	call.CalledAt = time.Now().UTC()
	status, b, err := c.measuredWrite(ctx, http.MethodPut, fmt.Sprintf("/repos/%s/pulls/%d/merge-async", repo, number), body)
	call.AnsweredAt, call.HTTPStatus = time.Now().UTC(), status
	if err != nil {
		return call, err
	}
	var answer mergeAsyncAnswer
	if json.Unmarshal(b, &answer) == nil {
		call.Status, call.UUID, call.AnsweredMethod = answer.Status, answer.Details.UUID, answer.Details.MergeMethod
		call.Message = cmp.Or(answer.Details.Message, answer.Message)
	}
	call.Result = call.Status
	return call, nil
}

type mergeAsyncAnswer struct {
	Status  string `json:"status"`
	Message string `json:"message"`
	Details struct {
		UUID        string `json:"uuid"`
		Message     string `json:"message"`
		MergeMethod string `json:"merge_method"`
		SHA         string `json:"sha"`
	} `json:"details"`
}

func (c *apiClient) awaitMergeAsync(ctx context.Context, repo string, call *mergeAsyncCall) error {
	if !call.accepted() || call.UUID == "" {
		return nil
	}
	deadline := call.AnsweredAt.Add(mergeAsyncWait)
	for !call.ended() && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return fmt.Errorf("merge request %s of #%d did not end: %w", call.UUID, call.Number, ctx.Err())
		case <-time.After(githubStackPoll):
		}
		var answer mergeAsyncAnswer
		if err := c.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d/merge-async/%s", repo, call.Number, url.PathEscape(call.UUID)), &answer); err != nil {
			return err
		}
		if answer.Status == "" {
			return fmt.Errorf("merge request %s of #%d has no readable status", call.UUID, call.Number)
		}
		call.Result, call.ResultMessage, call.ResultSHA, call.ResultAt = answer.Status, answer.Details.Message, answer.Details.SHA, time.Now().UTC()
	}
	return nil
}

func (c *apiClient) stackPull(ctx context.Context, repo string, number int) (stackPull, error) {
	var raw struct {
		Number         int        `json:"number"`
		NodeID         string     `json:"node_id"`
		CreatedAt      time.Time  `json:"created_at"`
		MergedAt       *time.Time `json:"merged_at"`
		MergeCommitSHA string     `json:"merge_commit_sha"`
		Head           struct {
			SHA string `json:"sha"`
		} `json:"head"`
		MergedBy *struct {
			Login string `json:"login"`
		} `json:"merged_by"`
		User struct {
			Login string `json:"login"`
		} `json:"user"`
		Stack *pullRequestStack `json:"stack"`
	}
	err := c.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), &raw)
	out := stackPull{pullRequest: pullRequest{Number: raw.Number, NodeID: raw.NodeID, Head: raw.Head.SHA, CreatedAt: raw.CreatedAt, MergedAt: raw.MergedAt, MergeCommitSHA: raw.MergeCommitSHA}, Author: raw.User.Login, Stack: raw.Stack}
	if raw.MergedBy != nil {
		out.MergedBy = raw.MergedBy.Login
	}
	return out, err
}

func (c *apiClient) readPullsEnd(ctx context.Context, repo string, pulls []stackPull, commits *[]mergeCommit) error {
	for i := range pulls {
		read, err := c.stackPull(ctx, repo, pulls[i].Number)
		if err != nil {
			return err
		}
		pulls[i].MergedAt, pulls[i].MergedBy, pulls[i].MergeCommitSHA = read.MergedAt, read.MergedBy, ""
		pulls[i].Author = cmp.Or(pulls[i].Author, read.Author)
		if read.MergedAt == nil || read.MergeCommitSHA == "" {
			continue
		}
		pulls[i].MergeCommitSHA = read.MergeCommitSHA
		commit, err := c.mergeCommit(ctx, repo, read.MergeCommitSHA)
		if err != nil {
			return err
		}
		*commits = append(*commits, commit)
	}
	return nil
}

func (c *githubStackClient) readGroupEnd(ctx context.Context, repo string, g *stackGroup) error {
	pulls := append([]stackPull{*g.Plain}, g.Stack...)
	if err := c.readPullsEnd(ctx, repo, pulls, &g.MergeCommits); err != nil {
		return err
	}
	*g.Plain, g.Stack = pulls[0], pulls[1:]
	var stack struct {
		Number int   `json:"number"`
		Open   *bool `json:"open"`
	}
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/stacks/%d", repo, g.StackNumber), &stack); err != nil {
		return err
	}
	if stack.Number != g.StackNumber {
		return fmt.Errorf("the stack state read names stack %d, not %d", stack.Number, g.StackNumber)
	}
	g.StackOpen = stack.Open
	sha, err := c.mainSHA(ctx, repo, c.target.MainRef)
	if err != nil {
		return err
	}
	final, err := c.mergeCommit(ctx, repo, sha)
	if err != nil {
		return err
	}
	g.FinalMain = &final
	return nil
}

func (c *apiClient) mergeCommit(ctx context.Context, repo, sha string) (mergeCommit, error) {
	var commit struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
	}
	if err := c.get(ctx, "/repos/"+repo+"/git/commits/"+url.PathEscape(sha), &commit); err != nil {
		return mergeCommit{}, err
	}
	out := mergeCommit{SHA: sha, Tree: commit.Tree.SHA, Parents: []string{}}
	for _, parent := range commit.Parents {
		out.Parents = append(out.Parents, parent.SHA)
	}
	return out, nil
}

func runPassed(run checkRun) bool {
	return cievidence.Conclusion(run.Conclusion).Class() == cievidence.ClassPass
}
