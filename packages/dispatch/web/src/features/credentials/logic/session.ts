import type { AgentStateRow, CredentialSession } from "../../../api/types";
import { sessionMachineAndHost } from "../../refs/session-machine";

export type CredentialSessionRow = Pick<
  AgentStateRow,
  "dir" | "host" | "machine_label" | "session_id"
>;

export interface CredentialSessionPlace {
  dir: string;
  machineId: string;
}

export type CredentialSessionSource = "enrollment" | "recorded" | "request";

export type CredentialSessionStatus =
  | { kind: "running"; place: CredentialSessionPlace }
  | { kind: "not-running" }
  | { kind: "unknown" };

export interface CredentialSessionLine {
  id: string;
  status: CredentialSessionStatus;
  source: CredentialSessionSource | null;
}

function resolveLine(
  id: string,
  source: CredentialSessionSource | null,
  agents: readonly CredentialSessionRow[],
  unresolved: boolean
): CredentialSessionLine {
  if (unresolved) {
    return { id, source, status: { kind: "unknown" } };
  }
  const agent = agents.find((candidate) => candidate.session_id === id);
  return {
    id,
    source,
    status:
      agent === undefined
        ? { kind: "not-running" }
        : { kind: "running", place: { dir: agent.dir, machineId: sessionMachineAndHost(agent) } },
  };
}

export function credentialSessionLines(
  session: CredentialSession | undefined,
  agents: readonly CredentialSessionRow[],
  unresolved: boolean
): readonly CredentialSessionLine[] {
  const enrollment = session?.enrollment ?? null;
  const recorded = session?.recorded ?? null;
  const request = session?.request ?? null;
  if (enrollment === null && recorded === null && request === null) {
    return [];
  }
  if (recorded !== null || (request !== null && request !== enrollment)) {
    const lines: CredentialSessionLine[] = [];
    if (enrollment !== null) {
      lines.push(resolveLine(enrollment, "enrollment", agents, unresolved));
    }
    if (recorded !== null) {
      lines.push(resolveLine(recorded, "recorded", agents, unresolved));
    }
    if (request !== null && request !== enrollment && request !== recorded) {
      lines.push(resolveLine(request, "request", agents, unresolved));
    }
    return lines;
  }
  const id = enrollment ?? request;
  if (id === null) {
    return [];
  }
  return [resolveLine(id, null, agents, unresolved)];
}
