/** The two contexts a compact row of `task-comment-drawing.multiprocess.e2e.ts` draws in, and the
 *  reference it holds the head's drawing to.
 *
 *  Every context is pinned whole to Dispatch A (`dispatch-e2e-process`), so each page and its
 *  reads go to one process.
 *
 *  The reference is the head drawing a separate copy of the same answer with only the qualifying
 *  comment atom removed. A route of the reference's context alone reads the real answer, clones
 *  it, takes exactly one identified atom out of the clone's tree (`withoutCommentAt`), and takes
 *  that atom's ordinal out of the cut's eligible ordinals beside it, so the copy hides nothing.
 *  The original answer, the stored text and the server's tree are never changed, and no head row
 *  reads a transformed answer. A head that hides the form's comment draws the original exactly
 *  as it draws the copy without it. */

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { baseUrl } from "../api";
import { processPinCookie } from "../harness-processes";
import type { Browser, BrowserContext, Page } from "../test";
import { signIn } from "../users";
import { probeContext } from "./rows";
import { formInputOf, htmlOccurrences, type TreePath, withoutCommentAt } from "./trees";

/** A context signed in as `login`, whose every request, page and socket goes to Dispatch A. */
export async function headContext(browser: Browser, login = "alice"): Promise<BrowserContext> {
  const context = await browser.newContext();
  await context.addCookies([{ name: processPinCookie, url: baseUrl, value: "a" }]);
  await signIn(context, login);
  return context;
}

/** The two contexts a compact row draws in: the head's on the real answers, probed for its
 *  drawing functions' inputs, and the head's on the reference answers, with what the reference's
 *  routes took out. */
export interface Builds {
  readonly head: BrowserContext;
  readonly reference: BrowserContext;
  readonly taken: ReferenceTaken[];
}

export async function openBuilds(
  browser: Browser,
  targets: readonly ReferenceTarget[],
  words: readonly string[]
): Promise<Builds> {
  const head = await headContext(browser);
  await probeContext(head, words);
  const reference = await headContext(browser);
  const taken = await serveReference(reference, targets);
  return { head, reference, taken };
}

export async function closeBuilds(builds: Builds): Promise<void> {
  // A picker can still have a routed search response in flight when its assertion finishes.
  // Let each route finish reading its response before closing the context that owns it.
  await builds.reference.unrouteAll({ behavior: "wait" });
  await Promise.all([builds.head.close(), builds.reference.close()]);
}

/** A page of `context` at `path`. */
export async function pageAt(context: BrowserContext, path: string): Promise<Page> {
  const page = await context.newPage();
  await page.goto(path);
  return page;
}

/** What a reference route took out of one answer: its path, the object's `id` where it carries
 *  one, the field, the atom's path, and the cut's eligible ordinals beside the field before and
 *  after, where the answer carries them. */
export interface ReferenceTaken {
  readonly path: string;
  readonly id?: string;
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
          const id = typeof object.id === "string" ? object.id : undefined;
          object[target.field] = withoutCommentAt(tree as DocumentJSON, atom);
          const ordinalsField = `${target.field}_task_comments`;
          const before = object[ordinalsField];
          if (Array.isArray(before) && typeof ordinal === "number") {
            const after = (before as number[])
              .filter((each) => each !== ordinal)
              .map((each) => (each > ordinal ? each - 1 : each));
            object[ordinalsField] = after;
            taken.push({ atom, eligible: { after, before }, field: target.field, id, path });
          } else {
            taken.push({ atom, field: target.field, id, path });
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
