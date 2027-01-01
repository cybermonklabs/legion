import { readFileSync } from "node:fs";
import { basename, join } from "node:path";

import type { Page, Request } from "./test";
import type { Dist } from "./two-builds-pair";

export interface VisitReads {
  readonly assets: Set<string>;
  readonly ended: { readonly route: string; readonly said: string }[];
  readonly refused: string[];
  readonly unanswered: Set<Request>;
}

export interface WatchedReads {
  readonly leave: () => void;
  readonly visit: () => VisitReads;
}

const endedCodes = [
  ["API_V1_ENDED", "/api/v1/"],
  ["API_ROUTE_ENDED", "/api/v2/"],
] as const;

export function watchReads(
  page: Page,
  { origin, releasePage }: { readonly origin: string; readonly releasePage: boolean }
): WatchedReads {
  const visitOf = new WeakMap<Request, VisitReads>();
  const nextVisit = (): VisitReads => ({
    assets: new Set(),
    ended: [],
    refused: [],
    unanswered: new Set(),
  });
  let visit = nextVisit();
  let leaving = false;
  page.on("framenavigated", (frame) => {
    if (frame !== page.mainFrame() || !leaving) return;
    leaving = false;
    visit = nextVisit();
  });
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.origin !== origin) return;
    if (url.pathname.startsWith("/assets/")) visit.assets.add(url.pathname);
    if (!url.pathname.startsWith("/api/")) return;
    visitOf.set(request, visit);
    visit.unanswered.add(request);
  });
  page.on("requestfailed", (request) => {
    const reads = visitOf.get(request);
    const failure = request.failure()?.errorText;
    if (failure !== "net::ERR_ABORTED") {
      reads?.refused.push(
        `${request.method()} ${new URL(request.url()).pathname} failed: ${failure}`
      );
    }
    reads?.unanswered.delete(request);
  });
  page.on("response", async (response) => {
    const request = response.request();
    const reads = visitOf.get(request);
    if (reads === undefined) return;
    if (response.status() >= 400) {
      const { pathname } = new URL(request.url());
      const route = `${request.method()} ${pathname}`;
      const body: { readonly code?: string; readonly error?: string } | null = await response
        .json()
        .catch(() => null);
      if (
        releasePage &&
        response.status() === 410 &&
        endedCodes.some(([code, prefix]) => body?.code === code && pathname.startsWith(prefix))
      ) {
        reads.ended.push({ route, said: body?.error ?? "" });
      } else {
        reads.refused.push(
          `${route} answered ${response.status()} ${body?.code ?? "with no code"}`
        );
      }
    }
    reads.unanswered.delete(request);
  });
  return {
    leave: () => {
      leaving = true;
    },
    visit: () => visit,
  };
}

export async function unlessEnded(
  { ended }: Pick<VisitReads, "ended">,
  step: () => Promise<void> | undefined
): Promise<void> {
  try {
    if (ended.length === 0) await step();
  } catch (error) {
    if (ended.length === 0) throw error;
  }
}

export function uncaughtBeside(
  { ended }: Pick<VisitReads, "ended">,
  uncaught: readonly Error[]
): string[] {
  return uncaught
    .filter((error) => !ended.some(({ said }) => said === error.message))
    .map((error) => `uncaught ${error.name}: ${error.message}`);
}

export interface ExcusedVisit {
  readonly url: string;
  readonly routes: readonly string[];
}

export function excusedVisit(url: string, { ended }: Pick<VisitReads, "ended">): ExcusedVisit {
  return { routes: [...new Set(ended.map(({ route }) => route))], url };
}

export function excusedLines(where: string, excused: readonly ExcusedVisit[]): string {
  return [
    `${where}: ${excused.length} visits excused for a route that answered 410 ${endedCodes.map(([code]) => code).join(" or ")}`,
    ...excused.map(({ routes, url }) => `  ${url}: ${routes.join(", ")}`),
  ].join("\n");
}

export function filesReachedBy(dist: Dist, loaded: Iterable<string>): Set<string> {
  const files = [...dist.files.keys()].filter((file) => /\.(js|css)$/.test(file));
  const reached = new Set<string>();
  const left = [...loaded];
  for (let file = left.pop(); file !== undefined; file = left.pop()) {
    if (reached.has(file) || dist.named.has(file) || !dist.files.has(file)) continue;
    reached.add(file);
    const text = readFileSync(join(dist.dir, file), "utf8");
    left.push(...files.filter((other) => text.includes(basename(other))));
  }
  return reached;
}
