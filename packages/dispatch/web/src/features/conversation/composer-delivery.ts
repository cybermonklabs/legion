import type { DeliveryCapability } from "@legion/contracts";
import type { AgentText } from "../refs/AgentName";
import type { DraftParties } from "../refs/draft-party-markdown";
import { partyOfAddress } from "../refs/party-mention";
import type { MentionOption } from "../refs/party-options";
import type { ComposerOwner, ReplyTarget } from "./composer-model";
import { deliveryModesOf, plainDelivery } from "./delivery";
import { type DeliveryPlan, deliveryPlan } from "./send-request";

export function oneOrMany(named: readonly unknown[]): "many" | "one" {
  return named.length > 1 ? "many" : "one";
}

type DeliveryReply = Pick<ReplyTarget, "parentKind" | "thread"> | null;
type DeliveryOption = Pick<MentionOption, "capabilities" | "target" | "title">;

export function effectiveTargetsOf(
  owner: ComposerOwner,
  replyTo: DeliveryReply,
  parties: Pick<DraftParties, "targets">
): readonly string[] {
  if (owner.kind === "session") return [`session:${owner.sessionId}`];
  if (replyTo?.parentKind === "message" && replyTo.thread !== undefined) {
    return [replyTo.thread.target];
  }
  return parties.targets;
}

export function resolvePlainDelivery(
  owner: ComposerOwner,
  replyTo: DeliveryReply,
  parties: Pick<DraftParties, "targets">,
  options: readonly DeliveryOption[]
) {
  const effectiveTargets = effectiveTargetsOf(owner, replyTo, parties);
  const targetOptions: DeliveryOption[] = [];
  for (const target of effectiveTargets) {
    const option = options.find((candidate) => candidate.target === target);
    if (option !== undefined) targetOptions.push(option);
  }
  const plainMode = plainDelivery(targetOptions.map((option) => option.capabilities));
  return { targetOptions, plainMode };
}

interface InheritedDeliveryInput {
  readonly heldPicked: DeliveryCapability | undefined;
  readonly owner: ComposerOwner;
  readonly parties: Pick<DraftParties, "named">;
  readonly plainMode: DeliveryCapability;
  readonly replyTo: DeliveryReply;
}

interface OutboundDeliveryInput extends InheritedDeliveryInput {
  readonly body: string;
  readonly targetOptions: readonly DeliveryOption[];
}

function inheritedDeliveryOf({
  heldPicked,
  owner,
  parties,
  plainMode,
  replyTo,
}: InheritedDeliveryInput): DeliveryCapability | undefined {
  if (heldPicked !== undefined) return heldPicked;
  if (owner.kind === "session") return replyTo?.thread?.delivery ?? plainMode;
  if (replyTo?.parentKind === "message") return replyTo.thread?.delivery;
  return parties.named ? plainMode : undefined;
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
  const { body, heldPicked, owner, parties, plainMode, replyTo, targetOptions } = input;
  const sendsPlain =
    heldPicked === undefined &&
    (owner.kind === "session"
      ? replyTo?.thread?.delivery === undefined
      : replyTo?.parentKind !== "message" && parties.named);
  const outboundMode = outbound.delivery;
  const unsupportedOptions =
    outboundMode === undefined
      ? []
      : targetOptions.filter((option) => !option.capabilities.includes(outboundMode));
  const unsupported = unsupportedOptions.length > 0;
  const deaf =
    unsupported &&
    unsupportedOptions.every((option) => deliveryModesOf(option.capabilities).length === 0);
  const plainNotice = plainNoticeOf(sendsPlain, plainMode, outbound, body, targetOptions);
  const alternatives = (["btw", "aside"] as const).filter(
    (mode) =>
      unsupported &&
      mode !== outboundMode &&
      unsupportedOptions.every((option) => option.capabilities.includes(mode))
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
