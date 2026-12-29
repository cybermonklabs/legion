import { type ReactNode, useRef } from "react";

import { useNamedScrollers } from "../../components/scroll-box-names";
import { textMutedOnCanvas } from "../../theme/classes";
import { borderDefault, textPrimaryOnCanvas } from "../../theme/shell-classes";
import { SubagentList, TodoList } from "./ActivityLists";
import { type Activity, hasPlan, hasSubagents, planWords, runningWords } from "./activity";

export const ACTIVITY_PANE_FITS_PX = 768;

function Section({ children, name }: { children: ReactNode; name: string }): ReactNode {
  return (
    <section aria-label={name} className="flex flex-col gap-2">
      <h3 className={`text-xs font-semibold ${textMutedOnCanvas}`}>{name}</h3>
      {children}
    </section>
  );
}

export function ActivityPane({ id, plan, subagents }: Activity & { id: string }): ReactNode {
  const body = useRef<HTMLDivElement>(null);
  useNamedScrollers(body, { name: "Activity", selfOnly: true });
  const planned = hasPlan(plan);
  const delegated = hasSubagents(subagents);
  const counts = [
    ...(planned ? [planWords(plan)] : []),
    ...(delegated ? [runningWords(subagents)] : []),
  ];
  return (
    <aside
      aria-label="Activity"
      className={`mt-3 flex min-h-0 w-80 shrink-0 flex-col border-l pl-4 ${borderDefault}`}
      data-testid="agent-activity-pane"
      id={id}
    >
      <div className="flex shrink-0 items-baseline gap-2 pb-3">
        <h2 className={`text-sm font-semibold ${textPrimaryOnCanvas}`}>Activity</h2>
        <span className={`ml-auto text-xs tabular-nums ${textMutedOnCanvas}`}>
          {counts.join(" · ")}
        </span>
      </div>
      <div className="flex min-h-0 flex-1 flex-col gap-6 overflow-y-auto pr-1" ref={body}>
        {planned ? (
          <Section name="To-do">
            <TodoList plan={plan} />
          </Section>
        ) : null}
        {delegated ? (
          <Section name="Subagents">
            <SubagentList frame={subagents} />
          </Section>
        ) : null}
        {planned || delegated ? null : (
          <p className={`text-sm ${textMutedOnCanvas}`}>
            {plan === undefined && subagents === undefined
              ? "Nothing to show until the session reports its work."
              : "No to-do list and no subagents."}
          </p>
        )}
      </div>
    </aside>
  );
}
