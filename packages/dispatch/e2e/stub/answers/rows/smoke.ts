/** Row entry list for `e2e/smoke.stub.e2e.ts`. */
import type { RowSpec } from "../types";

export const smokeRows: readonly RowSpec[] = [
  {
    file: "smoke.stub.e2e.ts",
    title: "an authenticated user sees their empty inbox @pr",
    state: "smoke",
    entries: [
      "smoke-whoami",
      "smoke-inbox",
      "smoke-credential-requests",
      "smoke-pinned-issues",
      "smoke-me-agents-state",
      "smoke-me-replies-count",
      "smoke-asks-waiting-count",
      "smoke-me-replies-inbox",
      "smoke-priorities-summary",
      "smoke-projects",
    ],
  },
];
