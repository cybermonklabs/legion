import { useMemo, useRef } from "react";

import { type AnswerSent, useAnswersSent } from "../inbox/outstanding-answers";
import type { ConversationNode } from "./conversation-wire";

function pressOf(answer: AnswerSent): string {
  return `${answer.askId}\u0000${answer.at}`;
}

/** The read, with each answer the reader has sent drawn on its question from the press on: the
    answer row stands at once and the question shows its options as answered. An answer the server
    has taken is drawn until the next read comes back, which holds it; a refused one goes. */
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
      const press = pressOf(answer);
      if (answer.landed) {
        if (!landedOn.has(press)) landedOn.set(press, nodes);
        if (landedOn.get(press) !== nodes) continue;
      }
      drawn.set(answer.askId, answer);
    }
    if (drawn.size === 0) return nodes;
    return nodes.map((node) => {
      const answer =
        node.kind === "ask" && node.answer === undefined ? drawn.get(node.id) : undefined;
      return answer === undefined
        ? node
        : {
            ...node,
            answer: {
              at: new Date(answer.at).toISOString(),
              by: { id: reader, kind: "user" },
              selected: answer.selected,
              text: answer.text,
            },
          };
    });
  }, [nodes, reader, sent]);
}
