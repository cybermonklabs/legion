import { type ReactNode, type RefObject, useRef, useState } from "react";

import { AGENTS_RUNNING_UNKNOWN } from "../../api/client";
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

export function AgentRecipientList({
  disabled,
  label,
  onChange,
  selected,
  triggerClassName,
  triggerRef,
}: AgentRecipientListProps): ReactNode {
  const { absenceUnknown, agents, isError, isPending, refetch } = useAgentRows();
  const text = useCachedAgentText();
  const [open, setOpen] = useState(false);
  const seen = useRef<Map<string, string> | null>(null);
  seen.current ??= new Map();
  const titles = seen.current;
  for (const agent of agents) titles.set(agent.session_id, agent.title);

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
          : agents.length > 0
            ? "No agent matches that."
            : absenceUnknown === true
              ? AGENTS_RUNNING_UNKNOWN
              : "No agent is connected."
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
