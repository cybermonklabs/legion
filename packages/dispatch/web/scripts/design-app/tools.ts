import type { StateCaller } from "./index";

export const callers = [{
  name: "UnassignedRow",
  source: "web/src/features/architecture/AttachmentLists.tsx",
  surface: "unassigned-list",
  completion: "removed",
  states: ["idle", "pending", "failed", "retry", "done"],
  fields: ["key", "title", "status", "attach", "exclude"],
}] as const satisfies readonly StateCaller[];
