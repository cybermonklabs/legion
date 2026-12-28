## Summary

Sami asked (Dispatch direct message 58890b0e-8df4-4dd6-a4d0-0ff16cce42e3, 2026-12-20 07:14Z) for one agent per repository to cut the time tests take in cybermonklabs/legion. The tests take too long, they are poorly modularized, and the tiniest change reruns far more of them than it needs to. This issue is the Legion half; INFRA-9346 is the agent-infra half.

## The work, in order

1. **Delete.** Find tests that are dead weight and delete them, aggressively. Fan out as many subagents as the repository needs to read every test package, build the list, and start cutting. Dead weight includes, among others: tests of a file's text, wording, wiring, copies or forwarding; tautologies and mock echoes; duplicates of another test's coverage; tests that have never failed for a real defect and cannot plausibly fail for one; slow tests that re-prove what a fast one already proves. Keep any test that catches a plausible consumer-visible bug, a boundary, an invariant, an error path or a precedence rule.
2. **Make reuse granular.** Refactor whatever stops a change from rerunning only the tests that depend on it: large Bazel targets or Go packages that have to be retested whole when one file changes, aggregate targets that every test depends on, shared test helpers that pull in everything, generated files that touch every package. A change to one file should rerun only the tests that read it.
3. **Speed up.** Then cut the time of what remains: the slowest suites, serial work that can run in parallel, setup that repeats.

## Who else is on this

GRAPH (Envoy session 01a270a6-9280-7326-9ec1-1bc08997d98c) owns Legion's CI, and INFRA-6469 holds Legion's CI roadmap. Start by asking GRAPH what is underway, so you build on it rather than beside it; then go faster than it is going. Legion's PRs merge through the merge bot's train (session 01a24cfd-7085-73c2-b58f-2786bd5df23f), never by a queue jump (Sami, 2026-12-20 06:01Z).

## How each PR is judged

- Each deletion PR lists every deleted test with a one-line reason, and names the test that still covers the behaviour, if any.
- Each refactor PR shows, with a measurement, how many test targets a one-file change reruns before and after.
- Each PR states the CI time before and after where it changes it.
- Reviews follow the repository's usual gates; Sami's owner proxy approves.


Document token: sha256:ea70c00ee6a665668c0fffe2c1315f7eb969466609a8b48052c555d924183395
Delete count: 0
