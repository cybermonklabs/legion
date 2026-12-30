import { createContext, useContext } from "react";

import type { Message } from "../../api/types";
import { deliveryAttempts } from "../agents/attempts";
import { type AgentPart, sessionPart } from "../refs/AgentName";
import { unsentParts } from "./TargetedMessageCard";

type StoredReply = Pick<Message, "deliveries" | "id" | "target">;

export const StoredReplies = createContext<readonly StoredReply[]>([]);

function isMessage(answer: unknown): answer is StoredReply {
  return typeof answer === "object" && answer !== null && "in_reply_to" in answer;
}

export function useUnsentReply(answer: unknown): readonly AgentPart[] | undefined {
  const stored = useContext(StoredReplies);
  if (!isMessage(answer)) return undefined;
  const { deliveries, target } = stored.find((reply) => reply.id === answer.id) ?? answer;
  const attempts = deliveryAttempts(deliveries ?? [], target ?? sessionPart(null), target);
  return unsentParts(attempts);
}
