import { spyOn } from "bun:test";

import { api } from "../../api/client";
import { issuePriority } from "../../components/list/issue-priority";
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

export function mockHeaderReads(): () => void {
  const architectureSources = spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]);
  return () => architectureSources.mockRestore();
}
