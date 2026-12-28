import { type ReactNode, useMemo } from "react";
import { Link } from "react-router-dom";

import { EmptyState } from "@legion/design/compositions/empty-state";
import { LoadingSkeleton } from "@legion/design/ui/compact";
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
