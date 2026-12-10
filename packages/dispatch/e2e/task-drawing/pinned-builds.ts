/** The contexts and pages the rows of `task-comment-drawing.multiprocess.e2e.ts` draw in: the
 *  head's, probed for its drawing functions' inputs, pinned main's on its real answers, and pinned
 *  main's on the reference answers (`serveReference`, `./builds.ts`), each page held to the build
 *  that served it; and the wrong-build control, pinned main failing the head's marker absence. */

import type { DispatchProcess } from "../harness-processes";
import { type Browser, type BrowserContext, expect, type Page } from "../test";
import {
  buildContext,
  expectPageBuild,
  formAtom,
  type ReferenceTaken,
  type ReferenceTarget,
  serveReference,
} from "./builds";
import type { DrawingFixture } from "./fixtures";
import { isForm, probeContext, type SeededAsk } from "./rows";
import { formOf, markerAbsence, type WatchedAnswers, watchAnswers } from "./surfaces";
import { htmlOccurrences } from "./trees";

/** The three contexts a compact row draws in: the head's, probed for its drawing functions'
 *  inputs; pinned main's on its real answers; and pinned main's on the reference answers. */
export interface Builds {
  readonly head: BrowserContext;
  readonly pinned: BrowserContext;
  readonly reference: BrowserContext;
  readonly taken: ReferenceTaken[];
}

export async function openBuilds(
  browser: Browser,
  targets: readonly ReferenceTarget[],
  words: readonly string[]
): Promise<Builds> {
  const head = await buildContext(browser, "a");
  await probeContext(head, words);
  const pinned = await buildContext(browser, "b");
  const reference = await buildContext(browser, "b");
  const taken = await serveReference(reference, targets);
  return { head, pinned, reference, taken };
}

export async function closeBuilds(builds: Builds): Promise<void> {
  await Promise.all([builds.head.close(), builds.pinned.close(), builds.reference.close()]);
}

/** A page of `context`, at `path`, held to the build `build` serves. */
export async function pageAt(
  context: BrowserContext,
  build: DispatchProcess,
  path: string
): Promise<Page> {
  const page = await context.newPage();
  await page.goto(path);
  await expectPageBuild(page, build);
  return page;
}

/** A page of `context` at `path`, held to the build `build` serves, every JSON answer it reads
 *  watched from before it loads. */
export async function watchedPageAt(
  context: BrowserContext,
  build: DispatchProcess,
  path: string
): Promise<{ readonly page: Page; readonly answers: WatchedAnswers }> {
  const page = await context.newPage();
  const answers = watchAnswers(page, (read) => read.startsWith("/api/v1/"));
  await page.goto(path);
  await expectPageBuild(page, build);
  return { answers, page };
}

/** Asserts pinned main fails the head's marker-absence assertion on `text`, its drawing of the
 *  original form: the wrong-build control. */
export function expectPinnedShowsComment(
  text: string,
  fixture: DrawingFixture,
  what: string
): string[] {
  const failures = markerAbsence(text, formOf(fixture));
  expect(
    failures.length,
    `${what}: pinned main draws the comment of the original tree`
  ).toBeGreaterThan(0);
  return failures;
}

/** A reference target for each form ask's question tree. */
export function questionReferences(asks: readonly SeededAsk[]): ReferenceTarget[] {
  return asks
    .filter(({ fixture }) => isForm(fixture))
    .map(({ id }) => ({ atom: formAtom, field: "question_tree", id, url: /^\/api\/v1\// }));
}

/** The reference a graph excerpt's drawing on the head is held to: B's answer of each graph read,
 *  cloned, with the one comment the shared predicate takes taken out of each excerpt tree that
 *  holds one. A tree the body mode read holds no comment, and passes untouched. */
export const EXCERPT_REFERENCE: ReferenceTarget = {
  atom: formAtom,
  field: "text_tree",
  holds: (tree) => htmlOccurrences(tree).some((occurrence) => occurrence.qualifies),
  url: /^\/api\/v1\/references$/,
};
