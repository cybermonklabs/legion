# Notes for the claude-envoy job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `claude-envoy` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## claude_envoy: tests/envoy-channel-server.test.ts holds the marketplace

tests/envoy-channel-server.test.ts holds the marketplace entry to this package's
own name, to no `version` of its own, and to a source range that leaves out the
0.0.0 placeholder and admits the first release. No step of the tooling-checks job runs that
test, so the entry is this job's alone.
The same test holds the Codex marketplace entry to the Codex package's name and
range.

## The Claude Envoy frozen Bun install budget

In the seven days ending 2026-12-03 at 04:30:20 UTC, the [slowest successful Bun install](https://github.com/cybermonklabs/legion/actions/runs/46971203955/job/143792159756) took 86.83 s.
The [longest measured remainder](https://github.com/cybermonklabs/legion/actions/runs/46735161915/job/142958587361) was 445 s outside the old Zsh and Bun steps.
In the throttled registry control, Bun kept complete archives but started an incomplete archive again from byte zero.
In the [controls for pull request #6900](https://github.com/cybermonklabs/legion/pull/6900), a slow install failed twice with a 40 s limit and passed with a 90 s limit.
A separate control showed that the 90 s limit still cuts a stalled install and lets it retry.
The 12-minute job limit fits the measured remainder, the 60 s Zsh limit, and both 90 s Bun attempts with their 5 s kill grace.
The remaining 25 s is not a limit on an individual Docker pull.

