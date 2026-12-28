import { randomUUID } from "node:crypto"
import { constants } from "node:fs"
import { open } from "node:fs/promises"
import { createConnection, type Socket } from "node:net"
import { join } from "node:path"
import { createInterface } from "node:readline"
import {
  AGENT_STREAM_INTERRUPT_ANSWER_MS,
  AGENT_STREAM_WATCH_TTL_MS,
  type AgentStreamApprovalAck,
  type AgentStreamApprovalDecision,
  type AgentStreamToolApproval,
  readAgentStreamApprovals,
} from "@legion/contracts"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import { isNativeClaudeSessionId } from "./claude-session"

export interface ClaudeToolApprovals {
  decide(decision: AgentStreamApprovalDecision): Promise<AgentStreamApprovalAck>
  watch(report: (approval: AgentStreamToolApproval) => void): () => void
}

export interface BridgeApprovals extends ClaudeToolApprovals {
  surface(ready: boolean): void
}

export function bridgeApprovals(
  socketPath: string,
  session: string,
  warn: (text: string) => void,
): BridgeApprovals {
  let socket: Socket | undefined
  let report: ((approval: AgentStreamToolApproval) => void) | undefined
  let until = 0
  let accepted = false
  const pending = new Map<string, AgentStreamToolApproval>()
  const waiting = new Map<string, (ack: AgentStreamApprovalAck) => void>()

  function lost(): void {
    const previous = socket
    socket = undefined
    accepted = false
    until = 0
    previous?.destroy()
    for (const settle of waiting.values()) settle("unavailable")
    for (const item of pending.values()) {
      if (item.state === "pending") report?.({ ...item, state: "unknown" })
    }
    pending.clear()
  }

  function lease(): void {
    if (accepted) socket?.write(`${JSON.stringify({ kind: "surface", until })}\n`)
  }

  function connect(): void {
    const id = randomUUID()
    const opened = createConnection(socketPath)
    socket = opened
    const fail = (error: unknown): void => {
      if (socket !== opened) return
      warn(`the Claude bridge approval watch failed — ${messageFor(error)}`)
      lost()
    }
    opened.on("error", fail)
    opened.once("close", () => {
      if (socket === opened) lost()
    })
    const lines = createInterface({ input: opened })
    lines.on("error", fail)
    lines.on("line", (line) => {
      if (socket !== opened) return
      try {
        const frame = JSON.parse(line) as Record<string, unknown>
        if (!accepted) {
          if (frame["id"] !== id || frame["ok"] !== true) throw new Error("watch refused")
          accepted = true
          if (until > Date.now()) lease()
          return
        }
        const reply = frame["id"]
        if (reply !== id) {
          const outcome = frame["outcome"]
          if (typeof reply === "string" && (outcome === "submitted" || outcome === "refused")) {
            waiting.get(reply)?.(outcome)
          }
          return
        }
        const approval = readAgentStreamApprovals([frame["approval"]])?.[0]
        if (approval === undefined) throw new Error("invalid approval report")
        if (approval.state === "pending") pending.set(approval.id, approval)
        else pending.delete(approval.id)
        report?.(approval)
      } catch (error) {
        fail(error)
      }
    })
    opened.write(`${JSON.stringify({ id, kind: "approvals", session })}\n`)
  }

  return {
    watch(receive) {
      report = receive
      connect()
      return () => {
        report = undefined
        lost()
      }
    },
    surface(ready) {
      until = ready ? Date.now() + AGENT_STREAM_WATCH_TTL_MS : 0
      if (ready && socket === undefined && report !== undefined) connect()
      lease()
    },
    async decide(decision) {
      if (!accepted || socket === undefined || Date.now() >= until) return "unavailable"
      const request = pending.get(decision.requestId)
      if (request === undefined || request.turnId !== decision.turnId) return "refused"
      const id = randomUUID()
      const { promise, resolve } = Promise.withResolvers<AgentStreamApprovalAck>()
      const timer = setTimeout(() => resolve("unavailable"), AGENT_STREAM_INTERRUPT_ANSWER_MS)
      waiting.set(id, resolve)
      try {
        socket.write(`${JSON.stringify({ id, kind: "decision", ...decision })}\n`)
        return await promise
      } finally {
        waiting.delete(id)
        clearTimeout(timer)
      }
    },
  }
}

// The bridge journals at the stream-JSON owner, so losing the MCP process does
// not lose a later native verdict. A persisted prompt alone is never authority.
export function claudeApprovalJournal(
  configDir: string,
  session: string,
  report: (approval: AgentStreamToolApproval) => void,
  warn: (text: string) => void,
) {
  const path = join(configDir, "projects", `.${session}.envoy-approvals.jsonl`)
  const receivedDuringRestore = new Set<string>()
  let restoring = true
  let writes = Promise.resolve()
  const restore = async (): Promise<void> => {
    if (!isNativeClaudeSessionId(session)) return
    const file = await open(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK)
    try {
      if (!(await file.stat()).isFile()) throw new Error("not an approval journal")
      const lines = createInterface({ input: file.createReadStream() })
      for await (const line of lines) {
        let approval: AgentStreamToolApproval | undefined
        try {
          approval = readAgentStreamApprovals([JSON.parse(line)])?.[0]
        } catch {
          warn("the Claude tool approval journal contains an unreadable record")
          continue
        }
        if (approval === undefined || receivedDuringRestore.has(approval.id)) continue
        report(approval.state === "pending" ? { ...approval, state: "unknown" } : approval)
      }
    } finally {
      await file.close()
    }
  }
  const ready = restore()
    .catch((error: unknown) => {
      if (!hasErrnoCode(error, "ENOENT")) warn(`could not read Claude tool approvals — ${messageFor(error)}`)
    })
    .finally(() => {
      restoring = false
      receivedDuringRestore.clear()
    })
  return {
    ready,
    receive(approval: AgentStreamToolApproval, savedByBridge: boolean): void {
      if (restoring) receivedDuringRestore.add(approval.id)
      report(approval)
      if (savedByBridge || !isNativeClaudeSessionId(session)) return
      writes = writes.then(async () => {
        const file = await open(
          path,
          constants.O_WRONLY | constants.O_APPEND | constants.O_CREAT | constants.O_NOFOLLOW | constants.O_NONBLOCK,
          0o600,
        )
        try {
          await file.writeFile(`${JSON.stringify(approval)}\n`)
        } finally {
          await file.close()
        }
      }).catch((error: unknown) => {
        warn(`could not record the Claude tool approval — ${messageFor(error)}`)
      })
    },
  }
}
