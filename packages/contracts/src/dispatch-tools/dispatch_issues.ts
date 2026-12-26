import { DEFAULT_ISSUE_PAGE_LIMIT, MAX_ISSUE_PAGE_LIMIT } from "../dispatch-api-constants";
import { ISSUE_STATUSES } from "../dispatch-tools-constants";
import { type DispatchToolSpec, ISSUE_ROUTE_STATUSES } from "./shared";

export const dispatch_issues = {
  name: "dispatch_issues",
  order: 4800,
  example: { project: "PROJ", limit: 250, offset: 250 },
  description:
    "List a project's issues for a roadmap or backlog pass, or, with no project, every project's issues in the one board order (rank, then creation time, then key), each line naming its project. Each issue carries " +
    "its status, priority, parent, labels, open-ask count, progress (its spec's task-list items and " +
    "its direct children, each done of total, as `tasks 3/7 · children 2/5`, each only when it has " +
    "any), and route with whether it reaches anyone (a row's text names a route only when no live " +
    "session holds it: nobody does, its holder is unresponsive, or that is unknown; `details` carry " +
    "every route), " +
    "so you can see backlog shape without opening every issue. Optionally filter by status, parent, " +
    "label, priority, route status, or how recently it changed; priority takes one or more of 0-3 " +
    "(P0-P3) and null for an issue that resolves no priority, so an owner's P0/P1 audit is " +
    "priority [0, 1]. The priority a row prints and the filter matches is the one the issue " +
    "resolves to: its own, else that of the nearest issue above it that has one, so a child with " +
    "no priority of its own under a P0 issue is listed under 0 and its row reads P0 (from <KEY>), " +
    "naming the issue it comes from. " +
    'route_status "no_holder" lists every open issue whose route names a role nobody holds or a ' +
    "session that is not running, as of the server's copy of the listener's session list, at " +
    "most 5 s old, whatever its priority. A restarting " +
    "session is absent for minutes, so an issue is unowned only when a read ten minutes later agrees. " +
    "Do not use it to search by keyword or phrase; dispatch search remains the keyword surface. " +
    "Dispatch pages the list: limit sets the page size (default " +
    `${DEFAULT_ISSUE_PAGE_LIMIT}, max ${MAX_ISSUE_PAGE_LIMIT}) and offset selects where it starts ` +
    "(default 0), and the answer names how many issues match, so repeat with the next offset to " +
    "walk every matching issue. A walk is exact only while the list does not change: an issue " +
    "that enters or leaves what the filters match, or whose status or rank changes, between two " +
    "pages shifts rows across a page boundary, so one issue can come back twice and another never. " +
    "all takes the whole filtered list in one read instead, for a caller that must not miss or " +
    "repeat a row while other writers change the list, and especially for one whose own writes " +
    "move issues out of what it filtered on. json prints the listing as one JSON object, for a " +
    "program such as jq to read.",
  arguments: (z) => ({
    project: z
      .string()
      .describe(
        "Project key to list issues from. Without it the list holds every project's issues in the one board order across projects, a page at a time with limit and offset, so you can read an issue's neighbours of any project before you move it between them with dispatch issue-update."
      )
      .optional(),
    status: z.enum(ISSUE_STATUSES).describe("Optional lifecycle status filter.").optional(),
    parent: z.string().describe("Optional parent issue key filter.").optional(),
    label: z.string().describe("Optional label filter.").optional(),
    priority: z
      .array(z.number({ int: true, min: 0, max: 3 }).nullable(), { min: 1, max: 5 })
      .describe(
        "Optional priority filter: one or more of 0 (P0, highest) through 3 (P3, lowest), and null " +
          "for an issue that resolves no priority; an issue matching any listed value is returned. " +
          "A value matches the priority an issue resolves to: its own, else that of the nearest " +
          "issue above it that has one."
      )
      .optional(),
    updated_since: z
      .string()
      .describe("Optional RFC3339 timestamp; only issues updated at or after it.")
      .optional(),
    route_status: z
      .enum(ISSUE_ROUTE_STATUSES)
      .describe(
        "Optional: only open issues whose route is in this state. live: a running session holds " +
          "the role or is the routed session. holder_unresponsive: that session has missed its " +
          "heartbeats without ending, so the route still reaches it and its messages wait. " +
          "no_holder: nobody running holds the role, or the session is gone, right now. " +
          "unknown: the Envoy listener did not answer."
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
        "Take every matching issue in one unpaged read, so no row is missed or repeated while " +
          "the list changes. Refused with limit or offset."
      )
      .optional(),
    json: z
      .boolean()
      .describe(
        "Print the listing as one JSON object and nothing else: {issues, total, offset, limit}, " +
          "each issue with its status, its own priority, the priority it resolves to and the " +
          "issue that comes from (priority, resolved_priority, priority_from), parent and labels. " +
          "The dispatch command prints it whole, also on a host that cuts long output."
      )
      .optional(),
  }),
} as const satisfies DispatchToolSpec;
