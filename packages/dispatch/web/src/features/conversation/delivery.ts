import type { Message, MessageDelivery, MessageDeliveryMode } from "@legion/contracts";
import { MOVED_ACCEPTED_SEND_REPLY } from "@legion/contracts/agent-stream";
import {
  DELIVERY_ATTEMPT_STATES,
  DELIVERY_CAPABILITIES,
  type DeliveryAttemptState,
  POSSIBLY_DELIVERED_CAUSES,
} from "@legion/contracts/dispatch-api-constants";
import {
  DELIVERY_DUPLICATE_WINDOW_HOURS,
  DELIVERY_DUPLICATE_WINDOW_MS,
} from "@legion/contracts/dispatch-api-limits";

import type { AgentPart } from "../refs/AgentName";
import { sessionOfAddress } from "../refs/party-mention";
import type { PostDeletion } from "../refs/post-marks";

/**
 * Each delivery mode as a person reads it, the one mapping every surface names a mode with: the
 * conversation composer's picker, the Agents list's card headlines and attempt lines, the
 * mention composer's warning, the broadcast's exclusions and the issue event feed all say what the
 * composer said. Send is Enter at the session's terminal, the wire's `steer`.
 */
export const MODE_LABELS: Record<MessageDeliveryMode, string> = {
  aside: "Aside",
  btw: "BTW",
  steer: "Send",
};

/** A delivery mode as Dispatch stored it on an attempt or a broadcast, as a person reads it: its
 *  mode's label, or the string as it was written when this dashboard knows no such mode. */
export function capabilityLabel(capability: string): string {
  const mode = deliveryMode(capability);
  return mode === undefined ? capability : MODE_LABELS[mode];
}

/** `value` as a delivery mode, or `undefined` where this dashboard knows no such mode: a mode
 *  reaches the browser as the string the route table declares, and `DELIVERY_CAPABILITIES` is the
 *  closed list that string is one of. Every surface that needs the mode itself narrows here. */
export function deliveryMode(value: string): MessageDeliveryMode | undefined {
  return DELIVERY_CAPABILITIES.find((known) => known === value);
}

/**
 * The delivery modes among the capabilities a session lists, in list order and each once. A list
 * can also hold capabilities that are no mode this Dispatch knows - a newer plugin's, say - so an
 * empty list is not the only list that takes no message: whether a session takes messages is
 * whether this is empty, never whether its list is. Every surface that decides it reads it here.
 */
export function deliveryModesOf(capabilities: readonly string[]): MessageDeliveryMode[] {
  const modes: MessageDeliveryMode[] = [];
  for (const capability of capabilities) {
    const mode = deliveryMode(capability);
    if (mode !== undefined && !modes.includes(mode)) modes.push(mode);
  }
  return modes;
}

/** What joins the titles of the sessions a line of the composer names, as `noDeliveryReasons` and
 *  the mention composer's delivery notices list them. */
export const TITLES_JOINER = " and ";

/** The words of `noDeliveryReasons`: the cause of a list that holds nothing (`unlisted`), and the
 *  cause of a list whose every capability is unknown here (`unknown`), around the sessions it is
 *  true of, named by their titles, by `it` or by `they`, with its verb in one or many. */
export const NO_DELIVERY_WORDS = {
  unknown: {
    after: {
      many: " list is a delivery mode this Dispatch knows.",
      one: " lists is a delivery mode this Dispatch knows.",
    },
    before: "None of the capabilities ",
    it: "it",
    they: "they",
  },
  unlisted: "A session advertises none while its plugin cannot reach its conversation.",
} as const;

/**
 * Why sessions whose capabilities hold no delivery mode (`deliveryModesOf`) take no message: the
 * sentences that follow a warning naming them. An empty list is not the only list that takes no
 * message, and the two have different causes, so each cause is said once, of the sessions it is
 * true of: a session lists nothing while its plugin cannot reach its conversation, and a list whose
 * every capability is unknown here says nothing of that. The second names its sessions only beside
 * sessions the first is about; on its own, `it` or `they` already reads as the sessions warned of.
 * The live view, the Inbox and the mention composer all say it from here, so they cannot differ.
 */
export function noDeliveryReasons(
  sessions: readonly { readonly capabilities: readonly string[]; readonly title: string }[]
): string {
  const listing = sessions.filter((session) => session.capabilities.length > 0);
  const reasons: string[] = [];
  if (listing.length < sessions.length) {
    reasons.push(NO_DELIVERY_WORDS.unlisted);
  }
  if (listing.length > 0) {
    const { unknown } = NO_DELIVERY_WORDS;
    const subject =
      listing.length < sessions.length
        ? listing.map((session) => session.title).join(TITLES_JOINER)
        : listing.length > 1
          ? unknown.they
          : unknown.it;
    reasons.push(
      `${unknown.before}${subject}${listing.length > 1 ? unknown.after.many : unknown.after.one}`
    );
  }
  return reasons.join(" ");
}

/** What the live view and the Inbox say of a listed session whose capabilities hold no delivery
 *  mode (`deliveryModesOf`): a message sent to it records a failed attempt, and why it takes none
 *  (`noDeliveryReasons`). Undefined for a list that holds a mode, so no surface can say it of a
 *  session that takes messages. */
export function noDeliveryLine(capabilities: readonly string[]): string | undefined {
  if (deliveryModesOf(capabilities).length > 0) return undefined;
  return `This session advertises no delivery mode, so a message sent here records a failed attempt. ${noDeliveryReasons([{ capabilities, title: "This session" }])}`;
}

/** `value` as an attempt's state. Dispatch writes one of the four `DELIVERY_ATTEMPT_STATES` the
 *  route table carries as a plain string, and each is kept as it is: a queued attempt is its own
 *  state, which no surface may draw as sent (INFRA-626). One this build does not know reads as
 *  `sent`, which is what every surface already showed for it - each tests for the states it
 *  knows, and draws anything else as sent. */
export function deliveryOutcomeState(value: string): DeliveryOutcome["state"] {
  return DELIVERY_ATTEMPT_STATES.find((known) => known === value) ?? "sent";
}

/**
 * The mode a message with no `/aside ` or `/btw ` command goes in when it answers no thread, from
 * the capabilities of each live session it addresses: Send when every one of them advertises it,
 * else Aside when every one of them advertises that - so a plain message to a session that takes
 * only Aside is an Aside rather than a Send recorded as failed. A session whose list holds no
 * delivery mode (`deliveryModesOf`) - an empty list, or one of capabilities this Dispatch knows no
 * mode for - takes none, so it does not decide the mode for the rest. BTW is never picked for the
 * reader: it answers in a side turn that leaves the conversation as it was, which a plain message
 * does not ask for. Otherwise, or with nobody live to ask, it is a Send, which the composer then
 * warns about.
 */
export function plainDelivery(capabilities: readonly (readonly string[])[]): MessageDeliveryMode {
  const taking = capabilities.filter((list) => deliveryModesOf(list).length > 0);
  const everyone = (mode: MessageDeliveryMode) => taking.every((list) => list.includes(mode));
  return taking.length > 0 && !everyone("steer") && everyone("aside") ? "aside" : "steer";
}

/**
 * The mode a broadcast goes in until its sender picks one, from the capabilities of each live
 * session selected: BTW, the broadcast's own default, when every one of them advertises it, else
 * Aside when every one advertises that - so a selection that holds a session taking only Aside
 * reaches it rather than leaving it out. A session whose list holds no delivery mode
 * (`deliveryModesOf`), an empty list included, takes none and does not decide it. Otherwise, or
 * with nobody live, it is BTW, and the composer names who that leaves out.
 */
export function broadcastDelivery(
  capabilities: readonly (readonly string[])[]
): MessageDeliveryMode {
  const taking = capabilities.filter((list) => deliveryModesOf(list).length > 0);
  const everyone = (mode: MessageDeliveryMode) => taking.every((list) => list.includes(mode));
  return taking.length > 0 && !everyone("btw") && everyone("aside") ? "aside" : "btw";
}

/**
 * The one rule every delivery surface applies, so the dashboard cannot promise on one card what
 * it contradicts on another. Four surfaces render a delivery attempt — the targeted-message
 * card, the comment thread's "Mention deliveries" list, the issue event feed, and the broadcast
 * page's row for a send nobody is carrying — and each of them asks these functions rather than
 * spelling the condition or the sentence again. What the promise rests on is stated once, on
 * `DELIVERY_DUPLICATE_WINDOW_MS` in `@legion/contracts`.
 */

/** The shape every delivery attempt shares, whatever its row type spells the fields. */
export interface DeliveryOutcome {
  readonly state: DeliveryAttemptState;
  /** ISO-8601, as both `MessageDelivery.created_at` and `CommentDelivery.created_at` carry it. */
  readonly createdAt: string;
  readonly duplicate?: boolean;
  readonly error?: MessageDelivery["error"];
  readonly acceptedAs?: MessageDelivery["accepted_as"];
  readonly writeReceipt?: MessageDelivery["write_receipt"];
  /** When Dispatch itself failed the attempt because its session was gone with neither a native
   *  write receipt nor a stored reply. Absent on every other attempt, and once a host failure, a
   *  stored reply or a positive receipt has replaced that outcome. */
  readonly writeReceiptExpiredAt?: MessageDelivery["write_receipt_expired_at"];
  /** Whether a legacy attempt's envelope records the session's own error reply.
   *  Receipt-aware failures cannot identify whether the host or the listener wrote them. */
  readonly answeredWithError?: boolean;
  readonly replyId?: MessageDelivery["reply_id"];
  readonly withdrawnAt?: MessageDelivery["withdrawn_at"];
  readonly heldReason?: MessageDelivery["held_reason"];
  /** The reason of the session's error reply (`reply_reason`): `transcript_unread`, whether the
   *  session has the message cannot be told. */
  readonly replyReason?: MessageDelivery["reply_reason"];
  /** Whether the accepting session records its handoff of the Send (`pending`) and has
   *  (`recorded`). Absent for a session that records none. */
  readonly handoff?: MessageDelivery["handoff"];
  /** The session's report of a take whose transcript record is missing, where `writeReceipt` is
   *  `taken`. */
  readonly taken?: MessageDelivery["taken"];
  readonly sessionGone?: boolean;
}

/** Legacy failed rows use the envelope-based error interpretation for outcomes and retry guidance.
 *  Receipt-aware failures do not identify their writer: an old listener can fail an accepted
 *  attempt too. */
export function rowAnsweredWithError(row: {
  readonly state: string;
  readonly envelope_id: string | null;
  readonly write_receipt?: MessageDelivery["write_receipt"];
}): boolean {
  return row.state === "failed" && row.envelope_id !== null && row.write_receipt == null;
}

/** A message's delivery attempt as the delivery rules read it (`attemptOutcome`, `isSafeRetry`,
 *  `failureGuidance`): how it stands, its receipt evidence and the error stored on it. Every
 *  surface that draws a message's attempts maps the row here, so each reads the same facts. */
export function deliveryOutcome(
  row: MessageDelivery
): DeliveryOutcome & Pick<MessageDelivery, "error"> {
  return {
    // Acceptance reserves the message; only its receipt or stored reply proves delivery.
    acceptedAs: row.accepted_as,
    answeredWithError: rowAnsweredWithError(row),
    createdAt: row.created_at,
    duplicate: row.duplicate,
    error: row.error,
    handoff: row.handoff,
    heldReason: row.held_reason,
    replyId: row.reply_id,
    replyReason: row.reply_reason,
    state: deliveryOutcomeState(row.state),
    taken: row.taken,
    withdrawnAt: row.withdrawn_at,
    writeReceipt: row.write_receipt,
    writeReceiptExpiredAt: row.write_receipt_expired_at,
  };
}

/** The latest attempt's outcome, not the reservation that prevents retrying the same message.
 *  A stored reply wins. An envelope-backed legacy error reply or a receipt-aware non-expiry
 *  failure wins over withdrawal and legacy acceptance. The receipt-aware failure does not prove
 *  which writer stored it. Otherwise a withdrawal wins over a positive native receipt and
 *  everything below it. Without a withdrawal, a positive native receipt keeps its precedence
 *  over failure, and the session's report of a take whose transcript record is missing
 *  (`taken`) comes next. Dispatch's own expiry reads unconfirmed with its late-arrival warning,
 *  then comes waiting for the session. A failure stored after the expiry clears that fact, so it
 *  is told from the expiry by the fact, never by its words. Missing receipts otherwise retain the
 *  older protocol's acceptance precedence. The session's reply that whether it has the message
 *  cannot be told (`replyReason`) reads not yet known: below every decided outcome above it, and
 *  above the hold, a gone session, the older acceptance and Dispatch's own expiry, whose words
 *  would say more than is known. Once its session is gone or Dispatch's expiry passes, an attempt
 *  whose session records its handoffs reads by that record alone: pending, the undecided input's
 *  held line, where the handoff is recorded, since the Send may already have arrived, and
 *  unconfirmed where it is not, since it never left the session's host. A held attempt reads
 *  pending, and once its session is gone or Dispatch's expiry passes, unconfirmed, unless the
 *  session was handed it and has not decided it (`undecided_input`, `awaiting_take`): that one
 *  still reads pending. */
export type AttemptOutcome =
  | "none"
  | "withdrawn"
  | "answered"
  | "legacy-accepted"
  | "written"
  | "taken"
  | "not-yet-known"
  | "pending"
  | "unconfirmed"
  | "refused"
  | "sending"
  | "queued"
  | "sent";

/** Whether the attempt's session is gone, or Dispatch's expiry of the attempt passed. */
function ended(latest: Pick<DeliveryOutcome, "sessionGone" | "writeReceiptExpiredAt">): boolean {
  return latest.sessionGone === true || latest.writeReceiptExpiredAt != null;
}

export function attemptOutcome(
  latest:
    | Pick<
        DeliveryOutcome,
        | "state"
        | "error"
        | "acceptedAs"
        | "answeredWithError"
        | "writeReceipt"
        | "writeReceiptExpiredAt"
        | "replyId"
        | "withdrawnAt"
        | "heldReason"
        | "replyReason"
        | "handoff"
        | "sessionGone"
      >
    | undefined
): AttemptOutcome {
  if (latest === undefined) return "none";
  if (latest.replyId != null) return "answered";
  if (
    latest.state === "failed" &&
    latest.error != null &&
    latest.writeReceiptExpiredAt == null &&
    (latest.writeReceipt != null || latest.answeredWithError === true) &&
    (latest.withdrawnAt != null || latest.writeReceipt !== "written")
  )
    return "refused";
  if (latest.withdrawnAt != null) return "withdrawn";
  if (latest.writeReceipt === "written") return "written";
  if (latest.writeReceipt === "taken") return "taken";
  if (latest.replyReason === "transcript_unread") return "not-yet-known";
  if (latest.handoff === "recorded" && ended(latest)) return "pending";
  if (latest.handoff === "pending" && ended(latest)) return "unconfirmed";
  if (latest.heldReason != null) {
    if (latest.heldReason === "undecided_input" || latest.heldReason === "awaiting_take")
      return "pending";
    return ended(latest) ? "unconfirmed" : "pending";
  }
  // With no receipt or envelope-backed error reply, the older plugin's acceptance still means
  // delivered: a later listener failure cannot undo the session's claim that it took the Send.
  if (latest.acceptedAs === "user_turn" && latest.writeReceipt == null) return "legacy-accepted";
  if (latest.writeReceiptExpiredAt != null) return "unconfirmed";
  if (latest.state === "failed") return "refused";
  if (latest.writeReceipt === "pending") return "pending";
  if (latest.state === "queued") return "queued";
  if (latest.state === "pending") return "sending";
  return "sent";
}

/** Acceptance reserves the stored message, so neither Retry nor a mode change can send it again.
 *  It does not prove a native write. As with its outcome, only the latest attempt decides. */
export function acceptedAsUserTurn(
  attempts: readonly Pick<DeliveryOutcome, "acceptedAs">[]
): boolean {
  return attempts.at(-1)?.acceptedAs === "user_turn";
}

/** A confirmed native write, without claiming that the session stored an answer. */
export const nativeWrittenText = "Delivered to the session's conversation.";

/** The waiting line: an accepted attempt whose transcript write or reply has not come yet. */
const waitingText = "Waiting for the session to confirm a transcript write or store a reply.";

/** Presentation text for native outcomes, shared by cards, Inbox and the live transcript.
 *  A new Send is a new stored message, not a Retry of an accepted one. */
export function nativeWriteNotice(outcome: AttemptOutcome): string | undefined {
  if (outcome === "written") return nativeWrittenText;
  if (outcome === "pending") return waitingText;
  if (outcome === "unconfirmed")
    return "Not delivered: the session ended without confirming a transcript write or storing a reply. It may still arrive if the session resumes. You can send a new message, including to a new session; if this session resumes, both messages may arrive.";
  return undefined;
}

/** The words of the session's reply that whether it has the message cannot be told
 *  (`not-yet-known`), claude-envoy's `NATIVE_WRITE_UNKNOWN_REPLY`. */
export const notYetKnownText =
  "Claude Code cannot tell whether this message reached the session. It may already have arrived, so it was not sent again. If you send it again, it may run twice.";

/** Whether `reply` is the moved-Send reply (`MOVED_ACCEPTED_SEND_REPLY`) its session posted under
 *  `parent` that the same session's cannot-tell reply has since replaced: no attempt of `parent`
 *  names it as its reply, and an attempt of that session holds the cannot-tell reason and no reply.
 *  Dispatch keeps such a reply as a message of the conversation, so no surface draws it or reads it
 *  as an answer (`shownReplies`), and the attempt reads not yet known in its place. Dispatch's
 *  unread count leaves it out by the same rule (`unreadDirectRepliesCTE`,
 *  `packages/envoy/internal/dispatch/api/unread_replies.go`). */
export function replacedMovedReply(
  reply: Pick<Message, "author" | "body" | "id" | "in_reply_to">,
  parent: Pick<Message, "deliveries" | "id"> | undefined
): boolean {
  if (
    parent === undefined ||
    reply.in_reply_to !== parent.id ||
    reply.author.kind !== "session" ||
    reply.body !== MOVED_ACCEPTED_SEND_REPLY
  )
    return false;
  const attempts = parent.deliveries ?? [];
  return (
    !attempts.some((attempt) => attempt.reply_id === reply.id) &&
    attempts.some(
      (attempt) =>
        attempt.session_id === reply.author.id &&
        attempt.reply_id == null &&
        attempt.reply_reason === "transcript_unread"
    )
  );
}

/** The replies of a conversation, `read`, that a surface draws, in the read's order: every one but
 *  a moved-Send reply that its session's cannot-tell reply replaced (`replacedMovedReply`). */
export function shownReplies<
  Reply extends Pick<Message, "author" | "body" | "deliveries" | "id" | "in_reply_to">,
>(read: { readonly message: Reply; readonly replies?: readonly Reply[] | null }): Reply[] {
  const replies = read.replies ?? [];
  const byId = new Map<string, Reply>([read.message, ...replies].map((item) => [item.id, item]));
  return replies.filter((reply) => !replacedMovedReply(reply, byId.get(reply.in_reply_to ?? "")));
}

/** The undecided input's held line, which stands in the waiting line's place. */
const undecidedInputText =
  "Held: the session has not confirmed whether this message arrived. Sending it again may run it twice.";

/** The words of a take whose transcript record is missing (`taken`), from the session's report
 *  of it. A take whose row is not saved yet says so. A take a restart found with its turn
 *  incomplete says the session stopped before the turn finished, or, where the turn reached its
 *  own result, that its record was not saved; then the tool requests it recorded, that it recorded
 *  none, or that it may have started tools it could not record; then, where the restarted
 *  session's history lacks it, says so. A report the reader does not know reads as one that could
 *  not record its tools. */
export function takenText(taken: MessageDelivery["taken"]): string {
  if (taken?.reason === "row_unsaved")
    return "Taken by the session; its transcript record is not saved yet. It was not sent again.";
  const opening =
    taken?.turn_ended === true
      ? "Taken by the session; its transcript record was not saved."
      : "Taken by the session; the session stopped before this turn finished.";
  const tools = taken?.tools ?? [];
  const toolSentence =
    taken?.tool_record === "named" && tools.length > 0
      ? `It may have started these tools: ${tools.join(", ")}.`
      : taken?.tool_record === "none"
        ? "It recorded no tool use."
        : "The session may have started tools that Legion could not record.";
  const history =
    taken?.history_lost === true
      ? " The restarted session's history does not hold this message."
      : "";
  return `${opening} ${toolSentence}${history}`;
}

/** The lines an attempt reads as on the card and the live row, the first in the waiting line's
 *  place. A Send the session was handed and has not decided reads the undecided input's held line
 *  there: the undecided input itself, a Send awaiting its take once its session is gone or
 *  Dispatch's expiry has passed, and a Send whose recorded handoff's session is gone, since each
 *  may already have arrived. A take whose transcript record is missing reads `takenText`. Any
 *  other attempt reads `nativeWriteNotice` there. Then come a not-yet-known reply's words, which
 *  head the lines of an attempt never accepted as a turn, since it never waited on a transcript
 *  write, and the held line of any other hold while the attempt waits or its session left. Empty
 *  for an outcome the surface words itself. */
export function attemptLines(
  outcome: AttemptOutcome,
  attempt:
    | Pick<
        DeliveryOutcome,
        "acceptedAs" | "heldReason" | "sessionGone" | "writeReceiptExpiredAt" | "handoff" | "taken"
      >
    | undefined
): string[] {
  if (outcome === "taken") return [takenText(attempt?.taken)];
  const reason = attempt?.heldReason ?? null;
  const gone = attempt !== undefined && ended(attempt);
  const undecided =
    reason === "undecided_input" ||
    (reason === "awaiting_take" && gone) ||
    (attempt?.handoff === "recorded" && gone);
  const held = heldNotice(reason);
  if (outcome === "not-yet-known") {
    if (undecided) return [undecidedInputText, notYetKnownText];
    const lines =
      attempt?.acceptedAs === "user_turn" ? [waitingText, notYetKnownText] : [notYetKnownText];
    return held === undefined ? lines : [...lines, held];
  }
  if (outcome === "pending" && undecided) return [undecidedInputText];
  const notice = nativeWriteNotice(outcome);
  if (notice === undefined) return [];
  return (outcome === "pending" || outcome === "unconfirmed") && held !== undefined
    ? [notice, held]
    : [notice];
}

export function heldNotice(reason: MessageDelivery["held_reason"]): string | undefined {
  if (reason === "record_unsaved")
    return "Held: the session's record of this message cannot be saved yet";
  if (reason === "behind_undecided")
    return "Held: waiting behind an earlier message the session has not confirmed";
  if (reason === "undecided_input") return undecidedInputText;
  return undefined;
}

/**
 * The one case the promise misses inside the window: a host holds the keys it was handed in
 * memory, so one that restarted after the first send (`claude --resume`, a resumed pod) no
 * longer recognises its repeat.
 */
const unlessRestarted = "unless the session restarted since it was sent";

/**
 * Whether a send made at `createdAt` can still be recognised as a repeat, so re-sending it in its
 * own mode cannot deliver it twice.
 *
 * A NEGATIVE age is not rejected. `createdAt` is stamped by Postgres and `now` is the browser's
 * clock; nothing reconciles them, so a client running behind the server sees a just-failed
 * attempt as dated in the future. That attempt is the youngest there is and certainly inside the
 * window — and because this decides whether the same-mode Retry renders at all, rejecting it
 * would hide the safe action and leave only the mode-change buttons, which are a genuine second
 * delivery. `Number.isFinite` still rejects an unparseable stamp.
 */
function insideDuplicateWindow(createdAt: string, now: number): boolean {
  const age = now - Date.parse(createdAt);
  return Number.isFinite(age) && age < DELIVERY_DUPLICATE_WINDOW_MS;
}

/**
 * Whether re-sending this attempt in its OWN mode can still be promised not to deliver twice.
 *
 * A same-mode retry repeats the dedupe key of the send before it, and a repeat is recognised only
 * inside `DELIVERY_DUPLICATE_WINDOW_MS` (`insideDuplicateWindow`). Past the window nothing
 * remembers the key, and the same retry is a second delivery - the very defect this promise
 * exists to rule out.
 *
 * An attempt already recorded `duplicate` is excluded for a different reason: it reached the
 * listener and changed nothing, so there is no failure left to retry.
 *
 * So is an attempt the session answered with an error, because its Retry could not be promised
 * to arrive. The notification stream stored the first frame under that key, so it stores the
 * Retry no more than any other repeat, and a session the listener pushes to from the stream is
 * never handed it while the attempt reads as a duplicate. The dashboard cannot tell that session
 * from one whose host takes the Retry, so it points at a mode change, a new key, for both
 * (`answeredWithErrorGuidance`).
 *
 * A queued attempt needs no clause of its own: it is not `failed`. The listener took it and
 * stored it for a session that is not running, so there is nothing to retry, and a Retry would
 * store a second copy for the same session to read when it comes back.
 */
export function isSafeRetry(attempt: DeliveryOutcome, now: number = Date.now()): boolean {
  return (
    attemptOutcome(attempt) === "refused" &&
    attempt.duplicate !== true &&
    attempt.answeredWithError !== true &&
    attempt.writeReceipt == null &&
    insideDuplicateWindow(attempt.createdAt, now)
  );
}

/**
 * Whether a surface may offer to send a post again - the same-mode Retry of one of its attempts,
 * or a send in another mode - given the post's deletion (`postDeletion`): never once its author
 * deleted it. Dispatch refuses every new delivery of a deleted post, `409 POST_DELETED`, and the
 * delete ended each of its sends still pending with `DELETED_POST_DELIVERY_ERROR`. So an attempt
 * of a deleted post offers no Retry and no mode change, and earns none of the guidance that
 * names them: the one a delete ended reads the delete's words and nothing else. Every surface
 * that offers either asks this first, and asks `isSafeRetry` and `failureGuidance` only of an
 * attempt whose post it holds for.
 */
export function resendable(deleted: PostDeletion | null | undefined): boolean {
  return deleted === null || deleted === undefined;
}

/** What a duplicate attempt reads as: an earlier attempt landed, so this one added nothing. */
export const duplicateText = `Delivered by an earlier attempt, so not delivered again ${unlessRestarted}`;

/** What an attempt the post's delete ended reads as (`DELETED_POST_DELIVERY_ERROR`): the delete
 *  ended the send, so it did not fail. The targeted message card and the Conversation tab's
 *  mention list both say it in these words. */
export const endedByDeleteText = "Ended by the post's delete";

/** What a queued attempt's session is and when it gets the message, said after the session's
 *  name: the one wording of a queued attempt stored for a session, which `queuedParts` and the
 *  Activity tab's mention and message lines (`activityDescription`) read. The hours are the
 *  stream's retention, the same window in which a repeat is recognised
 *  (`DELIVERY_DUPLICATE_WINDOW_MS`). An attempt kept for a role reads `keptForRoleWait` instead. */
export const queuedWait = `is stopped; it gets the message if it runs again within ${DELIVERY_DUPLICATE_WINDOW_HOURS} hours`;

/** What a queued attempt reads as on the Agents page's card (`TargetedMessageCard`), the
 *  Conversation tab's delivery line (`ConversationCards`) and the search bar's send
 *  (`SendToAgentOffer`): the listener took the message for a session it knows and that is not
 *  running, and stores it until that session runs again. `session` is the recipient as the
 *  surface draws it, so a card names it through `AgentName` and a plain line names it as text. */
export function queuedParts(session: AgentPart): AgentPart[] {
  return ["Queued: ", session, ` ${queuedWait}`];
}

/** Who gets a message kept for a role, and until when, said after the role: the one wording of a
 *  queued attempt kept for a role (`keptForRole`), which `keptForRoleParts` and the Activity tab's
 *  mention and message lines read. The hour is how long the listener keeps a message for a role
 *  no live session holds, from the moment it stored it (`roleKeepWindow` in
 *  packages/envoy/cmd/listener/role_keep.go, answered as the publish's `kept_until`). No contract
 *  carries that window, so it is stated here. */
export const keptForRoleWait =
  "the role's next session gets it if one takes the role within one hour";

/** Whether a queued attempt was kept for its role rather than stored for a session. Dispatch
 *  records a queued attempt that names no session for one answer only: the listener's 202 to
 *  Dispatch's publish for a role (publishForRole), which keeps the message on the role's kept lane
 *  for the role's first session. A queued attempt stored for a session always names that session,
 *  a role's holder included. `target` is the delivery's address, and `sessionId` the session its
 *  attempt recorded, empty or null for none. */
export function keptForRole(
  target: string | null | undefined,
  sessionId: string | null | undefined
): boolean {
  return (sessionId ?? "") === "" && target?.startsWith("role:") === true;
}

/** What a queued attempt kept for a role reads as on the targeted-message card
 *  (`TargetedMessageCard`), the Conversation tab's mention line (`ConversationTab`) and the issue
 *  page's delivery facts (`FocusedNodeFacts`): the listener holds the message for the role, and the
 *  role's next session gets it inside the keep window. `role` is the role's address as the surface
 *  draws it. */
export function keptForRoleParts(role: AgentPart): AgentPart[] {
  return ["Kept for ", role, `: ${keptForRoleWait}`];
}

/** What a queued attempt reads as: kept for its role (`keptForRoleParts`) when `kept`, where
 *  `recipient` is the role's address as the surface draws it, else stored for a session
 *  (`queuedParts`), where `recipient` is that session. */
export function queuedAttemptParts(recipient: AgentPart, kept: boolean): AgentPart[] {
  return kept ? keptForRoleParts(recipient) : queuedParts(recipient);
}

/** A delivery's address as `AgentParts` draws it: a `session:` address is that session, drawn
 *  by `AgentName`, with the comment's stored mention title as its fallback; a role stays text. */
export function targetPart(
  target: string | null,
  storedTitles?: ReadonlyMap<string, string>
): AgentPart {
  if (target === null) return "agent";
  const sessionId = sessionOfAddress(target);
  return sessionId === undefined
    ? target
    : { sessionId, storedTitle: storedTitles?.get(sessionId) };
}

/**
 * The guidance a failed attempt earns while a same-mode retry is still safe.
 *
 * "Retry won't deliver it twice" holds for any in-window failure but a restarted session's: if
 * the send landed, its repeat is recognised and dropped, and if it never landed there is nothing
 * to duplicate. The second clause does not. "Sending in a different mode delivers it again" is
 * only true of a send that may already have reached the recipient — a receipt timeout, a send
 * whose store the listener could not confirm, or a copy kept for a role whose forward to the
 * role's holder was never confirmed (`POSSIBLY_DELIVERED_CAUSES`) — so it is keyed on those
 * causes. It is also withheld on the mention surface, which has no mode-change button to name.
 */
export function safeRetryGuidance(surface: "card" | "mention", cause?: string | null): string {
  const safe = `Retry won't deliver it twice ${unlessRestarted}`;
  if (surface === "mention" || cause == null || !POSSIBLY_DELIVERED_CAUSES.includes(cause)) {
    return `${safe}.`;
  }
  return `${safe}; sending in a different mode delivers it again.`;
}

/**
 * The guidance an attempt the session answered with an error earns in place of a Retry: send it
 * again under a new key. On a card that is one of the mode-change actions beside it; the mention
 * surface has none, so a new comment is its new key.
 */
export function answeredWithErrorGuidance(surface: "card" | "mention"): string {
  const answered = "The session answered with an error";
  return surface === "card"
    ? `${answered}; send it in another mode instead.`
    : `${answered}; mention it in a new comment to send it again.`;
}

/**
 * The guidance a failed attempt's retry row adds to its cause, decided here once for every surface
 * that shows one: the promise to the same-mode Retry while `isSafeRetry` holds, the pointer at a
 * new key for an attempt its session answered with an error (which gets no Retry), and nothing
 * otherwise. Each sentence names a control in that row, so a surface asks only while it shows it.
 */
export function failureGuidance(
  attempt: DeliveryOutcome & { readonly error?: string | null },
  surface: "card" | "mention",
  now: number = Date.now()
): string | undefined {
  if (isSafeRetry(attempt, now)) return safeRetryGuidance(surface, attempt.error);
  if (attempt.answeredWithError === true) return answeredWithErrorGuidance(surface);
  return undefined;
}

/**
 * What the broadcast page says under the Retry of a send nobody is carrying: a pending attempt
 * whose claim lapsed, made at `createdAt`, or a recipient no attempt was recorded for at all
 * (`createdAt` undefined), which has nothing to repeat. The Retry re-sends in `mode`, the
 * attempt's own, so the promise holds only while its repeat is still recognised.
 */
export function strandedRetryGuidance(
  mode: MessageDeliveryMode,
  createdAt: string | undefined,
  now: number = Date.now()
): string {
  const retry = `Nobody is carrying this send. Retry uses ${MODE_LABELS[mode]} again`;
  if (createdAt === undefined || insideDuplicateWindow(createdAt, now)) {
    return `${retry}, which cannot deliver it twice ${unlessRestarted}.`;
  }
  return `${retry}, and may deliver it twice: the send is older than the window in which a repeat is recognised.`;
}

/**
 * Join a recorded cause to the guidance that follows it. Only the receipt-timeout cause ends in
 * a sentence, so joining with a bare space would run every other cause into the guidance
 * ("Failed: no live session Retry won't deliver it twice.").
 */
export function withGuidance(cause: string, guidance: string): string {
  return /[.!?]$/.test(cause) ? `${cause} ${guidance}` : `${cause}. ${guidance}`;
}
