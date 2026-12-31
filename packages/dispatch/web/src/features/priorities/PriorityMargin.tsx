import { useQuery } from "@tanstack/react-query";
import { memo, type ReactNode } from "react";
import { usePageRead } from "../../api/page-error";
import { priorityHistoryQuery } from "../../api/queries";
import type { PriorityAct } from "../../api/types";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { Timestamp } from "../../components/list/age";
import { textMutedOnCanvas } from "../../theme/classes";
import { borderDefault, dangerText, textSecondaryOnCanvas } from "../../theme/shell-classes";
import { dateKey, dayLabel } from "../activity/activity-model";
import { AgentName } from "../refs/AgentName";

function actWords(act: PriorityAct): string {
  switch (act.field) {
    case "advances":
      return act.asserted
        ? `related the issue ${act.issue}`
        : `retracted the relation to the issue ${act.issue}`;
    case "title":
      return act.value === "" ? "wrote the title" : `wrote the title “${act.value}”`;
    case "description":
      return "wrote the description";
    case "owner":
      return act.value === "" ? "wrote the owner" : `wrote the owner “${act.value}”`;
    case "rank":
      return "moved the order";
    case "state":
      return act.value === "gone" ? "ended this priority" : "wrote this priority";
    default:
      return `wrote the ${act.field}`;
  }
}

const VISIBILITY = "visibility";

function foldRuns(acts: readonly PriorityAct[]): PriorityAct[] {
  const folded: PriorityAct[] = [];
  for (const act of acts) {
    const newer = folded.at(-1);
    const sameRun =
      newer !== undefined &&
      act.field !== "advances" &&
      newer.field === act.field &&
      newer.actor.kind === act.actor.kind &&
      newer.actor.id === act.actor.id;
    if (!sameRun) folded.push(act);
  }
  return folded;
}

const HistoryList = memo(function HistoryList({
  acts,
  today,
}: {
  acts: readonly PriorityAct[];
  today: string;
}): ReactNode {
  let day = "";
  return (
    <ol className="space-y-3">
      {foldRuns(acts.filter((act) => act.field !== VISIBILITY)).map((act) => {
        const heading = dayLabel(dateKey(act.at), today);
        const first = heading !== day;
        day = heading;
        return (
          <li
            className="space-y-1 text-sm"
            key={`${act.at}|${act.field}|${act.issue}|${act.value}`}
          >
            {first ? (
              <p className={`text-xs font-semibold tracking-wide uppercase ${textMutedOnCanvas}`}>
                {heading}
              </p>
            ) : null}
            <p className={textSecondaryOnCanvas}>
              <AgentName actor={act.actor} inline /> ·{" "}
              <Timestamp at={act.at} className={textMutedOnCanvas} />
            </p>
            <p>{actWords(act)}</p>
          </li>
        );
      })}
    </ol>
  );
});

function PriorityHistory({ id }: { id: string }): ReactNode {
  const query = priorityHistoryQuery(id);
  const history = useQuery(query);
  const { replaced } = usePageRead(query.queryKey, history);
  if (history.isPending) return <LoadingSkeleton label="Loading what happened" />;
  if (replaced || history.data === undefined)
    return (
      <p className={`text-sm ${dangerText}`} role="alert">
        Could not load what happened to this priority.
      </p>
    );
  return (
    <HistoryList
      acts={history.data}
      key={new Intl.DateTimeFormat().resolvedOptions().timeZone}
      today={dateKey(new Date().toISOString())}
    />
  );
}

export function PriorityMargin({ id }: { id: string }): ReactNode {
  return (
    <aside
      aria-label="Margin"
      className={`w-full shrink-0 space-y-3 border-t pt-4 lg:w-70 lg:border-t-0 lg:border-l lg:pt-0 lg:pl-4 ${borderDefault}`}
      data-testid="priority-margin"
    >
      <PriorityHistory id={id} />
    </aside>
  );
}
