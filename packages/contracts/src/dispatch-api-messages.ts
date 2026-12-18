import { z } from "zod";
import {
  DELIVERY_ATTEMPT_STATES,
  DELIVERY_CAPABILITIES,
  SETTLED_DELIVERY_STATES,
} from "./dispatch-api-constants";
import { ActorSchema, InboundActorSchema, readReason } from "./dispatch-api-core";
import {
  carriedBodyFields,
  ReplyBlockSchema,
  referenceChangesFields,
  threadLoginsFields,
  WrittenReplyBlockSchema,
} from "./dispatch-api-refs";

/**
 * The message: what one session or person sends another, how each send was delivered, the
 * broadcast that groups many sends into one, and the payloads of every `message.*` event.
 */

/** Why an attempt is held. `awaiting_take` is an attempt that waits behind no undecided input and
 *  no unsaved record, only for its own take or the save of its row, such as one queued behind its
 *  session's running turn: while its session lives it shows only the waiting line, and it is no
 *  session's held reason. */
export const DeliveryHeldReasonSchema = z.enum([
  "record_unsaved",
  "behind_undecided",
  "undecided_input",
  "awaiting_take",
]);
export type DeliveryHeldReason = z.output<typeof DeliveryHeldReasonSchema>;

/** Why a session's error reply says what it does (`reason` on the reply, `reply_reason` on the
 *  attempt): `transcript_unread`, whether the session has the message cannot be told, which ends
 *  only the session's wait, so the attempt keeps its state, its expiry and its held report. */
export const DeliveryReplyReasonSchema = z.enum(["transcript_unread"]);
export type DeliveryReplyReason = z.output<typeof DeliveryReplyReasonSchema>;

/** Whether the accepting session records its handoff of a Send, and has (`handoff`). */
export const DeliveryHandoffSchema = z.enum(["pending", "recorded"]);
export type DeliveryHandoff = z.output<typeof DeliveryHandoffSchema>;

/** Why a session reports a take whose transcript record is missing (`DeliveryTakeSchema`). */
export const DeliveryTakeReasonSchema = z.enum(["row_unsaved", "turn_incomplete"]);

/** What a take's turn records of its tool requests (`DeliveryTakeSchema`). */
export const DeliveryTakeToolRecordSchema = z.enum(["named", "none", "unknown"]);

/** A session's report of a take whose transcript record is missing: Claude Code took the Send,
 *  proved by evidence other than its row. `row_unsaved` is a take whose row is not saved yet;
 *  `turn_incomplete` a take a restart found with its turn incomplete, with the tool requests its
 *  output records name (`tools`, `tool_record` `named`), none recorded where a capture that
 *  started before the handoff recorded no response after it (`none`), or tools it could not
 *  record (`unknown`); `turn_ended` is a turn that reached its own result with no Stop's
 *  interrupt aborting it, and `history_lost` one whose rows the restarted session's history
 *  lacks. A reason or tool record the reader does not know reads as `UNKNOWN_REASON`. */
export const DeliveryTakeSchema = z.object({
  reason: readReason(DeliveryTakeReasonSchema),
  tools: z.array(z.string()).optional(),
  tool_record: readReason(DeliveryTakeToolRecordSchema).optional(),
  turn_ended: z.boolean().optional(),
  history_lost: z.boolean().optional(),
});

export const messageDeliveryFields = {
  message_id: z.string(),
  attempt: z.number().int().positive(),
  delivery: z.enum(DELIVERY_CAPABILITIES),
  session_id: z.string(),
  envelope_id: z.string().nullable(),
  /**
   * The stream already held this message when the attempt was sent: an earlier attempt landed,
   * so this one is recognised as a repeat and not handed to the recipient again
   * (`DELIVERY_DUPLICATE_WINDOW_MS` states where, and the limits). The attempt is still `sent` -
   * it reached the listener - but `envelope_id` is null, because the stream discarded the
   * envelope this send minted. Absent on a row written before the field existed, which reads as
   * false.
   */
  duplicate: z.boolean().optional(),
  /**
   * What became of this attempt (`DeliveryAttemptState`). `pending` is an attempt Dispatch has
   * committed but not yet sent, or whose send it never learned the outcome of: the row is
   * written before the listener call and settled by a second transaction after it, so no Envoy
   * send holds a database connection. A retry resumes a pending attempt no live sender still
   * holds, under its original idempotency key, so the listener deduplicates a send that did
   * land.
   */
  state: z.enum(DELIVERY_ATTEMPT_STATES),
  error: z.string().nullable(),
  reply_id: z.string().nullable(),
  created_at: z.string(),
  /**
   * Whoever's send opened the attempt: the person who wrote or retried the message, or the session
   * a bearer's retry named. A resume keeps it. Null on an attempt written before Dispatch recorded
   * it, and absent from a Dispatch older than the field.
   */
  requested_by: ActorSchema.nullable().optional(),
  /**
   * The session reserved this attempt as its user's turn, and when. At most one attempt of
   * a message is accepted. Null on other attempts and absent from older servers.
   * An accept without receipt metadata, which a plugin built before write receipts sends, means
   * delivered once accepted, unless the session reports the attempt held (`held_reason`) or
   * answers that it cannot tell (`reply_reason`). A receipt-aware accept needs a native write
   * receipt or a stored reply before acceptance alone means delivered.
   */
  accepted_as: z.literal("user_turn").nullable().optional(),
  accepted_at: z.string().nullable().optional(),
  /** Absent on legacy accepts. Acceptance reserves the attempt; only a native write confirms it.
   *  Unconfirmed records that the session went away without a write receipt or stored reply.
   *  Taken is a take whose transcript record is missing (`taken`), which a written receipt
   *  replaces. A later reply, host failure or withdrawal changes its own outcome fields, not
   *  this evidence. */
  write_receipt: z.enum(["pending", "written", "unconfirmed", "taken"]).nullable().optional(),
  written_at: z.string().nullable().optional(),
  /** What the session knows of its take where `write_receipt` is `taken`
   *  (`DeliveryTakeSchema`). Absent otherwise, and from a Dispatch older than the field. */
  taken: DeliveryTakeSchema.nullable().optional(),
  /** Whether the accepting session records its handoff of the Send (`pending`) and has
   *  recorded it (`recorded`, at `handed_over_at`). Absent for a session that records none, and
   *  from a Dispatch older than the field. A recorded handoff whose session is gone reads as
   *  handed over and not yet known; a pending one as holding no record of a handoff. */
  handoff: readReason(DeliveryHandoffSchema).nullable().optional(),
  handed_over_at: z.string().nullable().optional(),
  /** When Dispatch itself failed this attempt because its session was gone with neither a native
   *  write receipt nor a stored reply. A host failure, stored reply or native write receipt stored
   *  later clears it, so a failed attempt without it is the host's own outcome. Absent when no
   *  expiry stands, and from older servers. */
  write_receipt_expired_at: z.string().nullable().optional(),
  /** When a stop removed this message from the attempt's session queue. An absent field or `null`
   *  means the attempt was not withdrawn. */
  withdrawn_at: z.string().nullable().optional(),
  /** A reason the reader does not know reads as `UNKNOWN_REASON` (`readReason`). */
  held_reason: readReason(DeliveryHeldReasonSchema).nullable().optional(),
  held_at: z.string().nullable().optional(),
  /** The reason of the session's error reply (`DeliveryReplyReasonSchema`), or `UNKNOWN_REASON`
   *  for one the reader does not know. Absent on every other attempt, and from a Dispatch older
   *  than the field, which settles that reply failed. */
  reply_reason: readReason(DeliveryReplyReasonSchema).optional(),
};

export const MessageDeliverySchema = z.strictObject(messageDeliveryFields).readonly();

export const messageFields = {
  id: z.string(),
  issue_key: z.string().nullable(),
  author: ActorSchema,
  body: z.string(),
  target: z.string().nullable(),
  in_reply_to: z.string().nullable(),
  /**
   * The broadcast this message is one recipient's copy of; null for every other message, and
   * absent from a Dispatch older than the field.
   */
  broadcast_id: z.string().nullable().optional(),
  deliveries: z.array(MessageDeliverySchema),
  created_at: z.string(),
  /** When the author last replaced the body, null on a message nobody edited; only an issue
   *  message can be edited. */
  edited_at: z.string().nullable(),
  /** When the message's author deleted it, and who they are: the body is cleared and every read
   *  of the message gives the mark and no body. Null on every message that stands. */
  deleted_at: z.string().nullable(),
  deleted_by: ActorSchema.nullable(),
  /** The block of the message this reply answers (`in_reply_to_block`); null on every other
   *  message, and absent from a Dispatch older than the field. */
  reply_block: WrittenReplyBlockSchema.nullable().optional(),
};

export const MessageSchema = z.strictObject(messageFields).readonly();

/** The message row the bus payload carries is the route table's own `Message`: the edit and the
 *  delete of a message answer that row, so the document declares it beside `MessageWithTrees`
 *  and nothing here spells it a second time. */

/** `thread_logins` is carried by `message.created`, `message.answered`, `message.edited` and
 *  `message.deleted`: on an issue message the logins with a Replies row on its thread root (up
 *  `in_reply_to`), and on a direct (issue-less) conversation's message, which keeps no Replies
 *  row, the thread root author's login, the one Inbox that conversation's Agent row sits in (`[]`
 *  when no person opened it). */
export const messageEventPayloadFields = {
  ...messageFields,
  /** The message's body. Every message row has one, but a deleted message's events carry none:
   *  the read of the event takes `body` and `body_truncated` out of the payload
   *  (`attachPostMarks` in `api/events.go`), so it is optional here. */
  body: messageFields.body.optional(),
  /** When the message's author last replaced its body, and when they deleted it with who they
   *  are. Events are retained verbatim and the three fields were added by the post corrections,
   *  so every message event written before them carries none; a read row (`Message`) always has
   *  all three. The read of an edited message's event gives `edited_at` as the message reads
   *  now, the time of its last edit, beside the body the event recorded, and the read of a
   *  deleted message's event stamps the two delete marks where the body was. */
  edited_at: messageFields.edited_at.optional(),
  deleted_at: messageFields.deleted_at.optional(),
  deleted_by: messageFields.deleted_by.optional(),
  /** First 160 characters of the reply target's body, or of the block it names (`reply_block`);
   *  empty otherwise. Absent on a reply's `message.deleted`: a delete event carries no text of
   *  another post. */
  reply_body: z.string().optional(),
  /** The target of a reply's thread root: the conversation the reply lands in, for a consumer
   *  that groups a thread under its root. A session replying to a message aimed at that
   *  session inherits no target of its own, so its `target` names no conversation. Absent on a
   *  root message, whose `target` already names one, and under an untargeted thread. It is the
   *  root's `target` column verbatim, so it is whatever a target may be - `session:<id>` or
   *  the `role:<role>` route the thread was aimed at - and never resolved to a session. */
  thread_target: z.string().optional(),
  ...referenceChangesFields,
  ...threadLoginsFields,
  ...carriedBodyFields,
};

export const WrittenMessageEventPayloadSchema = z
  .strictObject(messageEventPayloadFields)
  .readonly();

export type MessageEventPayload = z.output<typeof WrittenMessageEventPayloadSchema>;

export const MessageEventPayloadSchema = z.object({
  id: messageFields.id.optional(),
  body: messageFields.body.optional(),
  target: messageFields.target.optional(),
  in_reply_to: messageFields.in_reply_to.optional(),
  reply_body: messageEventPayloadFields.reply_body,
  thread_target: messageEventPayloadFields.thread_target,
  // The marks of an edited and of a deleted message: this schema strips a field it does not
  // declare, so an edited message's event loses the time of its edit without these three.
  edited_at: messageFields.edited_at.optional(),
  deleted_at: messageFields.deleted_at.optional(),
  deleted_by: InboundActorSchema.nullish(),
  author: InboundActorSchema.optional(),
  reply_block: ReplyBlockSchema.nullish(),
  thread_logins: threadLoginsFields.thread_logins,
  body_truncated: carriedBodyFields.body_truncated,
  payload_omitted: carriedBodyFields.payload_omitted,
});

export const messageDeliveryEventPayloadFields = {
  message_id: z.string(),
  attempt: z.number().int().positive(),
  delivery: z.enum(DELIVERY_CAPABILITIES),
  session_id: z.string(),
  target: z.string().optional(),
  title: z.string(),
  state: z.enum(SETTLED_DELIVERY_STATES),
  /** The stream already held this message: an earlier attempt landed, so this one is recognised as
   *  a repeat and not handed to the recipient again (`DELIVERY_DUPLICATE_WINDOW_MS`). Absent means
   *  false. */
  duplicate: z.boolean().optional(),
  error: z.string().optional(),
  write_receipt: messageDeliveryFields.write_receipt,
  written_at: messageDeliveryFields.written_at,
  taken: messageDeliveryFields.taken,
  handoff: DeliveryHandoffSchema.nullable().optional(),
  handed_over_at: messageDeliveryFields.handed_over_at,
  write_receipt_expired_at: messageDeliveryFields.write_receipt_expired_at,
  // What Dispatch writes holds only the known reasons; its readers take any other.
  held_reason: DeliveryHeldReasonSchema.nullable().optional(),
  held_at: messageDeliveryFields.held_at,
  reply_reason: DeliveryReplyReasonSchema.optional(),
};

export const WrittenMessageDeliveryEventPayloadSchema = z
  .strictObject(messageDeliveryEventPayloadFields)
  .readonly();

export type MessageDeliveryEventPayload = z.output<typeof WrittenMessageDeliveryEventPayloadSchema>;

/** What a reader of the bus makes of a `message.delivery` receipt: every field optional. A
 *  stripping object: without `duplicate` declared the flag is dropped from every agent-bound
 *  `message.delivery` frame. */
export const MessageDeliveryEventPayloadSchema = z.object({
  message_id: messageDeliveryEventPayloadFields.message_id.optional(),
  attempt: messageDeliveryEventPayloadFields.attempt.optional(),
  delivery: messageDeliveryEventPayloadFields.delivery.optional(),
  session_id: messageDeliveryEventPayloadFields.session_id.optional(),
  target: messageDeliveryEventPayloadFields.target,
  title: messageDeliveryEventPayloadFields.title.optional(),
  state: messageDeliveryEventPayloadFields.state.optional(),
  duplicate: messageDeliveryEventPayloadFields.duplicate,
  error: messageDeliveryEventPayloadFields.error,
  write_receipt: messageDeliveryFields.write_receipt,
  written_at: messageDeliveryFields.written_at,
  taken: messageDeliveryFields.taken,
  handoff: messageDeliveryFields.handoff,
  handed_over_at: messageDeliveryFields.handed_over_at,
  write_receipt_expired_at: messageDeliveryFields.write_receipt_expired_at,
  held_reason: messageDeliveryFields.held_reason,
  held_at: messageDeliveryFields.held_at,
  reply_reason: messageDeliveryFields.reply_reason,
});

/** `message.accepted`: the session an attempt went to took the message as its user's own turn.
 *  It is never a second `message.delivery` receipt; the send still appends its own. `target` is
 *  the message's own, `session:<recipient>` for a direct message. */
export const MessageAcceptedEventPayloadSchema = z
  .strictObject({
    message_id: z.string(),
    attempt: z.number().int().positive(),
    session_id: z.string(),
    accepted_as: z.literal("user_turn"),
    target: z.string(),
  })
  .readonly();

export type MessageAcceptedEventPayload = z.output<typeof MessageAcceptedEventPayloadSchema>;

/** `message.withdrawn`: a stop removed the message from one session's queue. */
export const MessageWithdrawnEventPayloadSchema = z
  .strictObject({
    message_id: z.string(),
    attempt: z.number().int().positive(),
    session_id: z.string(),
    target: z.string(),
    turn_id: z.string(),
  })
  .readonly();

export type MessageWithdrawnEventPayload = z.output<typeof MessageWithdrawnEventPayloadSchema>;
