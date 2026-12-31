import { createContext, useContext } from "react";

import type { Comment } from "../../api/types";
import { deliveryAttempts } from "../agents/attempts";
import type { AgentPart } from "../refs/AgentName";
import { targetPart } from "./delivery";
import { unsentParts } from "./delivery-headline";

type StoredReply = Pick<Comment, "deliveries" | "id">;

export const StoredReplies = createContext<readonly StoredReply[]>([]);

function isPost(answer: unknown): answer is StoredReply {
  return typeof answer === "object" && answer !== null && "deliveries" in answer;
}

export function useUnsentReply(answer: unknown): readonly AgentPart[] | undefined {
  const stored = useContext(StoredReplies);
  if (!isPost(answer)) return undefined;
  const { deliveries } = stored.find((reply) => reply.id === answer.id) ?? answer;
  return unsentParts(
    (deliveries ?? []).flatMap((attempt) => deliveryAttempts([attempt], targetPart(attempt.target)))
  );
}
