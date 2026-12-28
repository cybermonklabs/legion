package oauthwire_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestAWorkflowPathIsWhatTheRunsRepositoryAndRefLeave(t *testing.T) {
	const repository = "example-org/example-repo"
	for _, row := range []struct {
		name, workflowRef, ref, path string
		ok                           bool
	}{
		{name: "a plain path on a plain branch", workflowRef: repository + "/.github/workflows/ci-results.yaml@refs/heads/legion/ACME-1",
			ref: "refs/heads/legion/ACME-1", path: ".github/workflows/ci-results.yaml", ok: true},
		{name: "a workflow file whose name holds an @", workflowRef: repository + "/.github/workflows/ci@probe.yaml@refs/heads/legion/ACME-1",
			ref: "refs/heads/legion/ACME-1", path: ".github/workflows/ci@probe.yaml", ok: true},
		{name: "a branch whose name holds an @", workflowRef: repository + "/.github/workflows/ci-results.yaml@refs/heads/legion/a@b",
			ref: "refs/heads/legion/a@b", path: ".github/workflows/ci-results.yaml", ok: true},
		{name: "both at one time", workflowRef: repository + "/.github/workflows/ci@probe.yaml@refs/heads/legion/a@b",
			ref: "refs/heads/legion/a@b", path: ".github/workflows/ci@probe.yaml", ok: true},
		{name: "a workflow_ref that ends in another ref", workflowRef: repository + "/.github/workflows/ci-results.yaml@refs/heads/main",
			ref: "refs/heads/legion/ACME-1"},
		{name: "a workflow_ref under another repository", workflowRef: "example-org/other-repo/.github/workflows/ci-results.yaml@refs/heads/main",
			ref: "refs/heads/main"},
		{name: "a workflow_ref under a repository whose name starts with the run's", workflowRef: repository + "-two/.github/workflows/ci-results.yaml@refs/heads/main",
			ref: "refs/heads/main"},
		{name: "a workflow_ref with no path", workflowRef: repository + "/@refs/heads/main", ref: "refs/heads/main"},
		{name: "a workflow_ref with no ref", workflowRef: repository + "/.github/workflows/ci-results.yaml", ref: "refs/heads/main"},
	} {
		t.Run(row.name, func(t *testing.T) {
			path, ok := oauthwire.WorkflowPath(row.workflowRef, repository, row.ref)
			if path != row.path || ok != row.ok {
				t.Fatalf("WorkflowPath(%q, %q, %q) = %q, %t; want %q, %t", row.workflowRef, repository, row.ref, path, ok, row.path, row.ok)
			}
		})
	}
}

func TestAJobWorkflowPathEndsAtTheLastBranchMark(t *testing.T) {
	const repository = "example-org/example-repo"
	for _, row := range []struct {
		name, jobWorkflowRef, path string
		ok                         bool
	}{
		{name: "a plain path at the default branch", jobWorkflowRef: repository + "/.github/workflows/ci-results.yaml@refs/heads/main",
			path: ".github/workflows/ci-results.yaml", ok: true},
		{name: "a workflow file whose name holds an @", jobWorkflowRef: repository + "/.github/workflows/ci@probe.yaml@refs/heads/main",
			path: ".github/workflows/ci@probe.yaml", ok: true},
		{name: "a workflow file whose name holds @refs/heads/", jobWorkflowRef: repository + "/.github/workflows/a@refs/heads/b.yaml@refs/heads/main",
			path: ".github/workflows/a@refs/heads/b.yaml", ok: true},
		{name: "a branch whose name holds an @", jobWorkflowRef: repository + "/.github/workflows/ci-results.yaml@refs/heads/a@b",
			path: ".github/workflows/ci-results.yaml", ok: true},
		{name: "a workflow at a commit", jobWorkflowRef: repository + "/.github/workflows/ci-results.yaml@0123456789abcdef0123456789abcdef01234567"},
		{name: "a workflow at a tag", jobWorkflowRef: repository + "/.github/workflows/ci-results.yaml@refs/tags/v1"},
		{name: "a workflow under another repository", jobWorkflowRef: "example-org/other-repo/.github/workflows/ci-results.yaml@refs/heads/main"},
		{name: "a workflow under a repository whose name starts with the run's", jobWorkflowRef: repository + "-two/.github/workflows/ci-results.yaml@refs/heads/main"},
		{name: "no path", jobWorkflowRef: repository + "/@refs/heads/main"},
		{name: "no branch's name", jobWorkflowRef: repository + "/.github/workflows/ci-results.yaml@refs/heads/"},
		{name: "no ref", jobWorkflowRef: repository + "/.github/workflows/ci-results.yaml"},
	} {
		t.Run(row.name, func(t *testing.T) {
			path, ok := oauthwire.JobWorkflowPath(row.jobWorkflowRef, repository)
			if path != row.path || ok != row.ok {
				t.Fatalf("JobWorkflowPath(%q, %q) = %q, %t; want %q, %t", row.jobWorkflowRef, repository, path, ok, row.path, row.ok)
			}
		})
	}
}

func TestARunCarriesTheJobsWorkflowAtTheCommitThatRan(t *testing.T) {
	const (
		repository = "example-org/example-repo"
		tested     = "0123456789abcdef0123456789abcdef01234567"
		ran        = "89abcdef0123456789abcdef0123456789abcdef"
	)
	run := oauthwire.CIRun{
		Repository: repository, WorkflowRef: repository + "/.github/workflows/ci-results.yaml@refs/heads/main", JobWorkflowSHA: ran,
		Ref: "refs/heads/legion/ACME-1", SHA: tested, EventName: "push", RunID: "7", RunAttempt: "1",
		RunnerEnvironment: "github-hosted", CheckRunID: "97",
	}
	read, err := oauthwire.ParseCIRun(run)
	want := oauthwire.Run{
		Repository: repository, WorkflowRef: run.WorkflowRef, JobWorkflowSHA: ran, Ref: run.Ref, SHA: tested,
		EventName: "push", RunnerEnvironment: "github-hosted", Workflow: ".github/workflows/ci-results.yaml",
		ID: 7, Attempt: 1, CheckRun: 97,
	}
	if err != nil || read != want {
		t.Fatalf("ParseCIRun(a branch's run of the default branch's workflow) = %+v, %v; want %+v", read, err, want)
	}
	for name, sha := range map[string]string{"no job_workflow_sha": "", "a short job_workflow_sha": ran[:7], "an upper-case job_workflow_sha": "89ABCDEF0123456789ABCDEF0123456789ABCDEF"} {
		spoiled := run
		spoiled.JobWorkflowSHA = sha
		if _, err := oauthwire.ParseCIRun(spoiled); err == nil || !strings.Contains(err.Error(), "job_workflow_sha claim is not 40 lowercase hex characters") {
			t.Errorf("ParseCIRun(a run with %s) = %v, want a refusal naming job_workflow_sha", name, err)
		}
	}
	atCommit := run
	atCommit.WorkflowRef = repository + "/.github/workflows/ci-results.yaml@" + ran
	if _, err := oauthwire.ParseCIRun(atCommit); err == nil || !strings.Contains(err.Error(), "job_workflow_ref claim") {
		t.Errorf("ParseCIRun(a run whose job's workflow is at a commit) = %v, want a refusal naming job_workflow_ref", err)
	}
}

// A run of a SHA-256 repository names the commit it tested and the commit of its job's workflow
// file by 64 digits: ParseCIRun reads both as the run's, and still refuses one digit fewer.
func TestARunAtASHA256CommitCarriesItsSHA(t *testing.T) {
	const (
		repository = "example-org/example-repo"
		tested     = "4a6c0d2b9e8f71356b0a2c4e6f8d1a3b5c7e9f0a2b4c6d8e0f1a3b5c7d9e1f23"
		ran        = "5b7d1e3c0f9a82467c1b3d5f7a9e2b4c6d8f0a1b3c5d7e9f1a2b4c6d8e0f2a34"
	)
	run := oauthwire.CIRun{
		Repository: repository, WorkflowRef: repository + "/.github/workflows/ci-results.yaml@refs/heads/main", JobWorkflowSHA: ran,
		Ref: "refs/heads/main", SHA: tested, EventName: "push", RunID: "7", RunAttempt: "1",
		RunnerEnvironment: "github-hosted", CheckRunID: "97",
	}
	read, err := oauthwire.ParseCIRun(run)
	if err != nil || read.SHA != tested || read.JobWorkflowSHA != ran {
		t.Fatalf("ParseCIRun(a run at 64-digit commits) = %+v, %v; want the sha %s and the job_workflow_sha %s", read, err, tested, ran)
	}
	short := run
	short.SHA = tested[:63]
	if _, err := oauthwire.ParseCIRun(short); err == nil || !strings.Contains(err.Error(), "sha claim") {
		t.Errorf("ParseCIRun(a run whose sha has 63 digits) = %v, want a refusal naming the sha claim", err)
	}
}
