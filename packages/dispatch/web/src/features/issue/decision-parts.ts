import type { DecisionEntry } from "@legion/contracts";
import { newestTimeFirst } from "../../lib/timestamps";
import { isPersonDecision } from "./decision-entries";

export const DECISION_PART_ORDER = [
  "open_questions",
  "review",
  "yours",
  "others",
  "agents",
] as const;

export type DecisionPartName = (typeof DECISION_PART_ORDER)[number];

export interface DecisionChangeBy {
  readonly at: string;
  readonly by: string;
}

export interface DecisionPartRules {
  readonly changeOf: (entry: DecisionEntry) => DecisionChangeBy | undefined;
  readonly inReview: (entry: DecisionEntry) => boolean;
  readonly reader: string | undefined;
  readonly restsOnStatement: (entry: DecisionEntry) => boolean;
}

export type DecisionParts = Readonly<Record<DecisionPartName, readonly DecisionEntry[]>>;

interface Placed {
  readonly at: string;
  readonly entry: DecisionEntry;
}

function newestFirst(placed: readonly Placed[]): readonly DecisionEntry[] {
  return [...placed]
    .sort((first, second) => newestTimeFirst(first.at, second.at))
    .map(({ entry }) => entry);
}

export function decisionParts(
  entries: readonly DecisionEntry[],
  rules: DecisionPartRules
): DecisionParts {
  const open: DecisionEntry[] = [];
  const placed: Record<Exclude<DecisionPartName, "open_questions">, Placed[]> = {
    agents: [],
    others: [],
    review: [],
    yours: [],
  };
  const decidedBy = (by: string | null | undefined, entry: DecisionEntry, at: string | null) => {
    const part = by !== undefined && by !== null && by === rules.reader ? "yours" : "others";
    placed[part].push({ at: at ?? "", entry });
  };
  for (const entry of entries) {
    if (entry.answer_state === "open") {
      open.push(entry);
      continue;
    }
    if (entry.node.kind === "ask") {
      if (entry.declined)
        decidedBy(entry.resolution?.actor.id, entry, entry.resolution?.at ?? null);
      else if (entry.answered_at !== null) decidedBy(entry.answered_by, entry, entry.answered_at);
      continue;
    }
    if (isPersonDecision(entry)) {
      decidedBy(entry.decided_by?.id, entry, entry.changed_at);
      continue;
    }
    const gone = entry.replaced || entry.state === "overtaken";
    const change = gone ? undefined : rules.changeOf(entry);
    if (gone) placed.agents.push({ at: entry.changed_at ?? "", entry });
    else if (change !== undefined) decidedBy(change.by, entry, change.at);
    else if (rules.inReview(entry)) placed.review.push({ at: entry.changed_at ?? "", entry });
    else if (!rules.restsOnStatement(entry))
      placed.agents.push({ at: entry.changed_at ?? "", entry });
    else decidedBy(entry.kept_by, entry, entry.kept?.kept_at ?? entry.changed_at);
  }
  return {
    agents: newestFirst(placed.agents),
    open_questions: open,
    others: newestFirst(placed.others),
    review: newestFirst(placed.review),
    yours: newestFirst(placed.yours),
  };
}
