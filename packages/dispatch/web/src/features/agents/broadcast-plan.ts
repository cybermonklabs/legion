import {
  DELIVERY_CAPABILITIES,
  MAX_BROADCAST_RECIPIENTS,
} from "@legion/contracts/dispatch-api-constants";

import { AGENT_LIST_REFILLING } from "../../api/client";
import type { Agent, MessageDeliveryMode } from "../../api/types";
import { MODE_LABELS } from "../conversation/delivery";
import type { AgentPart } from "../refs/AgentName";
import { ownWords } from "../threads/quote-reply";
import type { Unseen } from "../writes/keyed-write";

export interface BroadcastExclusionPlan {
  readonly agent: Agent | undefined;
  readonly reason: string;
  readonly sessionID: string;
}

export interface BroadcastUncheckedRecipient {
  readonly reason: string;
  readonly sessionID: string;
}

export interface BroadcastPlan {
  readonly excluded: readonly BroadcastExclusionPlan[];
  readonly recipients: readonly string[];
  readonly unchecked: readonly BroadcastUncheckedRecipient[];
}

export interface BroadcastRequest {
  readonly body: string;
  readonly delivery: MessageDeliveryMode;
  readonly session_ids: string[];
}

export interface BroadcastRoster {
  readonly agents: readonly Agent[];
  readonly current: boolean;
  readonly refilling: boolean;
}

export interface BroadcastSendState {
  readonly label: string;
  readonly notice: readonly AgentPart[] | null;
  readonly refusal: readonly AgentPart[] | null;
  readonly refusalOnNotice: boolean;
}

function sessionsById(agents: readonly Agent[]): Map<string, Agent> {
  return new Map(agents.map((agent) => [agent.session_id, agent]));
}

const UNCHECKED = "unchecked";

function liveExclusion(
  sessionID: string,
  agent: Agent | undefined,
  delivery: MessageDeliveryMode,
  current: boolean
): BroadcastExclusionPlan | typeof UNCHECKED | undefined {
  if (agent !== undefined && (agent.capabilities ?? []).includes(delivery)) return undefined;
  if (!current) return UNCHECKED;
  if (agent === undefined) return undefined;
  return { agent, reason: `does not advertise ${MODE_LABELS[delivery]}`, sessionID };
}

function uncheckedReason(refilling: boolean): string {
  return refilling
    ? `couldn't check whether it is running. ${AGENT_LIST_REFILLING}`
    : "couldn't check whether it is running";
}

export function broadcastPlan(
  selected: ReadonlySet<string>,
  { agents, current, refilling }: BroadcastRoster,
  delivery: MessageDeliveryMode
): BroadcastPlan {
  const live = sessionsById(agents);
  const excluded: BroadcastExclusionPlan[] = [];
  const recipients: string[] = [];
  const unchecked: BroadcastUncheckedRecipient[] = [];
  for (const sessionID of selected) {
    const exclusion = liveExclusion(sessionID, live.get(sessionID), delivery, current);
    if (exclusion === undefined) {
      recipients.push(sessionID);
    } else if (exclusion === UNCHECKED) {
      recipients.push(sessionID);
      unchecked.push({ reason: uncheckedReason(refilling), sessionID });
    } else {
      excluded.push(exclusion);
    }
  }
  return { excluded, recipients, unchecked };
}

const NOT_IN_RESTORED_SEND = "not in the refused send; edit to include it";

function restoredBroadcastPlan(
  restored: BroadcastRequest,
  selected: ReadonlySet<string>,
  { agents, current, refilling }: BroadcastRoster
): BroadcastPlan {
  const live = sessionsById(agents);
  const named = new Set(restored.session_ids);
  const excluded: BroadcastExclusionPlan[] = [];
  for (const sessionID of selected) {
    if (named.has(sessionID)) continue;
    const agent = live.get(sessionID);
    const exclusion = liveExclusion(sessionID, agent, restored.delivery, current);
    excluded.push(
      exclusion === undefined || exclusion === UNCHECKED
        ? { agent, reason: NOT_IN_RESTORED_SEND, sessionID }
        : exclusion
    );
  }
  const unchecked = restored.session_ids.flatMap((sessionID) =>
    liveExclusion(sessionID, live.get(sessionID), restored.delivery, current) === UNCHECKED
      ? [{ reason: uncheckedReason(refilling), sessionID }]
      : []
  );
  return { excluded, recipients: [...restored.session_ids], unchecked };
}

export interface ComposedBroadcast {
  readonly input: BroadcastRequest;
  readonly key: string;
  readonly plan: BroadcastPlan;
  readonly unseen?: Unseen;
}

export interface RestoredBroadcast {
  readonly input: BroadcastRequest;
  readonly key: string;
}

export function composedBroadcast(
  composition: {
    readonly delivery: MessageDeliveryMode;
    readonly draft: string;
    readonly restored: RestoredBroadcast | null;
    readonly selected: ReadonlySet<string>;
    readonly sendKey: string;
    readonly unseen?: Unseen;
  },
  roster: BroadcastRoster
): ComposedBroadcast {
  const { delivery, draft, restored, selected, sendKey } = composition;
  if (restored !== null) {
    return {
      input: restored.input,
      key: restored.key,
      plan: restoredBroadcastPlan(restored.input, selected, roster),
      unseen: composition.unseen,
    };
  }
  const plan = broadcastPlan(selected, roster, delivery);
  return {
    input: { body: draft, delivery, session_ids: [...plan.recipients] },
    key: sendKey,
    plan,
    unseen: composition.unseen === undefined ? undefined : "elsewhere",
  };
}

export function excludedParts(
  excluded: readonly { sessionId: string; storedTitle: string | undefined; reason: string }[]
): AgentPart[] {
  const parts: AgentPart[] = ["Excluded: "];
  excluded.forEach(({ reason, sessionId, storedTitle }, index) => {
    if (index > 0) parts.push(", ");
    parts.push({ sessionId, storedTitle }, ` (${reason})`);
  });
  return parts;
}

function exclusionLine(
  excluded: readonly BroadcastExclusionPlan[],
  hint: string | null
): AgentPart[] {
  const parts = excludedParts(
    excluded.map((item) => ({
      reason: item.reason,
      sessionId: item.sessionID,
      storedTitle: item.agent?.title,
    }))
  );
  const tail = ". Nothing is sent to them, and no other mode is substituted.";
  parts.push(hint === null ? tail : `${tail} ${hint}`);
  return parts;
}

function uncheckedLine(unchecked: readonly BroadcastUncheckedRecipient[]): AgentPart[] {
  const parts: AgentPart[] = ["Not confirmed: "];
  unchecked.forEach(({ reason, sessionID }, index) => {
    if (index > 0) parts.push(", ");
    parts.push({ sessionId: sessionID, storedTitle: undefined }, ` (${reason})`);
  });
  parts.push(
    unchecked.length === 1
      ? ". It is still sent to, and the server checks it."
      : ". They are still sent to, and the server checks them."
  );
  return parts;
}

export function broadcastSendState(
  { excluded, recipients, unchecked }: BroadcastPlan,
  delivery: MessageDeliveryMode,
  body: string
): BroadcastSendState {
  const label = `Send to ${recipients.length}`;
  if (recipients.length > MAX_BROADCAST_RECIPIENTS) {
    const limit = `At most ${MAX_BROADCAST_RECIPIENTS} recipients per broadcast; this one would reach ${recipients.length}.`;
    return { label, notice: [limit], refusal: [limit], refusalOnNotice: true };
  }
  if (recipients.length > 0) {
    const lines = [
      ...(excluded.length === 0 ? [] : [exclusionLine(excluded, null)]),
      ...(unchecked.length === 0 ? [] : [uncheckedLine(unchecked)]),
    ];
    return {
      label,
      notice:
        lines.length === 0
          ? null
          : lines.flatMap((line, index) => (index === 0 ? line : [" ", ...line])),
      refusal: ownWords(body).trim() === "" ? ["Type a message first."] : null,
      refusalOnNotice: false,
    };
  }
  const lacking = excluded.flatMap((item) => (item.agent === undefined ? [] : [item.agent]));
  let best: { count: number; mode: MessageDeliveryMode } | undefined;
  for (const mode of DELIVERY_CAPABILITIES) {
    if (mode === delivery) continue;
    const count = lacking.filter((agent) => (agent.capabilities ?? []).includes(mode)).length;
    if (count > (best?.count ?? 0)) best = { count, mode };
  }
  const hint =
    best === undefined
      ? null
      : excluded.length === 1
        ? `Sending as ${MODE_LABELS[best.mode]} would reach it.`
        : `Sending as ${MODE_LABELS[best.mode]} would reach ${best.count} of them.`;
  const nobody = exclusionLine(excluded, hint);
  return { label: "No recipient", notice: nobody, refusal: nobody, refusalOnNotice: true };
}
