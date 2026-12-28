import { expect, test } from "bun:test"
import { appendFileSync, mkdtempSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import {
  type AgentStreamApprovalAck,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamReplay,
  type AgentStreamToolApproval,
  agentStreamControlSubject,
  agentStreamFramesSubject,
} from "@legion/contracts"
import { until } from "@legion/test-fixtures/wait"
import { startCodexAgentStream } from "../src/codex/codex-agent-stream"
import { followRollout } from "../src/codex/codex-history"
import { historyRequest, replayRequest, watchRequest } from "./agent-stream-harness"
import { FakeNats } from "./channel-session-harness"
import { AFTER_KINDS, callPartIn, padding, rollout, rows } from "./codex-history-harness"

const session = "01a28a83-b04b-7210-9c04-b4432377099b"
const actor = { kind: "person", name: "person@live-requests.local" } as const
const pending = {
  id: "command-request",
  state: "pending",
  turnId: "turn-a",
  toolCallId: "call-a",
  toolName: "exec_command",
  input: { command: "printf first", cwd: "/work" },
} as const satisfies AgentStreamToolApproval
const choice = {
  v: 1,
  type: "tool-approval",
  sessionId: session,
  actor,
  decision: "approve",
  requestId: pending.id,
  turnId: pending.turnId,
}

function record(directory: string, approval: AgentStreamToolApproval, stdinDenial?: object) {
  appendFileSync(
    join(directory, `${session}.approvals.jsonl`),
    `${JSON.stringify({ sessionId: session, approval, stdinDenial })}\n`,
  )
}

function open(directory: string, path: string, requireActive: () => Promise<void> = () => Promise.resolve()) {
  const nats = new FakeNats()
  const host = new AbortController()
  const warnings: string[] = []
  const warn = (text: string): void => void warnings.push(text)
  const stream = startCodexAgentStream({
    approvalRelay: {
      directory,
      signal: host.signal,
      requireActive,
      transcript: () => path,
    },
    connection: nats,
    sessionId: session,
    warn,
  })
  let request = 0
  const ask = async <T>(body: object): Promise<T> => {
    const reply = `_INBOX.approval-${++request}`
    nats.emit(agentStreamControlSubject(session), JSON.stringify(body), reply)
    return JSON.parse(await until(`reply on ${reply}`, () => nats.repliesOn(reply)[0]))
  }
  const decide = (body: object) => ask<{ v: 1; outcome: AgentStreamApprovalAck }>(body)
  const frames = (): AgentStreamFrame[] =>
    nats.published
      .filter((entry) => entry.subject === agentStreamFramesSubject(session))
      .map((entry) => JSON.parse(new TextDecoder().decode(entry.data)))
  const follower = followRollout({ path, pollMs: 10, sessionId: session, stateDirectory: directory, stream, warn })
  nats.emit(agentStreamControlSubject(session), JSON.stringify({ ...watchRequest, approvals: true }))
  return {
    stream,
    ask,
    decide,
    frames,
    follower,
    approvals() {
      const visible = rows(frames())
      const result = visible.findLast(
        (row) => row.kind === "tool-result" && row.result.toolCallId === pending.toolCallId,
      )
      return result?.kind === "tool-result"
        ? result.result.approvals
        : callPartIn(visible, pending.toolCallId)?.approvals
    },
    async stop() {
      host.abort()
      follower.stop()
      stream.stop()
      await nats.close()
      expect(warnings).toEqual([])
    },
  }
}

function entry(payload: object, type = "response_item") {
  return JSON.stringify({ timestamp: new Date(AFTER_KINDS).toISOString(), type, payload })
}

const started = entry({ type: "task_started", turn_id: pending.turnId }, "event_msg")
const called = entry({
  type: "function_call",
  id: "fc-native-id",
  name: "exec_command",
  arguments: '{"cmd":"printf first"}',
  call_id: pending.toolCallId,
})

test("a blocked native question keeps its arguments without offering another form", async () => {
  const directory = mkdtempSync(join(tmpdir(), "codex-question-"))
  const path = join(directory, "rollout.jsonl")
  const question = "Which output format?"
  const call = entry({
    type: "function_call",
    name: "request_user_input",
    call_id: "question",
    id: "fc-question",
    arguments: JSON.stringify({ questions: [{ id: "format", header: "Report", question }] }),
  })
  writeFileSync(path, rollout([started, call]))
  const live = open(directory, path)
  try {
    await live.follower.read()
    const replay = await live.ask<AgentStreamReplay>(replayRequest)
    for (const frames of [live.frames(), replay.frames]) {
      const part = callPartIn(rows(frames), "question")
      expect(part?.argsText).toContain(question)
      expect(part?.kind).toBe("other")
      expect(part?.view).toBeUndefined()
      expect(part?.title).toBe("request_user_input")
    }
  } finally {
    await live.stop()
    rmSync(directory, { recursive: true, force: true })
  }
})

test("an interrupted turn can leave a command running", async () => {
  const directory = mkdtempSync(join(tmpdir(), "codex-stop-"))
  const path = join(directory, "rollout.jsonl")
  writeFileSync(path, rollout([started, called]))
  const relay = Bun.serve({
    unix: join(directory, "relay.sock"),
    fetch: () => new Response(null, { status: 503, headers: { "X-Codex-Turn": "interrupted" } }),
  })
  const live = open(directory, path)
  try {
    await live.follower.read()
    const result = await live.ask<{ outcome: string; reason: string }>({ v: 1, type: "interrupt", turnId: pending.turnId })
    expect(result.outcome).toBe("cannot_stop")
    expect(result.reason).toMatch(/interrupt.*command.*running/i)
  } finally {
    relay.stop(true)
    await live.stop()
    rmSync(directory, { recursive: true, force: true })
  }
})

test("a relay refusal while the same Codex turn runs leaves Stop unconfirmed", async () => {
  const directory = mkdtempSync(join(tmpdir(), "codex-stop-"))
  const path = join(directory, "rollout.jsonl")
  writeFileSync(path, rollout([started, called]))
  let attempts = 0
  const relay = Bun.serve({
    unix: join(directory, "relay.sock"),
    fetch() {
      attempts++
      return new Response(null, { status: 409 })
    },
  })
  const live = open(directory, path)
  try {
    await live.follower.read()
    const stop = { v: 1, type: "interrupt", turnId: pending.turnId }
    expect(await live.ask({ ...stop, turnId: "earlier" })).toMatchObject({ outcome: "nothing_to_stop" })
    expect(attempts).toBe(0)
    expect(await live.ask(stop)).toMatchObject({ outcome: "cannot_stop" })
    expect(attempts).toBe(1)
    record(directory, pending)
    await until("the request after Stop", () => live.approvals()?.[0])
    expect(await live.decide(choice)).toMatchObject({ outcome: "refused" })
    expect(attempts).toBe(2)
  } finally {
    relay.stop(true)
    await live.stop()
    rmSync(directory, { recursive: true, force: true })
  }
})

test("a pending item draws before its rollout, a late call replaces it and only the live request can submit", async () => {
  const directory = mkdtempSync(join(tmpdir(), "codex-approval-"))
  const path = join(directory, "rollout.jsonl")
  writeFileSync(path, rollout([started]))
  const sent: unknown[] = []
  const relay = Bun.serve({
    unix: join(directory, "relay.sock"),
    async fetch(req) {
      const { thread, pid, nonce, decision } = await req.json() as {
        thread: string; pid: number; nonce: string; decision?: unknown
      }
      expect(decision).toBeUndefined()
      expect(pid).toBe(process.pid)
      const unix = join(directory, `r-${nonce}`)
      const instruction = await fetch("http://localhost/decision", { unix })
      sent.push([new URL(req.url).pathname, { thread, decision: await instruction.json() }])
      expect((await fetch("http://localhost/decision", { unix })).status).toBe(409)
      return new Response(null, { status: 204 })
    },
  })
  const live = open(directory, path)
  try {
    await live.follower.read()
    record(directory, pending)
    await until("the pending nested item", () => live.approvals()?.[0])
    expect(live.approvals()).toEqual([pending])
    appendFileSync(path, rollout([called]))
    await live.follower.read()
    const replay = await live.ask<AgentStreamReplay>(replayRequest)
    const messages = rows(replay.frames).filter((row) => row.kind === "message")
    expect(messages).toHaveLength(1)
    expect(callPartIn(messages, pending.toolCallId)?.approvals).toEqual([pending])
    for (const extra of [{ turnId: "wrong" }, { requestId: "wrong" }, { decision: "deny", reason: "no" }]) {
      expect(await live.decide({ ...choice, ...extra })).toEqual({ v: 1, outcome: "refused" })
    }
    expect(sent).toEqual([])
    expect(await live.decide(choice)).toEqual({ v: 1, outcome: "submitted" })
    expect(sent).toEqual([["/approval", { thread: session, decision: choice }]])
    expect(live.approvals()).toEqual([pending])
    record(directory, { ...pending, state: "approved", decider: actor })
    await until("native execution", () => live.approvals()?.find((row) => row.state === "approved"))
    expect(await live.decide(choice)).toEqual({ v: 1, outcome: "refused" })
    expect(sent).toHaveLength(1)
  } finally {
    relay.stop(true)
    await live.stop()
    rmSync(directory, { recursive: true, force: true })
  }
})

test("replacing the rollout during owner validation invalidates the original decision", async () => {
  const directory = mkdtempSync(join(tmpdir(), "codex-approval-"))
  const path = join(directory, "rollout.jsonl")
  writeFileSync(path, rollout([started, called]))
  const checking = Promise.withResolvers<void>()
  const resume = Promise.withResolvers<void>()
  const live = open(directory, path, () => {
    checking.resolve()
    return resume.promise
  })
  try {
    await live.follower.read()
    record(directory, pending)
    await until("approval on a", () => live.approvals()?.[0])
    const response = live.decide(choice)
    await checking.promise
    live.follower.stop()
    const replacement = followRollout({
      path,
      sessionId: session,
      stateDirectory: directory,
      stream: live.stream,
      warn: (text) => { throw new Error(text) },
    })
    try {
      resume.resolve()
      expect(await response).toEqual({ v: 1, outcome: "unavailable" })
    } finally {
      replacement.stop()
    }
  } finally {
    resume.resolve()
    await live.stop()
    rmSync(directory, { recursive: true, force: true })
  }
})

test("stdin denial requires the matching native output; both decisions replay on a new host's earlier page", async () => {
  const directory = mkdtempSync(join(tmpdir(), "codex-approval-"))
  const path = join(directory, "rollout.jsonl")
  const running = entry({
    type: "function_call_output",
    call_id: pending.toolCallId,
    output: "Process running with session ID 1000\n",
  })
  const write = entry({
    type: "function_call",
    id: "fc-write",
    name: "write_stdin",
    arguments: '{"session_id":1000,"chars":"input"}',
    call_id: "write-b",
  })
  writeFileSync(path, rollout([started, called, running, write]))
  const live = open(directory, path)
  const command = { ...pending, state: "approved" } as const
  const input = {
    ...pending,
    id: "second-request",
    toolName: "write_stdin",
    input: { approvalId: "write-b", command: "write_stdin --session-id 1000 input" },
  } as const
  const denial = { ...input, state: "denied", decider: { kind: "terminal" } } as const
  const reject = (id: string) => entry({
    type: "function_call_output", call_id: id, output: "write_stdin rejected: rejected by user",
  })
  try {
    await live.follower.read()
    record(directory, command)
    record(directory, input)
    record(directory, { ...input, state: "unknown" }, { callId: "write-b", decider: denial.decider })
    await until("unconfirmed interaction", () => live.approvals()?.find((row) => row.state === "unknown"))
    appendFileSync(path, rollout([reject("unrelated")]))
    await live.follower.read()
    expect(live.approvals()?.at(-1)?.state).toBe("unknown")
    appendFileSync(path, rollout([reject("write-b")]))
    await live.follower.read()
    expect(live.approvals()).toEqual([command, denial])
    const reload = await live.ask<AgentStreamReplay>(replayRequest)
    expect(callPartIn(rows(reload.frames), pending.toolCallId)?.approvals).toEqual([command, denial])
    await live.stop()
    appendFileSync(path, rollout(padding(450)))
    const next = mkdtempSync(join(directory, "next-"))
    const reopened = open(next, path)
    try {
      await reopened.follower.read()
      const initial = await reopened.ask<AgentStreamReplay>(replayRequest)
      expect(callPartIn(rows(initial.frames), pending.toolCallId)).toBeUndefined()
      const earlier: AgentStreamFrame[] = []
      for (let cursor = initial.earlier; typeof cursor === "string"; ) {
        const page = await reopened.ask<AgentStreamHistoryPage>(historyRequest(cursor))
        earlier.push(...page.frames)
        cursor = page.earlier
      }
      expect(callPartIn(rows(earlier), pending.toolCallId)?.approvals).toEqual([command, denial])
    } finally {
      await reopened.stop()
    }
  } finally {
    live.follower.stop()
    live.stream.stop()
    rmSync(directory, { recursive: true, force: true })
  }
})

test("resuming the same transcript on another launch cannot reopen a pending native question", async () => {
  const directory = mkdtempSync(join(tmpdir(), "codex-approval-"))
  const path = join(directory, "rollout.jsonl")
  writeFileSync(path, rollout([started, called]))
  record(directory, pending)
  try {
    const first = open(directory, path)
    try {
      await first.follower.read()
      const replay = await first.ask<AgentStreamReplay>(replayRequest)
      expect(callPartIn(rows(replay.frames), pending.toolCallId)?.approvals).toEqual([pending])
    } finally {
      await first.stop()
    }
    const next = open(mkdtempSync(join(directory, "next-")), path)
    try {
      await next.follower.read()
      const replay = await next.ask<AgentStreamReplay>(replayRequest)
      expect(callPartIn(rows(replay.frames), pending.toolCallId)?.approvals).toEqual([
        { ...pending, state: "unknown" },
      ])
      expect(await next.decide(choice)).toEqual({ v: 1, outcome: "refused" })
    } finally {
      await next.stop()
    }
  } finally {
    rmSync(directory, { recursive: true, force: true })
  }
})
