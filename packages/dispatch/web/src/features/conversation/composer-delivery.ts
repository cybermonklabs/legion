import type { DeliveryCapability } from "../../api/types";
import type { AgentText } from "../refs/AgentName";
import { partyOfAddress } from "../refs/party-mention";
import type { MentionOption } from "../refs/party-options";
import type { DraftParties } from "../refs/party-references";
import type { ComposerKind, ComposerOwner, ReplyTarget } from "./composer-model";
import { deliveryModesOf, plainDelivery } from "./delivery";
import { type DeliveryPlan, deliveryPlan } from "./send-request";

/** Which of a notice's words fit the sessions it names: those of one, or of many. */
export function oneOrMany(named: readonly unknown[]): "many" | "one" {
  return named.length > 1 ? "many" : "one";
}

type DeliveryReply = Pick<ReplyTarget, "parentKind" | "thread"> | null;
type DeliveryOption = Pick<MentionOption, "capabilities" | "target" | "title">;

/** The addresses a send reaches: a session's own thread's session, a message reply's thread
 *  target, else the parties the draft names. */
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

/** Whether a send of the draft goes in a mode read from the parties it names
 *  (`resolvePlainDelivery`), and the draft names one that a send is delivered to: a comment or a
 *  suggestion, never an edit or a question, which carry no mode, nor a message in a session's own
 *  thread, whose one party is fixed, or a reply to a message, which goes in its thread's mode. A
 *  person is delivered nothing, so a draft that names only people names no such party. */
export function modeFromDraftParties(
  send: {
    readonly edit: unknown;
    readonly kind: ComposerKind;
    readonly owner: ComposerOwner;
    readonly replyTo: DeliveryReply;
  },
  parties: Pick<DraftParties, "targets">
): boolean {
  return (
    send.edit === undefined &&
    send.kind !== "ask" &&
    send.owner.kind !== "session" &&
    send.replyTo?.parentKind !== "message" &&
    parties.targets.length > 0
  );
}

/** A message with no command goes as Send, or in the mode every addressed session takes. */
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

/** What Send puts on the wire for `preparedBody` - the comment a host prepares from the draft,
 *  else the draft: the mode a held send picked, with the body as written, or the mode the body's
 *  own command, the reply's thread or the addressed sessions give it. */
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
  // A session that advertises no mode gets its own warning, not this line.
  return targetOptions.filter(
    (option) =>
      deliveryModesOf(option.capabilities).length > 0 && !option.capabilities.includes("steer")
  );
}

/** The recipients and modes the notices about `outbound` describe. */
export function resolveOutboundDelivery(outbound: DeliveryPlan, input: OutboundDeliveryInput) {
  const { body, heldPicked, owner, parties, plainMode, replyTo, targetOptions } = input;
  // A reply to a thread keeps its mode. A picked mode sends the body as written.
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
  // Sessions that list no known mode take no message in any mode.
  const deaf =
    unsupported &&
    unsupportedOptions.every((option) => deliveryModesOf(option.capabilities).length === 0);
  const plainNotice = plainNoticeOf(sendsPlain, plainMode, outbound, body, targetOptions);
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
    plainNotice,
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
