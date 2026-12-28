import { randomUUID } from "node:crypto"
import { realpathSync } from "node:fs"
import { dirname } from "node:path"
import type {
  AgentStreamApprovalAck,
  AgentStreamApprovalDecision,
  AgentStreamToolApproval,
} from "@legion/contracts"
import type { HttpResponse } from "claude-code"
import { MOD_POLL_HOLD_MS, type ModApprovalEvent, type ModDialogCommand } from "./mod-protocol"

export interface NativeDialog {
  readonly id: string
  readonly kind: string
  readonly askOrder?: number
  readonly userInvoked?: boolean
  readonly payload: {
    readonly requestId?: string
    readonly toolName?: string
    readonly input?: unknown
    readonly operationType?: string
  }
}

export type NativeVerdict =
  | {
      readonly behavior: "allow"
      readonly updatedInput: unknown
      readonly permissionUpdates: readonly unknown[]
    }
  | { readonly behavior: "deny" | "cancelled" }

interface DialogStore {
  getState(): { readonly open: readonly NativeDialog[] }
  subscribe(changed: () => void): () => void
  answer(id: string, result: NativeVerdict): void
}

interface PaneSession {
  readonly sessionId: string
  readonly turn: { readonly turnId: string; cancelled(): boolean; cancel(): void } | undefined
}

interface Permission {
  readonly kind: string
  readonly askOrder: number
  readonly toolCallId: string
  readonly toolName: string
  readonly input: unknown
  readonly isMcp: boolean
  readonly signal: AbortSignal
  active(): boolean
}

type Request = Pick<AgentStreamToolApproval, "id" | "turnId" | "toolCallId" | "toolName" | "input">
type Submission = Request & { readonly actor: AgentStreamApprovalDecision["actor"] }

// The visible dialog belongs to the UI store. Only the permission owner knows
// whether that dialog's answer won against abort, a timeout or another surface.
export function createPaneDialogs(send: (event: ModApprovalEvent) => void) {
  let store: DialogStore | undefined
  let session: (() => PaneSession) | undefined
  let stoppedTurn: string | undefined
  const waiting = new Map<number, {
    show(dialog: NativeDialog): void
    retire(state: "cancelled" | "unknown"): void
  }>()
  let shown: {
    readonly dialogId: string
    readonly request: Request
    readonly live: () => boolean
    readonly answer: (verdict: NativeVerdict, actor: Submission["actor"]) => void
    readonly retire: (state: "cancelled" | "unknown") => void
  } | undefined

  function refresh(): void {
    const rows = store?.getState().open ?? []
    const top = rows.findLast((item) => !item.userInvoked)
    if (shown && top?.id !== shown.dialogId) {
      // Removal also happens while answer() is delivering the native result.
      // Do not call it cancellation until the owner tells us who won.
      const previous = shown
      shown = undefined
      if (rows.some((item) => item.id === previous.dialogId)) previous.retire("cancelled")
    }
    if (top?.askOrder !== undefined) waiting.get(top.askOrder)?.show(top)
  }

  function foreground() {
    const current = shown
    if (!current?.live()) return undefined
    const rows = store?.getState().open
    if (rows?.some((row) => row.userInvoked)) return undefined
    const top = rows?.at(-1)
    const { request } = current
    if (
      top?.id !== current.dialogId ||
      top.payload.requestId !== request.toolCallId ||
      top.payload.toolName !== request.toolName ||
      JSON.stringify(top.payload.input) !== JSON.stringify(request.input)
    ) return undefined
    return { ...request, answer: current.answer }
  }

  function accept(request: Submission): AgentStreamApprovalAck {
    const current = foreground()
    if (current?.id !== request.id) return "refused"
    current.answer(
      { behavior: "allow", updatedInput: current.input, permissionUpdates: [] },
      request.actor,
    )
    return "submitted"
  }

  function cancel(request: Submission): AgentStreamApprovalAck {
    const current = foreground()
    if (current?.id !== request.id) return "refused"
    current.answer({ behavior: "deny" }, request.actor)
    return "submitted"
  }

  return {
    bind(current: () => PaneSession) {
      session = current
    },
    foregroundShell() {
      const turnId = session?.().turn?.turnId
      return () => turnId !== undefined && turnId === stoppedTurn
    },
    install(controller: DialogStore) {
      store = controller
      const unsubscribe = controller.subscribe(refresh)
      refresh()
      return () => {
        unsubscribe()
        if (store !== controller) return
        store = undefined
        for (const entry of waiting.values()) entry.retire("unknown")
        waiting.clear()
      }
    },
    permission(call: Permission) {
      const owner = session?.()
      if (!owner?.turn || call.signal.aborted || !call.active()) return
      const { sessionId, turn } = owner
      if (
        call.kind !== "permission_bash" &&
        call.kind !== "permission_powershell" &&
        call.kind !== "permission_file" &&
        !(call.kind === "permission_prompt" && call.isMcp)
      ) return
      const { toolCallId, toolName, askOrder } = call
      const encoded = JSON.stringify(call.input)
      const input: unknown = JSON.parse(encoded)
      const live = () => {
        const now = session?.()
        return (
          now?.sessionId === sessionId &&
          now.turn === turn &&
          !turn.cancelled() &&
          !call.signal.aborted &&
          call.active() &&
          JSON.stringify(call.input) === encoded
        )
      }
      const publish = (approval: AgentStreamToolApproval) =>
        send({ kind: "tool-approval", sessionId, approval })
      let pending: Request | undefined
      let submitted: { actor: Submission["actor"]; verdict: NativeVerdict } | undefined
      function retire(state: "cancelled" | "unknown") {
        if (!pending) return
        if (shown?.request === pending) shown = undefined
        publish({ ...pending, state })
        pending = undefined
      }
      const entry = {
        retire,
        show(dialog: NativeDialog) {
          if (
            !store ||
            pending ||
            !live() ||
            dialog.kind !== call.kind ||
            (dialog.kind === "permission_file" && dialog.payload.operationType !== "write") ||
            dialog.payload.requestId !== toolCallId ||
            dialog.payload.toolName !== toolName ||
            JSON.stringify(dialog.payload.input) !== encoded
          ) return
          const controller = store
          const request: Request = { id: randomUUID(), turnId: turn.turnId, toolCallId, toolName, input }
          pending = request
          shown = {
            dialogId: dialog.id,
            request,
            live,
            retire,
            answer(verdict, actor) {
              submitted = { actor, verdict }
              controller.answer(dialog.id, verdict)
            },
          }
          publish({ ...request, state: "pending" })
        },
      }
      waiting.get(askOrder)?.retire("cancelled")
      waiting.set(askOrder, entry)
      const abort = () => finish({ behavior: "cancelled" })
      function finish(verdict: NativeVerdict | undefined) {
        call.signal.removeEventListener("abort", abort)
        if (waiting.get(askOrder) === entry) waiting.delete(askOrder)
        if (!pending) return
        if (!verdict || verdict.behavior === "cancelled") {
          retire(verdict ? "cancelled" : "unknown")
          return
        }
        if (shown?.request === pending) shown = undefined
        publish({
          ...pending,
          state: verdict.behavior === "allow" ? "approved" : "denied",
          decider: submitted?.verdict === verdict ? submitted.actor : { kind: "terminal" },
        })
        pending = undefined
      }
      call.signal.addEventListener("abort", abort, { once: true })
      return finish
    },
    async decide(decision: AgentStreamApprovalDecision): Promise<AgentStreamApprovalAck> {
      const choice = decision.decision
      const active = foreground()
      if (
        !active ||
        decision.requestId !== active.id ||
        decision.turnId !== active.turnId ||
        decision.reason !== undefined ||
        (choice !== "approve" && choice !== "deny")
      ) return "refused"
      const request = { ...active, actor: decision.actor }
      return choice === "approve" ? accept(request) : cancel(request)
    },
    stop(requestId: string | null, turnId: string, deadline: number): AgentStreamApprovalAck {
      const turn = session?.().turn
      if (!turn || turn.turnId !== turnId || turn.cancelled() || !(deadline > Date.now())) {
        return "refused"
      }
      if (requestId === null) {
        if (!store || shown || waiting.size !== 0 || store.getState().open.length !== 0) return "refused"
      } else {
        const current = foreground()
        if (!current || current.id !== requestId || current.turnId !== turnId) return "refused"
      }
      stoppedTurn = turnId
      turn.cancel()
      return "submitted"
    },
  }
}

const events: ModApprovalEvent[] = []
let wake: (() => void) | undefined
export const pane = createPaneDialogs((event) => {
  events.push(event)
  wake?.()
})

// Only the installed Envoy mod can use this in-process operation. It never
// opens a listener or gives another plugin access to the dialog store.
export async function control(
  pluginRoot: string,
  body: string,
  current: () => PaneSession,
): Promise<HttpResponse> {
  if (realpathSync(pluginRoot) !== dirname(dirname(realpathSync(import.meta.path)))) {
    return { status: 403, ok: false, headers: {}, text: "" }
  }
  const command = JSON.parse(body) as ModDialogCommand
  let result: AgentStreamApprovalAck | ModApprovalEvent[]
  if (command.kind === "watch") {
    pane.bind(current)
    if (events.length === 0) {
      const wait = Promise.withResolvers<void>()
      wake = wait.resolve
      const timer = setTimeout(wait.resolve, MOD_POLL_HOLD_MS)
      await wait.promise
      clearTimeout(timer)
      wake = undefined
    }
    result = events.splice(0)
  } else if (current().sessionId !== command.sessionId) result = "refused"
  else if (command.kind === "decide") result = await pane.decide(command.decision)
  else if (command.kind === "stop") result = pane.stop(command.requestId, command.turnId, command.deadline)
  else result = "refused"
  return { status: 200, ok: true, headers: {}, text: JSON.stringify(result) }
}
