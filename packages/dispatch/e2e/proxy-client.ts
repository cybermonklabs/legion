import { type DispatchProcess, responseAttributionHeader } from "./harness-processes";
import { isLiveSocketUrl } from "./live-socket-watch";
import type { ProxiedRequest, ProxiedSocket } from "./round-robin-proxy";
import type { Response } from "./test";

export async function proxyRequests(origin: string): Promise<ProxiedRequest[]> {
  const response = await fetch(new URL("/_proxy/requests", origin));
  if (response.status !== 200) throw new Error(`proxy request log answered ${response.status}`);
  return (await response.json()) as ProxiedRequest[];
}

export async function proxySockets(origin: string): Promise<ProxiedSocket[]> {
  const response = await fetch(new URL("/_proxy/sockets", origin));
  if (response.status !== 200) throw new Error(`proxy socket log answered ${response.status}`);
  return (await response.json()) as ProxiedSocket[];
}

export function isDocumentSocketUrl(url: URL, id: string): boolean {
  return url.pathname === `/ws/doc/${id}`;
}

export async function documentSockets(origin: string, id: string): Promise<ProxiedSocket[]> {
  return (await proxySockets(origin)).filter(({ path }) =>
    isDocumentSocketUrl(new URL(path, origin), id)
  );
}

export async function pageSockets(origin: string, id: string) {
  const doc: ProxiedSocket[] = [];
  const live: ProxiedSocket[] = [];
  for (const socket of await proxySockets(origin)) {
    const url = new URL(socket.path, origin);
    if (isDocumentSocketUrl(url, id)) doc.push(socket);
    if (isLiveSocketUrl(url)) live.push(socket);
  }
  return { doc, live };
}

export function socketStates(sockets: readonly ProxiedSocket[]) {
  return sockets.map(({ closed, id, open }) => ({ closed, id, open }));
}

export interface Attribution {
  readonly id: string;
  readonly origin: string;
  readonly process: string;
}

function parseAttribution(raw: string | null): Attribution | null {
  if (raw === null) return null;
  try {
    const parsed = JSON.parse(raw);
    if (
      typeof parsed?.id === "string" &&
      typeof parsed?.origin === "string" &&
      URL.canParse(parsed.origin) &&
      typeof parsed?.process === "string"
    ) {
      return parsed;
    }
  } catch {
    return null;
  }
  return null;
}

export async function matchProxyResponse<T extends ProxiedRequest>(
  response: Pick<Response, "headerValue" | "url" | "fromServiceWorker">,
  requests: readonly T[],
  expected: { method: string; process: DispatchProcess; before?: ReadonlySet<string> }
): Promise<{ attribution: Attribution | null; recorded: T | null; request: T | null }> {
  const attribution = parseAttribution(await response.headerValue(responseAttributionHeader));
  if (attribution === null) return { attribution, recorded: null, request: null };
  const url = new URL(response.url());
  const matches = requests.filter(({ id }) => id === attribution.id);
  const recorded = matches[0] ?? null;
  const valid =
    attribution.process === expected.process &&
    !expected.before?.has(attribution.id) &&
    matches.length === 1 &&
    recorded?.upstream === expected.process &&
    recorded.method === expected.method &&
    recorded.path === `${url.pathname}${url.search}` &&
    !response.fromServiceWorker();
  return { attribution, recorded, request: valid ? recorded : null };
}
