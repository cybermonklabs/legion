/**
 * A successful store answer as the store's door sends it: status 200, `body` as JSONEachRow lines,
 * and the server's count of those lines in `X-ClickHouse-Summary`, without which the reader
 * refuses the answer. `init` adds a status, headers or both.
 */
export function storeAnswer(body: string, init: ResponseInit = {}): Response {
  const headers = new Headers(init.headers);
  const rows = body.split("\n").filter((line) => line.trim().length > 0).length;
  headers.set("X-ClickHouse-Summary", JSON.stringify({ result_rows: String(rows) }));
  return new Response(body, { ...init, headers });
}

const backendHeader = "X-ClickHouse-Server-Display-Name";

const replicaTables = [
  "transcripts.load_starts",
  "transcripts.loads",
  "transcripts.messages",
  "transcripts.resets",
  "transcripts.sessions",
  "transcripts.tool_calls",
  "transcripts.usage",
  "events.graded_runs",
  "events.issue_sessions",
  "events.session_batches",
  "events.session_intervals_cuts",
  "events.session_intervals_epochs",
  "events.session_invalidations",
  "events.session_state_sets",
];

/** Simulates the tables visible to the fixture's login, filtered by the requested SQL. */
export function replicaStatusRows(
  sql: string,
  status: (name: string) => Readonly<Record<string, number | string>> | null = () => ({}),
  extraTables: readonly string[] = []
) {
  return [...replicaTables, ...extraTables].flatMap((name) => {
    const [database, table] = name.split(".");
    if (!sql.includes(`('${database}', '${table}')`)) return [];
    const changes = status(name);
    if (changes === null) return [];
    return [
      {
        database,
        table,
        is_readonly: 0,
        is_session_expired: 0,
        log_pointer: "21",
        log_max_index: "20",
        inserts_in_queue: "0",
        queue_size: "0",
        parts_to_check: "0",
        lost_part_count: "0",
        ...changes,
      },
    ];
  });
}

export const readyReplicaProjection = {
  dispatch: "ready",
  github_ci: "ready",
  issue_timeline: "ready",
  experiment_tool_days: "ready",
  session_changes: "ready",
  experiment_tool_days_at_cut: "ready",
};

const fixtureReplicaProjection = {
  ...readyReplicaProjection,
  dispatch: "unknown",
  github_ci: "unknown",
  issue_timeline: "unknown",
  experiment_tool_days: "unknown",
  experiment_tool_days_at_cut: "unknown",
};

/** Answers replica checks in HTTP fixtures without changing their domain data. */
export function withReplicaFixture(
  fetch: (request: Request) => Response | Promise<Response>,
  extraTables: readonly string[] = []
) {
  return async (request: Request) => {
    if (request.headers.get("content-type")?.startsWith("multipart/form-data")) {
      const fields = await request.clone().formData();
      const query = fields.get("query");
      if (typeof query === "string") {
        const sql = query.replaceAll("\r\n", "\n");
        if (sql.includes("FROM events.activity_replica_status_v1"))
          return storeAnswer(JSON.stringify(fixtureReplicaProjection), {
            headers: { [backendHeader]: "fixture-replica" },
          });
        if (sql.includes("FROM system.replicas")) {
          const rows = replicaStatusRows(sql, undefined, extraTables).map((row) =>
            JSON.stringify(row)
          );
          return storeAnswer(rows.join("\n"), { headers: { [backendHeader]: "fixture-replica" } });
        }
      }
    }
    const response = await fetch(request);
    response.headers.set(backendHeader, "fixture-replica");
    return response;
  };
}
