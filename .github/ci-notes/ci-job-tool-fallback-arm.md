# Notes for the tool-fallback-arm targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from tool-fallback-arm.
A value's own arithmetic stays beside the value.

[Source context for “The tool fallback proof: what it drives, what it only reasons about, and how to read it when it is red” copied from ci.md](ci.md#the-tool-fallback-proof-what-it-drives-what-it-only-reasons-about-and-how-to-read-it-when-it-is-red)

## The arm64 half of the tool fallback proof

The same two halves of the Bun install, proved again on an arm64 runner, by `//.github/ci/jobs:tool_fallback_arm_test`.
.github/actions/setup-bun's third step selects a row from `uname -m` — `bun-linux-aarch64` there — and reads .github/ci-tools.yaml through .github/scripts/ci-tools.sh, which needs python3 with PyYAML.
What this half adds is the install from npm when the release asset serves nothing, which nothing else drives on arm64 and which the arm64 leg of .github/workflows/release-envoy-listener.yaml would otherwise meet first, on a push to main and so only after a merge.
It proves both halves: the healthy path, where the release asset serves Bun and the action's fourth step holds it to the aarch64 row, and the npm path, under the fault the x86-64 proof uses, where the release hosts answer nothing and the second source serves the same binary.
Each half ends in a reading of what the runner holds: the machine, the version, the path, the row's own pins, and what ci_tools_verify reads that binary as against the row.
The npm half says which source served it as well, because neither the version nor the digest can: the release asset and the npm package are one binary by design, so a run where the release host answered after all would read exactly as a run where npm served.
What says it is the fault proxy's own 504 for github.com after the probe, the refusal that sent the install to its second source.
The stand-in of oven-sh/setup-bun reads no Actions cache (.github/ci-notes/ci.md#the-tool-fallback-proof-what-it-drives-what-it-only-reasons-about-and-how-to-read-it-when-it-is-red), and the npm half takes ~/.bun/bin away before its install all the same, so no Bun the healthy half left behind satisfies it.
After the Bun halves it proves the other arm64 rows the same way: crane-aarch64, changie-aarch64, mise-aarch64, jj-aarch64 and elan-aarch64, each installed once from its release asset and once under the fault, where each must read its ghcr copy and each install's own 504 is read after a probe of its own.
`setup-bazel`'s arm64 rows (bazelisk-aarch64, bazel-aarch64 and bazel-diff-aarch64) are proved the same way by the steps of tool-fallback-arm-bazel, the second job the target runs, with a RUNNER_TEMP and a HOME of its own, as a second runner had.
