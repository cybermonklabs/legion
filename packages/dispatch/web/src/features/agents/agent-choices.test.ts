import { expect, test } from "bun:test";
import type { IssueCollaboratorAgent } from "@legion/contracts";

import type { MentionOption } from "../refs/party-options";
import { type AgentChoices, type AgentParty, issueAgentsFirst, keptInPlace } from "./agent-choices";

function party(target: string, sessionId: string, title = target): AgentParty {
  const option: MentionOption = {
    capabilities: ["steer"],
    detail: `/workspaces/${sessionId}`,
    holder: sessionId,
    sessionId,
    sessionTitle: sessionId,
    target,
    title,
  };
  return { delivery: "steer", option };
}

function collaborator(sessionId: string, roleToken?: string): IssueCollaboratorAgent {
  return {
    kind: "session",
    last_at: null,
    legion:
      roleToken === undefined
        ? null
        : {
            replaced_at: null,
            replaced_by: null,
            role: "reviewer",
            role_token: roleToken,
            started_at: "2026-12-01T10:00:00Z",
          },
    reasons: ["posted"],
    session_id: sessionId,
    title: sessionId,
  };
}

function order(choices: AgentChoices): readonly string[] {
  return [...choices.own, ...choices.rest];
}

const OTHER_ROLE = party("role:alpha-1-implementer", "alpha-1");
const OTHER = party("session:alpha-1", "alpha-1");
const WRITER = party("session:writer", "writer");
const HELD_ROLE = party("role:core-1-architect", "architect");
const HOLDER = party("session:architect", "architect");
const VACANT = party("role:core-1-reviewer", "old-reviewer");
const ISSUE = [collaborator("writer"), collaborator("old-reviewer", "core-1-reviewer")];

test("the issue's agents, a role it records and the session that holds it among them, stand first in the @ picker's order, and every other agent follows in that order", () => {
  const first = issueAgentsFirst(
    [OTHER_ROLE, HELD_ROLE, OTHER, HOLDER, WRITER, VACANT],
    [...ISSUE, collaborator("architect-then", "core-1-architect")]
  );
  expect(first.own).toEqual([HELD_ROLE, HOLDER, WRITER, VACANT].map((one) => one.option.target));
  expect(first.rest).toEqual([OTHER_ROLE, OTHER].map((one) => one.option.target));
});

test("a later read moves no row: each row keeps its place with the words that read gives it, and a new agent stands at the end of its group", () => {
  const kept = keptInPlace(null, issueAgentsFirst([OTHER_ROLE, OTHER, WRITER, VACANT], ISSUE));
  const renamed = party("session:alpha-1", "alpha-1", "Alpha one, renamed");
  const newcomer = party("session:alpha-2", "alpha-2");
  const newWriter = party("session:second-writer", "second-writer");
  const again = keptInPlace(
    kept,
    issueAgentsFirst(
      [newcomer, renamed, OTHER_ROLE, VACANT, newWriter, WRITER],
      [...ISSUE, collaborator("second-writer")]
    )
  );
  expect(order(again)).toEqual([
    WRITER.option.target,
    VACANT.option.target,
    newWriter.option.target,
    OTHER_ROLE.option.target,
    OTHER.option.target,
    newcomer.option.target,
  ]);
  expect(again.parties.get(OTHER.option.target)?.option.title).toBe("Alpha one, renamed");
});

test("a row whose agent a later read no longer lists keeps its place and the words of its last read", () => {
  const kept = keptInPlace(null, issueAgentsFirst([OTHER_ROLE, OTHER, WRITER, VACANT], ISSUE));
  const again = keptInPlace(kept, issueAgentsFirst([OTHER_ROLE, VACANT], ISSUE));
  expect(order(again)).toEqual(order(kept));
  expect(again.parties.get(WRITER.option.target)).toBe(WRITER);
  expect(again.parties.get(OTHER.option.target)).toBe(OTHER);
});
