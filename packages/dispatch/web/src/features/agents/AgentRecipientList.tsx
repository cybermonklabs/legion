import { type ReactNode, useRef, useState } from "react";

import { MultiSelect } from "../../components/MultiSelect";
import { useAgents } from "../conversation/useAgents";
import { useAgentText } from "../refs/AgentName";
import { registeredAgent } from "../refs/agent-registry";

interface AgentRecipientListProps {
  readonly disabled?: boolean;
  readonly label: string;
  readonly onChange: (selected: string[]) => void;
  readonly selected: readonly string[];
  readonly triggerClassName?: string;
}

/**
 * The searchable list of agent sessions to send to, drawn first by the Inbox's `ComposeDialog`.
 * It reads the live registry and keeps a picked session in the list under its last title if the
 * registry stops listing it, so the reader can still see and change that pick.
 */
export function AgentRecipientList({
  disabled,
  label,
  onChange,
  selected,
  triggerClassName,
}: AgentRecipientListProps): ReactNode {
  const { agents, isError, isPending, retry } = useAgents(true, true);
  const text = useAgentText();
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
          : agents.length === 0
            ? "No agent is connected."
            : "No agent matches that."
      }
      error={isError ? "Could not load agents." : null}
      label={label}
      onChange={onChange}
      onOpenChange={(next) => {
        setOpen(next);
        // The list reads the registry again as it opens, inside the shell poller's 15 s,
        // so a session started or ended since the last poll is listed as it is now. The read is
        // the reader's: it joins a poll out and promotes it (`useAgents`' `retry`).
        if (next) void retry();
      }}
      open={open}
      optionLabel={(sessionId) => text.sessionText(sessionId, titles.get(sessionId))}
      options={options}
      searchLabel="Search agents"
      selected={selected}
      triggerClassName={triggerClassName}
    />
  );
}
