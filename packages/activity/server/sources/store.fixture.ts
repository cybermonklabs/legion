import { replicaCutTables, replicaLogSql, replicaQueueSql } from "./replica";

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

/** Answers replica checks in HTTP fixtures without changing their domain data. */
export function withReplicaFixture(fetch: (request: Request) => Response | Promise<Response>) {
  return async (request: Request) => {
    if (request.headers.get("content-type")?.startsWith("multipart/form-data")) {
      const fields = await request.clone().formData();
      const query = fields.get("query");
      if (typeof query === "string") {
        const sql = query.replaceAll("\r\n", "\n");
        if (sql === replicaLogSql || sql === replicaQueueSql) {
          const rows = replicaCutTables.map(([database, table]) =>
            JSON.stringify({
              database,
              table,
              is_readonly: 0,
              is_session_expired: 0,
              log_pointer: "21",
              log_max_index: "20",
              inserts_in_queue: "0",
            })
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
