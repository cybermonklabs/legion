package kubernetes_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
)

// TestNewRefusesInvalidIssueCreateEntries verifies that kubernetes.New directly refuses any
// AccountEntry marked IssueCreate that lacks a project, lacks a person, carries a job list,
// fixes a session (including a daemon's fixed session), or names a namespace's default account.
func TestNewRefusesInvalidIssueCreateEntries(t *testing.T) {
	const controllerAccount = "system:serviceaccount:example-ns:example-controller"
	for _, tc := range []struct {
		name  string
		entry kubernetes.AccountEntry
	}{
		{
			name:  "namespace default account",
			entry: kubernetes.AccountEntry{Account: "system:serviceaccount:example-ns:default", Project: project, Person: person, IssueCreate: true},
		},
		{
			name:  "shared public-session entry with no project",
			entry: kubernetes.AccountEntry{Account: controllerAccount, Person: person, IssueCreate: true},
		},
		{
			name:  "personless entry with no project and no person",
			entry: kubernetes.AccountEntry{Account: controllerAccount, IssueCreate: true},
		},
		{
			name:  "project without person",
			entry: kubernetes.AccountEntry{Account: controllerAccount, Project: project, IssueCreate: true},
		},
		{
			name:  "job entry",
			entry: kubernetes.AccountEntry{Account: controllerAccount, Job: jobList(t, project), IssueCreate: true},
		},
		{
			name:  "fixed session",
			entry: kubernetes.AccountEntry{Account: controllerAccount, Project: project, Person: person, Session: "fixed-controller", IssueCreate: true},
		},
		{
			name:  "daemon fixed session",
			entry: kubernetes.AccountEntry{Account: controllerAccount, Project: project, Person: person, Session: fixedSession, IssueCreate: true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := kubernetes.New(kubernetes.Config{Accounts: []kubernetes.AccountEntry{tc.entry}})
			if err == nil {
				t.Fatalf("kubernetes.New(%s) = %v, want refusal", tc.name, p)
			}
			if !strings.Contains(err.Error(), tc.entry.Account) {
				t.Errorf("kubernetes.New(%s) refused with %q, which does not name %q", tc.name, err, tc.entry.Account)
			}
		})
	}
}

// TestPodPropagatesIssueCreateWithDynamicSessions verifies that a marked controller account entry
// sets exchange.Claims.IssueCreate while preserving dynamic session resolution and pod Instance
// binding across resume and fresh-session replacement, and never grants LegionStatus or lets a
// caller claim a daemon session.
func TestPodPropagatesIssueCreateWithDynamicSessions(t *testing.T) {
	const controllerAccount = "system:serviceaccount:example-ns:example-controller"
	controllerPrincipal := kubernetes.Principal(controllerAccount)
	p, err := kubernetes.New(kubernetes.Config{
		Accounts: []kubernetes.AccountEntry{
			{Account: controllerAccount, Project: project, Person: person, IssueCreate: true},
			{Account: workerAccount, Project: project, Person: person},
		},
	})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}

	// Resume across two pods under one session, then fresh-session replacement on a third pod.
	for _, step := range []struct {
		name, uid, session string
	}{
		{"initial controller session", "pod-uid-ctrl-1", "ses_ctrl_initial"},
		{"resumed controller session on replacement pod", "pod-uid-ctrl-2", "ses_ctrl_initial"},
		{"fresh replacement session on new pod", "pod-uid-ctrl-3", "ses_ctrl_replacement"},
	} {
		t.Run(step.name, func(t *testing.T) {
			if err := p.Registration(controllerAccount, step.uid, step.session); err != nil {
				t.Fatalf("Registration(%s): %v", step.name, err)
			}
			got, err := decide(p, podToken(controllerAccount, step.uid), step.session, nil)
			want := exchange.Claims{
				Session:     step.session,
				Person:      person,
				Scope:       exchange.ProjectScopeNamed,
				Projects:    []string{project},
				IssueCreate: true,
				Principal:   controllerPrincipal,
				Instance:    step.uid,
			}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("decide(%s) = %+v, %v; want %+v", step.name, got, err, want)
			}
		})
	}

	// Dynamic session rules remain enforced: empty session and daemon sessions are refused.
	if _, err := decide(p, podToken(controllerAccount, podUID), "", nil); !errors.Is(err, exchange.ErrSessionRequired) {
		t.Errorf("decide with empty session = %v, want ErrSessionRequired", err)
	}
	if _, err := decide(p, podToken(controllerAccount, podUID), fixedSession, nil); !errors.Is(err, exchange.ErrSessionInvalid) {
		t.Errorf("decide with daemon session = %v, want ErrSessionInvalid", err)
	}
	if err := p.Registration(controllerAccount, podUID, fixedSession); !errors.Is(err, exchange.ErrSessionInvalid) {
		t.Errorf("Registration with daemon session = %v, want ErrSessionInvalid", err)
	}

	// Unmarked account for the same project gets IssueCreate == false.
	got, err := decide(p, podToken(workerAccount, podUID), "ses_worker_1", nil)
	if err != nil {
		t.Fatalf("decide(unmarked worker): %v", err)
	}
	if got.IssueCreate {
		t.Errorf("unmarked worker claims.IssueCreate = true, want false")
	}
}
