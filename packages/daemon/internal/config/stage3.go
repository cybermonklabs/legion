package config

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type DesignGate string

const (
	DesignGateRootIssues DesignGate = "root-issues"
	DesignGateOff        DesignGate = "off"
)

func (gate DesignGate) Valid() bool {
	return gate == DesignGateRootIssues || gate == DesignGateOff
}

func (gate DesignGate) Steps() []record.DesignStep {
	if gate == DesignGateOff {
		return []record.DesignStep{}
	}
	return []record.DesignStep{record.DesignStepSpec}
}

type Gates struct {
	Design []record.DesignStep
}

func (g Gates) Steps() []record.DesignStep {
	if g.Design == nil {
		return DesignGateRootIssues.Steps()
	}
	return g.Design
}

type Project struct {
	SlackChannels            []string
	CommitIssueTrailerRepos  []ghrepo.Repository
	WatchedWorkflows         []WatchedWorkflow
	Memory                   Memory
	Experiments              []Experiment
	ProductionCheck          claim.Role
	CommentReviews           bool
	DefaultSteps             []plan.Step
	LinkedMergeQueueBranches map[string][]string
	place                    string
}

func (p Project) AllowsLinkedMerge(repo ghrepo.Repository, branch string) bool {
	return slices.Contains(p.LinkedMergeQueueBranches[strings.ToLower(repo.String())], branch)
}

func projectField(key string, project Project) string {
	return memberField("projects", key, project.place)
}

func (p Project) RunsByDefault() []plan.Step {
	if p.DefaultSteps != nil {
		return slices.Clone(p.DefaultSteps)
	}
	return plan.DefaultSteps()
}

const ProductionCheckOff = "off"

func (p Project) ProductionCheckWord() string {
	if p.ProductionCheck == "" {
		return ProductionCheckOff
	}
	return string(p.ProductionCheck)
}

const (
	ReviewOnGitHubApprove = "approve"
	ReviewOnGitHubComment = "comment"
)

type GitHubApp struct {
	AppID                  string
	PrivateKey             string
	PrivateKeyCommand      string
	PrivateKeySecret       string
	TokenCommand           string
	AppOperationsURL       string
	AppOperationsTokenFile string
	Installations          map[string]string
}

type GitHubApps struct {
	Implement          GitHubApp
	Review             GitHubApp
	OneAppForBothRoles bool
}

const missingDispatchTokenFile = "dispatch_token_file is required when dispatch_url is configured"

var (
	slackChannelPattern = regexp.MustCompile(`^[CG][A-Z0-9]+$`)
)

func CheckProjectKey(project string) error {
	if claim.IsProjectKey(project) {
		return nil
	}
	return fmt.Errorf("%s is no Dispatch project key: it must match %s, a capital letter and then one to nine capital letters or digits", wordNamed("project", project), claim.ProjectKeyPattern)
}

func readProjects(value *yaml.Node, key string) (map[string]Project, []string, error) {
	if value.Tag == "!!null" || value.Kind != yaml.MappingNode {
		return nil, nil, fmt.Errorf("%s must be a mapping", key)
	}
	projects := make(map[string]Project, len(value.Content)/2)
	var warnings []string
	type channelEntry struct {
		field string
		index int
	}
	channelOwner := map[string]channelEntry{}
	for index := 0; index+1 < len(value.Content); index += 2 {
		keyNode, entryNode := value.Content[index], value.Content[index+1]
		name := keyNode.Value
		if keyNode.Kind != yaml.ScalarNode || !claim.IsProjectKey(name) {
			if keyNode.Kind != yaml.ScalarNode || !keyShape(name) {
				return nil, nil, fmt.Errorf("%s: a project's key must match %s", unknownKeyAt(keyNode, key), claim.ProjectKeyPattern)
			}
			return nil, nil, fmt.Errorf(`%s key %q must match %s`, key, name, claim.ProjectKeyPattern)
		}
		place := ""
		if tokenShaped(name) {
			place = fmt.Sprintf("[%d]", index/2)
		}
		if earlier, exists := projects[name]; exists {
			if place != "" {
				return nil, nil, fmt.Errorf("%s%s names the project %s%s names: a project's key is written once", key, place, key, earlier.place)
			}
			return nil, nil, fmt.Errorf("%s names %s twice", key, name)
		}
		field := memberField(key, name, place)
		project, raised, err := readProject(entryNode, field)
		if err != nil {
			return nil, nil, err
		}
		project.place = place
		warnings = append(warnings, raised...)
		for entry, channel := range project.SlackChannels {
			owner, taken := channelOwner[channel]
			switch {
			case taken && tokenShaped(channel):
				return nil, nil, fmt.Errorf("%s.slack_channels entry %d names the channel %s.slack_channels entry %d names: a channel's mentions reach one project's controller",
					field, entry+1, owner.field, owner.index+1)
			case taken:
				return nil, nil, fmt.Errorf("%s.slack_channels names %q, which %s.slack_channels already names: a channel's mentions reach one project's controller",
					field, channel, owner.field)
			}
			channelOwner[channel] = channelEntry{field: field, index: entry}
		}
		projects[name] = project
	}
	if len(projects) == 0 {
		return nil, nil, errors.New("projects must declare at least one project")
	}
	return projects, warnings, nil
}

func readProject(value *yaml.Node, key string) (Project, []string, error) {
	if value.Kind != yaml.MappingNode {
		return Project{}, nil, fmt.Errorf("%s must be a mapping", key)
	}
	fields, err := describedMembers(value, key, "projects.<KEY>")
	var unknown unknownKeyError
	if errors.As(err, &unknown) {
		if unknown.node.Value == "repo" {
			return Project{}, nil, fmt.Errorf(`Unknown key %q: the daemon takes each issue's repository from Dispatch, which resolves it from the issue, its ancestors or the project`, key+".repo")
		}
		if !keyShape(unknown.node.Value) {
			return Project{}, nil, unknown
		}
		return Project{}, nil, fmt.Errorf(`Unknown key %q`, key+"."+unknown.node.Value)
	}
	if err != nil {
		return Project{}, nil, err
	}
	var warnings []string
	if namesKey(value, "deploys") {
		warnings = []string{fmt.Sprintf("%s.deploys is set and ignored: the daemon no longer wakes a production check from a deploy run, so the workflows this key names configure nothing; remove it from the deployment's legion.yaml", key)}
	}
	var project Project
	if channels := fields["slack_channels"]; channels != nil {
		if project.SlackChannels, err = readSlackChannels(channels, key+".slack_channels"); err != nil {
			return Project{}, nil, err
		}
	}
	if repos := fields["commit_issue_trailer_repos"]; repos != nil {
		if project.CommitIssueTrailerRepos, err = readUniqueRepositories(repos, key+".commit_issue_trailer_repos"); err != nil {
			return Project{}, nil, err
		}
	}
	if workflows := fields["watched_workflows"]; workflows != nil {
		if project.WatchedWorkflows, err = readWatchedWorkflows(workflows, key+".watched_workflows"); err != nil {
			return Project{}, nil, err
		}
	}
	if memory := fields["memory"]; memory != nil {
		if project.Memory, err = readMemory(memory, key+".memory"); err != nil {
			return Project{}, nil, err
		}
	}
	if experiments := fields["experiments"]; experiments != nil {
		if project.Experiments, err = readExperiments(experiments, key+".experiments"); err != nil {
			return Project{}, nil, err
		}
		if err := checkExperimentMemory(project.Experiments, fields["memory"] != nil, key); err != nil {
			return Project{}, nil, err
		}
		if err := checkExperimentPlans(project.Experiments, key); err != nil {
			return Project{}, nil, err
		}
	}
	project.ProductionCheck = claim.RoleTester
	if check := fields["production_check"]; check != nil {
		word, err := stringOf(check, key+".production_check")
		if err != nil {
			return Project{}, nil, err
		}
		switch {
		case word == ProductionCheckOff:
			project.ProductionCheck = ""
		case word == string(claim.RoleTester):
			project.ProductionCheck = claim.RoleTester
		case !keyShape(word):
			return Project{}, nil, shapelessWord(lineOf(key+".production_check", check), ProductionCheckOff+" or "+string(claim.RoleTester))
		default:
			return Project{}, nil, fmt.Errorf("%s.production_check must be %s or %s (got %q)", key, ProductionCheckOff, claim.RoleTester, word)
		}
	}
	if review := fields["review_on_github"]; review != nil {
		word, err := stringOf(review, key+".review_on_github")
		if err != nil {
			return Project{}, nil, err
		}
		switch {
		case word == ReviewOnGitHubApprove:
		case word == ReviewOnGitHubComment:
			project.CommentReviews = true
		case !keyShape(word):
			return Project{}, nil, shapelessWord(lineOf(key+".review_on_github", review), ReviewOnGitHubApprove+" or "+ReviewOnGitHubComment)
		default:
			return Project{}, nil, fmt.Errorf("%s.review_on_github must be %s or %s (got %q)", key, ReviewOnGitHubApprove, ReviewOnGitHubComment, word)
		}
	}
	if steps := fields["default_steps"]; steps != nil {
		if project.DefaultSteps, err = readDefaultSteps(steps, key+".default_steps"); err != nil {
			return Project{}, nil, err
		}
	}
	if targets := fields["linked_merge_queue_branches"]; targets != nil {
		if project.LinkedMergeQueueBranches, err = readLinkedMergeQueueBranches(targets, key+".linked_merge_queue_branches"); err != nil {
			return Project{}, nil, err
		}
	}
	return project, warnings, nil
}

func readDefaultSteps(value *yaml.Node, key string) ([]plan.Step, error) {
	words, err := readStrings(value, key)
	if err != nil {
		return nil, err
	}
	if len(words) == 0 {
		return nil, fmt.Errorf("%s names no step", key)
	}
	steps := make([]plan.Step, 0, len(words))
	for index, word := range words {
		fields := strings.Fields(word)
		if len(fields) != 1 {
			return nil, roleEntryAt(key, index, defaultStepEntry)
		}
		for at, part := range plan.StepWords(fields[0]) {
			role, stepKey, keyed := strings.Cut(part, ":")
			if !roleWordShape(role) || keyed && !roleWordShape(stepKey) {
				return nil, roleEntryAt(key, index, defaultStepEntry)
			}
			steps = append(steps, plan.Step{Role: role, Key: stepKey, Together: at > 0})
		}
	}
	return steps, nil
}

const defaultStepEntry = "an entry is one step, a role or role:key, each"

func readSlackChannels(value *yaml.Node, key string) ([]string, error) {
	channels, err := readStrings(value, key)
	if err != nil || len(channels) == 0 {
		return nil, err
	}
	for index, channel := range channels {
		if !slackChannelPattern.MatchString(channel) {
			return nil, fmt.Errorf("%s is not a Slack channel id (C or G, then capital letters and digits, such as C0123ABCD)", entryNamed(key, index, channel))
		}
		if earlier := slices.Index(channels[:index], channel); earlier >= 0 {
			if tokenShaped(channel) {
				return nil, fmt.Errorf("%s entry %d names the channel entry %d names: a channel is named once", key, index+1, earlier+1)
			}
			return nil, fmt.Errorf("%s names %q twice", key, channel)
		}
	}
	return channels, nil
}

func readLinkedMergeQueueBranches(value *yaml.Node, key string) (map[string][]string, error) {
	targets, err := readStrings(value, key)
	if err != nil {
		return nil, err
	}
	branches := make(map[string][]string)
	for index, target := range targets {
		name, branch, found := strings.Cut(target, "@")
		if !found || branch == "" || strings.ContainsAny(branch, " \t\r\n~^:?*[\\") {
			return nil, fmt.Errorf("%s[%d] must name an exact branch as owner/repo@branch", key, index)
		}
		repo, err := parseRepository(fmt.Sprintf("%s[%d]", key, index), name)
		if err != nil {
			return nil, err
		}
		repoKey := strings.ToLower(repo.String())
		if slices.Contains(branches[repoKey], branch) {
			return nil, fmt.Errorf("%s names %s@%s twice", key, repo, branch)
		}
		branches[repoKey] = append(branches[repoKey], branch)
	}
	return branches, nil
}

func readUniqueRepositories(value *yaml.Node, key string) ([]ghrepo.Repository, error) {
	names, err := readStrings(value, key)
	if err != nil || len(names) == 0 {
		return nil, err
	}
	repos := make([]ghrepo.Repository, 0, len(names))
	for index, name := range names {
		repo, err := parseRepository(fmt.Sprintf("%s[%d]", key, index), name)
		if err != nil {
			return nil, err
		}
		earlier := slices.IndexFunc(repos, func(named ghrepo.Repository) bool {
			return strings.EqualFold(named.String(), repo.String())
		})
		switch {
		case earlier >= 0 && !repositoryNamed(repo.String()):
			return nil, fmt.Errorf("%s[%d] names the repository %s[%d] names: one repository is named once, compared without case", key, index, key, earlier)
		case earlier >= 0:
			return nil, fmt.Errorf("%s names %s twice", key, repo)
		}
		repos = append(repos, repo)
	}
	return repos, nil
}

func readGates(value *yaml.Node, key string) (*Gates, error) {
	if value.Tag == "!!null" || value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping", key)
	}
	if namesKey(value, "merge") {
		return nil, errors.New(gatesMergeMessage)
	}
	fields, err := describedMembers(value, key, "gates")
	if err != nil {
		return nil, err
	}
	gates := Gates{Design: DesignGateRootIssues.Steps()}
	if design := fields["design"]; design != nil {
		steps, err := readDesignSteps(design, key+".design")
		if err != nil {
			return nil, err
		}
		gates.Design = steps
	}
	return &gates, nil
}

func readDesignSteps(value *yaml.Node, key string) ([]record.DesignStep, error) {
	names := record.StepWords()
	refusal := fmt.Errorf("%s must be a list of %s, or 'root-issues' for the single step 'spec', or 'off' for no step", key, names)
	switch {
	case value.Tag == "!!null", value.Kind == yaml.ScalarNode && value.Tag == "!!str" && value.Value == "":
		return DesignGateRootIssues.Steps(), nil
	case value.Kind == yaml.ScalarNode && value.Tag == "!!str":
		word := DesignGate(value.Value)
		if !word.Valid() {
			return nil, refusal
		}
		return word.Steps(), nil
	case value.Kind != yaml.SequenceNode:
		return nil, refusal
	}
	steps := make([]record.DesignStep, 0, len(value.Content))
	for index, entry := range value.Content {
		if entry.Kind != yaml.ScalarNode || entry.Tag != "!!str" {
			return nil, fmt.Errorf("%s[%d] must be %s", key, index, names)
		}
		step := record.DesignStep(entry.Value)
		if !step.Valid() {
			if entry.Value == removedDecisionsStep {
				return nil, fmt.Errorf("%s[%d] names the 'decisions' step, which is gone: decisions are nodes of the spec, "+
					"so gate 'spec' to have a person approve them; %s[%d] must be %s", key, index, key, index, names)
			}
			return nil, fmt.Errorf("%s[%d] must be %s", key, index, names)
		}
		if slices.Contains(steps, step) {
			return nil, fmt.Errorf("%s names '%s' twice", key, step)
		}
		steps = append(steps, step)
	}
	return steps, nil
}

const removedDecisionsStep = "decisions"

func readGitHubApps(value *yaml.Node, key string) (*GitHubApps, error) {
	if value.Tag == "!!null" || value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping", key)
	}
	members, err := describedMembers(value, key, "github_apps")
	if err != nil {
		return nil, err
	}
	oneApp, err := readBool(members["one_app_for_both_roles"], key+".one_app_for_both_roles")
	if err != nil {
		return nil, err
	}
	switched := oneApp != nil && *oneApp
	if members["implement"] == nil {
		return nil, fmt.Errorf("%s.implement is required", key)
	}
	if members["review"] == nil && !switched {
		return nil, fmt.Errorf("%s.review is required", key)
	}
	implement, err := readGitHubApp(members["implement"], key+".implement")
	if err != nil {
		return nil, err
	}
	if members["review"] == nil {
		return &GitHubApps{Implement: implement, Review: implement, OneAppForBothRoles: true}, nil
	}
	review, err := readGitHubApp(members["review"], key+".review")
	if err != nil {
		return nil, err
	}
	if !switched {
		return &GitHubApps{Implement: implement, Review: review}, nil
	}
	if reviewID, implementID := strings.TrimSpace(review.AppID), strings.TrimSpace(implement.AppID); reviewID != implementID {
		return nil, fmt.Errorf("%s.one_app_for_both_roles is true, but %s.review names App %s and %s.implement App %s: the setting runs one App in both roles",
			key, key, reviewID, key, implementID)
	}
	if review.PrivateKey != implement.PrivateKey || review.PrivateKeyCommand != implement.PrivateKeyCommand ||
		review.PrivateKeySecret != implement.PrivateKeySecret || review.TokenCommand != implement.TokenCommand ||
		!maps.Equal(review.Installations, implement.Installations) {
		return nil, fmt.Errorf("%s.one_app_for_both_roles is true, but %s.review names a credential or installations %s.implement does not: the setting runs one App in both roles by the implement App's credential, so leave %s.review out",
			key, key, key, key)
	}
	if review.AppOperationsURL != implement.AppOperationsURL || review.AppOperationsTokenFile != implement.AppOperationsTokenFile {
		return nil, fmt.Errorf("%s.one_app_for_both_roles is true, but %s.review names different App operations settings than %s.implement: leave %s.review out",
			key, key, key, key)
	}
	return &GitHubApps{Implement: implement, Review: implement, OneAppForBothRoles: true}, nil
}

func readGitHubApp(value *yaml.Node, key string) (GitHubApp, error) {
	if value.Kind != yaml.MappingNode {
		return GitHubApp{}, fmt.Errorf("%s must be a mapping", key)
	}
	fields, err := describedMembers(value, key, "github_apps.<APP>")
	if err != nil {
		return GitHubApp{}, err
	}
	var app GitHubApp
	for _, field := range []struct {
		name   string
		target *string
	}{
		{"app_id", &app.AppID}, {"private_key", &app.PrivateKey},
		{"private_key_command", &app.PrivateKeyCommand}, {"private_key_secret", &app.PrivateKeySecret},
		{"token_command", &app.TokenCommand},
	} {
		if *field.target, err = stringOf(fields[field.name], key+"."+field.name); err != nil {
			return GitHubApp{}, err
		}
	}
	if strings.ContainsAny(app.PrivateKeySecret, " \t\n\r") {
		return GitHubApp{}, fmt.Errorf("%s.private_key_secret must be a single secretsd key name (no whitespace)", key)
	}
	if fields["installations"] != nil {
		if app.Installations, err = readInstallations(fields["installations"], key+".installations"); err != nil {
			return GitHubApp{}, err
		}
	}
	if strings.TrimSpace(app.AppID) == "" {
		return GitHubApp{}, fmt.Errorf("%s is missing required fields: app_id", key)
	}
	sources := 0
	for _, source := range []string{app.PrivateKey, app.PrivateKeyCommand, app.PrivateKeySecret, app.TokenCommand} {
		if source != "" {
			sources++
		}
	}
	if sources != 1 {
		return GitHubApp{}, fmt.Errorf("%s requires exactly one of %s", key, appSources)
	}
	if app.TokenCommand != "" && len(app.Installations) > 0 {
		return GitHubApp{}, fmt.Errorf("%s.installations cannot be set with token_command: the command's release names each installation", key)
	}
	if fields["app_operations_url"] != nil || fields["app_operations_token_file"] != nil {
		if app.TokenCommand == "" {
			return GitHubApp{}, fmt.Errorf("%s.app_operations_url requires token_command", key)
		}
		urlKey, tokenKey := key+".app_operations_url", key+".app_operations_token_file"
		base, err := requiredString(fields["app_operations_url"], urlKey, "")
		if err != nil {
			return GitHubApp{}, err
		}
		u, err := url.Parse(base)
		if err != nil || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" ||
			u.Fragment != "" || (u.EscapedPath() != "" && u.EscapedPath() != "/") {
			return GitHubApp{}, fmt.Errorf("%s must be an absolute URL with no path, query, fragment or user", urlKey)
		}
		if err := refuseNonASCIIHost(urlKey+" host", u); err != nil {
			return GitHubApp{}, err
		}
		if u.Scheme != "https" && !(u.Scheme == "http" && IsLoopbackHost(u.Hostname())) {
			return GitHubApp{}, fmt.Errorf("%s must use https unless the host is a loopback address", urlKey)
		}
		app.AppOperationsURL = strings.TrimSuffix(base, "/")
		if app.AppOperationsTokenFile, err = requiredString(fields["app_operations_token_file"], tokenKey, ""); err != nil {
			return GitHubApp{}, err
		}
		if !path.IsAbs(app.AppOperationsTokenFile) {
			return GitHubApp{}, fmt.Errorf("%s must be an absolute path", tokenKey)
		}
	}
	if app.Installations == nil {
		app.Installations = map[string]string{}
	}
	return app, nil
}

const appSources = "private_key, private_key_command, private_key_secret, or token_command"

func readInstallations(value *yaml.Node, key string) (map[string]string, error) {
	if value.Tag == "!!null" || value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping of strings", key)
	}
	installations := make(map[string]string, len(value.Content)/2)
	for index := 0; index+1 < len(value.Content); index += 2 {
		owner, value := value.Content[index].Value, value.Content[index+1]
		read, err := readString(value, key+"."+owner)
		if err != nil {
			return nil, fmt.Errorf("%s must be a mapping of strings", key)
		}
		if read == nil {
			return nil, fmt.Errorf("%s must be a mapping of strings", key)
		}
		installations[owner] = *read
	}
	return installations, nil
}

func readPositiveInteger(value *yaml.Node, key string, max int) (*int, error) {
	read, err := readInt(value, key)
	if err != nil || read == nil {
		return read, err
	}
	if *read <= 0 {
		return nil, fmt.Errorf("%s must be a positive integer", key)
	}
	if max > 0 && *read > max {
		return nil, fmt.Errorf("%s must be at most %d", key, max)
	}
	return read, nil
}

func ResolveGitHubApps(apps GitHubApps) (GitHubApps, error) {
	implement, err := resolveGitHubApp(apps.Implement, "github_apps.implement")
	if err != nil {
		return GitHubApps{}, err
	}
	review := implement
	if !apps.OneAppForBothRoles {
		if review, err = resolveGitHubApp(apps.Review, "github_apps.review"); err != nil {
			return GitHubApps{}, err
		}
	}
	apps.Implement, apps.Review = implement, review
	return apps, nil
}

func resolveGitHubApp(app GitHubApp, field string) (GitHubApp, error) {
	switch {
	case app.PrivateKey != "", app.TokenCommand != "":
		return app, nil
	case app.PrivateKeyCommand != "":
		key, err := runKeyCommand(context.Background(), app.PrivateKeyCommand, field+".private_key_command")
		if err != nil {
			return GitHubApp{}, err
		}
		app.PrivateKey = key
		return app, nil
	case app.PrivateKeySecret != "":
		key, err := resolvePrivateKeySecret(app.PrivateKeySecret, field+".private_key_secret")
		if err != nil {
			return GitHubApp{}, err
		}
		app.PrivateKey = key
		return app, nil
	default:
		return GitHubApp{}, fmt.Errorf("%s requires exactly one of %s", field, appSources)
	}
}

func runKeyCommand(ctx context.Context, command, field string) (string, error) {
	keyCommand := exec.CommandContext(ctx, "sh", "-c", command)
	keyCommand.Env = runtime.WithoutNATSSeeds(os.Environ())
	if ctx.Done() != nil {
		keyCommand.WaitDelay = keyCommandWaitDelay
	}
	words := keyCommandWords(command)
	var stderr strings.Builder
	live := &keyCommandLines{out: os.Stderr, field: field, words: words}
	keyCommand.Stderr = io.MultiWriter(live, &stderr)
	result, err := keyCommand.Output()
	live.flush()
	if err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("%s did not finish: %w", field, ctx.Err())
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			exit.Stderr = []byte(keyCommandStderr(stderr.String(), words))
		}
		return "", commandError(field, err)
	}
	key := strings.TrimSpace(string(result))
	if key == "" {
		return "", fmt.Errorf("%s produced empty output", field)
	}
	return key, nil
}

const keyCommandWaitDelay = 2 * time.Second

const keyCommandWordShown = "[a word of the command]"

const keyCommandRunShown = "[a token's run]"

func keyCommandWords(command string) []redact.Word {
	var words []redact.Word
	for _, field := range strings.Fields(command) {
		if word := strings.Trim(field, `'"`); len(word) >= redact.HeldRun {
			words = append(words, redact.Word{Text: word, Shown: keyCommandWordShown})
		}
	}
	return words
}

func keyCommandRunsScrubbed(text string) string {
	return redact.TokenRunsShown(text, keyCommandRunShown)
}

func keyCommandShown(text string, words []redact.Word) (shown string, ok bool) {
	if strings.Contains(text, "-----BEGIN") {
		return "", false
	}
	if shown, ok = redact.Withheld(redact.URLCredentials(text), words); !ok {
		return "", false
	}
	return keyCommandRunsScrubbed(shown), true
}

func keyCommandStderr(stderr string, words []redact.Word) string {
	text := strings.TrimSpace(stderr)
	if shown, ok := keyCommandShown(text, words); ok {
		return shown
	}
	return fmt.Sprintf("its stderr (%d bytes) holds part of the command or a private key, so it is not printed", len(text))
}

type keyCommandLines struct {
	out     io.Writer
	field   string
	words   []redact.Word
	partial []byte
	inPEM   bool
}

func (l *keyCommandLines) Write(p []byte) (int, error) {
	l.partial = append(l.partial, p...)
	for {
		end := bytes.IndexByte(l.partial, '\n')
		if end < 0 {
			return len(p), nil
		}
		l.line(string(l.partial[:end]))
		l.partial = l.partial[end+1:]
	}
}

func (l *keyCommandLines) flush() {
	if len(l.partial) > 0 {
		l.line(string(l.partial))
		l.partial = nil
	}
}

func (l *keyCommandLines) line(text string) {
	if strings.Contains(text, "-----BEGIN") {
		l.inPEM = true
	}
	shown, ok := keyCommandShown(text, l.words)
	if l.inPEM {
		ok = false
		l.inPEM = !strings.Contains(text, "-----END")
	}
	if ok {
		fmt.Fprintln(l.out, shown)
		return
	}
	fmt.Fprintf(l.out, "%s: a line of its stderr (%d bytes) holds part of the command or a private key, so it is not printed\n", l.field, len(text))
}

func resolvePrivateKeySecret(name, field string) (string, error) {
	statusText, err := runAppSecretsGet(name, "--no-request", field)
	if err != nil {
		return "", err
	}
	var status struct {
		Key  string `json:"key"`
		Tier string `json:"tier"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(statusText)), &status); err != nil || status.Key != name || status.Tier == "" {
		return "", fmt.Errorf(`%s: %s printed an unparsable status (expected {"key","tier"})`, field, shownCommand("--no-request"))
	}
	if status.Tier != "human" {
		return "", fmt.Errorf("%s: the App private key it names is readable by agent-tier callers; move it to a daemon-only store", field)
	}
	encoded, err := runAppSecretsGet(name, "--value", field)
	if err != nil {
		return "", err
	}
	key, err := DecodePrivateKey(encoded)
	if err != nil {
		return "", fmt.Errorf("%s: the secretsd key it names did not decode to a PEM private key (expected base64 of a -----BEGIN block)", field)
	}
	return key, nil
}

func DecodePrivateKey(encoded string) (string, error) {
	decoded, err := decodeBase64LikeNode(encoded)
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(string(decoded))
	if !strings.HasPrefix(key, "-----BEGIN") {
		return "", errors.New("does not decode to a PEM block (-----BEGIN …)")
	}
	return key, nil
}

func decodeBase64LikeNode(encoded string) ([]byte, error) {
	var raw strings.Builder
	for _, character := range encoded {
		switch {
		case character >= 'A' && character <= 'Z', character >= 'a' && character <= 'z', character >= '0' && character <= '9', character == '+', character == '/':
			raw.WriteRune(character)
		case character == '-':
			raw.WriteByte('+')
		case character == '_':
			raw.WriteByte('/')
		case character == '=', character == ' ', character == '\t', character == '\n', character == '\r':
		default:
			return nil, fmt.Errorf("not base64")
		}
	}
	value := raw.String()
	if len(value)%4 == 1 {
		value = value[:len(value)-1]
	}
	value += strings.Repeat("=", (4-len(value)%4)%4)
	return base64.StdEncoding.DecodeString(value)
}

func runAppSecretsGet(name, flag, field string) (string, error) {
	args := []string{"get", name, flag}
	environment := daemonEnvironment()
	binary, ok := lookpath.On(pathValue(environment), "secrets")
	if !ok {
		return "", fmt.Errorf("%s: the secrets command is not on PATH, so the secretsd key it names cannot be read", field)
	}
	command := exec.Command(binary, args...)
	command.Env = environment
	command.Stdin = os.Stdin
	output, err := command.Output()
	if err != nil {
		end := procgroup.Ended(err)
		if !end.Ran() {
			return "", fmt.Errorf("%s: could not run %s: %w", field, shownCommand(flag), err)
		}
		var exit *exec.ExitError
		stderr := ""
		if errors.As(err, &exit) {
			stderr = string(exit.Stderr)
		}
		return "", fmt.Errorf("%s: %s failed (%s)%s", field, shownCommand(flag), end, stderrShown(stderr, name))
	}
	return string(output), nil
}

func daemonEnvironment() []string {
	environment := runtime.WithoutNATSSeeds(os.Environ())
	filtered := make([]string, 0, len(environment))
	for _, entry := range environment {
		if !strings.HasPrefix(entry, "SECRETSD_SESSION_TOKEN_FILE=") {
			filtered = append(filtered, entry)
		}
	}
	return filtered
}

func commandError(field string, err error) error {
	var ended *exec.ExitError
	if !errors.As(err, &ended) {
		return fmt.Errorf("%s could not run: %w", field, err)
	}
	end := procgroup.Ended(err)
	if stderr := strings.TrimSpace(string(ended.Stderr)); stderr != "" {
		return fmt.Errorf("%s failed (%s): %s", field, end, stderr)
	}
	return fmt.Errorf("%s failed (%s)", field, end)
}

func resolveDispatchTokenBroker(file fileConfig, configDir string, cfg *Config) error {
	broker := file.DispatchTokenBroker != nil && *file.DispatchTokenBroker
	kubernetes := file.Kubernetes != nil
	switch {
	case file.DispatchTokenTransitionFile != nil && !kubernetes:
		return errors.New("dispatch_token_transition_file is not used when runtime is tmux: it holds the shared Dispatch token a pod built before dispatch_token_broker gets, and a tmux daemon starts no pod; remove dispatch_token_transition_file")
	case file.DispatchTokenTransitionFile != nil && !broker:
		return errors.New("dispatch_token_transition_file is set but dispatch_token_broker is not true: the file holds the shared Dispatch token a pod built before dispatch_token_broker gets, so the daemon reads it only under that setting")
	case !broker:
		return nil
	case file.DispatchURL == nil:
		return errors.New("dispatch_token_broker is set but dispatch_url is not")
	case kubernetes && file.DispatchTokenFile != nil:
		return errors.New("dispatch_token_file and dispatch_token_broker are both set: under runtime kubernetes the daemon's Dispatch credential is its own pod identity traded at the secrets broker, and each role trades its pod's identity for its own, so nothing reads the file; remove dispatch_token_file")
	case kubernetes && (file.Kubernetes.AgentSecrets == nil || file.Kubernetes.AgentSecrets.ExchangeAudience == ""):
		return errors.New("dispatch_token_broker needs runtime.kubernetes.agent_secrets.exchange_audience: under the setting a launch carries no Dispatch token, and each role trades its pod's exchange identity for its own, which no pod carries while exchange_audience is unset")
	case !kubernetes && file.DispatchTokenFile == nil:
		return errors.New("dispatch_token_broker needs dispatch_token_file when runtime is tmux: the file holds the bearer each Claude Code pane presents to Dispatch, where each Oh My Pi pane trades a session of its own at the secrets broker; the daemon's own calls present its traded token")
	}
	cfg.DispatchTokenBroker = true
	if file.DispatchTokenTransitionFile != nil {
		cfg.DispatchTokenTransitionFile = underConfig(*file.DispatchTokenTransitionFile, configDir)
	}
	return nil
}

func resolveStage3(file fileConfig, configDir string, cfg *Config) error {
	if file.DispatchURL != nil {
		url, err := dispatchBase(*file.DispatchURL, "dispatch_url")
		if err != nil {
			return err
		}
		cfg.DispatchURL = url
	}
	if file.DispatchTokenFile != nil {
		cfg.DispatchTokenFile = underConfig(*file.DispatchTokenFile, configDir)
	}
	workflowConfigured := file.DispatchURL != nil || file.DispatchTokenFile != nil || file.Projects != nil || file.GitHubApps != nil
	if workflowConfigured && file.Projects == nil {
		return errors.New("projects must declare at least one project")
	}
	if file.Projects != nil {
		cfg.Projects = file.Projects
	}
	cfg.Warnings = file.Warnings
	if file.Gates != nil {
		cfg.Gates = *file.Gates
	}
	if workflowConfigured && file.GitHubApps == nil {
		return errors.New("github_apps is required")
	}
	if file.GitHubApps != nil {
		cfg.GitHubApps = *file.GitHubApps
	}
	if file.DispatchURL != nil {
		switch _, ok := cfg.Projects[cfg.Project]; {
		case cfg.DispatchTokenFile == "" && !cfg.DispatchTokenBroker:
			return errors.New(missingDispatchTokenFile)
		case len(cfg.NatsURLs) == 0:
			return errors.New("nats_urls is required when dispatch_url is configured: the workflow's intake reads Envoy's notification stream")
		case !ok:
			if tokenShaped(cfg.Project) {
				return errors.New("projects must configure the project the key project names, the daemon's own")
			}
			return fmt.Errorf("projects must configure %s, the daemon's own project", cfg.Project)
		}
	}
	if file.Linger != nil {
		cfg.Linger = *file.Linger
	}
	if file.ProductionCheckBound != nil {
		cfg.ProductionCheckBound = *file.ProductionCheckBound
	}
	if file.PodUpdateGrace != nil {
		cfg.PodUpdateGrace = *file.PodUpdateGrace
	}
	if file.StalledTreeNotice != nil {
		cfg.StalledTreeNotice = *file.StalledTreeNotice
	}
	if file.GoalCheckInterval != nil {
		cfg.GoalCheckInterval = *file.GoalCheckInterval
	}
	if file.WorkerSilence != nil {
		cfg.WorkerSilence = *file.WorkerSilence
	}
	if file.WorkerBackground != nil {
		cfg.WorkerBackground = *file.WorkerBackground
	}
	if file.PodUpdateMaxOpenRounds != nil {
		cfg.PodUpdateMaxOpenRounds = file.PodUpdateMaxOpenRounds
	}
	if file.PodUpdateRoundsPerMinute != nil {
		cfg.PodUpdateRoundsPerMinute = file.PodUpdateRoundsPerMinute
	}
	return nil
}
