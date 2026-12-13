import { type ReactNode, useRef, useState } from "react";

import { MultiSelect } from "../../components/MultiSelect";
import { useCachedAgentText } from "../refs/AgentName";
import { registeredAgent, useAgentStateRows } from "../refs/agent-registry";

interface AgentRecipientListProps {
  readonly disabled?: boolean;
  readonly label: string;
  readonly onChange: (selected: string[]) => void;
  readonly selected: readonly string[];
  readonly triggerClassName?: string;
}

/**
 * The searchable list of agent sessions to send to, drawn first by the Inbox's `ComposeDialog`.
 * It reads the view of every session, by title alone, which Dispatch keeps current while the list
 * is mounted, so an opened list shows the sessions as they are now. It keeps a picked session in
 * the list under its last title if the registry stops listing it, so the reader can still see and
 * change that pick. A view that withheld a session (`complete` false) says nothing of who is not
 * connected, so an empty one says only that no agent the reader can see is. A list in error - its
 * read failed, or Dispatch refused its view and the route's rows, which are not current, stand in
 * for it - claims nothing about who is connected: an empty one says only that no agent is listed,
 * and the error line beside it says why.
 */
export function AgentRecipientList({
  disabled,
  label,
  onChange,
  selected,
  triggerClassName,
}: AgentRecipientListProps): ReactNode {
  const { agents, complete, isError, isPending } = useAgentStateRows();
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
            : isError
              ? "No agent listed."
              : complete
                ? "No agent is connected."
                : "No agent you can see is connected."
      }
      error={isError ? "Could not load agents." : null}
      label={label}
      onChange={onChange}
      onOpenChange={setOpen}
      open={open}
      optionLabel={(sessionId) => text.sessionText(sessionId, titles.get(sessionId))}
      options={options}
      searchLabel="Search agents"
      selected={selected}
      triggerClassName={triggerClassName}
    />
  );
}
