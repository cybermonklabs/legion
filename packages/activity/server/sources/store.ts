export type Param = string | number | readonly Param[];
export type Params = Readonly<Record<string, Param>>;
export type StoreReader = <T>(
  sql: string,
  params: Params,
  decode: (raw: unknown) => T,
  signal: AbortSignal,
  executionSeconds?: number
) => AsyncIterable<T>;

function escapeParam(value: string) {
  return value
    .replaceAll("\\", "\\\\")
    .replaceAll("'", "\\'")
    .replaceAll("\t", "\\t")
    .replaceAll("\r", "\\r")
    .replaceAll("\n", "\\n")
    .replaceAll("\0", "\\0");
}

function format(value: Param, nested = false): string {
  if (typeof value === "number") return String(value);
  if (typeof value === "string") return nested ? `'${escapeParam(value)}'` : escapeParam(value);
  return `[${value.map((item) => format(item, true)).join(",")}]`;
}

export function createReader(env: NodeJS.ProcessEnv): StoreReader {
  const url = new URL(env.TRANSCRIPT_STORE_URL ?? env.ACTIVITY_TRANSCRIPT_STORE_URL ?? "");
  const tokenFile = env.TRANSCRIPT_STORE_TOKEN_FILE;
  const identityUrl = env.ACTIVITY_TRANSCRIPT_STORE_IDENTITY_URL;
  if (url.username || url.password || !["https:", "http:"].includes(url.protocol)) {
    throw new Error("Use an HTTP or HTTPS activity store URL without embedded credentials.");
  }
  if (tokenFile && identityUrl) throw new Error("Configure one activity store identity.");
  url.searchParams.set("database", "transcripts");
  url.searchParams.set("default_format", "JSONEachRow");
  url.searchParams.set("readonly", "1");
  url.searchParams.set("wait_end_of_query", "1");
  url.searchParams.set("max_memory_usage", "1500000000");
  url.searchParams.set("max_execution_time", "30");

  return async function* read<T>(
    sql: string,
    params: Params,
    decode: (raw: unknown) => T,
    signal: AbortSignal,
    executionSeconds = 30
  ): AsyncIterable<T> {
    signal.throwIfAborted();
    const body = new FormData();
    body.set("query", sql);
    for (const [key, value] of Object.entries(params)) body.set(`param_${key}`, format(value));
    const headers = new Headers();
    try {
      let token: string | undefined;
      if (tokenFile) token = await Bun.file(tokenFile).text();
      if (identityUrl) {
        const response = await fetch(identityUrl, {
          headers: { "Metadata-Flavor": "Google" },
          signal,
          redirect: "error",
        });
        if (!response.ok) throw new Error("The activity store identity request failed.");
        token = await response.text();
      }
      if (token !== undefined) {
        if (!token.trim()) throw new Error("The activity store identity is empty.");
        headers.set("Authorization", `Bearer ${token.trim()}`);
      }
      const endpoint = executionSeconds === 30 ? url : new URL(url);
      if (endpoint !== url)
        endpoint.searchParams.set("max_execution_time", String(executionSeconds));
      const response = await fetch(endpoint, {
        method: "POST",
        body,
        headers,
        signal,
        redirect: "error",
      });
      if (!response.ok || response.headers.has("X-ClickHouse-Exception-Code") || !response.body) {
        await response.body?.cancel();
        const code = response.headers.get("X-ClickHouse-Exception-Code");
        throw new Error(
          code && /^\d+$/.test(code)
            ? `The activity store read failed (ClickHouse ${code}).`
            : `The activity store read failed (HTTP ${response.status}).`
        );
      }
      const reader = response.body.getReader();
      const utf8 = new TextDecoder("utf-8", { fatal: true });
      let pending = "";
      try {
        while (true) {
          signal.throwIfAborted();
          const next = await reader.read();
          if (next.done) break;
          pending += utf8.decode(next.value, { stream: true });
          let start = 0;
          for (let end = pending.indexOf("\n"); end >= 0; end = pending.indexOf("\n", start)) {
            signal.throwIfAborted();
            if (end > start) yield decode(JSON.parse(pending.slice(start, end)));
            start = end + 1;
          }
          pending = pending.slice(start);
        }
        pending += utf8.decode();
        signal.throwIfAborted();
        if (pending.trim()) yield decode(JSON.parse(pending));
        signal.throwIfAborted();
      } finally {
        await reader.cancel().catch(() => undefined);
      }
    } catch (error) {
      signal.throwIfAborted();
      if (error instanceof SyntaxError)
        throw new Error("The activity store returned invalid JSON.");
      throw error;
    }
  };
}
