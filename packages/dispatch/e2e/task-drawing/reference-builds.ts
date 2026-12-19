/** The two contexts a compact row of `task-comment-drawing.multiprocess.e2e.ts` draws in: the
 *  head's on the real answers, probed for its drawing functions' inputs, and the head's on the
 *  reference answers (`serveReference`, `./builds.ts`), each page held to Dispatch A, which served
 *  it. */

import type { DispatchProcess } from "../harness-processes";
import type { Browser, BrowserContext, Page } from "../test";
import {
  buildContext,
  expectPageBuild,
  type ReferenceTaken,
  type ReferenceTarget,
  serveReference,
} from "./builds";
import { probeContext } from "./rows";

/** The two contexts a compact row draws in: the head's on the real answers, probed for its
 *  drawing functions' inputs, and the head's on the reference answers. */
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
  const head = await buildContext(browser, "a");
  await probeContext(head, words);
  const reference = await buildContext(browser, "a");
  const taken = await serveReference(reference, targets);
  return { head, reference, taken };
}

export async function closeBuilds(builds: Builds): Promise<void> {
  // A picker can still have a routed search response in flight when its assertion finishes.
  // Let each route finish reading its response before closing the context that owns it.
  await builds.reference.unrouteAll({ behavior: "wait" });
  await Promise.all([builds.head.close(), builds.reference.close()]);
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
