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
