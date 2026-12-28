import { randomBytes } from "node:crypto"
import { appendFileSync, readFileSync } from "node:fs"
import { join } from "node:path"
import {
  AGENT_STREAM_INTERRUPT_ANSWER_MS,
  AGENT_STREAM_PROTOCOL,
  type AgentStreamApprovalAck,
  type AgentStreamApprovalDecision,
  type AgentStreamInterrupt,
  type AgentStreamInterruptAnswer,
  type AgentStreamToolApproval,
  readAgentStreamApprovals,
} from "@legion/contracts"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import { followTranscript } from "../transcript-follower"
import { threadIdShape } from "./codex-thread-id"
import type { CodexTranscriptEvent } from "./codex-transcript"

export interface CodexApprovalRelay {
  readonly directory: string
  readonly requireActive: () => Promise<void>
  readonly signal: AbortSignal
  readonly transcript: () => string | null
}

export interface CodexApprovals {
  event(event: CodexTranscriptEvent): void
  decide(decision: AgentStreamApprovalDecision): Promise<AgentStreamApprovalAck>
  interrupt(request: AgentStreamInterrupt): Promise<AgentStreamInterruptAnswer>
  stop(): void
}

interface ApprovalRecord {
  readonly sessionId: string
  readonly approval: AgentStreamToolApproval
  readonly stdinDenial?: {
    readonly callId: string
    readonly decider?: NonNullable<AgentStreamToolApproval["decider"]>
  }
}

function readRecord(line: string, sessionId: string): ApprovalRecord {
  const record: ApprovalRecord = JSON.parse(line)
  if (record.sessionId !== sessionId || !readAgentStreamApprovals([record.approval])) {
    throw new Error("invalid native approval record or wrong session")
  }
  const { approval, stdinDenial } = record
  if (stdinDenial !== undefined) {
    const input = approval.input
    if (
      approval.state !== "unknown" || approval.toolName !== "write_stdin" ||
      typeof input !== "object" || input === null || !("approvalId" in input) ||
      typeof stdinDenial.callId !== "string" || input.approvalId !== stdinDenial.callId ||
      !readAgentStreamApprovals([{ ...approval, state: "denied", decider: stdinDenial.decider }])
    ) throw new Error("invalid Codex stdin callback")
  }
  return record
}

export function followCodexApprovals(
  relay: CodexApprovalRelay,
  sessionId: string,
  publish: (approval: AgentStreamToolApproval) => void,
  warn: (text: string) => void,
): CodexApprovals {
  if (!threadIdShape(sessionId)) throw new Error("invalid Codex approval thread")
  const stopped = new AbortController()
  const signal = AbortSignal.any([stopped.signal, relay.signal])
  const journal = join(relay.directory, `${sessionId}.approvals.jsonl`)
  const transcript = relay.transcript()
  const history = transcript === null ? undefined : `${transcript}.tool-approvals`
  const current = new Map<string, ApprovalRecord>()
  const rejected = new Map<string, Set<string>>()
  let turn: string | undefined

  const save = (record: ApprovalRecord): void => {
    current.set(record.approval.id, record)
    if (history !== undefined) {
      try {
        appendFileSync(history, `${JSON.stringify(record)}\n`, { mode: 0o600 })
      } catch (error) {
        warn(`could not save a Codex approval beside the rollout: ${messageFor(error)}`)
      }
    }
    publish(record.approval)
  }

  // The app server resolves the stdin RPC before it forwards the decision to core.
  // Decline has no terminal interaction. Match core's result by the callback ID,
  // not the parent command ID or whichever response was last sent.
  const confirmDenial = ({ approval, stdinDenial }: ApprovalRecord): void => {
    if (stdinDenial === undefined || !rejected.get(approval.turnId)?.delete(stdinDenial.callId)) return
    const { decider } = stdinDenial
    save({ sessionId, approval: { ...approval, state: "denied", ...(decider && { decider }) } })
  }

  const consume = (record: ApprovalRecord): void => {
    if (signal.aborted) return
    const { approval } = record
    const previous = current.get(approval.id)?.approval
    if (previous !== undefined && (
      previous.turnId !== approval.turnId || previous.toolCallId !== approval.toolCallId ||
      previous.state === approval.state || approval.state === "pending" ||
      (previous.state !== "unknown" && previous.state !== "pending")
    )) return
    save(record)
    confirmDenial(record)
  }

  const parse = (line: string): ApprovalRecord | undefined => {
    try {
      return readRecord(line, sessionId)
    } catch (error) {
      warn(`could not read a Codex approval: ${messageFor(error)}`)
      return undefined
    }
  }

  // A previous launch's pending requests must never become controls on resume.
  // Fold both logs before exposing the first frame, including on a standby takeover.
  const load = (path: string): Map<string, ApprovalRecord> => {
    const records = new Map<string, ApprovalRecord>()
    try {
      for (const line of readFileSync(path, "utf8").split("\n")) {
        if (line === "") continue
        const record = parse(line)
        if (record !== undefined) records.set(record.approval.id, record)
      }
    } catch (error) {
      if (!hasErrnoCode(error, "ENOENT")) {
        warn(`could not open the Codex approval journal: ${messageFor(error)}`)
      }
    }
    return records
  }
  const live = load(journal)
  if (history !== undefined) {
    for (const [id, record] of load(history)) {
      const { approval } = record
      if (approval.state === "pending") {
        const active = live.get(id)
        if (active === undefined) publish({ ...approval, state: "unknown" })
        else if (active.approval.state === "pending") {
          current.set(id, active)
          publish(active.approval)
        }
        continue
      }
      current.set(id, record)
      publish(approval)
    }
  }
  for (const record of live.values()) consume(record)
  const follower = followTranscript(journal, (line) => {
    const record = parse(line)
    if (record !== undefined) consume(record)
  }, { name: "Codex approval", warn })

  const submit = async (instruction: object): Promise<Response> => {
    const nonce = randomBytes(12).toString("hex")
    let consumed = false
    const responder = Bun.serve({
      unix: join(relay.directory, `r-${nonce}`),
      async fetch(request) {
        if (consumed || signal.aborted || request.method !== "GET" ||
          new URL(request.url).pathname !== "/decision" || relay.transcript() !== transcript) {
          return new Response(null, { status: 409 })
        }
        consumed = true
        try {
          await relay.requireActive()
        } catch {
          return new Response(null, { status: 409 })
        }
        if (signal.aborted || relay.transcript() !== transcript) return new Response(null, { status: 409 })
        return Response.json({ ...instruction, sessionId })
      },
    })
    try {
      const response = await fetch("http://localhost/approval", {
        unix: join(relay.directory, "relay.sock"),
        method: "POST",
        signal: AbortSignal.any([signal, AbortSignal.timeout(AGENT_STREAM_INTERRUPT_ANSWER_MS)]),
        body: JSON.stringify({ thread: sessionId, pid: process.pid, nonce }),
      })
      return response
    } finally {
      await responder.stop(true)
    }
  }

  return {
    event(event: CodexTranscriptEvent): void {
      if (event.kind === "turn-started") turn = event.turnId
      if (event.kind === "turn-ended" && event.turnId === turn) turn = undefined
      if (event.kind !== "tool-result" || turn === undefined ||
          event.output !== "write_stdin rejected: rejected by user") return
      const ids = rejected.get(turn) ?? new Set<string>()
      ids.add(event.callId)
      rejected.set(turn, ids)
      for (const record of current.values()) {
        if (record.approval.turnId === turn && record.stdinDenial?.callId === event.callId) {
          confirmDenial(record)
        }
      }
    },
    async interrupt(request) {
      const v = AGENT_STREAM_PROTOCOL
      if (request.turnId !== turn) return { v, outcome: "nothing_to_stop" }
      try {
        await relay.requireActive()
        if (request.turnId !== turn) return { v, outcome: "nothing_to_stop" }
        if (signal.aborted || relay.transcript() !== transcript)
          return { v, outcome: "cannot_stop", reason: "The Codex session changed. Check the terminal." }
        const response = await submit(request)
        const { status } = response
        if (status === 503 && response.headers.get("X-Codex-Turn") === "interrupted") {
          return {
            v, outcome: "cannot_stop",
            reason: "Codex interrupted the turn. A command may still be running. Check the terminal.",
          }
        }
        if (status === 204) return { v, outcome: "stopped", withdrawn: [] }
        if (status === 409) {
          if (request.turnId !== turn) return { v, outcome: "nothing_to_stop" }
          return { v, outcome: "cannot_stop", reason: "Codex refused Stop. Check the turn in the terminal." }
        }
      } catch (error) {
        if (!signal.aborted) warn(`Codex did not confirm Stop: ${messageFor(error)}`)
      }
      return { v, outcome: "cannot_stop", reason: "Codex did not confirm Stop. A command may still be running. Check the terminal." }
    },
    async decide(decision: AgentStreamApprovalDecision): Promise<AgentStreamApprovalAck> {
      const request = current.get(decision.requestId)?.approval
      if (request?.state !== "pending" || request.turnId !== decision.turnId ||
          decision.reason !== undefined) return "refused"
      try {
        await relay.requireActive()
        if (signal.aborted || relay.transcript() !== transcript) return "unavailable"
        if (current.get(request.id)?.approval !== request) return "refused"
        const { status } = await submit({ ...decision, v: AGENT_STREAM_PROTOCOL, type: "tool-approval" })
        if (status === 204) return "submitted"
        return status === 409 ? "refused" : "unavailable"
      } catch (error) {
        if (!signal.aborted) warn(`could not reach the active Codex relay: ${messageFor(error)}`)
        return "unavailable"
      }
    },
    stop(): void {
      stopped.abort()
      follower.stop()
    },
  }
}
