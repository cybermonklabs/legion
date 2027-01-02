import { DEFAULT_ISSUE_PAGE_LIMIT, MAX_ISSUE_PAGE_LIMIT } from "../dispatch-api-constants";
import { ISSUE_STATUSES } from "../dispatch-tools-constants";
import { type DispatchToolSpec, ISSUE_ROUTE_STATUSES } from "./shared";

export function dispatch_issues() {
  return {
    name: "dispatch_issues",
    order: 4800,
    example: { project: "PROJ", limit: 250, offset: 250 },
    description:
      "Without a project, list all projects' issues by board rank. With project, list that project's issues by status, then rank. Both break ties by creation time and key. " +
      "Rows include status, resolved priority, parent, labels, open asks and progress on spec tasks and direct children. " +
      "Text rows show a route only if it has no live holder or its status is unknown. Use --json for all routes. " +
      "Use dispatch search to find issues by keyword or phrase. " +
      "For a paged read, use the total and offsets to continue. Changes between pages can skip or repeat issues. " +
      "Use --all for every matching issue. It reads pages and refuses the list if it changes during each of three readings.",
    arguments: (z) => ({
      project: z
        .string()
        .describe(
          "Project key. Omit it to find board neighbors across projects before moving an issue with dispatch issue-update."
        )
        .optional(),
      status: z.enum(ISSUE_STATUSES).describe("Optional lifecycle status filter.").optional(),
      parent: z.string().describe("Optional parent issue key filter.").optional(),
      label: z.string().describe("Optional label filter.").optional(),
      priority: z
        .array(z.number({ int: true, min: 0, max: 3 }).nullable(), { min: 1, max: 5 })
        .describe(
          "Match any listed resolved priority, from 0 (P0, highest) to 3 (P3, lowest). " +
            "If the issue has no priority of its own, Dispatch uses the nearest ancestor that has one. Use null only for issues with no resolved priority."
        )
        .optional(),
      updated_since: z
        .string()
        .describe("List issues updated at or after this RFC3339 timestamp.")
        .optional(),
      route_status: z
        .enum(ISSUE_ROUTE_STATUSES)
        .describe(
          "List open issues with this route status. live means a running session holds the route. " +
            "holder_unresponsive means the holder missed heartbeats and messages wait for it. " +
            "no_holder means the role has no holder or the routed session is gone. " +
            "unknown means Envoy did not answer, or cannot tell right now which agents are running. " +
            "The session list can be up to five seconds old. Check again after ten minutes before treating a missing holder as gone."
        )
        .optional(),
      limit: z
        .number({ int: true, min: 1, max: MAX_ISSUE_PAGE_LIMIT })
        .describe(`Maximum rows, 1-${MAX_ISSUE_PAGE_LIMIT}; default ${DEFAULT_ISSUE_PAGE_LIMIT}.`)
        .optional(),
      offset: z
        .number({ int: true, min: 0 })
        .describe("Rows to skip before the page; nonnegative integer; default 0.")
        .optional(),
      all: z
        .boolean()
        .describe(
          "Read every matching issue in pages. Dispatch refuses --limit or --offset with this flag, and refuses the list if it changes during each of three readings."
        )
        .optional(),
      json: z
        .boolean()
        .describe(
          "Print one complete JSON object: {issues, total, offset, limit}. Each row includes priority, resolved_priority and priority_from."
        )
        .optional(),
    }),
  } as const satisfies DispatchToolSpec;
}
