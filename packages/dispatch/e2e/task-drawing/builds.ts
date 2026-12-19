/** The contexts the rows of `task-comment-drawing.multiprocess.e2e.ts` draw in, and the
 *  reference a compact row holds the head's drawing to.
 *
 *  Every context is pinned whole to Dispatch A (`dispatch-e2e-process`), so each page and its
 *  reads go to one process of this tree, whatever Dispatch B runs, and each page's build is read
 *  back from the entry chunk it loaded and from the round-robin proxy's log of who served its
 *  assets (`e2e/round-robin-proxy.ts`).
 *
 *  The reference is the head drawing a separate copy of the same answer with only the qualifying
 *  comment atom removed. A route of the reference's context alone reads the real answer, clones
 *  it, takes exactly one identified atom out of the clone's tree (`withoutCommentAt`), and takes
 *  that atom's ordinal out of the cut's eligible ordinals beside it, so the copy hides nothing.
 *  The original answer, the stored text and the server's tree are never changed, and no head row
 *  reads a transformed answer. A head that hides the form's comment draws the original exactly
 *  as it draws the copy without it. */

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { baseUrl, devSignInError, devSignInPath } from "../api";
import {
  type DispatchProcess,
  entryChunkOf,
  processPinCookie,
  webDistOf,
} from "../harness-processes";
import type { ProxiedRequest } from "../round-robin-proxy";
import { type Browser, type BrowserContext, expect, type Page } from "../test";
import { signIn } from "../users";
import { formInputOf, htmlOccurrences, type TreePath, withoutCommentAt } from "./trees";

/** A context signed in as `login` whose every request, page and socket goes to `build` at
 *  `origin`, the suite's round-robin proxy unless a caller names another. */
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
    // Another origin's database must issue its own session, not reuse the suite's cached cookie.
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

/** What a reference route took out of one answer: its path, the field, the atom's path, and the
 *  cut's eligible ordinals beside the field before and after, where the answer carries them. */
export interface ReferenceTaken {
  readonly path: string;
  readonly field: string;
  readonly atom: TreePath;
  readonly eligible?: { readonly before: readonly number[]; readonly after: readonly number[] };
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

/** Serves `context` (the reference's) each answer `targets` names with exactly one atom taken out
 *  of a clone of its tree, and that atom's ordinal out of the cut's eligible ordinals beside it
 *  (`<field>_task_comments`, as `snippet_tree_task_comments` is `snippet_tree`'s), with each
 *  later ordinal one lower, since the copy holds one comment fewer. Answers the log of what was
 *  taken. Every other answer passes untouched. */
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
          const ordinal = htmlOccurrences(tree as DocumentJSON).find(
            (occurrence) =>
              occurrence.path.length === atom.length &&
              occurrence.path.every((step, index) => step === atom[index])
          )?.ordinal;
          object[target.field] = withoutCommentAt(tree as DocumentJSON, atom);
          const ordinalsField = `${target.field}_task_comments`;
          const before = object[ordinalsField];
          if (Array.isArray(before) && typeof ordinal === "number") {
            const after = (before as number[])
              .filter((each) => each !== ordinal)
              .map((each) => (each > ordinal ? each - 1 : each));
            object[ordinalsField] = after;
            taken.push({ atom, eligible: { after, before }, field: target.field, path });
          } else {
            taken.push({ atom, field: target.field, path });
          }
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
