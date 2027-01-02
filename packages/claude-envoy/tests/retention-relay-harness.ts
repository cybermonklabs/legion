import { deleteRelayCapturingStreams, sendRelayFrame } from "@legion/pi-shared/test/omp-harness"
import { headers } from "@nats-io/nats-core"
import { connect } from "@nats-io/transport-node"
import { type Cleanup, dispatchEnvelope, type PersonMessage } from "./real-answers-harness"

export async function flooredRelay(session: string, cleanup: Cleanup, url: string, floor: number) {
  const connection = await connect({ servers: url })
  cleanup.push(() => connection.close())
  await deleteRelayCapturingStreams(connection)
  let seq = floor
  const released: string[] = []
  let lastPayload: Uint8Array | undefined
  let lastSeq: number | undefined
  return {
    released,
    seq(): number {
      return seq
    },
    hold(
      message: PersonMessage,
      mode: "steer" | "aside" | "btw" = "steer",
      issue: boolean | string = false,
      target?: string,
    ) {
      const payload = new TextEncoder().encode(
        dispatchEnvelope(session, message, mode, issue, target),
      )
      return {
        async release() {
          released.push(message.id)
          const frameSeq = ++seq
          lastPayload = payload
          lastSeq = frameSeq
          await sendRelayFrame({
            connection,
            newHeaders: headers,
            sessionID: session,
            subject: `notifications.agent.${session}`,
            payload,
            seq: frameSeq,
          })
        },
      }
    },
    async tick() {
      if (lastPayload === undefined || lastSeq === undefined)
        throw new Error("tick() called before any frame was released")
      return await sendRelayFrame({
        connection,
        newHeaders: headers,
        sessionID: session,
        subject: `notifications.agent.${session}`,
        payload: lastPayload,
        seq: lastSeq,
      })
    },
  }
}
