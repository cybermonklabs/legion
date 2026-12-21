/**
 * Dispatch frames as Envoy carries them to one session, for the tests that follow a person's
 * message from its frame to the row the live view draws: a person's direct Send, which names
 * its delivery to the session, its comment twin, a person's post to the session's direct
 * conversation, and a person's message on an issue, as the issue's owner topic carries it, with
 * the same words and author and no delivery at all. Each is rendered by the real renderer
 * (`renderInbound`) into the card the session is handed.
 */
import { legacyAgentSubject } from "@legion/contracts"

/** The owner topic a person's message on issue CORE-1 is published on. */
export const ISSUE_MESSAGE_TOPIC = "notifications.dispatch.issue.CORE-1.message"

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
        actor: { id: "alice", kind: "user" },
        issue_key: null,
        payload: {
          author: { id: "alice", kind: "user" },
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

/** The members of a comment that name what owns it. */
export interface CommentOwner {
  readonly direct_session_id: string | null
  readonly issue_key: string | null
  readonly artifact_id: string | null
}

/**
 * The comment twin of `personSendFrame`: a person's post of `body` to `session`'s direct
 * conversation, one attempt as a direct post's sender builds its frame, a targeted
 * `comment.created` whose payload names the session as its owner (`direct_session_id`) and whose
 * one mention and attempt are `session:<session>`. `owner` and `target` make it any other comment
 * with an attempt to the session: an issue comment's mention, or a carried post to a role, whose
 * header the sender builds from its row and which names no owner while no session owns it.
 */
export function personPostFrame(post: {
  readonly session: string
  readonly eventId: string
  readonly postId: string
  readonly body: string
  readonly mode?: "steer" | "aside" | "btw"
  readonly target?: string
  readonly owner?: CommentOwner
  readonly broadcastId?: string
}): string {
  const mode = post.mode ?? "steer"
  const target = post.target ?? `session:${post.session}`
  const owner = post.owner ?? {
    direct_session_id: post.session,
    issue_key: null,
    artifact_id: null,
  }
  const author = { id: "alice", kind: "user" }
  const createdAt = "2026-09-30T00:00:00Z"
  return JSON.stringify({
    event_id: post.eventId,
    source: "dispatch",
    source_event_id: `src-${post.eventId}`,
    topic: legacyAgentSubject(post.session),
    dedupe_key: `agent.${post.session}.${post.postId}:${mode}`,
    issued_at: 1_760_000_000_000,
    payload_summary: post.body.split("\n")[0],
    payload: JSON.stringify({
      event: {
        id: 0,
        seq: 0,
        type: "comment.created",
        issue_key: owner.issue_key,
        artifact_id: owner.artifact_id,
        project: "",
        actor: author,
        notify: false,
        created_at: createdAt,
        payload: {
          id: post.postId,
          ...owner,
          artifact_name: "",
          broadcast_id: post.broadcastId ?? null,
          author,
          body: post.body,
          reply_to: null,
          answers: null,
          ask_id: null,
          created_at: createdAt,
          edited_at: null,
          deleted_at: null,
          deleted_by: null,
          mentions: [{ target, delivery: mode, session_id: post.session }],
          deliveries: [],
          reply_block: null,
        },
      },
      delivery: { attempt: 1, mode, comment_id: post.postId, target },
    }),
    trace_id: `trace-${post.eventId}`,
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
      actor: { kind: "user", id: "alice" },
      notify: true,
      quiet: false,
      created_at: "2026-11-02T00:00:00Z",
      payload: {
        id: message.messageId,
        issue_key: "CORE-1",
        author: { kind: "user", id: "alice" },
        body: message.body,
        created_at: "2026-11-02T00:00:00Z",
      },
    }),
    trace_id: `trace-${message.eventId}`,
  })
}
