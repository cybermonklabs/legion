import { Popover, PopoverPopup, PopoverTrigger } from "@legion/design/ui";
import type { ReactNode } from "react";

import { TruncatedText } from "../../components/TruncatedText";
import { SubagentList, TodoList } from "./ActivityLists";
import {
  type Activity,
  currentEntry,
  hasPlan,
  hasSubagents,
  planWords,
  subagentsWords,
} from "./activity";
import { HIDDEN_WITH_KEYBOARD } from "./use-keyboard-overlay";

function ActivityPill({
  children,
  name,
  words,
}: {
  children: ReactNode;
  name: string;
  words: string;
}): ReactNode {
  return (
    <Popover>
      <PopoverTrigger className="max-w-full min-w-0">
        <TruncatedText title={words}>{words}</TruncatedText>
      </PopoverTrigger>
      <PopoverPopup align="start" aria-label={name} className="w-80 p-3 font-normal" side="top">
        {children}
      </PopoverPopup>
    </Popover>
  );
}

export function ActivityPills({ plan, subagents }: Activity): ReactNode {
  if (!hasPlan(plan) && !hasSubagents(subagents)) return null;
  const current = hasPlan(plan) ? currentEntry(plan) : undefined;
  return (
    <div
      className={`mt-2 flex min-w-0 flex-wrap items-center gap-2 ${HIDDEN_WITH_KEYBOARD}`}
      data-testid="agent-activity-pills"
    >
      {hasPlan(plan) ? (
        <ActivityPill
          name="To-do"
          words={
            current === undefined ? planWords(plan) : `${planWords(plan)} · ${current.content}`
          }
        >
          <TodoList plan={plan} />
        </ActivityPill>
      ) : null}
      {hasSubagents(subagents) ? (
        <ActivityPill name="Subagents" words={subagentsWords(subagents)}>
          <SubagentList frame={subagents} />
        </ActivityPill>
      ) : null}
    </div>
  );
}
