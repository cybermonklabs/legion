package exchange_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

func jobList(t testing.TB, text string) exchange.JobProjects {
	t.Helper()
	job, err := exchange.ParseJobProjects(text)
	if err != nil {
		t.Fatalf("ParseJobProjects(%q): %v", text, err)
	}
	return job
}

func projectKeys(n int) []string {
	keys := make([]string, n)
	for i := range keys {
		keys[i] = fmt.Sprintf("P%02d", i)
	}
	return keys
}

func actionsToken(repo, path, gitRef string) map[string]any {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	owner, name, _ := strings.Cut(repo, "/")
	run := repo + "/" + path + "@" + gitRef
	return map[string]any{
		"actor":                 "example-bot[bot]",
		"actor_id":              "1",
		"aud":                   "https://cipher.example",
		"base_ref":              "",
		"check_run_id":          "2",
		"enterprise":            owner,
		"enterprise_id":         "3",
		"event_name":            "push",
		"exp":                   float64(1795461665),
		"head_ref":              "",
		"iat":                   float64(1795461365),
		"iss":                   "https://token.actions.githubusercontent.com",
		"job_workflow_ref":      run,
		"job_workflow_sha":      sha,
		"jti":                   "00000000-0000-4000-8000-000000000000",
		"nbf":                   float64(1795461065),
		"ref":                   gitRef,
		"ref_protected":         "false",
		"ref_type":              "branch",
		"repository":            repo,
		"repository_id":         "4",
		"repository_owner":      owner,
		"repository_owner_id":   "5",
		"repository_visibility": "public",
		"run_attempt":           "1",
		"run_id":                "6",
		"run_number":            "1",
		"runner_environment":    "github-hosted",
		"sha":                   sha,
		"sub":                   "repo:" + owner + "@5/" + name + "@4:ref:" + gitRef,
		"workflow":              "dispatch-job",
		"workflow_ref":          run,
		"workflow_sha":          sha,
	}
}

func TestParseJobProjectsReadsOneKeyOrPublicAndItsList(t *testing.T) {
	sixteen := projectKeys(oauthwire.MaxProjects)
	for _, c := range []struct {
		name     string
		text     string
		scope    exchange.ProjectScope
		projects []string
	}{
		{name: "one key", text: "ACME", scope: exchange.ProjectScopeNamed, projects: []string{"ACME"}},
		{name: "public alone", text: "public", scope: exchange.ProjectScopePublic, projects: nil},
		{name: "public and two keys, answered sorted", text: "public,PRIVB,PRIVA", scope: exchange.ProjectScopePublic, projects: []string{"PRIVA", "PRIVB"}},
		{name: "public and sixteen keys", text: "public," + strings.Join(sixteen, ","), scope: exchange.ProjectScopePublic, projects: sixteen},
	} {
		t.Run(c.name, func(t *testing.T) {
			job, err := exchange.ParseJobProjects(c.text)
			if err != nil || job.Scope() != c.scope || !reflect.DeepEqual(job.Projects(), c.projects) {
				t.Fatalf("ParseJobProjects(%q) = %v %v, %v; want %v %v", c.text, job.Scope(), job.Projects(), err, c.scope, c.projects)
			}
			if projects := job.Projects(); len(projects) > 0 {
				projects[0] = "CHANGED"
				if again := job.Projects(); !reflect.DeepEqual(again, c.projects) {
					t.Fatalf("Projects() after the caller changed its copy = %v, want %v: the list stays as it was read", again, c.projects)
				}
			}
		})
	}
	for _, c := range []struct {
		name  string
		text  string
		names string
	}{
		{name: "empty", text: "", names: "no project is named"},
		{name: "a key that is no project key", text: "acme", names: `"acme" is not a project key`},
		{name: "two keys without public", text: "ACME,OTHER", names: "without public"},
		{name: "public after a key", text: "ACME,public", names: "public comes first"},
		{name: "a key named twice", text: "public,PRIVA,PRIVA", names: "PRIVA is named twice"},
		{name: "an empty key", text: "public,", names: "an empty key"},
		{name: "public and seventeen keys", text: "public," + strings.Join(projectKeys(oauthwire.MaxProjects+1), ","), names: fmt.Sprintf("at most %d", oauthwire.MaxProjects)},
		{name: "public twice", text: "public,public", names: "public is named twice"},
	} {
		t.Run(c.name, func(t *testing.T) {
			job, err := exchange.ParseJobProjects(c.text)
			if err == nil {
				t.Fatalf("ParseJobProjects(%q) = %v %v, want a refusal", c.text, job.Scope(), job.Projects())
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Errorf("ParseJobProjects(%q) refused with %q, which does not name the rule %q", c.text, err, c.names)
			}
		})
	}
}

func TestPodAnswersAJobAccountAsItsOwnService(t *testing.T) {
	set := listed(t)
	for _, c := range []struct {
		name    string
		token   map[string]any
		session string
		want    exchange.Claims
		refused error
	}{
		{name: "a named job account", token: podToken(jobAccount, podUID), session: "example-job-1",
			want: exchange.Claims{Session: "example-job-1", Service: jobAccount, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Job: true, Principal: jobPrincipal, Instance: podUID}},
		{name: "a public job account with a list", token: podToken(publicJobAccount, podUID), session: "example-job-2",
			want: exchange.Claims{Session: "example-job-2", Service: publicJobAccount, Scope: exchange.ProjectScopePublic, Projects: []string{privA, privB}, Job: true, Principal: publicJobPrincipal, Instance: podUID}},
		{name: "a session the job entry fixes, the request naming none", token: podToken(fixedJobAccount, podUID), session: "",
			want: exchange.Claims{Session: jobPodSession, Service: fixedJobAccount, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Job: true, Principal: fixedJobPrincipal}},
		{name: "a free session carries the pod uid as Instance", token: podToken(publicJobAccount, "another-pod-uid"), session: "example-job-3",
			want: exchange.Claims{Session: "example-job-3", Service: publicJobAccount, Scope: exchange.ProjectScopePublic, Projects: []string{privA, privB}, Job: true, Principal: publicJobPrincipal, Instance: "another-pod-uid"}},
		{name: "no session named", token: podToken(jobAccount, podUID), session: "", refused: exchange.ErrSessionRequired},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := set.decide(identity.Trade{TokenType: kubernetes.SubjectTokenType, Subject: c.token, Session: c.session, Projects: nil})
			if c.refused != nil {
				if !errors.Is(err, c.refused) {
					t.Fatalf("decide(a pod's trade, %s) = %+v, %v; want %v", c.name, claims, err, c.refused)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(claims, c.want) {
				t.Fatalf("decide(a pod's trade, %s) = %+v, %v; want %+v", c.name, claims, err, c.want)
			}
		})
	}
}

func TestAJobAccountOfSeveralSessionsTradesForTheOneItNames(t *testing.T) {
	const receiver, sender, watcher = "example-probe", "example-probe:sender=1", "example-probe,native"
	set, err := build([]kubernetes.AccountEntry{
		{Account: jobAccount, Job: jobList(t, publicJobs), Session: receiver + ">" + sender + ">" + watcher},
		{Account: fixedJobAccount, Job: jobList(t, project), Session: jobPodSession},
	}, nil, nil, nil)
	if err != nil {
		t.Fatalf("NewSet: %v", err)
	}
	trade := func(session string) (exchange.Claims, error) {
		return set.decide(identity.Trade{TokenType: kubernetes.SubjectTokenType, Subject: podToken(jobAccount, podUID), Session: session})
	}
	for _, session := range []string{receiver, sender, watcher} {
		want := exchange.Claims{Session: session, Service: jobAccount, Scope: exchange.ProjectScopePublic, Projects: []string{privA, privB}, Job: true, Principal: jobPrincipal}
		if claims, err := trade(session); err != nil || !reflect.DeepEqual(claims, want) {
			t.Errorf("decide(a pod's trade for %s) = %+v, %v; want %+v", session, claims, err, want)
		}
	}
	for _, c := range []struct {
		name, session string
		want          error
	}{
		{"a name the list does not hold", "example-probe-other", exchange.ErrSessionMismatch},
		{"a name another entry fixes", jobPodSession, exchange.ErrSessionMismatch},
		{"the whole list as one name", receiver + ">" + sender + ">" + watcher, exchange.ErrSessionMismatch},
		{"no name", "", exchange.ErrSessionNotChosen},
	} {
		claims, err := trade(c.session)
		if !errors.Is(err, c.want) {
			t.Errorf("decide(a pod's trade naming %s) = %+v, %v; want %v", c.name, claims, err, c.want)
			continue
		}
		for _, listed := range []string{receiver, sender, watcher} {
			if !strings.Contains(err.Error(), listed) {
				t.Errorf("the refusal of a trade naming %s reads %q, which does not name the session %s it may ask for", c.name, err, listed)
			}
		}
	}
	wantReserved := []exchange.Reservation{
		{Session: receiver, Principal: jobPrincipal}, {Session: sender, Principal: jobPrincipal},
		{Session: watcher, Principal: jobPrincipal}, {Session: jobPodSession, Principal: fixedJobPrincipal},
	}
	if got := set.Reservations(); !slices.Equal(got, wantReserved) {
		t.Errorf("Reservations = %+v, want %+v: each name of the list is held for its account", got, wantReserved)
	}
}

func TestWorkflowAnswersAJobWorkflowAsItsOwnService(t *testing.T) {
	set := listed(t)
	for _, c := range []struct {
		name    string
		path    string
		session string
		want    exchange.Claims
	}{
		{name: "a public job workflow, the session the request names", path: jobWorkflow, session: "example-run-1",
			want: exchange.Claims{Session: "example-run-1", Service: repository + "/" + jobWorkflow + "@" + ref, Scope: exchange.ProjectScopePublic, Projects: []string{privA, privB}, Job: true, Principal: jobWorkflowPrincipal}},
		{name: "a named job workflow, the session its entry fixes", path: fixedJobWorkflow, session: "",
			want: exchange.Claims{Session: jobRunSession, Service: repository + "/" + fixedJobWorkflow + "@" + ref, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Job: true, Principal: fixedJobWorkflowPrincipal}},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := set.decide(identity.Trade{TokenType: github.SubjectTokenType, Subject: actionsToken(repository, c.path, ref), Session: c.session, Projects: nil})
			if err != nil || !reflect.DeepEqual(claims, c.want) {
				t.Fatalf("decide(a run's trade, %s) = %+v, %v; want %+v", c.name, claims, err, c.want)
			}
		})
	}
}

func TestGoogleAnswersAJobAccountAsItsOwnService(t *testing.T) {
	set := listed(t)
	for _, c := range []struct {
		name    string
		token   map[string]any
		session string
		want    exchange.Claims
	}{
		{name: "a public job machine, the session the request names", token: googleToken(jobMachineAccount, true, "", ""), session: "example-job-machine-1",
			want: exchange.Claims{Session: "example-job-machine-1", Service: jobMachineAccount, Scope: exchange.ProjectScopePublic, Projects: []string{privA, privB}, Job: true, Principal: jobMachinePrincipal, Fleet: jobService}},
		{name: "a named job machine where its entry pins it, the session its entry fixes", token: googleToken(fixedJobMachineAccount, true, cloudProject, instanceName), session: "",
			want: exchange.Claims{Session: jobMachineSession, Service: fixedJobMachineAccount, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Job: true, Principal: fixedJobMachinePrincipal, Fleet: jobService}},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := set.decide(identity.Trade{TokenType: google.SubjectTokenType, Subject: c.token, Session: c.session, Projects: nil})
			if err != nil || !reflect.DeepEqual(claims, c.want) {
				t.Fatalf("decide(a machine's trade, %s) = %+v, %v; want %+v", c.name, claims, err, c.want)
			}
		})
	}
}
