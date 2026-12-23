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

// DesignGate is the word `gates.design` took before it took a list of steps, and which it still
// accepts in place of one: `root-issues` for the single step spec, `off` for no step at all.
//
// The steps a word names are the ones every root must register, which is not every step a root
// can be held on. Under `root-issues` a root's architect may also register its Verification
// document as the step criteria, and from then on that root's tree is held on it as on the spec
// (record.TreeSteps); a root that registers none is held on the spec alone. Under `off` no step
// holds a tree: a registration records spec whatever step it names, and a criteria row kept
// from a deployment that gated spec holds nothing.
type DesignGate string

const (
	DesignGateRootIssues DesignGate = "root-issues"
	DesignGateOff        DesignGate = "off"
)

// Valid says whether gate is one of the two words. readDesignSteps is its only reader: the words
// are an input spelling of a step list, and nothing downstream asks the daemon for a word —
// `legion controller start` reads the deployment's steps (designGateSteps).
func (gate DesignGate) Valid() bool {
	return gate == DesignGateRootIssues || gate == DesignGateOff
}

// Steps is the design-gate steps the word resolves to: no step under `off`, and the single step
// spec under `root-issues` and under an unset word, which is what the gate held before a
// deployment could name a list.
func (gate DesignGate) Steps() []record.DesignStep {
	if gate == DesignGateOff {
		return []record.DesignStep{}
	}
	return []record.DesignStep{record.DesignStepSpec}
}

// Gates contains the workflow gates the daemon enforces.
type Gates struct {
	// Design is the design-gate steps the deployment gates, in the order `gates.design` names
	// them, which is the order a root's architect takes them in. A nil list is the unset field
	// and resolves to the single step spec, as the gate held before a deployment could name a
	// list; a non-nil empty list is `off` and gates no step.
	Design []record.DesignStep
}

// Steps is the design-gate steps the deployment gates, in the order it named them: the steps
// every root must register before its tree works. The daemon keeps one gate record for each step
// a root registers, and every reader of the gate asks this list through record.TreeSteps, so a
// list that names spec and not criteria also holds a tree on criteria once its root's architect
// registers the Verification document as that step: a tree can be gated on one step more than
// this list names, never fewer. A nil list is the unset field, which gates the single step spec
// as the gate did before a deployment could name a list, so a Config built without its Gates
// field gates rather than waves through; a non-nil empty list is `off` and gates no step, and no
// step joins it.
func (g Gates) Steps() []record.DesignStep {
	if g.Design == nil {
		return DesignGateRootIssues.Steps()
	}
	return g.Design
}

// Project is a Dispatch project prefix's configuration: the Slack channels whose @-mentions reach
// its controller, the workflows whose runs on a default branch reach it, and whether a merge that
// closes one of its issues opens a production check at all. It names no repository to work in: the
// daemon takes each issue's repository from Dispatch, which resolves it from the issue, its
// ancestors or the project, and never from this file.
type Project struct {
	// SlackChannels are `slack_channels`, the Slack channel ids whose app mentions the project's
	// controller subscribes to, in the file's order; nil when the file names none.
	SlackChannels []string
	// CommitIssueTrailerRepos are `commit_issue_trailer_repos`, the repositories whose commits a
	// pane stamps with the issue key, in the file's order, and nil when the file names none. A
	// pane stamps the commit when its launch's repository is one of these names. The load checks
	// each name's shape and refuses two names of one repository; nothing compares them with
	// anything at boot, since a project works in each repository both role Apps reach.
	CommitIssueTrailerRepos []ghrepo.Repository
	// WatchedWorkflows are `watched_workflows`, the workflows whose completed runs on their
	// repository's default branch reach the project's controller, each with the trigger events
	// whose runs count, entries and events in the file's order; nil when the file names none. The
	// load checks each entry's shape and events and refuses one workflow named twice; nothing
	// compares an entry with GitHub, so the owner and the repository are as the file spells them.
	WatchedWorkflows []WatchedWorkflow
	// Memory is `memory`, the project's per-tree memory setting; its zero value is off, which a
	// file that names no block leaves.
	Memory Memory
	// Experiments are `experiments`, the experiments the project declares, in the order its file
	// declares them; nil when the file names none. The order is the file's and is kept as a slice
	// rather than a mapping because a later reader loads a drawn unit's files in the order the
	// project declares the experiments, and a mapping's iteration order is no contract. The
	// `memory` block is an experiment too and is not in this list: ExperimentsDeclared maps the
	// block in and answers the one list every reader below the loader asks.
	Experiments []Experiment
	// ProductionCheck is `production_check`, the role that works the production check a merge
	// closing one of the project's issues opens: the tester, which a project that names no key
	// gets, or the empty role, which is the file's `off` and opens no check at all. The key
	// decides the checks opened after a load, never one already open: a check running under the
	// role the file named when it opened keeps that role, and moving the key to off ends no
	// check that is already open.
	ProductionCheck claim.Role
	// CommentReviews is `review_on_github: comment`: the project's reviewer submits a COMMENT on
	// GitHub, which decides nothing, and its completion's verdict decides its round. False, which
	// a file that names no key or names `approve` gives, is the reviewer's APPROVE or
	// REQUEST_CHANGES deciding its round. The daemon composes the reviewer's and the merger's
	// texts for it, and the workflow lets no review of the review App decide a round under it.
	CommentReviews bool
	// DefaultSteps is `default_steps` as the file names it, nil when it names none. Every reader
	// asks RunsByDefault, which resolves the unset field.
	DefaultSteps []plan.Step
	// place is the project's place among `projects` in the file's order, `[n]`, where its key holds
	// a token's run in any case (tokenShaped), since the project key's grammar takes
	// capitals and a key such as DEADBEEF fits it; "" where a refusal names the project by its key.
	// readProjects sets it, and every refusal names the project through projectField.
	place string
}

// projectField is the path a refusal names the project of key by (memberField): `projects.<KEY>`,
// or `projects[n]` for a project readProjects read whose key holds a token's run in any case.
func projectField(key string, project Project) string {
	return memberField("projects", key, project.place)
}

// RunsByDefault is the project's default steps: the steps a task whose plan block names neither
// steps nor a sub-owner runs, and the steps of the one task `default` of an issue whose owner
// gives no plan or whose experiment's group takes none. They are `default_steps`, or today's line
// up to the owner's acceptance for a project that names none (plan.DefaultSteps, the one
// definition of the default steps): the planner, implementer, tester, reviewer and owner's
// acceptance, one step after another, after which a new run merges, with the retro beside the
// merge and no retro phase. A Project the loader never read runs them too, so a configuration
// built without the field runs the default steps rather than no step. The answer is the caller's
// own.
func (p Project) RunsByDefault() []plan.Step {
	if p.DefaultSteps != nil {
		return slices.Clone(p.DefaultSteps)
	}
	return plan.DefaultSteps()
}

// ProductionCheckOff is the one word of `production_check` that takes the check away, which the
// loader reads as the empty role (readProject).
const ProductionCheckOff = "off"

// ProductionCheckWord is the setting as a record or a reader of it sees it: the role that works
// the project's production checks, and ProductionCheckOff for the project that opens none, never
// the empty string the role takes for off, as Memory.Word gives back a word for the absent mode.
func (p Project) ProductionCheckWord() string {
	if p.ProductionCheck == "" {
		return ProductionCheckOff
	}
	return string(p.ProductionCheck)
}

// The words of `review_on_github` (Project.CommentReviews).
const (
	ReviewOnGitHubApprove = "approve"
	ReviewOnGitHubComment = "comment"
)

// reviewCommentWaits is why the loader refuses `review_on_github: comment` (readProject).
const reviewCommentWaits = "the reviewer cannot yet send its verdict at its completion (INFRA-4192, task t-w-verdict), and at comment no review of the review App decides a round, so every round would stay undecided; write approve or remove the key"

// GitHubApp is one App's configuration. Load resolves a configured private-key source into
// PrivateKey; LoadForValidation preserves command and secret sources without executing them.
// TokenCommand is the fourth source, for a deployment whose App keys only a secrets broker holds:
// the daemon holds no key and runs the command for every lease it needs (appauth's token mode), so
// neither loader runs it.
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

// GitHubApps holds the App identities Legion's roles work as: the implement App acts for the
// implementer, the merger, each role of the deployment whose github_app is implement and each role
// of an issue's plan of the type implementation, the review App for every other role. With two
// Apps, Legion's reviewer never reviews as the account that wrote the change.
type GitHubApps struct {
	Implement GitHubApp
	Review    GitHubApp
	// OneAppForBothRoles is `github_apps.one_app_for_both_roles`, a project's switch to one App:
	// Review is Implement, whole. The loader takes it only where the file leaves review out or
	// names the implement App's id, credential, installations and App operations settings there.
	// With a key each role's token holds its own permission set; an App on token_command gives
	// every role what its command's profile releases, which the daemon does not narrow. The boot
	// reads the App's login and installations once for both roles (daemon's appLoginsAtBoot and
	// proveAppKeys). False, the default, changes nothing.
	OneAppForBothRoles bool
}

// missingDispatchTokenFile is the one refusal of a Dispatch URL without its bearer, in the daemon's
// loader and the controller's.
const missingDispatchTokenFile = "dispatch_token_file is required when dispatch_url is configured"

var (
	// slackChannelPattern is a Slack channel id: C for a public channel, G for a private one, then
	// capital letters and digits. It is one NATS subject token of the mention topic the controller
	// subscribes to (notifications.slack.<team>.<channel>.mention), so nothing else is taken.
	slackChannelPattern = regexp.MustCompile(`^[CG][A-Z0-9]+$`)
)

// CheckProjectKey refuses a `project` that is no Dispatch project key in the one shape the
// contract takes for one (claim.IsProjectKey, claim.ProjectKeyPattern), naming the key, and the
// value only where it has a key's shape (wordNamed), as readProjects names a key of `projects`.
// The daemon's project is the key its state events, its Dispatch writes and its role topics are
// named by, so a key the contract refuses would let the daemon migrate its store and mint its App
// tokens and then fail at its first state event; the loader refuses it first (resolve), and so
// does the boot's own first read of a configuration it was handed (internal/daemon's readBoot).
func CheckProjectKey(project string) error {
	if claim.IsProjectKey(project) {
		return nil
	}
	return fmt.Errorf("%s is no Dispatch project key: it must match %s, a capital letter and then one to nine capital letters or digits", wordNamed("project", project), claim.ProjectKeyPattern)
}

// readProjects is `projects`, and the warnings its projects raise (Config.Warnings), in file
// order: a key a project still sets that the daemon no longer reads is warned about, never
// refused. A project whose key holds a token's run in any case (tokenShaped) is named by
// its place among the projects (`projects[1]`, Project.place) in every refusal and warning of it,
// and so is a channel two projects name that holds one, by the two entries' places.
func readProjects(value *yaml.Node, key string) (map[string]Project, []string, error) {
	if value.Tag == "!!null" || value.Kind != yaml.MappingNode {
		return nil, nil, fmt.Errorf("%s must be a mapping", key)
	}
	projects := make(map[string]Project, len(value.Content)/2)
	var warnings []string
	// channelOwner is the entry of the project whose slack_channels named a channel first, in
	// file order: that project's path and the channel's index in its list.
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

// readProject is one `projects.<KEY>` entry and the warnings it raises. `deploys` is among its
// known keys and nothing is read from it: INFRA's own deployment file still sets the key, and a
// reader that refused it would make this release that deployment's outage, on a schedule this
// repository does not control
// (docs/solutions/envoy/a-setting-another-repositorys-deployment-sets-is-removed-in-two-releases-pr2674.md).
// A project that names it is warned about instead.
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
		// The shipped loader's own words (validateProjectEntry, config.ts).
		return Project{}, nil, fmt.Errorf(`Unknown key %q`, key+"."+unknown.node.Value)
	}
	if err != nil {
		return Project{}, nil, err
	}
	// `deploys:` with nothing under it is a key the deployment still writes, so it warns too.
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
		if project.CommitIssueTrailerRepos, err = readCommitIssueTrailerRepos(repos, key+".commit_issue_trailer_repos"); err != nil {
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
		// The block and `experiments.memory` are one experiment spelled two ways, and only here
		// are both spellings in view: the memory member is read by the mapping's own key rather
		// than by the block's value, so an empty block counts as written (checkExperimentMemory).
		// The rules of `plan` come after it, so `plan` on `experiments.memory` gets that check's
		// one refusal rather than the plan rules' advice to write `unit: issue`.
		if err := checkExperimentMemory(project.Experiments, fields["memory"] != nil, key); err != nil {
			return Project{}, nil, err
		}
		if err := checkExperimentPlans(project.Experiments, key); err != nil {
			return Project{}, nil, err
		}
	}
	// production_check is read by the key's presence rather than by its value: a project that
	// names no key gets the tester, and the one word that takes the check away, `off`, is the
	// empty role. A bare `off` reaches the reader as the string, as `memory.mode`'s does. Any other
	// word is refused naming it only when it has a key's shape (keyShape); one of no key's shape,
	// which can be a token pasted where the word goes, is refused by its line alone (shapelessWord).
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
			return Project{}, nil, fmt.Errorf("%s.review_on_github: comment is refused by this release: %s", key, reviewCommentWaits)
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
	return project, warnings, nil
}

// readDefaultSteps is a project's `default_steps`: a list of steps, each entry one step in the
// plan's grammar (plan.ParseSteps), a role or role:key, or two or more such steps joined by `+`
// (plan.StepWords), which run together (plan.Step.Together). An entry is split at white space as
// plan.ParseSteps splits a plan's steps (strings.Fields), so white space around a step is no part
// of it (`"implementer "` is the step implementer), and a `+` with white space beside it is no
// join. A list that is no list of non-empty strings, or that names no step, is refused naming the
// key (readStrings, then the empty list); an entry of white space alone, one of more than one
// word, or one with a role or key that is no word of the role grammar (roleWordShape), a `+` that
// joins no two steps among them, is refused by its place alone (roleEntryAt): a token pasted where
// a step goes is no word of the grammar, and plan.ParseSteps' own refusal quotes the word, so the
// entry is never handed to it.
// A step whose role and key fit the grammar fits the plan's word for each (plan's nameWord), so
// the entry is the steps it names. It judges nothing else of the steps: the roles and types they
// may name are the deployment's (`roles`, `role_types`), read in any order beside this key, so
// checkDeploymentRoleKeys judges them, and their joins, once the whole file is read.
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

// defaultStepEntry is what an entry of `default_steps` is in this release, as the refusal of one
// outside the role grammar says it (roleEntryAt): one step. The reader takes steps joined by `+`
// only so that checkDefaultSteps refuses each join in the plan's own words (plan.Supported), so
// this refusal names no join while that check refuses every one.
const defaultStepEntry = "an entry is one step, a role or role:key, each"

// readSlackChannels is a project's `slack_channels`: Slack channel ids, each named once. An empty
// list is no channel, as an absent key is. An entry that is no channel id is named as written only
// where it has a key's shape, and by its number otherwise (entryNamed).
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

// readCommitIssueTrailerRepos is a project's `commit_issue_trailer_repos`: a list of strings, each
// exactly a repository Parse takes (parseRepository), whose commits a pane stamps with the issue
// key. One repository is named once, compared as GitHub compares names, without case: a second
// entry stamps the same commits the first does, so it is the file saying one thing twice rather
// than a second rule; its refusal names the repository only where a refusal may name it
// (repositoryNamed), and the two entries' places otherwise. An empty list is no repository, as an
// absent key is.
func readCommitIssueTrailerRepos(value *yaml.Node, key string) ([]ghrepo.Repository, error) {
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
	// A present merge is refused whatever its value, null included, as the shipped loader
	// refuses it (parseGates, config.ts).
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

// readDesignSteps is `gates.design`: the steps the deployment gates, in the order it names them.
// A list of step names is that list, and the empty list gates no step. The two words the key
// took before it took a list are read as the lists they mean: `root-issues` is the single step
// spec, `off` no step. An absent key is the single step spec, which readGates applies, and so
// are the two spellings of a key that names nothing, `design:` with nothing after it and
// `design: ""`, which the loader read as the unset key before the key took a list.
//
// A step named twice is refused rather than collapsed, as a repeated merge rule is
// (readPathPatterns): one gate record is kept for each step, so the second name is either a
// mistake or an order the daemon cannot keep.
//
// The `decisions` step is refused by name (removedDecisionsStep), since a file written for a
// release that gated it means a step that is gone rather than a word nobody ever meant: the
// refusal says where a person's decisions are now and which step to gate for them. It is refused
// because it is not one of record.DesignSteps, the list every step is checked against, and the
// name only chooses the words.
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

// removedDecisionsStep is the `gates.design` step an earlier release gated on the root issue's
// decisions document, which is gone: a person's decisions are nodes of the spec, and the spec
// step's approval covers them (readDesignSteps).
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
	// The setting says one App runs both roles, so a review block that names another App, or the
	// one App by another credential or other installations, is a file that says two things: the
	// daemon would read and mint the one App by two credentials whose reach can differ. The loader
	// refuses it, so `legion config check` refuses it too.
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

// appSources names the four sources of an App's credential, of which an App configures exactly one.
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

// ResolveGitHubApps obtains App private keys only after Config has accepted every local setting.
// private_key_command runs with the daemon environment; private_key_secret deliberately drops only
// SECRETSD_SESSION_TOKEN_FILE so a key grant remains attached to the daemon's launcher terminal.
// An App on token_command has no key to resolve: the token manager runs its command per lease.
// Under one_app_for_both_roles the review role is the implement App (readGitHubApps), so its key
// is resolved once, and a command that waits on a person's grant runs once.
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

// runKeyCommand runs command, a key command the operator wrote (`private_key_command`,
// `api_key_command`), under sh with the daemon's environment less its NATS seeds, and answers what
// it printed, trimmed; field names the key in every refusal, which never carries what it
// printed. Its stderr also goes to the daemon's own stderr a line at a
// time as it is written, so an operator sees what `agent-secrets` prints while it waits for a
// person's grant (that a request waits, and whose grant it waits for; of the request's id, a UUID,
// the 8-digit and 12-digit groups print as keyCommandRunShown and the three 4-digit groups as
// written). Both print it by keyCommandShown: a URL's authority that holds an `@` stands as the URL
// rule's mark and its query is taken out, a word of the command in either going with it; elsewhere
// a word of the command that can be a secret's name, or the secret pasted in its place, stands as
// keyCommandWordShown; a line, or the whole stderr in the refusal, that still holds part of one, or
// a PEM block's first line, is not printed, its length printed instead; and every token's run left
// in what is printed, wherever it stands and in any case, stands as keyCommandRunShown. ctx's end
// kills the command, and once it has ended the call waits at most keyCommandWaitDelay for a child
// the shell started to let go of its output.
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

// keyCommandWaitDelay is how long a key command whose context ended may hold its output open: sh
// killed, a child it started (`sleep`, a token helper) keeps the pipe until it exits.
const keyCommandWaitDelay = 2 * time.Second

// keyCommandWordShown stands for a word of a key command, `private_key_command` or
// `api_key_command` (runKeyCommand), in what its stderr prints.
const keyCommandWordShown = "[a word of the command]"

// keyCommandRunShown stands for a token's run in what private_key_command's stderr prints.
const keyCommandRunShown = "[a token's run]"

// keyCommandWords are the words of command of redact.HeldRun characters or more, the first
// included, with any quote around them taken off, each shown as keyCommandWordShown: where an
// operator names the secret the command reads (a secretsd key, a variable), where the key itself
// lands when it is pasted into the command in its name's place, and the whole command when the key
// is pasted in the command's place (`sh: 1: <key>: not found`). Such a word is replaced whether or
// not it holds a token's run, and a text that holds part of one in another form (folded, wrapped,
// cut short) is not printed at all (redact.Withheld). A shorter word is no word of these: one that
// holds a token's run holds a run of 8 hex digits, which keyCommandRunsScrubbed replaces wherever
// it stands.
func keyCommandWords(command string) []redact.Word {
	var words []redact.Word
	for _, field := range strings.Fields(command) {
		if word := strings.Trim(field, `'"`); len(word) >= redact.HeldRun {
			words = append(words, redact.Word{Text: word, Shown: keyCommandWordShown})
		}
	}
	return words
}

// keyCommandRunsScrubbed is text with every token's run tokenShaped finds replaced by
// keyCommandRunShown, wherever it stands and in any case (redact.TokenRunsShown): a run of 8 or
// more hex digits, and a run of 10 or more letters and digits that holds a digit or is 16 long. The
// text is read whole, never split into words first, so a run inside a longer word (`app/<run>`,
// `--name=<run>`) is found as one written alone is; a run the program printed of its own, the
// key's value or a part of it among them, is found as one the command wrote is.
func keyCommandRunsScrubbed(text string) string {
	return redact.TokenRunsShown(text, keyCommandRunShown)
}

// keyCommandShown is text, the stderr of a key command (`private_key_command`'s or
// `api_key_command`'s) or a line of it, as the daemon prints it: the URL rule first
// (redact.URLCredentials), then redact.Withheld's rule over words, the rule stderrShown prints a
// `secrets` command's stderr by, then every token's run left scrubbed (keyCommandRunsScrubbed); and
// ok false, nothing of it to be printed, when what Withheld leaves still holds a run of a word or the
// text holds a PEM block's first line, which is the private key itself. The URL rule reads the text
// first because the two later rules write words that hold a space (`[a word of the command]`, `[a
// token's run]`), and a space ends a URL for that rule: a password after such a word in a URL's
// userinfo would no longer read as one, in this text or in the URL rule the refusal is printed
// through again. So a word of the command in a URL's authority that holds an `@`, or in its query,
// goes with the mark or with the query before Withheld reads it; a word that is itself such a URL is
// then no longer whole, and what is left of it withholds the text where it holds redact.HeldRun
// characters of the word in a row, and prints where it holds fewer. A word in a URL's path or
// fragment, and every other word, is replaced whole by Withheld where it stands whole, which
// Withheld reads before the scrub can cut a run out of a copy of it.
func keyCommandShown(text string, words []redact.Word) (shown string, ok bool) {
	if strings.Contains(text, "-----BEGIN") {
		return "", false
	}
	if shown, ok = redact.Withheld(redact.URLCredentials(text), words); !ok {
		return "", false
	}
	return keyCommandRunsScrubbed(shown), true
}

// keyCommandStderr is the whole stderr of a key command (`private_key_command`'s or
// `api_key_command`'s) as its refusal quotes it (keyCommandShown), or the words that say it is
// withheld.
func keyCommandStderr(stderr string, words []redact.Word) string {
	text := strings.TrimSpace(stderr)
	if shown, ok := keyCommandShown(text, words); ok {
		return shown
	}
	return fmt.Sprintf("its stderr (%d bytes) holds part of the command or a private key, so it is not printed", len(text))
}

// keyCommandLines writes the stderr of a key command (`private_key_command`'s or
// `api_key_command`'s) to out a line at a time, each line as keyCommandShown prints it, or the
// words that say it is withheld; every line of a PEM block, its first line to its last
// (`-----END`), is withheld, since only its first line says it is one. flush writes what is left of
// a line the command did not end.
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

// resolvePrivateKeySecret is an App's private key read from the secretsd key name names. No refusal
// names the key: it stands as keyNameShown, as provider_keys' do, since a key made only of letters,
// digits and underscores passes as a name, so the name can be the key itself pasted where its name
// goes. field names the setting.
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

// DecodePrivateKey is a stored App key's PEM text: the base64 of it decoded as Node's Buffer.from
// decodes it (decodeBase64LikeNode), refused unless it is a PEM block, and trimmed.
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

// decodeBase64LikeNode mirrors Buffer.from(value, "base64"): whitespace is insignificant,
// padding is optional, URL-safe characters are accepted, and a final dangling sextet is ignored.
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

// runAppSecretsGet runs `secrets get <name> <flag>`, returning its stdout. A failure names field
// and the command with keyNameShown in place of name, and the child's stderr as stderrShown
// prints it.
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

// commandError is a configured command's failure: how it ended (its exit, or the signal that ended
// it, procgroup.Ended) and the stderr its run kept, or that it could not run at all.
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

// resolveDispatchTokenBroker settles `dispatch_token_broker` and `dispatch_token_transition_file`,
// refusing each misuse with a message that names the key. resolve runs it before the runtime's own
// required keys (checkKubernetesKeys), so a file that sets the broker without dispatch_url is told
// about the broker and not only about the URL. Under the setting the daemon's own Dispatch
// credential is its machine identity traded at the secrets broker for a token of the session
// legion-daemon:<project>, on every runtime. Under `runtime: kubernetes` each role of a pod trades
// its pod's exchange identity for its own, so the setting needs the exchange audience, and
// dispatch_token_file is refused beside it, since nothing would read it. Under `runtime: tmux`
// each Oh My Pi pane trades a Dispatch session of its own, which the daemon registers at the
// secrets broker before the pane opens, and the setting still needs dispatch_token_file: the
// bearer each Claude Code pane presents, which the daemon's own calls never present, and which
// the tmux runtime requires beside dispatch_url (tmux.New). The transition file holds the shared
// token a pod built before the setting gets, so only kubernetes takes it, and only beside the
// setting. A `dispatch_token_broker: false` is the setting off, which every runtime runs.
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
	if file.DispatchRuntimeTokenFile != nil {
		cfg.DispatchRuntimeTokenFile = underConfig(*file.DispatchRuntimeTokenFile, configDir)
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
	// A workflow boot needs its Dispatch credential, its intake, and its own project; each is
	// refused here, so `legion config check` never passes a file `legion start` refuses.
	// The credential is the bearer dispatch_token_file names, or, under dispatch_token_broker, the
	// daemon's own pod identity (resolveDispatchTokenBroker).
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
	if file.WorkerSilence != nil {
		cfg.WorkerSilence = *file.WorkerSilence
	}
	if file.WorkerBackground != nil {
		cfg.WorkerBackground = *file.WorkerBackground
	}
	// Each round cap is carried across as the pointer it is: nil through, so a file that names
	// neither key leaves the sweep with no limit rather than with a number nobody chose.
	if file.PodUpdateMaxOpenRounds != nil {
		cfg.PodUpdateMaxOpenRounds = file.PodUpdateMaxOpenRounds
	}
	if file.PodUpdateRoundsPerMinute != nil {
		cfg.PodUpdateRoundsPerMinute = file.PodUpdateRoundsPerMinute
	}
	return nil
}
