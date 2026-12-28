import { expect, test } from "bun:test"
import { once } from "node:events"
import { mkdir, writeFile } from "node:fs/promises"
import { createServer, type Socket } from "node:net"
import { join } from "node:path"
import { createInterface } from "node:readline"
import { AGENT_STREAM_LIMITS, type AgentStreamFrame, type AgentStreamToolApproval } from "@legion/contracts"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { historyRequest, replayRequest, running, SESSION, watchRequest } from "./agent-stream-harness"
import { waitFor } from "./channel-session-harness"

const prefix = "claude-approvals"
const scratch = temporaryDirectories(prefix, {
  root: socketRoot("Claude's approval watch", (root) =>
    socketPathRefusal(join(root, `${prefix}-XXXXXX`, "inbox.sock")),
  ),
})
const pending = {
  id: "native-request",
  turnId: "bridge-turn",
  toolCallId: "tool-call",
  toolName: "Bash",
  input: { command: "echo native" },
  acceptsReason: true,
  state: "pending",
} as const
const actor = { kind: "person", name: "person@local" } as const
const denied = { ...pending, state: "denied", decider: actor, reason: "no writes" } as const
const call = { type: "tool_use", id: pending.toolCallId, name: pending.toolName, input: pending.input }

function approvals(frames: readonly AgentStreamFrame[]): readonly AgentStreamToolApproval[] {
  return frames.flatMap((frame) => {
    if (frame.kind === "tool-result") return frame.result.approvals ?? []
    if (frame.kind !== "message") return []
    return frame.message.parts.flatMap((part) => (part.type === "tool-call" ? part.approvals ?? [] : []))
  })
}

test("only a compatible viewer arms the bridge; an authenticated write is not a verdict", async () => {
  const bridgeApprovalSocket = join(scratch(), "inbox.sock")
  const commands: Record<string, unknown>[] = []
  let peer: Socket | undefined
  const server = createServer((socket) => {
    peer = socket
    const lines = createInterface({ input: socket })
    lines.on("line", (line) => {
      const command = JSON.parse(line) as Record<string, unknown>
      commands.push(command)
      if (command["kind"] === "approvals") {
        socket.write(`${JSON.stringify({ id: command["id"], ok: true })}\n`)
      } else if (command["kind"] === "decision") {
        socket.write(`${JSON.stringify({ id: command["id"], ok: true, outcome: "submitted" })}\n`)
      }
    })
  })
  server.listen(bridgeApprovalSocket)
  await once(server, "listening")
  const options = { isPane: true, bridgeApprovalSocket }
  const live = running(undefined, SESSION, options)
  const respond = (body: object): void => {
    if (peer === undefined) throw new Error("No native bridge connection")
    peer.write(`${JSON.stringify({ id: commands[0]?.["id"], approval: body })}\n`)
  }
  try {
    await live.control(SESSION, watchRequest)
    await waitFor(async () => commands.length > 0, "the approval watch handshake")
    expect(commands[0]).toMatchObject({ kind: "approvals", session: SESSION })
    expect(commands.some((command) => Number(command["until"]) > 0)).toBe(false)
    await live.control(SESSION, { ...watchRequest, approvals: true })
    await waitFor(async () => commands.some((c) => Number(c["until"]) > Date.now()), "viewer lease")
    live.mod.push({
      kind: "step",
      done: true,
      index: 0,
      model: "claude-sonnet-5",
      turnId: "model-step",
      parts: [{ type: "tool-call", id: call.id, name: call.name, args: JSON.stringify(call.input) }],
    })
    respond(pending)
    await waitFor(async () => approvals(live.frames(SESSION)).length > 0, "pending tool part")
    expect(approvals(live.frames(SESSION)).at(-1)).toEqual(pending)
    const decision = {
      actor, decision: "deny", reason: denied.reason, requestId: pending.id, turnId: pending.turnId,
    }
    const wire = { ...decision, sessionId: SESSION, type: "tool-approval", v: 1 }
    await live.control(SESSION, { ...wire, sessionId: "unrelated" }, "_INBOX.wrong-session")
    await live.control(SESSION, { ...wire, turnId: "previous" }, "_INBOX.old-turn")
    await live.control(SESSION, { ...wire, input: { command: "changed" } }, "_INBOX.answer")
    await waitFor(async () => live.answered("_INBOX.answer") !== undefined, "bridge receipt")
    expect<unknown>(live.answered("_INBOX.answer")).toEqual({ v: 1, outcome: "submitted" })
    expect(commands.filter((c) => c["kind"] === "decision")).toEqual([
      { ...decision, kind: "decision", id: expect.any(String) },
    ])
    expect(approvals(live.frames(SESSION)).at(-1)).toEqual(pending)
    respond(denied)
    await waitFor(async () => approvals(live.frames(SESSION)).at(-1)?.state === "denied", "native denial")
    expect(approvals(live.frames(SESSION)).at(-1)).toEqual(denied)
    await live.control(SESSION, wire, "_INBOX.repeat")
    expect<unknown>(live.answered("_INBOX.repeat")).toEqual({ v: 1, outcome: "refused" })
    await live.nats.close()
    await waitFor(async () => commands.at(-1)?.["until"] === 0, "lease revocation")
  } finally {
    live.runner.stop()
    live.mod.close()
    peer?.destroy()
    server.close()
  }
})

test("a restarted bridge restores the native outcome on an earlier turn, never old controls", async () => {
  const configDir = scratch()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  const rows = Array.from({ length: AGENT_STREAM_LIMITS.historyMessages + 8 }, (_, i) => {
    const common = {
      uuid: `row-${i}`,
      parentUuid: i === 0 ? null : `row-${i - 1}`,
      isSidechain: false,
      sessionId: SESSION,
      timestamp: new Date(1_000 + i).toISOString(),
    }
    if (i === 1) return {
      ...common, type: "assistant", requestId: "request", apiBlockIndex: 0,
      message: { role: "assistant", id: "msg_1", model: "claude-sonnet-5", content: [call] },
    }
    return {
      ...common, type: "user",
      message: { role: "user", content: [{ type: "text", text: `user-${i}` }] },
    }
  })
  const stale = { ...pending, id: "unresolved" }
  await writeFile(join(project, `${SESSION}.jsonl`), rows.map((row) => JSON.stringify(row)).join("\n") + "\n")
  await writeFile(
    join(configDir, "projects", `.${SESSION}.envoy-approvals.jsonl`),
    [pending, denied, stale].map((row) => JSON.stringify(row)).join("\n") + "\n",
  )
  const live = running(undefined, SESSION, { isPane: true, transcript: { configDir, sessionId: SESSION } })
  try {
    await live.control(SESSION, watchRequest)
    await live.control(SESSION, replayRequest, "_INBOX.tail")
    await waitFor(async () => live.answered("_INBOX.tail") !== undefined, "restored tail")
    const tail = live.answered("_INBOX.tail")
    if (typeof tail?.earlier !== "string") throw new Error("No earlier page")
    expect(approvals(tail.frames)).toEqual([])
    await live.control(SESSION, historyRequest(tail.earlier), "_INBOX.page")
    await waitFor(async () => live.answered("_INBOX.page") !== undefined, "older native call")
    expect(approvals(live.answered("_INBOX.page")?.frames ?? [])).toEqual([
      denied, { ...stale, state: "unknown" },
    ])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})
