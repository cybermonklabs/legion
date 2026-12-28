import { expect, test } from "bun:test"
import type { AgentStreamApprovalDecision, AgentStreamToolApproval } from "@legion/contracts"
import {
  createPaneDialogs,
  type NativeDialog,
  type NativeVerdict,
} from "../hooks/mod-dialog"
import type { ModCallArguments, ModCallName, ModCallResults } from "../hooks/mod-protocol"
import { modSession } from "../src/mod-session"

const sessionId = "pane-session"
const turnId = "native-turn"
const actor = { kind: "person", name: "person@live-requests.local" } as const
const command = { command: "printf hello" }

function rig() {
  let order = 0
  let open: NativeDialog[] = []
  let changed: (() => void) | undefined
  const reports: AgentStreamToolApproval[] = []
  const answers: { id: string; result: NativeVerdict }[] = []
  const turn = {
    turnId,
    cancelled: () => aborted.signal.aborted,
    cancel: () => aborted.abort(),
  }
  const aborted = new AbortController()
  const owner = { sessionId, turn }
  const dialogs = createPaneDialogs((event) => reports.push(event.approval))
  dialogs.bind(() => owner)
  const store = {
    getState: () => ({ open }),
    subscribe(listener: () => void) {
      changed = listener
      return () => {
        changed = undefined
      }
    },
    answer(id: string, result: NativeVerdict) {
      if (!open.some((row) => row.id === id)) throw new Error(`No native dialog ${id}`)
      open = open.filter((row) => row.id !== id)
      changed?.()
      answers.push({ id, result })
    },
  }
  const detach = dialogs.install(store)
  function show(kind = "permission_bash", toolName = "Bash", input: unknown = command) {
    const askOrder = ++order
    const toolCallId = `tool-${order}`
    const id = `dialog-${order}`
    const cancel = new AbortController()
    const signal = AbortSignal.any([cancel.signal, aborted.signal])
    const finish = dialogs.permission({
      askOrder,
      kind,
      toolName,
      toolCallId,
      input,
      isMcp: toolName.startsWith("mcp__"),
      signal,
      active: () => !signal.aborted,
    })
    open.push({
      id,
      askOrder,
      kind,
      payload: {
        requestId: toolCallId,
        toolName,
        input,
        ...(kind === "permission_file" ? { operationType: toolName === "Read" ? "read" : "write" } : {}),
      },
    })
    changed?.()
    return { id, finish, cancel }
  }
  function pending() {
    const request = reports.at(-1)
    if (request?.state !== "pending") throw new Error("Expected the native prompt to be pending")
    return request
  }
  function decision(choice: AgentStreamApprovalDecision["decision"] = "approve") {
    return { requestId: pending().id, turnId, decision: choice, actor }
  }
  return { show, pending, decision, dialogs, reports, answers, store, owner, detach }
}

for (const [kind, name, input] of [
  ["permission_bash", "Bash", command],
  ["permission_file", "Write", { file_path: "/private/result", content: "line\n" }],
  ["permission_prompt", "mcp__files__save", { data: [1, { key: "value" }] }],
] as const) {
  for (const choice of ["approve", "deny"] as const) {
    test(`pane ${name} ${choice} consumes only the shown input and waits for the native winner`, async () => {
      const pane = rig()
      const first = pane.show(kind, name, input)
      const request = pane.pending()
      expect(request).toEqual({
        id: expect.any(String), turnId, toolCallId: "tool-1", toolName: name, input, state: "pending",
      })
      const decision = pane.decision(choice)
      expect(pane.answers).toEqual([])
      expect(await pane.dialogs.decide(decision)).toBe("submitted")
      const expected: NativeVerdict = choice === "approve"
        ? { behavior: "allow", updatedInput: input, permissionUpdates: [] }
        : { behavior: "deny" }
      expect(pane.answers).toEqual([{ id: first.id, result: expected }])
      expect(pane.reports).toEqual([request])
      expect(await pane.dialogs.decide(decision)).toBe("refused")
      first.finish?.(pane.answers[0]?.result)
      expect(pane.reports[1]).toEqual({
        ...request, state: choice === "approve" ? "approved" : "denied", decider: actor,
      })
      pane.show(kind, name, input)
      expect(pane.pending().id).not.toBe(request.id)
      expect(await pane.dialogs.decide(decision)).toBe("refused")
      expect(pane.answers).toHaveLength(1)
    })
  }
}

test("a terminal answer wins even before its result reaches the live view", async () => {
  const pane = rig()
  const first = pane.show()
  const request = pane.pending()
  const decision = pane.decision()
  const denied = { behavior: "deny" } as const
  pane.store.answer(first.id, denied)
  expect(await pane.dialogs.decide(decision)).toBe("refused")
  first.finish?.(denied)
  expect(pane.reports.at(-1)).toEqual({ ...request, state: "denied", decider: { kind: "terminal" } })
  expect(pane.answers).toHaveLength(1)
})

test("a lost native race gives no browser credit even after submission", async () => {
  const pane = rig()
  const first = pane.show()
  const request = pane.pending()
  expect(await pane.dialogs.decide(pane.decision())).toBe("submitted")
  first.cancel.abort()
  first.finish?.(pane.answers[0]?.result)
  expect(pane.reports).toEqual([request, { ...request, state: "cancelled" }])
})

test("the native callback refuses a stale session, turn, reason, or changed input", async () => {
  const pane = rig()
  const input = { command: "echo one" }
  pane.show("permission_bash", "Bash", input)
  const decision = pane.decision("deny")
  expect(await pane.dialogs.decide({ ...decision, reason: "from a bridge" })).toBe("refused")
  expect(await pane.dialogs.decide({ ...decision, turnId: "wrong" })).toBe("refused")
  pane.owner.sessionId = "another-session"
  expect(await pane.dialogs.decide(decision)).toBe("refused")
  pane.owner.sessionId = sessionId
  input.command = "echo two"
  expect(await pane.dialogs.decide({ ...decision, decision: "approve" })).toBe("refused")
  expect(pane.pending().input).toEqual({ command: "echo one" })
  expect(pane.answers).toEqual([])
})

test("only a verified Stop applies to the foreground shell of that turn", () => {
  const pane = rig()
  const first = pane.dialogs.foregroundShell()
  const deadline = Date.now() + 5_000
  expect(pane.dialogs.stop(null, "unrelated", deadline)).toBe("refused")
  expect(first()).toBe(false)
  expect(pane.dialogs.stop(null, turnId, deadline)).toBe("submitted")
  expect(first()).toBe(true)
  pane.owner.turn.turnId = "next"
  expect(pane.dialogs.foregroundShell()()).toBe(false)
  const terminal = rig()
  const second = terminal.dialogs.foregroundShell()
  terminal.owner.turn.cancel()
  expect(second()).toBe(false)
})

test("a Stop sent before a dialog appeared cannot cancel the new prompt", () => {
  const idle = rig()
  expect(idle.dialogs.stop(null, turnId, Date.now() + 5_000)).toBe("submitted")
  expect(idle.owner.turn.cancelled()).toBe(true)
  const pane = rig()
  pane.show()
  const request = pane.pending()
  expect(pane.dialogs.stop(null, turnId, Date.now() + 5_000)).toBe("refused")
  expect(pane.owner.turn.cancelled()).toBe(false)
  expect(pane.pending()).toEqual(request)
  expect(pane.answers).toEqual([])
})

test("Stop and timeout remove the request without credit and a replaced prompt refuses the old Stop", async () => {
  const pane = rig()
  const first = pane.show()
  const previous = pane.pending()
  const second = pane.show()
  const request = pane.pending()
  const deadline = Date.now() + 5_000
  expect(pane.dialogs.stop(previous.id, turnId, deadline)).toBe("refused")
  expect(pane.dialogs.stop(request.id, turnId, Date.now() - 1)).toBe("refused")
  expect(pane.owner.turn.cancelled()).toBe(false)
  first.cancel.abort()
  const decision = pane.decision()
  expect(pane.dialogs.stop(request.id, turnId, deadline)).toBe("submitted")
  expect(pane.owner.turn.cancelled()).toBe(true)
  second.finish?.({ behavior: "cancelled" })
  expect(pane.reports.at(-1)).toEqual({ ...request, state: "cancelled" })
  expect(await pane.dialogs.decide(decision)).toBe("refused")
  expect(pane.answers).toEqual([])
})

test("an unrelated dialog never becomes a tool request and detaching leaves the local prompt alone", async () => {
  const pane = rig()
  pane.show("permission_ask_user_question", "AskUserQuestion", { questions: [] })
  pane.show("permission_prompt", "ExitPlanMode", {})
  pane.show("permission_file", "Read", { file_path: "/private/other" })
  expect(pane.reports).toEqual([])
  pane.show()
  const decision = pane.decision()
  pane.detach()
  expect(await pane.dialogs.decide(decision)).toBe("refused")
  expect(pane.reports.at(-1)?.state).toBe("unknown")
  expect(pane.answers).toEqual([])
})

test("only a matching live turn forwards a browser decision to the mod, never an acknowledgment as a verdict", async () => {
  const pane = rig()
  pane.show()
  const decision = pane.decision()
  const request = pane.pending()
  const sent: unknown[] = []
  const session = modSession({
    link: {
      connected: () => true,
      async request<N extends ModCallName>(call: N, args: ModCallArguments[N]) {
        sent.push([call, args])
        return "submitted" as ModCallResults[N]
      },
    },
    warn: (reason) => { throw new Error(reason) },
  })
  const received: AgentStreamToolApproval[] = []
  const unwatch = session.toolApprovals.watch((approval) => received.push(approval))
  session.observe({ kind: "hello", interactive: true, claudeVersion: "2.1.311", sessionId })
  session.observe({ kind: "turn-start", turnId })
  session.observe({ kind: "tool-approval", sessionId: "other", approval: request })
  expect(await session.toolApprovals.decide(decision)).toBe("refused")
  session.observe({ kind: "tool-approval", sessionId, approval: request })
  expect(await session.toolApprovals.decide({ ...decision, turnId: "other" })).toBe("refused")
  expect(await session.toolApprovals.decide(decision)).toBe("submitted")
  expect(sent).toEqual([["tool.approval", { sessionId, decision }]])
  expect(received).toEqual([request])
  session.observe({ kind: "turn-complete", turnId, stopReason: "aborted" })
  expect(await session.toolApprovals.decide(decision)).toBe("refused")
  expect(received.at(-1)).toEqual({ ...request, state: "cancelled" })
  unwatch()
})
