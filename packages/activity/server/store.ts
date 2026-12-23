import { compactRows } from "./store-formats";

const MAX_ROWS = 50_000;
const MAX_BYTES = 12_000_000;
const METADATA_URL =
  "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/identity?audience=transcript-store&format=full";

type Parameter = string | number | boolean | readonly (string | number)[];
export type QueryParams = Readonly<Record<string, Parameter>>;
export interface QueryOptions {
  limit?: number;
  utcDates?: boolean;
  signal?: AbortSignal;
}

export interface Store {
  query<Row>(
    name: string,
    sql: string,
    params?: QueryParams,
    options?: QueryOptions
  ): Promise<Row[]>;
}

export class StoreReadError extends Error {
  constructor(
    message: string,
    readonly detail?: string,
    readonly operation?: string
  ) {
    super(message);
  }
}

function escapeParameter(value: string) {
  return value
    .replaceAll("\\", "\\\\")
    .replaceAll("'", "\\'")
    .replaceAll("\t", "\\t")
    .replaceAll("\n", "\\n")
    .replaceAll("\r", "\\r");
}

function parameter(value: Parameter): string {
  if (typeof value === "string") return escapeParameter(value);
  if (typeof value === "boolean") return value ? "1" : "0";
  if (typeof value === "number") return String(value);
  return `[${value.map((entry) => (typeof entry === "string" ? `'${escapeParameter(entry)}'` : String(entry))).join(",")}]`;
}

export function createStore(env = process.env, request = fetch): Store {
  const tokenFile = env.TRANSCRIPT_STORE_TOKEN_FILE;
  const podUrl = env.TRANSCRIPT_STORE_URL;
  if (Boolean(tokenFile) !== Boolean(podUrl))
    throw new Error("Set TRANSCRIPT_STORE_URL and TRANSCRIPT_STORE_TOKEN_FILE together.");
  const endpoint = podUrl ?? env.ACTIVITY_TRANSCRIPT_STORE_URL;
  if (!endpoint)
    throw new Error("Set ACTIVITY_TRANSCRIPT_STORE_URL to the internal store endpoint.");
  const base = new URL(endpoint);
  if (!podUrl && base.protocol !== "https:")
    throw new Error("The internal store endpoint must use HTTPS.");

  let identity: { value: string; expires: number } | undefined;
  let pending: Promise<string> | undefined;
  async function refreshIdentity() {
    const response = await request(METADATA_URL, {
      headers: { "Metadata-Flavor": "Google" },
      signal: AbortSignal.timeout(4_000),
      redirect: "error",
    });
    const value = (await response.text()).trim();
    const payload = value.split(".")[1];
    if (!response.ok || !payload) throw new Error("The box has no transcript-store identity.");
    const expires = Number(JSON.parse(Buffer.from(payload, "base64url").toString()).exp) * 1_000;
    if (!Number.isFinite(expires) || expires <= Date.now())
      throw new Error("The box identity has expired.");
    identity = { value, expires };
    return value;
  }
  function bearer() {
    if (tokenFile)
      return Bun.file(tokenFile)
        .text()
        .then((value) => value.trim());
    if (identity && identity.expires - Date.now() > 300_000) return Promise.resolve(identity.value);
    pending ??= refreshIdentity().finally(() => {
      pending = undefined;
    });
    return pending;
  }

  return {
    async query<Row>(
      name: string,
      sql: string,
      params: QueryParams = {},
      options: QueryOptions = {}
    ) {
      const limit = options.limit ?? MAX_ROWS;
      if (!Number.isSafeInteger(limit) || limit < 1 || limit > MAX_ROWS)
        throw new RangeError("Invalid store row limit.");
      const url = new URL(base);
      url.search = new URLSearchParams({
        database: "transcripts",
        wait_end_of_query: "1",
        readonly: "1",
        max_execution_time: "30",
        max_memory_usage: "1500000000",
        default_format: options.utcDates ? "JSONCompactEachRowWithNamesAndTypes" : "JSONEachRow",
      }).toString();
      const body = new FormData();
      body.set("query", sql);
      for (const [key, value] of Object.entries(params)) body.set(`param_${key}`, parameter(value));
      try {
        const token = await bearer();
        if (!token) throw new Error("Empty store identity.");
        const timeout = AbortSignal.timeout(35_000);
        const response = await request(url, {
          method: "POST",
          body,
          headers: { Authorization: `Bearer ${token}` },
          signal: options.signal ? AbortSignal.any([timeout, options.signal]) : timeout,
          redirect: "error",
        });
        const code = response.headers.get("X-ClickHouse-Exception-Code");
        if (!response.ok || code !== null) {
          await response.body?.cancel();
          const detail = code && /^\d{1,6}$/.test(code) ? `ClickHouse error ${code}` : undefined;
          throw new StoreReadError("The activity store did not complete this read.", detail, name);
        }
        const rows: Row[] = [];
        const parse = options.utcDates ? compactRows() : JSON.parse;
        function append(line: string) {
          const row = parse(line) as Row | undefined;
          if (row !== undefined) rows.push(row);
        }
        const reader = response.body?.getReader();
        if (!reader) throw new Error("Store returned no body.");
        const decoder = new TextDecoder();
        let bytes = 0;
        let line = "";
        try {
          for (;;) {
            const { done, value } = await reader.read();
            if (done) break;
            bytes += value.byteLength;
            if (bytes > MAX_BYTES) throw new Error("Store exceeded its byte limit.");
            line += decoder.decode(value, { stream: true });
            let start = 0;
            for (let end = line.indexOf("\n"); end !== -1; end = line.indexOf("\n", start)) {
              if (end > start) append(line.slice(start, end));
              if (rows.length > limit) throw new Error("Store exceeded its row limit.");
              start = end + 1;
            }
            line = line.slice(start);
          }
          line += decoder.decode();
          if (line.trim()) append(line);
          if (rows.length > limit) throw new Error("Store exceeded its row limit.");
        } finally {
          await reader.cancel().catch(() => undefined);
        }
        return rows;
      } catch (error) {
        console.error(
          `${name}: ${error instanceof SyntaxError ? "invalid store response" : error instanceof Error ? error.name : "request failed"}`
        );
        if (error instanceof StoreReadError) throw error;
        throw new StoreReadError("The activity store did not complete this read.", undefined, name);
      }
    },
  };
}
