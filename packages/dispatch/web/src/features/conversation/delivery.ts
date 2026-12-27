import type { MessageDeliveryMode } from "@legion/contracts";
import {
  DELIVERY_ATTEMPT_STATES,
  DELIVERY_CAPABILITIES,
  DELIVERY_DUPLICATE_WINDOW_HOURS,
  DELIVERY_DUPLICATE_WINDOW_MS,
  type DeliveryAttemptState,
  POSSIBLY_DELIVERED_CAUSES,
} from "@legion/contracts/dispatch-api-constants";

import type { Comment, CommentDelivery } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import type { AgentPart } from "../refs/AgentName";
import { sessionOfAddress } from "../refs/party-mention";
import type { PostDeletion } from "../refs/post-marks";

export const MODE_LABELS: Record<MessageDeliveryMode, string> = {
  aside: "Aside",
  btw: "BTW",
  steer: "Send",
};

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

export function attemptsToSession(
  deliveries: readonly CommentDelivery[] | null | undefined,
  sessionId: string
): readonly CommentDelivery[] {
  return (deliveries ?? []).filter(
    (attempt) => attempt.session_id === sessionId || attempt.target === `session:${sessionId}`
  );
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
    const attempts =
      sessionId === undefined
        ? (deliveries ?? []).filter((attempt) => attempt.target === target)
        : attemptsToSession(deliveries, sessionId);
    for (const attempt of attempts) {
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
  readonly createdAt: string;
  readonly duplicate?: boolean;
  readonly answeredWithError?: boolean;
}

export function rowAnsweredWithError(row: {
  readonly state: string;
  readonly envelope_id: string | null;
}): boolean {
  return row.state === "failed" && row.envelope_id !== null;
}

export type GuidanceSurface = "card" | "mention";

export function guidanceSurface(post: Pick<Comment, "send_key_form">): GuidanceSurface {
  return post.send_key_form == null ? "mention" : "card";
}

const unlessRestarted = "unless the session restarted since it was sent";

function insideDuplicateWindow(createdAt: string, now: number): boolean {
  const age = now - Date.parse(createdAt);
  return Number.isFinite(age) && age < DELIVERY_DUPLICATE_WINDOW_MS;
}

export function isSafeRetry(attempt: DeliveryOutcome, now: number = Date.now()): boolean {
  return (
    attempt.state === "failed" &&
    attempt.duplicate !== true &&
    attempt.answeredWithError !== true &&
    insideDuplicateWindow(attempt.createdAt, now)
  );
}

export function resendable(deleted: PostDeletion | null | undefined): boolean {
  return deleted === null || deleted === undefined;
}

export const duplicateText = `Delivered by an earlier attempt, so not delivered again ${unlessRestarted}`;

export const endedByDeleteText = "Ended by the post's delete";

export const withdrawnText = "A stop withdrew this message before it ran.";
export const queuedWait = `is stopped; it gets the message if it runs again within ${DELIVERY_DUPLICATE_WINDOW_HOURS} hours`;

export function queuedParts(session: AgentPart): AgentPart[] {
  return ["Queued: ", session, ` ${queuedWait}`];
}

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

export function safeRetryGuidance(surface: GuidanceSurface, cause?: string | null): string {
  const safe = `Retry won't deliver it twice ${unlessRestarted}`;
  if (surface === "mention" || cause == null || !POSSIBLY_DELIVERED_CAUSES.includes(cause)) {
    return `${safe}.`;
  }
  return `${safe}; sending in a different mode delivers it again.`;
}

export function answeredWithErrorGuidance(surface: GuidanceSurface): string {
  const answered = "The session answered with an error";
  return surface === "card"
    ? `${answered}; send it in another mode instead.`
    : `${answered}; mention it in a new comment to send it again.`;
}

export function failureGuidance(
  attempt: DeliveryOutcome & { readonly error?: string | null },
  surface: GuidanceSurface,
  now: number = Date.now()
): string | undefined {
  if (isSafeRetry(attempt, now)) return safeRetryGuidance(surface, attempt.error);
  if (attempt.answeredWithError === true) return answeredWithErrorGuidance(surface);
  return undefined;
}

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

export function withGuidance(cause: string, guidance: string): string {
  return /[.!?]$/.test(cause) ? `${cause} ${guidance}` : `${cause}. ${guidance}`;
}
