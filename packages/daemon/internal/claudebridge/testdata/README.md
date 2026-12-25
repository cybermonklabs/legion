# The Claude Code bridge's test data

## The coverage test

`TestEveryModelCallOfALegionLaunchGoesThroughTheCaptureOrRecoveryStaysClosed` (`capture_coverage_test.go`) is the coverage test of the bridge's capture.
It runs against a real Claude Code binary, named by `LEGION_CAPTURE_COVERAGE_CLAUDE`.
With that variable unset, the test is skipped.
It reads no file of this directory; it is described here because its whole harness lives in the package.

`TestALegionResumeKeepsTheRowsClaudeCodesLoaderWalks` uses the same native launch, bridge and capture to read the next model request after resuming hand-written transcripts.
Its literal expectations cover the inclusive 0 and 5000 ms fallback edges, 5001 ms and future candidates, file-order ties both ways, sidechains, missing and unreadable times, a leaf with no time whose parent the file holds, a step back from a row on the chain with no time or one that does not parse, a parent with no time on the chain, an already-walked parent, no checkpoint, the latest descendant of the last row, checkpoint descent, explicit checkpoints, a withdrawn explicit checkpoint at the file's end, no checkpoint with a row whose time does not parse, is empty, or is missing among the descendants of the last row, no checkpoint with only rows of no time, or of an empty one, below the last row, two rows below the last row whose times sort one way as strings and the other as times, no checkpoint with a row whose time does not parse off its chain, no checkpoint with a `fork_briefing` attachment of the newest time below the last row, off its chain or last in the file, a `fork_briefing` attachment after an explicit checkpoint, no checkpoint with the last row's uuid written before on a line of the newest time, a lost turn below a later Send of each time form beside a newer conversation, as restored, as it would stand had no row been lost, and repaired with no last-prompt row or with Legion's naming the turn's answer or the newer answer, the same with a later Send whose time parses after Claude Code's last-prompt row naming the answer before the turn, repaired with no last-prompt row or with Legion's naming that answer, explicit or not, and Legion gap and leaf rows.
A case that expects Claude Code's exit fails, where Claude Code takes the Send instead, naming the markers of the conversation it resumed.
Each case compares every conversation marker once, in order, in the request's messages.
A case whose name the test's transcript builder does not know fails.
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
Each case also has its own Claude Code configuration and working directory, which the bridge shares, a store behind the journal, a stand-in Messages provider at `ANTHROPIC_BASE_URL`, a decoy, and an egress witness at `HTTPS_PROXY`.
The store is in memory, where every batch the journal sent it can be read, but for the two durability cases below, which run on the stores a launch's journal is durable on.
The witness reads the request line of each HTTPS request through a fixture-only certificate authority that Claude Code trusts through `NODE_EXTRA_CA_CERTS`, and refuses the request, unless the case answers it.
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
- a listed setting (`CLAUDE_CODE_ENTRYPOINT=remote`), which the capture's start must name, so recovery stays closed; the listed settings are a listed `CLAUDE_CODE_ENTRYPOINT`, `CLAUDE_CODE_ENABLE_CFC`, `--chrome`, and `--managed-settings` in either form, whatever it holds, since the bridge reads no managed setting it loads;
- a launch that passes `--managed-settings` with a setting that touches no model call, which the capture's start must name, so recovery stays closed, the bridge logging it, while every call still goes through the capture;
- a provider switch (`CLAUDE_CODE_USE_BEDROCK=1`), with which no capture starts;
- the global config (`.claude.json`), user settings, project settings, local settings, and the launch's own `--settings` file, each naming the provider's URL as `ANTHROPIC_BASE_URL` while the bridge's environment and each source before it in Claude Code's order name the decoy, so the capture must chain in front of the provider and the `--settings` the bridge passes must win over each of them;
- user settings naming the provider over a global config that names the decoy;
- user settings naming the provider, then user, project and local settings changed while Claude Code runs to name the decoy, turn `CLAUDE_CODE_USE_BEDROCK` on and add a header, with Sends until a request carries that header, so Claude Code has applied the change;
- the bridge's own `--settings` file rewritten while Claude Code runs, once to name the decoy and once to drop the capture's URL and the provider switches, each with a header of its own, as user settings change beside it to turn `CLAUDE_CODE_USE_BEDROCK` on (the second case) and add another header, with Sends until a request carries one of the two headers;
- a gateway login (`enterpriseGateway` in the configuration directory's `.credentials.json`) for a stand-in gateway, stored before Claude Code starts, with which no capture starts and Claude Code turns to the gateway, asking it first for its settings;
- the same login stored while Claude Code runs, after which no call reaches the gateway and each still goes through the capture;
- a tool's own model call (Child): a Bash tool runs `python3`, which records the `ANTHROPIC_BASE_URL` it inherited and sends one model message there with the key it inherited;
- an answer the provider holds before any byte for 130 seconds, then a Stop of its turn on the inbox, with the wait the current plugin states, and then another Send;
- managed settings that set `ANTHROPIC_BASE_URL`, with which no capture starts; Claude Code reads managed settings from `/etc/claude-code` alone, which a test cannot write, so only the bridge reads the case's file, and Claude Code calls the provider its environment names;
- a wrapper that prints a version the coverage runs did not read (2.1.399) for `--version`, with which the capture starts and recovery stays closed;
- an OAuth sign-in stored in the configuration directory's `.credentials.json` with an expired access token, which Claude Code refreshes at the sign-in's own host, answered by the egress witness;
- workload identity federation (`ANTHROPIC_FEDERATION_RULE_ID`, `ANTHROPIC_ORGANIZATION_ID`, `ANTHROPIC_IDENTITY_TOKEN_FILE`) with no API key, whose token exchange at `ANTHROPIC_BASE_URL` the provider answers with tokens that live 25 seconds, so Claude Code exchanges again before a later call;
- the main turn's answer that names a Bash tool, with the journal's store Oh My Pi's session table on a PostgreSQL database of the case's own, on the server `LEGION_TEST_PG_DSN` names, which the bridge opens from its environment as a pod's bridge does;
- the same answer with the journal's local file alone, as a tmux pane's journal is;
- a healthy cut on the unread version (2.1.399): Claude Code takes a first Send, is stopped, is handed a second Send it reads none of, and is killed with its bridge once that hand-over is durable and its frame waits in Claude Code's stdin; the session's next bridge then starts Claude Code resuming the session, and one more Send runs.

For each case, the test asserts:

- the capture started and names the release, or names the version the wrapper printed;
- no call reached the decoy;
- neither the journal, its store nor the bridge's log holds the credential, the system prompt that every request body carries, a credential of the case's sign-in, or a token a stand-in issued; of the session table it reads every row of each table of the case's database.

For each case whose store is in memory, it also asserts:

- the provider received each of the case's calls, each with the launch's own credential or a token a stand-in issued;
- the journal holds a response of one of the case's captures for each request the provider answered;
- no model call reached the egress witness.

The two durability cases assert that the answer that names the tool is durable before Claude Code has a byte of it.
While the write of that answer's record waits where the store makes it durable, the session table's append or the local file's sync, the tool does not start for 15 seconds.
The write then goes on, and once the tool starts, the case cuts the bridge off its store: the journal that restores, the session table's row alone or the file as its last completed sync left it, holds the answer's `tool_use` bytes and the record that closes its block.
The later cases assert more:

- the tool's own model call: the tool inherited the capture's loopback URL; the journal holds the call's answer after the Send's hand-over, and recovery's witness counts that answer alone as a model answer, so a cut after it replays no Send; once the bridge has ended, a call at that URL fails;
- the held answer: over the hold Claude Code asks for the answer once and the turn runs on; after the Stop the turn ends within 2 seconds, as the turns watch reports, the Stop is answered `stopped` within 4 seconds, the capture ends the provider's held request, and the next Send runs in the same Claude Code process, as the hand-overs' process identities show;
- managed settings: the bridge logs the managed file where it starts no capture, the journal holds no answer of a capture, and the Send's hand-over names no capture and the version Claude Code printed (Probe);
- the unread version: the capture's start and the Send's hand-over name 2.1.399, recovery reads its bar, and the bridge logs that no restart replays into it;
- the healthy cut: the restart leaves the cut Send undecided on the unread version's bar, the journal holds its one hand-over, and no request carrying it reaches the provider, also once the next Send has run;
- the OAuth sign-in: Claude Code refreshed the token at the sign-in's host, not at `ANTHROPIC_BASE_URL`;
- workload identity federation: Claude Code exchanged the identity token through the capture at least twice, no exchange reached the egress witness, and the capture kept no byte of any answer that is no model message's.

To run it, from `packages/daemon`, with Claude Code installed by bun (as `.github/scripts/capture-coverage-run.sh` installs it):

```sh
bun add --cwd "$dir" --exact --no-save @anthropic-ai/claude-code@2.1.311
LEGION_CAPTURE_COVERAGE_CLAUDE="$dir/node_modules/@anthropic-ai/claude-code-linux-x64/claude" \
  go test ./internal/claudebridge/ -run '^TestEveryModelCallOfALegionLaunchGoesThroughTheCaptureOrRecoveryStaysClosed$' -count=1 -timeout 35m -v
```

The PostgreSQL case is skipped without `LEGION_TEST_PG_DSN`, which `.github/scripts/capture-coverage-run.sh` does not set.

To run the loader cases alone, and then their parent-only control:

```sh
LEGION_CAPTURE_COVERAGE_CLAUDE="$dir/node_modules/@anthropic-ai/claude-code-linux-x64/claude" \
  go test ./internal/claudebridge/ -run '^TestALegionResumeKeepsTheRowsClaudeCodesLoaderWalks$' -count=1 -timeout 10m -v
LEGION_CAPTURE_COVERAGE_CLAUDE="$dir/node_modules/@anthropic-ai/claude-code-linux-x64/claude" \
  go test ./internal/claudebridge/ -run '^TestTheResumeCoverageRejectsAParentOnlyLoader$' -count=1 -timeout 2m -v
```

The parent-only control needs Python 3; it skips without `LEGION_CAPTURE_COVERAGE_CLAUDE`, so ordinary package runs do not start the stand-in.
The coverage script requires a separate top-level pass event for each native test; a skipped or absent loader result cannot be replaced by the capture test's pass.

The `ci` job runs both native tests for each release a change adds to `coverage-versions.json`, and for the newest listed release when the change edits the capture code or its loader: a non-test Go file of this package or of `internal/claudelaunch`, `capture_coverage_test.go`, or the coverage script itself (`capture_paths` in `.github/scripts/capture-coverage-run.sh`). For any other change, its native coverage steps are skipped.
To repeat that check in a build Job, run `BASE=<base commit> bash .github/scripts/capture-coverage-run.sh` from the repository root with the comparison commit available in the checkout.
