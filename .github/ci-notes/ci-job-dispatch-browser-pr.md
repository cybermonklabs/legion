# Notes for the dispatch-browser-pr job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `dispatch-browser-pr` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## dispatch_browser_pr: The browser suite's pull-request lane shares the browser reads

The dispatch-browser-pr job calls the same workflow as dispatch-browser with the `pull-request`
lane: the same jobs over fewer projects and rows. Both gates start with browser_gate in
.github/scripts/ci_job_reads.py; the full gate also names packages/envoy/internal/cipher/store/**.
Each has its own generated `!` patterns and listed block. The ordinary pull-request lane has no
hold term and does not run beside a selected full lane
(.github/ci-notes/ci.md#the-browser-suites-two-selections-one-per-lane).

