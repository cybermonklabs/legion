import { readFileSync } from "node:fs";

import type { Page } from "@playwright/test";

import { type CorpusWrites, guardCorpus, plainObject, stringList } from "./corpus-guard";
import type { SeededReadMarks } from "./review-routes";

const SHOT_READS_FILE = new URL(
  "../../envoy/internal/dispatch/api/testdata/visual-shot-reads.json",
  import.meta.url
);
const shotListFile = plainObject(JSON.parse(readFileSync(SHOT_READS_FILE, "utf8")));
const shotList = {
  auth: stringList(shotListFile?.auth),
  live: stringList(shotListFile?.live),
  reads: stringList(shotListFile?.reads),
};
if (shotList.reads === undefined || shotList.live === undefined || shotList.auth === undefined) {
  throw new Error(
    `${SHOT_READS_FILE.pathname} holds no list of reads, of live views and of sign-in reads: ` +
      "every visual row's reads would be held to nothing"
  );
}
const listedReads: readonly string[] = shotList.reads;
const listedViews: readonly string[] = shotList.live;
const listedAuthReads: readonly string[] = shotList.auth;

const AUTH_PREFIX = "/auth/";

const OPENAPI_FILES = [
  new URL("../../contracts/schemas/dispatch-openapi.json", import.meta.url),
  new URL("../../contracts/schemas/dispatch-openapi-v2.json", import.meta.url),
];
const getRoutes: readonly (readonly string[])[] = OPENAPI_FILES.flatMap((file) =>
  Object.entries(plainObject(plainObject(JSON.parse(readFileSync(file, "utf8")))?.paths) ?? {})
    .filter(([, item]) => plainObject(item)?.get !== undefined)
    .map(([route]) => route.split("/"))
);
for (const file of OPENAPI_FILES) {
  const prefix = file.pathname.endsWith("-v2.json") ? "/api/v2/" : "/api/v1/";
  if (!getRoutes.some((route) => route.join("/").startsWith(prefix))) {
    throw new Error(
      `${file.pathname} names no GET route under ${prefix}: every read of it would be one of no route`
    );
  }
}

const isWildcard = (segment: string): boolean => segment.startsWith("{") && segment.endsWith("}");

function routeOf(path: string): string | undefined {
  const segments = path.split("/");
  let best: readonly string[] | undefined;
  for (const route of getRoutes) {
    if (route.length !== segments.length) continue;
    if (!route.every((part, at) => isWildcard(part) || part === segments[at])) continue;
    if (best === undefined) {
      best = route;
      continue;
    }
    const chosen = best;
    const differs = route.findIndex(
      (part, at) => isWildcard(part) !== isWildcard(chosen[at] ?? "")
    );
    if (differs >= 0 && !isWildcard(route[differs] ?? "")) best = route;
  }
  return best?.join("/");
}

export function unlistedShotReads(reads: ReadonlySet<string>): string[] {
  const unlisted: string[] = [];
  for (const path of reads) {
    if (path.startsWith(AUTH_PREFIX)) {
      if (!listedAuthReads.includes(path)) unlisted.push(`${path} (sign-in read)`);
      continue;
    }
    const route = routeOf(path);
    if (route === undefined) unlisted.push(`${path} (no route)`);
    else if (!listedReads.includes(route)) unlisted.push(`${path} (${route})`);
  }
  return unlisted.sort();
}

function isShotView(kind: string): boolean {
  return listedViews.includes(kind);
}

export function unlistedShotViews(views: ReadonlySet<string>): string[] {
  return [...views].filter((kind) => !isShotView(kind)).sort();
}

export function guardSharedCorpus(page: Page, seeded: SeededReadMarks): Promise<CorpusWrites> {
  return guardCorpus(page, seeded, isShotView);
}

export const CORPUS_WRITE_MESSAGE =
  "the writes this row's page made to the corpus every visual row shares, which the guard " +
  "stopped: a page of the shot set must draw without writing, and a read mark it writes as it " +
  "draws belongs in the seed (markWhatTheShotPagesRead, e2e/review-seed.ts), which the guard " +
  "lets the page write again exactly as the seed wrote it (isSeededReadMark, e2e/corpus-guard.ts)";

export const UNLISTED_READ_MESSAGE =
  "the reads and live views of this row's page that packages/envoy/internal/dispatch/api/" +
  "testdata/visual-shot-reads.json does not name: the Go test that holds the server's writes " +
  "while it answers them (TestTheVisualShotReadsWriteOnlyTheirCaches) sends only what that list " +
  "names, so add each route there as the route table writes it, with a path for it in " +
  "shotReadPaths; each view kind, with a view of it in shotLiveViews; or each sign-in path, with " +
  "what it runs in shotAuthReads. A path of no route is a read the server does not serve";
