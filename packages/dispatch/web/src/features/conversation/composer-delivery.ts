import type { DeliveryCapability } from "@legion/contracts";
import type { AgentText } from "../refs/AgentName";
import type { DraftParties } from "../refs/draft-party-markdown";
import { partyOfAddress } from "../refs/party-mention";
import type { MentionOption } from "../refs/party-options";
import type { ComposerOwner, ReplyTarget } from "./composer-model";
import { deliveryModesOf, plainDelivery, replyDelivery } from "./delivery";
import { type DeliveryPlan, deliveryPlan } from "./send-request";

export function oneOrMany(named: readonly unknown[]): "many" | "one" {
  return named.length > 1 ? "many" : "one";
}

type DeliveryReply = Pick<ReplyTarget, "parentKind" | "thread"> | null;
type DeliveryOption = Pick<MentionOption, "capabilities" | "target" | "title">;

/** Whom the post goes to: in a thread its party, then each agent that the text adds. */
export function effectiveTargetsOf(
  owner: ComposerOwner,
  replyTo: DeliveryReply,
  parties: Pick<DraftParties, "targets">
): readonly string[] {
  if (owner.kind === "session") return [`session:${owner.sessionId}`];
  if (replyTo?.thread === undefined) return parties.targets;
  return [...new Set([replyTo.thread.target, ...parties.targets])];
}

/** Whose capabilities pick the post's mode: in a thread its party's alone. */
export function modeTargetsOf(
  owner: ComposerOwner,
  replyTo: DeliveryReply,
  parties: Pick<DraftParties, "targets">
): readonly string[] {
  const targets = effectiveTargetsOf(owner, replyTo, parties);
  return replyTo?.thread === undefined ? targets : targets.slice(0, 1);
}

export function resolvePlainDelivery(
  owner: ComposerOwner,
  replyTo: DeliveryReply,
  parties: Pick<DraftParties, "targets">,
  options: readonly DeliveryOption[]
) {
  const targetOptions = effectiveTargetsOf(owner, replyTo, parties).flatMap(
    (target) => options.find((candidate) => candidate.target === target) ?? []
  );
  const modeTargets = modeTargetsOf(owner, replyTo, parties);
  const taken = targetOptions
    .filter((option) => modeTargets.includes(option.target))
    .map((option) => option.capabilities);
  const plainMode = plainDelivery(taken);
  const own = replyTo?.thread?.delivery;
  const threadMode = own === undefined ? undefined : replyDelivery(own, taken[0] ?? []);
  return { plainMode, targetOptions, threadMode };
}

/** `replyTo` with its thread in `mode`, as the request of a reply keeps it. */
export function replyInMode(
  replyTo: ReplyTarget | null,
  mode: DeliveryCapability | undefined
): ReplyTarget | null {
  return replyTo?.thread === undefined || mode === undefined
    ? replyTo
    : { ...replyTo, thread: { ...replyTo.thread, delivery: mode } };
}

export interface PlainModes {
  readonly plainMode: DeliveryCapability;
  readonly threadMode: DeliveryCapability | undefined;
}

interface InheritedDeliveryInput extends PlainModes {
  readonly heldPicked: DeliveryCapability | undefined;
  readonly owner: ComposerOwner;
  readonly parties: Pick<DraftParties, "named">;
}

interface OutboundDeliveryInput extends InheritedDeliveryInput {
  readonly body: string;
  readonly replyTo: DeliveryReply;
  readonly targetOptions: readonly DeliveryOption[];
}

function inheritedDeliveryOf({
  heldPicked,
  owner,
  parties,
  plainMode,
  threadMode,
}: InheritedDeliveryInput): DeliveryCapability | undefined {
  return (
    heldPicked ?? threadMode ?? (owner.kind === "session" || parties.named ? plainMode : undefined)
  );
}

export function resolveOutbound(preparedBody: string, input: InheritedDeliveryInput): DeliveryPlan {
  const { heldPicked } = input;
  return heldPicked === undefined
    ? deliveryPlan(preparedBody, inheritedDeliveryOf(input))
    : { body: preparedBody, delivery: heldPicked };
}

function plainNoticeOf(
  sendsPlain: boolean,
  plainMode: DeliveryCapability,
  outbound: DeliveryPlan,
  body: string,
  targetOptions: readonly DeliveryOption[]
): DeliveryOption[] {
  if (
    !sendsPlain ||
    plainMode === "steer" ||
    outbound.delivery !== plainMode ||
    outbound.body !== body
  ) {
    return [];
  }
  return targetOptions.filter(
    (option) =>
      deliveryModesOf(option.capabilities).length > 0 && !option.capabilities.includes("steer")
  );
}

export function resolveOutboundDelivery(outbound: DeliveryPlan, input: OutboundDeliveryInput) {
  const { body, heldPicked, owner, parties, plainMode, replyTo, targetOptions, threadMode } = input;
  const sendsPlain =
    heldPicked === undefined &&
    (threadMode === undefined
      ? owner.kind === "session" || parties.named
      : threadMode !== replyTo?.thread?.delivery);
  const outboundMode = outbound.delivery;
  const unsupportedOptions =
    outboundMode === undefined
      ? []
      : targetOptions.filter((option) => !option.capabilities.includes(outboundMode));
  const unsupported = unsupportedOptions.length > 0;
  const deaf =
    unsupported &&
    unsupportedOptions.every((option) => deliveryModesOf(option.capabilities).length === 0);
  const plainNotice = plainNoticeOf(
    sendsPlain,
    threadMode ?? plainMode,
    outbound,
    body,
    targetOptions
  );
  const alternatives = (["btw", "aside"] as const).filter(
    (mode) =>
      unsupported &&
      mode !== outboundMode &&
      targetOptions.every((option) => option.capabilities.includes(mode))
  );
  return {
    outboundMode,
    unsupportedOptions,
    unsupported,
    deaf,
    plainNotice,
    alternatives,
  };
}

export function targetNameOf(
  target: string,
  options: readonly Pick<MentionOption, "sessionTitle" | "target">[],
  sessionShown: AgentText["sessionShown"]
): string {
  const party = partyOfAddress(target);
  if (party?.kind === "role") return party.role;
  if (party?.kind !== "agent-session") return target;
  const option = options.find((candidate) => candidate.target === target);
  return sessionShown(party.session, option?.sessionTitle);
}
