import { type ReactNode, useMemo } from "react";
import { Link } from "react-router-dom";

import { EmptyState } from "../../components/EmptyState";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { AgentListRefreshLine } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import { useAgentRows } from "../refs/agent-registry";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { machineList } from "./machine-model";
import { MachineList } from "./ui/MachineList";

/**
 * Every machine a live session names, with how many sessions are on it and how many of those are
 * in a tmux pane: the second count says which machines have a layout to draw. The list is the
 * full agent list (`useAgentRows`, a reader of every session while the page is open) grouped by
 * `host` and nothing else. A read in error that still holds rows - the route's rows after a
 * refusal of the view, or the rows of an answer before a failed one - draws them under the line
 * the Agents page and a machine's page draw over the rows they keep (`AgentListRefreshLine`): the
 * refresh's failure, or the refilling notice while the listener refills its list, so no count
 * drawn from those rows reads as current.
 */
export function MachinesPage(): ReactNode {
  useDocumentTitle("Machines · Dispatch");
  const { agents, current, error, isError, isPending, refilling } = useAgentRows();
  const machines = useMemo(() => machineList(agents), [agents]);

  if (isPending) return <LoadingSkeleton label="Loading machines" />;
  // A read in error with no rows has none to keep, and says why it has no list. A list that is
  // refilling is no failure to report: the page draws its header and says so in the list's place
  // (`AgentListRefreshLine`), as the Agents page does.
  if (isError && agents.length === 0 && !refilling) {
    return <p className={dangerText}>Could not load agents: {error}</p>;
  }

  return (
    <section aria-label="Machines" data-testid="machines-page">
      <header className={`mb-5 border-b pb-4 ${borderDefault}`}>
        <h1 className={`text-[22px] font-semibold tracking-tight ${textPrimaryOnCanvas}`}>
          Machines
        </h1>
        <p className={`mt-1 flex flex-wrap items-center gap-2 text-sm ${textMutedOnCanvas}`}>
          <span>Every machine a live session names, and how many of its sessions are in tmux.</span>
          <Link className={`${linkText} ${linkHoverText}`} to="/agents">
            Agents
          </Link>
        </p>
      </header>
      <AgentListRefreshLine error={error} isError={isError} refilling={refilling} />
      {machines.length === 0 ? (
        // Only a current list says that nobody is connected.
        current ? (
          <EmptyState
            label="Machines empty state"
            message="No agent is connected, so no machine is listed."
          />
        ) : null
      ) : (
        <MachineList machines={machines} />
      )}
    </section>
  );
}
