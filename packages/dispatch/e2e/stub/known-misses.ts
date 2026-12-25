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

const uuidPattern = /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/gi;

export function requestKey(method: string, url: string): string {
  const parsed = new URL(url);
  const pairs = parsed.search
    .slice(1)
    .split("&")
    .filter((pair) => pair !== "")
    .sort();
  const query = pairs.length === 0 ? "" : `?${pairs.join("&")}`;
  return `${method.toUpperCase()} ${parsed.pathname}${query}`.replace(uuidPattern, "{uuid}");
}

export interface SentRequest {
  readonly method: string;
  readonly url: string;
}

export function unknownMisses(
  sent: readonly SentRequest[],
  known: KnownMisses,
  project: string,
  row: string
): SentRequest[] {
  const allowed = new Set(
    known.entries
      .filter((miss) => miss.project === project && miss.row === row)
      .map((miss) => miss.request)
  );
  return sent.filter(({ method, url }) => !allowed.has(requestKey(method, url)));
}
