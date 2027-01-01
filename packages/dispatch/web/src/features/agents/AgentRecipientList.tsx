import { type ReactNode, type RefObject, useState } from "react";

import type { Agent } from "../../api/types";
import { MultiSelect } from "../../components/MultiSelect";
import { useCachedAgentText } from "../refs/AgentName";
import { registeredAgent, useAgentRows } from "../refs/agent-registry";

interface AgentRecipientListProps {
  readonly disabled?: boolean;
  readonly label: string;
  readonly onChange: (selected: string[]) => void;
  readonly selected: readonly string[];
  readonly triggerClassName?: string;
  readonly triggerRef?: RefObject<HTMLButtonElement | null> | undefined;
}

function withTitles(
  held: ReadonlyMap<string, string>,
  agents: readonly Agent[]
): ReadonlyMap<string, string> {
  const titles = new Map(held);
  for (const agent of agents) titles.set(agent.session_id, agent.title);
  return titles;
}

export function AgentRecipientList({
  disabled,
  label,
  onChange,
  selected,
  triggerClassName,
  triggerRef,
}: AgentRecipientListProps): ReactNode {
  const { agents, isError, isPending, refetch } = useAgentRows();
  const text = useCachedAgentText();
  const [open, setOpen] = useState(false);
  const [titles, setTitles] = useState<ReadonlyMap<string, string>>(() => new Map());
  if (agents.some((agent) => titles.get(agent.session_id) !== agent.title)) {
    setTitles(withTitles(titles, agents));
  }

  const options = [
    ...agents.map((agent) => agent.session_id),
    ...selected.filter((sessionId) => registeredAgent(agents, sessionId) === undefined),
  ];

  return (
    <MultiSelect
      disabled={disabled}
      emptyMessage={
        isPending
          ? "Loading agents…"
          : agents.length === 0
            ? "No agent is connected."
            : "No agent matches that."
      }
      error={isError ? "Could not load agents." : null}
      label={label}
      onChange={onChange}
      onOpenChange={(next) => {
        setOpen(next);
        if (next) void refetch();
      }}
      open={open}
      optionLabel={(sessionId) => text.sessionText(sessionId, titles.get(sessionId))}
      options={options}
      searchLabel="Search agents"
      selected={selected}
      triggerClassName={triggerClassName}
      triggerRef={triggerRef}
    />
  );
}
