import { useMemo, useRef } from "react";

import { type AnswerSent, useAnswersSent } from "../inbox/outstanding-answers";
import type { ConversationNode } from "./conversation-wire";

function pressOf(answer: AnswerSent): string {
  return `${answer.askId}\u0000${answer.at}`;
}

export function useNodesWithSentAnswers(
  nodes: readonly ConversationNode[],
  reader: string | undefined
): readonly ConversationNode[] {
  const sent = useAnswersSent();
  const readWhenLanded = useRef(new Map<string, readonly ConversationNode[]>());
  return useMemo(() => {
    const landedOn = readWhenLanded.current;
    const listed = new Set(sent.map(pressOf));
    for (const press of landedOn.keys()) {
      if (!listed.has(press)) landedOn.delete(press);
    }
    if (reader === undefined) return nodes;
    const drawn = new Map<string, AnswerSent>();
    for (const answer of sent) {
      if (!answer.landed) continue;
      const press = pressOf(answer);
      if (!landedOn.has(press)) landedOn.set(press, nodes);
      if (landedOn.get(press) !== nodes) continue;
      drawn.set(answer.askId, answer);
    }
    if (drawn.size === 0) return nodes;
    return nodes.map((node) => {
      const answer = node.kind === "ask" ? drawn.get(node.id) : undefined;
      if (answer === undefined) return node;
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
