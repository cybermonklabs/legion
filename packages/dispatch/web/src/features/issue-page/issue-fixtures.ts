import { act } from "@testing-library/react";

import { nextFrame } from "../../__tests__/frames";
import { issue } from "../../__tests__/issue-picks";
import type { Issue, IssueClaim, IssueDetails, UpdateIssueInput } from "../../api/types";

export function narrowIssue(details: IssueDetails): Issue {
  const { artifacts: _artifacts, children: _children, open_asks: _openAsks, ...rest } = details;
  return rest;
}

export function patchAnswer(issue: IssueDetails, input: UpdateIssueInput): Issue {
  const {
    rank: _rank,
    components: _components,
    advances: _advances,
    advances_revision: _advancesRevision,
    design_gates: _designGates,
    status,
    title,
    blocked_by,
    needs,
    ...update
  } = input;
  const nextDeps = needs ?? blocked_by ?? issue.blocked_by;
  return narrowIssue({
    ...issue,
    ...update,
    blocked_by: nextDeps,
    needs: nextDeps,
    status: status ?? issue.status,
    title: title ?? issue.title,
  });
}

export const sessionClaim: IssueClaim = {
  actor: { kind: "session", id: "session-one", origin: { session_title: "Implementer" } },
  at: "2026-09-24T06:00:00Z",
};

export const reviewerClaim: IssueClaim = {
  actor: { id: "session-two", kind: "session", origin: { session_title: "Reviewer" } },
  at: "2026-09-24T07:00:00Z",
};

export const claimIssue: Issue = {
  ...issue,
  created_at: "2026-09-24T05:00:00Z",
  priority: null,
  status: "in_progress",
  title: "Claim the issue before working it",
  updated_at: "2026-09-24T06:00:00Z",
};

export async function settleFocus(): Promise<void> {
  await act(async () => {
    await nextFrame();
    await nextFrame();
    const task = Promise.withResolvers<void>();
    setTimeout(task.resolve, 0);
    await task.promise;
  });
}
