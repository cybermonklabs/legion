import { createHash } from "node:crypto";

import { stubOrigin } from "./origin";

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

export function openIssueListMisses(
  key: string,
  { project, row }: Omit<KnownMiss, "request">
): KnownMiss[] {
  return [
    `limit=200&open=true&project=${key}&sort=status`,
    `label=legion&limit=200&open=true&project=${key}&sort=rank&status=todo`,
    `limit=250&open=true&project=${key}&sort=created`,
    `limit=0&open=true&project=${key}&sort=created`,
  ].map((query) => ({ project, request: `GET //stub/api/v2/issues?${query}`, row }));
}

function decodedName(pair: string): string {
  const raw = pair.split("=")[0] ?? pair;
  let name = "";
  for (let at = 0; at < raw.length; at += 1) {
    const here = raw[at];
    const hex = here === "%" ? raw.slice(at + 1, at + 3) : "";
    if (here === "+") {
      name += " ";
    } else if (/^[0-9a-fA-F]{2}$/.test(hex)) {
      name += String.fromCharCode(Number.parseInt(hex, 16));
      at += 2;
    } else {
      name += here;
    }
  }
  return name;
}

function sortedQuery(search: string): string {
  const pairs = search
    .slice(1)
    .split("&")
    .map((pair, index) => ({ index, name: decodedName(pair), pair }));
  pairs.sort((left, right) =>
    left.name === right.name ? left.index - right.index : left.name < right.name ? -1 : 1
  );
  return search === "" ? "" : `?${pairs.map(({ pair }) => pair).join("&")}`;
}

export type RequestBody = string | Uint8Array | null | undefined;

export function requestKey(method: string, url: string, body?: RequestBody): string {
  const parsed = new URL(url);
  const before = url.split("#")[0] ?? url;
  const search = before.includes("?") ? before.slice(before.indexOf("?")) : "";
  const where = parsed.origin === new URL(stubOrigin()).origin ? "//stub" : parsed.origin;
  const read = `${method.toUpperCase()} ${where}${parsed.pathname}${sortedQuery(search)}`;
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
