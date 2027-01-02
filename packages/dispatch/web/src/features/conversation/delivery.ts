import type { MessageDeliveryMode } from "@legion/contracts";
import {
  DELIVERY_ATTEMPT_STATES,
  DELIVERY_CAPABILITIES,
  DELIVERY_DUPLICATE_WINDOW_HOURS,
  DELIVERY_DUPLICATE_WINDOW_MS,
  type DeferredBy,
  type DeliveryAttemptState,
  failedSendText,
  HIDDEN_DELIVERY_CAUSE,
  POSSIBLY_DELIVERED_CAUSES,
  POSSIBLY_DELIVERED_WORDS,
} from "@legion/contracts/dispatch-api-constants";

import type { AgentStateRow, CommentDelivery } from "../../api/types";
import { exactTimeLabel } from "../../components/list/age";
import type { AgentPart } from "../refs/AgentName";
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

export type JudgedRow = Pick<AgentStateRow, "capabilities" | "from_record"> & {
  readonly state?: string;
};

export function deliveryCapabilities(row: JudgedRow): readonly string[] {
  const listed = row.capabilities ?? [];
  const recorded = row.from_record === true || row.state === "stopped";
  return recorded && listed.length === 0 ? DELIVERY_CAPABILITIES : listed;
}

export function capabilitiesForTarget(
  target: string | null | undefined,
  agents: readonly (JudgedRow & Pick<AgentStateRow, "roles" | "session_id">)[] | undefined
): readonly string[] | undefined {
  if (target === null || target === undefined || agents === undefined) return undefined;
  if (target.startsWith("session:")) {
    const held = agents.find((agent) => `session:${agent.session_id}` === target);
    return held === undefined ? undefined : deliveryCapabilities(held);
  }
  if (target.startsWith("role:")) {
    const role = target.slice("role:".length);
    const held = agents.find((agent) => (agent.roles ?? []).includes(role));
    return held === undefined ? undefined : deliveryCapabilities(held);
  }
  return undefined;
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
  readonly neverTried?: boolean;
  readonly takenLater?: boolean;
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

interface TargetAttempt {
  readonly attempt: number;
  readonly state: string;
  readonly target?: string;
}

export function takenLater(row: TargetAttempt, rows: readonly TargetAttempt[]): boolean {
  return rows.some(
    (later) =>
      later.target === row.target &&
      later.attempt > row.attempt &&
      (later.state === "sent" || later.state === "queued")
  );
}

interface MentionAttemptRow {
  readonly attempt: number;
  readonly state: string;
  readonly target: string;
}

export type CommentDeliveryAttempt = Omit<CommentDelivery, "delivery" | "state"> & {
  readonly answeredWithError: boolean;
  readonly delivery: MessageDeliveryMode;
  readonly state: DeliveryOutcome["state"];
};

export function commentDeliveries(
  deliveries: readonly CommentDelivery[]
): CommentDeliveryAttempt[] {
  return deliveries.map((row) => ({
    ...row,
    answeredWithError: rowAnsweredWithError(row),
    delivery: deliveryMode(row.delivery) ?? "steer",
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
    attempt.takenLater !== true &&
    insideDuplicateWindow(attempt.createdAt, now)
  );
}

export function resendable(deleted: PostDeletion | null | undefined): boolean {
  return deleted === null || deleted === undefined;
}

export const duplicateText = `Already sent by an earlier attempt, so not sent again ${unlessRestarted}`;

export const endedByDeleteText = "Ended by the post's delete";

export const queuedWait = `Its agent is not running. The listener delivers the message if the agent starts within ${DELIVERY_DUPLICATE_WINDOW_HOURS} hours.`;

export function queuedParts(session: AgentPart): AgentPart[] {
  return ["Queued for ", session, `. ${queuedWait}`];
}

export function acceptedParts(session: AgentPart, mode: MessageDeliveryMode): AgentPart[] {
  return [
    "Accepted by ",
    session,
    ` (${MODE_LABELS[mode]}), not yet confirmed in its conversation`,
  ];
}

const acceptedTurn = "Accepted as a turn of the live conversation";

export const acceptedTurnText = `${acceptedTurn}, not yet confirmed in it.`;

export const answeredTurnText = `${acceptedTurn}.`;

const runsTwice = "Sending it again may run it twice.";

export const unknownReadFact = "Dispatch does not know whether the agent read this message.";

export const unknownReadText = `${unknownReadFact} ${runsTwice}`;

export const closedBeforeSeenText = `The session reported that it closed before the agent saw this message. ${runsTwice}`;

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

export const DEFERRED_FOR_ROLE_WINDOW_MS = 3_600_000;

const ROLE_SERVICE_KEEP_HOURS = 72;

export const ROLE_SERVICE_KEEP_MS = ROLE_SERVICE_KEEP_HOURS * 3_600_000;

const noHolder = "No live session is its holder.";

export const deferredForRoleWait = `${noHolder} The listener defers the message for its next holder, for one hour.`;

export function deferredForRoleWaitBy(deferredBy: DeferredBy | null | undefined): string {
  switch (deferredBy) {
    case "listener":
      return deferredForRoleWait;
    case "role_service":
      return `${noHolder} The role service defers the message for its next holder, for ${ROLE_SERVICE_KEEP_HOURS} hours.`;
    default:
      return `${noHolder} The listener defers the message for its next holder.`;
  }
}

export function deferredForRoleWindowMs(deferredBy: DeferredBy | null | undefined): number {
  return deferredBy === "role_service" ? ROLE_SERVICE_KEEP_MS : DEFERRED_FOR_ROLE_WINDOW_MS;
}

export function deferredForRole(
  target: string | null | undefined,
  sessionId: string | null | undefined
): boolean {
  return (sessionId ?? "") === "" && target?.startsWith("role:") === true;
}

export function deferredForRoleParts(
  role: AgentPart,
  deferredBy: DeferredBy | null | undefined
): AgentPart[] {
  return ["Queued for ", role, `. ${deferredForRoleWaitBy(deferredBy)}`];
}

export function queuedAttemptParts(
  recipient: AgentPart,
  deferred: boolean,
  deferredBy: DeferredBy | null | undefined
): AgentPart[] {
  return deferred ? deferredForRoleParts(recipient, deferredBy) : queuedParts(recipient);
}

function isPossiblyDeliveredCause(cause: string): boolean {
  return (
    cause.includes(POSSIBLY_DELIVERED_WORDS) ||
    POSSIBLY_DELIVERED_CAUSES.some((known) => cause === known || cause.endsWith(` ${known}`))
  );
}

export function safeRetryGuidance(surface: "card" | "mention", cause?: string | null): string {
  const possiblyDelivered =
    cause === HIDDEN_DELIVERY_CAUSE || (cause != null && isPossiblyDeliveredCause(cause));
  if (surface === "mention") {
    return possiblyDelivered
      ? "Retry sends it again, so the session can get it twice."
      : "Retry sends it again.";
  }
  const safe = `Retry won't deliver it twice ${unlessRestarted}`;
  if (!possiblyDelivered) return `${safe}.`;
  return `${safe}; sending in a different mode delivers it again.`;
}

export function answeredWithErrorGuidance(surface: "card" | "mention"): string {
  const answered = "The session answered with an error";
  return surface === "card"
    ? `${answered}; send it in another mode instead.`
    : `${answered}; mention it in a new comment to send it again.`;
}

export function failureGuidance(
  attempt: DeliveryOutcome & { readonly error?: string | null },
  surface: "card" | "mention",
  now: number = Date.now()
): string | undefined {
  if (attempt.neverTried === true || attempt.takenLater === true) return undefined;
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
