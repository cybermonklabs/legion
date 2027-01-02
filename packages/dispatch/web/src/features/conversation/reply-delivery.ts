import type { Comment, Message } from "@legion/contracts";
import { createContext, useContext } from "react";

import { deliveryAttempts } from "../agents/attempts";
import type { AgentPart } from "../refs/AgentName";
import { targetPart } from "./delivery";
import { unsentParts } from "./delivery-headline";

type StoredReply = Pick<Comment, "deliveries" | "id">;
type SentReply = StoredReply | Pick<Message, "deliveries" | "id" | "target">;

export const StoredReplies = createContext<readonly StoredReply[]>([]);

function isPost(answer: unknown): answer is SentReply {
  return typeof answer === "object" && answer !== null && "deliveries" in answer;
}

export function useUnsentReply(answer: unknown): readonly AgentPart[] | undefined {
  const stored = useContext(StoredReplies);
  if (!isPost(answer)) return undefined;
  const post: SentReply = stored.find((reply) => reply.id === answer.id) ?? answer;
  const postTarget = "target" in post ? post.target : null;
  return unsentParts(
    (post.deliveries ?? []).flatMap((attempt) => {
      const target = "target" in attempt ? attempt.target : postTarget;
      return deliveryAttempts([attempt], targetPart(target), target);
    })
  );
}
