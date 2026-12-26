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

function decodedName(pair: string): string {
  const name = (pair.split("=")[0] ?? pair)
    .replace(/\+/g, " ")
    .replace(/%([0-9a-fA-F]{2})/g, (_, hex: string) => `%${hex.toUpperCase()}`);
  try {
    return decodeURIComponent(name);
  } catch {
    return name;
  }
}

function sortedQuery(search: string): string {
  const pairs = search
    .slice(1)
    .split("&")
    .filter((pair) => pair !== "")
    .map((pair, index) => ({ index, name: decodedName(pair), pair }));
  pairs.sort((left, right) =>
    left.name === right.name ? left.index - right.index : left.name < right.name ? -1 : 1
  );
  return pairs.length === 0 ? "" : `?${pairs.map(({ pair }) => pair).join("&")}`;
}

export type RequestBody = string | Uint8Array | null | undefined;

export function requestKey(method: string, url: string, body?: RequestBody): string {
  const parsed = new URL(url);
  const read = `${method.toUpperCase()} ${parsed.pathname}${sortedQuery(parsed.search)}`;
  const empty = body === undefined || body === null || body.length === 0;
  if (empty) return read;
  return `${read} body:${createHash("sha256").update(body).digest("hex")}`;
}

export interface SentRequest {
  readonly method: string;
  readonly url: string;
  readonly body?: RequestBody;
}

const UUID = "[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}";

function matcher(request: string): (key: string) => boolean {
  if (!request.includes("{uuid}")) return (key) => key === request;
  const pattern = request
    .split("{uuid}")
    .map((part) => part.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"))
    .join(UUID);
  const expression = new RegExp(`^${pattern}$`);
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
