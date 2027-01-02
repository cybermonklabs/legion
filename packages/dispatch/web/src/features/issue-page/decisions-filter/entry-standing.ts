import type { Actor } from "@legion/contracts";
import { DECISION_STATE_WORDS } from "../../decision-card/decision-card-words";
import { type NodeState, nodeStateWord } from "../page-words";
import type { DecisionsEntry, NamedEntry } from "./decisions-parts";

interface EntryStanding {
  readonly token: NodeState;
  readonly words: string;
}

export function entryStanding(
  entry: DecisionsEntry | NamedEntry,
  nameOf: (actor: Actor) => string
): EntryStanding | undefined {
  const token =
    entry.kind === "ask"
      ? entry.node.state
      : entry.kind === "decision"
        ? entry.standing
        : undefined;
  if (token === undefined) return undefined;
  const keeper =
    token === "kept" && entry.kind === "decision" && entry.keptBy !== undefined
      ? nameOf(entry.keptBy)
      : undefined;
  return {
    token,
    words:
      keeper === undefined ? nodeStateWord(token) : `${DECISION_STATE_WORDS.kept_by} ${keeper}`,
  };
}
