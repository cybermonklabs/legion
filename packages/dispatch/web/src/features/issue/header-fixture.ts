import { spyOn } from "bun:test";

import { api } from "../../api/client";
import type { IssueAskRow } from "../../api/types";
import { issuePriority } from "./issue-priority";
import type { IssuePriorityWrite } from "./useIssuePriority";

export const idlePriorityWrite: IssuePriorityWrite = {
  discard: undefined,
  error: undefined,
  failed: false,
  pending: false,
  retry: () => undefined,
  shown: issuePriority({ priority: null }),
  stopped: undefined,
  submit: () => undefined,
};

export function mockHeaderReads(asks: readonly IssueAskRow[] = []): () => void {
  const spies = [
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
    spyOn(api, "listIssueAsks").mockResolvedValue([...asks]),
    spyOn(api, "getIssueDecisions").mockResolvedValue({
      decisions: [],
      document: null,
      entries: [],
      open_questions: [],
    }),
    spyOn(api, "getIssueCoverage").mockImplementation(async (key) => ({
      gaps: [],
      has_plan: false,
      issue: key,
      requirements: [],
      spec_artifact_id: "",
    })),
    spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: "2026-09-10T00:00:00Z",
      limit: 50,
      offset: 0,
      rows: [],
      total: 0,
    }),
  ];
  return () => {
    for (const spy of spies) spy.mockRestore();
  };
}
