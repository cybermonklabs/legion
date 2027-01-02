package github_test

import (
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity/github"
)

const (
	passWorkflow = ".github/workflows/deploy-pass.yaml"
	passSession  = "deploy-pass-deploys"
	rootWorkflow = ".github/workflows/deploy-root.yaml"
	rootSession  = "deploy-root-deploys"
	topLevelRule = "only the environment tells its deploying job from the others"
)

func topLevelEntry(path, environments, session string) string {
	return repository + "=" + deployRepositoryID + "=" + path + "=" + ref + "=-:" + environments + "=" + session
}

func topLevelProvider(t *testing.T, value string) *github.Provider {
	t.Helper()
	e := withGitHub()
	e[deploySetting] = value
	cfg, err := github.LoadConfig(getenv(e))
	if err != nil {
		t.Fatalf("LoadConfig(%q): %v", value, err)
	}
	p, err := github.New(cfg)
	if err != nil {
		t.Fatalf("github.New: %v", err)
	}
	return p
}

func jobToken(caller, job, environment string) map[string]any {
	token := workflowToken(repository, runRef(caller), runRef(job), ref)
	token["repository_id"] = deployRepositoryID
	if environment != "" {
		token["environment"] = environment
	}
	return token
}

func deployClaims(caller, session string) exchange.Claims {
	address := repository + "/" + caller + "@" + ref
	return exchange.Claims{Session: session, Service: address, Scope: exchange.ProjectScopeDeploys, Principal: "workflow:" + address}
}

func TestLoadReadsDeployEnvironments(t *testing.T) {
	e := withGitHub()
	e[deploySetting] = topLevelEntry(passWorkflow, "deploy", passSession) + " " +
		repository + "=" + deployRepositoryID + "=.github/workflows/release.yaml=" + ref + "=" + deployRecorder + ":production,staging=release-deploys " +
		deployWorkflowEntry + "=" + deploySession
	c, err := github.LoadConfig(getenv(e))
	if err != nil {
		t.Fatal(err)
	}
	want := []github.DeployEntry{
		{Repository: repository, RepositoryID: deployRepositoryID, Workflow: passWorkflow, Ref: ref, Recorder: github.TopLevelRecorder, Session: passSession, Environments: []string{"deploy"}},
		{Repository: repository, RepositoryID: deployRepositoryID, Workflow: ".github/workflows/release.yaml", Ref: ref, Recorder: deployRecorder, Session: "release-deploys", Environments: []string{"production", "staging"}},
		deployEntry(),
	}
	if !reflect.DeepEqual(c.Deploys, want) {
		t.Fatalf("Deploys = %+v, want %+v", c.Deploys, want)
	}
	for _, bad := range []string{
		repository + "=" + deployRepositoryID + "=" + passWorkflow + "=" + ref + "=-=" + passSession,
		topLevelEntry(passWorkflow, "", passSession),
		topLevelEntry(passWorkflow, "deploy,", passSession),
		topLevelEntry(passWorkflow, ",deploy", passSession),
		topLevelEntry(passWorkflow, "deploy,deploy", passSession),
		topLevelEntry(passWorkflow, "de/ploy", passSession),
		topLevelEntry(passWorkflow, "de:ploy", passSession),
		topLevelEntry(passWorkflow, strings.Repeat("d", 256), passSession),
		deployWorkflowEntry + ":=" + deploySession,
		repository + "=" + deployRepositoryID + "=" + passWorkflow + "=" + ref + "=--:deploy=" + passSession,
	} {
		e := withGitHub()
		e[deploySetting] = bad
		if _, err := github.LoadConfig(getenv(e)); err == nil || !strings.Contains(err.Error(), deploySetting) || !strings.Contains(err.Error(), strconv.Quote(bad)) {
			t.Errorf("%s = %q: err = %v, want a refusal naming the setting and the entry", deploySetting, bad, err)
		}
	}
}

func TestATopLevelDeployEntryWithoutEnvironmentsIsRefused(t *testing.T) {
	bare := repository + "=" + deployRepositoryID + "=" + passWorkflow + "=" + ref + "=-=" + passSession
	e := withGitHub()
	e[deploySetting] = bare
	if _, err := github.LoadConfig(getenv(e)); err == nil || !strings.Contains(err.Error(), topLevelRule) {
		t.Errorf("LoadConfig(%q) = %v, want a refusal that states the rule %q", bare, err, topLevelRule)
	}
	entry := github.DeployEntry{Repository: repository, RepositoryID: deployRepositoryID, Workflow: passWorkflow, Ref: ref, Recorder: github.TopLevelRecorder, Session: passSession}
	if _, err := github.New(github.Config{Deploys: []github.DeployEntry{entry}}); err == nil || !strings.Contains(err.Error(), topLevelRule) {
		t.Errorf("github.New(top-level entry with no environments) = %v, want a refusal that states the rule %q", err, topLevelRule)
	}
	entry.Environments = []string{"deploy"}
	if _, err := github.New(github.Config{Deploys: []github.DeployEntry{entry}}); err != nil {
		t.Errorf("github.New(top-level entry in environment deploy) = %v, want it served", err)
	}
}

func TestATopLevelDeployEntryAnswersItsJobInItsEnvironmentAlone(t *testing.T) {
	p := topLevelProvider(t, topLevelEntry(passWorkflow, "deploy", passSession))
	claims, err := decide(p, jobToken(passWorkflow, passWorkflow, "deploy"), "", nil)
	if want := deployClaims(passWorkflow, passSession); err != nil || !reflect.DeepEqual(claims, want) {
		t.Fatalf("the job of %s in deploy: decide = %+v, %v; want %+v", passWorkflow, claims, err, want)
	}
	withEnvironment := func(value any) map[string]any {
		token := jobToken(passWorkflow, passWorkflow, "")
		token["environment"] = value
		return token
	}
	for _, c := range []struct {
		name  string
		token map[string]any
		want  error
		names string
	}{
		{name: "another environment", token: jobToken(passWorkflow, passWorkflow, "seed-root"), want: exchange.ErrNoEntry, names: "deploy"},
		{name: "the environment in another case", token: jobToken(passWorkflow, passWorkflow, "Deploy"), want: exchange.ErrNoEntry, names: "deploy"},
		{name: "no environment claim", token: jobToken(passWorkflow, passWorkflow, ""), want: exchange.ErrClaimMissing, names: "environment"},
		{name: "an empty environment claim", token: withEnvironment(""), want: exchange.ErrClaimMissing, names: "environment"},
		{name: "an environment claim that is no string", token: withEnvironment([]any{"deploy"}), want: exchange.ErrClaimMissing, names: "environment"},
		{name: "a reusable workflow the caller calls, in the environment", token: jobToken(passWorkflow, ".github/workflows/reusable.yaml", "deploy"), want: exchange.ErrNoEntry, names: runRef(passWorkflow)},
		{name: "another repository ID", token: func() map[string]any {
			token := jobToken(passWorkflow, passWorkflow, "deploy")
			token["repository_id"] = "7"
			return token
		}(), want: exchange.ErrNoEntry, names: "repository_id"},
		{name: "another branch", token: func() map[string]any {
			const topic = "refs/heads/topic"
			token := workflowToken(repository, repository+"/"+passWorkflow+"@"+topic, repository+"/"+passWorkflow+"@"+topic, topic)
			token["repository_id"] = deployRepositoryID
			token["environment"] = "deploy"
			return token
		}(), want: exchange.ErrNoEntry, names: passWorkflow},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := decide(p, c.token, "", nil)
			if !errors.Is(err, c.want) || !reflect.DeepEqual(claims, exchange.Claims{}) {
				t.Fatalf("decide(%s) = %+v, %v; want %v", c.name, claims, err, c.want)
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Errorf("decide(%s) refused with %q, which does not name %q", c.name, err, c.names)
			}
		})
	}
}

func TestAnEnvironmentListBindsACalledRecorderToo(t *testing.T) {
	p := topLevelProvider(t, deployWorkflowEntry+":production="+deploySession)
	withEnvironment := func(value string) map[string]any {
		token := deployToken()
		if value != "" {
			token["environment"] = value
		}
		return token
	}
	claims, err := decide(p, withEnvironment("production"), "", nil)
	if want := deployClaims(deployWorkflow, deploySession); err != nil || !reflect.DeepEqual(claims, want) {
		t.Fatalf("the recorder in production: decide = %+v, %v; want %+v", claims, err, want)
	}
	if _, err := decide(p, withEnvironment("unlisted"), "", nil); !errors.Is(err, exchange.ErrNoEntry) {
		t.Errorf("the recorder in an unlisted environment: err = %v, want no entry", err)
	}
	if _, err := decide(p, withEnvironment(""), "", nil); !errors.Is(err, exchange.ErrClaimMissing) {
		t.Errorf("the recorder with no environment claim: err = %v, want a missing claim", err)
	}
}

func TestEachListedEnvironmentAdmitsItsJob(t *testing.T) {
	for _, c := range []struct {
		name, entry, caller string
		token               func(environment string) map[string]any
		session             string
	}{
		{"a job of the caller", topLevelEntry(passWorkflow, "deploy,seed-root", passSession), passWorkflow,
			func(environment string) map[string]any { return jobToken(passWorkflow, passWorkflow, environment) }, passSession},
		{"a called recorder", deployWorkflowEntry + ":production,staging=" + deploySession, deployWorkflow,
			func(environment string) map[string]any {
				token := deployToken()
				token["environment"] = environment
				return token
			}, deploySession},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := topLevelProvider(t, c.entry)
			_, list, _ := strings.Cut(strings.SplitN(c.entry, "=", 6)[4], ":")
			for _, environment := range strings.Split(list, ",") {
				claims, err := decide(p, c.token(environment), "", nil)
				if want := deployClaims(c.caller, c.session); err != nil || !reflect.DeepEqual(claims, want) {
					t.Errorf("a run in %s, listed in %q: decide = %+v, %v; want %+v", environment, list, claims, err, want)
				}
			}
			if _, err := decide(p, c.token("unlisted"), "", nil); !errors.Is(err, exchange.ErrNoEntry) {
				t.Errorf("a run in an unlisted environment: err = %v, want no entry", err)
			}
		})
	}
}

func TestTwoTopLevelEntriesOfOneRepositoryStaySeparate(t *testing.T) {
	p := topLevelProvider(t, topLevelEntry(passWorkflow, "deploy@schedule,workflow_dispatch", passSession)+" "+topLevelEntry(rootWorkflow, "seed-root@workflow_dispatch", rootSession))
	run := func(caller, job, environment, event string) map[string]any {
		token := jobToken(caller, job, environment)
		token["event_name"] = event
		return token
	}
	for _, c := range []struct {
		caller, environment, session, otherEnvironment string
		scheduled                                      bool
	}{
		{passWorkflow, "deploy", passSession, "seed-root", true},
		{rootWorkflow, "seed-root", rootSession, "deploy", false},
	} {
		t.Run(c.caller, func(t *testing.T) {
			claims, err := decide(p, run(c.caller, c.caller, c.environment, "workflow_dispatch"), "", nil)
			if want := deployClaims(c.caller, c.session); err != nil || !reflect.DeepEqual(claims, want) {
				t.Fatalf("decide = %+v, %v; want %+v", claims, err, want)
			}
			claims, err = decide(p, run(c.caller, c.caller, c.environment, "schedule"), "", nil)
			if c.scheduled && (err != nil || !reflect.DeepEqual(claims, deployClaims(c.caller, c.session))) {
				t.Errorf("a scheduled run: decide = %+v, %v; want it admitted", claims, err)
			}
			if !c.scheduled && !errors.Is(err, exchange.ErrNoEntry) {
				t.Errorf("a scheduled run: err = %v, want no entry", err)
			}
			if _, err := decide(p, run(c.caller, c.caller, c.otherEnvironment, "workflow_dispatch"), "", nil); !errors.Is(err, exchange.ErrNoEntry) {
				t.Errorf("the job in the other entry's environment: err = %v, want no entry", err)
			}
		})
	}
	if _, err := decide(p, run(passWorkflow, rootWorkflow, "seed-root", "workflow_dispatch"), "", nil); !errors.Is(err, exchange.ErrNoEntry) {
		t.Errorf("%s called from %s in seed-root: err = %v, want no entry", rootWorkflow, passWorkflow, err)
	}
}

func TestLoadReadsDeployEvents(t *testing.T) {
	e := withGitHub()
	e[deploySetting] = topLevelEntry(passWorkflow, "deploy@schedule,workflow_dispatch", passSession) + " " + deployWorkflowEntry + "@push=" + deploySession
	c, err := github.LoadConfig(getenv(e))
	if err != nil {
		t.Fatal(err)
	}
	pushOnly := deployEntry()
	pushOnly.Events = []string{"push"}
	want := []github.DeployEntry{
		{Repository: repository, RepositoryID: deployRepositoryID, Workflow: passWorkflow, Ref: ref, Recorder: github.TopLevelRecorder, Session: passSession,
			Environments: []string{"deploy"}, Events: []string{"schedule", "workflow_dispatch"}},
		pushOnly,
	}
	if !reflect.DeepEqual(c.Deploys, want) {
		t.Fatalf("Deploys = %+v, want %+v", c.Deploys, want)
	}
	for _, bad := range []string{
		topLevelEntry(passWorkflow, "deploy@", passSession),
		topLevelEntry(passWorkflow, "deploy@schedule,", passSession),
		topLevelEntry(passWorkflow, "deploy@schedule,schedule", passSession),
		topLevelEntry(passWorkflow, "deploy@Schedule", passSession),
		topLevelEntry(passWorkflow, "deploy@work-flow", passSession),
		topLevelEntry(passWorkflow, "deploy@schedule@push", passSession),
		repository + "=" + deployRepositoryID + "=" + passWorkflow + "=" + ref + "=-@schedule=" + passSession,
		deployWorkflowEntry + "@push:deploy=" + deploySession,
	} {
		e := withGitHub()
		e[deploySetting] = bad
		if _, err := github.LoadConfig(getenv(e)); err == nil || !strings.Contains(err.Error(), strconv.Quote(bad)) {
			t.Errorf("%s = %q: err = %v, want a refusal naming the entry", deploySetting, bad, err)
		}
	}
}

func TestADeployEntryWithEventsAnswersOnlyThoseEvents(t *testing.T) {
	p := topLevelProvider(t, topLevelEntry(passWorkflow, "deploy@schedule,workflow_dispatch", passSession))
	startedBy := func(event string) map[string]any {
		token := jobToken(passWorkflow, passWorkflow, "deploy")
		if event != "" {
			token["event_name"] = event
		}
		return token
	}
	for _, event := range []string{"schedule", "workflow_dispatch"} {
		claims, err := decide(p, startedBy(event), "", nil)
		if want := deployClaims(passWorkflow, passSession); err != nil || !reflect.DeepEqual(claims, want) {
			t.Errorf("a run started by %s: decide = %+v, %v; want %+v", event, claims, err, want)
		}
	}
	for _, c := range []struct {
		event string
		want  error
	}{
		{"push", exchange.ErrNoEntry},
		{"pull_request_target", exchange.ErrNoEntry},
		{"Schedule", exchange.ErrNoEntry},
		{"", exchange.ErrClaimMissing},
	} {
		claims, err := decide(p, startedBy(c.event), "", nil)
		if !errors.Is(err, c.want) || !reflect.DeepEqual(claims, exchange.Claims{}) {
			t.Errorf("a run started by %q: decide = %+v, %v; want %v", c.event, claims, err, c.want)
		}
	}
	unlisted := topLevelProvider(t, topLevelEntry(passWorkflow, "deploy", passSession))
	if _, err := decide(unlisted, startedBy("push"), "", nil); err != nil {
		t.Errorf("an entry with no event list and a push run: err = %v, want the run answered as before", err)
	}
}

func TestATopLevelCallerIsNoRecorderAndIsListedOnce(t *testing.T) {
	calledBy := func(caller, recorder string) string {
		return repository + "=" + deployRepositoryID + "=" + caller + "=" + ref + "=" + recorder + "=called-deploys"
	}
	for _, c := range []struct {
		name, value string
	}{
		{"a later entry records with the top-level caller", topLevelEntry(passWorkflow, "deploy", passSession) + " " + calledBy(".github/workflows/other.yaml", passWorkflow)},
		{"a top-level caller that an earlier entry records with", calledBy(".github/workflows/other.yaml", passWorkflow) + " " + topLevelEntry(passWorkflow, "deploy", passSession)},
		{"one top-level caller listed twice", topLevelEntry(passWorkflow, "deploy", passSession) + " " + topLevelEntry(passWorkflow, "staging", "staging-deploys")},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := withGitHub()
			e[deploySetting] = c.value
			if _, err := github.LoadConfig(getenv(e)); err == nil || !strings.Contains(err.Error(), passWorkflow) {
				t.Fatalf("LoadConfig(%q) = %v, want a refusal naming %s", c.value, err, passWorkflow)
			}
		})
	}
}
