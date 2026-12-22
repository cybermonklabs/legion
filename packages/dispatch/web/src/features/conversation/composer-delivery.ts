import type { DeliveryCapability } from "../../api/types";
import type { AgentText } from "../refs/AgentName";
import { partyOfAddress } from "../refs/party-mention";
import type { MentionOption } from "../refs/party-options";
import type { DraftParties } from "../refs/party-references";
import type { ComposerOwner, ReplyTarget } from "./composer-model";
import { deliveryModesOf } from "./delivery";
import { type DeliveryPlan, deliveryPlan } from "./send-request";

/** Which of a notice's words fit the sessions it names: those of one, or of many. */
export function oneOrMany(named: readonly unknown[]): "many" | "one" {
  return named.length > 1 ? "many" : "one";
}

type DeliveryReply = Pick<ReplyTarget, "parentKind" | "thread"> | null;
type DeliveryOption = Pick<MentionOption, "capabilities" | "target" | "title">;

/** The addresses a send reaches: a session's own thread's session, the one mention of an agent
 *  thread's root or a message reply's thread target (`ReplyTarget.thread`), else the parties the
 *  draft names. */
export function effectiveTargetsOf(
  owner: ComposerOwner,
  replyTo: DeliveryReply,
  parties: Pick<DraftParties, "targets">
): readonly string[] {
  if (owner.kind === "session") return [`session:${owner.sessionId}`];
  if (replyTo?.thread !== undefined) return [replyTo.thread.target];
  return parties.targets;
}

/** The sessions a send addresses, as the mention options know them, and the mode a message with
 *  no command goes in: Send, whatever they advertise, so a session that takes another mode is
 *  named with the command that picks it (`resolveOutboundDelivery`). */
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
  return { targetOptions, plainMode: "steer" as const };
}

interface InheritedDeliveryInput {
  readonly heldPicked: DeliveryCapability | undefined;
  readonly owner: ComposerOwner;
  readonly parties: Pick<DraftParties, "named">;
  readonly plainMode: DeliveryCapability;
  readonly replyTo: DeliveryReply;
}

function inheritedDeliveryOf({
  heldPicked,
  owner,
  parties,
  plainMode,
  replyTo,
}: InheritedDeliveryInput): DeliveryCapability | undefined {
  if (heldPicked !== undefined) return heldPicked;
  if (owner.kind === "session" || replyTo?.thread !== undefined) {
    return replyTo?.thread?.delivery ?? plainMode;
  }
  return parties.named ? plainMode : undefined;
}

/** What Send puts on the wire for `preparedBody` - the comment a host prepares from the draft,
 *  else the draft: the mode a held send picked, with the body as written, or the mode the body's
 *  own command gives it, else the reply's thread's or the plain mode. */
export function resolveOutbound(preparedBody: string, input: InheritedDeliveryInput): DeliveryPlan {
  const { heldPicked } = input;
  return heldPicked === undefined
    ? deliveryPlan(preparedBody, inheritedDeliveryOf(input))
    : { body: preparedBody, delivery: heldPicked };
}

/** The recipients and modes the notices about `outbound` describe: the addressed sessions that do
 *  not take its mode, whether none of them takes any mode (`deaf`), and the modes each of them
 *  takes instead, which the notice names by their commands. */
export function resolveOutboundDelivery(
  outbound: DeliveryPlan,
  targetOptions: readonly DeliveryOption[]
) {
  const outboundMode = outbound.delivery;
  const unsupportedOptions =
    outboundMode === undefined
      ? []
      : targetOptions.filter((option) => !option.capabilities.includes(outboundMode));
  const unsupported = unsupportedOptions.length > 0;
  // Sessions that list no known mode take no message in any mode.
  const deaf =
    unsupported &&
    unsupportedOptions.every((option) => deliveryModesOf(option.capabilities).length === 0);
  // Only suggest modes that every recipient refusing the current mode takes.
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
    alternatives,
  };
}

/** The issue page names a role directly and a session as the page shows it, not by its address. */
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
