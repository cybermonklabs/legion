import type { MessageDelivery, MessageDeliveryMode } from "@legion/contracts";
import {
  DELIVERY_ATTEMPT_STATES,
  DELIVERY_CAPABILITIES,
  type DeliveryAttemptState,
} from "@legion/contracts/dispatch-api-constants";
import {
  DELIVERY_DUPLICATE_WINDOW_HOURS,
  DELIVERY_DUPLICATE_WINDOW_MS,
} from "@legion/contracts/dispatch-api-limits";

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
  readonly error?: MessageDelivery["error"];
  readonly acceptedAs?: MessageDelivery["accepted_as"];
  readonly writeReceipt?: MessageDelivery["write_receipt"];
  readonly writeReceiptExpiredAt?: MessageDelivery["write_receipt_expired_at"];
  readonly answeredWithError?: boolean;
  readonly replyId?: MessageDelivery["reply_id"];
  readonly withdrawnAt?: MessageDelivery["withdrawn_at"];
  readonly heldReason?: MessageDelivery["held_reason"];
  readonly replyReason?: MessageDelivery["reply_reason"];
  readonly handoff?: MessageDelivery["handoff"];
  readonly taken?: MessageDelivery["taken"];
  readonly sessionGone?: boolean;
}

export function rowAnsweredWithError(row: {
  readonly state: string;
  readonly envelope_id: string | null;
  readonly write_receipt?: MessageDelivery["write_receipt"];
}): boolean {
  return row.state === "failed" && row.envelope_id !== null && row.write_receipt == null;
}

export const unlessRestarted = "unless the session restarted since it was sent";

export function insideDuplicateWindow(createdAt: string, now: number): boolean {
  const age = now - Date.parse(createdAt);
  return Number.isFinite(age) && age < DELIVERY_DUPLICATE_WINDOW_MS;
}

export function resendable(deleted: PostDeletion | null | undefined): boolean {
  return deleted === null || deleted === undefined;
}

export const duplicateText = `Delivered by an earlier attempt, so not delivered again ${unlessRestarted}`;

export const endedByDeleteText = "Ended by the post's delete";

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
