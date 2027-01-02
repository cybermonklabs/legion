import { isUserTurnCandidate, type RenderInboundResult } from "@legion/envoy-client/delivery"
import { HostAbiDeliveryError, type HostAbiServer } from "@legion/host-abi"
import type { RetainedUserTurnRequest } from "@legion/pi-shared/accept-user-turn"
import {
  type CodexPersonTurnEvent,
  type PersonTurnDisposition,
  parseDisposition,
} from "@legion/pi-shared/person-turn-event"

export type CodexPersonTurnGate = (input: {
  readonly rendered: RenderInboundResult
  readonly session: string
  readonly check: () => void
  readonly prepare: () => Promise<RetainedUserTurnRequest>
}) => Promise<PersonTurnDisposition | "standalone">

export function codexPersonTurnGate(
  server: Pick<HostAbiServer, "deliverPrepared">,
  current: () => string | undefined,
): CodexPersonTurnGate {
  return async ({ rendered, session, check, prepare }) => {
    const active = () => {
      check()
      if (session !== current()) throw new Error("The original Codex thread is no longer active")
    }
    active()
    if (
      !isUserTurnCandidate(rendered) ||
      rendered.envelope?.source !== "dispatch" ||
      rendered.dispatchActor?.kind !== "user" ||
      !rendered.dispatchActor.id
    )
      throw new Error("Invalid Dispatch person-turn")
    const { delivery } = rendered
    const actor = { kind: rendered.dispatchActor.kind, id: rendered.dispatchActor.id }
    if (
      delivery.resource === "comment" &&
      delivery.replyFields["target"] !== `session:${session}`
    ) {
      throw new Error("Dispatch comment belongs to another thread")
    }
    let preparing = false
    try {
      const reply = await server.deliverPrepared(session, delivery.id, async () => {
        preparing = true
        active()
        const request = await prepare()
        active()
        return {
          type: "person-turn",
          content: rendered.content,
          session,
          conversation: session,
          envelopeSource: "dispatch",
          actor,
          delivery,
          request,
        } satisfies CodexPersonTurnEvent
      })
      active()
      const result = parseDisposition(reply.result)
      if (
        reply.id !== delivery.id ||
        result === undefined ||
        result.messageId !== delivery.id ||
        !("attempt" in result) ||
        result.attempt !== delivery.attempt ||
        reply.accepted !== (result.kind === "accepted") ||
        (result.kind === "accepted" &&
          (result.conversation !== session || result.mode !== delivery.mode))
      ) {
        throw new Error("Dispatch returned a disposition for a different turn or attempt")
      }
      return result
    } catch (error) {
      active()
      if (
        !preparing &&
        error instanceof HostAbiDeliveryError &&
        (error.code === "STANDALONE" || error.code === "NO_SUBSCRIBER")
      )
        return "standalone"
      throw error
    }
  }
}
