/** The pinned build the task-comment drawing rows hold the head to, and how a row reaches it.
 *
 *  Dispatch B is the build `packages/envoy/scripts/build-dispatch-build.sh --commit
 *  f6e969538d9747d457ad3cf40e39593b7e7e07c6` wrote: its server (`DISPATCH_E2E_BINARY_B`), its web
 *  dist beside it (`web/`, `webDistOf("b")`) and its `COMMIT`. Dispatch A is this tree. The keyed
 *  rows give each server its own database (`./fleets.ts`); the other rows keep the suite's shared
 *  database. Both use a proxy with a context pinned whole to one process (`dispatch-e2e-process`),
 *  so B's page runs against B's server. Every page's build is read back from the entry chunk it
 *  loaded and from that proxy's log of who served its assets (`e2e/round-robin-proxy.ts`).
 *
 *  The reference a compact row compares the head with is pinned main drawing a separate copy of
 *  the same task tree with only the qualifying comment atom removed. It is made here, for B's
 *  context alone, by a route that reads B's real answer, clones it, and takes exactly one
 *  identified atom out of the clone's tree (`withoutCommentAt`). The original answer, the stored
 *  text and the server's tree are never changed, and no head row reads a transformed answer. */

import { existsSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { baseUrl, devSignInError, devSignInPath } from "../api";
import {
  binaryB,
  type DispatchProcess,
  entryChunkOf,
  processPinCookie,
  webDistOf,
} from "../harness-processes";
import type { ProxiedRequest } from "../round-robin-proxy";
import { type Browser, type BrowserContext, expect, type Page } from "../test";
import { signIn } from "../users";
import { servingBuild } from "../witness/surfaces";
import { formInputOf, htmlOccurrences, type TreePath, withoutCommentAt } from "./trees";

/** The pinned baseline, which later merges of main never move. */
const PINNED_COMMIT = "f6e969538d9747d457ad3cf40e39593b7e7e07c6";

/** The commit B's build directory names (`COMMIT`), or undefined where B is this tree or names
 *  none. */
const commitOfB: string | undefined = (() => {
  if (binaryB === undefined) return undefined;
  const file = join(dirname(binaryB), "COMMIT");
  return existsSync(file) ? readFileSync(file, "utf8").trim() : undefined;
})();

/** Why this run cannot hold the head to the pinned build, or undefined where it can. */
export const notPinned: string | undefined =
  commitOfB === PINNED_COMMIT
    ? undefined
    : `Dispatch B is ${commitOfB ?? "this tree"}, not the pinned ${PINNED_COMMIT}: build it with ` +
      `packages/envoy/scripts/build-dispatch-build.sh --commit ${PINNED_COMMIT} --out <dir> and ` +
      "run with DISPATCH_E2E_BINARY_B=<dir>/envoy-dispatch DISPATCH_E2E_WEB_DIST_B=<dir>/web";

/** A context signed in as `login` whose every request, page and socket goes to `build` at
 *  `origin`, the suite's round-robin proxy unless a keyed row names its fleets' round-robin proxy. */
export async function buildContext(
  browser: Browser,
  build: DispatchProcess,
  origin = baseUrl,
  login = "alice"
): Promise<BrowserContext> {
  const context =
    origin === baseUrl ? await browser.newContext() : await browser.newContext({ baseURL: origin });
  await context.addCookies([{ name: processPinCookie, url: origin, value: build }]);
  if (origin === baseUrl) {
    await signIn(context, login);
  } else {
    // Each isolated database must issue its own session, not reuse the suite's cached cookie.
    const response = await context.request.get(devSignInPath(login), { maxRedirects: 0 });
    if (response.status() !== 302) {
      const error = devSignInError(login, response.status(), await response.text());
      await context.close();
      throw error;
    }
  }
  return context;
}

/** Every request the proxy relayed since the row's reset, with the process that answered it. */
async function proxiedRequests(origin: string): Promise<ProxiedRequest[]> {
  return (await (await fetch(new URL("/_proxy/requests", origin))).json()) as ProxiedRequest[];
}

/** Asserts `page` runs `build`'s own page: the entry chunk it loaded is the one that build's
 *  `index.html` names, and every relay of that entry chunk the proxy logged in the row went to
 *  `build`'s process. */
export async function expectPageBuild(page: Page, build: DispatchProcess): Promise<void> {
  const loaded = await page
    .locator('head > script[type="module"][src^="/assets/"]')
    .getAttribute("src");
  expect(loaded, `the page is ${build}'s build`).toBe(entryChunkOf(webDistOf(build)));
  const served = (await proxiedRequests(new URL(page.url()).origin)).filter(
    (request) => request.path === loaded
  );
  expect(served.length, `the proxy relayed ${loaded}`).toBeGreaterThan(0);
  expect(served.filter((request) => request.upstream !== build)).toEqual([]);
}

/** What `expectPinnedB` read of the run's two builds. */
export interface PinnedB {
  readonly commit: string | undefined;
  readonly healthz: string | null;
  readonly entryA: string;
  readonly entryB: string;
}

/** Asserts the run's B is the pinned build: its `COMMIT` and the commit its `/healthz` names.
 *  Answers what it read, with the entry chunk each build's page loads. */
export async function expectPinnedB(): Promise<PinnedB> {
  const healthz = (await servingBuild("b")).commit;
  const entryA = entryChunkOf(webDistOf("a"));
  const entryB = entryChunkOf(webDistOf("b"));
  expect(commitOfB, "B's COMMIT").toBe(PINNED_COMMIT);
  expect(healthz, "B's /healthz commit").toBe(PINNED_COMMIT);
  expect(entryB, "B's page is not A's").not.toBe(entryA);
  return { commit: commitOfB, entryA, entryB, healthz };
}

/** What a reference route took out of one answer: its path, the field and the atom's path. */
export interface ReferenceTaken {
  readonly path: string;
  readonly field: string;
  readonly atom: TreePath;
}

/** Which tree of which answer a reference route takes one atom out of: every `field` member of
 *  an object whose `id` is `id` (or of any object, with no `id`) that `holds` takes (every one,
 *  with no `holds`), in answers whose path `url` matches; `atom` names the one atom of that tree
 *  to take out. */
export interface ReferenceTarget {
  readonly url: RegExp;
  readonly field: string;
  readonly id?: string;
  readonly holds?: (tree: DocumentJSON) => boolean;
  readonly atom: (tree: DocumentJSON) => TreePath;
}

/** The atom a whole text's tree names: its one comment the predicate takes. */
export function formAtom(tree: DocumentJSON): TreePath {
  return formInputOf(tree, "the reference's tree").comment.path;
}

/** The atom a cut names: its `<!-- -->` node at the one eligible ordinal. */
export function ordinalAtom(ordinal: number): (tree: DocumentJSON) => TreePath {
  return (tree) => {
    const found = htmlOccurrences(tree).find((occurrence) => occurrence.ordinal === ordinal);
    if (found === undefined)
      throw new Error(`the cut holds no exact comment at ordinal ${ordinal}`);
    return found.path;
  };
}

/** Serves `context` (B's) each answer `targets` names with exactly one atom taken out of a clone
 *  of its tree, and answers the log of what was taken. Every other answer passes untouched. */
export async function serveReference(
  context: BrowserContext,
  targets: readonly ReferenceTarget[]
): Promise<ReferenceTaken[]> {
  const taken: ReferenceTaken[] = [];
  await context.route(/\/api\/v1\//, async (route) => {
    const path = new URL(route.request().url()).pathname;
    const matching = targets.filter((target) => target.url.test(path));
    if (matching.length === 0 || route.request().method() !== "GET") {
      await route.fallback();
      return;
    }
    const response = await route.fetch();
    const type = response.headers()["content-type"] ?? "";
    if (response.status() !== 200 || !type.includes("application/json")) {
      // Only a whole JSON answer holds a tree to take an atom out of; any other is served as is.
      await route.fulfill({ response });
      return;
    }
    const clone = structuredClone(await response.json()) as unknown;
    for (const target of matching) {
      const walk = (value: unknown): void => {
        if (Array.isArray(value)) {
          value.forEach(walk);
          return;
        }
        if (value === null || typeof value !== "object") return;
        const object = value as Record<string, unknown>;
        const tree = object[target.field];
        if (
          (target.id === undefined || object.id === target.id) &&
          tree !== null &&
          typeof tree === "object" &&
          (target.holds === undefined || target.holds(tree as DocumentJSON))
        ) {
          const atom = target.atom(tree as DocumentJSON);
          object[target.field] = withoutCommentAt(tree as DocumentJSON, atom);
          taken.push({ atom, field: target.field, path });
        }
        for (const child of Object.values(object)) walk(child);
      };
      walk(clone);
    }
    const headers = { ...response.headers() };
    delete headers["content-encoding"];
    delete headers["content-length"];
    await route.fulfill({ body: JSON.stringify(clone), headers, status: response.status() });
  });
  return taken;
}
