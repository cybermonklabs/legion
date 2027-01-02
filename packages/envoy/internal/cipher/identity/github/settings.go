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

var (
	_ identity.ProviderConfig        = Config{}
	_ identity.SharingConfig         = Config{}
	_ identity.CheckingConfig        = Config{}
	_ identity.ResultWorkflowsConfig = Config{}
)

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
	// BROKER_EXCHANGE_DEPLOY_WORKFLOWS: the GitHub workflow callers whose recorder jobs may
	// exchange a token for Dispatch deploy access. Give whitespace-separated
	// `<repository>=<repository ID>=<caller path>=<ref>=<recorder>=<session>` entries, for example
	// `example-org/example-repo=12345=.github/workflows/deploy.yaml=refs/heads/main=.github/workflows/record.yaml=deploy-recorder`.
	// The repository ID is a positive decimal integer without leading zeros. The caller path
	// names a literal workflow file in `.github/workflows/`, and the ref names one branch. The
	// recorder is the path of the reusable workflow that the caller calls, a literal file in
	// `.github/workflows/` too, or `-` for a job written in the caller itself, whose
	// job_workflow_ref is its workflow_ref. Either may be followed by `:` and a comma-separated
	// list of GitHub environments, each of letters, digits, `.`, `_` and `-`, and then by `@`
	// and a comma-separated list of GitHub events, each a lowercase letter and then up to 63
	// lowercase letters and `_`, such as `-:production@schedule,workflow_dispatch` or
	// `.github/workflows/record.yaml@push`. With environments, the run's environment claim must
	// be present and equal one of them exactly, case included; with events, so must its
	// event_name claim. Each listed environment must be reserved for the entry's recorder job,
	// because every job that matches the rest of the entry and runs in a listed environment
	// gets the token. A `-` recorder must list at least one environment: a workflow runs many
	// jobs, and the environment is what tells its deploying job from the others. Without a
	// list, a run in any environment or of any event, or with none, matches.
	// The run's signed repository name and ID, caller and recorder paths, and ref must match
	// exactly.
	// The token names the caller as its service, carries the entry's fixed session, and holds
	// only the `deploys` OAuth and project scopes. Multiple callers may share a recorder. Each
	// caller path can appear once, and neither path may be used for another type of exchange
	// at any ref. Set `BROKER_EXCHANGE_GITHUB_ISSUER` and `BROKER_EXCHANGE_GITHUB_AUDIENCE` too.
	// Unset, no workflow exchanges for a deploy token.
	const deploySetting = "BROKER_EXCHANGE_DEPLOY_WORKFLOWS"
	deployValue := getenv(deploySetting)
	if strings.TrimSpace(deployValue) == "" {
		return c, nil
	}
	occupied := make(map[resultKey]string, len(c.Workflows)+len(c.Results))
	for _, entry := range c.Workflows[:len(c.Workflows)-len(jobs)] {
		occupied[resultKey{entry.Repository, entry.Workflow}] = "BROKER_EXCHANGE_WORKFLOWS"
	}
	for _, entry := range jobs {
		occupied[resultKey{entry.Repository, entry.Workflow}] = "BROKER_EXCHANGE_JOB_WORKFLOWS"
	}
	for _, entry := range c.Results {
		occupied[resultKey{entry.Repository, entry.Workflow}] = "BROKER_EXCHANGE_RESULT_WORKFLOWS"
	}
	if c.Deploys, err = parseDeployWorkflows(deploySetting, deployValue, occupied); err != nil {
		return Config{}, err
	}
	if len(c.Deploys) > 0 && c.Issuer == "" {
		return Config{}, fmt.Errorf("BROKER_EXCHANGE_DEPLOY_WORKFLOWS needs BROKER_EXCHANGE_GITHUB_ISSUER and BROKER_EXCHANGE_GITHUB_AUDIENCE, whose tokens its runs present")
	}
	return c, nil
}

func (c Config) Check() error {
	if len(c.Results) > 0 && c.ProfilesFile == "" {
		return fmt.Errorf("BROKER_EXCHANGE_RESULT_WORKFLOWS needs BROKER_PROFILES_FILE: a result entry's run is granted a proxy placeholder, which the proxy block of the profile %s, of kind %s, makes a write to Dispatch", oauthwire.AirlockResultsName, policy.ProxyBlockKindDPoP)
	}
	return nil
}

func workflowName(entry WorkflowEntry) string {
	return entry.Repository + "=" + entry.Workflow + "=" + entry.Ref
}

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
const deployWorkflowsForm = "<repository>=<repository ID>=<caller path>=<ref>=<recorder path or ->[:<environment>[,<environment>]...][@<event>[,<event>]...]=<session>"

// parseDeployWorkflows validates and reserves each caller and recorder path as it loads entries.
func parseDeployWorkflows(setting, value string, occupied map[resultKey]string) ([]DeployEntry, error) {
	var entries []DeployEntry
	recorders := map[resultKey]string{}
	for _, text := range strings.Fields(value) {
		fields := strings.SplitN(text, "=", 6)
		if len(fields) != 6 || slices.Contains(fields, "") {
			return nil, fmt.Errorf("%s must be %s entries, the session everything after the fifth =, got %q", setting, deployWorkflowsForm, text)
		}
		recorderField, events, eventsListed := strings.Cut(fields[4], "@")
		recorder, environments, listed := strings.Cut(recorderField, ":")
		entry := DeployEntry{
			Repository: fields[0], RepositoryID: fields[1], Workflow: fields[2],
			Ref: fields[3], Recorder: recorder, Session: fields[5],
		}
		if listed {
			entry.Environments = strings.Split(environments, ",")
		}
		if eventsListed {
			entry.Events = strings.Split(events, ",")
		}
		if err := checkDeployEntry(entry); err != nil {
			return nil, fmt.Errorf("%s entry %q: %w", setting, text, err)
		}
		if err := reserveDeployPaths(entry, fmt.Sprintf("%s entry %q", setting, text), occupied, recorders); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

const resultWorkflowsForm = "<repository>=<workflow path>=<workflow ref>=<ref pattern>=<project>=<person>"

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

func ResultSession(repository, workflow string) string {
	return "ci-results:" + repository + "/" + workflow
}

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

func (c Config) ExchangeListings() ([]exchange.Listing, error) {
	provider, err := New(c)
	if err != nil {
		return nil, err
	}
	return provider.Listings(), nil
}

func (c Config) WithShared(shared identity.Shared) identity.ProviderConfig {
	c.ProfilesFile = shared.ProfilesFile
	c.RoleFront = shared.RoleFront.Front
	return c
}

func (c Config) Exchanges() bool { return c.Issuer != "" }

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

func (c Config) ResultWorkflows() bool { return len(c.Results) > 0 }
