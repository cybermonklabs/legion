package github

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/oidc"
)

// The broker's questions this configuration answers (identity.ProviderConfig and the optional
// interfaces beside it).
var (
	_ identity.ProviderConfig        = Config{}
	_ identity.SharingConfig         = Config{}
	_ identity.CheckingConfig        = Config{}
	_ identity.ResultWorkflowsConfig = Config{}
)

// LoadConfig reads this provider's own variables from getenv: BROKER_EXCHANGE_GITHUB_ISSUER and
// BROKER_EXCHANGE_GITHUB_AUDIENCE (each needing the other), then BROKER_EXCHANGE_WORKFLOWS,
// BROKER_EXCHANGE_JOB_WORKFLOWS, BROKER_EXCHANGE_RESULT_WORKFLOWS and
// BROKER_EXCHANGE_DEPLOY_WORKFLOWS, in that order. The job entries join Workflows after
// BROKER_EXCHANGE_WORKFLOWS' own, so New numbers a job entry after every other workflow entry. It
// refuses each malformed entry naming its setting, and a workflow two of the workflow settings
// list naming both.
func LoadConfig(getenv func(string) string) (Config, error) {
	issuer, audience, err := oidc.ConfigFromEnv(getenv, "BROKER_EXCHANGE_GITHUB_ISSUER", "BROKER_EXCHANGE_GITHUB_AUDIENCE")
	if err != nil {
		return Config{}, err
	}
	c := Config{Issuer: issuer, Audience: audience}
	if c.Workflows, err = parseWorkflows("BROKER_EXCHANGE_WORKFLOWS", getenv("BROKER_EXCHANGE_WORKFLOWS")); err != nil {
		return Config{}, err
	}
	if len(c.Workflows) > 0 && c.Issuer == "" {
		return Config{}, fmt.Errorf("BROKER_EXCHANGE_WORKFLOWS needs BROKER_EXCHANGE_GITHUB_ISSUER and BROKER_EXCHANGE_GITHUB_AUDIENCE, whose tokens its runs present")
	}
	// BROKER_EXCHANGE_JOB_WORKFLOWS: the GitHub workflows whose runs are a job that writes for no
	// person, whitespace-separated <repository>=<workflow path>=<ref>=<projects>[=<session>] entries,
	// such as example-org/example-repo=.github/workflows/sweep.yaml=refs/heads/main=public. The
	// repository, the workflow and the ref are compared exactly, as BROKER_EXCHANGE_WORKFLOWS compares
	// them, and the projects are spelled as BROKER_EXCHANGE_JOB_ACCOUNTS spells them. The token minted
	// for a run names the workflow, <repository>/<workflow path>@<ref>, as its service and no person,
	// holds no OAuth scope, and carries the entry's projects whatever the request names, as a job
	// account's token does. It writes under the session the entry fixes; an entry that fixes none
	// requires the run to name its own session. The session is everything after the fourth "=", so it
	// alone may carry one. Refused at start, naming the setting and the entry: an entry not of that
	// form or with a blank repository, workflow or ref; a workflow listed twice; projects of any other
	// spelling; and a workflow BROKER_EXCHANGE_WORKFLOWS lists too, since one workflow run has one
	// answer. Needs BROKER_EXCHANGE_GITHUB_ISSUER and BROKER_EXCHANGE_GITHUB_AUDIENCE, whose tokens
	// its runs present. A broker of a build older than this setting does not read it, so it mints
	// those runs no token at all. Unset, no workflow exchanges for a job's token.
	jobs, err := parseJobWorkflows("BROKER_EXCHANGE_JOB_WORKFLOWS", getenv("BROKER_EXCHANGE_JOB_WORKFLOWS"))
	if err != nil {
		return Config{}, err
	}
	if len(jobs) > 0 && c.Issuer == "" {
		return Config{}, fmt.Errorf("BROKER_EXCHANGE_JOB_WORKFLOWS needs BROKER_EXCHANGE_GITHUB_ISSUER and BROKER_EXCHANGE_GITHUB_AUDIENCE, whose tokens its runs present")
	}
	// One workflow run has one answer: listed in both settings, it would mint two kinds of token.
	// New refuses it too, but only this refusal can name both settings.
	listed := make(map[string]bool, len(c.Workflows))
	for _, entry := range c.Workflows {
		listed[workflowName(entry)] = true
	}
	for _, entry := range jobs {
		if name := workflowName(entry); listed[name] {
			return Config{}, fmt.Errorf("BROKER_EXCHANGE_JOB_WORKFLOWS and BROKER_EXCHANGE_WORKFLOWS both name the workflow %s; one workflow run has one answer, a token that acts for its person or a job's that names none, so name it in one of them", name)
		}
	}
	c.Workflows = append(c.Workflows, jobs...)
	if c.Results, err = parseResultWorkflows("BROKER_EXCHANGE_RESULT_WORKFLOWS", getenv("BROKER_EXCHANGE_RESULT_WORKFLOWS")); err != nil {
		return Config{}, err
	}
	if len(c.Results) > 0 && c.Issuer == "" {
		return Config{}, fmt.Errorf("BROKER_EXCHANGE_RESULT_WORKFLOWS needs BROKER_EXCHANGE_GITHUB_ISSUER and BROKER_EXCHANGE_GITHUB_AUDIENCE, whose tokens its runs present")
	}
	if c.Deploys, err = parseDeployWorkflows("BROKER_EXCHANGE_DEPLOY_WORKFLOWS", getenv("BROKER_EXCHANGE_DEPLOY_WORKFLOWS")); err != nil {
		return Config{}, err
	}
	if len(c.Deploys) > 0 && c.Issuer == "" {
		return Config{}, fmt.Errorf("BROKER_EXCHANGE_DEPLOY_WORKFLOWS needs BROKER_EXCHANGE_GITHUB_ISSUER and BROKER_EXCHANGE_GITHUB_AUDIENCE, whose tokens its runs present")
	}
	ordinaryListed := make(map[resultKey]bool, len(c.Workflows))
	for _, entry := range c.Workflows[:len(c.Workflows)-len(jobs)] {
		ordinaryListed[resultKey{entry.Repository, entry.Workflow}] = true
	}
	jobListed := make(map[resultKey]bool, len(jobs))
	for _, entry := range jobs {
		jobListed[resultKey{entry.Repository, entry.Workflow}] = true
	}
	for _, entry := range c.Deploys {
		key := resultKey{entry.Repository, entry.Workflow}
		name := entry.Repository + "=" + entry.Workflow + "=" + entry.Ref
		switch {
		case jobListed[key]:
			return Config{}, fmt.Errorf("BROKER_EXCHANGE_DEPLOY_WORKFLOWS and BROKER_EXCHANGE_JOB_WORKFLOWS both name the workflow %s; list a deploy workflow in only one setting", name)
		case ordinaryListed[key]:
			return Config{}, fmt.Errorf("BROKER_EXCHANGE_DEPLOY_WORKFLOWS and BROKER_EXCHANGE_WORKFLOWS both name the workflow %s; list a deploy workflow in only one setting", name)
		}
	}
	// A result entry takes every ref of its repository and workflow, so a deploy entry of the same
	// repository and workflow at any ref is refused. New refuses it too, but only this refusal can
	// name both settings.
	resultListed := make(map[string]bool, len(c.Results))
	for _, entry := range c.Results {
		resultListed[entry.Repository+"="+entry.Workflow] = true
	}
	for _, entry := range c.Deploys {
		if name := entry.Repository + "=" + entry.Workflow; resultListed[name] {
			return Config{}, fmt.Errorf("BROKER_EXCHANGE_DEPLOY_WORKFLOWS and BROKER_EXCHANGE_RESULT_WORKFLOWS both name the workflow %s; one workflow run has one answer, a token that records deploys or one that writes its results, so name it in one of them", name)
		}
	}
	return c, nil
}

// Check is this provider's own rule against what the broker's settings own: a result entry's run
// is granted a placeholder that only the proxy block of the profile oauthwire.AirlockResultsName
// makes worth anything, so a broker with result workflows and no profiles file would grant
// placeholders no proxy honours. The profile itself is checked where the file is read, since
// nothing here reads a file: its shape by the profiles parser (policy.ParseProfiles), and that
// result entries have it by the broker's ResultsEntryRules.
func (c Config) Check() error {
	if len(c.Results) > 0 && c.ProfilesFile == "" {
		return fmt.Errorf("BROKER_EXCHANGE_RESULT_WORKFLOWS needs BROKER_PROFILES_FILE: a result entry's run is granted a proxy placeholder, which the proxy block of the profile %s, of kind %s, makes a write to Dispatch", oauthwire.AirlockResultsName, policy.ProxyBlockKindDPoP)
	}
	return nil
}

// This provider answers no question about an account: its settings name workflows, so it has no
// site to serve, no mention to make and no owner service to register, and the broker asks each
// of those only of the configurations that answer it (identity.ProviderConfig).

// workflowName is a workflow as a refusal names it and as both workflow settings key it:
// <repository>=<workflow path>=<ref>.
func workflowName(entry WorkflowEntry) string {
	return entry.Repository + "=" + entry.Workflow + "=" + entry.Ref
}

// parseWorkflows reads setting's whitespace-separated
// <repository>=<workflow path>=<ref>=<project>=<person>[=<session>] entries, the identities
// BROKER_EXCHANGE_WORKFLOWS lists, in order. It refuses, naming the entry: one not of that form or
// with a blank field, and a repository, workflow and ref listed twice, since one workflow run
// writes as one identity. New is the second gate, and the repository's own form is its to refuse.
func parseWorkflows(setting, value string) ([]WorkflowEntry, error) {
	var entries []WorkflowEntry
	seen := map[string]bool{}
	for _, text := range strings.Fields(value) {
		fields, ok := exchange.EntryFields(text, 6)
		if !ok || fields[0] == "" || fields[1] == "" || fields[2] == "" || fields[3] == "" || fields[4] == "" {
			return nil, fmt.Errorf("%s must be <repository>=<workflow path>=<ref>=<project>=<person>[=<session>] entries, the session everything after the fifth =, got %q", setting, text)
		}
		entry := WorkflowEntry{Repository: fields[0], Workflow: fields[1], Ref: fields[2], Project: fields[3], Person: fields[4], Session: fields[5]}
		key := workflowName(entry)
		if seen[key] {
			return nil, fmt.Errorf("%s names the workflow %s twice; one workflow run writes as one identity, so name it once", setting, key)
		}
		seen[key] = true
		entries = append(entries, entry)
	}
	return entries, nil
}

// parseJobWorkflows reads setting's whitespace-separated
// <repository>=<workflow path>=<ref>=<projects>[=<session>] entries, the job workflows
// BROKER_EXCHANGE_JOB_WORKFLOWS lists, in order, each with its projects as Job and no person and
// no project. It refuses, naming the setting and the entry: one not of that form or with a blank
// repository, workflow or ref; projects exchange.ParseSettingJobProjects refuses; and a
// repository, workflow and ref listed twice, since one workflow run writes as one identity. A
// workflow BROKER_EXCHANGE_WORKFLOWS lists too is LoadConfig's to refuse, since it reads both
// settings. New is the second gate, and the repository's and the session name's own forms are its
// to refuse.
func parseJobWorkflows(setting, value string) ([]WorkflowEntry, error) {
	var entries []WorkflowEntry
	seen := map[string]bool{}
	for _, text := range strings.Fields(value) {
		fields, ok := exchange.EntryFields(text, 5)
		if !ok || fields[0] == "" || fields[1] == "" || fields[2] == "" {
			return nil, fmt.Errorf("%s must be <repository>=<workflow path>=<ref>=<projects>[=<session>] entries, the session everything after the fourth =, got %q", setting, text)
		}
		job, err := exchange.ParseSettingJobProjects(setting, text, fields[3])
		if err != nil {
			return nil, err
		}
		entry := WorkflowEntry{Repository: fields[0], Workflow: fields[1], Ref: fields[2], Job: job, Session: fields[4]}
		key := workflowName(entry)
		if seen[key] {
			return nil, fmt.Errorf("%s names the workflow %s twice, got %q again; one workflow run writes as one identity, so name it once", setting, key, text)
		}
		seen[key] = true
		entries = append(entries, entry)
	}
	return entries, nil
}

// deployWorkflowsForm is the form of each entry BROKER_EXCHANGE_DEPLOY_WORKFLOWS lists.
const deployWorkflowsForm = "<repository>=<workflow path>=<ref>=<environment>[,<environment>…]=<session>"

// parseDeployWorkflows reads setting's whitespace-separated deployWorkflowsForm entries, the
// deploy entries BROKER_EXCHANGE_DEPLOY_WORKFLOWS lists, in order. It refuses, naming the setting
// and the entry: one not of that form, with a blank repository, workflow, ref or session, or with
// a blank environment; each entry checkDeployEntry refuses, the check New makes too; and a
// repository and workflow listed twice, even at different refs.
func parseDeployWorkflows(setting, value string) ([]DeployEntry, error) {
	var entries []DeployEntry
	seen := map[resultKey]bool{}
	for _, text := range strings.Fields(value) {
		fields := strings.SplitN(text, "=", 5)
		if len(fields) != 5 || fields[0] == "" || fields[1] == "" || fields[2] == "" || fields[3] == "" || fields[4] == "" {
			return nil, fmt.Errorf("%s must be %s entries, the session everything after the fourth =, got %q", setting, deployWorkflowsForm, text)
		}
		environments := strings.Split(fields[3], ",")
		if slices.Contains(environments, "") {
			return nil, fmt.Errorf("%s names a blank environment, got %q; each entry is %s", setting, text, deployWorkflowsForm)
		}
		entry := DeployEntry{Repository: fields[0], Workflow: fields[1], Ref: fields[2], Environments: environments, Session: fields[4]}
		if err := checkDeployEntry(entry); err != nil {
			return nil, fmt.Errorf("%s entry %q: %w", setting, text, err)
		}
		key := resultKey{entry.Repository, entry.Workflow}
		if seen[key] {
			return nil, fmt.Errorf("%s names the workflow %s=%s=%s twice, got %q again; list a deploy workflow once", setting, entry.Repository, entry.Workflow, entry.Ref, text)
		}
		seen[key] = true
		entries = append(entries, entry)
	}
	return entries, nil
}

// resultWorkflowsForm is the form of each entry BROKER_EXCHANGE_RESULT_WORKFLOWS lists.
const resultWorkflowsForm = "<repository>=<workflow path>=<workflow ref>=<ref pattern>=<project>=<person>"

// parseResultWorkflows reads setting's whitespace-separated resultWorkflowsForm entries,
// the result entries BROKER_EXCHANGE_RESULT_WORKFLOWS lists, in order. Every field is required and
// none may carry "=", since a result entry fixes no session of its own. It refuses, naming the
// setting and the entry: one of the old form with no workflow ref, naming the new form, since that
// form took the branch's own copy of the workflow; one not of the form or with a blank field; a
// workflow ref CheckWorkflowRef refuses; a ref pattern CheckRefPattern refuses;
// and a repository, workflow and ref pattern listed twice, since one workflow run writes as one
// identity. A workflow BROKER_EXCHANGE_WORKFLOWS lists too, and one workflow taken at two refs,
// are New's to refuse, naming both entries, and the repository's own form is its to
// refuse as well.
func parseResultWorkflows(setting, value string) ([]ResultEntry, error) {
	var entries []ResultEntry
	seen := map[string]bool{}
	for _, text := range strings.Fields(value) {
		fields := strings.Split(text, "=")
		if len(fields) == 5 {
			return nil, fmt.Errorf("%s entries are %s, got %q, of the old form <repository>=<workflow path>=<ref pattern>=<project>=<person>: an entry now names the ref it takes its workflow at, the repository's default branch, since the old form took each branch's own copy of the workflow, which a push to the branch changes", setting, resultWorkflowsForm, text)
		}
		if len(fields) != 6 || slices.Contains(fields, "") {
			return nil, fmt.Errorf("%s must be %s entries, every field required, got %q", setting, resultWorkflowsForm, text)
		}
		if err := CheckWorkflowRef(fields[2]); err != nil {
			return nil, fmt.Errorf("%s: %w, got %q", setting, err, text)
		}
		if err := CheckRefPattern(fields[3]); err != nil {
			return nil, fmt.Errorf("%s: %w, got %q", setting, err, text)
		}
		key := fields[0] + "=" + fields[1] + "=" + fields[3]
		if seen[key] {
			return nil, fmt.Errorf("%s names the workflow and ref pattern %s twice, got %q again; one workflow run writes as one identity, so name it once", setting, key, text)
		}
		seen[key] = true
		entries = append(entries, ResultEntry{
			Repository: fields[0], Workflow: fields[1], WorkflowRef: fields[2], RefPattern: fields[3],
			Project: fields[4], Person: fields[5],
		})
	}
	return entries, nil
}

// CheckRefPattern refuses, naming it, a ref pattern a result entry cannot list: one path.Match
// cannot read, or one that is not refs/, a kind of ref spelled out, and a pattern of at least one
// more segment, with no segment empty. The first two segments are literal so that one pattern
// never reaches two kinds of ref, branches and tags, nor a string that is no ref.
func CheckRefPattern(pattern string) error {
	segments := strings.Split(pattern, "/")
	switch {
	case len(segments) < 3 || slices.Contains(segments, ""):
		return fmt.Errorf("the ref pattern %q is not refs/<kind>/<pattern>, with no segment empty", pattern)
	case segments[0] != "refs" || strings.ContainsAny(segments[1], `*?[\`):
		return fmt.Errorf("the ref pattern %q does not begin with refs/ and a kind of ref spelled out, such as refs/heads/, so it could match a ref of every kind", pattern)
	}
	if _, err := path.Match(pattern, ""); err != nil {
		return fmt.Errorf("the ref pattern %q is not a pattern: %w", pattern, err)
	}
	return nil
}

// CheckWorkflowRef refuses, naming it, a ref a result entry cannot take its workflow at: anything
// but a branch's ref spelled out whole, refs/heads/ and the branch's name, with no segment empty,
// no space or control character, none of path.Match's special characters (*, ?, [ and \), and no
// oauthwire.JobBranchMark. An entry takes its workflow at one branch, the repository's default,
// and a pattern would reach every branch it matches, the ones anyone who may push can change among
// them. A run's job_workflow_ref names the workflow's path and then the branch after that mark,
// and a reader of the run takes the last one as the branch's start (oauthwire.JobWorkflowPath), so
// a branch's name that holds one would make the path unreadable.
func CheckWorkflowRef(ref string) error {
	name, ok := strings.CutPrefix(ref, "refs/heads/")
	switch {
	case !ok || name == "" || slices.Contains(strings.Split(name, "/"), ""):
		return fmt.Errorf("the workflow ref %q is not a branch's ref, refs/heads/<name>, with no segment empty", ref)
	case strings.ContainsFunc(name, func(r rune) bool { return r <= ' ' || r == 0x7f }):
		return fmt.Errorf("the workflow ref %q holds a space or a control character, which no branch's name holds", ref)
	case strings.ContainsAny(name, `*?[\`):
		return fmt.Errorf("the workflow ref %q is a pattern, and an entry takes its workflow at one branch, the repository's default", ref)
	case strings.Contains(name, oauthwire.JobBranchMark):
		return fmt.Errorf("the workflow ref %q holds %s in its branch's name, so a run's job_workflow_ref would not say where the workflow's path ends", ref, oauthwire.JobBranchMark)
	}
	return nil
}

// ResultSession is the session a result entry's token writes under: ci-results:<repository>/<the
// workflow's path>, one name for every run of the workflow, whatever its ref and its pattern.
func ResultSession(repository, workflow string) string {
	return "ci-results:" + repository + "/" + workflow
}

// Open builds the GitHub provider from this configuration: the issuer
// BROKER_EXCHANGE_GITHUB_ISSUER names, read through keys only where it is set, which refuses the
// boot where it cannot be read, its audience, and the exchange's workflow entries.
func (c Config) Open(_ context.Context, keys identity.Keys) (identity.Opened, error) {
	if c.Issuer != "" {
		var err error
		if c.Keys, err = keys(c.Issuer); err != nil {
			return identity.Opened{}, err
		}
	}
	p, err := New(c)
	if err != nil {
		return identity.Opened{}, err
	}
	return identity.Opened{Provider: p}, nil
}

// ExchangeListings is this configuration's exchange listing, validated and spelled by the same
// constructor Open uses, without reading issuer keys. The settings loader reads its fixed
// names before opening providers so a declared handover cannot name an entry's fixed session.
func (c Config) ExchangeListings() ([]exchange.Listing, error) {
	provider, err := New(c)
	if err != nil {
		return nil, err
	}
	return provider.Listings(), nil
}

// WithShared is this configuration carrying the airlock's profiles file, which Check reads: a
// result entry's run is granted a placeholder that only a profile's proxy block makes a write.
func (c Config) WithShared(shared identity.Shared) identity.ProviderConfig {
	c.ProfilesFile = shared.ProfilesFile
	return c
}

// Exchanges reports whether a workflow run exchanges its token: BROKER_EXCHANGE_GITHUB_ISSUER is
// the issuer such a token carries, and no run trades without it.
func (c Config) Exchanges() bool { return c.Issuer != "" }

// ExchangeFields is what the boot's token-exchange line says of this provider. The job entries
// LoadConfig appends to Workflows are counted apart, under job_workflows, so an operator reads
// how many of each kind of entry the broker took.
func (c Config) ExchangeFields() []any {
	jobs := 0
	for _, entry := range c.Workflows {
		if entry.Job.Listed() {
			jobs++
		}
	}
	return []any{"github", c.Issuer != "", "workflows", len(c.Workflows) - jobs, "job_workflows", jobs,
		"result_workflows", len(c.Results), "deploy_workflows", len(c.Deploys)}
}

// ResultWorkflows reports whether any entry lists a run that writes only the results of its
// project's spec checks (BROKER_EXCHANGE_RESULT_WORKFLOWS), which the broker asks where it holds
// the airlock's profiles to what those runs need.
func (c Config) ResultWorkflows() bool { return len(c.Results) > 0 }
