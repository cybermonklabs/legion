import type {
  AgentStreamPlan,
  AgentStreamSubagent,
  AgentStreamSubagentState,
  AgentStreamTurnFrame,
} from "@legion/contracts";
import { agentStreamSubagentEnded } from "@legion/contracts/agent-stream-tools";
import { useEffect, useRef, useState } from "react";

import { currentPlanEntry } from "./plan-subagents";

/** What the view's live region watches: the to-do list, the subagents, the turn and the calls
 *  of a question that waits for the person. A call's status is not among them: it is text in the
 *  call's header, and a region that read it would read the whole thread aloud as it streams. */
export interface Watched {
  readonly plan: AgentStreamPlan | undefined;
  readonly subagents: readonly AgentStreamSubagent[] | undefined;
  readonly turn: AgentStreamTurnFrame | undefined;
  readonly questions: readonly string[];
}

interface Seen {
  readonly current: string | undefined;
  readonly states: ReadonlyMap<string, AgentStreamSubagentState>;
  readonly turn: AgentStreamTurnFrame | undefined;
}

function seenOf({ plan, subagents, turn }: Watched): Seen {
  return {
    current: plan === undefined ? undefined : currentPlanEntry(plan)?.content,
    states: new Map(subagents?.map((subagent) => [subagent.id, subagent.state])),
    turn,
  };
}

/** The words for a subagent that has stopped, by how its runtime says it stopped. */
const ENDED_WORDS: Readonly<Partial<Record<AgentStreamSubagentState, string>>> = {
  completed: "finished",
  failed: "failed",
  incomplete: "stopped before it finished",
};

/**
 * What changed between two readings that the live region says: a new current entry of the to-do
 * list, a subagent seen running that has stopped, a turn that ran and has ended, and once each a
 * question that waits for the person. A reading of a view that has only just drawn its replay has
 * nothing before it to change from, so it says only a waiting question.
 */
function announcements(before: Seen | undefined, watched: Watched, asked: Set<string>): string[] {
  const now = seenOf(watched);
  const lines: string[] = [];
  if (before !== undefined) {
    if (
      before.current !== undefined &&
      now.current !== undefined &&
      now.current !== before.current
    ) {
      lines.push(`Current to-do: ${now.current}.`);
    }
    for (const subagent of watched.subagents ?? []) {
      const was = before.states.get(subagent.id);
      const words = ENDED_WORDS[subagent.state];
      if (words !== undefined && was !== undefined && !agentStreamSubagentEnded(was)) {
        lines.push(`Subagent ${subagent.title} ${words}.`);
      }
    }
    if (
      before.turn?.running === true &&
      (now.turn?.running === false ||
        (now.turn?.running === true && now.turn.turnId !== before.turn.turnId))
    ) {
      lines.push("The agent's turn ended.");
    }
  }
  const newQuestion = watched.questions.filter((id) => !asked.has(id));
  for (const id of newQuestion) asked.add(id);
  if (newQuestion.length > 0) lines.push("The agent is waiting for your answer");
  return lines;
}

/** The sentence the view's one polite live region holds: the last change `announcements` found,
 *  after `name` where the page shows more than one live view, so a reader knows whose it is. */
export function useLiveAnnouncement(watched: Watched, name: string | undefined): string {
  const seen = useRef<Seen | undefined>(undefined);
  const asked = useRef(new Set<string>());
  const [said, setSaid] = useState("");
  useEffect(() => {
    const lines = announcements(seen.current, watched, asked.current);
    seen.current = seenOf(watched);
    if (lines.length > 0) {
      const words = lines.join(" ");
      setSaid(name === undefined ? words : `${name}: ${words}`);
    }
  });
  return said;
}
