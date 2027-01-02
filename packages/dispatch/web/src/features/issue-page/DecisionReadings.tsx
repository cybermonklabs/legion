import type { Actor, DecisionEntry, DecisionReading } from "@legion/contracts";
import type { ReactNode } from "react";
import { Timestamp } from "../../components/list/age";
import { Dot } from "../../components/RowMarks";
import {
  borderDefault,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { deciderOf } from "../decision-card/adapters";
import { isPersonDecision } from "../issue/decision-entries";
import { useAgentText } from "../refs/AgentName";
import { MarkdownBody } from "../refs/MarkdownBody";
import { WHOLE_TEXT } from "../refs/task-comments";

export type DecisionReadingRead = DecisionReading & { readonly created_at?: string };

type Drawn = DecisionReadingRead & { readonly text: string };

function drawnReadings(entry: DecisionEntry): readonly Drawn[] {
  if (entry.kind !== "agent" || isPersonDecision(entry)) return [];
  const readings: readonly DecisionReadingRead[] = entry.readings ?? [];
  return readings.filter((reading): reading is Drawn => typeof reading.text === "string");
}

function authorOf(reading: Drawn, decider: DecisionEntry["decided_by"]): Actor | undefined {
  const author = reading.authored_by;
  if (author === null) return undefined;
  const same = decider !== null && decider.id === author.id && decider.kind === author.kind;
  return deciderOf(same ? decider : author);
}

function ReadingList({
  entry,
  readings,
}: {
  readonly entry: DecisionEntry;
  readonly readings: readonly Drawn[];
}): ReactNode {
  const agentText = useAgentText(readings);
  return (
    <ul className={`mt-2 space-y-3 border-l pl-3 ${borderDefault}`} data-decision-readings="">
      {readings.map((reading) => {
        const author = authorOf(reading, entry.decided_by);
        const at = reading.created_at;
        return (
          <li
            className="min-w-0 space-y-1"
            data-decision-reading={reading.node.id}
            key={reading.node.id}
          >
            {author === undefined && at === undefined ? null : (
              <p className={`flex flex-wrap items-center gap-x-2 text-xs ${textMutedOnSurface}`}>
                {author === undefined ? null : (
                  <span className="min-w-0 [overflow-wrap:anywhere]">
                    {agentText.author(author)}
                  </span>
                )}
                {author === undefined || at === undefined ? null : <Dot />}
                {at === undefined ? null : <Timestamp at={at} className="shrink-0" />}
              </p>
            )}
            <div className={`min-w-0 text-sm [overflow-wrap:anywhere] ${textSecondaryOnSurface}`}>
              <MarkdownBody
                markdown={reading.text}
                taskComments={WHOLE_TEXT}
                tree={reading.text_tree}
              />
            </div>
          </li>
        );
      })}
    </ul>
  );
}

export function DecisionReadings({
  children,
  entry,
}: {
  readonly children: ReactNode;
  readonly entry: DecisionEntry;
}): ReactNode {
  const readings = drawnReadings(entry);
  const none = readings.length === 0;
  return (
    <div className={none ? "contents" : "min-w-0"}>
      {children}
      {none ? null : <ReadingList entry={entry} readings={readings} />}
    </div>
  );
}
