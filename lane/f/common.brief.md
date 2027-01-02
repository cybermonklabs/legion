# Rules for every helper of INFRA-10462 (repository cybermonklabs/legion)

- Read first: the root AGENTS.md, packages/envoy/AGENTS.md, packages/envoy/cmd/dispatch/AGENTS.md where you touch it, docs/testing.md, CONTRIBUTING.md (changelog fragments), and the guides they name for your change. Then skill://test-driven-development, and skill://writing-skills if you touch a skill.
- Your worktree is yours alone. It is a sparse git worktree of one shared clone: `git add --sparse`, `git mv --sparse`, `git rm --sparse`. Never `git commit -a` with files missing from the checkout. Edit no other worktree under /legion/scratch/tmp/i10462.
- New worktree: `git -C /legion/scratch/tmp/i10462/clone1 worktree add --detach /legion/scratch/tmp/i10462/<name> <commit>`. `node_modules` stand in /legion/scratch/tmp/i10462/c-onmain.
- Newest main: `cd /legion/scratch/tmp/i10462 && bash tools/qfetch.sh +main:refs/h/main && git --git-dir=qf.git rev-parse refs/h/main`. Its objects are visible in every worktree. main moves fast; take a main that holds 387392c870d5 or later.
- No code comments except what tools/uncomment keeps (exported Go doc comments, tool directives). A comment never restates the code, narrates the change, or quotes a Dispatch issue. No Dispatch key in code or docs. No private infrastructure names (the repository is public). One sentence per line in guides.
- A Go file or import added or removed needs its BUILD.bazel line in Gazelle's order. Envoy's Go tests need `-tags testhooks`. An API change needs its OpenAPI documents (`GOWORK=off GOFLAGS=-mod=readonly GOMEMLIMIT=2500MiB nice go run -p 2 -tags testhooks ./cmd/dispatch openapi` in packages/envoy, about 9 minutes). A changelog fragment carries `custom: Issue: INFRA-10462` and stands in `packages/<pkg>/.changes/unreleased/`.
- The pod is shared: 16 GiB, often under 6 free, and slow. One small build or test at a time, never a whole module. Single Go tests: `GOWORK=off GOFLAGS=-mod=readonly GOMEMLIMIT=2500MiB nice -n 10 go test -p 2 -tags testhooks -run '^TestName$' ./internal/...` in packages/envoy, with `DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"` for tests with a database. Everything else runs on the cluster.
- Cluster: commit with `git -c core.hooksPath=/dev/null commit` and the trailers `Omp-Session: 01a2c9fb-b466-73d9-a41e-8035ff8c9369` and `Legion-Role: implementer`; push your own branch (force is fine, it has no pull request) with `timeout 900 git push -f https://github.com/cybermonklabs/legion <sha>:refs/heads/<branch>`; then from /legion/scratch/tmp/i10462 `bash tools/runhead.sh <full sha> <branch> <labels file> <log>`, paths relative to that directory, as an async bash with `timeout: 0`, and `wait` for it. One run at a time.
  `python3 tools/labels.py <worktree> <package dirs…>` and `python3 tools/parts.py <worktree> routes rest access …` list the labels: take both for the packages under api/tests. One label that is a test_suite or that does not exist refuses the whole run.
  A pass is the line `Executed N out of N tests: N tests pass`. "0 failed" alone is none. `python3 tools/reds.py <log>` shows the failures, but no time-out, build fault or broken time cap.
- Keep command output small (`| cut -c1-200 | head`).
- Write nothing to GitHub beside your branch and nothing to Dispatch. Open no pull request. If your assignment needs CI status, read the assigned head's checks once and report running ones as running. Do not wait for or poll CI, never `gh run watch` or `gh pr checks --watch`, no sleep loops.
- Each new or changed test must fail when the rule that it holds is broken: break it, see it red, undo it, and name the break in your report.
- Report: the head commit and branch; what changed, in the words of a user or an operator; each test with its break; each run with its `Executed` line and commit; what is not proven; what you found wrong in this brief.

The last rule (INFRA-10465, dispatch://INFRA-2946/comment/cc94bcf3-b817-4104-bb41-985cbe3f3668):
- A final list needs no file in routes/v2/refusalfaults/ for a limit or an offset.
- A condition of our own on a final route never says INVALID_QUERY or INVALID_JSON: it is INVALID_INPUT with the name of the member. The shared layers keep their codes (INVALID_LIMIT and the others) for now.
- Before a caller moves to a final address, look which codes it acts on, above all where it sends the request again in a simpler form. Such a caller reads the old code and INVALID_INPUT both. Name in the description the callers that you looked at and what they act on.

## Refusal codes of a case of a final address (INFRA-10465 and INFRA-10470, dispatch://INFRA-2946/comment/dc7f8564-d37c-4e3c-8233-5dc991c52af1; architect, 1 January 15:33Z)
For GET /events, GET /search and GET /priorities:
- Each case answers the codes of the shared set from its first day. Give a case no file in `routes/v2/refusalfaults/` under the name of its old address, even where the test still lets one pass.
- Build nothing of our own that picks between the old and the new code. INFRA-10465's next pull request brings one way for all: a code names the one that stands for it at a final address, and the writer of the refusal picks by the address that was called. We then add that name for each code of our cases.
- A case that is ready before that can land. No program moves to it until its codes are right.

## Names of split tests since main 619f35e8 (#20989)
A test with parts is `<test>_shard_1`, `_shard_2` and so on; the plain name is a suite, and the launcher refuses the WHOLE run for one. Take labels from `python3 tools/targets.py <worktree> <sha> <package>...`: it names what the commit has. For one case by name give `<test>_shard_1` with -test.run.
