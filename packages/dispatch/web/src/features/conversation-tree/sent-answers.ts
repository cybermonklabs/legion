import { useMemo, useRef } from "react";

import { type AnswerSent, useAnswersSent } from "../inbox/outstanding-answers";
import type { ConversationNode } from "./conversation-wire";

function pressOf(answer: AnswerSent): string {
  return `${answer.askId}\u0000${answer.at}`;
}

/** The read, with each answer the server has taken from the reader drawn on its question at once:
    the answer row stands from that moment and the question shows its options as answered, until
    the next read comes back and holds it. While the answer is out the form stays, so a refusal
    is said in the form, beside the reader's choice and words. */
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
