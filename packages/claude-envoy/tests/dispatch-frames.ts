import { legacyAgentSubject } from "@legion/contracts"

export const ISSUE_MESSAGE_TOPIC = "notifications.dispatch.issue.CORE-1.message"

export const AUTHOR = "alice"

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
