import { lazy, type ReactNode, Suspense } from "react";
import { useLocation } from "react-router-dom";

import { MarginCodeComing, useMarginDrawer } from "../issue-page/margin-slot";
import { routeHasMargin } from "../refs/page-routes";
import type { MarginProps } from "./Margin";
import { clampMarginWidth, DEFAULT_MARGIN_WIDTH } from "./margin-width";

/**
 * Where the shell places the margin, and where the margin's own code is fetched: after the first
 * paint, not before it.
 *
 * The margin is mounted on every route, and draws nothing on most of them - it returns null on a
 * desktop route that has no margin (`Margin.tsx`) - but it carries the comment composer, the
 * thread cards and the Markdown surfaces under them, a tenth of what the entry chunk used to
 * make every first page load parse. Nothing of it is on any route's first frame, so the shell
 * loads it the way `features/doc/editor.ts` loads the editor: behind `import()`, beside the
 * component it loads rather than in the shell, since the margin's rule for what it draws is the
 * margin's own.
 *
 * It stays mounted once it arrives, as it always was: the tab, the open thread and the composer
 * the reader left behind on an issue are still there when they come back to it
 * (`useMarginSheet.ts`). Until it arrives the column's own room stands in its place
 * (`MarginRoom`).
 */
const Margin = lazy(() => import("./Margin").then((module) => ({ default: module.Margin })));

/**
 * The margin's place while its code is still coming: the room its column takes, empty, and the
 * word that the code is coming.
 *
 * The room, because the page beside it is laid out in what is left of the window: a fallback
 * that takes none leaves the body a column wider for the frames before the code lands and
 * narrows it when it does, which moves every line of the body and every control in it - the
 * same move row 26 holds the approval's controls to (INFRA-6758's architect, 2026-12-02,
 * dispatch://INFRA-6758/comment/5d31ddaa-3e2b-4c35-b498-7fd0805e06f7). It is the margin's own
 * box with nothing in it: the same classes, so the breakpoint that places the column places this
 * too, and the same width, read from the reader's preference the shell holds
 * (`margin-width.ts`, its own module for this reason).
 *
 * It keeps room only where the margin keeps a column, which is the answer `Margin` draws its own
 * from: a route with a margin, not collapsed to its rail - the shell pads that rail's gutter
 * itself - and not the new issue page's Details, which is a drawer over the page and takes no
 * room beside it.
 */
function MarginRoom({ collapsed = false, width }: MarginProps): ReactNode {
  const { pathname, search } = useLocation();
  const drawer = useMarginDrawer();
  const columnShown = drawer === undefined && routeHasMargin(pathname, search) && !collapsed;
  return (
    <>
      <MarginCodeComing />
      <div
        className={`contents ${columnShown ? "xl:relative xl:order-3 xl:block xl:shrink-0" : "xl:hidden"}`}
        data-margin-room=""
        style={{ width: `${clampMarginWidth(width ?? DEFAULT_MARGIN_WIDTH)}px` }}
      />
    </>
  );
}

export function MarginColumn(props: MarginProps): ReactNode {
  return (
    <Suspense fallback={<MarginRoom {...props} />}>
      <Margin {...props} />
    </Suspense>
  );
}
