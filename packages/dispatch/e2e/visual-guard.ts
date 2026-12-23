/** The visual review's guard on its shared corpus. Every row of `e2e/visual.e2e.ts` draws pages
 *  of one corpus that the host seeded once (`e2e/visual-seed.ts`), so a row whose page writes to
 *  it changes what every later row draws, and a baseline then holds another row's write. The
 *  guard on a shared corpus (`guardCorpus`, `e2e/corpus-guard.ts`) stops each write a page sends
 *  over HTTP, a document socket or the live socket, and records it. On top of it, this layer holds
 *  a row's reads to the shot list: the live socket passes subscribes only of the view kinds the
 *  list names, and drops the others and records their kinds.
 *
 *  The row fails if the guard records a stopped write or an unlisted read or view kind
 *  (`e2e/visual.e2e.ts`).
 *
 *  A write the server makes while it answers is beyond what a page can stop. The row checks its
 *  API reads, sign-in reads and live view kinds against the lists in `unlistedShotReads` and
 *  `unlistedShotViews`. The Go test `TestTheVisualShotReadsWriteOnlyTheirCaches` exercises those
 *  lists and checks what the server writes while it answers.
 *
 *  It replaces the reverse-order second run the visual job made: that run caught a write only when
 *  some later row's shot happened to draw it, and could not say a row passes alone; this names the
 *  row that wrote, whatever any other row draws.
 *
 *  It reads the shot list and the OpenAPI documents when it is imported, and imports nothing that
 *  reaches `./psql`, as `e2e/visual.e2e.ts` requires of what it imports. */

import { readFileSync } from "node:fs";

import type { Page } from "@playwright/test";

import { type CorpusWrites, guardCorpus, plainObject, stringList } from "./corpus-guard";
import type { SeededReadMarks } from "./review-routes";

/** The list the Go test TestTheVisualShotReadsWriteOnlyTheirCaches (packages/envoy/internal/
 *  dispatch/api/visual_shot_reads_test.go) sends: the routes of the API reads the shot pages may
 *  make, as the route table writes them; the kinds of the live views they may subscribe; and the
 *  sign-in routes they may read (the routes package's `/auth/` routes, which no API route table
 *  holds). That test holds every write the server makes while it answers them to the tables it may
 *  write. A page cannot stop such a write, so a read or a view the list does not name is one
 *  nothing checked. */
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

/** The sign-in routes' prefix: the routes package mounts them beside the API (`/auth/whoami`,
 *  `/auth/logout`), and the OpenAPI documents name none of them. */
const AUTH_PREFIX = "/auth/";

/** The route table's GET routes, as the OpenAPI documents of `/api/v1` and `/api/v2` name them,
 *  each assembled from the entries the Go emitter commits (packages/contracts/README.md). Two Go
 *  tests hold each version's document to the table:
 *  TestOpenAPIDocumentHasOneOperationPerMountedRoute and
 *  TestTheCommittedOpenAPIDocumentIsWhatTheEmitterWrites (packages/envoy/internal/dispatch/api/
 *  openapi_test.go), so a route the server mounts is a route here. No route of one version matches
 *  a path of the other, so one table of both keeps `routeOf`'s precedence. */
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

/** The GET route the server serves `path` by, or undefined for none: of the routes whose
 *  segments match the path's, a literal matching its own segment and a `{name}` wildcard any one,
 *  the most specific, read segment by segment with a literal over a wildcard - the precedence Go's
 *  ServeMux gives the route table, where `/api/v1/asks/open` serves that path and
 *  `/api/v1/asks/{id}` every other. */
export function routeOf(path: string): string | undefined {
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

/** Each path of `reads` the list does not name the route of, sorted, as `<path> (<route>)`, or
 *  `<path> (no route)` for a path no GET route of the table serves: that one is no read the Go test
 *  could send either. A sign-in path is listed when the list's sign-in reads name it, and is
 *  `<path> (sign-in read)` when they do not. */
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

/** Whether the list names the live view kind `kind`. */
export function isShotView(kind: string): boolean {
  return listedViews.includes(kind);
}

/** The live view kinds of `views` the list does not name, sorted. */
export function unlistedShotViews(views: ReadonlySet<string>): string[] {
  return [...views].filter((kind) => !isShotView(kind)).sort();
}

/** Installs the guard on `page`, before its first navigation: the corpus guard
 *  (`e2e/corpus-guard.ts`), with the live view kinds the list names the only ones a page may
 *  subscribe. `seeded` is the read marks the seed wrote, which a page may write again exactly as
 *  they stand. */
export function guardSharedCorpus(page: Page, seeded: SeededReadMarks): Promise<CorpusWrites> {
  return guardCorpus(page, seeded, isShotView);
}

/** What a row says when its page wrote, beside the list of writes the guard stopped. */
export const CORPUS_WRITE_MESSAGE =
  "the writes this row's page made to the corpus every visual row shares, which the guard " +
  "stopped: a page of the shot set must draw without writing, and a read mark it writes as it " +
  "draws belongs in the seed (markWhatTheShotPagesRead, e2e/review-seed.ts), which the guard " +
  "lets the page write again exactly as the seed wrote it (isSeededReadMark, e2e/corpus-guard.ts)";

/** What a row says when its page read a route, or subscribed a live view, the list does not
 *  name, beside those reads or views. */
export const UNLISTED_READ_MESSAGE =
  "the reads and live views of this row's page that packages/envoy/internal/dispatch/api/" +
  "testdata/visual-shot-reads.json does not name: the Go test that holds the server's writes " +
  "while it answers them (TestTheVisualShotReadsWriteOnlyTheirCaches) sends only what that list " +
  "names, so add each route there as the route table writes it, with a path for it in " +
  "shotReadPaths; each view kind, with a view of it in shotLiveViews; or each sign-in path, with " +
  "what it runs in shotAuthReads. A path of no route is a read the server does not serve";
