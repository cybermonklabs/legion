import type { ReactNode } from "react";

import type { ProjectRunning } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { borderDefault, card, textPrimaryOnCanvas } from "../../theme/shell-classes";
import { AgentName } from "../refs/AgentName";

export function AgentsStillRunning({
  onRetry,
  retrying,
  running,
}: {
  onRetry: () => void;
  retrying: boolean;
  running: ProjectRunning;
}): ReactNode {
  const { agents, more, unread } = running;
  if (!unread && agents.length === 0) return null;
  return (
    <section aria-labelledby="project-access-running" className="space-y-2">
      <h2 className={`font-semibold ${textPrimaryOnCanvas}`} id="project-access-running">
        Agents still running
      </h2>
      {unread ? (
        <QueryError message="Could not load agents." onRetry={onRetry} retrying={retrying} />
      ) : (
        <ul
          aria-labelledby="project-access-running"
          className={`rounded-lg border text-sm ${card} ${borderDefault}`}
        >
          {agents.map(({ machine, session, title }) => (
            <li
              className={`flex flex-wrap items-center justify-between gap-x-4 gap-y-1 border-b px-3 py-2.5 last:border-0 ${borderDefault}`}
              key={session}
            >
              <AgentName
                className="flex items-baseline"
                inline
                sessionId={session}
                state="running"
                storedTitle={title}
              />
              <span className="min-w-0 [overflow-wrap:anywhere]">{machine}</span>
            </li>
          ))}
          {more === 0 ? null : <li className="px-3 py-2.5">{more} more</li>}
        </ul>
      )}
    </section>
  );
}
