/** Table of writes for the read-back guard and value test.
 *
 *  Each write route a stubbed row can send maps either to `{ changes: "nothing" }` or to the GET
 *  route templates it changes, each with the bindings that produce the affected path parameters.
 *  Every line cites the Go handler and/or test in `packages/envoy/internal/dispatch/` that proves
 *  the write modifies that read. */
import type { ContractGetRoute, OpenApiWriteRouteKey } from "./contract";

/** The five ways a table line binds a read route's path parameter. */
export type ReadParamBinding =
  /** A parameter of the write's own path template, e.g. `{ kind: "writePath", param: "id" }`. */
  | { readonly kind: "writePath"; readonly param: string }
  /** A JSON pointer into the write's 2xx answer body, e.g. `{ kind: "answerPointer", pointer: "/id" }`. */
  | { readonly kind: "answerPointer"; readonly pointer: string }
  /** A relation the write entry's state declares, e.g. `ancestors` of path param `"key"`. */
  | {
      readonly kind: "stateRelation";
      readonly relation: "ancestors";
      readonly fromParam: string;
    }
  /** A JSON pointer into the write's request body holding an id list, e.g. `"/read_replies"`. */
  | { readonly kind: "bodyList"; readonly pointer: string }
  /** `dispatch://<KEY>` issue citations in the write's text at a request body JSON pointer. */
  | { readonly kind: "bodyCitations"; readonly pointer: string };

export interface ChangedRead<R extends ContractGetRoute = ContractGetRoute> {
  readonly route: R;
  /** Path parameter bindings for `route`; `{}` when `route` has no path parameters. */
  readonly bind: Readonly<Record<string, ReadParamBinding>>;
}

export type WriteEffect =
  | { readonly changes: "nothing" }
  | { readonly changes: readonly [ChangedRead, ...ChangedRead[]] };

export type WritesTable = Readonly<Partial<Record<OpenApiWriteRouteKey, WriteEffect>>>;

export const WRITES_TABLE: WritesTable = {
  "PUT /api/v1/me/documents/{id}/read": {
    changes: [
      // Upserts `user_document_reads` and appends no event:
      // packages/envoy/internal/dispatch/api/decisions.go: putDocumentRead / writeDocumentRead
      {
        route: "/api/v1/me/documents/{id}/read",
        bind: { id: { kind: "writePath", param: "id" } },
      },
    ],
  },

  "PUT /api/v1/me/issues/{key}/state": {
    changes: [
      // Upserts `user_issue_state`:
      // packages/envoy/internal/dispatch/api/state.go:34-48,248-256
      { route: "/api/v1/me/state", bind: {} },
      // Appends `user_state.updated` owned by the project (moves no issue's `updated_at`),
      // advancing `event_head` and the event log:
      // packages/envoy/internal/dispatch/api/state.go:158,257-259
      // packages/envoy/internal/dispatch/routes/whoami_test.go:133-167
      { route: "/auth/whoami", bind: {} },
      // packages/envoy/internal/dispatch/api/as_of_logs_test.go:196-209,256-262
      { route: "/api/v1/events/log", bind: {} },
    ],
  },

  "PUT /api/v1/me/agents/{session_id}/state": {
    changes: [
      // Writes `user_agent_state`, `user_agent_read`, `user_agent_pin`, `user_agent_reply_read`:
      // packages/envoy/internal/dispatch/api/state.go:275-278,431-468,527-638
      { route: "/api/v1/me/agents/state", bind: {} },
      // Marks replies named by `read_replies` (or covered by `read_through`) read:
      // packages/envoy/internal/dispatch/api/state.go:547-556,577-618
      // packages/envoy/internal/dispatch/api/inbox_rows_test.go:267-288
      { route: "/api/v1/me/replies", bind: {} },
      // Appends `user_agent_state.updated` (owned by the session, naming no issue):
      // packages/envoy/internal/dispatch/api/state.go:386-392,454
      // packages/envoy/internal/dispatch/routes/whoami_test.go:133-167
      { route: "/auth/whoami", bind: {} },
      // packages/envoy/internal/dispatch/api/as_of_logs_test.go:196-209,256-262
      { route: "/api/v1/events/log", bind: {} },
    ],
  },

  "PUT /api/v1/me/asks/{id}/snooze": {
    changes: [
      // Upserts `user_ask_snooze`; `GET /api/v1/inbox` carries `snoozed_until` (while
      // `GET /api/v1/asks/{id}` does not, api/asks.go:1126-1149):
      // packages/envoy/internal/dispatch/api/ask_snooze.go:20-24,136-139
      { route: "/api/v1/inbox", bind: {} },
      // A snoozed ask no longer waits on its snoozer, so the reader's count and its session's
      // count of asks waiting on them drop:
      // packages/envoy/internal/dispatch/api/inbox_counts.go:33-47,65-81
      { route: "/api/v1/me/asks/waiting-count", bind: {} },
      { route: "/api/v1/me/asks/by-session", bind: {} },
      // Appends `user_state.updated` owned by the ask's project when the snooze moves:
      // packages/envoy/internal/dispatch/api/ask_snooze.go:151,209-222,239-244
      // packages/envoy/internal/dispatch/routes/whoami_test.go:133-167
      { route: "/auth/whoami", bind: {} },
      // packages/envoy/internal/dispatch/api/as_of_logs_test.go:196-209,256-262
      { route: "/api/v1/events/log", bind: {} },
    ],
  },

  "PUT /api/v1/me/threads/{id}/read": {
    changes: [
      // Advances `user_threads.read_through` (204 No Content):
      // packages/envoy/internal/dispatch/api/replies.go:1000-1044,1124-1128
      // packages/envoy/internal/dispatch/api/inbox_rows_test.go:264-288
      { route: "/api/v1/me/replies", bind: {} },
      // Appends `user_thread_state.updated` owned by the thread's project when the mark moves:
      // packages/envoy/internal/dispatch/api/replies.go:1032-1041,1129-1131
      // packages/envoy/internal/dispatch/routes/whoami_test.go:133-167
      { route: "/auth/whoami", bind: {} },
      // packages/envoy/internal/dispatch/api/as_of_logs_test.go:196-209,256-262
      { route: "/api/v1/events/log", bind: {} },
    ],
  },

  "POST /api/v1/search-records/{id}/opened-hits": {
    changes: [
      // Inserts one row of `search_opened_hits` for the caller's own search record and appends
      // no event (201 the stored hit):
      // packages/envoy/internal/dispatch/api/search_opened_hits.go:56-70,90-128
      // The search records' read carries each record's opened hits, oldest first:
      // packages/envoy/internal/dispatch/api/search_records_read.go:198,507-511,516
      { route: "/api/v1/search-records", bind: {} },
    ],
  },

  "POST /api/v1/issues/{key}/comments": {
    changes: [
      // Inserts the comment row on `{key}`:
      // packages/envoy/internal/dispatch/api/comment_create.go:318-320,1375-1382
      {
        route: "/api/v1/issues/{key}/comments",
        bind: { key: { kind: "writePath", param: "key" } },
      },
      // Appends `comment.created` owned by the issue, advancing `issues.last_seq` and `updated_at`:
      // packages/envoy/internal/dispatch/api/comment_create.go:319,1423-1425
      // packages/envoy/internal/dispatch/events/broker.go:252-255
      {
        route: "/api/v1/issues/{key}",
        bind: { key: { kind: "writePath", param: "key" } },
      },
      // Mints the new comment's UUID and answers 201 with `/id`:
      // packages/envoy/internal/dispatch/api/comment_create.go:1235,1298-1302
      {
        route: "/api/v1/comments/{id}",
        bind: { id: { kind: "answerPointer", pointer: "/id" } },
      },
      // Indexes `dispatch://<KEY>` citations in `/body`, incrementing each cited issue's
      // `referenced_by_count`:
      // packages/envoy/internal/dispatch/api/comment_create.go:1391-1397
      // packages/envoy/internal/dispatch/api/backlink_counts_test.go:277-283,306-332
      {
        route: "/api/v1/issues/{key}",
        bind: { key: { kind: "bodyCitations", pointer: "/body" } },
      },
      // Indexes `dispatch://<KEY>` citations in `/body`, adding the comment to each cited
      // issue's `linked_from` references read:
      // packages/envoy/internal/dispatch/api/comment_create.go:1391-1397
      // packages/envoy/internal/dispatch/api/references.go:988-1046
      // packages/envoy/internal/dispatch/api/body_display_trees_test.go:476
      {
        route: "/api/v1/issues/{key}/references",
        bind: { key: { kind: "bodyCitations", pointer: "/body" } },
      },
      // Rolls child `updated_at` up into every ancestor's `children[].active_at`:
      // packages/envoy/internal/dispatch/events/broker.go:252-255
      // packages/envoy/internal/dispatch/api/issue_queries.go:1863-1877
      {
        route: "/api/v1/issues/{key}",
        bind: { key: { kind: "stateRelation", relation: "ancestors", fromParam: "key" } },
      },
      // `IssueSummary` rows carry `updated_at` and `last_seq`:
      // packages/envoy/internal/dispatch/events/broker.go:252-255
      // packages/envoy/internal/dispatch/api/issue_list_equality_test.go:94
      { route: "/api/v1/issues", bind: {} },
      // Appends `comment.created` to the issue's event feed:
      // packages/envoy/internal/dispatch/api/comment_create.go:1423-1425
      // packages/envoy/internal/dispatch/api/events.go:44-48
      {
        route: "/api/v1/issues/{key}/events",
        bind: { key: { kind: "writePath", param: "key" } },
      },
      // `comment.created` is a collaborator event (`reasonPosted`), updating `people`/`agents` and `last_at`:
      // packages/envoy/internal/dispatch/api/comment_create.go:1423-1425
      // packages/envoy/internal/dispatch/api/issue_collaborators.go:45-54,197-237
      {
        route: "/api/v1/issues/{key}/collaborators",
        bind: { key: { kind: "writePath", param: "key" } },
      },
      // Appends `comment.created` to the global event log and advances `event_head`:
      // packages/envoy/internal/dispatch/api/as_of_logs_test.go:196-209,256-262
      { route: "/api/v1/events/log", bind: {} },
      // packages/envoy/internal/dispatch/routes/whoami_test.go:133-167
      { route: "/auth/whoami", bind: {} },
    ],
  },
};
