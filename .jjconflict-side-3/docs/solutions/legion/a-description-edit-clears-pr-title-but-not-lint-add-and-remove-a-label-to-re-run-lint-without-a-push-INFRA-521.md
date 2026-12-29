---
title: "A description edit clears PR Title but not CI's ci-ok: add and remove a no-op label to re-run CI without a push"
category: legion
tags:
  - public-repository
  - check-pr-text
  - pr-body
  - github-actions
date: 2026-10-27
status: active
module: .github/workflows
related_issues:
  - "INFRA-521"
  - "sjawhar/legion#2313"
---

# A description edit clears PR Title but not CI's ci-ok: add and remove a no-op label to re-run CI without a push

Extends docs/solutions/legion/the-private-names-check-reads-each-events-frozen-body-fix-the-text-then-push-and-lint-a-handoff-before-its-trailered-commit-LEGION-781.md.

- ci.yaml's required `pr-title` job runs `check-pr-text.sh` on the `pull_request` events ci.yaml
  runs on (`opened`, `reopened`, `synchronize`, `ready_for_review`, `labeled` and `unlabeled`),
  and ci.yaml's `ci-ok` needs that job. A description edit (`edited`) starts only `PR Title`
  (`pr-title.yaml`), which posts a `pr-title` check run of its own. So after fixing description
  text, `PR Title` goes green, and ci.yaml's failed `pr-title` and the `ci-ok` that judged it stay
  red at that head.
- To re-run CI with the corrected text when there is nothing to push, add a label that means
  nothing, such as `ci-refresh`, then remove it (`gh pr edit <number> --add-label ci-refresh`,
  then `gh pr edit <number> --remove-label ci-refresh`). On a pull request that is not a draft,
  each labeled and unlabeled event runs ci.yaml's cheap checks at the same head as a push does
  (`gate`, `targets`, `pr-title`, and `build` and the test legs where the gate decides `check`) and
  `ci-ok`, and `check-pr-text.sh` reads the title and body as the pull request has them when it
  runs, not the event's copy. Bazel's remote cache answers the builds and the passed tests of the
  push's run.
- Do not close and reopen the pull request or mark it a draft to re-run CI: Legion reads a close as
  closed unmerged, and Legion's mergers read the draft state.
- A re-run of a failed job replays the old event and its merge commit, so it also cannot pick up a
  fix that landed on the base since the run started; a label event starts a new run.

## Evidence

- `.github/workflows/ci.yaml`: `on.pull_request.types` lists `labeled` and `unlabeled`, and
  `ci-ok` needs `pr-title`. `.github/workflows/pr-title.yaml` runs on `edited` alone.
- `.github/scripts/ci-targets/gate.test.sh`, the cases "another label added" and "another label
  removed": a `ci-refresh` labeled or unlabeled event decides `check` and posts `ci-ok`.
- `.github/scripts/check-pr-text.sh`, its header: the title, body and branch name are the pull
  request's as it has them now, not the payload's.
- sjawhar/legion#2313: the first description named a private host, and was corrected 21 minutes
  later. The `Tests` run at 357138e7 (40441476636) still failed `lint` on `body:20`, since the
  edit started only `PR Title`.
