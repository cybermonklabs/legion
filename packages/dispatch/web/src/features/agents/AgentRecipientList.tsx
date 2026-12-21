import { type ReactNode, useRef, useState } from "react";

import { MultiSelect } from "../../components/MultiSelect";
import { useCachedAgentText } from "../refs/AgentName";
import { registeredAgent, useAgentRows } from "../refs/agent-registry";

type AgentRecipientListProps = {
  readonly ariaDisabled?: boolean;
  readonly disabled?: boolean;
  readonly label: string;
  readonly triggerClassName?: string;
} & (
  | {
      readonly mode?: "multiple";
      readonly onChange: (selected: string[]) => void;
      readonly selected: readonly string[];
    }
  | {
      readonly mode: "single";
      readonly excludeSessionId?: string;
      readonly onPick: (sessionId: string) => void;
      readonly value?: string;
    }
);

/**
 * The searchable list of agent sessions. The Inbox keeps unlisted picks under their last titles
 * so the reader can still change them. The single picker offers only listed sessions.
 */
export function AgentRecipientList(props: AgentRecipientListProps): ReactNode {
  const { ariaDisabled, disabled, label, triggerClassName } = props;
  const { agents, isError, isPending, refetch } = useAgentRows();
  const text = useCachedAgentText();
  const [open, setOpen] = useState(false);
  const seen = useRef<Map<string, string> | null>(null);
  seen.current ??= new Map();
  const titles = seen.current;
  const options: string[] = [];
  const excluded = props.mode === "single" ? props.excludeSessionId : undefined;
  for (const agent of agents) {
    titles.set(agent.session_id, agent.title);
    if (agent.session_id !== excluded) options.push(agent.session_id);
  }
  if (props.mode !== "single") {
    for (const sessionId of props.selected) {
      if (registeredAgent(agents, sessionId) === undefined) options.push(sessionId);
    }
  }

  const shared = {
    ariaDisabled,
    disabled,
    emptyMessage: isPending
      ? "Loading agents…"
      : agents.length === 0
        ? "No agent is connected."
        : options.length === 0
          ? "No other agent is connected."
          : "No agent matches that.",
    error: isError ? "Could not load agents." : null,
    label,
    onOpenChange: (next: boolean) => {
      setOpen(next);
      // Read the registry when the list opens, without waiting for the shell's next poll.
      if (next) void refetch({ cancelRefetch: false });
    },
    open,
    optionLabel: (sessionId: string) => text.sessionText(sessionId, titles.get(sessionId)),
    options,
    searchLabel: "Search agents",
    triggerClassName,
  };
  return props.mode === "single" ? (
    <MultiSelect
      {...shared}
      mode="single"
      onPick={props.onPick}
      value={props.value !== undefined && options.includes(props.value) ? props.value : undefined}
    />
  ) : (
    <MultiSelect {...shared} onChange={props.onChange} selected={props.selected} />
  );
}
