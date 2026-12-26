import { createHash } from "node:crypto";

export interface KnownMiss {
  readonly project: string;
  readonly row: string;
  readonly request: string;
}

export interface KnownMisses {
  readonly entries: readonly KnownMiss[];
}

export function knownMisses(...entries: KnownMiss[]): KnownMisses {
  return { entries };
}

function sortedQuery(search: string): string {
  const pairs = search
    .slice(1)
    .split("&")
    .filter((pair) => pair !== "")
    .map((pair, index) => ({ index, key: pair.split("=")[0] ?? pair, pair }));
  pairs.sort((left, right) =>
    left.key === right.key ? left.index - right.index : left.key < right.key ? -1 : 1
  );
  return pairs.length === 0 ? "" : `?${pairs.map(({ pair }) => pair).join("&")}`;
}

export function requestKey(method: string, url: string, body?: string | null): string {
  const parsed = new URL(url);
  const read = `${method.toUpperCase()} ${parsed.pathname}${sortedQuery(parsed.search)}`;
  if (body === undefined || body === null || body === "") return read;
  return `${read} body:${createHash("sha256").update(body).digest("hex")}`;
}

export interface SentRequest {
  readonly method: string;
  readonly url: string;
  readonly body?: string | null;
}

const UUID = "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}";

function matcher(request: string): (key: string) => boolean {
  if (!request.includes("{uuid}")) return (key) => key === request;
  const pattern = request
    .split("{uuid}")
    .map((part) => part.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"))
    .join(UUID);
  const expression = new RegExp(`^${pattern}$`, "i");
  return (key) => expression.test(key);
}

export function unknownMisses(
  sent: readonly SentRequest[],
  known: KnownMisses,
  project: string,
  row: string
): SentRequest[] {
  const allowed = known.entries
    .filter((miss) => miss.project === project && miss.row === row)
    .map((miss) => matcher(miss.request));
  return sent.filter(({ method, url, body }) => {
    const key = requestKey(method, url, body);
    return !allowed.some((allows) => allows(key));
  });
}
