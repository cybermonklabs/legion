# The Claude Code bridge's test data

## The coverage test

`TestEveryModelCallOfALegionLaunchGoesThroughTheCaptureOrRecoveryStaysClosed` (`capture_coverage_test.go`) is the coverage test of the bridge's capture.
It runs against a real Claude Code binary, named by `LEGION_CAPTURE_COVERAGE_CLAUDE`.
With that variable unset, the test is skipped.
It reads no file of this directory; it is described here because its whole harness lives in the package.

`TestALegionResumeKeepsTheRowsClaudeCodesLoaderWalks` uses the same native launch, bridge and capture to read the next model request after resuming hand-written transcripts.
Its literal expectations cover the inclusive 0 and 5000 ms fallback edges, 5001 ms and future candidates, file-order ties both ways, sidechains, missing and unreadable times, an already-walked parent, no checkpoint, the latest descendant of the last row, checkpoint descent, explicit checkpoints, and Legion gap and leaf rows.
Each case compares every conversation marker once, in order, in the request's messages.
The gap-row case also requires the raw request to omit the gap sentence and label, and the request's messages to omit `"legion"`.
`TestTheResumeCoverageRejectsAParentOnlyLoader` runs a stand-in binary through that same bridge and capture.
The stand-in follows parent links alone, so at 5000 ms it sends `LATER, SEND` instead of `Q, A, LOST, REPAIRED, LATER, SEND`; the control must reach that comparison.

An unlisted release keeps replay closed, but under tmux it still gets lost-row repair; resume across a missing parent is measured here only for listed releases.

The test first reads the binary.
The release that `claude --version` prints must be on the coverage list, `coverage-versions.json` in the package directory.
The binary must also hold the list's count of direct calls of its model-client factory: one async function whose first statement takes `apiKey`, `maxRetries`, `model` and `fetchOverride`, called as `name({`.
The scan finds new calls but cannot judge them, so a changed count means reading those callers before the release is listed.

It then runs one case per known model caller.
Each case has its own bridge, run in the test process with Legion's launch command (`claudelaunch.Argv`) and environment (`claudelaunch.Environment`).
Each case also has its own Claude Code configuration and working directory, which the bridge shares, a stand-in Messages provider at `ANTHROPIC_BASE_URL`, a decoy, and an egress witness at `HTTPS_PROXY`.
The witness reads the request line of each HTTPS request through a fixture-only certificate authority that Claude Code trusts through `NODE_EXTRA_CA_CERTS`, and refuses the request.
The cases:

- the main turn, and the continuation after a Bash tool;
- a subagent, and the completion turn its notice starts;
- `/compact`, and the title call of `/rename` with no name;
- a `type: prompt` `UserPromptSubmit` hook;
- a `type: agent` Stop hook;
- the WebFetch summary, of an HTTPS page on loopback (`skipWebFetchPreflight`);
- automatic compaction at `CLAUDE_CODE_AUTO_COMPACT_WINDOW=100000`;
- reactive compaction after a "prompt is too long" refusal;
- the non-streaming fallback, after a stream that goes silent after `message_start`, which Claude Code waits 300 seconds for;
- a listed setting (`CLAUDE_CODE_ENTRYPOINT=remote`), which the capture's start must name, so recovery stays closed;
- a provider switch (`CLAUDE_CODE_USE_BEDROCK=1`), with which no capture starts;
- the global config (`.claude.json`), user settings, project settings, local settings, and the launch's own `--settings` file, each naming the provider's URL as `ANTHROPIC_BASE_URL` while the bridge's environment and each source before it in Claude Code's order name the decoy, so the capture must chain in front of the provider and the `--settings` the bridge passes must win over each of them;
- user settings naming the provider over a global config that names the decoy;
- user settings naming the provider, then user, project and local settings changed while Claude Code runs to name the decoy, turn `CLAUDE_CODE_USE_BEDROCK` on and add a header, with Sends until a request carries that header, so Claude Code has applied the change;
- the bridge's own `--settings` file rewritten while Claude Code runs, once to name the decoy and once to drop the capture's URL and the provider switches, each with a header of its own, as user settings change beside it to turn `CLAUDE_CODE_USE_BEDROCK` on (the second case) and add another header, with Sends until a request carries one of the two headers;
- a gateway login (`enterpriseGateway` in the configuration directory's `.credentials.json`) for a stand-in gateway, stored before Claude Code starts, with which no capture starts and Claude Code turns to the gateway, asking it first for its settings;
- the same login stored while Claude Code runs, after which no call reaches the gateway and each still goes through the capture.

For each case, the test asserts:

- the capture started and names the release;
- the provider received each of the case's calls, each with the launch's own credential;
- the journal holds a response of the capture for each request the provider answered;
- no model call reached the egress witness, and no call reached the decoy;
- neither the journal nor the bridge's log holds the credential or the system prompt that every request body carries.

In the first case it also asserts that, when the Bash tool started, the journal already held the bytes of the response that carried its `tool_use`.

To run it, from `packages/daemon`, with Claude Code installed by bun (as CI's `//.github/scripts:capture_coverage_run` does, `.github/scripts/capture-coverage-run.sh`):

```sh
bun add --cwd "$dir" --exact --no-save @anthropic-ai/claude-code@2.1.311
LEGION_CAPTURE_COVERAGE_CLAUDE="$dir/node_modules/@anthropic-ai/claude-code-linux-x64/claude" \
  go test ./internal/claudebridge/ -run '^TestEveryModelCallOfALegionLaunchGoesThroughTheCaptureOrRecoveryStaysClosed$' -count=1 -timeout 35m -v
```

To run the loader cases alone, and then their parent-only control:

```sh
LEGION_CAPTURE_COVERAGE_CLAUDE="$dir/node_modules/@anthropic-ai/claude-code-linux-x64/claude" \
  go test ./internal/claudebridge/ -run '^TestALegionResumeKeepsTheRowsClaudeCodesLoaderWalks$' -count=1 -timeout 10m -v
LEGION_CAPTURE_COVERAGE_CLAUDE="$dir/node_modules/@anthropic-ai/claude-code-linux-x64/claude" \
  go test ./internal/claudebridge/ -run '^TestTheResumeCoverageRejectsAParentOnlyLoader$' -count=1 -timeout 2m -v
```

The parent-only control needs Python 3; it skips without `LEGION_CAPTURE_COVERAGE_CLAUDE`, so ordinary package runs do not start the stand-in.
The coverage script requires a separate top-level pass event for each native test; a skipped or absent loader result cannot be replaced by the capture test's pass.

It takes several minutes and starts one Claude Code at a time, so run it in CI's `//.github/scripts:capture_coverage_run` or in a build Job, not on a shared machine.
`.github/ci-notes/ci-job-test-x86_64.md#the-claude-code-coverage-run` says when CI runs it.
