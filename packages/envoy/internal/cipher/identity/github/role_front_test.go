package github_test

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/github"
	"github.com/sjawhar/envoy/rolefront"
)

func TestUnderAnEnforcingFrontARunsTokenWithNoSubjectTradesNothing(t *testing.T) {
	front, err := rolefront.Enforce("access-broker-{role}@example.com", "wp-")
	if err != nil {
		t.Fatalf("rolefront.Enforce: %v", err)
	}
	entries := []github.WorkflowEntry{{Repository: repository, Workflow: workflow, Ref: ref, Project: project, Person: person}}
	enforced, err := github.New(github.Config{Workflows: entries, RoleFront: front})
	if err != nil {
		t.Fatalf("github.New: %v", err)
	}
	off, err := github.New(github.Config{Workflows: entries})
	if err != nil {
		t.Fatalf("github.New: %v", err)
	}
	decide := func(p *github.Provider, token map[string]any) error {
		_, err := p.Decide(identity.Trade{TokenType: github.SubjectTokenType, Subject: token, Session: "release-bot"})
		return err
	}
	nameless := workflowToken(repository, runRef(workflow), runRef(workflow), ref)
	if err := decide(enforced, nameless); !errors.Is(err, identity.ErrNoSubject) {
		t.Errorf("Decide(a run's token with no sub), the front enforcing = %v, want %v", err, identity.ErrNoSubject)
	}
	named := workflowToken(repository, runRef(workflow), runRef(workflow), ref)
	named["sub"] = "repo:" + repository + ":ref:" + ref
	if err := decide(enforced, named); err != nil {
		t.Errorf("Decide(a run's token with its sub), the front enforcing = %v, want a decision", err)
	}
	if err := decide(off, nameless); err != nil {
		t.Errorf("Decide(a run's token with no sub), the front off = %v, want a decision as today", err)
	}
}
