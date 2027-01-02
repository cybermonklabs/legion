import { legacyAgentSubject } from "@legion/contracts"

export const ISSUE_MESSAGE_TOPIC = "notifications.dispatch.issue.CORE-1.message"

export interface CommentOwner {
  readonly direct_session_id: string | null
  readonly issue_key: string | null
  readonly artifact_id: string | null
}

interface PersonPost {
  readonly session: string
  readonly postId: string
  readonly body: string
  readonly isCut?: boolean
  readonly mode?: "steer" | "aside" | "btw"
  readonly attempt?: number
  readonly target?: string
  readonly issue?: string | null
  readonly owner?: CommentOwner
  readonly author?: { readonly id: string; readonly kind: string; readonly origin?: object }
  readonly broadcastId?: string
  readonly editedAt?: string
}

export function personPost(post: PersonPost) {
  const mode = post.mode ?? "steer"
  const target = post.target ?? `session:${post.session}`
  const issue = post.issue ?? null
  const owner = post.owner ?? {
    direct_session_id: issue === null ? post.session : null,
    issue_key: issue,
    artifact_id: null,
  }
  const author = post.author ?? { id: "alice", kind: "user" }
  const createdAt = "2026-09-30T00:00:00Z"
  return {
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
        ...(post.isCut === true && { body_truncated: true }),
        reply_to: null,
        answers: null,
        ask_id: null,
        created_at: createdAt,
        edited_at: post.editedAt ?? null,
        deleted_at: null,
        deleted_by: null,
        mentions: [{ target, delivery: mode, session_id: post.session }],
        deliveries: [],
        reply_block: null,
      },
    },
    delivery: { attempt: post.attempt ?? 1, mode, comment_id: post.postId, target },
  }
}

export function personPostFrame(
  post: PersonPost & {
    readonly eventId: string
    readonly dedupeKey?: string
    readonly issuedAt?: number
  },
): string {
  const mode = post.mode ?? "steer"
  return JSON.stringify({
    event_id: post.eventId,
    source: "dispatch",
    source_event_id: `src-${post.eventId}`,
    topic: legacyAgentSubject(post.session),
    dedupe_key: post.dedupeKey ?? `agent.${post.session}.${post.postId}:${mode}`,
    issued_at: post.issuedAt ?? 1_760_000_000_000,
    payload_summary: post.body.split("\n")[0],
    payload: JSON.stringify(personPost(post)),
    trace_id: `trace-${post.eventId}`,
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
