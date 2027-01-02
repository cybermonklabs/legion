import { afterEach, expect, spyOn, test } from "bun:test"
import {
  appendFileSync,
  closeSync,
  existsSync,
  mkdirSync,
  openSync,
  readdirSync,
  writeFileSync,
} from "node:fs"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import {
  codexInboxDirectory,
  discardWaiting,
  HOOK_CONTEXT_MAX_BYTES,
  inboxContext,
  putInbox,
} from "../src/codex/codex-inbox"
import { processStarted } from "../src/codex/codex-process-reads"
import { isPersonsTurn } from "../src/codex/codex-rollouts"
import { readServedCodexSession } from "../src/codex/codex-served-session"
import {
  type CodexSessionRecord,
  codexEndedFile,
  codexSessionRecordFile,
  markSessionEnded,
  readCodexSessionRecord,
  writeCodexSessionRecord,
} from "../src/codex/codex-session-record"
import * as sessionIdentity from "../src/session-identity"
import {
  readForkedFrom,
  readSessionHandoff,
  sessionHandoffFile,
  writeSessionHandoff,
} from "../src/session-identity"
import { type Rollout, turnStarted, writeRollout } from "./codex-record-fixture"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const scratch = temporaryDirectories("codex-prompt-hook")
const SOURCE = "01a2c32f-41ea-7930-af61-c1b043981a73"
const FORK = "01a2c32f-9b42-7360-9595-3af3bd55be90"
const TURN = "01a2c32f-ec7b-76b2-8b18-45ce0dd51301"

const opened: Rollout[] = []
afterEach(() => {
  for (const rollout of opened.splice(0)) rollout.close()
})

async function onTheFork() {
  const root = scratch()
  const home = join(root, "codex-home")
  const data = join(root, "plugin-data")
  const source = writeRollout(home, { made: 1, thread: SOURCE })
  const fork = writeRollout(home, {
    made: 2,
    thread: FORK,
    base: source.here(),
    forkedFrom: SOURCE,
  })
  opened.push(source, fork)
  const started = processStarted(process.pid)
  if (started === undefined) throw new Error("this process's start cannot be read")
  const record: CodexSessionRecord = {
    codex_executable: "/opt/codex",
    codex_home: home,
    codex_started: started,
    cwd: "/fork",
    session_id: FORK,
    source: "fork",
    transcript_path: fork.path,
  }
  const file = codexSessionRecordFile(data, process.pid)
  const handoff = sessionHandoffFile(data, process.pid)
  await writeCodexSessionRecord(file, record)
  await writeSessionHandoff(handoff, SOURCE)
  await writeSessionHandoff(handoff, FORK, true)
  return { data, file, fork, handoff, record, source }
}

function startsTurn(rollout: Rollout, attribution: Readonly<Record<string, unknown>>): void {
  rollout.append(
    { type: "event_msg", payload: { type: "task_started", turn_id: TURN, ...attribution } },
    { type: "turn_context", payload: { turn_id: TURN, cwd: "/source" } },
  )
}

const startedBy = (turn_trigger: string) => ({
  turn_attribution: { turn_id: TURN, turn_trigger },
})

const promptHook = (
  data: string,
  input: Readonly<Record<string, unknown>>,
  output?: "pipe" | number,
) => hook("prompt", data, input, output)

type HookName = "prompt" | "tool"

function startHook(
  name: HookName,
  data: string,
  input: Readonly<Record<string, unknown>>,
  output: "pipe" | number = "pipe",
  preload: readonly string[] = [],
) {
  return Bun.spawn(
    [process.execPath, ...preload, join(import.meta.dir, `../hooks/codex-${name}-hook.ts`)],
    {
      env: { PATH: process.env["PATH"] ?? "", PLUGIN_DATA: data, ...NO_TRANSPILER_CACHE },
      stdin: new TextEncoder().encode(
        JSON.stringify({
          session_id: SOURCE,
          turn_id: TURN,
          cwd: "/source",
          hook_event_name: name === "tool" ? "PostToolUse" : "UserPromptSubmit",
          model: "gpt-5.5",
          permission_mode: "default",
          prompt: "Go on here.",
          ...input,
        }),
      ),
      stdout: output,
      stderr: "pipe",
    },
  )
}

async function hook(
  name: HookName,
  data: string,
  input: Readonly<Record<string, unknown>>,
  output?: "pipe" | number,
) {
  const child = startHook(name, data, input, output)
  const [stdout, stderr, exitCode] = await Promise.all([
    child.stdout instanceof ReadableStream ? new Response(child.stdout).text() : "",
    new Response(child.stderr).text(),
    child.exited,
  ])
  return { exitCode, stderr, stdout }
}

const SILENT = { exitCode: 0, stderr: "", stdout: "" }

test("a person's prompt in the thread that the fork came from records that thread for the process again", async () => {
  const { data, file, handoff, record, source } = await onTheFork()
  await markSessionEnded(data, process.pid, SOURCE)
  startsTurn(source, startedBy("user"))

  expect(await promptHook(data, { transcript_path: source.path })).toEqual(SILENT)
  expect(await readCodexSessionRecord(file)).toEqual({
    ...record,
    cwd: "/source",
    session_id: SOURCE,
    source: "resume",
    transcript_path: source.path,
  })
  expect(await readSessionHandoff(handoff)).toBe(SOURCE)
  expect(await readForkedFrom(handoff, SOURCE)).toEqual([])
  expect(existsSync(codexEndedFile(data, process.pid, SOURCE))).toBe(false)
})

test.each([
  ["the start of a fork", "fork", [SOURCE]],
  ["a person's prompt", "resume", []],
])(
  "a prompt finishes the move of a hook that was killed between its two files at %s, whoever started its turn",
  async (_, source, sources) => {
    const { data, file, fork, handoff, record } = await onTheFork()
    const begun = { ...record, source }
    await writeCodexSessionRecord(file, begun)
    await writeSessionHandoff(handoff, SOURCE)
    startsTurn(fork, {})

    const inFork = { session_id: FORK, cwd: "/fork", transcript_path: fork.path }
    expect(await promptHook(data, inFork)).toEqual(SILENT)
    expect(await readSessionHandoff(handoff)).toBe(FORK)
    expect(await readForkedFrom(handoff, FORK)).toEqual(sources)
    expect(await readCodexSessionRecord(file)).toEqual(begun)
  },
)

test.each([
  ["a turn that codex queue started", startedBy("queue"), {}],
  ["a turn whose start names no trigger, as in Codex 0.160.0", {}, {}],
  ["a sub-agent", startedBy("user"), { agent_id: "agent-1" }],
  ["a thread that keeps no rollout", startedBy("user"), { transcript_path: null }],
] as const)("a prompt of %s leaves the process with its thread", async (_, attribution, input) => {
  const { data, file, handoff, record, source } = await onTheFork()
  startsTurn(source, attribution)

  expect(await promptHook(data, { transcript_path: source.path, ...input })).toEqual(SILENT)
  expect(await readCodexSessionRecord(file)).toEqual(record)
  expect(await readSessionHandoff(handoff)).toBe(FORK)
})

const START_LINE = `${JSON.stringify({
  type: "event_msg",
  payload: { type: "task_started", turn_id: TURN, ...startedBy("user") },
})}\n`

test.each([
  ["no start", ""],
  ["half of the turn's start", START_LINE.slice(0, -40)],
] as const)(
  "a person's turn is known once its start is whole, where the first look finds an older turn and then %s",
  async (_, early) => {
    const { source } = await onTheFork()
    source.append(turnStarted)
    appendFileSync(source.path, early)
    let pauses = 0
    const isPersons = await isPersonsTurn(source.path, TURN, async () => {
      pauses += 1
      appendFileSync(source.path, START_LINE.slice(early.length))
    })
    expect({ isPersons, pauses }).toEqual({ isPersons: true, pauses: 1 })
  },
)

test.each([
  ["codex queue as its trigger", startedBy("queue")],
  ["no trigger", {}],
] as const)("a turn whose start names %s is not looked for again", async (_, attribution) => {
  const { source } = await onTheFork()
  startsTurn(source, attribution)
  const looksAgain = () => Promise.reject(new Error("the start was there at the first look"))
  expect(await isPersonsTurn(source.path, TURN, looksAgain)).toBe(false)
})

test("a prompt whose turn never gets its start says so in one line and leaves the process with its thread", async () => {
  const { data, file, handoff, record, source } = await onTheFork()
  source.append(turnStarted)

  const { exitCode, stderr, stdout } = await promptHook(data, { transcript_path: source.path })
  expect({ exitCode, stdout }).toEqual({ exitCode: 0, stdout: "" })
  expect(stderr.trimEnd().split("\n")).toEqual([
    expect.stringContaining(`Codex wrote no start of turn ${TURN}`),
  ])
  expect(await readCodexSessionRecord(file)).toEqual(record)
  expect(await readSessionHandoff(handoff)).toBe(FORK)
})

test.each([
  ["another session", FORK],
  ["the session of the prompt, and only one of the two files does", SOURCE],
])(
  "a prompt changes no record that an earlier process with the same ID left, where it names %s",
  async (_, session_id) => {
    const { data, file, handoff, record, source } = await onTheFork()
    const earlier = { ...record, codex_started: "1", session_id }
    await writeCodexSessionRecord(file, earlier)
    startsTurn(source, startedBy("user"))

    expect(await promptHook(data, { transcript_path: source.path })).toEqual(SILENT)
    expect(await readCodexSessionRecord(file)).toEqual(earlier)
    expect(await readSessionHandoff(handoff)).toBe(FORK)
  },
)

test("a prompt on a shared app server, which keeps a record for each thread, writes none for the process", async () => {
  const { source } = await onTheFork()
  const data = join(scratch(), "plugin-data")
  startsTurn(source, startedBy("user"))

  expect(await promptHook(data, { transcript_path: source.path })).toEqual(SILENT)
  expect(existsSync(codexSessionRecordFile(data, process.pid))).toBe(false)
})

const UNAVAILABLE = { content: "notice: Envoy inbound unavailable", status: true } as const
const RESTORED = { content: "notice: Envoy inbound restored", status: true } as const

const linesIn = (place: "waiting" | "taken", data: string, thread: string): string[] =>
  readdirSync(join(codexInboxDirectory(data, thread), place)).sort()
const waitingIn = (data: string, thread: string): string[] => linesIn("waiting", data, thread)

test("a prompt shows the waiting status lines of its own thread and takes no message", async () => {
  const { data, source } = await onTheFork()
  startsTurn(source, startedBy("queue"))
  const own = codexInboxDirectory(data, SOURCE)
  const messages = [
    await putInbox(own, { content: "a message" }, "1.json"),
    await putInbox(own, { content: "x".repeat(HOOK_CONTEXT_MAX_BYTES) }, "2.json"),
  ]
  await putInbox(own, UNAVAILABLE, "3.json")
  await putInbox(own, RESTORED, "4.json")
  const shell = { content: "the output of !pwd", status: true, shell: true } as const
  await putInbox(own, shell, "5.json")
  await putInbox(codexInboxDirectory(data, FORK), UNAVAILABLE)

  const { stdout, ...rest } = await promptHook(data, { transcript_path: source.path })
  expect(rest).toEqual({ exitCode: 0, stderr: "" })
  expect(stdout === "" ? "" : JSON.parse(stdout)).toEqual({
    hookSpecificOutput: {
      additionalContext: inboxContext([UNAVAILABLE, RESTORED, shell]),
      hookEventName: "UserPromptSubmit",
    },
  })
  expect(waitingIn(data, SOURCE)).toEqual(messages)
  expect(waitingIn(data, FORK)).toHaveLength(1)
})

test.each([
  ["prompt", "tool"],
  ["tool", "prompt"],
] as const)(
  "a status line that the %s hook showed is not shown again by the %s hook",
  async (first, second) => {
    const { data, source } = await onTheFork()
    startsTurn(source, startedBy("queue"))
    await putInbox(codexInboxDirectory(data, SOURCE), UNAVAILABLE)
    const input = { transcript_path: source.path }

    expect((await hook(first, data, input)).stdout).toContain(UNAVAILABLE.content)
    expect(await hook(second, data, input)).toEqual(SILENT)
  },
)

async function killBeforeOutput(
  killed: HookName,
  data: string,
  input: Readonly<Record<string, unknown>>,
  check: () => Promise<void>,
) {
  const reached = join(data, "reached-the-output")
  const preload = join(data, "stop-before-the-output.ts")
  writeFileSync(
    preload,
    `import { writeFileSync } from "node:fs"
Bun.write = async () => {
  writeFileSync(${JSON.stringify(reached)}, "")
  process.kill(process.pid, "SIGSTOP")
  return 0
}
`,
  )
  const child = startHook(killed, data, input, "pipe", ["--preload", preload])
  try {
    await until("the hook before its output", () => existsSync(reached))
    await check()
  } finally {
    child.kill("SIGKILL")
    await child.exited
  }
}

test("cleanup keeps shell output and missed notices across a killed prompt hook", async () => {
  const { data, source } = await onTheFork()
  startsTurn(source, startedBy("queue"))
  const own = codexInboxDirectory(data, SOURCE)
  const input = { transcript_path: source.path }
  await putInbox(own, { content: "shell before cleanup", status: true, shell: true })
  await putInbox(own, { content: "notice before cleanup", status: true, retentionGap: true })
  await putInbox(own, UNAVAILABLE)
  expect(await discardWaiting(own)).toBe(1)
  await killBeforeOutput("prompt", data, input, async () => {
    expect(waitingIn(data, SOURCE)).toEqual([])
    await discardWaiting(own)
    expect(await hook("tool", data, input)).toEqual(SILENT)
  })
  const { stdout, stderr, exitCode } = await hook("tool", data, input)
  expect({ stderr, exitCode }).toEqual({ stderr: "", exitCode: 0 })
  expect(stdout.match(/notice before cleanup/g)).toHaveLength(1)
  expect(stdout.match(/shell before cleanup/g)).toHaveLength(1)
  expect(stdout).not.toContain(UNAVAILABLE.content)
  expect(await hook("prompt", data, input)).toEqual(SILENT)
})

test.each([
  ["prompt", "tool"],
  ["tool", "prompt"],
] as const)(
  "a status line that a killed %s hook had taken shows once, at the next %s hook",
  async (killed, next) => {
    const { data, source } = await onTheFork()
    startsTurn(source, startedBy("queue"))
    const own = codexInboxDirectory(data, SOURCE)
    await putInbox(own, UNAVAILABLE)
    const input = { transcript_path: source.path }
    await killBeforeOutput(killed, data, input, async () => {
      expect(waitingIn(data, SOURCE)).toEqual([])
      expect(await hook(next, data, input)).toEqual(SILENT)
    })
    expect((await hook(next, data, input)).stdout).toContain(UNAVAILABLE.content)
    expect(await hook(killed, data, input)).toEqual(SILENT)
  },
)

test("a prompt that cannot show the waiting status lines still records the return to its thread", async () => {
  const { data, file, record, source } = await onTheFork()
  await writeCodexSessionRecord(file, {
    ...record,
    session_id: SOURCE,
    transcript_path: source.path,
  })
  startsTurn(source, startedBy("user"))
  const own = codexInboxDirectory(data, SOURCE)
  await putInbox(own, UNAVAILABLE)
  writeFileSync(join(own, "taken"), "")

  const { exitCode, stderr, stdout } = await promptHook(data, { transcript_path: source.path })
  expect({ exitCode, stdout }).toEqual({ exitCode: 0, stdout: "" })
  expect(stderr).toStartWith("envoy: could not show the session its waiting status lines")
  expect(await readServedCodexSession(data, process.pid)).toMatchObject({
    record: { session_id: SOURCE },
    isMoveOver: true,
  })
  expect(waitingIn(data, SOURCE)).toHaveLength(1)
})

for (const [does, isStuck, waiting, taken] of [
  ["puts both status lines back", false, ["1.json", "2.json"], []],
  ["puts the second status line back although the first is stuck", true, ["2.json"], ["1.json"]],
] as const) {
  test.skipIf(process.platform !== "linux")(
    `a prompt whose output cannot be written ${does}`,
    async () => {
      const { data, source } = await onTheFork()
      startsTurn(source, startedBy("queue"))
      const own = codexInboxDirectory(data, SOURCE)
      await putInbox(own, UNAVAILABLE, "1.json")
      await putInbox(own, RESTORED, "2.json")
      if (isStuck) {
        mkdirSync(join(own, "takes", "1.json"), { recursive: true })
        writeFileSync(join(own, "takes", "1.json", "note.json"), "{}")
        mkdirSync(join(own, "finished", "note.json"), { recursive: true })
      }

      const full = openSync("/dev/full", "r+")
      try {
        const { exitCode, stderr } = await promptHook(data, { transcript_path: source.path }, full)
        expect(exitCode).toBe(0)
        expect({
          waiting: linesIn("waiting", data, SOURCE),
          taken: linesIn("taken", data, SOURCE),
        }).toEqual({ waiting: [...waiting], taken: [...taken] })
        expect(stderr).toMatch(
          /could not show the session its waiting status lines — .*(ENOSPC|no space left on device|not written in full)/i,
        )
        expect(stderr.includes("could not put a status line back")).toBe(isStuck)
      } finally {
        closeSync(full)
      }
    },
  )
}

test("a sub-agent's prompt leaves the waiting status lines to the session", async () => {
  const { data, source } = await onTheFork()
  await putInbox(codexInboxDirectory(data, SOURCE), UNAVAILABLE)

  const input = { transcript_path: source.path, agent_id: "agent-1" }
  expect(await promptHook(data, input)).toEqual(SILENT)
  expect(waitingIn(data, SOURCE)).toHaveLength(1)
})

test("a move that ends while a hook reads which session is served is read whole", async () => {
  const { data, file, handoff, record } = await onTheFork()
  const read = sessionIdentity.readSessionHandoff
  let hasMoved = false
  const reads = spyOn(sessionIdentity, "readSessionHandoff").mockImplementation(async (path) => {
    if (!hasMoved) {
      hasMoved = true
      await writeCodexSessionRecord(file, { ...record, session_id: SOURCE, source: "resume" })
      await writeSessionHandoff(handoff, SOURCE)
    }
    return await read(path)
  })
  try {
    expect(await readServedCodexSession(data, process.pid)).toMatchObject({
      record: { session_id: SOURCE },
      isMoveOver: true,
    })
  } finally {
    reads.mockRestore()
  }
})
