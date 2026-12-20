import { expect, spyOn } from "bun:test";
import { screen, waitFor } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";

import { api } from "../api/client";
import type { IssueCollaboratorAgent } from "../api/types";
import { answerRegistry } from "./registry-states";
import { architectureTree, issueCollaborators, searchResponse } from "./search-fixture";

/**
 * A box's reference picker as it draws the row of a role of the issue that no running session
 * holds, for the rows that read what that row says a write of the box does with a mention of the
 * role (`pickerWordsFor`).
 */

/** The role a case reads the row of: CORE-1's reviewer, by its token. */
export const STOPPED_REVIEWER_TOKEN = "legion-p-core-1-reviewer";

/** The reviewer as the issue's collaborators record it, by the session that last held the role,
 *  which the registry lists no longer. */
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

/** Answers every read the picker makes when `@` opens it over a box of an issue: the issue's
 *  collaborators, who record the stopped reviewer; a registry that lists no agent, so no session
 *  holds the role; nobody signed in; no component; no search hit; and no known session. Answers
 *  what puts each read back. */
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
    spyOn(api, "getKnownSessions").mockResolvedValue({ sessions: [] }),
  ];
  return () => {
    for (const spy of spies) spy.mockRestore();
  };
}

/** What the stopped reviewer's row says once the picker is opened at the end of `field`: its
 *  role, then what the box's write does with a mention of it. */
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

/** What the row says while the box writes a comment of the issue, which keeps the mention for the
 *  role's next session, spelt out rather than imported, so a change to the words fails here. */
export const KEPT_ROLE_ROW = "reviewer · not running: a mention waits an hour for it";

/** What it says for a write that tells the role nothing. */
export const UNTOLD_ROLE_ROW = "reviewer · not running, not told";
