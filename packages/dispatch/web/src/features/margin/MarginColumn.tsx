import { type ReactNode, Suspense } from "react";

import { heldLazy } from "../../lib/held-lazy";
import type { MarginProps } from "./Margin";

/**
 * Where the shell places the margin, and where the margin's own code is fetched: after the first
 * paint, not before it, save on the two pages that draw it as they land.
 *
 * The margin is mounted on every route, and draws nothing on most of them - it returns null on a
 * desktop route that has no margin (`Margin.tsx`) - but it carries the comment composer, the
 * thread cards and the Markdown surfaces under them, a tenth of what the entry chunk used to
 * make every first page load parse. Nothing of it is on the first frame of a route that has no
 * margin, so the shell loads it the way `features/doc/editor.ts` loads the editor: behind
 * `import()`, beside the component it loads rather than in the shell, since the margin's rule for
 * what it draws is the margin's own. An issue page and a project's document page draw it, and
 * its cards read what they show as they mount, so the entry starts its load beside the landing
 * read of either (`loadMargin`), and the margin renders without suspending where its module has
 * arrived by the time the shell draws it (`heldLazy`), so where the page's has too, the margin's
 * reads go out beside the page's.
 *
 * It stays mounted once it arrives, as it always was: the tab, the open thread and the composer
 * the reader left behind on an issue are still there when they come back to it
 * (`useMarginSheet.ts`). `fallback={null}` is what the reader sees on the frames before it
 * arrives, which is what the margin itself draws on the route they land on.
 */
const Margin = heldLazy(() => import("./Margin").then((module) => ({ default: module.Margin })));

/** Fetches the margin's module, which `Margin` above renders: what the entry starts beside the
 *  landing read of a page that draws the margin (`app.tsx`, `preloadRouteChunk`). */
export const loadMargin = Margin.load;

export function MarginColumn(props: MarginProps): ReactNode {
  return (
    <Suspense fallback={null}>
      <Margin {...props} />
    </Suspense>
  );
}
