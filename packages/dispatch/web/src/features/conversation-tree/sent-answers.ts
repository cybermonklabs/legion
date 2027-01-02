import { useMemo } from "react";

import { type AnswerSent, useAnswersSent } from "../inbox/outstanding-answers";
import type { ConversationNode } from "./conversation-wire";

function holdsAnswer({ answer }: ConversationNode, { storedAt }: AnswerSent): boolean {
  if (answer === undefined) return false;
  return (
    storedAt === undefined ||
    answer.at === undefined ||
    Date.parse(answer.at) >= Date.parse(storedAt)
  );
}

export function useNodesWithSentAnswers(
  nodes: readonly ConversationNode[],
  reader: string | undefined
): readonly ConversationNode[] {
  const sent = useAnswersSent();
  return useMemo(() => {
    const landed = new Map(
      sent.filter((answer) => answer.landed).map((answer) => [answer.askId, answer])
    );
    if (reader === undefined || landed.size === 0) return nodes;
    return nodes.map((node) => {
      const answer = node.kind === "ask" ? landed.get(node.id) : undefined;
      if (answer === undefined || holdsAnswer(node, answer)) return node;
      const at = new Date(answer.at).toISOString();
      const kept = node.answer ?? {
        at,
        by: { id: reader, kind: "user" as const },
        first_at: at,
      };
      return {
        ...node,
        answer: {
          at: kept.at,
          by: kept.by,
          first_at: kept.first_at,
          selected: [...answer.selected],
          text: answer.text,
        },
      };
    });
  }, [nodes, reader, sent]);
}
