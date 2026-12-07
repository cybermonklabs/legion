// Package selection decides which workflow runs, jobs, matrix legs and concurrency groups a
// workload starts for each event of a capacity replay, and proves each recorded run's workflow
// revision from captured sources.
//
// It reads workflows, the provenance record and the selection input as data and runs no workflow
// code, no filter generator and no program: an expression evaluator (Evaluate, Condition) reads
// `if:`, `name:`, `outputs:`, `concurrency:` and `strategy` over the event's contexts and the
// status functions, a value the record does not hold for an event makes the job that reads it
// incomplete by name, and git's answers come through Repository, which the collector's
// SelectionGit gives over a clone with no transport.
//
// Provenance (Prove) keeps a run's four revisions apart: the workflow revision GitHub ran, the
// execution tree, the pull request head and the event base, each from a named source: head_sha for
// push, merge_group, workflow_dispatch, schedule, workflow_run and delete; for pull request events
// the run's referenced-workflows entry of the event's ref, the checkout lines of one of its jobs, a
// sibling run of the same event, and else a proof across every possible base (ProveBound) that is
// content_proven or selection_determined and names no commit. A run no source proves is incomplete
// with its reason and is never read from the head's or today's workflow.
//
// The selection input (BuildSelectionInput) holds each generator run of ci.yaml's changes job
// whole, keyed by the need it answers; the changes job is modeled step by step over the run's
// <out>, $GITHUB_OUTPUT and the event's changed paths.
package selection
