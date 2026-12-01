import { warmMarkdownRenderer } from "../refs/markdown-engine";

/** Whether the page has started the Markdown engine's load for the new page
 *  (`requestMarkdownEngine`), which the outline's first drawing then waits for (`IssueTree`'s
 *  `placed`). Once started it stays started: the engine is loaded once per page. */
let requested = false;

/**
 * Starts the Markdown engine's load (`markdown-engine.ts`) as `IssuePage` decides to draw the new
 * page, beside its typeface, before its chunk loads, and records that it did
 * (`pageRequestedEngine`). The outline draws its first rows only once that load has answered or
 * failed, or a second after the reads that place them have answered (`IssueTree`'s `placed`): a
 * row drawn before the engine has loaded draws neither its words nor its held chips' names, which
 * land after a painted frame and move the row. The shell's own warm-up starts the load only after
 * its first commit (`DeploymentResilience.tsx`); the engine is loaded once, so a load already
 * started is not started again. It runs in the render, as the typeface's request does. Today's
 * page requests nothing.
 */
export function requestMarkdownEngine(newPage: boolean): void {
  if (!newPage) return;
  requested = true;
  warmMarkdownRenderer().catch(() => {
    // A load that fails is reported where it fails (`markdown-engine.ts`), and the outline then
    // draws its rows in their literal text.
  });
}

/** Whether the page started the engine's load for the new page (`requestMarkdownEngine`). */
export function pageRequestedEngine(): boolean {
  return requested;
}

/** Forgets the request (`requestMarkdownEngine`), for a case that draws a tree with no `IssuePage`
 *  above it after one that drew it under the page's request in the same file. */
export function forgetEngineRequest(): void {
  requested = false;
}
