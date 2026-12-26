import { describe, expect, test } from "bun:test";

import { childBranchKey, refreshChildIssuePages } from "./issue-child-branch";
import type { DispatchEvent } from "./types";

function issueUpdated(payload: Record<string, unknown>): DispatchEvent {
  return {
    id: "1",
    issue_key: "CORE-3",
    payload,
    type: "issue.updated",
  } as unknown as DispatchEvent;
}

function keysOf(event: DispatchEvent): string[] {
  return refreshChildIssuePages(event).map(({ queryKey }) => JSON.stringify(queryKey));
}

describe("the child branches a live event reads again", () => {
  test("a move reads every branch again, since the event names only the chain it joined", () => {
    const moved = issueUpdated({ ancestors: ["CORE-2"], changed: ["parent", "rank"] });
    expect(keysOf(moved)).toEqual([JSON.stringify(childBranchKey)]);
  });

  test("a change that is not a move reads the issue and the chain above it", () => {
    const retitled = issueUpdated({ ancestors: ["CORE-2", "CORE-1"], changed: ["title"] });
    expect(keysOf(retitled)).toContain(JSON.stringify([...childBranchKey, "CORE-2"]));
    expect(keysOf(retitled)).toContain(JSON.stringify([...childBranchKey, "CORE-1"]));
    expect(keysOf(retitled)).not.toEqual([JSON.stringify(childBranchKey)]);
  });
});
