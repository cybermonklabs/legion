import { type ReactNode, useMemo } from "react";
import { Link } from "react-router-dom";

import { EmptyState } from "../../components/EmptyState";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { PageHeader } from "../../components/PageHeader";
import { textMutedOnCanvas } from "../../theme/classes";
import { dangerText, linkHoverText, linkText } from "../../theme/shell-classes";
import { useAgentRows } from "../refs/agent-registry";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { machineList } from "./machine-model";
import { MachineList } from "./ui/MachineList";

export function MachinesPage(): ReactNode {
  useDocumentTitle("Machines · Dispatch");
  const { agents, current, error, isError, isPending } = useAgentRows();
  const machines = useMemo(() => machineList(agents), [agents]);

  if (isPending) return <LoadingSkeleton label="Loading machines" />;
  if (isError && agents.length === 0) {
    return <p className={dangerText}>Could not load agents: {error}</p>;
  }

  return (
    <section aria-label="Machines" data-testid="machines-page">
      <PageHeader title="Machines">
        <p className={`mt-1 flex flex-wrap items-center gap-2 text-sm ${textMutedOnCanvas}`}>
          <span>Every machine a live session names, and how many of its sessions are in tmux.</span>
          <Link className={`${linkText} ${linkHoverText}`} to="/agents">
            Agents
          </Link>
        </p>
      </PageHeader>
      {machines.length === 0 ? (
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
