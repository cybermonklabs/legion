import { beforeAll, describe, expect, test } from "bun:test"
import { createHash } from "node:crypto"
import {
  cpSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  writeFileSync,
} from "node:fs"
import { dirname, isAbsolute, join, relative, sep } from "node:path"
import {
  AGENT_STREAM_SOURCE_HEADING_SUFFIX,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamReplay,
  agentStreamControlSubject,
  agentStreamFramesSubject,
  legacyDispatchIssueSubject,
  PICTURE_PLACEHOLDER,
} from "@legion/contracts"
import { renderInbound } from "@legion/envoy-client/delivery"
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { createCodexDelivery } from "../src/codex/codex-delivery"
import {
  type CodexDeliveries,
  type CodexInboxItem,
  codexInboxDirectory,
  HOOK_CONTEXT_MAX_BYTES,
  inboxContext,
  inboxDeliveries,
  NO_DELIVERIES,
  putInbox,
  recordFollowing,
  recordQueued,
  startContext,
  takeInbox,
} from "../src/codex/codex-inbox"
import { codexSpillDirectory, fitArgument, spilledEnding } from "../src/codex/codex-spill"
import { historyRequest, replayRequest } from "./agent-stream-harness"
import { FakeNats } from "./channel-session-harness"
// The reader and stream under test: this checkout's, or those of the checkout that
// CODEX_KIND_BASELINE_ROOT names (./codex-kinds-host).
import { producer, startCodexAgentStream, transcriptReader } from "./codex-kinds-host"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const SESSION = "codex-conversation-kinds"
const FIXTURES = join(import.meta.dir, "fixtures", "codex")
const FRAMES = join(FIXTURES, "conversation-kinds.frames.json")
const ROLLOUT = join(FIXTURES, "rollout-kinds.jsonl")
const rolloutBytes = readFileSync(ROLLOUT)
const lines = rolloutBytes.toString("utf8").trimEnd().split("\n")
const rollout = lines.map((raw) => JSON.parse(raw))
/** The rollout of the subagent the committed rollout's pinned-release turn starts: its own
 *  thread, cut from a recorded Codex 0.171.0 session. */
const CHILD = join(FIXTURES, "rollout-kinds-child.jsonl")
const CHILD_THREAD = "01a28853-bd72-7e81-abef-00f93d2243c0"
const childLines = readFileSync(CHILD, "utf8").trimEnd().split("\n")

type RowFrame = Extract<AgentStreamFrame, { kind: "message" | "tool-result" }>
interface ExpectedRow {
  readonly id?: string
  readonly origin?: string
  readonly role?: "user" | "assistant"
  readonly text?: string
  readonly dispatch?: string
  readonly tool?: string
  readonly call?: string
  readonly output?: string
  readonly reasoning?: string
  /** The content item whose words the row shows, where its entry's items are rows of their own. */
  readonly item?: number
  /** What kind of row the runtime records, on a runtime event. */
  readonly eventKind?: "compaction"
  /** What the table of kinds says of a call beyond its name: its kind, title, status, start and
   *  view. */
  readonly fields?: Readonly<Record<string, unknown>>
  /** What a result says beyond its output: its final status, end, view and images. */
  readonly result?: Readonly<Record<string, unknown>>
}

/** A time of the committed rollout's last turns, `23:59:<seconds>` on its day. */
const pinnedAt = (seconds: string): number => Date.parse(`2026-11-13T23:59:${seconds}Z`)
/** The output a function call's output entry `id` of the committed rollout holds. */
const recordedOutput = (id: string): string =>
  rollout.find((line) => line.payload.id === id)?.payload.output
const PINNED_PROMPT =
  "Write a to-do list of three items with your plan tool: read a.txt, count its letters, report. Mark each item as you go. Then start one subagent with your subagent tool and ask it to print the date with a shell command; wait for it. Reply DONE."
const GOAL = "To-do: 1. read a.txt; 2. count its letters; 3. report the result."
const SUBAGENT_TASK =
  "Run a shell command to print the current date, then report the command output briefly. Do not edit files."
const NESTED_COMMAND = "printf 'tool-%s-0.171.0' 42"
const QUESTION = "How should I report the letter count?"
const PICTURE = "/work/new-project/dot.png"

/** The heading a hook's context shows under where no record of the plugin's names it: the
 *  committed rollout's two probe hooks are no hooks of the plugin's. */
const HOOK_SENDERS_NOT_RECORDED =
  "senders not recorded: a hook, a person, another session, Dispatch or a notice"

/** The heading of a developer item that no record of the plugin's names, on a rollout whose items
 *  carry no kind: Codex's instructions and a hook's context are then written alike. */
const DEVELOPER_SENDERS_NOT_RECORDED =
  "senders not recorded: Codex, a hook, a person, another session, Dispatch or a notice"

// This is the expected conversation, not a list of the reader's events or a copy of its switch.
// Each key names the source entry in the committed rollout, and an entry with no id of its own,
// such as a compaction checkpoint, by its type and ordinal. Missing entries must publish no row.
const expected: Record<string, readonly ExpectedRow[]> = {
  "msg_01a1d759-e45d-7e00-b915-a27f84684ee4": [
    { id: "msg_01a1d759-e45d-7e00-b915-a27f84684ee4:0", origin: "Codex instructions", item: 0 },
    { id: "msg_01a1d759-e45d-7e00-b915-a27f84684ee4:1", origin: "Codex instructions", item: 1 },
    { id: "msg_01a1d759-e45d-7e00-b915-a27f84684ee4:2", origin: "Codex instructions", item: 2 },
  ],
  "msg_01a1d759-e45d-7e00-b915-a2868e26c863": [{ origin: "Codex environment" }],
  "msg_01a1d759-e4cc-7ae2-a401-0be28b98a243": [{ origin: HOOK_SENDERS_NOT_RECORDED }],
  // The plugin's own SessionStart context, which its `contexts/` record names, whole.
  "session-start": [{ origin: "Codex hook" }],
  "01a1d759-e543-7e92-aa9f-558cabe49b7b": [{ role: "user", text: "2" }],
  "msg_01a1d759-e548-7ce2-a13e-af962b7523f8": [{ origin: HOOK_SENDERS_NOT_RECORDED }],
  "response_item:msg_18": [{ role: "assistant", text: "ECHO: 2" }],
  "idle-envoy": [
    {
      origin: "Envoy message from peer-session",
      text: "Idle Envoy words\n\nnote: sender note\n\nbody_note: body note",
    },
  ],
  apps: [{ origin: "Codex instructions", text: "Apps can read [local path] and [local path]." }],
  plugins: [{ origin: "Codex instructions" }],
  "plugins-usage": [{ origin: "Codex instructions" }],
  environments: [{ origin: "Codex instructions" }],
  "skills-catalog": [{ origin: "Codex instructions" }],
  "orchestrator-skills": [{ origin: "Codex instructions" }],
  "model-switch": [
    { id: "model-switch:0", origin: "Codex instructions changed", text: "" },
    { id: "model-switch:1", origin: "Codex instructions", item: 1 },
    { id: "model-switch:2", origin: "Codex instructions", item: 2 },
  ],
  personality: [
    { id: "personality:0", origin: "Codex instructions", item: 0 },
    { id: "personality:1", origin: "Codex instructions", item: 1 },
    { id: "personality:2", origin: "Codex instructions changed", text: "" },
  ],
  "multi-mode": [{ origin: "Codex instructions" }],
  "multi-role": [{ origin: "Codex instructions" }],
  "multi-hint": [{ origin: "Codex instructions" }],
  "budget-window": [{ origin: "Codex instructions" }],
  "budget-guidance": [{ origin: "Codex instructions" }],
  "budget-reminder": [{ origin: "Codex instructions" }],
  "auto-fallback": [{ origin: "Codex instructions" }],
  "current-time": [{ origin: "Codex instructions" }],
  "rollout-budget": [{ origin: "Codex instructions" }],
  "response_item:realtime-start": [{ origin: "Codex instructions" }],
  "realtime-custom": [{ origin: "Codex instructions" }],
  "realtime-end": [{ origin: "Codex instructions" }],
  "guardian-policy": [{ origin: "Codex instructions" }],
  "guardian-node-policy": [{ origin: "Codex instructions" }],
  "guardian-action": [{ origin: "Codex instructions" }],
  "guardian-followup": [{ origin: "Codex instructions" }],
  "approved-prefix": [{ origin: "Codex instructions" }],
  "network-rule": [{ origin: "Codex instructions" }],
  resize: [{ origin: "Codex instructions" }],
  persistent: [{ origin: "Codex instructions" }],
  managed: [{ origin: "Codex instructions" }],
  generic: [{ origin: "Codex instructions" }],
  "external-developer": [{ origin: "Codex instructions" }],
  "deferred-tools": [{ origin: "Codex instructions" }],
  "agents-md": [
    {
      origin: "Codex AGENTS.md instructions",
      text: "# AGENTS.md instructions for [local path]\n\n<INSTRUCTIONS>\nFollow the project guide.\n</INSTRUCTIONS>",
    },
  ],
  "response_item:hook-prompt": [
    {
      origin: "Codex hook prompt",
      text: '<hook_prompt hook_run_id="hook-run-1">Retry with tests in [local path].</hook_prompt>',
    },
  ],
  "shell-command": [
    {
      origin: "Codex shell command",
      text: "<user_shell_command>\n<command>\npwd\n</command>\n<result>\nExit code: 0\nDuration: 0.0001 seconds\nOutput:\n[local path]\n</result>\n</user_shell_command>",
    },
  ],
  interrupted: [{ origin: "Codex turn interrupted" }],
  subagent: [{ origin: "Codex agent message" }],
  skill: [
    {
      origin: "Codex context",
      text: "<skill>\n<name>testing</name>\n<path>[local path]/skills/testing/SKILL.md</path>\nRun focused tests.\n</skill>",
    },
  ],
  "external-user": [{ origin: "Codex context" }],
  "internal-context": [{ origin: "Codex context" }],
  recommendations: [{ origin: "Codex context" }],
  "realtime-delegation": [
    {
      origin: "sender not recorded: a realtime delegation or an app-server input",
      text: "<realtime_delegation>\n  <input>Answer the delegated realtime question about [local path].</input>\n  <transcript_delta>user: What changed in [local path]?</transcript_delta>\n</realtime_delegation>",
    },
  ],
  "compacted#65": [
    { id: "codex-line-65", origin: "Codex compaction", text: "", eventKind: "compaction" },
  ],
  "inter-agent-fragment": [
    {
      origin: "Codex agent message from /root/explorer",
      text: "Message Type: MESSAGE\nTask name: /root\nSender: /root/explorer\nPayload:\nFound [local path].",
    },
  ],
  "inter-agent-completion": [{ origin: "Codex agent message from /root/explorer" }],
  "context-remaining": [
    { role: "assistant", tool: "get_context_remaining", call: "context-remaining-call" },
  ],
  "context-remaining-output": [
    {
      tool: "get_context_remaining",
      call: "context-remaining-call",
      output: "You have 10000 tokens left in this context window.",
    },
  ],
  communication: [
    { origin: "Codex agent message from explorer", text: "Inter-agent words about [local path]." },
  ],
  "agent-message": [
    { origin: "Codex agent message from tester", text: "Agent message about [local path]." },
  ],
  // A turn that moves to a new directory names it in its environment item before its
  // turn_context (core/src/session/mod.rs:4340-4355).
  "dispatch-environment": [
    {
      origin: "Codex environment",
      text: '<environment_context>\n  <cwd>[local path]</cwd>\n  <shell>bash</shell>\n  <current_date>2026-11-13</current_date>\n  <timezone>Etc/UTC</timezone>\n  <filesystem><workspace_roots><root>[local path]</root><root>[local path]</root></workspace_roots><permission_profile type="disabled"><file_system type="unrestricted" /></permission_profile></filesystem>\n</environment_context>',
    },
  ],
  "idle-dispatch": [{ role: "user", text: "Idle Dispatch words", dispatch: "dispatch-idle" }],
  fc_20: [
    {
      role: "assistant",
      tool: "exec_command",
      call: "call_20",
      fields: {
        kind: "execute",
        title: "echo step",
        status: "in_progress",
        view: { kind: "execute", command: "echo step" },
      },
    },
  ],
  "inbox-wrapper": [
    {
      id: "inbox-wrapper:0",
      role: "user",
      dispatch: "dispatch-hook",
      text: "Mid-turn Dispatch words\nA person wrote to you from Dispatch (message quoted):\nNot an item boundary\nenvoy: is a word here\n\nThe sentence envoy: is not a card.",
    },
    {
      id: "inbox-wrapper:1",
      origin: "Envoy message from dispatch",
      text: "envoy:\n  from: dispatch\n  dispatch:\n    type: issue.updated\n    payload:\n      issue_key: EXAMPLE-1\n      body: Mid-turn card about /work/new-project",
    },
  ],
  // Its command's record, built from Codex's source shape, comes before it, as a paginated
  // rollout keeps the record of every command (rollout/src/policy.rs:253-286 at rust-v0.171.0):
  // the result shows the command's own output and exit code.
  "fco_01a1d759-f34a-7ab1-94de-505b207ec1e4": [
    {
      tool: "exec_command",
      call: "call_20",
      output: "step\n",
      result: { status: "completed", view: { kind: "execute", exitCode: 0 } },
    },
  ],
  custom: [
    { role: "assistant", tool: "apply_patch", call: "custom-call", fields: { kind: "edit" } },
  ],
  // The picture an output holds goes out as its type and size and a cursor for its bytes, and as
  // the placeholder line in its place for a viewer that reads no list of pictures.
  "custom-output": [
    {
      tool: "apply_patch",
      call: "custom-call",
      output: `No files changed.\n${PICTURE_PLACEHOLDER}`,
      result: {
        images: [{ bytes: 13, cursor: expect.any(String), mimeType: "image/png" }],
        status: "completed",
      },
    },
  ],
  "local-shell": [
    {
      role: "assistant",
      tool: "local_shell",
      call: "shell-call",
      fields: {
        kind: "execute",
        title: "printf shell",
        view: { kind: "execute", command: "printf shell", cwd: "/work/new-project" },
      },
    },
  ],
  "shell-output": [{ tool: "local_shell", call: "shell-call", output: "shell" }],
  "tool-search": [
    {
      role: "assistant",
      tool: "tool_search",
      call: "search-call",
      fields: {
        kind: "search",
        title: "find the project tool",
        view: { kind: "search", query: "find the project tool" },
      },
    },
  ],
  "tool-search-output": [
    {
      tool: "tool_search",
      call: "search-call",
      output:
        '{"status":"completed","execution":"client","tools":[{"type":"function","name":"project_lookup","description":"Look up a project.","parameters":{"type":"object","properties":{}}}]}',
    },
  ],
  "web-search": [
    {
      role: "assistant",
      tool: "web_search",
      call: "web-search",
      fields: { kind: "fetch", title: "Codex rollout format" },
    },
    { tool: "web_search", call: "web-search", output: "completed" },
  ],
  "image-generation": [
    {
      role: "assistant",
      tool: "image_generation",
      call: "image-generation",
      fields: { kind: "other", title: "A tiny blue square" },
    },
    { tool: "image_generation", call: "image-generation", output: PICTURE_PLACEHOLDER },
  ],
  "reasoning-summary": [{ role: "assistant", reasoning: "Check the result before replying." }],
  "compacted#95": [
    {
      id: "codex-line-95",
      origin: "Codex compaction",
      text: "Compacted the work in [local path] and [local path].",
      eventKind: "compaction",
    },
  ],
  // An encrypted compaction keeps no words: a divider alone.
  compaction: [{ origin: "Codex compaction", text: "", eventKind: "compaction" }],
  "context-compaction": [{ origin: "Codex compaction", text: "", eventKind: "compaction" }],
  configuration_update: [{ origin: "Codex configuration update", text: "Reasoning effort: high" }],
  final: [{ role: "assistant", text: "Finished the three turns." }],
  "user-bundle": [
    { id: "user-bundle:0", origin: "Codex AGENTS.md instructions", item: 0 },
    { id: "user-bundle:1", origin: "Codex environment", item: 1 },
  ],
  "image-error-input": [{ id: "image-error-input:1", origin: "Codex context", item: 1 }],
  "image-error": [{ role: "user", text: "Describe this picture." }],
  "audio-error-input": [{ id: "audio-error-input:1", origin: "Codex context", item: 1 }],
  "audio-error": [{ role: "user", text: "Transcribe this recording." }],
  // Codex's note for a local file it could not attach is an item of the person's message, which
  // shows once the UserMessage that follows attaches the file it names.
  "local-image-unread": [
    {
      id: "local-image-unread-input:1",
      origin: "Codex context",
      text: "Codex could not read the local image at `[local path]`: No such file or directory (os error 2)",
    },
    { role: "user", text: "What is in this picture?" },
  ],
  "local-audio-unread": [
    {
      id: "local-audio-unread-input:1",
      origin: "Codex context",
      text: "Codex could not read the local audio at `[local path]`: No such file or directory (os error 2)",
    },
    { role: "user", text: "Transcribe this voice note." },
  ],
  "local-audio-format": [
    {
      id: "local-audio-format-input:1",
      origin: "Codex context",
      text: "Codex cannot attach audio at `[local path]`: unsupported audio format; use wav, mp3, m4a, webm, or ogg.",
    },
    { role: "user", text: "Transcribe this FLAC recording." },
  ],
  // The pinned release (`.codex-pin`, 0.171.0), cut from recorded sessions: each call's kind,
  // title and view from its arguments, and its result's final status, end and view from the
  // record Codex completes for the call (`item_completed`). A record of a call of the model's own
  // draws no row of its own; a code-mode script's nested call is a call and a result of its own.
  // No recorded session asked a question or viewed a picture, so those two calls and their outputs
  // are written as Codex 0.171.0's tools define them.
  "01a28853-92c9-7170-a813-77e4ccba9404": [{ role: "user", text: PINNED_PROMPT }],
  fc_0eac7406cc65c6c4016b24f29c588c87d290af681cce8c422d: [
    {
      role: "assistant",
      tool: "create_goal",
      call: "call_O9p2Fs7LAdkQJbcr910vxDcx",
      fields: { kind: "other", title: GOAL, status: "in_progress", startedAt: pinnedAt("22.100") },
    },
  ],
  "fco_01a28853-b46d-7db3-ad65-c775b256e0b0": [
    {
      tool: "create_goal",
      call: "call_O9p2Fs7LAdkQJbcr910vxDcx",
      output: recordedOutput("fco_01a28853-b46d-7db3-ad65-c775b256e0b0"),
      result: { status: "completed", endedAt: pinnedAt("22.116") },
    },
  ],
  // The thread goal's objective, an output Codex writes with no call, under the name it records.
  "fco_01a28853-b463-7010-8651-6be8fe1bbeea": [{ origin: "Codex goal", text: GOAL }],
  fc_0eac7406cc65c6c4016b24f29eebfc87d29ad06e466c7678fe: [
    {
      role: "assistant",
      tool: "exec_command",
      call: "call_MEgyvPMz2OEj88wOPk6Pnqrk",
      fields: {
        kind: "execute",
        title: "sed -n '1,200p' a.txt",
        status: "in_progress",
        startedAt: pinnedAt("22.200"),
        view: { kind: "execute", command: "sed -n '1,200p' a.txt", cwd: "/work/new-project" },
      },
    },
  ],
  fc_0eac7406cc65c6c4016b24f29eec0c87d2aa9fc3cae28774cf: [
    {
      role: "assistant",
      tool: "spawn_agent",
      call: "call_Fsi0vkvz0zBfMdMpaR9MIKK0",
      fields: {
        kind: "subagent",
        title: SUBAGENT_TASK,
        status: "in_progress",
        view: { kind: "subagent", tasks: [{ title: SUBAGENT_TASK }] },
      },
    },
  ],
  // The command's own output, exit code and end, from its record.
  "fco_01a28853-bd6e-7d03-80de-33fea0fa3ed7": [
    {
      tool: "exec_command",
      call: "call_MEgyvPMz2OEj88wOPk6Pnqrk",
      output: "alpha\n",
      result: {
        status: "completed",
        endedAt: 1_794_614_362_265,
        view: { kind: "execute", exitCode: 0 },
      },
    },
  ],
  "fco_01a28853-bd86-7ed2-a40d-9928223e9f12": [
    {
      tool: "spawn_agent",
      call: "call_Fsi0vkvz0zBfMdMpaR9MIKK0",
      output: recordedOutput("fco_01a28853-bd86-7ed2-a40d-9928223e9f12"),
      // Its subagent runs when its output comes, so it reads in progress, with no end yet.
      result: { status: "in_progress", view: { kind: "subagent", children: [CHILD_THREAD] } },
    },
  ],
  fc_0eac7406cc65c6c4016b24f2a1629c87d2bb21cdf9b7193ae0: [
    {
      role: "assistant",
      tool: "wait_agent",
      call: "call_kQHISmugl0v6Uvu2ZjvgX2CJ",
      fields: { kind: "subagent", status: "in_progress", title: "wait_agent" },
    },
  ],
  "fco_01a28853-c7b5-79f0-99f3-81dab5648455": [
    {
      tool: "wait_agent",
      call: "call_kQHISmugl0v6Uvu2ZjvgX2CJ",
      output: recordedOutput("fco_01a28853-c7b5-79f0-99f3-81dab5648455"),
      result: { status: "completed", endedAt: 1_794_614_364_950 },
    },
  ],
  fc_09817813a7b9076c016b24f235884487d0a98243d4b7cd43a2: [
    {
      role: "assistant",
      tool: "close_agent",
      call: "call_wOOUdPCjcrHhG19jX5dhrGCA",
      fields: { kind: "subagent", status: "in_progress", title: CHILD_THREAD },
    },
  ],
  "fco_01a28852-225e-7090-bff6-4a32757378ba": [
    {
      tool: "close_agent",
      call: "call_wOOUdPCjcrHhG19jX5dhrGCA",
      output: recordedOutput("fco_01a28852-225e-7090-bff6-4a32757378ba"),
      result: { status: "completed", endedAt: 1_794_614_365_008 },
    },
  ],
  ctc_02e116ec3b49f5cb016b160f8e778c87d2b55c1f8df931e278: [
    {
      role: "assistant",
      tool: "exec",
      call: "call_9a620f207cae455ca01459dc29b0215c",
      fields: { kind: "other", status: "in_progress", title: "exec" },
    },
  ],
  // The command a code-mode script ran, which Codex records only as its record.
  "exec-9cb3bd19-bdef-4ff5-b0f0-8eb123bf1034": [
    {
      id: "exec-9cb3bd19-bdef-4ff5-b0f0-8eb123bf1034",
      role: "assistant",
      tool: "exec_command",
      call: "exec-9cb3bd19-bdef-4ff5-b0f0-8eb123bf1034",
      fields: {
        kind: "execute",
        title: NESTED_COMMAND,
        status: "completed",
        startedAt: 1_794_614_365_173,
        view: { kind: "execute", command: NESTED_COMMAND, cwd: "/work" },
      },
    },
    {
      tool: "exec_command",
      call: "exec-9cb3bd19-bdef-4ff5-b0f0-8eb123bf1034",
      output: "tool-42-0.171.0",
      result: {
        status: "completed",
        endedAt: 1_794_614_365_173,
        view: { kind: "execute", exitCode: 0 },
      },
    },
  ],
  "ctco_01a24e2c-c59b-7843-b4a1-01c3384070a3": [
    {
      tool: "exec",
      call: "call_9a620f207cae455ca01459dc29b0215c",
      output:
        'Script completed\nWall time 0.1 seconds\nOutput:\n\n{"chunk_id":"061626","wall_time_seconds":0.000021742,"exit_code":0,"original_token_count":4,"output":"tool-42-0.171.0"}',
      result: { status: "completed", endedAt: pinnedAt("25.181") },
    },
  ],
  fc_pinned_ask: [
    {
      role: "assistant",
      tool: "request_user_input",
      call: "call_pinned_ask",
      fields: {
        kind: "question",
        title: QUESTION,
        view: {
          kind: "question",
          question: { question: QUESTION, choices: ["One line (Recommended)", "Table"] },
        },
      },
    },
  ],
  fco_pinned_ask: [
    {
      tool: "request_user_input",
      call: "call_pinned_ask",
      output: recordedOutput("fco_pinned_ask"),
      result: { status: "completed" },
    },
  ],
  fc_pinned_view: [
    {
      role: "assistant",
      tool: "view_image",
      call: "call_pinned_view",
      fields: { kind: "read", title: PICTURE, view: { kind: "read", path: PICTURE } },
    },
  ],
  fco_pinned_view: [
    {
      tool: "view_image",
      call: "call_pinned_view",
      output: PICTURE_PLACEHOLDER,
      result: {
        status: "completed",
        endedAt: 1_794_614_365_410,
        images: [{ bytes: 70, cursor: expect.any(String), mimeType: "image/png" }],
      },
    },
  ],
  // A patch a recorded session applied: its file from its arguments, the lines it changed,
  // numbered, from Codex's record of the change.
  ctc_02795eeaf0b47d42016b2510de582c87d0954c8ad8d4e2df0e: [
    {
      role: "assistant",
      tool: "apply_patch",
      call: "call_DAtCPmQujRArVuK5DtfyGDxA",
      fields: {
        kind: "edit",
        status: "in_progress",
        title: "a.txt",
        view: { kind: "edit", path: "a.txt" },
      },
    },
  ],
  "ctco_01a288c9-e587-7c50-9040-103e5bb19f2c": [
    {
      tool: "apply_patch",
      call: "call_DAtCPmQujRArVuK5DtfyGDxA",
      output: recordedOutput("ctco_01a288c9-e587-7c50-9040-103e5bb19f2c"),
      result: {
        endedAt: 1_794_614_365_437,
        status: "completed",
        view: {
          diff: {
            files: [
              {
                hunks: [
                  {
                    lines: [
                      { kind: "removed", text: "alpha" },
                      { kind: "added", text: "beta" },
                    ],
                    newStart: 1,
                    oldStart: 1,
                  },
                ],
                path: "/work/new-project/a.txt",
              },
            ],
          },
          kind: "edit",
        },
      },
    },
  ],
  msg_pinned_done: [{ role: "assistant", text: "DONE" }],
  // Codex 0.171.0's records of a goal its user set through the app server's `thread/goal/set`
  // with origin user, which no UserMessage repeats, recorded against a stand-in model; the three
  // goal lines and the two model lines below keep their recorded payloads and take the
  // committed rollout's times and ordinals.
  "msg_01a2895a-97e1-71f1-a7a1-9da9781523ce": [
    {
      origin: "A person's Codex goal",
      text: 'User set the goal: "Count the letters of a.txt"\nUser set goal status: "active".',
    },
  ],
  // The tools a recorded 0.171.0 session declared (smoke/rollout-0.171.0-tui.jsonl, line 3).
  "at_01a24e2c-9594-7013-a50a-6b05cc69879e": [
    {
      origin: "Codex tools",
      text: "Added tools: exec, wait, request_user_input, request_user_input_async, send_message_to_user_async, sleep, followup_task, interrupt_agent, list_agents, send_message, spawn_agent, wait_agent.",
    },
  ],
  // A change of model alone, from a turn started with another model, and a resume that changes
  // the model and the base instructions, whose replacement stays out.
  "msg_01a2895a-9b79-7303-b57a-cd71fce346f5": [
    { origin: "Codex model", text: "The current model is gpt-5.6-terra." },
  ],
  "msg_01a2895a-9e36-7be3-893f-66c487b0a36f": [
    { origin: "Codex instructions changed", text: "The current model is gpt-5.6-luna." },
  ],
  // An objective over Codex's 700-byte bound, which Codex leaves out whole, and a clear.
  "msg_01a2895a-9988-7e03-bf0e-d586466b2586": [
    {
      origin: "A person's Codex goal",
      text: "User set the goal: [objective omitted; exceeds the evidence limit].",
    },
  ],
  "msg_01a2895a-9abd-7800-a8ec-fc9769d5a506": [
    { origin: "A person's Codex goal", text: "User cleared the goal." },
  ],
  // Built from Codex 0.171.0's source, as no recorded session holds them: a user
  // `compaction.summary` fragment (core/src/context/compaction_summary.rs:21-41), a divider that
  // opens to the summary's words; and one developer message whose items take each 0.171.0 kind
  // the generic developer branch reads (multi_agent.model_catalog, tools.incremental_update,
  // tools.removed_definition, exec.command_sessions, generic.content_filter_guidance,
  // side_conversation.policy), each Codex's instructions, whole.
  "compaction-summary": [
    {
      origin: "Codex compaction",
      eventKind: "compaction",
      text: "Summary of the work so far: a.txt was read and its letters counted; the report is next.",
    },
  ],
  "world-state-0171": [0, 1, 2, 3, 4, 5].map((item) => ({
    id: `world-state-0171:${item}`,
    origin: "Codex instructions",
    item,
  })),
}

const cases = rollout.map((line, index) => {
  const payload = line.payload
  const id = payload.item?.id ?? payload.id ?? payload.type ?? line.type
  const key = `${line.type}:${id}`
  const kinds = payload.internal_chat_message_metadata_passthrough?.content_item_kinds
  const label = `${index + 1}: ${line.type}/${payload.type ?? ""}/${payload.role ?? payload.item?.type ?? ""}${kinds ? ` (${kinds.join(", ")})` : ""}`
  const rows = expected[key] ?? expected[id] ?? expected[`${line.type}#${line.ordinal}`] ?? []
  return { label, index, id, rows }
})

/** The line whose conversation row each expected message is, by the message's id. The host holds
 *  a turn's opening rows until the turn names its paths, so a row can be published while a later
 *  line is read than the one that wrote it. */
const lineOfRow = new Map<string, number>(
  cases.flatMap(({ id, index, rows }) =>
    id === "configuration_update"
      ? []
      : rows.flatMap((row) =>
          row.output === undefined
            ? [[`${row.origin ? "e:" : ""}${row.id ?? id}`, index] as const]
            : [],
        ),
  ),
)

function rowFrames(frames: readonly AgentStreamFrame[]): RowFrame[] {
  return frames.filter(
    (frame): frame is RowFrame => frame.kind === "message" || frame.kind === "tool-result",
  )
}

async function viewer(now = 1_794_614_360_000) {
  const nats = new FakeNats()
  const stream = startCodexAgentStream({ connection: nats, sessionId: SESSION, now: () => now })
  /** The frames published so far, or only those after the first `since` publishes. */
  const frames = (since = 0): AgentStreamFrame[] =>
    nats.published
      .slice(since)
      .filter((entry) => entry.subject === agentStreamFramesSubject(SESSION))
      .map((entry) => JSON.parse(new TextDecoder().decode(entry.data)))
  const watch = async (): Promise<void> => {
    nats.emit(agentStreamControlSubject(SESSION), JSON.stringify({ v: 1, type: "watch" }))
    await until("viewer watches the Codex session", () =>
      frames().some((frame) => frame.kind === "settings"),
    )
  }
  return { nats, stream, frames, watch }
}

/** The rows a watched viewer shows for the rollout lines `input`, each stamped with one time and
 *  read with the byte of that rollout it starts at, with what the session's inbox kept of its
 *  deliveries (`deliveries`), by a host that began to follow the session at `now`. */
async function rowsFor(
  input: readonly object[],
  deliveries: CodexDeliveries = NO_DELIVERIES,
  now?: number,
): Promise<RowFrame[]> {
  const host = await viewer(now)
  try {
    await host.watch()
    const read = transcriptReader(deliveries)
    let start = 0
    for (const line of input) {
      const raw = JSON.stringify({ timestamp: "2026-11-14T00:00:00Z", ...line })
      for (const event of read(raw, start)) host.stream.event(event)
      start += Buffer.byteLength(raw) + 1
    }
    return rowFrames(host.frames())
  } finally {
    host.stream.stop()
    await host.nats.close()
  }
}

/** A plugin state directory of one test's own: the inbox of `SESSION` under it keeps what is
 *  kept of the deliveries made into the session. */
const states = temporaryDirectories("codex-kinds-inbox")

/** The rollout a test's hook is handed for the session of the inbox `directory`
 *  (`transcript_path`): none is written, so a record binds to its first byte. */
function rolloutOf(directory: string): string {
  return join(directory, "rollout.jsonl")
}

/** The text of the hook context that took `items` out of the inbox `directory`, as the
 *  `PostToolUse` hook takes them (`takeInbox`), which keeps what the context delivered. */
async function hookContext(directory: string, items: readonly CodexInboxItem[]): Promise<string> {
  for (const item of items) await putInbox(directory, item)
  return inboxContext(
    (await takeInbox(directory, "hook", undefined, false, rolloutOf(directory))).map(
      ({ item }) => item,
    ),
  )
}

/** A version-7 client id made at `ms`, as the plugin and `codex queue` make the one of a line
 *  they queue. */
function queueClientId(ms: number): string {
  const time = ms.toString(16).padStart(12, "0")
  return `${time.slice(0, 8)}-${time.slice(8)}-7d5e-9a41-6c0e3b2f8a17`
}

/** When the plugin queued a line in the tests that queue one. */
const QUEUED_AT = 1_794_614_400_000

/** A UserMessage of `words` that the plugin queued for `item`, kept in the inbox `directory`
 *  under the line's client id as the server keeps it before the queue (`recordQueued`). */
function queuedMessage(directory: string, id: string, words: string, item: CodexInboxItem): object {
  const clientId = queueClientId(QUEUED_AT + 40)
  recordQueued(directory, clientId, words, item)
  return userMessage(id, words, clientId)
}

/** The session's inbox for the committed rollout: the context of the plugin's SessionStart hook,
 *  the hook context of `inbox-wrapper` and the two lines the plugin queued while the session was
 *  idle, each kept under the client id its line carries, as the plugin keeps it when it delivers
 *  them. */
const kindsState = temporaryDirectory("codex-kinds-rollout-inbox")
const kindsInbox = codexInboxDirectory(kindsState, SESSION)
beforeAll(async () => {
  const start = rollout.find((line) => line.payload.id === "session-start")?.payload.content[0]
  if ((await startContext(kindsInbox, start?.text ?? "", rolloutOf(kindsInbox))) !== start?.text)
    throw new Error("the SessionStart context is not the rollout's")
  const wrapper = rollout.find((line) => line.payload.id === "inbox-wrapper")?.payload.content[0]
  const context = await hookContext(kindsInbox, [
    {
      content:
        "Mid-turn Dispatch words\nA person wrote to you from Dispatch (message quoted):\nNot an item boundary\nenvoy: is a word here\n\nThe sentence envoy: is not a card.",
      dispatchMessageId: "dispatch-hook",
    },
    {
      content:
        "envoy:\n  from: dispatch\n  dispatch:\n    type: issue.updated\n    payload:\n      issue_key: EXAMPLE-1\n      body: Mid-turn card about /work/new-project",
      eventId: "event-hook-card",
    },
  ])
  if (context !== wrapper?.text) throw new Error("the hook context is not the rollout's")
  const envoy =
    "envoy:\n  from: peer-session\n  message: Idle Envoy words\n  note: sender note\n  body_note: body note"
  recordQueued(kindsInbox, "01a1d759-e820-7d5e-9a41-6c0e3b2f8a17", envoy, {
    content: envoy,
    eventId: "event-idle",
  })
  recordQueued(kindsInbox, "01a1d759-f248-7b21-8c3d-4e5f60718293", "Idle Dispatch words", {
    content: "Idle Dispatch words",
    dispatchMessageId: "dispatch-idle",
    eventId: "event-send",
  })
})

const FRAME_EVIDENCE = "CODEX_KIND_FRAME_EVIDENCE"
/** This checkout: the test's, its fixtures' and its expected rows'. */
const CHECKOUT = realpathSync(join(import.meta.dir, "..", "..", ".."))

/** The file `CODEX_KIND_FRAME_EVIDENCE` names for the evidence of what the host under test
 *  publishes, or undefined where it names none. It is refused before the hosts start unless it is
 *  a new file, named by its absolute path, in a directory outside this checkout and the host's:
 *  the run writes it once and overwrites nothing, so no fixture can take another host's frames. */
function evidenceFile(): string | undefined {
  const file = process.env[FRAME_EVIDENCE]
  if (file === undefined) return undefined
  if (!isAbsolute(file))
    throw new Error(`${FRAME_EVIDENCE} is ${JSON.stringify(file)}, not an absolute path`)
  if (existsSync(file))
    throw new Error(`${FRAME_EVIDENCE} is ${file}, which exists: the run overwrites no file`)
  if (!existsSync(dirname(file)))
    throw new Error(`${FRAME_EVIDENCE} is ${file}, whose directory does not exist`)
  const directory = realpathSync(dirname(file))
  for (const checkout of new Set([CHECKOUT, producer.root]))
    if (directory === checkout || directory.startsWith(`${checkout}${sep}`))
      throw new Error(
        `${FRAME_EVIDENCE} is ${file}, inside the checkout ${checkout}: write the evidence outside every checkout`,
      )
  return file
}

/** A committed fixture of this checkout: its path from the checkout's root and the SHA-256 of
 *  its bytes. */
function fixtureDigest(file: string, bytes: Buffer): { file: string; sha256: string } {
  return {
    file: relative(CHECKOUT, file),
    sha256: createHash("sha256").update(bytes).digest("hex"),
  }
}

/** Writes to `file`, private to its owner, what the host under test published for the committed
 *  rollout, each as the host sent it: every frame the live host published while a viewer watched
 *  (`live`) and the restarted host's answer to the viewer's replay request (`replay`). Beside them
 *  are the host that sent them (`producer`), the rollout it read and the committed frames this
 *  test holds it to (`committedFrames`), whose rows the browser case expects when it is handed
 *  the file (`CODEX_BROWSER_HOST_FRAMES`, packages/dispatch/e2e/agent-codex-kinds.e2e.ts). */
function writeEvidence(
  file: string,
  published: readonly AgentStreamFrame[],
  replay: AgentStreamReplay,
): void {
  const evidence = {
    producer,
    rollout: fixtureDigest(ROLLOUT, rolloutBytes),
    committedFrames: fixtureDigest(FRAMES, readFileSync(FRAMES)),
    live: published,
    replay,
  }
  // fixture-secret-next-line: this file holds the host's published frames as evidence, not credentials
  writeFileSync(file, `${JSON.stringify(evidence, null, 2)}\n`, { flag: "wx", mode: 0o600 })
  process.stderr.write(
    `codex-conversation-kinds: wrote what ${producer.root}'s host published to ${file}\n`,
  )
}

/** `frames` with each cursor the host minted (a picture's, a subagent's transcript) as one word: a
 *  publisher signs each with a key of its own, so no two hosts mint the same one. */
function minted<T>(frames: T): T {
  return JSON.parse(
    JSON.stringify(frames, (key, value) =>
      (key === "cursor" || key === "transcript") && typeof value === "string" ? "minted" : value,
    ),
  )
}

/** The `spawn_agent` call of the committed rollout's pinned-release turn. */
const SPAWN_CALL = "call_Fsi0vkvz0zBfMdMpaR9MIKK0"

/** The line of the session's first turn after the one whose subagent the rollout follows: its
 *  start comes after that subagent's end. */
const LATER_TURN = rollout.findIndex(
  (line, index) =>
    index > rollout.findIndex((entry) => entry.payload.call_id === SPAWN_CALL) &&
    line.payload.type === "task_started",
)

/** A `spawn_agent` call's record, as Codex completes it in the rollout: the threads of the
 *  children it started, the nickname Codex gave each and the prompt it handed them. */
interface SpawnRecord {
  readonly receiver_thread_ids: readonly string[]
  readonly receiver_agents?: readonly {
    readonly thread_id: string
    readonly agent_nickname?: string
  }[]
  readonly prompt: string
}

/** The children `spawn` started, at `state`, as a result that lists them shows them. */
function spawnedEntries(spawn: SpawnRecord, state: "running" | "completed"): object[] {
  return spawn.receiver_thread_ids.map((id) => ({
    agent: spawn.receiver_agents?.find((agent) => agent.thread_id === id)?.agent_nickname,
    id,
    state,
    title: spawn.prompt,
    transcript: "minted",
  }))
}

// Each result's `started` entries are held to the rollout itself, not to frames a host wrote: a
// call whose record is a `spawn_agent` lists the children the record names, running when the
// call's output came, as the child's own rollout (`CHILD`) had started its turn at the spawn
// record's time, and completed once that turn ended; every other call, a `wait` or `close_agent`
// that names the same child among them, lists none. The committed frames, which the browser case
// draws, are what the host publishes ("publishes the committed browser frames"), so they hold the
// same entries.
test("each result lists as started only the children its call's spawn record names, running when its output came, then completed", () => {
  const spawns = new Map<string, SpawnRecord>()
  for (const line of rollout) {
    const item = line.payload.type === "item_completed" ? line.payload.item : undefined
    if (item?.type === "CollabAgentToolCall" && item.tool === "spawn_agent")
      spawns.set(item.id, item)
  }
  expect([...spawns.keys()]).toEqual([SPAWN_CALL])
  const drawn = new Map<string, unknown[]>()
  for (const frame of minted(live)) {
    if (frame.kind !== "tool-result") continue
    const view = frame.result.view
    const lists = drawn.get(frame.result.toolCallId) ?? []
    lists.push(view?.kind === "subagent" ? view.started : undefined)
    drawn.set(frame.result.toolCallId, lists)
  }
  const expected = [...drawn].map(([call, lists]) => {
    const spawn = spawns.get(call)
    return [
      call,
      spawn === undefined
        ? lists.map(() => undefined)
        : [spawnedEntries(spawn, "running"), spawnedEntries(spawn, "completed")],
    ]
  })
  expect(Object.fromEntries(drawn)).toEqual(Object.fromEntries(expected))
})

let live: AgentStreamFrame[]
/** What the live view published before the session's turn after the subagent's started. */
let beforeLaterTurn: AgentStreamFrame[]
let perLine: RowFrame[][]
let restarted: AgentStreamReplay
let restartedState: AgentStreamReplay
let childPage: AgentStreamHistoryPage | undefined
beforeAll(async () => {
  const evidence = evidenceFile()
  const host = await viewer()
  const restart = await viewer(1_800_000_000_000)
  try {
    await host.watch()
    perLine = lines.map((): RowFrame[] => [])
    // The live process and the one after a restart read the rollout each with a reader of its
    // own, and share only what the session's inbox kept.
    const read = transcriptReader(inboxDeliveries(kindsState, SESSION))
    const reread = transcriptReader(inboxDeliveries(kindsState, SESSION))
    const childRead = transcriptReader(NO_DELIVERIES)
    const childReread = transcriptReader(NO_DELIVERIES)
    const childAt = childLines.map((raw) => Date.parse(JSON.parse(raw).timestamp))
    let child = 0
    /** Hands both hosts each line of the subagent's rollout written before `before`, as the
     *  rollout's follower hands it on (`followRollout`). */
    const feedChild = (before: number): void => {
      for (; child < childLines.length && (childAt[child] ?? 0) < before; child += 1) {
        const raw = childLines[child] ?? ""
        for (const event of childRead(raw)) host.stream.childEvent?.(CHILD_THREAD, CHILD, event)
        for (const event of childReread(raw)) {
          restart.stream.childEvent?.(CHILD_THREAD, CHILD, event)
        }
      }
    }
    let start = 0
    for (const [index, raw] of lines.entries()) {
      feedChild(Date.parse(rollout[index].timestamp))
      if (index === LATER_TURN) beforeLaterTurn = host.frames()
      const before = host.nats.published.length
      for (const event of read(raw, start)) host.stream.event(event)
      for (const event of reread(raw, start)) restart.stream.event(event)
      start += Buffer.byteLength(raw) + 1
      for (const frame of rowFrames(host.frames(before))) {
        const line = frame.kind === "message" ? (lineOfRow.get(frame.message.id) ?? index) : index
        perLine[line]?.push(frame)
      }
    }
    feedChild(Number.POSITIVE_INFINITY)
    live = host.frames()
    await restart.watch()
    restart.nats.emit(
      agentStreamControlSubject(SESSION),
      JSON.stringify({ v: 1, type: "replay" }),
      "_INBOX.kinds",
    )
    await until("Codex replay reply", () =>
      restart.nats.published.some((entry) => entry.subject === "_INBOX.kinds"),
    )
    const reply = restart.nats.published.find((entry) => entry.subject === "_INBOX.kinds")
    if (reply === undefined) throw new Error("the replay had no reply")
    restarted = JSON.parse(new TextDecoder().decode(reply.data))
    // A viewer that reads the state frames names them, and opens the subagent's own rows through
    // the cursor its spawn call's result carries: the session's next turn started after the
    // subagent ended, so its `subagents` frame no longer holds it.
    const ask = async (body: object, inbox: string): Promise<string> => {
      restart.nats.emit(agentStreamControlSubject(SESSION), JSON.stringify(body), inbox)
      return await until(`the answer on ${inbox}`, () => restart.nats.repliesOn(inbox)[0])
    }
    restartedState = JSON.parse(
      await ask({ ...replayRequest, frames: ["subagents"] }, "_INBOX.kinds-state"),
    )
    const transcript = restarted.frames.flatMap((frame) =>
      frame.kind === "tool-result" && frame.result.view?.kind === "subagent"
        ? (frame.result.view.started ?? [])
        : [],
    )[0]?.transcript
    if (transcript !== undefined) {
      childPage = JSON.parse(await ask(historyRequest(transcript), "_INBOX.kinds-child"))
    }
    // Before any case reads them, so a host that fails cases still leaves what it published.
    if (evidence !== undefined) writeEvidence(evidence, live, restarted)
  } finally {
    host.stream.stop()
    restart.stream.stop()
    await host.nats.close()
    await restart.nats.close()
  }
})

describe("the Codex conversation while a viewer watches", () => {
  test.each(cases)("shows only the conversation rows for $label", ({ index, rows, id }) => {
    const frames = perLine[index] ?? []
    expect(frames).toHaveLength(rows.length)
    for (const [rowIndex, row] of rows.entries()) {
      const frame = frames[rowIndex]
      if (row.output !== undefined) {
        expect(frame).toMatchObject({
          kind: "tool-result",
          result: { toolName: row.tool, toolCallId: row.call, output: row.output, ...row.result },
        })
        continue
      }
      expect(frame?.kind).toBe("message")
      if (frame?.kind !== "message") throw new Error("no conversation message")
      const message = frame.message
      expect(message.role).toBe(row.role ?? "user")
      expect(message.dispatchMessageId).toBe(row.dispatch)
      if (id !== "configuration_update")
        expect(message.id).toBe(`${row.origin ? "e:" : ""}${row.id ?? id}`)
      if (row.origin !== undefined) {
        expect(message.parts[0]).toEqual({
          type: "text",
          text: `${row.origin}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`,
        })
        expect(message.eventKind).toBe(row.eventKind)
      }
      if (row.text !== undefined) {
        const parts = row.origin === undefined ? message.parts : message.parts.slice(1)
        expect(parts).toEqual(row.text === "" ? [] : [{ type: "text", text: row.text }])
      }
      if (row.origin !== undefined && row.text === undefined) {
        const content = rollout[index].payload.content
        const words = (row.item === undefined ? content : [content[row.item]])
          .map((part: { text?: string }) => part.text ?? "")
          .filter(Boolean)
          .join("\n")
          .replaceAll("/work/proj", "[local path]")
          .replaceAll("/work/extra", "[local path]")
        expect(message.parts.slice(1)).toEqual([{ type: "text", text: words }])
      }
      if (row.tool !== undefined)
        expect(message.parts).toEqual([
          expect.objectContaining({
            type: "tool-call",
            toolName: row.tool,
            toolCallId: row.call,
            ...row.fields,
          }),
        ])
      if (row.reasoning !== undefined)
        expect(message.parts).toEqual([{ type: "reasoning", text: row.reasoning }])
    }
  })

  test("publishes every row once in rollout order with stable ids", () => {
    const frames = rowFrames(live)
    const messages = frames.flatMap((frame) => (frame.kind === "message" ? [frame.message] : []))
    expect(new Set(messages.map((message) => message.id)).size).toBe(messages.length)
    const ats = messages.map((message) => message.at)
    expect(new Set(ats).size).toBe(ats.length)
    expect(ats).toEqual(ats.toSorted((left, right) => left - right))
  })

  test("keeps system prompts, private reasoning, picture bytes and local event paths out of every frame", () => {
    for (const frames of [live, restarted.frames]) {
      const wire = JSON.stringify(frames)
      for (const hidden of [
        "You are a coding agent",
        "SYSTEM_PROMPT_PRIVATE",
        "RAW_REASONING_PRIVATE",
        "ENCRYPTED_PRIVATE",
        "PICTURE_BYTES_FAKE",
        "data:image",
        "AUDIO_BYTES_FAKE",
        "data:audio",
        "/work/proj",
        "/work/extra",
        "/work/new-extra",
        "/home/ada",
        "RETAINED_PRIVATE",
        "SCORE_PRIVATE",
      ])
        expect(wire).not.toContain(hidden)
      expect(wire).toContain("[local path]")
      // Like Claude Code, ordinary tools and Envoy cards keep their own words unchanged.
      expect(wire).toContain("/work/new-project")
    }
  })
})

// A restart reads the rollout again with what the session's inbox kept, so each row the plugin
// delivered keeps its sender: the idle Send its Dispatch tag, which no word of the row holds. A
// row the live view drew again, such as a call's result once the work it started ended, replays
// as it was last drawn, in its place.
test("reloading the plugin replays the same messages, ids, order and senders, the idle Send's Dispatch tag among them", () => {
  const key = (frame: RowFrame): string =>
    frame.kind === "message" ? frame.message.id : `t:${frame.result.toolCallId}`
  const shown = new Map<string, RowFrame>()
  for (const frame of rowFrames(live)) shown.set(key(frame), frame)
  const rows = [...shown.values()]
  const replay = rowFrames(restarted.frames)
  expect(replay).toHaveLength(rows.length)
  const messages = (frames: readonly RowFrame[]): unknown[] =>
    frames.map((frame) => (frame.kind === "message" ? frame.message : frame.result))
  expect(minted(messages(replay))).toEqual(minted(messages(rows)))
  for (const [id, dispatchMessageId] of [
    ["idle-dispatch", "dispatch-idle"],
    ["inbox-wrapper:0", "dispatch-hook"],
  ] as const) {
    expect(
      replay.find((frame) => frame.kind === "message" && frame.message.id === id),
    ).toMatchObject({ message: { dispatchMessageId } })
  }
})

// The committed frames are what the browser case draws, and no run writes them: a change to what
// the host publishes changes that file by hand, where its review reads each frame that moved.
test("publishes the committed browser frames", () => {
  expect(minted(live)).toEqual(JSON.parse(readFileSync(FRAMES, "utf8")))
})

type SubagentsFrame = Extract<AgentStreamFrame, { kind: "subagents" }>

// The subagent the pinned-release turn starts: from its `spawn_agent` call's record, its own
// rollout and the later multi-agent records, keyed by its thread and linked to the call that
// started it, never from that call's status or output. It leaves the `subagents` frame when the
// session's next turn starts, after its end, live and as a restart reads the rollout again
// (`agentStreamSubagentPinned`); its spawn call's row keeps it.
test("lists the spawned subagent linked to its spawn call, pending, then running, then completed, with its own calls, until the session's next turn starts", () => {
  const lists = beforeLaterTurn
    .filter((frame): frame is SubagentsFrame => frame.kind === "subagents")
    .map((frame) => frame.subagents)
  const states = lists.map((list) => list.map((entry) => entry.state).join())
  expect(states.filter((state, index) => state !== states[index - 1])).toEqual([
    "pending",
    "running",
    "completed",
  ])
  expect(subagentLists(live).at(-1)).toEqual([])
  expect(subagentLists(restartedState.frames)).toEqual([[]])
  const spawned = rowFrames(live).findLast(
    (frame) => frame.kind === "tool-result" && frame.result.toolCallId === SPAWN_CALL,
  )
  expect(minted(spawned?.kind === "tool-result" ? spawned.result.view : undefined)).toEqual({
    children: [CHILD_THREAD],
    kind: "subagent",
    started: [
      {
        agent: "Aquinas",
        id: CHILD_THREAD,
        state: "completed",
        title: SUBAGENT_TASK,
        transcript: "minted",
      },
    ],
  })
  expect(minted(lists.at(-1))).toEqual([
    {
      activity: "`date` output:",
      agent: "Aquinas",
      endedAt: pinnedAt("24.893"),
      id: CHILD_THREAD,
      startedAt: pinnedAt("22.287"),
      state: "completed",
      title: SUBAGENT_TASK,
      toolCallId: SPAWN_CALL,
      toolCount: 1,
      transcript: "minted",
    },
  ])
})

test("a replay after a restart carries the subagents only to a viewer that names their frame, as the live view last showed them", () => {
  expect(restarted.frames.some((frame) => frame.kind === "subagents")).toBe(false)
  const last = live.findLast((frame): frame is SubagentsFrame => frame.kind === "subagents")
  const state = restartedState.frames.find(
    (frame): frame is SubagentsFrame => frame.kind === "subagents",
  )
  expect(minted(state?.subagents)).toEqual(minted(last?.subagents))
})

test("pages the subagent's own rows, read from its rollout, through the cursor its spawn call's result carries", () => {
  const rows = rowFrames(childPage?.frames ?? [])
  expect(
    rows.map((frame) =>
      frame.kind === "message" ? frame.message.id : `t:${frame.result.toolCallId}`,
    ),
  ).toEqual([
    "01a28853-bd90-7c21-b09c-099bd1cbeb9e",
    "fc_067d557cc854685d016b24f2a02fc887d1a8df3d5eb615e34d",
    "t:call_BxV0vFyWvCVfcALdOMM87UiS",
    "msg_067d557cc854685d016b24f2a16afc87d1b2daf1c98c5cbdc6",
  ])
  expect(rows[1]).toMatchObject({
    message: {
      parts: [
        {
          kind: "execute",
          title: "date",
          toolName: "exec_command",
          type: "tool-call",
          view: { command: "date", cwd: "/work/new-project", kind: "execute" },
        },
      ],
    },
  })
  expect(rows[2]).toMatchObject({
    result: {
      output: "Fri Dec 18 08:45:20 UTC 2026\n",
      status: "completed",
      view: { exitCode: 0, kind: "execute" },
    },
  })
  expect(childPage?.earlier).toBeUndefined()
})

// The record of the call that started a child links it and names its task; what the child is
// doing comes from its own records alone, whatever that record says of it.
test("reads a subagent's state from its own rollout and later records, never from its spawn call's record: one that record says completed reads pending, then running while its own turn runs", async () => {
  const host = await viewer()
  try {
    await host.watch()
    const read = transcriptReader(NO_DELIVERIES)
    const spawn = {
      payload: {
        item: {
          agents_states: { [CHILD_THREAD]: { completed: "Already done." } },
          id: "call_spawn",
          prompt: "Print the date.",
          receiver_agents: [{ agent_nickname: "Aquinas", thread_id: CHILD_THREAD }],
          receiver_thread_ids: [CHILD_THREAD],
          status: "completed",
          tool: "spawn_agent",
          type: "CollabAgentToolCall",
        },
        type: "item_completed",
      },
      timestamp: "2026-11-14T00:00:00.000Z",
      type: "event_msg",
    }
    const listed = (): unknown =>
      host.frames().findLast((frame): frame is SubagentsFrame => frame.kind === "subagents")
        ?.subagents
    for (const event of read(JSON.stringify(spawn))) host.stream.event(event)
    expect(listed()).toEqual([
      {
        agent: "Aquinas",
        id: CHILD_THREAD,
        state: "pending",
        title: "Print the date.",
        toolCallId: "call_spawn",
      },
    ])
    // The child's own rollout: its session and its turn's start, and no end yet.
    for (const raw of childLines.slice(0, 2)) {
      for (const event of read(raw)) host.stream.childEvent?.(CHILD_THREAD, CHILD, event)
    }
    expect(minted(listed())).toEqual([
      {
        agent: "Aquinas",
        id: CHILD_THREAD,
        startedAt: pinnedAt("22.287"),
        state: "running",
        title: "Print the date.",
        toolCallId: "call_spawn",
        toolCount: 0,
        transcript: "minted",
      },
    ])
  } finally {
    host.stream.stop()
    await host.nats.close()
  }
})

/** A real Codex 0.171.0 rollout whose thread goal `thread/goal/set` set: Codex writes the goal's
 *  objective at the head of each turn, as an output with no call (`goal_objective`). */
const GOAL_ROLLOUT = join(FIXTURES, "rollout-0.171.0-goal.jsonl")
const GOAL_WORDS = "T2501-GOAL: keep each answer to one sentence."

test("shows each goal objective Codex 0.171.0 writes at a turn's head in its place, with its words under Codex goal, live and after a reload", async () => {
  const goalLines = readFileSync(GOAL_ROLLOUT, "utf8").trimEnd().split("\n")
  const host = await viewer()
  const restart = await viewer(1_800_000_000_000)
  try {
    await host.watch()
    const read = transcriptReader(NO_DELIVERIES)
    const reread = transcriptReader(NO_DELIVERIES)
    for (const raw of goalLines) {
      for (const event of read(raw)) host.stream.event(event)
      for (const event of reread(raw)) restart.stream.event(event)
    }
    await restart.watch()
    restart.nats.emit(
      agentStreamControlSubject(SESSION),
      JSON.stringify(replayRequest),
      "_INBOX.goal",
    )
    const replay: AgentStreamReplay = JSON.parse(
      await until("the goal rollout's replay", () => restart.nats.repliesOn("_INBOX.goal")[0]),
    )
    const goal = [
      { text: `Codex goal${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`, type: "text" },
      { text: GOAL_WORDS, type: "text" },
    ]
    for (const frames of [rowFrames(host.frames()), rowFrames(replay.frames)]) {
      const rows = shownRows(frames)
      expect(rows.map((row) => row.id)).toEqual([
        "e:fco_01a2881e-381a-7f43-87c1-82d577c98f7d",
        "e:msg_01a2881e-3833-7272-ab67-1258df392826",
        "01a2881e-3d12-7930-9b67-cb1fa2cbe862",
        "msg_0f3c1db0c482232d016b24e4ee5b6487d0b6b6dc8e6154b325",
        "e:fco_01a2881e-44a5-73b2-84f8-845d0e38c267",
      ])
      expect(rows[0]?.parts).toEqual(goal)
      expect(rows[4]?.parts).toEqual(goal)
    }
  } finally {
    host.stream.stop()
    restart.stream.stop()
    await host.nats.close()
    await restart.nats.close()
  }
})

const functionCall = (id: string, name: string, args: object): object => ({
  type: "response_item",
  payload: {
    arguments: JSON.stringify(args),
    call_id: `call_${id}`,
    id: `fc_${id}`,
    name,
    type: "function_call",
  },
})

// Each of the rollout's records of a turn's end is a turn boundary: the shared publisher draws
// each call of the turn with no result again, in its place, as incomplete.
const turnEnds = [
  ["turn_aborted", { reason: "interrupted", turn_id: "turn-stopped", type: "turn_aborted" }],
  ["task_complete", { turn_id: "turn-stopped", type: "task_complete" }],
] as const
test.each(turnEnds)(
  "draws a call whose turn ended with no result again at its %s, in its place, as incomplete",
  async (_record, payload) => {
    const frames = await rowsFor([
      turnStarted("turn-stopped"),
      functionCall("stopped", "exec_command", { cmd: "sleep 60" }),
      { type: "event_msg", payload },
    ])
    const drawn = frames.flatMap((frame) =>
      frame.kind === "message" && frame.message.id === "fc_stopped" ? [frame.message] : [],
    )
    expect(drawn.map((message) => message.parts)).toEqual([
      [expect.objectContaining({ kind: "execute", status: "in_progress", title: "sleep 60" })],
      [expect.objectContaining({ kind: "execute", status: "incomplete", title: "sleep 60" })],
    ])
    expect(drawn[1]?.at).toBe(drawn[0]?.at)
  },
)

// A row shaped as a person's, such as an Envoy message handed over while the turn runs, ends no
// turn: only the rollout's record of a turn's end, or the end of the process that wrote it, does.
test("keeps a call running across a user-shaped row its turn takes before the call's result", async () => {
  const frames = await rowsFor([
    turnStarted("turn-busy"),
    functionCall("busy", "exec_command", { cmd: "make test" }),
    userMessage("envoy-mid-turn", ENVOY_CARD),
  ])
  expect(shownRows(frames).map((row) => row.id)).toEqual(["fc_busy", "envoy-mid-turn"])
  expect(callStatuses(frames, "fc_busy")).toEqual(["in_progress"])
})

/** The first line of a rollout that keeps the record of every call Codex completes. */
const paginatedRollout = {
  type: "session_meta",
  payload: { cwd: "/work/new-project", history_mode: "paginated" },
}

/** The output Codex gives `exec_command` while its process runs on: its header, with the process's
 *  session id above `Output:`, and what the process wrote so far (core/src/tools/context.rs:
 *  555-577 at rust-v0.171.0). */
const RUNNING_OUTPUT =
  "Chunk ID: 7c1e2a\nWall time: 10.0012 seconds\nProcess running with session ID 7\nOriginal token count: 4\nOutput:\nrunning 12 tests\n"

/** What Codex answers an `exec_command` it refuses before it starts it, as it refuses `tty`
 *  where the config turns it off (core/src/tools/handlers/unified_exec/preparation.rs:185-189 at
 *  rust-v0.171.0): no record, and no header. */
const REFUSED_OUTPUT = "TTY execution is disabled by config; omit `tty` or set it to false."

/** The output Codex gives `exec_command` whose process exited while the call waited on it: its
 *  header, with the exit code above `Output:` (core/src/tools/context.rs:555-577 at
 *  rust-v0.171.0), and what the process wrote. */
const EXITED_OUTPUT =
  "Chunk ID: 3b9d41\nWall time: 1.2034 seconds\nProcess exited with code 2\nOriginal token count: 2\nOutput:\n1 failed\n"

/** A command `make test` whose output is `output`, and, with `record`, the record Codex completed
 *  for it once it exited with code 2, after that output. */
const commandBeforeRecord = (output: string, record: boolean): object[] => [
  functionCall("late", "exec_command", { cmd: "make test" }),
  {
    type: "response_item",
    payload: {
      call_id: "call_late",
      id: "fco_late",
      output,
      type: "function_call_output",
    },
  },
  ...(record
    ? [
        {
          type: "event_msg",
          payload: {
            completed_at_ms: 1_794_614_405_000,
            item: {
              aggregated_output: "1 failed\n",
              command: ["/bin/bash", "-lc", "make test"],
              cwd: "file:///work/new-project",
              exit_code: 2,
              id: "call_late",
              status: "failed",
              type: "CommandExecution",
            },
            started_at_ms: 1_794_614_400_000,
            type: "item_completed",
          },
        },
      ]
    : []),
]

/** A command `make test` whose output says it still runs (`commandBeforeRecord`). */
const runningCommand = (record: boolean): object[] => commandBeforeRecord(RUNNING_OUTPUT, record)

const resultsOf = (frames: readonly RowFrame[]) =>
  frames.flatMap((frame) => (frame.kind === "tool-result" ? [frame.result] : []))

// A command still running when Codex hands the model its first output completes its record when
// it exits, after that output; a rollout that keeps every command's record says it runs until
// then.
test("draws a command's result as running until the record Codex completed after its output, then again with the command's own output, its exit code and its failure", async () => {
  const results = resultsOf(await rowsFor([paginatedRollout, ...runningCommand(true)]))
  expect(results).toHaveLength(2)
  expect(results[0]).toMatchObject({
    isError: false,
    output: RUNNING_OUTPUT,
    status: "in_progress",
  })
  expect(results[0]?.endedAt).toBeUndefined()
  expect(results[1]).toMatchObject({
    at: results[0]?.at,
    endedAt: 1_794_614_405_000,
    isError: true,
    output: "1 failed\n",
    status: "failed",
    view: { exitCode: 2, kind: "execute" },
  })
})

// A process that exits while its call waits on it gives its exit code in the output, and Codex
// writes its record from a watcher of its own, which may come after that output
// (core/src/unified_exec/process_manager.rs:758-797, async_watcher.rs:155-243 at rust-v0.171.0).
test("draws a command whose output says its process exited before Codex completed its record as final, then again with the record's output, exit code and failure", async () => {
  const results = resultsOf(
    await rowsFor([paginatedRollout, ...commandBeforeRecord(EXITED_OUTPUT, true)]),
  )
  expect(results).toHaveLength(2)
  expect(results[0]).toMatchObject({ output: EXITED_OUTPUT, status: "completed" })
  expect(results[0]?.view).toBeUndefined()
  expect(results[1]).toMatchObject({
    at: results[0]?.at,
    endedAt: 1_794_614_405_000,
    isError: true,
    output: "1 failed\n",
    status: "failed",
    view: { exitCode: 2, kind: "execute" },
  })
})

/** The status of each tool-call part of the message `id`, as each frame drew it. */
const callStatuses = (frames: readonly RowFrame[], id: string) =>
  frames.flatMap((frame) =>
    frame.kind === "message" && frame.message.id === id
      ? frame.message.parts.flatMap((part) => (part.type === "tool-call" ? [part.status] : []))
      : [],
  )

// A turn's end does not end a command that runs on: it has its output, so it is no call with no
// result, and it runs until its record comes.
test("keeps a command that runs on past its turn's end running, and draws no call of it incomplete", async () => {
  const frames = await rowsFor([
    paginatedRollout,
    turnStarted("turn-running"),
    ...runningCommand(false),
    { type: "event_msg", payload: { turn_id: "turn-running", type: "task_complete" } },
  ])
  expect(resultsOf(frames).map((result) => result.status)).toEqual(["in_progress"])
  expect(callStatuses(frames, "fc_late")).toEqual(["in_progress"])
})

// A legacy rollout keeps no command's record (rollout/src/policy.rs:238-252 at rust-v0.171.0), so
// an output there is all the rollout says of the command.
test("draws a command's output in a rollout that keeps no command's record as its final result", async () => {
  const results = resultsOf(await rowsFor(runningCommand(false)))
  expect(results.map((result) => result.status)).toEqual(["completed"])
})

// The process that ran a command ends it: one an earlier process ran, whose record never came,
// never runs again.
test("draws a command an earlier process ran, whose record never came, as incomplete", async () => {
  const results = resultsOf(
    await rowsFor([paginatedRollout, ...runningCommand(false)], NO_DELIVERIES, 1_800_000_000_000),
  )
  expect(results.map((result) => result.status)).toEqual(["incomplete"])
})

test("shows an output whose call no row of the session names under Codex tool output, with its words", async () => {
  const frames = await rowsFor([
    {
      type: "response_item",
      payload: {
        call_id: "call_never_made",
        id: "fco_orphan",
        output: "Orphan words.",
        type: "function_call_output",
      },
    },
  ])
  expect(shownRows(frames)).toEqual([
    {
      id: "e:fco_orphan",
      parts: [
        { text: `Codex tool output${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`, type: "text" },
        { text: "Orphan words.", type: "text" },
      ],
    },
  ])
})

const patchCall = (id: string, patch: string): object => ({
  type: "response_item",
  payload: {
    call_id: `call_${id}`,
    id: `ctc_${id}`,
    input: patch,
    name: "apply_patch",
    type: "custom_tool_call",
  },
})

test("shows the lines of a patch that only adds a file from its arguments, from the new file's first line", async () => {
  const frames = await rowsFor([
    patchCall("add", "*** Begin Patch\n*** Add File: notes.md\n+# Notes\n+first\n*** End Patch"),
  ])
  expect(frames[0]?.kind === "message" && frames[0].message.parts).toEqual([
    expect.objectContaining({
      kind: "edit",
      view: {
        diff: {
          files: [
            {
              hunks: [
                {
                  lines: [
                    { kind: "added", text: "# Notes" },
                    { kind: "added", text: "first" },
                  ],
                  newStart: 1,
                  oldStart: 0,
                },
              ],
              path: "notes.md",
            },
          ],
        },
        kind: "edit",
        path: "notes.md",
      },
    }),
  ])
})

const legacyContexts = [
  [
    "# AGENTS.md instructions for /repo\n<INSTRUCTIONS>guide</INSTRUCTIONS>",
    "Codex AGENTS.md instructions",
  ],
  [" <ENVIRONMENT_CONTEXT>cwd</ENVIRONMENT_CONTEXT> ", "Codex environment"],
  ['<hook_prompt hook_run_id="hook-1">Retry</hook_prompt>', "Codex hook prompt"],
  ["<user_shell_command>pwd</user_shell_command>", "Codex shell command"],
  ["<turn_aborted>interrupted</turn_aborted>", "Codex turn interrupted"],
  ["<subagent_notification>done</subagent_notification>", "Codex agent message"],
  ["<external_client>context</external_client>", "Codex context"],
  ["<skill>instructions</skill>", "Codex context"],
  ['<codex_internal_context source="goal">goal</codex_internal_context>', "Codex context"],
  ["<goal_context>goal</goal_context>", "Codex context"],
  ["<recommended_plugins>plugin</recommended_plugins>", "Codex context"],
  [
    "Warning: The maximum number of unified exec processes you can keep open is 64.",
    "Codex context",
  ],
  [
    "Warning: apply_patch was requested via exec_command. Use the apply_patch tool instead of exec_command.",
    "Codex context",
  ],
  ["Warning: Your account was flagged for potentially high-risk cyber activity.", "Codex context"],
] as const

test.each(legacyContexts)(
  "shows old unannotated context %s with its sender %s",
  async (words, origin) => {
    const frames = await rowsFor([
      {
        type: "response_item",
        payload: {
          type: "message",
          id: "legacy",
          role: "user",
          content: [{ type: "input_text", text: words }],
        },
      },
    ])
    expect(frames).toHaveLength(1)
    expect(frames[0]).toMatchObject({
      message: {
        id: "e:legacy",
        role: "user",
        parts: [
          { type: "text", text: `${origin}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}` },
          // The directory an AGENTS.md heading names is a local path (`contextPaths`).
          { type: "text", text: words.replaceAll("/repo", "[local path]") },
        ],
      },
    })
  },
)

test("shows no row for an older rollout's unannotated words a person typed: its completed item is the visible copy", async () => {
  const frames = await rowsFor([
    {
      type: "response_item",
      payload: {
        type: "message",
        id: "legacy-person-input",
        role: "user",
        content: [{ type: "input_text", text: "Unannotated person's words." }],
      },
    },
  ])
  expect(frames).toEqual([])
})

// Codex writes `<model_switch>` and `<personality_spec>` only in developer messages
// (core/src/context/model_switch_instructions.rs:22-24, personality_spec_instructions.rs:20-22),
// so in a user message with no kinds the tag is a person's words.
test("shows no row for an older rollout's unannotated words a person typed that start with a prompt's tag", async () => {
  const frames = await rowsFor([
    {
      type: "response_item",
      payload: {
        type: "message",
        id: "legacy-person-tag",
        role: "user",
        content: [{ type: "input_text", text: "<model_switch> what is this tag?" }],
      },
    },
  ])
  expect(frames).toEqual([])
})

test("shows each item of an older rollout's unannotated user context message that bundles AGENTS.md and the environment under the sender its own words name", async () => {
  const agents = "# AGENTS.md instructions for /repo\n\n<INSTRUCTIONS>\nguide\n</INSTRUCTIONS>"
  const environment = "<environment_context>\n  <cwd>/repo</cwd>\n</environment_context>"
  const frames = await rowsFor([
    {
      type: "response_item",
      payload: {
        type: "message",
        id: "legacy-bundle",
        role: "user",
        content: [
          { type: "input_text", text: agents },
          { type: "input_text", text: environment },
        ],
      },
    },
  ])
  expect(frames).toHaveLength(2)
  expect(frames[0]).toMatchObject({
    message: {
      id: "e:legacy-bundle:0",
      role: "user",
      parts: [
        { type: "text", text: `Codex AGENTS.md instructions${AGENT_STREAM_SOURCE_HEADING_SUFFIX}` },
        { type: "text", text: agents.replace("/repo", "[local path]") },
      ],
    },
  })
  expect(frames[1]).toMatchObject({
    message: {
      id: "e:legacy-bundle:1",
      role: "user",
      parts: [
        { type: "text", text: `Codex environment${AGENT_STREAM_SOURCE_HEADING_SUFFIX}` },
        { type: "text", text: environment.replace("/repo", "[local path]") },
      ],
    },
  })
})

// A Stop-hook continuation is one user message with one hook prompt per blocking hook
// (core/src/session/turn.rs:571-578, protocol/src/items.rs:634-655), recorded with kind `unknown`.
test("shows each hook prompt of one Stop-hook continuation as its own row, with its own words", async () => {
  const prompts = [
    '<hook_prompt hook_run_id="hook-run-1">Run the tests first.</hook_prompt>',
    '<hook_prompt hook_run_id="hook-run-2">Update the changelog.</hook_prompt>',
  ]
  const frames = await rowsFor([
    {
      type: "response_item",
      payload: {
        type: "message",
        id: "stop-hook-continuation",
        role: "user",
        content: prompts.map((text) => ({ type: "input_text", text })),
        internal_chat_message_metadata_passthrough: { content_item_kinds: ["unknown", "unknown"] },
      },
    },
  ])
  expect(frames).toHaveLength(2)
  for (const [index, prompt] of prompts.entries())
    expect(frames[index]).toMatchObject({
      message: {
        id: `e:stop-hook-continuation:${index}`,
        role: "user",
        parts: [
          { type: "text", text: `Codex hook prompt${AGENT_STREAM_SOURCE_HEADING_SUFFIX}` },
          { type: "text", text: prompt },
        ],
      },
    })
})

test("shows an older rollout's compaction_summary item as a compaction", async () => {
  const frames = await rowsFor([
    {
      type: "response_item",
      payload: {
        type: "compaction_summary",
        id: "compaction-alias",
        encrypted_content: "ENCRYPTED_PRIVATE",
      },
    },
  ])
  expect(frames).toHaveLength(1)
  expect(frames[0]).toMatchObject({
    message: {
      id: "e:compaction-alias",
      role: "user",
      parts: [{ type: "text", text: `Codex compaction${AGENT_STREAM_SOURCE_HEADING_SUFFIX}` }],
    },
  })
})

// Codex 0.154.0 renders a full context as one developer message: the model switch goes first and
// a personality spec joins the bundle (core/src/session/mod.rs:4082-4118), each item with its own
// kind (core/src/context_manager/updates.rs:12-30). Only the prompt-bearing items lose their words.
const bundledInstructions = [
  [
    "a model switch first",
    ["model_switch.instructions", "permissions.instructions", "collaboration_mode.instructions"],
    0,
  ],
  [
    "a personality spec last",
    ["host_skills.instructions", "permissions.instructions", "personality.spec_instructions"],
    2,
  ],
] as const
test.each(bundledInstructions)(
  "shows the public instructions of one developer message that bundles %s, without the prompt's words",
  async (_label, kinds, prompt) => {
    const words: Record<string, string> = {
      "model_switch.instructions":
        "<model_switch>\nThe user was previously using a different model.\n\nSYSTEM_PROMPT_PRIVATE model switch\n</model_switch>",
      "personality.spec_instructions":
        "<personality_spec> Future messages should adhere to the following personality: \nSYSTEM_PROMPT_PRIVATE personality </personality_spec>",
      "permissions.instructions":
        "<permissions instructions>\nBUNDLED-PERMISSIONS-WORDS\n</permissions instructions>",
      "collaboration_mode.instructions":
        "<collaboration_mode>BUNDLED-COLLABORATION-WORDS</collaboration_mode>",
      "host_skills.instructions":
        "<skills_instructions>\nBUNDLED-SKILLS-WORDS\n</skills_instructions>",
    }
    const frames = await rowsFor([
      {
        type: "response_item",
        payload: {
          type: "message",
          id: "bundled-instructions",
          role: "developer",
          content: kinds.map((kind) => ({ type: "input_text", text: words[kind] })),
          internal_chat_message_metadata_passthrough: { content_item_kinds: [...kinds] },
        },
      },
    ])
    const shown = JSON.stringify(frames)
    for (const [index, kind] of kinds.entries()) {
      const marker = /BUNDLED-[A-Z]+-WORDS/.exec(words[kind] ?? "")?.[0]
      if (index === prompt) expect(shown).not.toContain("SYSTEM_PROMPT_PRIVATE")
      else if (marker === undefined) throw new Error(`the words of ${kind} hold no marker`)
      else expect(shown).toContain(marker)
    }
  },
)

// Codex 0.154.0 builds every user-role item of a full context into one message too
// (core/src/session/mod.rs:4134-4138), so a working directory with an AGENTS.md gives one message
// holding the AGENTS.md instructions and the environment context, each under its own kind.
test("shows each item of one user context message that bundles AGENTS.md and the environment under its own kind, with its own words", async () => {
  const frames = await rowsFor([
    {
      type: "response_item",
      payload: {
        type: "message",
        id: "bundled-user-context",
        role: "user",
        content: [
          {
            type: "input_text",
            text: "# AGENTS.md instructions for the project\n\n<INSTRUCTIONS>\nBUNDLED-AGENTS-WORDS\n</INSTRUCTIONS>",
          },
          {
            type: "input_text",
            text: "<environment_context>\n  BUNDLED-ENVIRONMENT-WORDS\n</environment_context>",
          },
        ],
        internal_chat_message_metadata_passthrough: {
          content_item_kinds: ["agents_md.instructions", "environments.environment_context"],
        },
      },
    },
  ])
  const rows = frames.flatMap((frame) => {
    if (frame.kind !== "message") return []
    const first = frame.message.parts[0]
    return [
      {
        heading: first?.type === "text" ? first.text : "",
        words: JSON.stringify(frame.message.parts.slice(1)),
      },
    ]
  })
  const agents = rows.find(
    (row) => row.heading === `Codex AGENTS.md instructions${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`,
  )
  const environment = rows.find(
    (row) => row.heading === `Codex environment${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`,
  )
  if (agents === undefined)
    throw new Error(`no Codex AGENTS.md instructions row: ${JSON.stringify(rows)}`)
  if (environment === undefined)
    throw new Error(`no Codex environment row: ${JSON.stringify(rows)}`)
  expect(agents.words).toContain("BUNDLED-AGENTS-WORDS")
  expect(agents.words).not.toContain("BUNDLED-ENVIRONMENT-WORDS")
  expect(environment.words).toContain("BUNDLED-ENVIRONMENT-WORDS")
  expect(environment.words).not.toContain("BUNDLED-AGENTS-WORDS")
})

// The inbox keeps the Send the hook delivered with the context that delivered it, so only that
// context's row is the Send's: a person who types the same words at the terminal later gets their
// own untagged row.
test("tags a hook Send's own row and not a later identical terminal message", async () => {
  const state = states()
  const inbox = codexInboxDirectory(state, SESSION)
  const wrapper = await hookContext(inbox, [{ content: "repeat", dispatchMessageId: "hook-send" }])
  const frames = await rowsFor(
    [
      developerContext("wrapper", "hooks.additional_context", wrapper),
      userMessage("terminal-repeat", "repeat", TYPED_CLIENT_ID),
    ],
    inboxDeliveries(state, SESSION),
  )
  const messages = frames.flatMap((frame) => (frame.kind === "message" ? [frame.message] : []))
  expect(messages.map((message) => message.dispatchMessageId)).toEqual(["hook-send", undefined])
})

test("keeps hiding every local path the session has had once a newer turn changes them, without changing cards or terminal words", async () => {
  const state = states()
  const inbox = codexInboxDirectory(state, SESSION)
  const card = "envoy:\n  message: From /home/second"
  const frames = await rowsFor(
    [
      { type: "session_meta", payload: { cwd: "/home/first" } },
      {
        type: "response_item",
        payload: {
          type: "message",
          id: "first",
          role: "developer",
          content: [{ type: "input_text", text: "From /home/first" }],
        },
      },
      {
        type: "turn_context",
        payload: { cwd: "/home/second", workspace_roots: ["/home/second", "/home/second-extra"] },
      },
      {
        type: "response_item",
        payload: {
          type: "message",
          id: "second",
          role: "developer",
          content: [{ type: "input_text", text: "/home/first /home/second /home/second-extra" }],
        },
      },
      queuedMessage(inbox, "card", card, { content: card, eventId: "card-event" }),
      userMessage("person", "From /home/second"),
    ],
    inboxDeliveries(state, SESSION),
  )
  const messages = frames.flatMap((frame) => (frame.kind === "message" ? [frame.message] : []))
  const developer = `${DEVELOPER_SENDERS_NOT_RECORDED}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`
  expect(messages.map((message) => message.parts)).toEqual([
    [
      { type: "text", text: developer },
      { type: "text", text: "From [local path]" },
    ],
    [
      { type: "text", text: developer },
      { type: "text", text: "[local path] [local path] [local path]" },
    ],
    [
      { type: "text", text: `Envoy message${AGENT_STREAM_SOURCE_HEADING_SUFFIX}` },
      { type: "text", text: "From /home/second" },
    ],
    [{ type: "text", text: "From /home/second" }],
  ])
})

/** Lines a real Codex 0.149.0, the last release whose rollout items carry no kind, wrote for one
 *  `codex exec` turn run against a stand-in model with one SessionStart hook of no plugin's: the
 *  turn's start, its developer message of two tagged instruction items, its environment, its turn
 *  context, the hook's context and the person's message. Byte for byte, but for the recording
 *  machine's work directory, written `/work/old-codex`, and Codex home, `/home/user/.codex`. */
const KINDLESS_ROLLOUT = readFileSync(join(FIXTURES, "rollout-0.149.0-kindless.jsonl"), "utf8")
  .trimEnd()
  .split("\n")
  .map((raw) => JSON.parse(raw))

test("shows each developer item of a recorded Codex 0.149.0 rollout, tagged instructions and a hook's context alike, whole under the senders not recorded", async () => {
  const content = (id: string): readonly { text: string }[] =>
    KINDLESS_ROLLOUT.find((line) => line.payload.id === id)?.payload.content ?? []
  const instructions = content("msg_01a28946-1fd8-7670-9cb8-75d887ba445b")
  const environment = content("msg_01a28946-1fd8-7670-9cb8-75e2be432a5a")
  const hook = content("msg_01a28946-2004-7bc0-880e-12df546764e5")
  expect(instructions.map((item) => item.text.slice(0, item.text.indexOf("\n")))).toEqual([
    "<skills_instructions>",
    "<permissions instructions>",
  ])
  expect(hook.map((item) => item.text)).toEqual(["PROBE CONTEXT FROM A SESSIONSTART HOOK"])
  // The work directory and every writable root the permissions item names are local paths.
  const words = (item: { text: string } | undefined) => ({
    type: "text",
    text: (item?.text ?? "")
      .replaceAll("/work/old-codex", "[local path]")
      .replaceAll("`/tmp`", "`[local path]`"),
  })
  const heading = {
    type: "text",
    text: `${DEVELOPER_SENDERS_NOT_RECORDED}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`,
  }

  expect(shownRows(await rowsFor(KINDLESS_ROLLOUT))).toEqual([
    {
      id: "e:msg_01a28946-1fd8-7670-9cb8-75d887ba445b:0",
      parts: [heading, words(instructions[0])],
    },
    {
      id: "e:msg_01a28946-1fd8-7670-9cb8-75d887ba445b:1",
      parts: [heading, words(instructions[1])],
    },
    {
      id: "e:msg_01a28946-1fd8-7670-9cb8-75e2be432a5a",
      parts: [
        { type: "text", text: `Codex environment${AGENT_STREAM_SOURCE_HEADING_SUFFIX}` },
        words(environment[0]),
      ],
    },
    { id: "e:msg_01a28946-2004-7bc0-880e-12df546764e5", parts: [heading, words(hook[0])] },
    {
      id: "01a28946-200a-7971-a08c-4da4dec609ce",
      parts: [{ type: "text", text: "Reply with one word." }],
    },
  ])
})

// Built, since no Codex release writes `<model_instructions>` with no kind: the tag is new in
// rust-v0.164.0, where Codex always writes it under `model.instructions`, and kinds came in
// rust-v0.150.0. So a kindless item that opens with the tag is another sender's words, here the
// recorded hook's context with the tag in front.
test("shows a kindless developer item that opens with Codex's model tag whole under the senders not recorded, never as Codex's", async () => {
  const id = "msg_01a28946-2004-7bc0-880e-12df546764e5"
  const text =
    "<model_instructions>\nThe current model is gpt-5.5.\nA HOOK'S OWN WORDS AFTER THE TAG\n</model_instructions>"
  const rollout = KINDLESS_ROLLOUT.map((line) =>
    line.payload?.id === id
      ? { ...line, payload: { ...line.payload, content: [{ type: "input_text", text }] } }
      : line,
  )
  const rows = shownRows(await rowsFor(rollout))
  expect(rows.find((row) => row.id === `e:${id}`)).toEqual({
    id: `e:${id}`,
    parts: [
      {
        type: "text",
        text: `${DEVELOPER_SENDERS_NOT_RECORDED}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`,
      },
      { type: "text", text },
    ],
  })
})

// The plugin's own SessionStart context is the hook's only by the plugin's `contexts/` record of
// it: the same words where no record names them are any hook's, a person's or another sender's.
test("shows the plugin's SessionStart words that no record names whole under the hook senders not recorded", async () => {
  const line = rollout.find((entry) => entry.payload.id === "session-start")
  const text = line?.payload.content[0]?.text
  if (typeof text !== "string") throw new Error("the rollout holds no SessionStart context")
  expect(shownRows(await rowsFor([line]))).toEqual([
    {
      id: "e:session-start",
      parts: [
        { type: "text", text: `${HOOK_SENDERS_NOT_RECORDED}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}` },
        { type: "text", text },
      ],
    },
  ])
})

/** An environment item as Codex 0.154.0 renders it, with `cwd` and `roots` as Codex writes them
 *  escaped for XML (core/src/context/world_state/environment.rs:250-319,
 *  core/src/context/environment_context.rs:59-67). */
const environmentContext = (cwd: string, roots: readonly string[]): string =>
  `<environment_context>\n  <cwd>${cwd}</cwd>\n  <shell>bash</shell>\n  <filesystem><workspace_roots>${roots.map((root) => `<root>${root}</root>`).join("")}</workspace_roots></filesystem>\n</environment_context>`

/** A user message of Codex's context, one item per `[kind, words]`. */
function userContext(id: string, items: readonly (readonly [string, string])[]): object {
  return {
    type: "response_item",
    payload: {
      type: "message",
      id,
      role: "user",
      content: items.map(([, text]) => ({ type: "input_text", text })),
      internal_chat_message_metadata_passthrough: {
        content_item_kinds: items.map(([kind]) => kind),
      },
    },
  }
}

/** A developer message of Codex's context with one item of `kind`. */
function developerContext(id: string, kind: string, text: string): object {
  return {
    type: "response_item",
    payload: {
      type: "message",
      id,
      role: "developer",
      content: [{ type: "input_text", text }],
      internal_chat_message_metadata_passthrough: { content_item_kinds: [kind] },
    },
  }
}

const turnStarted = (turnId: string): object => ({
  type: "event_msg",
  payload: { type: "task_started", turn_id: turnId },
})

// Codex 0.154.0 records a turn's context items before its turn_context
// (core/src/session/mod.rs:4340-4355), its developer message before its user one
// (core/src/context_manager/updates.rs:32-60), so they are the first to name a root or a new
// directory.
test("hides the paths a turn's own context items name before its turn_context names them", async () => {
  const frames = await rowsFor([
    { type: "session_meta", payload: { cwd: "/home/first" } },
    turnStarted("first-turn"),
    developerContext("first-apps", "apps.instructions", "Apps can read /home/o'brien."),
    // Only this item and the turn_context after it name the second root.
    userContext("first-context", [
      [
        "environments.environment_context",
        environmentContext("/home/first", ["/home/first", "/home/o&apos;brien"]),
      ],
    ]),
    {
      type: "turn_context",
      payload: { cwd: "/home/first", workspace_roots: ["/home/first", "/home/o'brien"] },
    },
    turnStarted("second-turn"),
    // The next turn moves to a directory that its AGENTS.md and environment items name first.
    userContext("second-context", [
      [
        "agents_md.instructions",
        "# AGENTS.md instructions for /home/second\n\n<INSTRUCTIONS>\nguide\n</INSTRUCTIONS>",
      ],
      [
        "environments.environment_context",
        environmentContext("/home/second", ["/home/second", "/home/second-extra"]),
      ],
    ]),
    {
      type: "turn_context",
      payload: { cwd: "/home/second", workspace_roots: ["/home/second", "/home/second-extra"] },
    },
  ])
  const hidden = environmentContext("[local path]", ["[local path]", "[local path]"])
  expect(shownRows(frames).map((row) => [row.id, row.parts[1]])).toEqual([
    ["e:first-apps", { type: "text", text: "Apps can read [local path]." }],
    ["e:first-context", { type: "text", text: hidden }],
    [
      "e:second-context:0",
      {
        type: "text",
        text: "# AGENTS.md instructions for [local path]\n\n<INSTRUCTIONS>\nguide\n</INSTRUCTIONS>",
      },
    ],
    ["e:second-context:1", { type: "text", text: hidden }],
  ])
})

// A world-state diff writes the permissions section before the environments one
// (core/src/session/world_state.rs:161-241), and in workspace-write mode the writable roots it
// lists hold the turn's directory (world_state.rs:186, prompts/src/permissions_instructions.rs:
// 328-343).
test("hides a new directory that a turn's permissions message names before its environment item and its turn_context do", async () => {
  const frames = await rowsFor([
    { type: "session_meta", payload: { cwd: "/home/first" } },
    turnStarted("second-turn"),
    developerContext(
      "second-permissions",
      "permissions.instructions",
      "<permissions instructions>\n`sandbox_mode` is `workspace-write`. The writable root is `/home/second`.\n</permissions instructions>",
    ),
    userContext("second-environment", [
      ["environments.environment_context", environmentContext("/home/second", ["/home/second"])],
    ]),
    { type: "turn_context", payload: { cwd: "/home/second", workspace_roots: ["/home/second"] } },
  ])
  expect(shownRows(frames).map((row) => [row.id, row.parts[1]])).toEqual([
    [
      "e:second-permissions",
      {
        type: "text",
        text: "<permissions instructions>\n`sandbox_mode` is `workspace-write`. The writable root is `[local path]`.\n</permissions instructions>",
      },
    ],
    [
      "e:second-environment",
      { type: "text", text: environmentContext("[local path]", ["[local path]"]) },
    ],
  ])
})

test("shows a turn's opening rows in order, with the paths its context names hidden, when the turn writes no turn_context", async () => {
  const frames = await rowsFor([
    turnStarted("answered-turn"),
    developerContext("answered-apps", "apps.instructions", "Apps can read /home/quiet."),
    userContext("answered-environment", [
      ["environments.environment_context", environmentContext("/home/quiet", ["/home/quiet"])],
    ]),
    ...personsMessage("answered-person", ["Go on."], [typed("Go on.")]),
    turnStarted("ended-turn"),
    developerContext("ended-apps", "apps.instructions", "Apps can still read /home/quiet."),
    { type: "event_msg", payload: { type: "task_complete", turn_id: "ended-turn" } },
  ])
  expect(shownRows(frames).map((row) => [row.id, row.parts.at(-1)])).toEqual([
    ["e:answered-apps", { type: "text", text: "Apps can read [local path]." }],
    [
      "e:answered-environment",
      { type: "text", text: environmentContext("[local path]", ["[local path]"]) },
    ],
    ["answered-person", { type: "text", text: "Go on." }],
    ["e:ended-apps", { type: "text", text: "Apps can still read [local path]." }],
  ])
})

// Codex 0.154.0 writes its marker of an interrupted turn as a developer item of kind
// `generic.turn_aborted` in a multi-agent V2 session, and as a user item of that kind elsewhere.
// Either is Codex saying the turn was stopped, never its instructions to the model.
test("shows Codex's developer marker of an interrupted turn as the turn interrupted, as its user marker shows", async () => {
  const developerWords = "The previous turn was interrupted on purpose."
  const userWords = "<turn_aborted>\nThe user interrupted the previous turn.\n</turn_aborted>"
  const frames = await rowsFor([
    developerContext("aborted-developer", "generic.turn_aborted", developerWords),
    userContext("aborted-user", [["generic.turn_aborted", userWords]]),
  ])
  const heading = {
    type: "text",
    text: `Codex turn interrupted${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`,
  }
  expect(shownRows(frames)).toEqual([
    { id: "e:aborted-developer", parts: [heading, { type: "text", text: developerWords }] },
    { id: "e:aborted-user", parts: [heading, { type: "text", text: userWords }] },
  ])
})

/** A person's message as Codex 0.154.0 records it, each item `user.text` unless it names its own
 *  kind, then the completed UserMessage of the same input (core/src/session/mod.rs:3323-3356,
 *  4554-4581). */
function personsMessage(
  id: string,
  items: readonly (string | { readonly text: string; readonly kind: string })[],
  input: readonly object[],
): [object, object] {
  const parts = items.map((item) =>
    typeof item === "string" ? { text: item, kind: "user.text" } : item,
  )
  return [
    {
      type: "response_item",
      payload: {
        type: "message",
        id: `${id}-input`,
        role: "user",
        content: parts.map(({ text }) => ({ type: "input_text", text })),
        internal_chat_message_metadata_passthrough: {
          content_item_kinds: parts.map(({ kind }) => kind),
        },
      },
    },
    {
      type: "event_msg",
      payload: { type: "item_completed", item: { type: "UserMessage", id, content: input } },
    },
  ]
}

/** Each message row's id and parts, in order. */
function shownRows(frames: readonly RowFrame[]): { id: string; parts: readonly unknown[] }[] {
  return frames.flatMap((frame) =>
    frame.kind === "message" ? [{ id: frame.message.id, parts: frame.message.parts }] : [],
  )
}

const codexContext = { type: "text", text: `Codex context${AGENT_STREAM_SOURCE_HEADING_SUFFIX}` }
const typed = (text: string): object => ({ type: "text", text, text_elements: [] })
const unreadPicture = (path: string): string =>
  `Codex could not read the local image at \`${path}\`: No such file or directory (os error 2)`

// Codex 0.154.0 writes these two notes only where it prepares a picture as it records it
// (protocol/src/models.rs:1711-1773), which it does not for a person's message
// (core/src/session/mod.rs:3323-3327); the plugin reads them by the same rule.
const pictureNotes = [
  [
    "a picture in a format it does not send",
    "/home/ada/Pictures/scan.heic",
    "Codex cannot attach image at `/home/ada/Pictures/scan.heic`: unsupported image `image/heic`.",
    "Codex cannot attach image at `[local path]`: unsupported image `image/heic`.",
  ],
  [
    "a picture it cannot decode",
    "/home/ada/Pictures/broken.png",
    "Image located at `/home/ada/Pictures/broken.png` is invalid: failed to decode image at /home/ada/Pictures/broken.png: Format error decoding Png: Invalid PNG signature.",
    "Image located at `[local path]` is invalid: failed to decode image at [local path]: Format error decoding Png: Invalid PNG signature.",
  ],
] as const
test.each(pictureNotes)(
  "shows Codex's note for %s as Codex context before the person's row",
  async (_label, path, note, shown) => {
    const frames = await rowsFor(
      personsMessage(
        "picture-note",
        ["Look at this.", note],
        [typed("Look at this."), { type: "local_image", path }],
      ),
    )
    expect(shownRows(frames)).toEqual([
      { id: "e:picture-note-input:1", parts: [codexContext, { type: "text", text: shown }] },
      { id: "picture-note", parts: [{ type: "text", text: "Look at this." }] },
    ])
  },
)

test("keeps words a person typed as theirs though they read as Codex's note for the picture they attach", async () => {
  const path = "/home/ada/Pictures/cat.png"
  const words = `Codex could not read the local image at \`${path}\`: Permission denied (os error 13)`
  const frames = await rowsFor(
    personsMessage(
      "typed-note",
      [words, unreadPicture(path)],
      [typed(words), { type: "local_image", path }],
    ),
  )
  expect(shownRows(frames)).toEqual([
    {
      id: "e:typed-note-input:1",
      parts: [codexContext, { type: "text", text: unreadPicture("[local path]") }],
    },
    { id: "typed-note", parts: [{ type: "text", text: words }] },
  ])
})

// In each test below, the note for the file the person attached shows, so the note that does not
// show is held back by the rule the test names.
test("shows no note for a file the person's message does not attach", async () => {
  const path = "/home/ada/Pictures/missing.png"
  const frames = await rowsFor(
    personsMessage(
      "unattached-note",
      ["Compare these.", unreadPicture("/home/ada/Pictures/other.png"), unreadPicture(path)],
      [typed("Compare these."), { type: "local_image", path }],
    ),
  )
  expect(shownRows(frames)).toEqual([
    {
      id: "e:unattached-note-input:2",
      parts: [codexContext, { type: "text", text: unreadPicture("[local path]") }],
    },
    { id: "unattached-note", parts: [{ type: "text", text: "Compare these." }] },
  ])
})

test("shows no sound's note for a file the person attached as a picture", async () => {
  const path = "/home/ada/Pictures/clip.png"
  const frames = await rowsFor(
    personsMessage(
      "media-note",
      [
        "Play this.",
        `Codex could not read the local audio at \`${path}\`: No such file or directory (os error 2)`,
        `Codex cannot attach audio at \`${path}\`: unsupported audio format; use wav, mp3, m4a, webm, or ogg.`,
        unreadPicture(path),
      ],
      [typed("Play this."), { type: "local_image", path }],
    ),
  )
  expect(shownRows(frames)).toEqual([
    {
      id: "e:media-note-input:3",
      parts: [codexContext, { type: "text", text: unreadPicture("[local path]") }],
    },
    { id: "media-note", parts: [{ type: "text", text: "Play this." }] },
  ])
})

test("gives the note of a message that holds only the picture the message's own id", async () => {
  const path = "/home/ada/Pictures/missing.png"
  const frames = await rowsFor(
    personsMessage("picture-only", [unreadPicture(path)], [{ type: "local_image", path }]),
  )
  expect(shownRows(frames)[0]).toEqual({
    id: "e:picture-only-input",
    parts: [codexContext, { type: "text", text: unreadPicture("[local path]") }],
  })
})

test("hides a relative path only where the note names it, keeping the note's own words", async () => {
  const frames = await rowsFor(
    personsMessage(
      "relative-note",
      ["Look at this.", unreadPicture("image")],
      [typed("Look at this."), { type: "local_image", path: "image" }],
    ),
  )
  expect(shownRows(frames)).toEqual([
    {
      id: "e:relative-note-input:1",
      parts: [codexContext, { type: "text", text: unreadPicture("[local path]") }],
    },
    { id: "relative-note", parts: [{ type: "text", text: "Look at this." }] },
  ])
})

// An app-server client may send an empty path, which Codex names as ``.
test("shows the note for an empty path with nothing hidden", async () => {
  const frames = await rowsFor(
    personsMessage(
      "empty-path-note",
      ["Look at this.", unreadPicture("")],
      [typed("Look at this."), { type: "local_image", path: "" }],
    ),
  )
  expect(shownRows(frames)).toEqual([
    {
      id: "e:empty-path-note-input:1",
      parts: [codexContext, { type: "text", text: unreadPicture("") }],
    },
    { id: "empty-path-note", parts: [{ type: "text", text: "Look at this." }] },
  ])
})

const PREPARATION_ERROR = "image content omitted because it could not be processed"

// Codex records the resize notice of a person's pictures as a message of its own, after the
// person's message and before its UserMessage (core/src/image_preparation.rs:155-168).
test("keeps the rollout's order around Codex's note: the message's items, then the resize notice, then the person's row", async () => {
  const notice =
    "<image_resize_notice>\nImage 1 of 1 in the preceding user message was resized from 4000x3000 to 2048x1536 pixels.\n</image_resize_notice>"
  const [message, completed] = personsMessage(
    "ordered-note",
    [
      "Compare these two.",
      unreadPicture("/home/ada/Pictures/a.png"),
      '<image name=[Image #2] path="/home/ada/Pictures/b.png">',
      { text: PREPARATION_ERROR, kind: "images.preparation_error" },
      "</image>",
    ],
    [
      typed("Compare these two."),
      { type: "local_image", path: "/home/ada/Pictures/a.png" },
      { type: "local_image", path: "/home/ada/Pictures/b.png" },
    ],
  )
  const frames = await rowsFor([
    message,
    {
      type: "response_item",
      payload: {
        type: "message",
        id: "resize-notice",
        role: "developer",
        content: [{ type: "input_text", text: notice }],
        internal_chat_message_metadata_passthrough: {
          content_item_kinds: ["images.resize_notice"],
        },
      },
    },
    completed,
  ])
  expect(shownRows(frames)).toEqual([
    {
      id: "e:ordered-note-input:1",
      parts: [codexContext, { type: "text", text: unreadPicture("[local path]") }],
    },
    {
      id: "e:ordered-note-input:3",
      parts: [codexContext, { type: "text", text: PREPARATION_ERROR }],
    },
    {
      id: "e:resize-notice",
      parts: [
        { type: "text", text: `Codex instructions${AGENT_STREAM_SOURCE_HEADING_SUFFIX}` },
        { type: "text", text: notice },
      ],
    },
    { id: "ordered-note", parts: [{ type: "text", text: "Compare these two." }] },
  ])
})

test("shows the other rows of a message whose turn ends with no UserMessage, and none of its notes", async () => {
  const [flushed] = personsMessage(
    "flushed-note",
    [
      "Look at this.",
      unreadPicture("/home/ada/Pictures/a.png"),
      { text: PREPARATION_ERROR, kind: "images.preparation_error" },
    ],
    [],
  )
  // The next turn's UserMessage attaches the first message's picture too, and shows only its
  // own message's note.
  const next = personsMessage(
    "next-note",
    ["And this one.", unreadPicture("/home/ada/Pictures/b.png")],
    [
      typed("And this one."),
      { type: "local_image", path: "/home/ada/Pictures/a.png" },
      { type: "local_image", path: "/home/ada/Pictures/b.png" },
    ],
  )
  const frames = await rowsFor([
    { type: "event_msg", payload: { type: "task_started", turn_id: "flushed-turn" } },
    flushed,
    { type: "event_msg", payload: { type: "task_complete", turn_id: "flushed-turn" } },
    { type: "event_msg", payload: { type: "task_started", turn_id: "next-turn" } },
    ...next,
  ])
  expect(shownRows(frames)).toEqual([
    {
      id: "e:flushed-note-input:2",
      parts: [codexContext, { type: "text", text: PREPARATION_ERROR }],
    },
    {
      id: "e:next-note-input:1",
      parts: [codexContext, { type: "text", text: unreadPicture("[local path]") }],
    },
    { id: "next-note", parts: [{ type: "text", text: "And this one." }] },
  ])
})

/** A completed UserMessage of `words`, as Codex records what was typed or queued, with the client
 *  id `clientId` where it has one: a version-4 one where a person typed it at Codex's terminal,
 *  a version-7 one where `codex queue` was handed it (`queueClientId`). */
function userMessage(id: string, words: string, clientId?: string): object {
  return {
    type: "event_msg",
    payload: {
      type: "item_completed",
      item: {
        type: "UserMessage",
        id,
        ...(clientId === undefined ? {} : { client_id: clientId }),
        content: [typed(words)],
      },
    },
  }
}

/** The client id a message typed at Codex's terminal carries (version 4). */
const TYPED_CLIENT_ID = "8b73ada1-99dd-4315-9f41-a8da79cae2a5"

const ENVOY_CARD = "envoy:\n  from: alice\n  message: deploy failed"

test("shows a person's message that only starts with an Envoy card block as their own row, with all of its words", async () => {
  const words = `${ENVOY_CARD}\n\nWhat should we do?`
  const frames = await rowsFor([userMessage("card-then-words", words)])
  expect(shownRows(frames)).toEqual([
    { id: "card-then-words", parts: [{ type: "text", text: words }] },
  ])
})

/** The card `renderInbound` writes for a person's edit of a document with the diff `diff`. */
function editCard(diff: string, cut: boolean): string {
  return renderInbound(
    JSON.stringify({
      event_id: "edit-event",
      source: "dispatch",
      source_event_id: "1",
      topic: legacyDispatchIssueSubject("ACME-1", ">"),
      dedupe_key: "dispatch.ACME-1.1",
      issued_at: 1,
      payload_summary: "Dispatch update",
      trace_id: "trace-edit",
      payload: JSON.stringify({
        id: 1,
        issue_key: "ACME-1",
        seq: 7,
        type: "artifact.human_edited",
        actor: { kind: "user", id: "person@example.com" },
        notify: true,
        created_at: "2026-11-14T00:00:00Z",
        payload: {
          artifact_id: "artifact-1",
          name: "spec.md",
          from_version: 4,
          to_version: 7,
          editors: ["person@example.com"],
          diff,
          diff_truncated: cut,
        },
      }),
    }),
    SESSION,
  ).content
}

const DIFF =
  "--- previous\n+++ current\n@@ -1 +1 @@\n-The export runs at 02:00.\n+It runs at 04:00.\n"

// Each ending is the one `renderInbound` writes after a card's TOON block: the diff of a person's
// edit. A Dispatch card shows whole.
const cardEndings = [
  ["a person's edit's diff", editCard(DIFF, false), `${DIFF}\`\`\``],
  ["a diff Dispatch cut", editCard(DIFF, true), "```\n(diff cut at 4,096 bytes)"],
  ["the cut note alone", editCard("", true), "\n\n(diff cut at 4,096 bytes)"],
] as const
test.each(cardEndings)(
  "shows a whole Envoy card block that ends with %s, which codex queue was handed, as the Envoy row",
  async (_label, words, ending) => {
    expect(words.startsWith("envoy:\n")).toBe(true)
    expect(words.endsWith(ending)).toBe(true)
    const state = states()
    const inbox = codexInboxDirectory(state, SESSION)
    const frames = await rowsFor(
      [queuedMessage(inbox, "whole-card", words, { content: words, eventId: "edit-event" })],
      inboxDeliveries(state, SESSION),
    )
    expect(shownRows(frames)).toEqual([
      {
        id: "e:whole-card",
        parts: [
          { type: "text", text: expect.stringMatching(/^Envoy message/) },
          { type: "text", text: words },
        ],
      },
    ])
  },
)

// A whole card a person typed or pasted has no record of the plugin's under its client id,
// whatever the session's inbox kept of the same card queued earlier under the plugin's own id: a
// person's message typed at Codex's terminal carries a version-4 client id, and a line a person
// queued by hand while the plugin follows the session carries a version-7 one the plugin never
// gave a line. A record in another session's inbox names none of this session's rows.
const typedCards = [
  ["typed at the terminal", TYPED_CLIENT_ID, "this"],
  ["with no client id", undefined, "this"],
  [
    "queued by hand while the plugin follows the session",
    queueClientId(QUEUED_AT + 30_001),
    "this",
  ],
  ["queued for another session", queueClientId(QUEUED_AT + 40), "other"],
] as const
test.each(typedCards)(
  "shows a whole Envoy card block a person sent %s as their own row, with all of its words",
  async (_label, clientId, inboxOf) => {
    const words = editCard(DIFF, false)
    const session = states()
    const other = states()
    recordQueued(
      codexInboxDirectory(inboxOf === "this" ? session : other, SESSION),
      queueClientId(QUEUED_AT + 40),
      words,
      { content: words },
    )
    recordFollowing(codexInboxDirectory(session, SESSION), "this process", QUEUED_AT)
    const frames = await rowsFor(
      [userMessage("typed-card", words, clientId)],
      inboxDeliveries(session, SESSION, () => true),
    )
    expect(shownRows(frames)).toEqual([
      { id: "typed-card", parts: [{ type: "text", text: words }] },
    ])
  },
)

// Queued while no record of following covers it, the line may be an older plugin's, which kept
// no record by its id: its sender is not recorded, and it shows whole under that label.
test("shows a whole Envoy card block queued while no record of following covers it under the label, with all of its words", async () => {
  const words = editCard(DIFF, false)
  const frames = await rowsFor(
    [userMessage("queued-card", words, queueClientId(QUEUED_AT + 30_001))],
    inboxDeliveries(states(), SESSION),
  )
  expect(shownRows(frames)).toEqual([
    {
      id: "e:queued-card",
      parts: [
        {
          type: "text",
          text: `sender not recorded: a person, another session, Dispatch or a notice${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`,
        },
        { type: "text", text: words },
      ],
    },
  ])
})

/** The message rows, by Dispatch tag, id and parts, of the hook context `context`, read with what
 *  the session's inbox kept (`deliveries`). */
async function contextRows(context: string, deliveries: CodexDeliveries) {
  const frames = await rowsFor(
    [developerContext("wrapper", "hooks.additional_context", context)],
    deliveries,
  )
  return frames.flatMap((frame) =>
    frame.kind === "message"
      ? [
          {
            dispatchMessageId: frame.message.dispatchMessageId,
            id: frame.message.id,
            parts: frame.message.parts,
          },
        ]
      : [],
  )
}

/** The message rows of one hook context that took `items` out of the inbox of `SESSION` under the
 *  plugin state directory `delivering`, read with what that session's inbox under `reading` kept. */
async function hookRows(
  items: readonly CodexInboxItem[],
  delivering: string = states(),
  reading: string = delivering,
) {
  return contextRows(
    await hookContext(codexInboxDirectory(delivering, SESSION), items),
    inboxDeliveries(reading, SESSION),
  )
}

// The inbox keeps each message the hook delivered whole, so a person's message holds every word
// they wrote, cards they pasted, blank lines and a line that reads as a Dispatch item's own
// among them, and the Envoy message after it keeps its place and its sender.
const pastedCards = [
  ["a card they pasted", `Look at this:\n\n${ENVOY_CARD}\n\nWhat should we do?`],
  [
    "two cards they pasted",
    `Compare:\n\n${ENVOY_CARD}\n\nenvoy:\n  from: bob\n  message: deploy passed\n\nWhich one?`,
  ],
  [
    "a Dispatch item's line they typed",
    "My own question.\n\nA person wrote to you from Dispatch (message 0000-typed-by-me):\nThis line is mine too.",
  ],
] as const
test.each(pastedCards)(
  "shows a person's message the hook delivered with %s as one row of all of its words",
  async (_label, words) => {
    expect(
      await hookRows([
        { content: words, dispatchMessageId: "hook-send" },
        { content: "envoy:\n  from: carol\n  message: on it", eventId: "carol-event" },
      ]),
    ).toEqual([
      { dispatchMessageId: "hook-send", id: "wrapper:0", parts: [{ type: "text", text: words }] },
      {
        dispatchMessageId: undefined,
        id: "e:wrapper:1",
        parts: [
          { type: "text", text: `Envoy message from carol${AGENT_STREAM_SOURCE_HEADING_SUFFIX}` },
          { type: "text", text: "on it" },
        ],
      },
    ])
  },
)

// Two Sends the hook delivered at once are two rows, each with its own tag, though the first one's
// words hold the very line the hook wrote before the second.
test("shows two Sends one hook context delivered as two rows, though the first quotes the second's own line", async () => {
  const first =
    "First.\n\nA person wrote to you from Dispatch (message second-send):\nStill the first."
  expect(
    await hookRows([
      { content: first, dispatchMessageId: "first-send" },
      { content: "Second.", dispatchMessageId: "second-send" },
    ]),
  ).toEqual([
    { dispatchMessageId: "first-send", id: "wrapper:0", parts: [{ type: "text", text: first }] },
    {
      dispatchMessageId: "second-send",
      id: "wrapper:1",
      parts: [{ type: "text", text: "Second." }],
    },
  ])
})

/** The commit of `main` whose own `putInbox` and `takeInbox` wrote the fixture
 *  `fixtures/codex/main-hook-context`: the files its hook left in `taken/` for one hook context
 *  that carried an agent's card and then a person's Dispatch message, and that context. */
const MAIN_COMMIT = "b29a7d9a77a56035638243b50edeec6829a8f2cc"
const MAIN_CONTEXT = join(FIXTURES, "main-hook-context")
const BOTH_SESSION = "01a1d759-0000-7000-8000-0000000c0de5"
const BOTH_PEER = "01a1d759-1111-7000-8000-00000000a6e7"
const BOTH_MESSAGE = "01a1d759-2222-7000-8000-00000000d15c"
const BOTH_WORDS = "Hold the merge until the release notes are in."

/** The row of the agent's card as the item `id` of a hook context, under its sender. */
function cardRow(id: string) {
  return {
    dispatchMessageId: undefined,
    id,
    parts: [
      {
        type: "text" as const,
        text: `Envoy message from ${BOTH_PEER} (Reviewer)${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`,
      },
      { type: "text" as const, text: "Build 41 is green; merge it when you are ready." },
    ],
  }
}

/** The rows a context that carried the agent's card and then the person's message shows, each
 *  under its own sender. */
const BOTH_ROWS = [
  cardRow("e:wrapper:0"),
  {
    dispatchMessageId: BOTH_MESSAGE,
    id: "wrapper:1",
    parts: [{ type: "text" as const, text: BOTH_WORDS }],
  },
]

test(`shows one hook context of main's plugin that carried an agent's card and a person's Dispatch message as each message under its own sender, named by the taken files main's own code at ${MAIN_COMMIT} wrote`, async () => {
  const state = states()
  const inbox = codexInboxDirectory(state, SESSION)
  mkdirSync(inbox, { recursive: true })
  cpSync(join(MAIN_CONTEXT, "taken"), join(inbox, "taken"), { recursive: true })
  expect(
    await contextRows(
      readFileSync(join(MAIN_CONTEXT, "context.txt"), "utf8"),
      inboxDeliveries(state, SESSION),
    ),
  ).toEqual(BOTH_ROWS)
})

/** An agent's `envoy_send` to the session, as this checkout's plugin puts it in the inbox. */
const AGENT_CARD: CodexInboxItem = {
  content: renderInbound(
    JSON.stringify({
      dedupe_key: `agent.${BOTH_SESSION}.evt-agent-card`,
      event_id: "evt-agent-card",
      issued_at: 1_794_614_400_000,
      payload: "Build 41 is green; merge it when you are ready.",
      payload_summary: "Build 41 is green; merge it when you are ready.",
      sender: { session_id: BOTH_PEER, title: "Reviewer" },
      source: "agent",
      source_event_id: "src-agent-card",
      source_session: BOTH_PEER,
      topic: `notifications.agent.${BOTH_SESSION}`,
      trace_id: "trace-agent-card",
    }),
    BOTH_SESSION,
  ).content,
  eventId: "evt-agent-card",
}

/**
 * The context this checkout's plugin writes for an agent's card and then a person's Dispatch
 * message that its delivery put into the inbox while the turn ran, which its `PostToolUse` hook,
 * run as Codex runs it, took into one context; and the inbox, which keeps the hook's record of the
 * context and the files it took.
 */
async function headContext(): Promise<{
  readonly context: string
  readonly inbox: string
  readonly deliveries: CodexDeliveries
}> {
  const pluginData = states()
  const inbox = codexInboxDirectory(pluginData, BOTH_SESSION)
  const delivery = createCodexDelivery({
    sessionId: () => BOTH_SESSION,
    inboxDirectory: (sessionId) => codexInboxDirectory(pluginData, sessionId),
    queue: () => Promise.reject(new Error("the turn runs on, so nothing is queued")),
    warn: () => undefined,
    pollMs: 20,
  })
  try {
    delivery.turnStarted()
    const waiting = (count: number): Promise<boolean> =>
      until(`${count} lines waiting`, () =>
        existsSync(join(inbox, "waiting")) && readdirSync(join(inbox, "waiting")).length === count
          ? true
          : undefined,
      )
    const writes = [delivery.deliver(AGENT_CARD)]
    await waiting(1)
    writes.push(
      delivery.deliver({
        content: BOTH_WORDS,
        dispatchMessageId: BOTH_MESSAGE,
        eventId: "evt-person-message",
        take: { messageId: BOTH_MESSAGE, sessionId: BOTH_SESSION },
      }),
    )
    await waiting(2)
    const hook = Bun.spawn(
      [process.execPath, join(import.meta.dir, "..", "hooks", "codex-tool-hook.ts")],
      {
        env: { ...NO_TRANSPILER_CACHE, PATH: process.env["PATH"] ?? "", PLUGIN_DATA: pluginData },
        stdin: new TextEncoder().encode(
          JSON.stringify({
            hook_event_name: "PostToolUse",
            session_id: BOTH_SESSION,
            transcript_path: rolloutOf(inbox),
          }),
        ),
        stdout: "pipe",
        stderr: "pipe",
      },
    )
    const [printed, errors, exited] = await Promise.all([
      new Response(hook.stdout).text(),
      new Response(hook.stderr).text(),
      hook.exited,
    ])
    if (exited !== 0 || errors !== "") throw new Error(`the hook failed: ${errors}`)
    await Promise.all(writes)
    return {
      context: JSON.parse(printed).hookSpecificOutput.additionalContext,
      deliveries: inboxDeliveries(pluginData, BOTH_SESSION),
      inbox,
    }
  } finally {
    await delivery.stop()
  }
}

// The hook's record alone names the messages: with no taken file to name them, a record that does
// not would leave the context under the label.
test("shows one hook context of this plugin that carried an agent's card and a person's Dispatch message as each message under its own sender, named by the hook's record alone", async () => {
  const { context, deliveries, inbox } = await headContext()
  rmSync(join(inbox, "taken"), { recursive: true })
  expect(await contextRows(context, deliveries)).toEqual(BOTH_ROWS)
})

// With no record, the context's words cannot tell what the plugin delivered from words a hook, a
// person or another session wrote that read the same.
test("shows one hook context that carried an agent's card and a person's Dispatch message whole, under the label of no recorded sender, once every record of it is removed", async () => {
  const { context, deliveries, inbox } = await headContext()
  rmSync(join(inbox, "taken"), { recursive: true })
  rmSync(join(inbox, "contexts"), { recursive: true })
  const main = readFileSync(join(MAIN_CONTEXT, "context.txt"), "utf8")
  for (const [words, reading] of [
    [context, deliveries],
    [main, inboxDeliveries(states(), SESSION)],
  ] as const) {
    expect(await contextRows(words, reading)).toEqual([
      {
        dispatchMessageId: undefined,
        id: "e:wrapper",
        parts: [
          {
            type: "text",
            text: `senders not recorded: a hook, a person, another session, Dispatch or a notice${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`,
          },
          { type: "text", text: words },
        ],
      },
    ])
  }
})

// A SessionStart context past Codex's cap leaves its rest waiting as lines, which a later hook takes
// with whatever else waits: the last of them and an agent's card can share one context.
test("shows one hook context that carried the last rest line of a SessionStart context and an agent's card as the rest under the plugin's hook and the card under its sender", async () => {
  const state = states()
  const inbox = codexInboxDirectory(state, SESSION)
  const rollout = rolloutOf(inbox)
  const text = Array.from({ length: 4_000 }, (_, index) => `- ask ${index}`).join("\n")
  expect(Buffer.byteLength(text)).toBeGreaterThan(HOOK_CONTEXT_MAX_BYTES)
  await startContext(inbox, text, rollout)
  const waiting = (): string[] => readdirSync(join(inbox, "waiting"))
  expect(waiting().length).toBeGreaterThan(1)
  while (waiting().length > 1)
    await takeInbox(inbox, "hook", HOOK_CONTEXT_MAX_BYTES, false, rollout)
  await putInbox(inbox, AGENT_CARD)
  const taken = (await takeInbox(inbox, "hook", HOOK_CONTEXT_MAX_BYTES, false, rollout)).map(
    ({ item }) => item,
  )
  const [rest, card] = taken
  expect(taken).toHaveLength(2)
  if (rest === undefined) throw new Error("the hook took no rest line")
  expect(rest.start).toBe(true)
  expect(text.endsWith(rest.content)).toBe(true)
  expect(card).toEqual(AGENT_CARD)
  rmSync(join(inbox, "taken"), { recursive: true })
  expect(await contextRows(inboxContext(taken), inboxDeliveries(state, SESSION))).toEqual([
    {
      dispatchMessageId: undefined,
      id: "e:wrapper:0",
      parts: [
        { type: "text" as const, text: `Codex hook${AGENT_STREAM_SOURCE_HEADING_SUFFIX}` },
        { type: "text" as const, text: rest.content },
      ],
    },
    cardRow("e:wrapper:1"),
  ])
})

test("shows an Envoy message the hook delivered that reads as no card under Envoy, apart from the Send before it", async () => {
  const block = 'envoy:\n  message: "unterminated'
  expect(
    await hookRows([
      { content: "Hi.", dispatchMessageId: "hook-send" },
      { content: block, eventId: "block-event" },
    ]),
  ).toEqual([
    { dispatchMessageId: "hook-send", id: "wrapper:0", parts: [{ type: "text", text: "Hi." }] },
    {
      dispatchMessageId: undefined,
      id: "e:wrapper:1",
      parts: [
        { type: "text", text: `Envoy message${AGENT_STREAM_SOURCE_HEADING_SUFFIX}` },
        { type: "text", text: block },
      ],
    },
  ])
})

// Only a context this session's own hook handed Codex is read as the messages it delivered. Any
// other text of the same shape, such as one another session's inbox kept, is shown whole under a
// label that names no sender.
test("shows a hook context this session's inbox kept no record of as one row under the label, with no tag", async () => {
  const items = [{ content: "Mine.", dispatchMessageId: "other-session-send" }]
  expect(await hookRows(items, states(), states())).toEqual([
    {
      dispatchMessageId: undefined,
      id: "e:wrapper",
      parts: [
        { type: "text", text: `${HOOK_SENDERS_NOT_RECORDED}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}` },
        { type: "text", text: inboxContext(items) },
      ],
    },
  ])
})

const spill = temporaryDirectory("codex-kinds-spill")

// `codex queue` takes each text through `fitArgument`, which keeps the start of a text past its
// bound and names the file under this plugin's state that holds all of it.
const cutCards = [
  [
    "whose start reads as a card, with the words of that start",
    "envoy:\n  from: alice\n  message: ",
    "The deploy failed. ".repeat(6_000),
    "Envoy message from alice",
    true,
  ],
  [
    "whose start does not read as a card, with that start",
    'envoy:\n  from: alice\n  message: "',
    `${"x".repeat(100_000)}"`,
    "Envoy message",
    false,
  ],
] as const
test.each(cutCards)(
  "shows a card codex queue was handed cut %s and the file that holds it hidden",
  async (_label, opening, words, origin, decodes) => {
    const card = `${opening}${words}`
    const queued = fitArgument(card, join(spill, "long-messages"))
    const start = queued.slice(0, queued.lastIndexOf("\n\n"))
    const state = states()
    const inbox = codexInboxDirectory(state, SESSION)
    const frames = await rowsFor(
      [queuedMessage(inbox, "cut-card", queued, { content: card, eventId: "cut-event" })],
      inboxDeliveries(state, SESSION),
    )
    expect(JSON.stringify(frames)).not.toContain(spill)
    expect(shownRows(frames)).toEqual([
      {
        id: "e:cut-card",
        parts: [
          { type: "text", text: `${origin}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}` },
          {
            type: "text",
            text: `${decodes ? start.slice(opening.length) : start}${spilledEnding(Buffer.byteLength(card), "[local path]")}`,
          },
        ],
      },
    ])
  },
)

// The start of a cut card and its last line are words a person can paste too: with no record of
// the plugin's for them, they are the person's, every word of them.
test("shows a person's message of a cut card's start and its last line as their own, with all of its words", async () => {
  const card = `envoy:\n  from: alice\n  message: ${"The deploy failed. ".repeat(6_000)}`
  const pasted = fitArgument(card, join(spill, "pasted-cut"))
  const frames = await rowsFor(
    [userMessage("pasted-cut", pasted, TYPED_CLIENT_ID)],
    inboxDeliveries(states(), SESSION),
  )
  expect(shownRows(frames)).toEqual([{ id: "pasted-cut", parts: [{ type: "text", text: pasted }] }])
})

// A card `codex queue` was handed cut keeps only the start of its TOON block, since a card's diff
// holds at most 4,096 bytes: words a person wrote after a card they pasted are no card's.
const longMessages = [
  [
    "plain-log",
    "a person's message",
    `Please read this log:\n${"The deploy failed at step four.\n".repeat(4_000)}`,
  ],
  [
    "pasted-card",
    "a person's message that starts with a card they pasted",
    `envoy:\n  from: bob\n  message: build broke\n\nHere is the whole log:\n${"log line\n".repeat(12_000)}`,
  ],
] as const
test.each(longMessages)(
  "shows %s: %s codex queue was handed cut as their own, tagged, with the file that holds it hidden",
  async (name, _label, words) => {
    const directory = join(spill, name)
    const queued = fitArgument(words, directory)
    const [file] = readdirSync(directory)
    const state = states()
    const inbox = codexInboxDirectory(state, SESSION)
    const frames = await rowsFor(
      [queuedMessage(inbox, name, queued, { content: words, dispatchMessageId: `send-${name}` })],
      inboxDeliveries(state, SESSION),
    )
    expect(JSON.stringify(frames)).not.toContain(spill)
    expect(
      frames.map((frame) => (frame.kind === "message" ? frame.message.dispatchMessageId : "none")),
    ).toEqual([`send-${name}`])
    expect(shownRows(frames)).toEqual([
      {
        id: name,
        parts: [
          { type: "text", text: queued.replace(join(directory, file ?? ""), "[local path]") },
        ],
      },
    ])
  },
)

/** Codex's permissions instructions for a workspace-write session with two writable roots and
 *  a denied path and glob, as prompts/src/permissions_instructions.rs:140-173 and :328-366 write
 *  them, between the fragment's tags (context-fragments/src/fragment.rs:91-99). */
const PERMISSIONS = [
  "<permissions instructions>",
  "Filesystem sandboxing defines which files can be read or written. `sandbox_mode` is `workspace-write`: The sandbox permits reading files, and editing files in `cwd` and `writable_roots`. Editing files in other directories requires approval. Network access is restricted.",
  "Approval policy is currently never.",
  " The writable roots are `/home/ada/notes`, `/home/ada/work`.",
  "## Denied filesystem reads",
  "The active permission profile denies reading these paths/globs. Do not request escalation or additional permissions to read them; these denials are policy restrictions.",
  "- path `/home/ada/.ssh`",
  "- glob `**/*.pem`",
  "</permissions instructions>",
].join("\n")

// A world-state change mid-turn writes the permissions before the environment and starts no turn
// (core/src/session/mod.rs:3416-3448), so the permissions row names its own paths.
// With no kinds, the tag tells no sender: the item is Codex's instructions or a hook's context.
const permissionsKinds = [
  ["with its kind", "Codex instructions", ["permissions.instructions"]],
  ["by its tag on a rollout with no kinds", DEVELOPER_SENDERS_NOT_RECORDED, undefined],
] as const
test.each(permissionsKinds)(
  "hides the writable roots and the denied paths of a permissions item found %s, under %s",
  async (_label, origin, kinds) => {
    const frames = await rowsFor([
      {
        type: "response_item",
        payload: {
          type: "message",
          id: "permissions",
          role: "developer",
          content: [{ type: "input_text", text: PERMISSIONS }],
          ...(kinds === undefined
            ? {}
            : { internal_chat_message_metadata_passthrough: { content_item_kinds: kinds } }),
        },
      },
      developerContext("later", "apps.instructions", "Never open /home/ada/.ssh/id_ed25519."),
    ])
    const hidden = PERMISSIONS.replace("`/home/ada/notes`", "`[local path]`")
      .replace("`/home/ada/work`", "`[local path]`")
      .replace("`/home/ada/.ssh`", "`[local path]`")
    expect(hidden).toContain("- glob `**/*.pem`")
    expect(shownRows(frames)).toEqual([
      {
        id: "e:permissions",
        parts: [
          { type: "text", text: `${origin}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}` },
          { type: "text", text: hidden },
        ],
      },
      {
        id: "e:later",
        parts: [
          { type: "text", text: `Codex instructions${AGENT_STREAM_SOURCE_HEADING_SUFFIX}` },
          { type: "text", text: "Never open [local path]/id_ed25519." },
        ],
      },
    ])
  },
)

const fixtureLines = (...path: string[]): string[] =>
  readFileSync(join(FIXTURES, ...path), "utf8")
    .trimEnd()
    .split("\n")

/** The subagent lists each `subagents` frame of `frames` sent, in order. */
const subagentLists = (frames: readonly AgentStreamFrame[]) =>
  frames.flatMap((frame) => (frame.kind === "subagents" ? [frame.subagents] : []))

/** The states of each list, the same one in a row counted once. */
const stateRuns = (lists: readonly (readonly { state: string }[])[]): string[] =>
  lists
    .map((list) => list.map((entry) => entry.state).join())
    .filter((state, index, states) => state !== states[index - 1])

/** The tool-call part each call row of `frames` last drew, by its tool's name. */
const lastCalls = (frames: readonly RowFrame[]) =>
  new Map(
    frames.flatMap((frame) =>
      frame.kind === "message"
        ? frame.message.parts.flatMap((part) =>
            part.type === "tool-call" ? [[part.toolName, part] as const] : [],
          )
        : [],
    ),
  )

/**
 * A watched host that began to follow the session at `now`, fed the rollout lines `parent` in
 * order, and the lines of the subagent `thread`'s rollout at `child` as the rollout's follower
 * hands them on (`followRollout`): from its first line once the parent's line at `linkedAt` names
 * the child, then each before the parent's next line by its time, read by a reader of its own.
 */
async function hostFor(
  parent: readonly string[],
  linkedAt: number,
  child: string,
  thread: string,
  now?: number,
) {
  const host = await viewer(now)
  await host.watch()
  const read = transcriptReader(NO_DELIVERIES)
  const childRead = transcriptReader(NO_DELIVERIES)
  const childLines = readFileSync(child, "utf8").trimEnd().split("\n")
  const time = (raw: string | undefined): number =>
    raw === undefined ? Number.POSITIVE_INFINITY : Date.parse(JSON.parse(raw).timestamp)
  let next = 0
  for (const [index, raw] of parent.entries()) {
    for (const event of read(raw)) host.stream.event(event)
    if (index < linkedAt) continue
    for (
      ;
      next < childLines.length && time(childLines[next]) < time(parent[index + 1]);
      next += 1
    ) {
      for (const event of childRead(childLines[next] ?? "")) {
        host.stream.childEvent?.(thread, child, event)
      }
    }
  }
  return host
}

/** The answer the subagent page `transcript` names gets, asked of the session on `nats` on `inbox`. */
async function childPageOf(
  nats: FakeNats,
  transcript: string | undefined,
  inbox: string,
): Promise<AgentStreamHistoryPage> {
  if (transcript === undefined) throw new Error("the subagent has no page of its own")
  nats.emit(agentStreamControlSubject(SESSION), JSON.stringify(historyRequest(transcript)), inbox)
  return JSON.parse(await until(`the answer on ${inbox}`, () => nats.repliesOn(inbox)[0]))
}

/** A recorded Codex 0.171.0 terminal session with multi-agent V2 on, on a gpt-6 model, whose
 *  model sets V2 (`multi_agent_version` `v2`, its tools declared on its line 3). */
const V2_TERMINAL = fixtureLines("smoke", "rollout-0.171.0-tui.jsonl")
/** A recorded Codex 0.171.0 terminal session on gpt-5.5 with `[features] multi_agent_v2 = true`,
 *  whose one turn starts a subagent with `spawn_agent` and waits for it with `wait_agent`, and
 *  that subagent's own rollout, a fork of the session's history: run
 *  `linux-2501-v2rec-1b48d3f9-fbfd6a` at cybermonklabs/legion 1b48d3f9, its working directory
 *  read as `/work/proj` and its Codex home as `/codex-home`. */
const V2_SESSION = fixtureLines("rollout-0.171.0-v2.jsonl")
const V2_CHILD = join(FIXTURES, "rollout-0.171.0-v2-child.jsonl")
const V2_THREAD = "01a28bb0-c55a-7052-ba14-ee169ee51f1f"
const V2_SPAWN = "call_6dsVbCnsZAk9199AjqNiT0ho"

test("follows a recorded multi-agent V2 subagent from its activity records: started links it to its spawn call, its own turn runs and ends it, and no record draws a row", async () => {
  const host = await hostFor(V2_SESSION, 12, V2_CHILD, V2_THREAD)
  try {
    const frames = rowFrames(host.frames())
    const calls = lastCalls(frames)
    expect(calls.get("wait_agent")).toMatchObject({ kind: "subagent" })
    const spawned = resultsOf(frames).filter((result) => result.toolCallId === V2_SPAWN)
    expect(spawned.map((result) => result.status)).toEqual(["in_progress", "completed"])
    expect(spawned.at(-1)).toMatchObject({ view: { kind: "subagent", children: [V2_THREAD] } })
    // The spawn's own record ends at 1797639947626; the call's work, its subagent, ends later.
    expect(spawned.map((result) => result.endedAt)).toEqual([
      undefined,
      Date.parse("2026-12-19T00:25:56.624Z"),
    ])
    const ids = frames.map((frame) =>
      frame.kind === "message" ? frame.message.id : `t:${frame.result.toolCallId}`,
    )
    expect(ids.filter((id) => id.includes("subagent-completed"))).toEqual([])
    const lists = subagentLists(host.frames())
    expect(minted(lists.at(-1))).toEqual([
      {
        activity: "2",
        agent: "Mill",
        endedAt: Date.parse("2026-12-19T00:25:56.624Z"),
        id: V2_THREAD,
        startedAt: Date.parse("2026-12-19T00:25:47.629Z"),
        state: "completed",
        title: "/root/line_counter",
        toolCallId: V2_SPAWN,
        toolCount: 1,
        transcript: "minted",
      },
    ])
  } finally {
    host.stream.stop()
    await host.nats.close()
  }
})

/** Line 13 of the recorded V2 session, the `SubAgentActivity` `started` record that links its
 *  subagent to the spawn call, as Codex 0.171.0 writes the same record in a legacy rollout: the
 *  event `sub_agent_activity`, with the record's id as `event_id` and its end as `occurred_at_ms`
 *  (protocol/src/legacy_events.rs:451-463, :657-659; the event's fields,
 *  protocol/src/protocol.rs:4838-4852), and no ordinal, as a legacy rollout numbers no line
 *  (rollout/src/ordinal.rs:27-38). A legacy rollout keeps that event of each kind but
 *  `completed`, and the `item_completed` record of a `completed` one as it is
 *  (rollout/src/policy.rs:157-159, :238-252). No recorded session is a legacy one, so the line is
 *  built from that source. */
const LEGACY_V2_STARTED = {
  timestamp: "2026-12-19T00:25:47.626Z",
  type: "event_msg",
  payload: {
    type: "sub_agent_activity",
    model: "gpt-5.5",
    reasoning_effort: "medium",
    event_id: V2_SPAWN,
    occurred_at_ms: 1797639947626,
    agent_thread_id: V2_THREAD,
    agent_path: "/root/line_counter",
    kind: "started",
  },
}

/** The recorded V2 session's line `index`, with no ordinal, as a legacy rollout writes it. */
function legacyLine(index: number): string {
  const { ordinal: _ordinal, ...line } = JSON.parse(V2_SESSION[index] ?? "{}")
  return JSON.stringify(line)
}

test("follows a V2 subagent a legacy rollout records: its sub_agent_activity started links it to its spawn call, its completed record ends it, and neither draws a row", async () => {
  const host = await viewer()
  try {
    await host.watch()
    const read = transcriptReader(NO_DELIVERIES)
    for (const raw of [
      JSON.stringify({
        type: "session_meta",
        payload: { cwd: "/work/proj", history_mode: "legacy" },
      }),
      legacyLine(11),
      JSON.stringify(LEGACY_V2_STARTED),
      legacyLine(14),
      legacyLine(19),
    ]) {
      for (const event of read(raw)) host.stream.event(event)
    }
    const frames = rowFrames(host.frames())
    expect(
      new Set(
        frames.map((frame) =>
          frame.kind === "message" ? frame.message.id : `t:${frame.result.toolCallId}`,
        ),
      ),
    ).toEqual(new Set([JSON.parse(legacyLine(11)).payload.id, `t:${V2_SPAWN}`]))
    const spawned = resultsOf(frames).filter((result) => result.toolCallId === V2_SPAWN)
    expect(spawned.map((result) => result.status)).toEqual(["in_progress", "completed"])
    expect(spawned.at(-1)).toMatchObject({ view: { kind: "subagent", children: [V2_THREAD] } })
    const lists = subagentLists(host.frames())
    expect(stateRuns(lists)).toEqual(["pending", "completed"])
    expect(lists.at(-1)).toEqual([
      {
        endedAt: Date.parse("2026-12-19T00:25:56.626Z"),
        id: V2_THREAD,
        state: "completed",
        title: "/root/line_counter",
        toolCallId: V2_SPAWN,
      },
    ])
  } finally {
    host.stream.stop()
    await host.nats.close()
  }
})

// Codex 0.171.0 has the Responses API encrypt a V2 `spawn_agent`'s message
// (core/src/tools/handlers/multi_agents_spec.rs:656), so the recorded call holds the task as a
// `gAAAA…` token: the call and its subagent are named by what Codex records in the clear.
test("names a recorded V2 spawn and its subagent by their task's name, place and nickname, never by the encrypted task", async () => {
  const host = await hostFor(V2_SESSION, 12, V2_CHILD, V2_THREAD)
  try {
    const spawn = lastCalls(rowFrames(host.frames())).get("spawn_agent")
    expect(spawn).toMatchObject({
      kind: "subagent",
      title: "line_counter",
      view: { kind: "subagent", tasks: [{ title: "line_counter" }] },
    })
    expect(JSON.stringify([spawn?.title, spawn?.view])).not.toContain("gAAAA")
    const lists = subagentLists(host.frames())
    expect(lists.length).toBeGreaterThan(0)
    expect(JSON.stringify(lists)).not.toContain("gAAAA")
  } finally {
    host.stream.stop()
    await host.nats.close()
  }
})

// The recorded subagent forks the session's whole history: its lines 2-14 come before the first
// ordinal of its own history its `session_meta` names (`subagent_history_start_ordinal` 14), a copy
// of the session's records up to the spawn, that copied turn's end (line 12) and two developer
// messages.
test("reads a recorded forked V2 subagent from its own history: no copied turn or its end runs or ends it, and its page holds only its own rows", async () => {
  const host = await hostFor(V2_SESSION, 12, V2_CHILD, V2_THREAD)
  try {
    const lists = subagentLists(host.frames())
    expect(stateRuns(lists)).toEqual(["pending", "running", "completed"])
    const page = await childPageOf(host.nats, lists.at(-1)?.[0]?.transcript, "_INBOX.v2-child")
    expect(
      rowFrames(page.frames).map((frame) =>
        frame.kind === "message" ? frame.message.id : `t:${frame.result.toolCallId}`,
      ),
    ).toEqual([
      // One row for each of the two context items of the child's first developer message.
      "e:msg_01a28bb0-c572-7a41-9ee4-56c8b2e957dc:0",
      "e:msg_01a28bb0-c572-7a41-9ee4-56c8b2e957dc:1",
      "e:amsg_01a28bb0-c578-7463-b95e-4519a561e86a",
      "fc_0045fba7a34038f0016b25cf0d69e087d18c1080075b75ff92",
      "t:call_pM4Gg5OIIEaRni54oYBo38Mj",
      "msg_0045fba7a34038f0016b25cf0f0f8487d191d11a5cbaf17983",
    ])
    expect(JSON.stringify(page)).not.toContain("gAAAA")
  } finally {
    host.stream.stop()
    await host.nats.close()
  }
})

/** The model and effort a multi-agent V2 activity of `kind` records: a spawn's subagent's, and
 *  none for the other tools' (core/src/tools/handlers/multi_agents_v2/spawn.rs:162-174,
 *  message_tool.rs:86-98, interrupt_agent.rs:62-74 at rust-v0.171.0). */
const activityModel = (kind: string) =>
  kind === "started"
    ? { model: "gpt-5.5", reasoning_effort: "medium" }
    : { model: null, reasoning_effort: null }

/** A multi-agent V2 tool's activity `kind` on the subagent `/root/worker`, under the call id `id`:
 *  the `SubAgentActivity` record a paginated rollout keeps, and the `sub_agent_activity` event a
 *  legacy one keeps for each kind but `completed` (`LEGACY_V2_STARTED`). */
const v2Activities = [
  [
    "a paginated rollout's records",
    (id: string, kind: string): object => ({
      type: "event_msg",
      payload: {
        item: {
          ...activityModel(kind),
          agent_path: "/root/worker",
          agent_thread_id: V2_THREAD,
          id,
          kind,
          type: "SubAgentActivity",
        },
        type: "item_completed",
      },
    }),
  ],
  [
    "a legacy rollout's events",
    (id: string, kind: string): object => ({
      type: "event_msg",
      payload: {
        ...activityModel(kind),
        agent_path: "/root/worker",
        agent_thread_id: V2_THREAD,
        event_id: id,
        kind,
        occurred_at_ms: Date.parse("2026-11-14T00:00:00Z"),
        type: "sub_agent_activity",
      },
    }),
  ],
] as const

// The recording called only `spawn_agent` and `wait_agent`: the other V2 tools and the
// `interacted` and `interrupted` activities are built from Codex 0.171.0's source
// (core/src/tools/handlers/multi_agents_v2/message_tool.rs:86-98, interrupt_agent.rs:62-74), each
// message as the ciphertext a V2 tool's message is.
test.each(v2Activities)(
  "titles the V2 tools a recording did not call by what they hold in the clear, and ends a subagent they interrupt, from %s",
  async (_label, activity) => {
    const host = await viewer()
    try {
      await host.watch()
      const read = transcriptReader(NO_DELIVERIES)
      const v2Call = (id: string, name: string, args: object): object => ({
        type: "response_item",
        payload: {
          arguments: JSON.stringify(args),
          call_id: `call_${id}`,
          id: `fc_${id}`,
          name,
          namespace: "collaboration",
          type: "function_call",
        },
      })
      for (const line of [
        v2Call("spawn", "spawn_agent", { message: SEALED_MESSAGE, task_name: "worker" }),
        activity("call_spawn", "started"),
        v2Call("followup", "followup_task", { message: SEALED_MESSAGE, target: "/root/worker" }),
        activity("call_followup", "interacted"),
        v2Call("message", "send_message", { message: SEALED_MESSAGE, target: "/root/worker" }),
        v2Call("interrupt", "interrupt_agent", { target: "/root/worker" }),
        activity("call_interrupt", "interrupted"),
        v2Call("list", "list_agents", {}),
      ]) {
        for (const event of read(JSON.stringify({ timestamp: "2026-11-14T00:00:00Z", ...line }))) {
          host.stream.event(event)
        }
      }
      const calls = lastCalls(rowFrames(host.frames()))
      expect(calls.get("followup_task")).toMatchObject({ kind: "subagent", title: "/root/worker" })
      expect(calls.get("send_message")).toMatchObject({ kind: "subagent", title: "/root/worker" })
      expect(calls.get("interrupt_agent")).toMatchObject({
        kind: "subagent",
        title: "/root/worker",
      })
      expect(calls.get("list_agents")).toMatchObject({ kind: "subagent" })
      expect(
        JSON.stringify([...calls.values()].map((call) => [call.title, call.view])),
      ).not.toContain("gAAAA")
      expect(subagentLists(host.frames()).at(-1)).toEqual([
        expect.objectContaining({ state: "incomplete", title: "/root/worker" }),
      ])
    } finally {
      host.stream.stop()
      await host.nats.close()
    }
  },
)

/** A `message` as the Responses API returns one it encrypted: a Fernet token. */
const SEALED_MESSAGE = "gAAAAABrJc8LoCXMFlMs12PKQRf2CCI-_OPmHUqphwc0KcFOecnWSAW6ORdmk5_1lP7dXAA="

// Codex 0.171.0 marks the `message` of V2's `send_message`, `followup_task` and `spawn_agent`
// encrypted (core/src/tools/handlers/multi_agents_spec.rs:213-218, :246-251, :650-656), and hands a
// subagent such a message as encrypted content unless the call's record says the Responses API
// encrypted none of its arguments, an empty `encrypted_function_args`
// (core/src/tools/router.rs:69-85, core/src/tools/handlers/multi_agents_v2.rs:54-67). V1's
// `send_input` marks nothing, so its message is words whatever they look like.
const messageForms = [
  [
    "V2's send_message holds ciphertext",
    "send_message",
    "collaboration",
    undefined,
    SEALED_MESSAGE,
    "/root/worker",
  ],
  [
    "V2's send_message holds words its record does not say are plain",
    "send_message",
    "collaboration",
    undefined,
    "Check the logs.",
    "/root/worker",
  ],
  [
    "V2's send_message holds words shaped as a token that its record says are plain",
    "send_message",
    "collaboration",
    [],
    "gAAAAAhello",
    "gAAAAAhello",
  ],
  [
    "V1's send_input holds a token's look",
    "send_input",
    undefined,
    undefined,
    SEALED_MESSAGE,
    SEALED_MESSAGE,
  ],
] as const
test.each(messageForms)(
  "titles a call whose message %s by what Codex's record of the call says it encrypted",
  async (_label, name, namespace, sealed, message, title) => {
    const frames = await rowsFor([
      {
        type: "response_item",
        payload: {
          arguments: JSON.stringify({ message, target: "/root/worker" }),
          call_id: "call_said",
          id: "fc_said",
          name,
          ...(namespace !== undefined && { namespace }),
          ...(sealed !== undefined && { encrypted_function_args: sealed }),
          type: "function_call",
        },
      },
    ])
    expect(lastCalls(frames).get(name)).toMatchObject({ kind: "subagent", title })
  },
)

// `followup_task` hands an existing subagent a later task (core/src/tools/handlers/
// multi_agents_spec.rs at rust-v0.171.0): it starts no subagent, so its call asks for none, and is
// titled by the task where its record says the message is plain.
test("draws a V2 followup_task call whose message is plain as a call titled by its task that asks for no task", async () => {
  const frames = await rowsFor([
    {
      type: "response_item",
      payload: {
        arguments: JSON.stringify({ message: "Count the words too.", target: "/root/worker" }),
        call_id: "call_followup",
        encrypted_function_args: [],
        id: "fc_followup",
        name: "followup_task",
        namespace: "collaboration",
        type: "function_call",
      },
    },
  ])
  const call = lastCalls(frames).get("followup_task")
  expect(call).toMatchObject({ kind: "subagent", title: "Count the words too." })
  expect(call?.view).toBeUndefined()
})

// Line 4 of the recorded V2 session: the model's base prompt, which Codex 0.171.0 records as the
// first developer item of a window with incremental tools.
test("shows a recorded 0.171.0 model.base_instructions item as the instructions changing, with none of its words", async () => {
  const frames = await rowsFor(V2_TERMINAL.slice(3, 4).map((raw) => JSON.parse(raw)))
  expect(shownRows(frames)).toEqual([
    {
      id: "e:msg_01a24e2c-9594-7013-a50a-6b199885f912",
      parts: [
        { text: `Codex instructions changed${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`, type: "text" },
      ],
    },
  ])
})

// Codex 0.171.0 writes the plugins it recommends as a developer item (`plugins.recommendations`,
// core/src/context/recommended_plugins_instructions.rs:38-64): its default intro
// (prompts/src/model_messages/plugins.rs:30-31) and a line for each plugin, as the last section of
// the developer message that opens a window (core/src/session/mod.rs:5344-5355). 0.154.0 wrote the
// same kind as a user item (`recommendations` in the committed rollout). No recorded session holds
// the developer item, so it is built from that source onto the developer message of the recorded
// terminal session's window, its line 5.
test("shows the 0.171.0 developer item of recommended plugins under Codex instructions, with its words", async () => {
  const recommended =
    "<recommended_plugins>\nHere is a list of plugins that are available but not installed.\n\n- GitHub (github@openai-curated)\n- Linear (linear@openai-curated)\n</recommended_plugins>"
  const line = JSON.parse(V2_TERMINAL[4] ?? "{}")
  line.payload.content.push({ text: recommended, type: "input_text" })
  line.payload.internal_chat_message_metadata_passthrough.content_item_kinds.push(
    "plugins.recommendations",
  )
  expect(shownRows(await rowsFor([line])).at(-1)).toEqual({
    id: `e:${line.payload.id}:4`,
    parts: [
      { text: `Codex instructions${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`, type: "text" },
      { text: recommended, type: "text" },
    ],
  })
})

/** A recorded Codex 0.171.0 terminal session's turn that started a task with `create_thread` and
 *  waited for it with `wait_threads`, the task tools its terminal serves as the MCP server
 *  `codex_tui`, and that task's own rollout, cut to the lines the case reads, with their local
 *  paths replaced. */
const TASK_TURN = fixtureLines("rollout-0.171.0-tasks.jsonl")
const TASK_ROLLOUT = fixtureLines("rollout-0.171.0-tasks-child.jsonl")
const TASK_THREAD = "01a28a83-b04b-7210-9c04-b4432377099b"

test("draws a task a recorded session started with create_thread as a subagent, linked to the call by the thread its record names and run by its own rollout, and wait_threads as a subagent call that lists no task, since it started none", async () => {
  const host = await hostFor(
    TASK_TURN,
    3,
    join(FIXTURES, "rollout-0.171.0-tasks-child.jsonl"),
    TASK_THREAD,
  )
  try {
    const frames = rowFrames(host.frames())
    const calls = lastCalls(frames)
    expect(calls.get("create_thread")).toMatchObject({
      kind: "subagent",
      title: "Count notes lines",
      view: {
        kind: "subagent",
        tasks: [
          {
            title:
              "Count the lines of notes.txt in the working directory and report only the number.",
          },
        ],
      },
    })
    expect(calls.get("wait_threads")).toMatchObject({
      kind: "subagent",
      title: "codex_tui.wait_threads",
    })
    const created = resultsOf(frames).filter(
      (result) => result.toolCallId === "call_esNz9FCBRj24ZQCPCtarxDJ6",
    )
    expect(created.map((result) => result.status)).toEqual(["in_progress", "completed"])
    expect(created.at(-1)).toMatchObject({ view: { kind: "subagent", children: [TASK_THREAD] } })
    // `wait_threads` names the tasks it waits for in its `targets` (tui/src/dynamic_tools.rs:
    // 146-159 at rust-v0.171.0), but starts none, so its result lists none.
    const waited = resultsOf(frames).find(
      (result) => result.toolCallId === "call_E1tl5qTnxWRjX339o3372eI9",
    )
    expect(waited).toMatchObject({ status: "completed" })
    expect(waited?.view).toBeUndefined()
    const lists = subagentLists(host.frames())
    expect(stateRuns(lists)).toEqual(["pending", "running", "completed"])
    expect(minted(lists.at(-1))).toEqual([
      {
        activity: "2",
        endedAt: Date.parse(JSON.parse(TASK_ROLLOUT.at(-1) ?? "{}").timestamp),
        id: TASK_THREAD,
        startedAt: Date.parse(JSON.parse(TASK_ROLLOUT[1] ?? "{}").timestamp),
        state: "completed",
        title: "Count notes lines",
        toolCallId: "call_esNz9FCBRj24ZQCPCtarxDJ6",
        toolCount: 1,
        transcript: "minted",
      },
    ])
  } finally {
    host.stream.stop()
    await host.nats.close()
  }
})

/** A directory of its own for each test's subagent rollout. */
const childRollouts = temporaryDirectories("codex-kinds-child-rollout")

/** Writes `lines` as a subagent's rollout, one line each, and gives its path. */
function writeChildRollout(lines: readonly (string | object)[]): string {
  const file = join(childRollouts(), "rollout.jsonl")
  const text = lines.map((line) => (typeof line === "string" ? line : JSON.stringify(line)))
  writeFileSync(file, `${text.join("\n")}\n`)
  return file
}

/** The call id of the recorded task's one command, `wc -l < notes.txt` (`TASK_ROLLOUT` line 4). */
const TASK_COMMAND = "call_DVvzE6m1YqnS7V6FYHkVhghW"

/** The recorded task's rollout through its command's call, the call asking for `tty` where `tty`
 *  is set, then the command's output line with `output` (line 6 of `TASK_ROLLOUT`). */
function taskCommandRollout(output: string, tty = false): object[] {
  const [call, , outputLine] = TASK_ROLLOUT.slice(3, 6).map((raw) => JSON.parse(raw))
  const args = { ...JSON.parse(call.payload.arguments), ...(tty && { tty: true }) }
  return [
    ...TASK_ROLLOUT.slice(0, 3).map((raw) => JSON.parse(raw)),
    { ...call, payload: { ...call.payload, arguments: JSON.stringify(args) } },
    { ...outputLine, payload: { ...outputLine.payload, output } },
  ]
}

/** The record Codex completed for the recorded task's command (line 5 of `TASK_ROLLOUT`), as Codex
 *  writes it once the process exits, at `at`, after an output that said it ran on. */
function taskCommandRecord(at: string): object {
  const line = JSON.parse(TASK_ROLLOUT[4] ?? "{}")
  return { ...line, timestamp: at, payload: { ...line.payload, completed_at_ms: Date.parse(at) } }
}

/** The status the task's command reads in the task's own page, asked of the session on `nats` on
 *  `inbox` through the cursor of the task's entry in the last `frames` sent. */
async function taskCommandStatus(
  nats: FakeNats,
  frames: readonly AgentStreamFrame[],
  inbox: string,
): Promise<string | undefined> {
  const [entry] = subagentLists(frames).at(-1) ?? []
  const page = await childPageOf(nats, entry?.transcript, inbox)
  return resultsOf(rowFrames(page.frames)).find((result) => result.toolCallId === TASK_COMMAND)
    ?.status
}

// Codex refuses a command it cannot parse or prepare before it starts it, here a `tty` its config
// turns off, so it writes no record of it and its output holds no process header
// (core/src/tools/handlers/unified_exec/exec_command.rs:160-172, :208-215 at rust-v0.171.0).
test("reads a command Codex refused before it started as final in the session's rows and a subagent's rows", async () => {
  const parent = await rowsFor([
    paginatedRollout,
    functionCall("refused", "exec_command", { cmd: "wc -l < notes.txt", tty: true }),
    {
      type: "response_item",
      payload: {
        call_id: "call_refused",
        id: "fco_refused",
        output: REFUSED_OUTPUT,
        type: "function_call_output",
      },
    },
  ])
  expect(resultsOf(parent).map((result) => result.status)).toEqual(["completed"])
  const child = writeChildRollout(taskCommandRollout(REFUSED_OUTPUT, true))
  const host = await hostFor(TASK_TURN.slice(0, 5), 3, child, TASK_THREAD)
  try {
    expect(await taskCommandStatus(host.nats, host.frames(), "_INBOX.refused")).toBe("completed")
  } finally {
    host.stream.stop()
    await host.nats.close()
  }
})

// A command whose output says its process runs on gets its record once the process exits; the
// process that ran it ends it, so one an earlier process ran, whose record never came, is
// incomplete (the session's own rows: the tests of `runningCommand` above).
test("reads a task's command whose output says its process runs on as running in the task's rows until its record, and as incomplete where an earlier process ran it", async () => {
  const lines = taskCommandRollout(RUNNING_OUTPUT)
  const child = writeChildRollout(lines)
  const host = await hostFor(TASK_TURN.slice(0, 5), 3, child, TASK_THREAD)
  const later = await hostFor(TASK_TURN.slice(0, 5), 3, child, TASK_THREAD, 1_800_000_000_000)
  try {
    expect(await taskCommandStatus(host.nats, host.frames(), "_INBOX.running")).toBe("in_progress")
    expect(await taskCommandStatus(later.nats, later.frames(), "_INBOX.earlier")).toBe("incomplete")
    const record = taskCommandRecord("2026-12-18T18:57:12.000Z")
    const recorded = writeChildRollout([...lines, record])
    for (const event of transcriptReader(NO_DELIVERIES)(JSON.stringify(record))) {
      host.stream.childEvent?.(TASK_THREAD, recorded, event)
    }
    expect(await taskCommandStatus(host.nats, host.frames(), "_INBOX.recorded")).toBe("completed")
  } finally {
    for (const each of [host, later]) {
      each.stream.stop()
      await each.nats.close()
    }
  }
})

// Codex can write a command's record before its output (`TASK_ROLLOUT` lines 5 and 6), so an output
// after that record which says the process runs on starts no work: the record has ended the call.
test("reads a task's command whose record came before an output that says its process runs on as its record ended it, in the task's rows", async () => {
  const [call, record, output] = TASK_ROLLOUT.slice(3, 6).map((raw) => JSON.parse(raw))
  const child = writeChildRollout([
    ...TASK_ROLLOUT.slice(0, 3),
    call,
    record,
    { ...output, payload: { ...output.payload, output: RUNNING_OUTPUT } },
  ])
  const host = await hostFor(TASK_TURN.slice(0, 5), 3, child, TASK_THREAD)
  try {
    expect(await taskCommandStatus(host.nats, host.frames(), "_INBOX.recorded-first")).toBe(
      "completed",
    )
  } finally {
    host.stream.stop()
    await host.nats.close()
  }
})

/** The error a turn completed with when its model was at capacity, as Codex writes it in its
 *  `task_complete` (protocol/src/protocol.rs:2474-2501, :2364-2367; the message,
 *  protocol/src/error.rs:203 at rust-v0.171.0). */
const MODEL_ERROR = {
  message: "Selected model is at capacity. Please try a different model.",
  codex_error_info: "server_overloaded",
}

/** `raw`, a rollout's `task_complete` line, as Codex writes it for a turn that failed with
 *  `MODEL_ERROR`, which leaves no last message. */
function failedTurn(raw: string | undefined): object {
  const line = JSON.parse(raw ?? "{}")
  return {
    ...line,
    payload: { ...line.payload, error: MODEL_ERROR, last_agent_message: null },
  }
}

// Codex reads a turn that completed with an error as its agent erring (core/src/agent/status.rs:9-12
// at rust-v0.171.0), and a V2 child that did gets no `completed` activity in its parent
// (core/src/agent/control/completion.rs:51-52), so the parent's records end it nowhere.
test("reads a task a create_thread started, and a V2 subagent, whose turn failed on a model error as failed, with no words of its end", async () => {
  const task = writeChildRollout([...TASK_ROLLOUT.slice(0, 6), failedTurn(TASK_ROLLOUT.at(-1))])
  const v2 = writeChildRollout([
    ...fixtureLines("rollout-0.171.0-v2-child.jsonl").slice(0, -1),
    failedTurn(fixtureLines("rollout-0.171.0-v2-child.jsonl").at(-1)),
  ])
  const hosts = [
    await hostFor(TASK_TURN.slice(0, 5), 3, task, TASK_THREAD),
    await hostFor(V2_SESSION.slice(0, 19), 12, v2, V2_THREAD),
  ]
  try {
    for (const host of hosts) {
      expect(subagentLists(host.frames()).at(-1)).toEqual([
        expect.not.objectContaining({ outcome: expect.anything() }),
      ])
      expect(subagentLists(host.frames()).at(-1)).toEqual([
        expect.objectContaining({ state: "failed" }),
      ])
    }
  } finally {
    for (const host of hosts) {
      host.stream.stop()
      await host.nats.close()
    }
  }
})

/** The lines of a model's call of the task tool `tool` that Codex 0.171.0's terminal serves as
 *  the MCP server `codex_tui`, answered with `answer`, as an error where `refused` is set
 *  (tui/src/dynamic_tools_mcp.rs:352-356), built from its source, as no recorded session made the
 *  calls built with it (tui/src/dynamic_tools.rs:77, :160-264), in the order and shape a recorded
 *  `create_thread` call's lines take (`rollout-0.171.0-tasks.jsonl`, lines 3-5): the model's call,
 *  under the namespace the terminal's MCP server gives it, the record Codex completed for it, and
 *  its output. */
function taskToolLines(
  tool: string,
  callId: string,
  args: object,
  answer: string,
  refused = false,
): object[] {
  return [
    {
      type: "response_item",
      payload: {
        arguments: JSON.stringify(args),
        call_id: callId,
        id: `fc_${callId}`,
        name: tool,
        namespace: "mcp__codex_tui",
        type: "function_call",
      },
    },
    {
      type: "event_msg",
      payload: {
        item: {
          arguments: args,
          id: callId,
          result: { content: [{ text: answer, type: "text" }], isError: refused },
          server: "codex_tui",
          status: "completed",
          tool,
          type: "McpToolCall",
        },
        type: "item_completed",
      },
    },
    {
      type: "response_item",
      payload: {
        call_id: callId,
        id: `fco_${callId}`,
        output: [
          { text: "Wall time: 0.2931 seconds\nOutput:", type: "input_text" },
          { text: answer, type: "input_text" },
        ],
        type: "function_call_output",
      },
    },
  ]
}

// A `fork_thread` call forks the task its `threadId` names, else the calling one, and answers the
// fork (tui/src/dynamic_tools.rs:118-122, :224-228, :657-741 at rust-v0.171.0). Its arguments
// name no new task, so it is titled by its tool's name, not by a bare thread id.
test("draws a task tool's fork_thread call as a subagent call titled by its tool's name, linked to the fork its answer names, and one that forked nothing as such a call alone", async () => {
  const fork = "01a28a83-f0f0-7210-9c04-b4432377099b"
  const answer = JSON.stringify({
    environment: { type: "same-directory" },
    sourceThreadId: TASK_THREAD,
    threadId: fork,
    continuation: "The fork contains completed history only.",
  })
  const host = await viewer()
  try {
    await host.watch()
    const read = transcriptReader(NO_DELIVERIES)
    for (const line of taskToolLines("fork_thread", "call_fork", { threadId: TASK_THREAD }, answer))
      for (const event of read(JSON.stringify({ timestamp: "2026-11-14T00:00:00Z", ...line })))
        host.stream.event(event)
    const frames = rowFrames(host.frames())
    expect(lastCalls(frames).get("fork_thread")).toMatchObject({
      kind: "subagent",
      title: "codex_tui.fork_thread",
    })
    expect(resultsOf(frames).find((result) => result.toolCallId === "call_fork")).toMatchObject({
      status: "in_progress",
      view: { kind: "subagent", children: [fork] },
    })
    expect(subagentLists(host.frames()).at(-1)).toEqual([
      expect.objectContaining({ id: fork, state: "pending", title: fork, toolCallId: "call_fork" }),
    ])
  } finally {
    host.stream.stop()
    await host.nats.close()
  }
  const refused = await rowsFor(
    taskToolLines("fork_thread", "call_fork_refused", {}, "thread not found", true),
  )
  expect(lastCalls(refused).get("fork_thread")).toMatchObject({
    kind: "subagent",
    title: "codex_tui.fork_thread",
  })
  const result = resultsOf(refused).find((each) => each.toolCallId === "call_fork_refused")
  expect(result).toMatchObject({ status: "failed" })
  expect(result?.view).toBeUndefined()
})

// A `create_thread` that Codex refused, or whose turn ended before it answered, made no task: its
// call asks for none and shows its tool's name, so no task card waits for a task that never ran.
test("draws a create_thread call that failed, or whose turn ended with no result, as a call titled by its tool's name that asks for no task", async () => {
  const args = { prompt: "Count the words of notes.txt.", title: "Count words" }
  const failed = await rowsFor(
    taskToolLines(
      "create_thread",
      "call_create_refused",
      args,
      "prompt exceeded the maximum context budget",
      true,
    ),
  )
  const interrupted = await rowsFor([
    turnStarted("turn-create"),
    taskToolLines("create_thread", "call_create_stopped", args, "")[0] ?? {},
    {
      type: "event_msg",
      payload: { reason: "interrupted", turn_id: "turn-create", type: "turn_aborted" },
    },
  ])
  for (const [frames, status] of [
    [failed, "failed"],
    [interrupted, "incomplete"],
  ] as const) {
    const call = lastCalls(frames).get("create_thread")
    expect(call).toMatchObject({ kind: "subagent", status, title: "codex_tui.create_thread" })
    expect(call?.view).toBeUndefined()
  }
  expect(
    resultsOf(failed).find((result) => result.toolCallId === "call_create_refused")?.view,
  ).toBeUndefined()
})

// `send_message_to_thread` hands a task the session made a later prompt (tui/src/dynamic_tools.rs:
// 124-130, :208-213 at rust-v0.171.0) and answers that task's own `threadId` (:743-794). It starts
// no task, so it is titled by its tool's name, asks for none and lists none, though it acts on a
// task this session started.
test("draws a task tool's send_message_to_thread call on a task this session started as a call titled by its tool's name that asks for no task and lists none", async () => {
  const prompt = "Now count the words of notes.txt too.\nReport only the number."
  const host = await viewer()
  try {
    await host.watch()
    const read = transcriptReader(NO_DELIVERIES)
    for (const raw of TASK_TURN.slice(2, 5)) for (const event of read(raw)) host.stream.event(event)
    for (const line of taskToolLines(
      "send_message_to_thread",
      "call_send",
      { prompt, threadId: TASK_THREAD },
      JSON.stringify({ threadId: TASK_THREAD }),
    ))
      for (const event of read(JSON.stringify({ timestamp: "2026-12-18T18:57:10.000Z", ...line })))
        host.stream.event(event)
    const frames = rowFrames(host.frames())
    const call = lastCalls(frames).get("send_message_to_thread")
    expect(call).toMatchObject({ kind: "subagent", title: "codex_tui.send_message_to_thread" })
    expect(call?.view).toBeUndefined()
    const result = resultsOf(frames).find((each) => each.toolCallId === "call_send")
    expect(result).toMatchObject({ status: "completed" })
    expect(result?.view).toBeUndefined()
    expect(subagentLists(host.frames()).at(-1)).toEqual([
      expect.objectContaining({
        id: TASK_THREAD,
        title: "Count notes lines",
        toolCallId: "call_esNz9FCBRj24ZQCPCtarxDJ6",
      }),
    ])
  } finally {
    host.stream.stop()
    await host.nats.close()
  }
})

// Codex's task tools act on any task of the terminal, not only those this session started
// (tui/src/dynamic_tools.rs:191-205 at rust-v0.171.0); a message or a wait starts none, so on a
// task the session did not start the call lists none either, and the view counts none left out.
test("draws a send_message_to_thread and a wait_threads call on a task this session did not start with no task of its own, live, after a reload and after a restart", async () => {
  const other = "01a28a83-0000-7000-8000-0000000000b3"
  const lines = [
    ...TASK_TURN.slice(2, 5),
    ...[
      ...taskToolLines(
        "send_message_to_thread",
        "call_send_other",
        { prompt: "Count the words too.", threadId: other },
        JSON.stringify({ threadId: other }),
      ),
      ...taskToolLines(
        "wait_threads",
        "call_wait_other",
        { targets: [{ threadId: other }], timeoutMs: 30_000 },
        JSON.stringify({ timedOut: false, wake: { reason: "turnCompleted", threadId: other } }),
      ),
    ].map((line) => JSON.stringify({ timestamp: "2026-12-18T18:57:10.000Z", ...line })),
  ]
  const host = await viewer()
  const restart = await viewer(1_800_000_000_000)
  try {
    await host.watch()
    const read = transcriptReader(NO_DELIVERIES)
    const reread = transcriptReader(NO_DELIVERIES)
    for (const raw of lines) {
      for (const event of read(raw)) host.stream.event(event)
      for (const event of reread(raw)) restart.stream.event(event)
    }
    await restart.watch()
    const replays: AgentStreamReplay[] = []
    for (const [each, inbox] of [
      [host, "_INBOX.other-reload"],
      [restart, "_INBOX.other-restart"],
    ] as const) {
      each.nats.emit(agentStreamControlSubject(SESSION), JSON.stringify(replayRequest), inbox)
      replays.push(
        JSON.parse(await until(`the replay on ${inbox}`, () => each.nats.repliesOn(inbox)[0])),
      )
    }
    expect(subagentLists(host.frames()).at(-1)).toEqual([
      expect.objectContaining({ id: TASK_THREAD }),
    ])
    for (const frames of [host.frames(), ...replays.map((replay) => replay.frames)]) {
      const rows = rowFrames(frames)
      for (const [tool, call] of [
        ["send_message_to_thread", "call_send_other"],
        ["wait_threads", "call_wait_other"],
      ] as const) {
        expect(lastCalls(rows).get(tool)?.view).toBeUndefined()
        const result = resultsOf(rows).findLast((each) => each.toolCallId === call)
        expect(result).toMatchObject({ status: "completed" })
        expect(result?.view).toBeUndefined()
      }
    }
  } finally {
    host.stream.stop()
    restart.stream.stop()
    await host.nats.close()
    await restart.nats.close()
  }
})

// The task tools as a client's own tools, which Codex 0.171.0 declares in the client's namespace
// (core/src/tools/handlers/dynamic.rs:52-84) and records once the client answers, as a
// `DynamicToolCall` under the model's call id (:244-275; its fields, protocol/src/items.rs:314-343,
// and its answer's text items, protocol/src/dynamic_tools.rs:65-75), the call's output being that
// one text (core/src/tools/context.rs:609-634). No recorded session served them so, so the lines
// are built from that source on the recorded `create_thread` call's lines (`TASK_TURN`, 3-5).
test("draws a task tool's create_thread call that Codex completed as a client's tool as a subagent call, linked to the task its answer names", async () => {
  const task = "01a28a90-0000-7000-8000-00000000d1a1"
  const args = {
    prompt: "Count the lines of notes.txt in the working directory and report only the number.",
    title: "Count notes lines",
  }
  const answer = JSON.stringify({ threadId: task })
  const lines = [
    {
      timestamp: "2026-12-18T18:56:55.860Z",
      ordinal: 98,
      type: "response_item",
      payload: {
        type: "function_call",
        status: "completed",
        id: "fc_client_create",
        name: "create_thread",
        namespace: "codex_tui",
        arguments: JSON.stringify(args),
        call_id: "call_client_create",
      },
    },
    {
      timestamp: "2026-12-18T18:56:56.155Z",
      ordinal: 100,
      type: "event_msg",
      payload: {
        type: "item_completed",
        thread_id: "01a28a83-2088-7aa3-9073-f515d79aab41",
        turn_id: "01a28a83-9f68-7130-998a-1a5d5a5ab3ce",
        item: {
          type: "DynamicToolCall",
          id: "call_client_create",
          namespace: "codex_tui",
          tool: "create_thread",
          arguments: args,
          status: "completed",
          content_items: [{ type: "inputText", text: answer }],
          success: true,
          duration: { secs: 0, nanos: 290194067 },
        },
        started_at_ms: 1797620215865,
        completed_at_ms: 1797620216155,
      },
    },
    {
      timestamp: "2026-12-18T18:56:56.229Z",
      ordinal: 101,
      type: "response_item",
      payload: {
        type: "function_call_output",
        id: "fco_client_create",
        call_id: "call_client_create",
        output: answer,
      },
    },
  ]
  const host = await viewer()
  try {
    await host.watch()
    const read = transcriptReader(NO_DELIVERIES)
    for (const line of lines)
      for (const event of read(JSON.stringify(line))) host.stream.event(event)
    const frames = rowFrames(host.frames())
    expect(lastCalls(frames).get("create_thread")).toMatchObject({
      kind: "subagent",
      title: "Count notes lines",
      view: { kind: "subagent", tasks: [{ title: args.prompt }] },
    })
    expect(
      resultsOf(frames).find((result) => result.toolCallId === "call_client_create"),
    ).toMatchObject({ status: "in_progress", view: { kind: "subagent", children: [task] } })
    expect(subagentLists(host.frames()).at(-1)).toEqual([
      expect.objectContaining({
        id: task,
        state: "pending",
        title: "Count notes lines",
        toolCallId: "call_client_create",
      }),
    ])
  } finally {
    host.stream.stop()
    await host.nats.close()
  }
})

// `update_plan` with its arguments as Codex 0.171.0 declares them (protocol/src/plan_tool.rs:6-29),
// built from its source: no recorded session turned the tool on.
test("draws an update_plan call, where a session turns the tool on, as the session's to-do list and its call as a plan update, and keeps a list with an open entry through the next turn", async () => {
  const host = await viewer()
  try {
    await host.watch()
    const plan = [
      { status: "in_progress", step: "Read the notes" },
      { status: "pending", step: "Run the checks" },
      { status: "pending", step: "Write the summary" },
    ]
    const read = transcriptReader(NO_DELIVERIES)
    const line = functionCall("plan", "update_plan", { explanation: "Start with the notes.", plan })
    for (const event of read(JSON.stringify({ timestamp: "2026-11-14T00:00:00Z", ...line }))) {
      host.stream.event(event)
    }
    const entries = plan.map(({ status, step }) => ({ content: step, status }))
    expect(host.frames().filter((frame) => frame.kind === "plan")).toEqual([
      expect.objectContaining({ plan: { entries }, toolCallId: "call_plan" }),
    ])
    expect(lastCalls(rowFrames(host.frames())).get("update_plan")).toMatchObject({
      kind: "plan",
      title: "Start with the notes.",
      view: { kind: "plan", plan: { entries } },
    })
    for (const event of read(
      JSON.stringify({
        payload: { turn_id: "turn-next", type: "task_started" },
        timestamp: "2026-11-14T00:00:10Z",
        type: "event_msg",
      }),
    )) {
      host.stream.event(event)
    }
    expect(
      host
        .frames()
        .filter((frame) => frame.kind === "plan")
        .at(-1),
    ).toMatchObject({
      plan: { entries },
    })
  } finally {
    host.stream.stop()
    await host.nats.close()
  }
})

/** The record Codex completed for a code-mode script's nested call `item`, as an
 *  `item_completed` line. */
const nestedRecord = (item: object): object => ({
  type: "event_msg",
  payload: { type: "item_completed", item },
})

// Each record as Codex 0.171.0 writes it, built from its source as no recorded session holds
// them: `McpToolCall` and `DynamicToolCall` (protocol/src/items.rs:315-345, :500-534), and the
// extensions' web search, sleep and picture (ext/items/src/lib.rs:35-45). A code-mode script's
// search or picture is an extension's: Codex's own `WebSearch` and `ImageGeneration` records are
// those of the model's hosted calls (the case after this one).
test("shows a code-mode script's nested MCP, client tool, web search, sleep and picture calls, each with its kind and title", async () => {
  const frames = await rowsFor([
    nestedRecord({
      arguments: { args: ["search", "notes"] },
      id: "nested-mcp",
      result: { content: [{ text: "No results.", type: "text" }], isError: false },
      server: "envoy",
      status: "completed",
      tool: "dispatch",
      type: "McpToolCall",
    }),
    nestedRecord({
      arguments: { prompt: "Count the words of notes.txt.", title: "Count words" },
      content_items: [
        { text: '{"threadId":"01a28a90-0000-7000-8000-000000000001"}', type: "inputText" },
      ],
      id: "nested-dynamic",
      namespace: "codex_tui",
      status: "completed",
      success: true,
      tool: "create_thread",
      type: "DynamicToolCall",
    }),
    nestedRecord({
      action: { type: "openPage", url: "https://example.com/docs" },
      id: "nested-page",
      kind: "web.search",
      query: "codex docs",
      type: "Extension",
    }),
    nestedRecord({ durationMs: 1_000, id: "nested-sleep", kind: "clock.sleep", type: "Extension" }),
    nestedRecord({
      id: "nested-picture",
      kind: "image_gen.generation",
      revisedPrompt: "A red circle.",
      status: "completed",
      type: "Extension",
    }),
  ])
  const calls = new Map(
    frames.flatMap((frame) =>
      frame.kind === "message"
        ? frame.message.parts.flatMap((part) =>
            part.type === "tool-call" ? [[frame.message.id, part] as const] : [],
          )
        : [],
    ),
  )
  expect(calls.get("nested-mcp")).toMatchObject({
    kind: "other",
    status: "completed",
    title: "envoy.dispatch",
    toolName: "dispatch",
  })
  expect(calls.get("nested-dynamic")).toMatchObject({
    kind: "subagent",
    title: "Count words",
    toolName: "create_thread",
  })
  expect(calls.get("nested-page")).toMatchObject({
    kind: "fetch",
    title: "codex docs",
    view: { kind: "fetch", url: "https://example.com/docs" },
  })
  expect(calls.get("nested-sleep")).toMatchObject({ kind: "other", toolName: "sleep" })
  expect(calls.get("nested-picture")).toMatchObject({
    kind: "other",
    title: "A red circle.",
    toolName: "image_generation",
  })
  expect(resultsOf(frames).find((result) => result.toolCallId === "nested-mcp")).toMatchObject({
    output: "No results.",
    status: "completed",
  })
})

// A code-mode script's nested call runs through the model's own tool handlers under a call id
// `exec-<uuid>` (core/src/tools/code_mode/delegate.rs:323, mod.rs:352-436 at rust-v0.171.0). So a
// nested `apply_patch` completes a `FileChange` record (core/src/tools/events.rs:599-619; its
// fields, protocol/src/items.rs:441-457 and protocol/src/protocol.rs:4199-4204, :4663-4677), and
// a nested `view_image` an `ImageView` record whose path is the picture's `file:` URI
// (core/src/tools/handlers/view_image.rs:147-153, :214-219; protocol/src/items.rs:418-426;
// utils/path-uri/src/lib.rs:687-694). No recorded session ran them, so each line is built from
// that source.
test("shows a code-mode script's nested file change and picture view at their records' places, titled by the files it changed and by the picture's path", async () => {
  const change = "exec-3f0c7a52-9d1e-4b8a-a6f2-51c0de4b7e11"
  const view = "exec-8a41d0b6-2c57-4e3f-9b18-7d6e2f0a9c34"
  const frames = await rowsFor([
    functionCall("before", "exec_command", { cmd: "ls" }),
    nestedRecord({
      type: "FileChange",
      id: change,
      changes: {
        "/work/new-project/a.txt": {
          type: "update",
          unified_diff: "@@ -1 +1 @@\n-alpha\n+beta\n",
          move_path: null,
        },
      },
      status: "completed",
      stdout: "Success. Updated the following files:\nM a.txt\n",
      stderr: "",
    }),
    nestedRecord({ type: "ImageView", id: view, path: `file://${PICTURE}` }),
    functionCall("after", "exec_command", { cmd: "ls" }),
  ])
  const rows = frames.map((frame) =>
    frame.kind === "message"
      ? { call: frame.message.parts[0], id: frame.message.id }
      : { id: `result of ${frame.result.toolCallId}` },
  )
  expect(rows.map((row) => row.id)).toEqual([
    "fc_before",
    change,
    `result of ${change}`,
    view,
    `result of ${view}`,
    "fc_after",
  ])
  expect(rows[1]?.call).toMatchObject({
    kind: "edit",
    status: "completed",
    title: "/work/new-project/a.txt",
    toolName: "apply_patch",
    view: { kind: "edit", path: "/work/new-project/a.txt" },
  })
  expect(rows[3]?.call).toMatchObject({
    kind: "read",
    status: "completed",
    title: PICTURE,
    toolName: "view_image",
    view: { kind: "read", path: PICTURE },
  })
})

/** A picture's bytes as Codex records them for a hosted picture: a one-pixel PNG, in base64. */
const GENERATED_PICTURE =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="

/** The record Codex completed for the model's hosted call, `item`, as an `item_completed` line of
 *  its turn (protocol/src/protocol.rs:2228-2244 at rust-v0.171.0). */
const hostedRecord = (item: object): object => ({
  type: "event_msg",
  payload: {
    type: "item_completed",
    thread_id: "01a1d759-d095-7453-9f17-07e18e58c9be",
    turn_id: "turn-hosted",
    item,
    started_at_ms: 1_794_614_400_000,
    completed_at_ms: 1_794_614_400_000,
  },
})

// Codex makes a `WebSearch` or an `ImageGeneration` record only of the model's hosted call
// (core/src/event_mapping.rs:232-258; the records, protocol/src/items.rs:404-416, :428-438; the
// calls, protocol/src/models.rs:1352-1395 at rust-v0.171.0), and a paginated rollout writes the
// record first and then the call's own response item, under one id
// (core/src/stream_events_utils.rs:429-466). Built from that source: no recorded session made one.
const hostedCalls = [
  [
    "a hosted picture",
    {
      type: "ImageGeneration",
      id: "ig_hosted",
      status: "completed",
      revised_prompt: "A blue square on white.",
      result: GENERATED_PICTURE,
    },
    {
      type: "image_generation_call",
      id: "ig_hosted",
      status: "completed",
      revised_prompt: "A blue square on white.",
      result: GENERATED_PICTURE,
    },
    { title: "A blue square on white.", toolName: "image_generation" },
    PICTURE_PLACEHOLDER,
  ],
  [
    "a hosted web search",
    {
      type: "WebSearch",
      id: "ws_hosted",
      query: "codex rollout format",
      action: { type: "search", query: "codex rollout format" },
    },
    {
      type: "web_search_call",
      id: "ws_hosted",
      status: "completed",
      action: { type: "search", query: "codex rollout format" },
    },
    { kind: "fetch", title: "codex rollout format", toolName: "web_search" },
    "completed",
  ],
] as const
test.each(hostedCalls)(
  "draws %s, whose record a paginated rollout writes before the call, as the one call titled by its words, with no empty result before its own",
  async (_label, record, call, fields, output) => {
    const frames = await rowsFor([
      paginatedRollout,
      hostedRecord(record),
      { type: "response_item", payload: call },
    ])
    const calls = frames.flatMap((frame) =>
      frame.kind === "message"
        ? frame.message.parts.filter((part) => part.type === "tool-call")
        : [],
    )
    expect(calls).toEqual([expect.objectContaining(fields)])
    expect(resultsOf(frames).map((result) => [result.output, result.status])).toEqual([
      [output, "completed"],
    ])
    expect(JSON.stringify(frames)).not.toContain(GENERATED_PICTURE)
  },
)

// Every publisher writes a picture's placeholder line in the picture's place for a viewer that
// reads no list of a result's pictures, and a viewer that reads the list drops one such line for
// each picture it lists, the first ones first, so a line of the tool's own that reads the same
// stays.
test("writes the placeholder line of each picture a result lists in the picture's place, beside a line of the tool's own that reads the same", async () => {
  const results = resultsOf(
    await rowsFor([
      functionCall("chart", "render_chart", { data: "sales.csv" }),
      {
        type: "response_item",
        payload: {
          call_id: "call_chart",
          id: "fco_chart",
          output: [
            { type: "input_text", text: "Chart:" },
            { type: "input_image", image_url: `data:image/png;base64,${GENERATED_PICTURE}` },
            { type: "input_text", text: PICTURE_PLACEHOLDER },
          ],
          type: "function_call_output",
        },
      },
    ]),
  )
  expect(results).toHaveLength(1)
  expect(results[0]?.images).toEqual([
    { bytes: 70, cursor: expect.any(String), mimeType: "image/png" },
  ])
  expect(results[0]?.output).toBe(["Chart:", PICTURE_PLACEHOLDER, PICTURE_PLACEHOLDER].join("\n"))
})

// Codex's terminal names an MCP call by its server and its tool (tui/src/history_cell/
// mcp_preview.rs:30 at rust-v0.171.0); Codex names the server's tools `mcp__<server>`.
test("titles an MCP server's tool call by its server and its tool, whatever its tool is called", async () => {
  const frames = await rowsFor([
    {
      type: "response_item",
      payload: {
        arguments: JSON.stringify({ cmd: "echo not a shell" }),
        call_id: "call_mcp",
        id: "fc_mcp",
        name: "exec_command",
        namespace: "mcp__envoy",
        type: "function_call",
      },
    },
  ])
  expect(lastCalls(frames).get("exec_command")).toMatchObject({
    kind: "other",
    title: "envoy.exec_command",
  })
})

// A client chooses the name of the context it adds as an output with no call, so the name says
// nothing of who sent it: a key `hook` names none of the plugin's hooks.
test("shows an output with no call under Codex tool output whatever name its client chose", async () => {
  const frames = await rowsFor([
    {
      type: "response_item",
      payload: {
        id: "fco_hook",
        name: "hook",
        output: "Hook words.",
        type: "function_call_output",
      },
    },
  ])
  expect(shownRows(frames)).toEqual([
    {
      id: "e:fco_hook",
      parts: [
        { text: `Codex tool output${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`, type: "text" },
        { text: "Hook words.", type: "text" },
      ],
    },
  ])
})

/** A V1 `spawn_agent` record that links `CHILD_THREAD` at `at`. */
const spawnRecord = (at: number): object => ({
  timestamp: new Date(at).toISOString(),
  type: "event_msg",
  payload: {
    completed_at_ms: at,
    item: {
      id: "call_spawn",
      prompt: "Print the date.",
      receiver_thread_ids: [CHILD_THREAD],
      status: "completed",
      tool: "spawn_agent",
      type: "CollabAgentToolCall",
    },
    type: "item_completed",
  },
})

/** A line of `CHILD_THREAD`'s own rollout at `at`: its turn's start, or its end. */
const childTurn = (at: number, type: "task_started" | "task_complete"): string =>
  JSON.stringify({
    timestamp: new Date(at).toISOString(),
    type: "event_msg",
    payload: { turn_id: "child-turn", type },
  })

// The session's rollout and the child's own are read apart, so a record of the session's can be
// read after a newer one of the child's.
test("keeps a subagent's state from a record newer than one read after it", async () => {
  const host = await viewer()
  try {
    await host.watch()
    const read = transcriptReader(NO_DELIVERIES)
    const T = 1_794_614_400_000
    for (const event of read(JSON.stringify(spawnRecord(T)))) host.stream.event(event)
    for (const raw of [childTurn(T + 100, "task_started"), childTurn(T + 300, "task_complete")]) {
      for (const event of read(raw)) host.stream.childEvent?.(CHILD_THREAD, CHILD, event)
    }
    const olderWait = {
      timestamp: new Date(T + 400).toISOString(),
      type: "event_msg",
      payload: {
        completed_at_ms: T + 200,
        item: {
          agents_states: { [CHILD_THREAD]: "running" },
          id: "call_wait",
          receiver_thread_ids: [CHILD_THREAD],
          status: "completed",
          tool: "wait",
          type: "CollabAgentToolCall",
        },
        type: "item_completed",
      },
    }
    for (const event of read(JSON.stringify(olderWait))) host.stream.event(event)
    expect(
      subagentLists(host.frames())
        .at(-1)
        ?.map((entry) => entry.state),
    ).toEqual(["completed"])
  } finally {
    host.stream.stop()
    await host.nats.close()
  }
})

// A child's process is the session's: one that a process before this one ran, whose records
// end with no end of it, ended with that process, and a record this process reads later runs it.
test("reads a subagent no record of which was written since this process began to follow the session, and that no record ended, as incomplete", async () => {
  const T = 1_794_614_400_000
  const host = await viewer(T + 1_000)
  try {
    await host.watch()
    const read = transcriptReader(NO_DELIVERIES)
    for (const event of read(JSON.stringify(spawnRecord(T)))) host.stream.event(event)
    for (const event of read(childTurn(T + 100, "task_started"))) {
      host.stream.childEvent?.(CHILD_THREAD, CHILD, event)
    }
    expect(
      subagentLists(host.frames())
        .at(-1)
        ?.map((entry) => entry.state),
    ).toEqual(["incomplete"])
    for (const event of read(childTurn(T + 2_000, "task_started"))) {
      host.stream.childEvent?.(CHILD_THREAD, CHILD, event)
    }
    expect(
      subagentLists(host.frames())
        .at(-1)
        ?.map((entry) => entry.state),
    ).toEqual(["running"])
  } finally {
    host.stream.stop()
    await host.nats.close()
  }
})

/** Rows of `CHILD_THREAD`'s own rollout at `at` that are no turn's start: a call, and its words. */
const childRows = [
  [
    "a call",
    (at: number): string =>
      JSON.stringify({
        timestamp: new Date(at).toISOString(),
        type: "response_item",
        payload: {
          arguments: JSON.stringify({ cmd: "date" }),
          call_id: "call_child_date",
          id: "fc_child_date",
          name: "exec_command",
          type: "function_call",
        },
      }),
  ],
  [
    "its words",
    (at: number): string =>
      JSON.stringify({
        timestamp: new Date(at).toISOString(),
        type: "response_item",
        payload: {
          content: [{ text: "Still counting.", type: "output_text" }],
          id: "msg_child_words",
          role: "assistant",
          type: "message",
        },
      }),
  ],
] as const

// This server can start again while Codex runs on, so a subagent whose turn began before the
// server's start runs on where a row of its own is written after it.
test.each(childRows)(
  "reads a subagent whose turn began before this process followed the session as running once its own rollout writes %s since",
  async (_label, row) => {
    const T = 1_794_614_400_000
    const host = await viewer(T + 1_000)
    try {
      await host.watch()
      const read = transcriptReader(NO_DELIVERIES)
      for (const event of read(JSON.stringify(spawnRecord(T)))) host.stream.event(event)
      for (const raw of [childTurn(T + 100, "task_started"), row(T + 2_000)]) {
        for (const event of read(raw)) host.stream.childEvent?.(CHILD_THREAD, CHILD, event)
      }
      expect(stateRuns(subagentLists(host.frames()))).toEqual(["incomplete", "running"])
    } finally {
      host.stream.stop()
      await host.nats.close()
    }
  },
)

// Codex records a collaboration call interrupted where its wait or close stopped short
// (protocol/src/items.rs:361-366 at rust-v0.171.0).
test("draws a subagent call whose record says it was interrupted as incomplete", async () => {
  const frames = await rowsFor([
    functionCall("close", "close_agent", { target: CHILD_THREAD }),
    nestedRecord({
      id: "call_close",
      receiver_thread_ids: [CHILD_THREAD],
      status: "interrupted",
      tool: "close_agent",
      type: "CollabAgentToolCall",
    }),
    {
      type: "response_item",
      payload: {
        call_id: "call_close",
        id: "fco_close",
        output: "{}",
        type: "function_call_output",
      },
    },
  ])
  expect(resultsOf(frames).map((result) => result.status)).toEqual(["incomplete"])
})

// A program in the session can queue its own line under a client id the plugin gave a line of
// its own: Codex keeps the id as it is given.
test("shows a line under a client id the plugin's record keeps for other words under the label, untagged", async () => {
  const state = states()
  const inbox = codexInboxDirectory(state, SESSION)
  const clientId = queueClientId(QUEUED_AT + 40)
  recordQueued(inbox, clientId, "The plugin's words", {
    content: "The plugin's words",
    dispatchMessageId: "send-reused",
  })
  recordFollowing(inbox, "this process", QUEUED_AT)
  const frames = await rowsFor(
    [userMessage("reused", "Other words", clientId)],
    inboxDeliveries(state, SESSION, () => true),
  )
  expect(
    frames.map((frame) => frame.kind === "message" && frame.message.dispatchMessageId),
  ).toEqual([undefined])
  expect(shownRows(frames)).toEqual([
    {
      id: "e:reused",
      parts: [
        {
          text: `sender not recorded: a person, another session, Dispatch or a notice${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`,
          type: "text",
        },
        { text: "Other words", type: "text" },
      ],
    },
  ])
})

// A line an older plugin queued cut ends with the line naming its file under the plugin's state
// (`fitArgument`), which no record of this plugin's names: the path is hidden once the file is
// found to hold the text, never from the line's words alone.
test("hides the file a queued line no record names says holds its text only where the plugin's spilled file holds it", async () => {
  const state = states()
  const words = `Please read:\n${"The deploy failed at step four.\n".repeat(4_000)}`
  const queued = fitArgument(words, codexSpillDirectory(state))
  const start = queued.slice(0, queued.lastIndexOf("\n\n"))
  const line = userMessage("spilled", queued, queueClientId(QUEUED_AT + 30_001))
  const hidden = await rowsFor([line], inboxDeliveries(state, SESSION))
  expect(JSON.stringify(hidden)).not.toContain(state)
  expect(shownRows(hidden)[0]?.parts[1]).toEqual({
    text: `${start}${spilledEnding(Buffer.byteLength(words), "[local path]")}`,
    type: "text",
  })
  for (const name of readdirSync(codexSpillDirectory(state))) {
    writeFileSync(join(codexSpillDirectory(state), name), "Other text.")
  }
  const shown = await rowsFor([line], inboxDeliveries(state, SESSION))
  expect(shownRows(shown)[0]?.parts[1]).toEqual({ text: queued, type: "text" })
})
