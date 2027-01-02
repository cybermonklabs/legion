import type { IssueCollaboratorAgent, LegionStepRole } from "@legion/contracts";

export function legionAgent(
  sessionId: string,
  role: LegionStepRole,
  startedAt: string,
  replacedBy: string | null = null
): IssueCollaboratorAgent {
  return {
    kind: "session",
    last_at: null,
    legion: {
      replaced_at: replacedBy === null ? null : "2026-10-26T05:00:00Z",
      replaced_by: replacedBy,
      role,
      role_token: `legion-p-core-1-${role}`,
      started_at: startedAt,
    },
    reasons: [],
    session_id: sessionId,
    title: `Legion ${role} · ${sessionId}`,
  };
}

export function otherAgent(sessionId: string, lastAt: string | null): IssueCollaboratorAgent {
  return {
    kind: "session",
    last_at: lastAt,
    legion: null,
    reasons: ["posted"],
    session_id: sessionId,
    title: sessionId,
  };
}
