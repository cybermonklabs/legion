import type { Actor, AgentStateRow, CommentDelivery, MessageDeliveryMode } from "@legion/contracts";
import {
  DELIVERY_ATTEMPT_STATES,
  DELIVERY_CAPABILITIES,
  DELIVERY_DUPLICATE_WINDOW_HOURS,
  type DeliveryAttemptState,
  failedSendText,
  sendNeverTried,
  type WriteReceipt,
} from "@legion/contracts/dispatch-api-constants";

import { exactTimeLabel } from "../../components/list/age";
import { compareTimestamps } from "../../lib/timestamps";
import type { AgentPart } from "../refs/AgentName";
import { sessionOfAddress } from "../refs/party-mention";
import type { PostDeletion } from "../refs/post-marks";

export const MODE_LABELS: Record<MessageDeliveryMode, string> = {
  aside: "Aside",
  btw: "BTW",
  steer: "Send",
};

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

export function capabilityLabel(capability: string): string {
  const mode = deliveryMode(capability);
  return mode === undefined ? capability : MODE_LABELS[mode];
}

export function deliveryMode(value: string): MessageDeliveryMode | undefined {
  return DELIVERY_CAPABILITIES.find((known) => known === value);
}

export function deliveryModesOf(capabilities: readonly string[]): MessageDeliveryMode[] {
  const modes: MessageDeliveryMode[] = [];
  for (const capability of capabilities) {
    const mode = deliveryMode(capability);
    if (mode !== undefined && !modes.includes(mode)) modes.push(mode);
  }
  return modes;
}

export type JudgedRow = Pick<AgentStateRow, "capabilities" | "from_record"> & {
  readonly state?: string;
};

export function deliveryCapabilities(row: JudgedRow): readonly string[] {
  const listed = row.capabilities ?? [];
  const recorded = row.from_record === true || row.state === "stopped";
  return recorded && listed.length === 0 ? DELIVERY_CAPABILITIES : listed;
}

type TargetAgent = Pick<AgentStateRow, "roles" | "session_id">;
export type TargetAgents = readonly TargetAgent[] | undefined;

/** The agent that a delivery's target names: the session itself, or the one that holds the role now. */
export function agentOfTarget<Row extends TargetAgent>(
  target: string,
  agents: readonly Row[] | undefined
): Row | undefined {
  if (target.startsWith("role:")) {
    const role = target.slice("role:".length);
    return agents?.find((agent) => (agent.roles ?? []).includes(role));
  }
  return agents?.find((agent) => `session:${agent.session_id}` === target);
}

export function capabilitiesForTarget(
  target: string | null | undefined,
  agents: readonly (JudgedRow & TargetAgent)[] | undefined
): readonly string[] | undefined {
  const held = target == null ? undefined : agentOfTarget(target, agents);
  return held === undefined ? undefined : deliveryCapabilities(held);
}

export const TITLES_JOINER = " and ";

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

export function noDeliveryLine(capabilities: readonly string[]): string | undefined {
  if (deliveryModesOf(capabilities).length > 0) return undefined;
  return `This session advertises no delivery mode, so a message sent here records a failed attempt. ${noDeliveryReasons([{ capabilities, title: "This session" }])}`;
}

export function deliveryOutcomeState(value: string): DeliveryOutcome["state"] {
  return DELIVERY_ATTEMPT_STATES.find((known) => known === value) ?? "sent";
}

export function plainDelivery(capabilities: readonly (readonly string[])[]): MessageDeliveryMode {
  const taking = capabilities.filter((list) => deliveryModesOf(list).length > 0);
  const everyone = (mode: MessageDeliveryMode) => taking.every((list) => list.includes(mode));
  return taking.length > 0 && !everyone("steer") && everyone("aside") ? "aside" : "steer";
}

function wentToSession(attempt: CommentDelivery, sessionId: string): boolean {
  return (attempt.session_id ?? "") === ""
    ? attempt.target === `session:${sessionId}`
    : attempt.session_id === sessionId;
}

/**
 * The attempts of a post that a page about one session shows, the newest last: those that went to
 * the session by its own address or its role's, and those kept for a role that reached it. Where
 * none went to it, those kept for any role, unless the session wrote the post.
 */
export function attemptsToSession(
  post: DeliveredPost & { readonly author: Actor },
  sessionId: string
): readonly CommentDelivery[] {
  const attempts = post.deliveries ?? [];
  const reachedBy = new Set(
    attempts.filter((attempt) => wentToSession(attempt, sessionId)).map((attempt) => attempt.target)
  );
  const keptHere = (attempt: CommentDelivery) =>
    reachedBy.size === 0
      ? post.author.id !== sessionId && attempt.state !== "pending"
      : reachedBy.has(attempt.target);
  return attempts
    .filter(
      (attempt) =>
        wentToSession(attempt, sessionId) ||
        (keptForRole(attempt.target, attempt.session_id) && keptHere(attempt))
    )
    .sort((one, other) => compareTimestamps(one.created_at, other.created_at));
}

/** A post, as far as its attempts to reach whom it mentions. */
export interface DeliveredPost {
  readonly deliveries?: readonly CommentDelivery[] | null;
}

/** The mode of the newest attempt of `posts` that went to `target`. */
export function newestDelivery(
  posts: readonly DeliveredPost[],
  target: string
): MessageDeliveryMode | undefined {
  const sessionId = sessionOfAddress(target);
  let last: CommentDelivery | undefined;
  for (const { deliveries } of posts) {
    for (const attempt of deliveries ?? []) {
      const went =
        sessionId === undefined ? attempt.target === target : wentToSession(attempt, sessionId);
      if (!went) continue;
      if (last === undefined || compareTimestamps(attempt.created_at, last.created_at) >= 0) {
        last = attempt;
      }
    }
  }
  return last === undefined ? undefined : deliveryMode(last.delivery);
}

/** The mode of a reply whose exchange last went as `last`: that one, or one its session takes. */
export function replyDelivery(
  last: MessageDeliveryMode,
  capabilities: readonly string[]
): MessageDeliveryMode {
  if (last !== "steer" || capabilities.includes("steer")) return last;
  return capabilities.includes("btw") ? "btw" : plainDelivery([capabilities]);
}

export function broadcastDelivery(
  capabilities: readonly (readonly string[])[]
): MessageDeliveryMode {
  const taking = capabilities.filter((list) => deliveryModesOf(list).length > 0);
  const everyone = (mode: MessageDeliveryMode) => taking.every((list) => list.includes(mode));
  return taking.length > 0 && !everyone("btw") && everyone("aside") ? "aside" : "btw";
}

export interface DeliveryOutcome {
  readonly state: DeliveryAttemptState;
  readonly answeredWithError?: boolean;
  readonly neverTried?: boolean;
}

export function failedSendWords(
  reason: string,
  attempt: Parameters<typeof failedSendText>[1]
): string {
  return failedSendText(reason, attempt, (at) => exactTimeLabel(new Date(at)));
}

export function rowAnsweredWithError(row: {
  readonly state: string;
  readonly envelope_id: string | null;
}): boolean {
  return row.state === "failed" && row.envelope_id !== null;
}

interface MentionAttemptRow {
  readonly attempt: number;
  readonly state: string;
  readonly target: string;
}

export type CommentDeliveryAttempt = Omit<CommentDelivery, "delivery" | "state"> & {
  readonly answeredWithError: boolean;
  readonly delivery: MessageDeliveryMode;
  readonly neverTried: boolean;
  readonly state: DeliveryOutcome["state"];
};

export function commentDeliveries(
  deliveries: readonly CommentDelivery[]
): CommentDeliveryAttempt[] {
  return deliveries.map((row) => ({
    ...row,
    answeredWithError: rowAnsweredWithError(row),
    delivery: deliveryMode(row.delivery) ?? "steer",
    neverTried: sendNeverTried(row),
    state: deliveryOutcomeState(row.state),
  }));
}

export function failedMentions<Row extends MentionAttemptRow>(rows: readonly Row[]): Row[] {
  const newest = new Map<string, Row>();
  for (const row of rows) {
    const held = newest.get(row.target);
    if (held === undefined || row.attempt > held.attempt) newest.set(row.target, row);
  }
  return [...newest.values()].filter((row) => row.state === "failed");
}

export function withAnswer<Row extends MentionAttemptRow>(
  rows: readonly Row[],
  answer: Row
): Row[] {
  const sameTarget = rows.filter((row) => row.target === answer.target);
  if (sameTarget.some((row) => row.attempt > answer.attempt)) return [...rows];
  const held = sameTarget.find((row) => row.attempt === answer.attempt);
  if (held === undefined) return [...rows, answer];
  return held.state === "pending" ? rows.map((row) => (row === held ? answer : row)) : [...rows];
}

export function resendable(deleted: PostDeletion | null | undefined): boolean {
  return deleted === null || deleted === undefined;
}

export const duplicateText =
  "Already sent, so not sent again unless the session restarted since it was sent";

export const endedByDeleteText = "Ended by the post's delete";

export const queuedWait = `is stopped; it gets the message if it runs again within ${DELIVERY_DUPLICATE_WINDOW_HOURS} hours`;

export function queuedParts(session: AgentPart): AgentPart[] {
  return ["Queued: ", session, ` ${queuedWait}`];
}

export function turnConfirmed(receipt: WriteReceipt | null | undefined): boolean | undefined {
  if (receipt === "written") return true;
  return receipt === "not_written" ? false : undefined;
}

export function acceptedParts(
  session: AgentPart,
  mode: MessageDeliveryMode,
  receipt?: WriteReceipt | null
): AgentPart[] {
  const confirmed = turnConfirmed(receipt);
  if (confirmed === false) return [notWrittenText];
  const unconfirmed = confirmed === true ? "" : ", not yet confirmed in its conversation";
  return ["Accepted by ", session, ` (${MODE_LABELS[mode]})${unconfirmed}`];
}

const acceptedTurn = "Accepted as a turn of the live conversation";

const acceptedTurnText = `${acceptedTurn}, not yet confirmed in it.`;

const answeredTurnText = `${acceptedTurn}.`;

export function takenTurnText(answered: boolean, receipt: WriteReceipt | null | undefined): string {
  const confirmed = turnConfirmed(receipt);
  if (answered || confirmed === true) return answeredTurnText;
  return confirmed === false ? notWrittenText : acceptedTurnText;
}

const runsTwice = "Sending it again may run it twice.";

export const unknownReadFact = "Dispatch does not know whether the agent read this message.";

export const unknownReadText = `${unknownReadFact} ${runsTwice}`;

export const closedBeforeSeenText = `The session reported that it closed before the agent saw this message. ${runsTwice}`;

export const notWrittenText = "The session reported that this message is not in its conversation.";

export function answeredErrorText(error: string | null | undefined): string {
  return `The session answered: ${error ?? "the attempt failed"}`;
}

export const withdrawnText = "A stop withdrew this message before it ran.";

export function takenFailureText(attempt: {
  readonly acceptedAs?: string | null;
  readonly answeredWithError?: boolean;
  readonly error?: string | null;
}): string | undefined {
  if (attempt.answeredWithError === true) return answeredErrorText(attempt.error);
  if (attempt.acceptedAs !== "user_turn") return undefined;
  return `${acceptedTurn}. The attempt failed${attempt.error == null ? "." : `: ${attempt.error}`}`;
}

export function acceptedAttemptFailure(row: {
  readonly accepted_as?: string | null;
  readonly envelope_id: string | null;
  readonly error: string | null;
  readonly state: string;
  readonly withdrawn_at?: string | null;
}): string | undefined {
  if (row.state !== "failed" || row.withdrawn_at != null) return undefined;
  return takenFailureText({
    acceptedAs: row.accepted_as,
    answeredWithError: rowAnsweredWithError(row),
    error: row.error,
  });
}

export const KEPT_FOR_ROLE_WINDOW_MS = 3_600_000;

export const keptForRoleWait =
  "the role's next session gets it if one takes the role within one hour";

export function keptForRole(
  target: string | null | undefined,
  sessionId: string | null | undefined
): boolean {
  return (sessionId ?? "") === "" && target?.startsWith("role:") === true;
}

export function keptForRoleParts(role: AgentPart): AgentPart[] {
  return ["Kept for ", role, `: ${keptForRoleWait}`];
}

export function queuedAttemptParts(recipient: AgentPart, kept: boolean): AgentPart[] {
  return kept ? keptForRoleParts(recipient) : queuedParts(recipient);
}

export const retryGuidance =
  "A Retry is a new request: the agent may see this again, with a higher attempt number.";

export function failureGuidance(attempt: DeliveryOutcome): string | undefined {
  if (attempt.state !== "failed" || attempt.neverTried === true) return undefined;
  return attempt.answeredWithError === true
    ? `The session answered with an error. ${retryGuidance}`
    : retryGuidance;
}

export function withGuidance(cause: string, guidance: string): string {
  return /[.!?]$/.test(cause) ? `${cause} ${guidance}` : `${cause}. ${guidance}`;
}
