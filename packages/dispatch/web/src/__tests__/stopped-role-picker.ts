import { expect, spyOn } from "bun:test";
import type { IssueCollaboratorAgent } from "@legion/contracts";
import { screen, waitFor } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { api } from "../api/client";
import { stubKnownSessions } from "./known-sessions-stub";
import { answerRegistry } from "./registry-states";
import { architectureTree, issueCollaborators, searchResponse } from "./search-fixture";

export const STOPPED_REVIEWER_TOKEN = "legion-p-core-1-reviewer";

const STOPPED_REVIEWER: IssueCollaboratorAgent = {
  kind: "session",
  last_at: null,
  legion: {
    replaced_at: null,
    replaced_by: null,
    role: "reviewer",
    role_token: STOPPED_REVIEWER_TOKEN,
    started_at: "2026-10-26T02:00:00Z",
  },
  reasons: [],
  session_id: "old-reviewer",
  title: "Old reviewer",
};

export function answerStoppedRolePicker(): () => void {
  const registry = answerRegistry([]);
  const spies = [
    registry.listAgents,
    registry.listAgentStates,
    spyOn(api, "getIssueCollaborators").mockResolvedValue(
      issueCollaborators({ agents: [STOPPED_REVIEWER] })
    ),
    spyOn(api, "listUsers").mockResolvedValue([]),
    spyOn(api, "getArchitecture").mockResolvedValue(architectureTree()),
    spyOn(api, "search").mockResolvedValue(searchResponse([])),
    stubKnownSessions(),
  ];
  return () => {
    for (const spy of spies) spy.mockRestore();
  };
}

export async function stoppedReviewerRow(
  user: UserEvent,
  field: HTMLTextAreaElement
): Promise<string> {
  await waitFor(() => expect(field.readOnly).toBe(false));
  await user.click(field);
  await user.keyboard("{End}");
  await user.paste(" @");
  const row = await screen.findByRole("option", {
    name: new RegExp(STOPPED_REVIEWER_TOKEN, "u"),
  });
  return row.textContent ?? "";
}

export const KEPT_ROLE_ROW = "reviewer · not running: a mention waits an hour for it";

export const UNTOLD_ROLE_ROW = "reviewer · not running, not told";
