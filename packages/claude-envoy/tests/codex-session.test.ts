import { afterEach, describe, expect, jest, spyOn, test } from "bun:test"
import { chmodSync, existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs"
import * as fsPromises from "node:fs/promises"
import { readdir, rm } from "node:fs/promises"
import { join } from "node:path"
import {
  AGENT_STREAM_PROTOCOL,
  agentStreamControlSubject,
  IDEMPOTENCY_KEY_COMMITTED,
  type TranscriptSources,
  UNKNOWN_TRANSCRIPT_SOURCES,
  USER_TURN_ACCEPT_TIMEOUT_MS,
} from "@legion/contracts"
import {
  type DeliveryReplyArgs,
  type RenderInboundResult,
  renderInbound,
} from "@legion/envoy-client/delivery"
import {
  type DispatchClient,
  DispatchServiceError,
  DispatchWriteLandedError,
} from "@legion/envoy-client/dispatch-http"
import { frameIdentity } from "@legion/envoy-client/host/frame-identity"
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { turnsUntil } from "@legion/test-fixtures/fake-clock"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import { errors } from "@nats-io/nats-core"
import type { Subprocess } from "bun"
import { SESSION_START_HOOK_TIMEOUT_MS } from "../hooks/codex-hook-bounds"
import { sessionAdmission } from "../src/channel-connection"
import type { ChannelConnection, ChannelTopicSubscription } from "../src/channel-topics"
import { createClaudeRecordRuntime } from "../src/claude-record-delivery"
import { startCodexAgentStream } from "../src/codex/codex-agent-stream"
import {
  askSideQuestion,
  codexProcessEnv,
  fitArgument,
  queueMessage,
  readSpilledEnding,
  readSpilledText,
  saysRepeat,
} from "../src/codex/codex-cli"
import { CodexRollout } from "../src/codex/codex-history"
import { createCodexHostRecords } from "../src/codex/codex-host-records"
import { type CodexInboxItem, NO_DELIVERIES, shownContent } from "../src/codex/codex-inbox"
import { withSharedCodexMutation } from "../src/codex/codex-owner"
import { processStarted, processStartedLater } from "../src/codex/codex-process-reads"
import { takeOverCodexRecords } from "../src/codex/codex-record-takeover"
import { callingThread } from "../src/codex/codex-server"
import {
  codexHome,
  codexPluginDataDirectory,
  codexProcessId,
  codexSessionRecordFile,
  codexSubcommand,
  lineNamesSharedAppServer,
  markSharedCodexThreadEnded,
  pruneCodexSessionRecords,
  publishSharedCodexRegistration,
  readCodexSessionRecord,
  readSharedCodexState,
  reclaimEndedSharedCodexRecords,
  recordOfProcess,
  recordSharedCodexRegistration,
  type SharedCodexState,
  sharedAppServer,
  sharedAppServerLater,
  sharedCodexEndedFile,
  sharedCodexMutationDirectory,
  sharedCodexRecordActive,
  sharedCodexRecordFile,
  sharedCodexThreadEnded,
  writeCodexSessionRecord,
  writeSharedCodexRecord,
} from "../src/codex/codex-session-record"
import {
  CODEX_BETWEEN_SESSIONS_REFUSAL,
  CODEX_COMMAND_REFUSAL,
  createCodexUserTurnRouter,
} from "../src/codex/codex-user-turns"
import { hostFileSteps } from "../src/host-file-records"
import { takeWithdrawn } from "../src/recorded-user-turns"
import { FakeNats, waitFor } from "./channel-session-harness"
import { personPostFrame, personSendFrame } from "./dispatch-frames"
import { collected } from "./row-deadline"

const directory = temporaryDirectory("codex-session")

describe("the Codex session record", () => {
  test("is written whole and read back; a missing or foreign file reads as none", async () => {
    const file = codexSessionRecordFile(directory, 4242)
    expect(file).toBe(join(directory, "codex-sessions", "4242.json"))
    expect(await readCodexSessionRecord(file)).toBeUndefined()
    const record = {
      codex_executable: "/opt/codex",
      codex_home: "/home/a/.codex",
      codex_started: "123",
      cwd: "/work",
      session_id: "01a1",
      source: "startup",
      transcript_path: "/home/a/.codex/sessions/r.jsonl",
    }
    await writeCodexSessionRecord(file, record)
    expect(await readCodexSessionRecord(file)).toEqual(record)
    await Bun.write(file, '{"session_id": ""}')
    expect(await readCodexSessionRecord(file)).toBeUndefined()
  })

  test("a shared thread's unload and resume leave the other threads alone", async () => {
    const state = join(directory, "shared-threads")
    const pid = process.pid
    const first = sharedCodexRecordFile(state, pid, "first")
    const second = sharedCodexRecordFile(state, pid, "second")
    const started = "this-process"
    const record = {
      codex_executable: null,
      codex_home: "/h",
      codex_started: started,
      cwd: "/w",
      generation: "first-load",
      session_id: "first",
      source: "startup",
      transcript_path: "/first.jsonl",
    }
    await writeCodexSessionRecord(first, record)
    await writeCodexSessionRecord(second, { ...record, session_id: "second" })
    const threads = async (processStart = started) =>
      [...(await readSharedCodexState(state, pid, processStart)).live.keys()].sort()
    expect(await threads()).toEqual(["first", "second"])
    expect(await threads("a-process-that-reused-the-pid")).toEqual([])

    const earlierInstance = "a".repeat(32)
    const laterInstance = "b".repeat(32)
    await recordSharedCodexRegistration(first, record.generation, earlierInstance)
    await recordSharedCodexRegistration(first, record.generation, laterInstance)
    await recordSharedCodexRegistration(second, record.generation, "c".repeat(32))
    expect((await readSharedCodexState(state, pid, started)).endedRegistrations).toEqual([])

    await markSharedCodexThreadEnded(first, record.generation)
    expect(await sharedCodexRecordActive(first, record.generation)).toBe(false)
    expect(await threads()).toEqual(["second"])
    expect(
      (await readSharedCodexState(state, pid, started)).endedRegistrations
        .map(({ record: ended, clientInstanceID }) => [ended.session_id, clientInstanceID])
        .sort(),
    ).toEqual([
      ["first", earlierInstance],
      ["first", laterInstance],
    ])

    await writeSharedCodexRecord(first, { ...record, generation: "second-load", source: "resume" })
    expect(existsSync(sharedCodexEndedFile(first, record.generation))).toBe(true)
    expect(await sharedCodexRecordActive(first, record.generation)).toBe(false)
    expect(await sharedCodexRecordActive(first, "second-load")).toBe(true)
    expect(await threads()).toEqual(["first", "second"])
    expect(() => sharedCodexRecordFile(state, pid, "../first")).toThrow("invalid thread id")
  })

  test("a record is this process's only when it names this process's start", async () => {
    const started = await processStartedLater(process.pid)
    const record = {
      codex_executable: null,
      codex_home: "/h",
      cwd: "/w",
      codex_started: started ?? null,
      session_id: "s",
      source: null,
      transcript_path: "/rollout.jsonl",
    }
    expect(record.codex_started).not.toBeNull()
    expect(recordOfProcess(record, started)).toBe(true)
    expect(recordOfProcess({ ...record, codex_started: "1" }, started)).toBe(false)
    expect(recordOfProcess({ ...record, codex_started: null }, started)).toBe(false)
    expect(recordOfProcess(record, undefined)).toBe(false)
    const exited = Bun.spawnSync(["true"]).pid
    expect(processStarted(exited, 5_000)).toBeUndefined()
    expect(await processStartedLater(exited)).toBeUndefined()
  })

  test("Codex's shared app server is told apart from a codex process of its own", async () => {
    const sharedArgv = ["sh", "-c", "read line; :", "app-server"]
    const ownArgv = ["sh", "-c", "read line; :"]
    const shared = Bun.spawn(sharedArgv, { stdin: "pipe" })
    const own = Bun.spawn(ownArgv, { stdin: "pipe" })
    try {
      await untilListedAs(shared, sharedArgv)
      await untilListedAs(own, ownArgv)
      expect(sharedAppServer(shared.pid, 60_000)).toBe(true)
      expect(sharedAppServer(own.pid, 60_000)).toBe(false)
      expect(await sharedAppServerLater(shared.pid)).toBe(true)
      expect(await sharedAppServerLater(own.pid)).toBe(false)
    } finally {
      shared.kill()
      own.kill()
    }
  })

  test("the subcommand is the first argument that is neither an option nor an option's value", () => {
    expect(codexSubcommand(["app-server", "--listen", "unix://"])).toBe("app-server")
    expect(codexSubcommand(["-c", "model=x", "app-server"])).toBe("app-server")
    expect(codexSubcommand(["-C", "app-server"])).toBeUndefined()
    expect(codexSubcommand(["resume", "app-server"])).toBe("resume")
    expect(codexSubcommand(["fix", "the", "app-server", "tests"])).toBe("fix")
    expect(codexSubcommand(["--dangerously-bypass-hook-trust"])).toBeUndefined()
    expect(codexSubcommand(["agents", "--no-daemon"])).toBe("agents")
  })

  test("where there is no /proc, ps's line of the arguments names the shared app server where, past a value that may hold blanks, it ends in that subcommand and its options", () => {
    expect(lineNamesSharedAppServer("codex app-server --managed-daemon")).toBe(true)
    expect(lineNamesSharedAppServer("codex agents --no-daemon")).toBe(true)
    expect(lineNamesSharedAppServer("codex -c model=x app-server")).toBe(true)
    expect(lineNamesSharedAppServer("codex -- app-server")).toBe(true)
    expect(lineNamesSharedAppServer("codex -C /My Project app-server --managed-daemon")).toBe(true)
    expect(lineNamesSharedAppServer("codex -C /My Project app-server --listen unix://x")).toBe(true)
    expect(lineNamesSharedAppServer('codex -c model="o3 mini" agents')).toBe(true)
    expect(lineNamesSharedAppServer("sh -c read line; : app-server")).toBe(true)
    expect(lineNamesSharedAppServer("sh -c read line; :")).toBe(false)
    expect(lineNamesSharedAppServer("codex -m gpt-5 list the agents in this repo")).toBe(false)
    expect(lineNamesSharedAppServer("codex -m gpt-5 fix app-server tests")).toBe(false)
    expect(lineNamesSharedAppServer("codex -m gpt-5 fix app-server --now tests please")).toBe(false)
    expect(lineNamesSharedAppServer("codex -C app-server")).toBe(false)
    expect(lineNamesSharedAppServer("codex resume app-server")).toBe(false)
    expect(lineNamesSharedAppServer("codex fix the app-server tests")).toBe(false)
    expect(lineNamesSharedAppServer("codex --dangerously-bypass-hook-trust")).toBe(false)
    expect(lineNamesSharedAppServer("codex")).toBe(false)
  })

  test("the records of codex processes that exited are pruned, and a live one's is kept", async () => {
    const state = join(directory, "prune")
    const exited = Bun.spawnSync(["true"]).pid
    const record = {
      codex_executable: null,
      codex_home: "/h",
      codex_started: null,
      cwd: "/w",
      session_id: "s",
      source: null,
      transcript_path: "/rollout.jsonl",
    }
    await writeCodexSessionRecord(codexSessionRecordFile(state, exited), record)
    await writeCodexSessionRecord(codexSessionRecordFile(state, process.pid), record)
    await pruneCodexSessionRecords(state)
    expect(readdirSync(join(state, "codex-sessions")).sort()).toEqual([`${process.pid}.json`])
  })

  test("a message too long for one argument is spilled to a file the queued line names", () => {
    expect(fitArgument("short", undefined)).toBe("short")
    const long = "x".repeat(200_000)
    expect(() => fitArgument(long, undefined)).toThrow("over what codex queue takes")
    const fitted = fitArgument(long, join(directory, "spill"))
    expect(Buffer.byteLength(fitted)).toBeLessThan(10_000)
    const file = /the whole of it is in (.+)\.\]$/.exec(fitted)?.[1]
    expect(file).toBeDefined()
    expect(readFileSync(file ?? "", "utf8")).toBe(long)
  })

  test("the queued part of a message too long for one argument says that it may be a repeat", () => {
    const long = shownContent({ content: "x".repeat(200_000), mayBeRepeat: true })
    const fitted = fitArgument(long, join(directory, "spill"))
    expect(fitted).toContain(`x\n${MAY_BE_A_REPEAT}\n\n`)
    const ending = readSpilledEnding(fitted)
    if (ending === undefined) throw new Error("the queued part names no file")
    expect(readSpilledText(ending, fitted.slice(0, ending.start))).toBe(long)
  })

  test("a text that an earlier release queued is a possible repeat by the line of that release", () => {
    const line =
      "\nThis may be a repeat: the session ended before it could tell whether you had this message."
    expect(saysRepeat(`Ship it.${line}`)).toBe(true)
    const long = `${"x".repeat(200_000)}${line}`
    const fitted = fitArgument(long, join(directory, "spill"))
    expect(saysRepeat(fitted)).toBe(true)
    const ending = readSpilledEnding(fitted)
    if (ending === undefined) throw new Error("the queued part names no file")
    expect(readSpilledText(ending, fitted.slice(0, ending.start))).toBe(long)
  })

  test.each([
    ["short", "Ship it."],
    ["too long for one argument", "x".repeat(200_000)],
  ])(
    "a message that is %s is a possible repeat by its last line, and not by a quote of that line",
    (_, words) => {
      const isRepeat = (item: CodexInboxItem): boolean =>
        saysRepeat(fitArgument(shownContent(item), join(directory, "spill")))
      const quoting = `What does this mean?\n${MAY_BE_A_REPEAT}\n${words}`
      expect({
        quoting: isRepeat({ content: quoting }),
        repeat: isRepeat({ content: words, mayBeRepeat: true }),
        repeatThatQuotes: isRepeat({ content: quoting, mayBeRepeat: true }),
      }).toEqual({ quoting: false, repeat: true, repeatThatQuotes: true })
    },
  )

  // If this test fails because it is brittle, delete it.
  test("the plugin's state directory follows from where Codex installed it", () => {
    expect(
      codexPluginDataDirectory("/h/.codex/plugins/cache/legion-plugins/claude-envoy/1.2.3"),
    ).toBe("/h/.codex/plugins/data/claude-envoy-legion-plugins")
    expect(codexPluginDataDirectory("/data/checkout/packages/claude-envoy")).toBeUndefined()
  })

  test("Codex's home is CODEX_HOME, else ~/.codex", () => {
    expect(codexHome({ CODEX_HOME: "/x", HOME: "/h" })).toBe("/x")
    expect(codexHome({ CODEX_HOME: "", HOME: "/h" })).toBe("/h/.codex")
  })

  test("the codex process is the nearest ancestor named codex, else the parent", () => {
    const processParent = 600
    const parents = new Map([
      [processParent, 500],
      [500, 400],
    ])
    const names = new Map([[500, "codex"]])
    expect(
      codexProcessId(
        (pid) => names.get(pid),
        (pid) => parents.get(pid),
        processParent,
      ),
    ).toBe(500)
    expect(
      codexProcessId(
        () => "bash",
        () => undefined,
        processParent,
      ),
    ).toBe(processParent)
  })
})

const HAS_PROC = existsSync("/proc/self/cmdline")

function listedAs(pid: number, argv: readonly string[]): boolean {
  if (HAS_PROC) {
    try {
      return readFileSync(`/proc/${pid}/cmdline`, "utf8") === argv.map((arg) => `${arg}\0`).join("")
    } catch {
      return false
    }
  }
  const ps = Bun.spawnSync(["ps", "-o", "args=", "-p", String(pid)])
  return ps.exitCode === 0 && ps.stdout.toString().trim() === argv.join(" ")
}

async function untilListedAs(child: Subprocess, argv: readonly string[]): Promise<void> {
  await until(`the machine to list ${JSON.stringify(argv)} as running`, () => {
    if (listedAs(child.pid, argv)) return true
    if (child.exitCode !== null || child.signalCode !== null) {
      throw new Error(
        `${JSON.stringify(argv)} ended (${child.exitCode ?? child.signalCode}) before the machine listed it as running`,
      )
    }
    return false
  })
}

function fakeConnection() {
  const published: { subject: string; payload: unknown }[] = []
  const queues: { push(message: { data: Uint8Array; reply?: string }): void }[] = []
  const subscribed = new Set<string>()
  let closedForGood = false
  const connection = {
    isClosed: () => closedForGood,
    publish(subject: string, data: Uint8Array) {
      published.push({ payload: JSON.parse(new TextDecoder().decode(data)), subject })
    },
    subscribe(subject: string): ChannelTopicSubscription {
      subscribed.add(subject)
      const pending: { data: Uint8Array; reply?: string }[] = []
      let wake: (() => void) | undefined
      let closed = false
      queues.push({
        push(message) {
          pending.push(message)
          wake?.()
        },
      })
      const iterator = {
        async *[Symbol.asyncIterator]() {
          while (!closed) {
            const next = pending.shift()
            if (next !== undefined) yield next
            else await new Promise<void>((resolve) => (wake = resolve))
          }
        },
      }
      return Object.assign(iterator, {
        unsubscribe() {
          subscribed.delete(subject)
          closed = true
          wake?.()
        },
      }) as unknown as ChannelTopicSubscription
    },
  } as unknown as ChannelConnection
  const control = (type: string, reply?: string): void => {
    for (const queue of queues) {
      queue.push({
        data: new TextEncoder().encode(JSON.stringify({ type })),
        ...(reply === undefined ? {} : { reply }),
      })
    }
  }
  return {
    connection,
    control,
    published,
    subscribed,
    closeForGood: () => {
      closedForGood = true
    },
  }
}

describe("the Codex live view", () => {
  test.each(["gpt-x", "gpt-y"])(
    "tells a viewer who keeps watching where the next thread comes from before its first row, also where it runs %s",
    async (model) => {
      const { connection, control, published } = fakeConnection()
      let transcriptSources: TranscriptSources = { kind: "none" }
      const stream = startCodexAgentStream({
        connection,
        sessionId: "pod",
        transcriptSources: () => transcriptSources,
      })
      const rollout = new CodexRollout(
        "rollout.jsonl",
        NO_DELIVERIES,
        () => {},
        async () => undefined,
      )
      stream.attachRollout(rollout)
      stream.event({ at: 10, effort: null, kind: "settings", model: "gpt-x" })
      control("watch")
      await until("the state of the first thread", () => published.length > 0)
      stream.event({ at: 11, id: "u1", kind: "user", text: "thread one" })

      const before = published.length
      transcriptSources = { kind: "sessions", sessions: ["another"] }
      stream.attachRollout(rollout)
      stream.event({ at: 20, effort: null, kind: "settings", model })
      stream.event({ at: 21, id: "u2", kind: "user", text: "thread two" })
      stream.stop()
      const frames = published
        .slice(before)
        .map(({ payload }) => payload as { kind: string; transcriptSources?: TranscriptSources })
      expect(frames.map(({ kind }) => kind)).toContain("message")
      expect(frames[0]?.transcriptSources).toEqual(transcriptSources)
    },
  )

  test("replays the transcript's conversation, tagged rows and settings once a viewer watches", async () => {
    const { connection, control, published } = fakeConnection()
    let clock = 1_000
    const stream = startCodexAgentStream({
      transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
      connection,
      now: () => clock++,
      sessionId: "s1",
    })
    stream.event({ at: 10, effort: null, kind: "settings", model: "gpt-x" })
    stream.event({
      at: 11,
      dispatchMessageId: "message-1",
      id: "u1",
      kind: "user",
      text: "ship it",
    })
    stream.event({ at: 12, id: "a1", kind: "assistant", text: "on it" })
    stream.event({
      arguments: '{"cmd":"ls"}',
      at: 13,
      callId: "c1",
      id: "c1",
      kind: "tool-call",
      name: "exec_command",
    })
    stream.event({ at: 14, callId: "c1", kind: "tool-result", output: "README.md" })
    stream.event({
      at: 15,
      dispatchMessageId: "message-2",
      id: "hook-message",
      kind: "user",
      text: "mid-turn words",
    })
    control("watch")
    await Bun.sleep(10)
    control("replay", "_INBOX.1")
    await Bun.sleep(10)
    const reply = published.find((entry) => entry.subject === "_INBOX.1")?.payload as {
      frames: {
        kind: string
        message?: Record<string, unknown>
        result?: Record<string, unknown>
      }[]
    }
    const messages = reply.frames
      .filter((frame) => frame.kind === "message")
      .map((frame) => frame.message)
    expect(messages.map((message) => message?.["role"])).toEqual([
      "user",
      "assistant",
      "assistant",
      "user",
    ])
    expect(messages[0]).toMatchObject({ dispatchMessageId: "message-1" })
    expect(messages[1]).toMatchObject({ model: "openai/gpt-x" })
    expect(messages[2]?.["parts"]).toEqual([
      {
        argsText: '{\n  "cmd": "ls"\n}',
        kind: "execute",
        title: "ls",
        toolCallId: "c1",
        toolName: "exec_command",
        type: "tool-call",
        view: { command: "ls", kind: "execute" },
      },
    ])
    expect(messages[3]).toMatchObject({ dispatchMessageId: "message-2" })
    expect(reply.frames.find((frame) => frame.kind === "tool-result")?.result).toMatchObject({
      output: "README.md",
      toolCallId: "c1",
      toolName: "exec_command",
    })
    expect(reply.frames.at(-1)).toMatchObject({
      kind: "settings",
      model: "openai/gpt-x",
      reported: true,
    })
    stream.stop()
  })

  test("a replay before any watch hands out nothing", async () => {
    const { connection, control, published } = fakeConnection()
    const stream = startCodexAgentStream({
      transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
      connection,
      sessionId: "s2",
    })
    stream.event({ at: 1, id: "u1", kind: "user", text: "hello" })
    control("replay", "_INBOX.2")
    await Bun.sleep(10)
    expect(published.find((entry) => entry.subject === "_INBOX.2")?.payload).toMatchObject({
      frames: [],
    })
    stream.stop()
  })

  test("ignores an interrupt and still replays the conversation", async () => {
    const nats = new FakeNats()
    const stream = startCodexAgentStream({
      transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
      connection: nats,
      sessionId: "s2",
    })
    const subject = agentStreamControlSubject("s2")
    try {
      stream.event({ at: 1, id: "u1", kind: "user", text: "keep this conversation" })
      nats.emit(
        subject,
        JSON.stringify({ type: "interrupt", turnId: "some-turn", v: AGENT_STREAM_PROTOCOL }),
        "_INBOX.stop",
      )
      nats.emit(subject, JSON.stringify({ type: "watch", v: AGENT_STREAM_PROTOCOL }))
      nats.emit(
        subject,
        JSON.stringify({ type: "replay", v: AGENT_STREAM_PROTOCOL }),
        "_INBOX.replay",
      )
      await waitFor(
        async () => nats.repliesOn("_INBOX.replay").length > 0,
        "the replay after interrupt",
      )
      expect(nats.repliesOn("_INBOX.stop")).toEqual([])
      expect(JSON.parse(nats.repliesOn("_INBOX.replay")[0] ?? "null")).toMatchObject({
        frames: expect.arrayContaining([
          expect.objectContaining({
            kind: "message",
            message: expect.objectContaining({
              parts: [{ text: "keep this conversation", type: "text" }],
            }),
          }),
        ]),
      })
    } finally {
      stream.stop()
    }
  })

  test("a live view started for an id the connection is not admitted as yet takes its control subject once it is", async () => {
    const { connection, subscribed } = fakeConnection()
    const admission = sessionAdmission("s1-before-new")
    const stream = startCodexAgentStream({
      transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
      admitted: admission.admitted,
      connection,
      sessionId: "s2",
    })
    await Bun.sleep(10)
    expect([...subscribed]).toEqual([])
    admission.admit("s2")
    await Bun.sleep(10)
    expect([...subscribed]).toEqual([agentStreamControlSubject("s2")])
    stream.stop()
  })

  test("a /new takes the new id's control subject only once the connection is admitted as it", async () => {
    const { connection, subscribed } = fakeConnection()
    const admission = sessionAdmission("s3")
    const stream = startCodexAgentStream({
      transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
      admitted: admission.admitted,
      connection,
      sessionId: "s3",
    })
    await Bun.sleep(10)
    expect([...subscribed]).toEqual([agentStreamControlSubject("s3")])
    stream.rebind("s4")
    await Bun.sleep(10)
    expect([...subscribed]).toEqual([])
    admission.admit("s4")
    await Bun.sleep(10)
    expect([...subscribed]).toEqual([agentStreamControlSubject("s4")])
    stream.stop()
  })

  test("a second /new before the first id is admitted takes only the latest id's subject", async () => {
    const { connection, subscribed } = fakeConnection()
    const admission = sessionAdmission("s5")
    const stream = startCodexAgentStream({
      transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
      admitted: admission.admitted,
      connection,
      sessionId: "s5",
    })
    stream.rebind("s6")
    stream.rebind("s7")
    admission.admit("s6")
    await Bun.sleep(10)
    expect([...subscribed]).toEqual([])
    admission.admit("s7")
    await Bun.sleep(10)
    expect([...subscribed]).toEqual([agentStreamControlSubject("s7")])
    stream.stop()
  })

  test("an admission that lands for an id the session has left takes nothing", async () => {
    const { connection, subscribed } = fakeConnection()
    const waits = new Map<string, PromiseWithResolvers<void>>()
    const stream = startCodexAgentStream({
      transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
      admitted: (session) => {
        const wait = Promise.withResolvers<void>()
        waits.set(session, wait)
        return wait.promise
      },
      connection,
      sessionId: "s8",
    })
    stream.rebind("s9")
    stream.rebind("s10")
    waits.get("s9")?.resolve()
    await Bun.sleep(10)
    expect([...subscribed]).toEqual([])
    waits.get("s10")?.resolve()
    await Bun.sleep(10)
    expect([...subscribed]).toEqual([agentStreamControlSubject("s10")])
    stream.stop()
  })

  test("on a connection swapped in while a /new's move is pending, the new id's control subject waits for the admission", async () => {
    const first = fakeConnection()
    const admission = sessionAdmission("s11")
    const stream = startCodexAgentStream({
      transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
      admitted: admission.admitted,
      connection: first.connection,
      sessionId: "s11",
    })
    stream.rebind("s12")
    first.closeForGood()
    const swapped = fakeConnection()
    stream.useConnection(swapped.connection)
    await Bun.sleep(10)
    expect([...swapped.subscribed]).toEqual([])
    admission.admit("s12")
    await Bun.sleep(10)
    expect([...swapped.subscribed]).toEqual([agentStreamControlSubject("s12")])
    expect([...first.subscribed]).toEqual([])
    stream.stop()
  })

  test("on a connection swapped in for an admitted id, the control subject is taken at once, and frames go out on it", async () => {
    const first = fakeConnection()
    const stream = startCodexAgentStream({
      transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
      admitted: sessionAdmission("s13").admitted,
      connection: first.connection,
      sessionId: "s13",
    })
    first.closeForGood()
    const swapped = fakeConnection()
    stream.useConnection(swapped.connection)
    await Bun.sleep(10)
    expect([...swapped.subscribed]).toEqual([agentStreamControlSubject("s13")])
    swapped.control("watch")
    await Bun.sleep(10)
    stream.event({ at: 1, id: "u1", kind: "user", text: "after the swap" })
    expect(swapped.published.length).toBeGreaterThan(0)
    stream.stop()
  })

  // If this test fails because it is brittle, delete it.
  test("a control subscription that ends on a live connection is taken again a second later, and not after a /new or a stop", async () => {
    useRowGuard(15_000)
    const nats = new FakeNats()
    const stream = startCodexAgentStream({
      transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
      connection: nats,
      sessionId: "s15",
      warn: () => {},
    })
    const subject = agentStreamControlSubject("s15")
    const renewed = agentStreamControlSubject("s16")
    const takes = (taken: string): number =>
      nats.calls.filter((call) => call === `nats.subscribe ${taken}`).length
    const refusal = new errors.PermissionViolationError(
      "Permissions Violation for Subscription",
      "subscription",
      subject,
    )
    expect(takes(subject)).toBe(1)

    const endedAt = performance.now()
    nats.failSubscription(subject, refusal)
    await waitFor(async () => takes(subject) === 2, "the control subject taken again")
    expect(performance.now() - endedAt).toBeGreaterThanOrEqual(900)
    expect(nats.liveSubscriptions(subject)).toBe(1)

    nats.failSubscription(subject, refusal)
    await Bun.sleep(100)
    stream.rebind("s16")
    expect(takes(renewed)).toBe(1)
    await Bun.sleep(1_500)
    expect(takes(subject)).toBe(2)
    expect(takes(renewed)).toBe(1)

    nats.failSubscription(renewed, refusal)
    await Bun.sleep(100)
    stream.stop()
    await Bun.sleep(1_500)
    expect(takes(renewed)).toBe(1)
    expect(nats.liveSubscriptions(renewed)).toBe(0)
  }, 15_000)
})

const MESSAGE = "33333333-3333-4333-8333-333333333333"

const THREAD = "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5b"

function send(mode: "steer" | "btw", body: string): RenderInboundResult {
  const raw = personSendFrame({ session: THREAD, eventId: "evt-1", messageId: MESSAGE, body, mode })
  return renderInbound(raw, THREAD)
}

describe("the Codex router of a person's messages", () => {
  const closes: (() => Promise<void>)[] = []
  afterEach(async () => {
    for (const close of closes.splice(0).reverse()) await close()
  })

  async function harness(
    body: string,
    options: {
      readonly acceptThrows?: Error
      readonly askThrows?: Error
      readonly posting?: (attempt: number) => Promise<void>
      readonly running?: string
    } = {},
  ) {
    const home = join(directory, `router-${crypto.randomUUID()}`)
    const binding = { sessionId: THREAD, journalId: THREAD }
    const records = createCodexHostRecords({
      binding,
      codexHome: home,
      stateDirectory: home,
      steps: hostFileSteps(),
    })
    closes.push(records.close)
    const opened = await takeOverCodexRecords({
      binding,
      records,
      stateDirectory: home,
      listenerTopics: async () => undefined,
    })
    if (opened.kind !== "found") throw new Error(`no records: ${JSON.stringify(opened)}`)
    const runtime = createClaudeRecordRuntime({ binding, records })
    closes.push(runtime.close)
    const delivered: CodexInboxItem[] = []
    const replies: DeliveryReplyArgs[] = []
    const replySessions: (string | undefined)[] = []
    const asked: string[] = []
    const warnings: string[] = []
    const dispatchBounds: number[] = []
    const accept = (named: Readonly<Record<string, string>>) => {
      if (options.acceptThrows !== undefined) throw options.acceptThrows
      return { body, delivery: "steer", ...named }
    }
    let live = THREAD
    const router = createCodexUserTurnRouter({
      records: runtime,
      ask: async (question) => {
        asked.push(question)
        if (options.askThrows !== undefined) throw options.askThrows
        return `answer to ${question}`
      },
      deliver: async (item) => {
        delivered.push(item)
      },
      dispatch: async (ms) => {
        dispatchBounds.push(ms)
        return {
          acceptMessageDelivery: async (id: string) => accept({ message_id: id }),
          acceptCommentDelivery: async (id: string) => accept({ comment_id: id }),
        } as unknown as DispatchClient
      },
      reply: async (_delivery, result, acceptingSessionId) => {
        replies.push(result)
        replySessions.push(acceptingSessionId)
        await options.posting?.(replies.length)
      },
      runningSession: () => options.running ?? THREAD,
      sessionId: () => live,
      warn: (text) => {
        warnings.push(text)
      },
    })
    return {
      dispatchBounds,
      asked,
      delivered,
      replies,
      replySessions,
      warnings,
      move(id: string) {
        live = id
      },
      async prepare(rendered: RenderInboundResult) {
        return await router.prepareRecorded({
          rendered,
          identity: frameIdentity(THREAD, rendered, "mail:1"),
          view: await runtime.read(),
          check: () => undefined,
          start: () => undefined,
          guard: (write) => write(),
          stopped: new Promise(() => undefined),
        })
      },
    }
  }

  for (const [what, rendered, eventId, attempt, bound] of [
    ["a Send", send("steer", "the frame's words"), "evt-1", 1, 10_000],
    [
      "a direct post",
      renderInbound(
        personPostFrame({
          session: THREAD,
          eventId: "evt-post",
          postId: MESSAGE,
          body: "the frame's words",
          attempt: 2,
        }),
        THREAD,
      ),
      "evt-post",
      2,
      USER_TURN_ACCEPT_TIMEOUT_MS.comment,
    ],
  ] as const) {
    test(`${what} puts the body Dispatch stored into the session, taken through a client bounded for its route`, async () => {
      const session = await harness("the stored words")
      const turn = await session.prepare(rendered)
      expect(turn?.kind).toBe("plain")
      const work = turn?.work()
      work?.effect.catch(() => undefined)
      await work?.admitted
      expect(session.delivered).toEqual([
        {
          content: "the stored words",
          dispatchMessageId: MESSAGE,
          dispatchAttempt: attempt,
          eventId,
          identity: frameIdentity(THREAD, rendered, "mail:1"),
          take: { sessionId: THREAD, messageId: MESSAGE },
        },
      ])
      expect(session.dispatchBounds).toEqual([bound])
    })
  }

  test("a BTW is answered in a side question and posted back, writing nothing into the session", async () => {
    const session = await harness("unused")
    const turn = await session.prepare(send("btw", "which file?"))
    expect(await turn?.work().effect).toMatchObject({ kind: "answered-side-question" })
    expect(session.asked).toEqual(["which file?"])
    expect(session.replies).toEqual([{ key: expect.any(String), body: "answer to which file?" }])
    expect(session.delivered).toEqual([])
  })

  test("a BTW whose side question fails is answered with the error, and is no answered question", async () => {
    const session = await harness("unused", { askThrows: new Error("side turn failed") })
    const turn = await session.prepare(send("btw", "which file?"))
    expect(await turn?.work().effect).toEqual({
      kind: "failed",
      shown: false,
      reason: "side turn failed",
    })
    expect(session.replies).toEqual([{ key: expect.any(String), error: "side turn failed" }])
  })

  test("a BTW whose Codex stays between two sessions is asked in neither, and its asker is told once no hook can still end the move", async () => {
    const session = await harness("unused", { running: "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5c" })
    const turn = await session.prepare(send("btw", "which file?"))
    jest.useFakeTimers()
    try {
      const began = Date.now()
      const effect = turn?.work().effect
      await turnsUntil("the answer", () => session.replies.length > 0, {
        each: () => jest.advanceTimersByTime(100),
      })
      expect(Date.now() - began).toBeGreaterThanOrEqual(SESSION_START_HOOK_TIMEOUT_MS)
      expect(await effect).toMatchObject({ kind: "failed", shown: false })
    } finally {
      jest.useRealTimers()
    }
    expect(session.asked).toEqual([])
    expect(session.replies).toEqual([
      { key: expect.any(String), error: CODEX_BETWEEN_SESSIONS_REFUSAL },
    ])
  })

  for (const [body, command, bodySuffix] of [
    ["/model gpt-y", "/model", ""],
    ["/", "This message", " for a bare slash"],
    ["/ reply with one word", "This message", " for words after a nameless slash"],
    ["/ ", "This message", " for a space-only slash suffix"],
    ["/ \t\r\n\u00a0", "This message", " for a whitespace-only slash suffix"],
  ] as const) {
    test(`a / message is answered that it was not run${bodySuffix}`, async () => {
      const session = await harness(body)
      const turn = await session.prepare(send("steer", "/model gpt-y"))
      expect(turn?.kind).toBe("command")
      expect(session.replies).toEqual([])
      expect(await turn?.work().effect).toMatchObject({ kind: "answered-command", shown: false })
      expect(session.replies).toEqual([
        {
          key: expect.any(String),
          body: `${command} was not run: ${CODEX_COMMAND_REFUSAL}`,
          command_outcome: "refused",
        },
      ])
      expect(session.delivered).toEqual([])
    })
  }

  // If this test fails because it is brittle, delete it.
  test("an accept that landed with no answer back keeps the card, saying the accept was recorded", async () => {
    const landed = new DispatchWriteLandedError(
      IDEMPOTENCY_KEY_COMMITTED,
      409,
      "POST",
      `https://dispatch.test/api/v1/messages/${MESSAGE}/deliveries/1/accept`,
    )
    const session = await harness("unused", { acceptThrows: landed })
    expect(await session.prepare(send("steer", "ship it"))).toBeUndefined()
    expect(session.delivered).toEqual([])
    expect(session.replies).toEqual([])
    expect(session.warnings).toEqual([
      `Dispatch recorded this session's accept of message ${MESSAGE} and gave no copy of its answer (${landed.message}), so no turn follows; it arrives as a card`,
    ])
  })

  // If this test fails because it is brittle, delete it.
  test("a Send whose take Dispatch refuses because a Stop of this session withdrew it is neither a turn nor a card", async () => {
    const session = await harness("unused", {
      acceptThrows: new DispatchServiceError(
        "ACCEPT_WITHDRAWN",
        409,
        "a Stop of this session withdrew attempt 1",
      ),
    })
    const turn = await session.prepare(send("steer", "ship it"))
    expect(turn?.kind).toBe("stopped")
    expect(await turn?.work().effect).toMatchObject({ kind: "withdrawn", shown: false })
    expect(session.delivered).toEqual([])
    expect(session.replies).toEqual([])
    expect(session.warnings).toEqual([takeWithdrawn(MESSAGE)])
  })

  const replyRoute = `https://dispatch.test/api/v1/messages/${MESSAGE}/reply`
  for (const [mode, stored, outcome] of [
    ["steer", "/model gpt-y", "answered-command"],
    ["btw", "unused", "answered-side-question"],
  ] as const) {
    for (const [posted, error, posts] of [
      ["is stored", undefined, 1],
      [
        "landed with no answer back",
        new DispatchWriteLandedError(IDEMPOTENCY_KEY_COMMITTED, 409, "POST", replyRoute),
        1,
      ],
      ["failed once and is posted again", new Error("reply was not posted"), 2],
    ] as const) {
      test(`the Codex ${outcome} is handled only once its answer ${posted}, for the session that took it`, async () => {
        const reached = Promise.withResolvers<void>()
        const release = Promise.withResolvers<void>()
        const session = await harness(stored, {
          posting: async (attempt) => {
            reached.resolve()
            await release.promise
            if (attempt === 1 && error !== undefined) throw error
          },
        })
        const turn = await session.prepare(send(mode, "question"))
        let isHandled = false
        const effect = turn?.work().effect.then((handled) => {
          isHandled = true
          return handled
        })
        await reached.promise
        expect(isHandled).toBe(false)
        session.move("019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5c")
        release.resolve()
        expect(await effect).toMatchObject({ kind: outcome })
        expect(session.replies).toHaveLength(posts)
        expect(new Set(session.replySessions)).toEqual(new Set([THREAD]))
      })
    }
  }
})

describe("the environment a side question and codex queue run in", () => {
  test("is the codex process's own, read from /proc, so a model provider's env_key reaches it", () => {
    const read = (path: string): string => {
      expect(path).toBe("/proc/4242/environ")
      return "HOME=/home/José\0MODEL_GATEWAY_TOKEN=t=1\0EMPTY=\0"
    }
    expect(codexProcessEnv(4242, { HOME: "/server" }, read)).toEqual({
      EMPTY: "",
      HOME: "/home/José",
      MODEL_GATEWAY_TOKEN: "t=1",
    })
  })

  test("is the server's own where /proc cannot be read or holds nothing", () => {
    const fallback = { HOME: "/server" }
    const refuse = (): string => {
      throw new Error("ENOENT")
    }
    expect(codexProcessEnv(4242, fallback, refuse)).toBe(fallback)
    expect(codexProcessEnv(4242, fallback, () => "")).toBe(fallback)
  })

  test("reads a process's environment from /proc on Linux, non-ASCII values intact", async () => {
    if (process.platform !== "linux") return
    const child = Bun.spawn(["sh", "-c", "echo ready; read line; :"], {
      env: { NAME: "José", PATH: "/bin" },
      stdin: "pipe",
      stdout: "pipe",
    })
    const stdout = collected(child.stdout)
    let stdoutEnded = false
    let readFailure: { readonly error: unknown } | undefined
    const drained = stdout.ended.then(
      () => {
        stdoutEnded = true
      },
      (error: unknown) => {
        readFailure = { error }
        stdoutEnded = true
      },
    )
    const state = () =>
      `exit ${child.exitCode}, signal ${child.signalCode}; stdout ${JSON.stringify(stdout.text())}${
        readFailure === undefined ? "" : `; stdout read error: ${String(readFailure.error)}`
      }`
    let cleanup: PromiseSettledResult<unknown>[]
    try {
      await until("the environment child to print a complete ready line", async () => {
        if (stdoutEnded || child.exitCode !== null || child.signalCode !== null) {
          if (readFailure === undefined) {
            await settled(`the environment child's startup exit (${state()})`, child.exited)
            await settled("the environment child's stdout to drain after its exit", drained)
          }
          throw new Error(`environment child failed before a complete ready line: ${state()}`, {
            cause: readFailure?.error,
          })
        }
        return stdout.text().startsWith("ready\n")
      })
      expect(codexProcessEnv(child.pid, {})["NAME"]).toBe("José")
    } finally {
      cleanup = await Promise.allSettled([
        Promise.resolve().then(() => child.stdin.end()),
        Promise.resolve().then(() => {
          if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL")
        }),
        child.exited,
        drained,
      ])
    }
    const errors = cleanup.flatMap((outcome) =>
      outcome.status === "rejected" ? [outcome.reason] : [],
    )
    if (readFailure !== undefined) errors.push(readFailure.error)
    if (errors.length > 0)
      throw new AggregateError(errors, `environment child cleanup failed: ${state()}`)
  })
})

describe("codex queue", () => {
  const root = temporaryDirectory("codex-queue-argv")
  test("gets the message as one --message= argument, so a text that starts with - is not an option", async () => {
    const argvFile = join(root, "argv")
    const fake = join(root, "codex")
    writeFileSync(fake, `#!/bin/sh\nfor a in "$@"; do printf '%s\\0' "$a"; done > '${argvFile}'\n`)
    chmodSync(fake, 0o755)
    await queueMessage({ codexHome: root, env: {}, executable: fake }, "thread-1", "- item\n- two")
    expect(readFileSync(argvFile, "utf8").split("\0").slice(0, -1)).toEqual([
      "queue",
      "--thread",
      "thread-1",
      "--message=- item\n- two",
    ])
  })

  test("queues to the Legion worker's Unix app server", async () => {
    const command = join(root, "codex-remote")
    writeFileSync(
      command,
      '#!/bin/sh\n[ "$1" = queue ] && [ "$2" = --remote ] && [ "$3" = unix:///worker/bridge.sock ]\n',
      { mode: 0o755 },
    )
    await queueMessage(
      {
        codexHome: root,
        env: { LEGION_CODEX_QUEUE_REMOTE: "unix:///worker/bridge.sock" },
        executable: command,
      },
      "thread-1",
      "message",
    )
  })

  test("refuses a network endpoint for the Legion worker", async () => {
    await expect(
      queueMessage(
        {
          codexHome: root,
          env: { LEGION_CODEX_QUEUE_REMOTE: "ws://127.0.0.1:31415" },
          executable: "/nonexistent/codex",
        },
        "thread-1",
        "message",
      ),
    ).rejects.toThrow("must name an absolute Unix socket")
  })
})

test.each([false, true])(
  "a side question keeps its read-only profile and has no question tool (managed=%j)",
  async (managed) => {
    const calls = join(directory, `side-calls-${managed}`)
    const executable = join(directory, `side-codex-${managed}`)
    writeFileSync(
      executable,
      `#!/bin/sh
set -eu
printf '%s\\n' "$*" > '${calls}'
IFS= read -r initialize
printf '%s\\n' '{"id":1,"result":{}}'
IFS= read -r initialized
IFS= read -r fork
printf '%s\\n' "$fork" >> '${calls}'
printf '%s\\n' '{"id":2,"result":{"thread":{"id":"side"}}}'
IFS= read -r turn
printf '%s\\n' '{"id":3,"result":{"turn":{"id":"answer"}}}' \\
  '{"method":"item/completed","params":{"threadId":"side","item":{"type":"agentMessage","text":"fixture answer"}}}' \\
  '{"method":"turn/completed","params":{"threadId":"side","turn":{"id":"answer","status":"completed"}}}'
`,
      { mode: 0o755 },
    )
    const env = managed ? { LEGION_CODEX_QUEUE_REMOTE: "unix:///worker/bridge.sock" } : {}
    expect(
      await askSideQuestion({ env, executable, codexHome: directory }, "parent", "side question"),
    ).toBe("fixture answer")
    const [argv, fork] = readFileSync(calls, "utf8").split("\n")
    expect(argv).toContain("--config tools.experimental_request_user_input.enabled=false")
    expect(argv?.includes("--strict-config")).toBe(managed)
    expect(argv?.includes('default_permissions="legion_side"')).toBe(managed)
    expect(JSON.parse(fork ?? "").params.sandbox).toBe(managed ? undefined : "read-only")
  },
)

describe("the Codex thread a tool call comes from", () => {
  test("is only the _meta threadId Codex sends, never alternate turn metadata", () => {
    expect(callingThread({ threadId: "t-1", "x-codex-turn-metadata": { thread_id: "t-2" } })).toBe(
      "t-1",
    )
    expect(callingThread({ "x-codex-turn-metadata": { thread_id: "t-2" } })).toBeUndefined()
    expect(callingThread({ progressToken: 1 })).toBeUndefined()
    expect(callingThread(undefined)).toBeUndefined()
    expect(callingThread({ threadId: "" })).toBeUndefined()
  })
})

describe("collection of shared Codex records", () => {
  async function fixture(name: string) {
    const state = join(directory, name)
    const pid = process.pid
    const started = processStarted(pid) ?? "test-start"
    const file = sharedCodexRecordFile(state, pid, "collect-thread")
    const record = {
      codex_executable: null,
      codex_home: state,
      codex_started: started,
      cwd: state,
      generation: "load-a",
      session_id: "collect-thread",
      source: "startup",
      transcript_path: "/rollout.jsonl",
    }
    await writeSharedCodexRecord(file, record)
    const scan = () => readSharedCodexState(state, pid, started)
    const collect = (
      candidates: SharedCodexState,
      options: Partial<Parameters<typeof reclaimEndedSharedCodexRecords>[4]> = {},
    ) =>
      reclaimEndedSharedCodexRecords(state, pid, started, candidates, {
        owns: async () => true,
        hasRuntime: () => false,
        ...options,
      })
    return { state, pid, started, file, record, scan, collect }
  }

  test("prior-incarnation records and all their markers are collected once without claiming remote deregistration", async () => {
    const run = await fixture("collect-prior-incarnation")
    const stale = { ...run.record, codex_started: "prior-app-server", generation: "prior-load" }
    await writeCodexSessionRecord(run.file, stale)
    await markSharedCodexThreadEnded(run.file, stale.generation)
    await markSharedCodexThreadEnded(run.file, "earlier-load")
    const registration = `${run.file}.${"1".repeat(32)}.registration`
    await recordSharedCodexRegistration(run.file, stale.generation, "1".repeat(32))
    const candidates = await run.scan()
    expect(candidates.live.size).toBe(0)
    expect(candidates.endedRecords).toEqual([])
    expect(candidates.endedRegistrations).toEqual([])
    expect(candidates.staleRecords).toEqual([stale])
    let ownershipChecks = 0
    const owns = async () => {
      ownershipChecks++
      return true
    }
    await run.collect(candidates, { owns })
    expect(ownershipChecks).toBe(1)
    expect(existsSync(run.file)).toBe(false)
    const recordsDirectory = join(run.state, "codex-sessions", String(run.pid))
    expect(await readdir(recordsDirectory)).toEqual([
      registration.slice(recordsDirectory.length + 1),
    ])
    expect(readFileSync(registration, "utf8")).toBe(stale.generation)
    const followup = await run.scan()
    expect(followup.staleRecords).toEqual([])
    expect(followup.orphanMarkers).toEqual([])
    expect(followup.endedRegistrations).toEqual([])
    await run.collect(followup, { owns })
    expect(ownershipChecks).toBe(1)
  })

  test("a current-incarnation replacement survives collection from a stale prior-incarnation scan", async () => {
    const run = await fixture("collect-incarnation-replacement")
    const stale = { ...run.record, codex_started: "prior-app-server", generation: "prior-load" }
    await writeCodexSessionRecord(run.file, stale)
    await markSharedCodexThreadEnded(run.file, stale.generation)
    const candidates = await run.scan()
    expect(candidates.staleRecords).toEqual([stale])
    const entered = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    const held = withSharedCodexMutation(
      sharedCodexMutationDirectory(run.file, run.started),
      async () => {
        entered.resolve()
        await release.promise
      },
    )
    await settled("the prior-incarnation mutation holding the gate", entered.promise)
    const replacement = { ...run.record, generation: "current-load" }
    const published = writeSharedCodexRecord(run.file, replacement)
    const collected = run.collect(candidates)
    release.resolve()
    await Promise.all([held, published, collected])
    expect(await readCodexSessionRecord(run.file)).toEqual(replacement)
    expect(await sharedCodexRecordActive(run.file, replacement.generation)).toBe(true)
    expect(existsSync(sharedCodexEndedFile(run.file, stale.generation))).toBe(false)
    expect((await run.scan()).staleRecords).toEqual([])
  })

  for (const retainedBy of ["registrations", "runtimes"] as const) {
    test(`no-op collection of ended records retained by ${retainedBy} uses only each poll's scan`, async () => {
      const run = await fixture(`collect-noop-${retainedBy}`)
      const files = [run.file]
      for (let index = 0; index < 64; index++) {
        const thread = `retained-${index}`
        const file = sharedCodexRecordFile(run.state, run.pid, thread)
        await writeSharedCodexRecord(file, { ...run.record, session_id: thread })
        files.push(file)
      }
      const instance = "7".repeat(32)
      for (const file of files) {
        if (retainedBy === "registrations")
          await recordSharedCodexRegistration(file, run.record.generation, instance)
        await markSharedCodexThreadEnded(file, run.record.generation)
      }
      const recordsDirectory = join(run.state, "codex-sessions", String(run.pid))
      const baseline = readdirSync(recordsDirectory).sort()
      let listings = 0
      let ownershipChecks = 0
      const realReaddir = fsPromises.readdir
      const reads = spyOn(fsPromises, "readdir").mockImplementation((async (
        ...args: Parameters<typeof fsPromises.readdir>
      ) => {
        if (String(args[0]) === recordsDirectory) listings++
        return realReaddir(...args)
      }) as typeof fsPromises.readdir)
      try {
        for (let poll = 0; poll < 3; poll++) {
          const candidates = await run.scan()
          expect(candidates.endedRecords).toHaveLength(65)
          expect(candidates.endedRegistrations).toHaveLength(
            retainedBy === "registrations" ? 65 : 0,
          )
          await run.collect(candidates, {
            hasRuntime: () => retainedBy === "runtimes",
            owns: async () => {
              ownershipChecks++
              return true
            },
          })
        }
        expect(listings).toBe(3)
        expect(ownershipChecks).toBe(0)
        expect(readdirSync(recordsDirectory).sort()).toEqual(baseline)
      } finally {
        reads.mockRestore()
      }
      const retained = await run.scan()
      if (retainedBy === "registrations") {
        for (const file of files) await rm(`${file}.${instance}.registration`)
        await run.collect(retained)
        expect(files.every((file) => existsSync(file))).toBe(true)
      }
      await run.collect(await run.scan())
      expect(await readdir(recordsDirectory)).toEqual([])
    })
  }

  test("repeated resumes and late ends reclaim historical markers while the current load stays live and registered", async () => {
    const run = await fixture("collect-live-history")
    const instance = "9".repeat(32)
    const registration = `${run.file}.${instance}.registration`
    expect(
      await publishSharedCodexRegistration(
        run.file,
        run.record.generation,
        run.started,
        instance,
        new AbortController().signal,
      ),
    ).toBe(true)
    const recordsDirectory = join(run.state, "codex-sessions", String(run.pid))
    const baseline = (await readdir(recordsDirectory)).sort()
    const historicalMarkers: string[] = []
    let generation = run.record.generation
    for (let cycle = 0; cycle < 16; cycle++) {
      const captured = (await readCodexSessionRecord(run.file))?.generation
      if (captured === undefined) throw new Error("the current generation is missing")
      const release = Promise.withResolvers<void>()
      const lateEnd = release.promise.then(() => markSharedCodexThreadEnded(run.file, captured))
      generation = `resumed-${cycle}`
      await writeSharedCodexRecord(run.file, { ...run.record, generation })
      expect(
        await publishSharedCodexRegistration(
          run.file,
          generation,
          run.started,
          instance,
          new AbortController().signal,
        ),
      ).toBe(true)
      release.resolve()
      await lateEnd
      historicalMarkers.push(sharedCodexEndedFile(run.file, captured))
    }
    const candidates = await run.scan()
    expect(candidates.orphanMarkers).toHaveLength(16)
    expect(candidates.live.get(run.record.session_id)?.generation).toBe(generation)
    await run.collect(candidates, { owns: async () => false, hasRuntime: () => true })
    expect(historicalMarkers.every((marker) => existsSync(marker))).toBe(true)
    await run.collect(candidates, {
      hasRuntime: () => true,
      removeRecord: async () => {
        throw new Error("a live record must not be removed")
      },
    })
    expect((await readdir(recordsDirectory)).sort()).toEqual(baseline)
    expect(historicalMarkers.some((marker) => existsSync(marker))).toBe(false)
    expect((await readCodexSessionRecord(run.file))?.generation).toBe(generation)
    expect(await sharedCodexRecordActive(run.file, generation)).toBe(true)
    expect(readFileSync(registration, "utf8")).toBe(generation)
    const live = await run.scan()
    expect(live.live.get(run.record.session_id)?.generation).toBe(generation)
    expect(live.orphanMarkers).toEqual([])
  })

  test("historical cleanup preserves the current end marker and registration while its runtime stops", async () => {
    const run = await fixture("collect-stopping-history")
    const instance = "8".repeat(32)
    await writeSharedCodexRecord(run.file, { ...run.record, generation: "load-b" })
    expect(
      await publishSharedCodexRegistration(
        run.file,
        "load-b",
        run.started,
        instance,
        new AbortController().signal,
      ),
    ).toBe(true)
    await markSharedCodexThreadEnded(run.file, run.record.generation)
    await markSharedCodexThreadEnded(run.file, "load-b")
    await run.collect(await run.scan(), { hasRuntime: () => true })
    expect(existsSync(sharedCodexEndedFile(run.file, run.record.generation))).toBe(false)
    expect(existsSync(sharedCodexEndedFile(run.file, "load-b"))).toBe(true)
    expect((await readCodexSessionRecord(run.file))?.generation).toBe("load-b")
    expect(readFileSync(`${run.file}.${instance}.registration`, "utf8")).toBe("load-b")
  })

  test("a resume published before GC acquires the gate survives a stale candidate", async () => {
    const run = await fixture("collect-resume-first")
    await markSharedCodexThreadEnded(run.file, run.record.generation)
    const candidates = await run.scan()
    const entered = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    const held = withSharedCodexMutation(
      sharedCodexMutationDirectory(run.file, run.started),
      async () => {
        entered.resolve()
        await release.promise
      },
    )
    await settled("the resume-first mutation holding the gate", entered.promise)
    const resumed = writeSharedCodexRecord(run.file, { ...run.record, generation: "load-b" })
    const collected = run.collect(candidates)
    release.resolve()
    await Promise.all([held, resumed, collected])
    expect((await run.scan()).live.get(run.record.session_id)?.generation).toBe("load-b")
    expect(await sharedCodexRecordActive(run.file, "load-b")).toBe(true)
  })

  test("a resume waits for the record unlink and publishes after GC releases the gate", async () => {
    const run = await fixture("collect-resume-last")
    await markSharedCodexThreadEnded(run.file, run.record.generation)
    const entered = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    const collected = run.collect(await run.scan(), {
      removeRecord: async (file) => {
        entered.resolve()
        await release.promise
        await rm(file)
      },
    })
    await settled("collection entering removeRecord", entered.promise)
    const resumed = writeSharedCodexRecord(run.file, { ...run.record, generation: "load-b" })
    release.resolve()
    await Promise.all([collected, resumed])
    expect((await readCodexSessionRecord(run.file))?.generation).toBe("load-b")
    expect(await sharedCodexRecordActive(run.file, "load-b")).toBe(true)
  })

  test("an old end captured before resume cannot overwrite the newer end or be erased by publication", async () => {
    const run = await fixture("collect-delayed-end")
    const captured = (await readCodexSessionRecord(run.file))?.generation
    expect(captured).toBe("load-a")
    const release = Promise.withResolvers<void>()
    const delayedEnd = release.promise.then(() =>
      markSharedCodexThreadEnded(run.file, captured ?? ""),
    )
    await writeSharedCodexRecord(run.file, { ...run.record, generation: "load-b" })
    await markSharedCodexThreadEnded(run.file, "load-b")
    release.resolve()
    await delayedEnd
    await writeSharedCodexRecord(run.file, { ...run.record, generation: "load-b" })
    const state = await run.scan()
    expect(state.live.size).toBe(0)
    expect(state.endedRecords.map(({ generation }) => generation)).toEqual(["load-b"])
    expect(existsSync(sharedCodexEndedFile(run.file, "load-a"))).toBe(true)
    expect(existsSync(sharedCodexEndedFile(run.file, "load-b"))).toBe(true)
  })

  test("registration that passed its live check before end fences GC's fresh directory listing", async () => {
    const run = await fixture("collect-registration-first")
    const entered = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    const instance = "d".repeat(32)
    const registration = publishSharedCodexRegistration(
      run.file,
      run.record.generation,
      run.started,
      instance,
      new AbortController().signal,
      async () => {
        entered.resolve()
        await release.promise
      },
    )
    await settled("the registrar entering its gate-held callback", entered.promise)
    await markSharedCodexThreadEnded(run.file, run.record.generation)
    const candidates = await run.scan()
    expect(candidates.endedRegistrations).toEqual([])
    const collected = run.collect(candidates)
    release.resolve()
    expect(await registration).toBe(true)
    await collected
    expect(existsSync(run.file)).toBe(true)
    expect(existsSync(`${run.file}.${instance}.registration`)).toBe(true)
    await rm(`${run.file}.${instance}.registration`)
    await run.collect(candidates)
    expect(existsSync(run.file)).toBe(false)
  })

  test("collection that wins refuses a delayed registrar without metadata or a new POST", async () => {
    const run = await fixture("collect-registration-last")
    await markSharedCodexThreadEnded(run.file, run.record.generation)
    const entered = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    const collected = run.collect(await run.scan(), {
      removeRecord: async (file) => {
        entered.resolve()
        await release.promise
        await rm(file)
      },
    })
    await settled("the winning collection entering removeRecord", entered.promise)
    let posts = 0
    const registrar = (async () => {
      if (
        await publishSharedCodexRegistration(
          run.file,
          run.record.generation,
          run.started,
          "e".repeat(32),
          new AbortController().signal,
        )
      )
        posts++
    })()
    release.resolve()
    await Promise.all([collected, registrar])
    expect(posts).toBe(0)
    expect(await readdir(join(run.state, "codex-sessions", String(run.pid)))).toEqual([])
  })

  test("a stopping runtime, lost authority or changed incarnation prevents collection", async () => {
    const run = await fixture("collect-authority")
    await markSharedCodexThreadEnded(run.file, run.record.generation)
    const candidates = await run.scan()
    const stopped = Promise.withResolvers<void>()
    let present = true
    const done = stopped.promise.then(() => {
      present = false
    })
    await run.collect(candidates, { hasRuntime: () => present })
    expect(existsSync(run.file)).toBe(true)
    stopped.resolve()
    await done
    await run.collect(candidates, { owns: async () => false })
    expect(existsSync(run.file)).toBe(true)
    await writeSharedCodexRecord(run.file, { ...run.record, codex_started: "new-incarnation" })
    await run.collect(candidates)
    expect((await readCodexSessionRecord(run.file))?.codex_started).toBe("new-incarnation")
  })

  test("a crash after record deletion leaves an orphan that a successor removes without revival", async () => {
    const run = await fixture("collect-crash")
    await markSharedCodexThreadEnded(run.file, run.record.generation)
    await expect(
      run.collect(await run.scan(), {
        removeRecord: async (file) => {
          await rm(file)
          throw new Error("killed after unlink")
        },
      }),
    ).rejects.toThrow("killed after unlink")
    expect(existsSync(sharedCodexEndedFile(run.file, run.record.generation))).toBe(true)
    const successor = await run.scan()
    expect(successor.live.size).toBe(0)
    expect(successor.orphanMarkers).toHaveLength(1)
    await run.collect(successor)
    expect(await readdir(join(run.state, "codex-sessions", String(run.pid)))).toEqual([])
    await markSharedCodexThreadEnded(run.file, run.record.generation)
    await run.collect(await run.scan())
    expect(await readdir(join(run.state, "codex-sessions", String(run.pid)))).toEqual([])
  })

  test("a crash after stale record deletion recovers orphan markers without deleting registration evidence", async () => {
    const run = await fixture("collect-stale-crash")
    const stale = { ...run.record, codex_started: "prior-app-server", generation: "prior-load" }
    await writeCodexSessionRecord(run.file, stale)
    const generations = [stale.generation, "earlier-load"]
    for (const generation of generations) await markSharedCodexThreadEnded(run.file, generation)
    const instance = "2".repeat(32)
    const registration = `${run.file}.${instance}.registration`
    await recordSharedCodexRegistration(run.file, stale.generation, instance)
    let ownershipChecks = 0
    const owns = async () => {
      ownershipChecks++
      return true
    }
    await expect(
      run.collect(await run.scan(), {
        owns,
        removeRecord: async (file) => {
          await rm(file)
          throw new Error("killed after unlink")
        },
      }),
    ).rejects.toThrow("killed after unlink")
    expect(ownershipChecks).toBe(1)
    expect(existsSync(run.file)).toBe(false)
    for (const generation of generations)
      expect(existsSync(sharedCodexEndedFile(run.file, generation))).toBe(true)
    expect(readFileSync(registration, "utf8")).toBe(stale.generation)
    const successor = await run.scan()
    expect(successor.live.size).toBe(0)
    expect(successor.staleRecords).toEqual([])
    expect(successor.orphanMarkers).toHaveLength(generations.length)
    await run.collect(successor, { owns })
    expect(ownershipChecks).toBe(2)
    const recordsDirectory = join(run.state, "codex-sessions", String(run.pid))
    expect(await readdir(recordsDirectory)).toEqual([
      registration.slice(recordsDirectory.length + 1),
    ])
    expect(readFileSync(registration, "utf8")).toBe(stale.generation)
    const followup = await run.scan()
    expect(followup.orphanMarkers).toEqual([])
    await run.collect(followup, { owns })
    expect(ownershipChecks).toBe(2)
    await markSharedCodexThreadEnded(run.file, stale.generation)
    const late = await run.scan()
    expect(late.orphanMarkers).toEqual([{ thread: stale.session_id, generation: stale.generation }])
    await run.collect(late, { owns })
    expect(ownershipChecks).toBe(3)
    expect(await readdir(recordsDirectory)).toEqual([
      registration.slice(recordsDirectory.length + 1),
    ])
    expect(readFileSync(registration, "utf8")).toBe(stale.generation)
    await run.collect(await run.scan(), { owns })
    expect(ownershipChecks).toBe(3)
  })

  test("an end never recreates a missing state directory and safely encodes its generation", async () => {
    const run = await fixture("collect-no-resurrection")
    const generation = "../load/with % separators"
    await markSharedCodexThreadEnded(run.file, generation)
    expect(existsSync(sharedCodexEndedFile(run.file, generation))).toBe(true)
    await rm(join(run.state, "codex-sessions"), { recursive: true })
    await markSharedCodexThreadEnded(run.file, generation)
    expect(existsSync(join(run.state, "codex-sessions"))).toBe(false)
  })

  test("a held first record bounds a large scan to one outstanding read and I/O errors fail it", async () => {
    const run = await fixture("collect-bounded-scan")
    for (let index = 0; index < 64; index++) {
      const thread = `bounded-${index}`
      await writeSharedCodexRecord(sharedCodexRecordFile(run.state, run.pid, thread), {
        ...run.record,
        session_id: thread,
      })
    }
    const entered = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    let reads = 0
    let active = 0
    let maximum = 0
    const scan = readSharedCodexState(run.state, run.pid, run.started, async (file) => {
      reads++
      active++
      maximum = Math.max(maximum, active)
      if (reads === 1) {
        entered.resolve()
        await release.promise
      }
      try {
        return await readCodexSessionRecord(file)
      } finally {
        active--
      }
    })
    await settled("the large scan's held first record read", entered.promise)
    expect(reads).toBe(1)
    release.resolve()
    expect((await scan).live.size).toBe(65)
    expect(maximum).toBe(1)
    await expect(
      readSharedCodexState(run.state, run.pid, run.started, async () => {
        throw Object.assign(new Error("record I/O failed"), { code: "EIO" })
      }),
    ).rejects.toThrow("record I/O failed")
  })
})

describe("shared Codex marker scan I/O", () => {
  test("a held marker bounds later record and marker reads, and marker I/O errors fail the scan", async () => {
    const state = join(directory, "bounded-markers")
    const pid = process.pid
    const started = processStarted(pid) ?? "test-start"
    for (let index = 0; index < 16; index++) {
      const thread = `marker-${index}`
      await writeSharedCodexRecord(sharedCodexRecordFile(state, pid, thread), {
        codex_executable: null,
        codex_home: state,
        codex_started: started,
        cwd: state,
        generation: "marker-load",
        session_id: thread,
        source: "startup",
        transcript_path: "/rollout.jsonl",
      })
    }
    const entered = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    let reads = 0
    let markers = 0
    let active = 0
    let maximum = 0
    const readEnded = async (file: string, generation: string) => {
      markers++
      active++
      maximum = Math.max(maximum, active)
      if (markers === 1) {
        entered.resolve()
        await release.promise
      }
      try {
        return await sharedCodexThreadEnded(file, generation)
      } finally {
        active--
      }
    }
    const scanning = readSharedCodexState(
      state,
      pid,
      started,
      async (file) => {
        reads++
        return readCodexSessionRecord(file)
      },
      readEnded,
    )
    try {
      await settled("the marker scan's held first ended-marker read", entered.promise)
      expect(reads).toBe(1)
      expect(markers).toBe(1)
      release.resolve()
      expect((await scanning).live.size).toBe(16)
      expect(maximum).toBe(1)
      await expect(
        readSharedCodexState(state, pid, started, readCodexSessionRecord, async () => {
          throw Object.assign(new Error("marker I/O failed"), { code: "EIO" })
        }),
      ).rejects.toThrow("marker I/O failed")
    } finally {
      release.resolve()
      await settled("the marker scan to end", scanning).catch(() => undefined)
    }
  })
})
