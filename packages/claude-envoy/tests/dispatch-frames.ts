/**
 * Dispatch frames as Envoy carries them to one session, for the tests that follow a person's
 * message from its frame to the row the live view draws: a person's direct Send, which names
 * its delivery to the session, and a person's message on an issue, as the issue's owner topic
 * carries it, with the same words and author and no delivery at all. Both are rendered by the
 * real renderer (`renderInbound`) into the card the session is handed.
 */
import { legacyAgentSubject } from "@legion/contracts"

/** The owner topic a person's message on issue CORE-1 is published on. */
export const ISSUE_MESSAGE_TOPIC = "notifications.dispatch.issue.CORE-1.message"

/** The id of the person who writes every message these frames carry, which the card's heading
 *  names. */
export const AUTHOR = "alice"

/**
 * A person's direct Send of `body` to `session`, one attempt as the listener publishes it
 * (`listenerSend` in `./envoy-channel-server.test.ts`): a `message.created` event on no issue,
 * and the delivery that names the attempt and its mode.
 */
export function personSendFrame(send: {
  readonly session: string
  readonly eventId: string
  readonly messageId: string
  readonly body: string
}): string {
  const topic = legacyAgentSubject(send.session)
  return JSON.stringify({
    event_id: send.eventId,
    source: "dispatch",
    source_event_id: `src-${send.eventId}`,
    topic,
    dedupe_key: `agent.${send.session}.${send.messageId}:steer`,
    issued_at: 1_760_000_000_000,
    payload_summary: send.body.split("\n")[0],
    payload: JSON.stringify({
      event: {
        actor: { id: AUTHOR, kind: "user" },
        issue_key: null,
        payload: {
          author: { id: AUTHOR, kind: "user" },
          body: send.body,
          created_at: "2026-09-30T00:00:00Z",
          deliveries: [],
          id: send.messageId,
          in_reply_to: null,
          issue_key: null,
          target: `session:${send.session}`,
        },
        type: "message.created",
      },
      delivery: { attempt: 1, mode: "steer" },
    }),
    trace_id: `trace-${send.eventId}`,
  })
}

/**
 * The `message.created` event of a person's message on issue CORE-1, as its owner topic carries
 * it (`ISSUE_MESSAGE_TOPIC`): its card carries `body` as a Send's does, under the same author,
 * and the frame names no delivery of it to any session.
 */
export function issueMessageFrame(message: {
  readonly eventId: string
  readonly messageId: string
  readonly body: string
}): string {
  return JSON.stringify({
    event_id: message.eventId,
    source: "dispatch",
    source_event_id: `src-${message.eventId}`,
    topic: ISSUE_MESSAGE_TOPIC,
    dedupe_key: message.eventId,
    issued_at: 1_760_000_000_000,
    payload_summary: "CORE-1 message",
    payload: JSON.stringify({
      id: 8,
      seq: 8,
      issue_key: "CORE-1",
      type: "message.created",
      actor: { kind: "user", id: AUTHOR },
      notify: true,
      quiet: false,
      created_at: "2026-11-02T00:00:00Z",
      payload: {
        id: message.messageId,
        issue_key: "CORE-1",
        author: { kind: "user", id: AUTHOR },
        body: message.body,
        created_at: "2026-11-02T00:00:00Z",
      },
    }),
    trace_id: `trace-${message.eventId}`,
  })
}
