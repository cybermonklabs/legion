# Brief: fix the failing tests of packages/envoy/internal/dispatch/api (race-api legs) at #4180

Read `/legion/scratch/tmp/i1253-prep/brief-ci-ba61.md` first, whole: the checkout, the commands you
must not run (no go build, go test, go vet, bun or browser runs in the pod; `gofmt -l` is fine),
how to decide, and the report shape. The checkout's HEAD is now later than that brief says; read
`git log --oneline -15` for this round's commits.

## What failed

CI run 47515023799 at #4180's head `ba616bd7bd` ran the `envoy-go-race-api` lane on this pull
request for the first time (its `lane:` label was added this round), so these tests of `main` and
of this pull request ran against this pull request's code for the first time in CI. 52 top-level
tests failed or hung. Logs (escape sequences stripped):
`/legion/scratch/tmp/i1253-prep/ci-ba61/145660316279.log` (leg 1, timed out),
`145660316230.log` (leg 2), `145660316277.log` (leg 3). The first messages of each failing test are
in `/legion/scratch/tmp/i1253-prep/ci-ba61/race-api-msgs.txt`; a test with no message there printed
its failure elsewhere: grep its name in the three logs.

Since then this round already fixed `TestBacklinkCountEqualsTodaysStatement` and
`TestIssueReadAnswerUnchangedInEveryForm` (commit f027bfae8c): leave them.

## What is known about this pull request (INFRA-1253's approved spec; read it with
`dispatch doc-read --issue INFRA-1253 --artifact spec`, read-only)

- An issue created through the API is born converted: its spec, plan and Verification are query
  documents stored in the issue's tree, edited in the issue's room. A converted document's
  versions do not write `artifact_versions.markdown` or `document_blocks` rows the way an
  unconverted one does (find what they write instead).
- An issue is born with two `artifact.digest` events (its spec and its decisions query), so the
  issue's event sequence after creation is 3, not 1 (R14).
- A spec's approval covers the digest of the spec query's record (R14/R15): a version whose record
  is unchanged keeps the approval standing (`approval_current`), and no synthetic carried review
  row is written. A version whose record changes stales the approval.
- The store admits a node reserved for its author (`visibility 'author'`) on five kinds only:
  constraint, lens, lens_block, risk and interaction (`refs/visibility.go:221-225`,
  `graphstore.CheckVisibilityAdmitted`).
- The lexical document arm of search reads `node_search` and answers the node that matched (R17).

## How to decide each test

- Read the test, find the line that fails and why, then classify it:
  1. this pull request's code is wrong (a product defect, including a feature `main` added that this
     pull request's code paths lost or do not carry, for example on a converted issue): fix the
     code;
  2. the test assumes a fact this pull request's approved spec changed (one of the facts above, or
     another requirement you cite by its words): change the test's setup or expectation so it
     tests the same property under this pull request's design, keep every assertion that still
     applies, never make it pass by deleting what it proves, and say which requirement and why.
     Where no form of the test can keep its purpose under this design, do not delete it: report it
     to the orchestrator as a decision for the architect, with the requirement and the test's
     purpose.
- A hang (a test that ran for many minutes) is a defect until shown otherwise: find what it waits
  on.
- Product files are shared: before you edit a non-test file, run `git status --short -- <file>`;
  if it is already modified and you did not modify it, another worker owns it: put the change you
  need in your report instead of editing.

## Report

As the first brief says, plus, for each test of your list: its cause (file:line on both sides), its
class (1 or 2, or a decision), and the exact tests to run (package and names).
