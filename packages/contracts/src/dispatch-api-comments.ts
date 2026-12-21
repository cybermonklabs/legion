import { z } from "zod";
import { askFields } from "./dispatch-api-asks";
import {
  ASK_TURNS,
  DELIVERY_ATTEMPT_STATES,
  DELIVERY_CAPABILITIES,
  SETTLED_DELIVERY_STATES,
} from "./dispatch-api-constants";
import {
  ActorSchema,
  AnchorSchema,
  anchorFields,
  anchorPositionFields,
  InboundActorSchema,
  InboundBySchema,
} from "./dispatch-api-core";
import {
  carriedBodyFields,
  ReplyBlockSchema,
  referenceChangesFields,
  threadLoginsFields,
  WrittenReplyBlockSchema,
} from "./dispatch-api-refs";
import { ASK_URGENCIES } from "./dispatch-tools";

/**
 * The comment: the row, who it mentions, how each mention was delivered, and the payloads of
 * every `comment.*`, `suggestion.*` and `thread.*` event.
 */

export const commentMentionFields = {
  target: z.string(),
  delivery: z.enum(DELIVERY_CAPABILITIES),
  session_id: z.string().nullable(),
};

export const WrittenCommentMentionSchema = z.strictObject(commentMentionFields).readonly();

export const CommentMentionSchema = z.object(commentMentionFields);

export const commentDeliveryFields = {
  comment_id: z.string(),
  target: z.string(),
  attempt: z.number().int().positive(),
  delivery: z.enum(DELIVERY_CAPABILITIES),
  session_id: z.string().nullable(),
  envelope_id: z.string().nullable(),
  /** The stream already held this message when the attempt was sent: an earlier attempt landed,
   *  so this one is recognised as a repeat and not handed to the mentioned session again
   *  (`DELIVERY_DUPLICATE_WINDOW_MS` states where, and the limits). `envelope_id` is then null.
   *  Absent on a row written before the field existed, which reads as false. */
  duplicate: z.boolean().optional(),
  /** What became of this attempt (`DeliveryAttemptState`); `queued` is stored for a session
   *  that is not running, which gets it when it runs again. */
  state: z.enum(DELIVERY_ATTEMPT_STATES),
  error: z.string().nullable(),
  resolve_error: z.string().nullable(),
  reply_id: z.string().nullable(),
  created_at: z.string(),
  /** Whoever's write opened the attempt: the person who wrote a direct post or retried a
   *  mention, or the session a bearer's retry named. Absent on an attempt that records nobody and
   *  from a Dispatch older than the field. A frame carries it, so it is read as a frame reads an
   *  actor. */
  requested_by: InboundActorSchema.nullable().optional(),
  /** The attempt's session took the direct post as its user's own turn
   *  (`PUT /comments/{id}/deliveries/{attempt}/state`), and when. At most one attempt of a comment
   *  is ever accepted; absent on every other attempt. */
  accepted_as: z.enum(["user_turn"]).nullable().optional(),
  accepted_at: z.string().nullable().optional(),
  /** When a stop removed the post from the attempt's session queue; absent when it did not. */
  withdrawn_at: z.string().nullable().optional(),
  /** The urgency a person set on a direct post, which its attempt's sends carry. */
  urgency: z.enum(ASK_URGENCIES).nullable().optional(),
  /** The attempt's sends reach only a session that is running now. Absent means false. */
  connected_only: z.boolean().optional(),
  /** What the attempt's session reported of the command line its post held. */
  command_outcome: z.enum(["ran", "refused", "not_sent"]).nullable().optional(),
};

export const WrittenCommentDeliverySchema = z.strictObject(commentDeliveryFields).readonly();

/** One delivery attempt as a bus frame carries it. A stripping object: without `duplicate`
 *  declared the flag is dropped from every agent-bound comment frame, since this schema is
 *  nested inside the passthrough payload schemas. */
export const CommentDeliverySchema = z.object(commentDeliveryFields);

export const suggestionFields = {
  replace_with: z.string(),
  accepted: z.boolean().nullable(),
};

export const SuggestionSchema = z.strictObject(suggestionFields).readonly();

export type Suggestion = z.output<typeof SuggestionSchema>;

export const commentFields = {
  ...anchorPositionFields,
  id: z.string(),
  issue_key: z.string().nullable(),
  artifact_id: z.string().nullable().optional(),
  /** The session whose direct conversation holds the comment, on each of its posts (its root, a
   *  reply in it, a broadcast's copy, a side question); null on an issue's or a document's
   *  comment, and absent from a Dispatch older than the field, which reads as null. A reader
   *  answers a post that carries it at `POST /comments/{id}/direct-replies`. */
  direct_session_id: z.string().nullish(),
  /** The broadcast a copy was made from; null on every other comment, and absent from a Dispatch
   *  older than the field. A frame is untrusted, so a reader uses it only to rule a take out. */
  broadcast_id: z.string().nullish(),
  author: ActorSchema,
  body: z.string(),
  anchor: AnchorSchema.nullable(),
  reply_to: z.string().nullable(),
  /** The comment this reply answers: the one the write named, where `reply_to` is the head of
   *  the thread the write climbed to. The two are the same on a reply to a thread's root; a
   *  reply that names an ask alone carries neither, as no comment that is not a reply does.
   *  Absent from a Dispatch older than the field. A conversation nests a reply under it. */
  answers: z.string().nullish(),
  ask_id: z.string().nullable(),
  /** On a reply to an open ask, who holds the turn after it; null under a closed ask (nothing is
   *  waiting) and on every other comment. A human's reply is always `agent`; a session's is
   *  `human` unless posted as a progress note. */
  turn: z.enum(ASK_TURNS).nullable(),
  resolved: z.boolean(),
  resolved_by: ActorSchema.nullable(),
  resolved_at: z.string().nullable(),
  edited_at: z.string().nullable(),
  /** When the comment's author deleted it, and who they are: the body is cleared and every read
   *  of the comment gives the mark and no body. Null on every comment that stands. */
  deleted_at: z.string().nullable(),
  deleted_by: ActorSchema.nullable(),
  suggestion: SuggestionSchema.nullable(),
  created_at: z.string(),
  mentions: z.array(WrittenCommentMentionSchema),
  deliveries: z.array(WrittenCommentDeliverySchema),
  /** The block this reply answers (`reply_to_block`): a block of the comment `reply_to` names,
   *  or, with `ask_id`, a part of that ask; null on every other comment, and absent from a
   *  Dispatch older than the field. */
  reply_block: WrittenReplyBlockSchema.nullable().optional(),
};

export const CommentSchema = z.strictObject(commentFields).readonly();

/**
 * The payload of every `comment.*` event. It is the comment row as it stood when the event was
 * written, and events are retained verbatim, so the row's later additions are optional here:
 * `mentions` and `deliveries` were added on 2026-09-18 (#1188), and every comment event recorded
 * before that day carries neither; `deleted_at` and `deleted_by` were added by the post
 * corrections, and every comment event recorded before them carries neither. A read row
 * (`Comment`) always has all four. The read of an edited comment's event gives `edited_at` as the
 * comment reads now, the time its author last replaced the body, beside the body the event
 * recorded (`attachPostMarks` in `api/events.go`). `thread_logins` (the comment's ask, else its
 * root) is carried by `comment.created`, `comment.answered`, `comment.edited` and
 * `comment.deleted`.
 */
export const commentEventPayloadFields = {
  ...commentFields,
  mentions: z.array(WrittenCommentMentionSchema).optional(),
  deliveries: z.array(WrittenCommentDeliverySchema).optional(),
  /** The comment's body, and a suggestion's replacement text with it. Every comment row has
   *  both, but a deleted comment's events carry neither: the read of the event takes `body`,
   *  `body_truncated` and `suggestion` out of the payload (`attachPostMarks` in
   *  `api/events.go`), so both are optional here. */
  body: commentFields.body.optional(),
  suggestion: commentFields.suggestion.optional(),
  /** When the comment's author deleted it, and who they are; both null on a comment nobody
   *  deleted, and absent on every event written before the post corrections. The read of a deleted
   *  comment's event stamps these two where the body was. */
  deleted_at: commentFields.deleted_at.optional(),
  deleted_by: commentFields.deleted_by.optional(),
  artifact_name: z.string(),
  /** The document owner for an artifact comment, including direct author routes. */
  project_key: z.string().optional(),
  artifact_slug: z.string().optional(),
  /** The question text of the ask this comment replies to (Comment.ask_id); empty otherwise. */
  ask_question: z.string().optional(),
  /** The state of that ask when the comment was posted. A human reply while it is still `open`
   *  is a request for clarification: the asker answers in the thread or rewords the question. */
  ask_state: askFields.state.optional(),
  /** The open ask's `waiting_on` once this comment is its newest reply, so a stream consumer can
   *  move the ask between "waiting on you" and "waiting on the agent" without re-reading it.
   *  Absent when the comment does not reply to an open ask. */
  ask_waiting_on: z.enum(ASK_TURNS).optional(),
  /** The sessions that own the ask this comment replies in, read when the comment was written:
   *  the ask's author when a session wrote it, then each session that follows it, ordered by its
   *  follow time and then session id, then the replying session when neither of those names it,
   *  each once. Every copy of the event carries the same list, so a reader that knows its own
   *  session tells from it whether the reply is on that session's own ask. `[]` when no session
   *  owns the ask. Carried by `comment.created` alone; absent on a comment outside an ask's thread
   *  and from a Dispatch older than the field. */
  ask_sessions: z.array(z.string()).optional(),
  /** The id of the root comment of the thread the comment replies in, which its `reply_to` names
   *  too. Carried by `comment.created`, the `comment.answered` a delivery callback appends,
   *  `comment.edited` and `comment.deleted`, so a reader routes a correction as it routes the
   *  post; absent on a root comment, on a reply to an ask and on every other comment event. */
  thread_root_id: z.string().optional(),
  /** Carried by `comment.deleted` alone, of a comment whose accepted suggestion named a document
   *  version after the comment's body: that version as the delete renamed it - its document, its
   *  number, and the name (`summary`) every read of the document's versions now gives it, which
   *  quotes the suggestion's quote and replacement, the document's own text since the accept, and
   *  none of the comment's body. A reader holding the document's versions gives that version this
   *  name. Absent on every other comment event, on a delete that renamed no version, and from a
   *  Dispatch older than the field. */
  renamed_version: z
    .strictObject({
      artifact_id: z.string(),
      number: z.number().int().positive(),
      summary: z.string(),
    })
    .readonly()
    .optional(),
  ...referenceChangesFields,
  ...threadLoginsFields,
  ...carriedBodyFields,
};

export const WrittenCommentEventPayloadSchema = z
  .strictObject(commentEventPayloadFields)
  .readonly();

export type CommentEventPayload = z.output<typeof WrittenCommentEventPayloadSchema>;

/**
 * What a reader of the bus makes of a `comment.*` payload: the fields Dispatch clients are known
 * to read, each optional because an event retained from before a field existed carries none, and
 * the author's `kind` an open string.
 *
 * Bus frames are untrusted and this schema declares only the fields Dispatch clients are known to
 * read today, but the wire payload always carries every field the server model has.
 * `.passthrough()` keeps a field this schema hasn't caught up to riding along instead of silently
 * vanishing when a consumer that reads it is added later, as `ask_waiting_on` and `turn` would
 * vanish from a `comment.created` reply with no test to catch it.
 */
export const CommentEventPayloadSchema = z
  .object({
    id: commentFields.id.optional(),
    /** The project document the comment is on, null on an issue comment: with `anchor`'s
     *  `artifact_id` and the issue key, what tells a comment on a document from one on an issue. */
    artifact_id: commentFields.artifact_id,
    direct_session_id: commentFields.direct_session_id,
    broadcast_id: commentFields.broadcast_id,
    artifact_name: commentEventPayloadFields.artifact_name.optional(),
    project_key: commentEventPayloadFields.project_key,
    artifact_slug: commentEventPayloadFields.artifact_slug,
    body: commentFields.body.optional(),
    reply_to: commentFields.reply_to.optional(),
    ask_id: commentFields.ask_id.optional(),
    ask_question: commentEventPayloadFields.ask_question,
    ask_state: commentEventPayloadFields.ask_state,
    ask_waiting_on: commentEventPayloadFields.ask_waiting_on,
    /** Whose ask the reply is on, as `commentEventPayloadFields.ask_sessions` says. A stand-in
     *  (`payload_omitted`) keeps it whole, whatever its size. */
    ask_sessions: commentEventPayloadFields.ask_sessions,
    turn: commentFields.turn.optional(),
    anchor: z
      .object({
        artifact_id: anchorFields.artifact_id.optional(),
        block_id: anchorFields.block_id.optional(),
        mark_id: anchorFields.mark_id.optional(),
        orphaned: anchorFields.orphaned.optional(),
        quote: anchorFields.quote.optional(),
        version: anchorFields.version.optional(),
      })
      .nullish(),
    suggestion: z.object({ replace_with: suggestionFields.replace_with.optional() }).nullish(),
    author: InboundActorSchema.optional(),
    created_at: commentFields.created_at.optional(),
    // The mark of a post its author deleted: null on a live post, absent on every event written
    // before the post corrections, and set on each event of a deleted one, whose body the read
    // of the event takes out of the payload.
    deleted_at: commentFields.deleted_at.optional(),
    deleted_by: InboundActorSchema.nullish(),
    mentions: z.array(CommentMentionSchema).optional(),
    deliveries: z.array(CommentDeliverySchema).optional(),
    reply_block: ReplyBlockSchema.nullish(),
    thread_logins: threadLoginsFields.thread_logins,
    body_truncated: carriedBodyFields.body_truncated,
    payload_omitted: carriedBodyFields.payload_omitted,
  })
  .passthrough();

/** The durable result of one mention-delivery attempt in the issue event log. */
export const CommentDeliveryEventPayloadSchema = z
  .strictObject({
    comment_id: z.string(),
    /** The ask whose thread holds the comment, so a consumer keyed on the ask sees a receipt
     *  that changes the thread it renders; null when the comment belongs to no ask, and absent
     *  on a receipt a server older than the field wrote. */
    ask_id: z.string().nullable().optional(),
    target: z.string(),
    attempt: z.number().int().positive(),
    delivery: z.enum(DELIVERY_CAPABILITIES),
    session_id: z.string().nullable(),
    /** A receipt is only ever appended with a settled outcome: the sender that records it holds
     *  the attempt's claim, and both reply handlers settle the row in the statement that appends
     *  theirs. The attempt row itself reads `pending` between its commit and that outcome. */
    state: z.enum(SETTLED_DELIVERY_STATES),
    /** The stream already held this message: an earlier attempt landed, so this one is recognised
     *  as a repeat and not handed to the mentioned session again
     *  (`DELIVERY_DUPLICATE_WINDOW_MS`). Absent means false. */
    duplicate: z.boolean().optional(),
    error: z.string().optional(),
    reply_id: z.string().nullable(),
    /** The session of the direct conversation the comment is a post of; absent on a receipt of an
     *  issue's or a document's comment, and on one a server older than the field wrote. */
    direct_session_id: z.string().optional(),
  })
  .readonly();

export type CommentDeliveryEventPayload = z.output<typeof CommentDeliveryEventPayloadSchema>;

/** `comment.accepted`: the session an attempt of a direct post went to took the post as its
 *  user's own turn. It is never a second `comment.delivery` receipt; the send still appends its
 *  own. `direct_session_id` is the conversation's session, which owns the event. */
export const CommentAcceptedEventPayloadSchema = z
  .strictObject({
    comment_id: z.string(),
    attempt: z.number().int().positive(),
    session_id: z.string(),
    accepted_as: z.literal("user_turn"),
    target: z.string(),
    direct_session_id: z.string().optional(),
  })
  .readonly();

export type CommentAcceptedEventPayload = z.output<typeof CommentAcceptedEventPayloadSchema>;

/** `comment.withdrawn`: a stop removed the post from one session's queue, on its latest attempt
 *  to that session. `direct_session_id` is absent on an issue's or a document's comment. */
export const CommentWithdrawnEventPayloadSchema = z
  .strictObject({
    comment_id: z.string(),
    attempt: z.number().int().positive(),
    session_id: z.string(),
    target: z.string(),
    turn_id: z.string(),
    direct_session_id: z.string().optional(),
  })
  .readonly();

export type CommentWithdrawnEventPayload = z.output<typeof CommentWithdrawnEventPayloadSchema>;

// ThreadFollowerEventPayload is the wire payload of thread.follower_added and
// thread.follower_removed: which session joined or left which comment thread, and who did it.
// comment_id is the thread's root comment, whichever comment of the thread the request named.
// Each event also reaches the named session's own topic directly, unless that session is the
// actor.
export const threadFollowerEventPayloadFields = {
  comment_id: z.string(),
  session_id: z.string(),
  by: ActorSchema,
};

export const WrittenThreadFollowerEventPayloadSchema = z
  .strictObject(threadFollowerEventPayloadFields)
  .readonly();

export type ThreadFollowerEventPayload = z.output<typeof WrittenThreadFollowerEventPayloadSchema>;

export const ThreadFollowerEventPayloadSchema = z.object({
  comment_id: threadFollowerEventPayloadFields.comment_id.optional(),
  session_id: threadFollowerEventPayloadFields.session_id.optional(),
  by: InboundBySchema.optional(),
});
