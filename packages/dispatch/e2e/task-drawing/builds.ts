import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { baseUrl } from "../api";
import { processPinCookie } from "../harness-processes";
import type { Browser, BrowserContext, Page } from "../test";
import { signIn } from "../users";
import { probeContext } from "./rows";
import { formInputOf, htmlOccurrences, type TreePath, withoutCommentAt } from "./trees";

export async function headContext(browser: Browser, login = "alice"): Promise<BrowserContext> {
  const context = await browser.newContext();
  await context.addCookies([{ name: processPinCookie, url: baseUrl, value: "a" }]);
  await signIn(context, login);
  return context;
}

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
  await builds.reference.unrouteAll({ behavior: "wait" });
  await Promise.all([builds.head.close(), builds.reference.close()]);
}

export async function pageAt(context: BrowserContext, path: string): Promise<Page> {
  const page = await context.newPage();
  await page.goto(path);
  return page;
}

export interface ReferenceTaken {
  readonly path: string;
  readonly id?: string;
  readonly field: string;
  readonly atom: TreePath;
  readonly eligible?: { readonly before: readonly number[]; readonly after: readonly number[] };
}

export interface ReferenceTarget {
  readonly url: RegExp;
  readonly field: string;
  readonly id?: string;
  readonly holds?: (tree: DocumentJSON) => boolean;
  readonly atom: (tree: DocumentJSON) => TreePath;
}

export function formAtom(tree: DocumentJSON): TreePath {
  return formInputOf(tree, "the reference's tree").comment.path;
}

export function ordinalAtom(ordinal: number): (tree: DocumentJSON) => TreePath {
  return (tree) => {
    const found = htmlOccurrences(tree).find((occurrence) => occurrence.ordinal === ordinal);
    if (found === undefined)
      throw new Error(`the cut holds no exact comment at ordinal ${ordinal}`);
    return found.path;
  };
}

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
