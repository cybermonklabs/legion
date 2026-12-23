import { lazy, type ReactNode, Suspense, useLayoutEffect, useRef, useState } from "react";
import { useLocation } from "react-router-dom";

import { abortOnReaderAct } from "../../components/reader-acts";
import { MarginCodeComing } from "../issue-page/margin-slot";
import { usePageReadsPending } from "../refs/reference-reads-together";
import type { MarginProps } from "./Margin";
import { MARGIN_COLUMN_CLASS, type MarginLayout, useMarginLayout } from "./useMarginLayout";

/**
 * Where the shell places the margin, and where the margin's own code is fetched: after the first
 * paint, not before it, and only on the first route where the margin draws.
 *
 * The margin carries the comment composer, the thread cards and the Markdown surfaces under them,
 * a tenth of what the entry chunk used to make every first page load parse. None of that is on any
 * route's first frame, so the shell loads it the way `features/doc/editor.ts` loads the editor:
 * behind `import()`, beside the component it loads rather than in the shell, since the margin's
 * rule for what it draws is the margin's own (`useMarginLayout.ts`, which this file reads without
 * loading the margin). On a desktop route that has no margin - the Inbox, a project, Settings,
 * Agents - the margin draws nothing (`Margin.tsx`), so the shell mounts none and fetches none of
 * its code there. It mounts on the first route where the margin draws: one with a margin, the new
 * issue page's Details, or any route below the compact layout.
 *
 * It stays mounted from then on, as it always was once it arrived: the tab, the open thread and
 * the composer the reader left behind on an issue are still there when they come back to it
 * (`useMarginSheet.ts`). On the frames before it arrives the reader sees the page, and beside it
 * what `MarginColumnFallback` draws by the margin's own rule:
 *
 * - On a desktop route that has a margin, other than the new issue page, with the margin open,
 *   an empty column of the margin's own width in its place, so the page has its final width
 *   from the first paint rather than narrowing when the margin arrives, its tab list wrapping
 *   and its content moving down under the reader. The column fills in when the margin's code
 *   arrives.
 * - Everywhere else nothing, since there the margin takes no width from the page either: on a
 *   desktop route with no margin it draws nothing; collapsed, it is a fixed rail over
 *   the gutter the shell already keeps for it (`app.tsx`'s `marginRailShown`); on the new issue
 *   page it is Details, a drawer over the page; and below the compact layout it is a sheet fixed
 *   at the foot of the screen. The rail, Details and the sheet appear when the margin's code does.
 */
const Margin = lazy(() => import("./Margin").then((module) => ({ default: module.Margin })));

/**
 * The margin's place while its code is still coming: an empty column when needed, and a
 * `MarginCodeComing` signal for the sidebar.
 *
 * The room, because the page beside it is laid out in what is left of the window: a fallback
 * that takes none leaves the body a column wider for the frames before the code lands and
 * narrows it when it does, which moves every line of the body and every control in it - the
 * same move row 26 holds the approval's controls to. It is the margin's own
 * box with nothing in it: the same class the margin's column carries, so the breakpoint that
 * places the column places this too, and the same width, which the margin's own rule reads from
 * the reader's preference the shell holds and clamps (`useMarginLayout.ts`). It is empty and
 * hidden from assistive technology, since there is nothing in it to read yet.
 *
 * It keeps room only where the margin keeps a column, which is the answer `Margin` draws its own
 * from: a route with a margin, not collapsed to its rail - the shell pads that rail's gutter
 * itself - and not the new issue page's Details, which is a drawer over the page and takes no
 * room beside it.
 *
 * `MarginCodeComing` signals to today's issue page that the fallback is active. The page waits
 * before drawing the sidebar in its own column, so the sidebar does not move when the loaded
 * margin draws it at the head of the column (`margin-slot.tsx`'s `useMarginSidebarComing`).
 */
export function MarginColumnFallback(props: MarginProps): ReactNode {
  // The document and the cards this chunk will mount share their opening reads.
  usePageReadsPending(true);
  const { columnShown, drawer, isCompactViewport, width } = useMarginLayout(props);
  return (
    <>
      <MarginCodeComing />
      {columnShown && drawer === undefined && !isCompactViewport ? (
        <div
          aria-hidden="true"
          className={`hidden ${MARGIN_COLUMN_CLASS}`}
          style={{ width: `${width}px` }}
        />
      ) : null}
    </>
  );
}

export function MarginColumn(props: MarginProps): ReactNode {
  const { key } = useLocation();
  const addressActs = useRef<AbortController | undefined>(undefined);
  // Starts the margin's address watch before its lazy code loads; see the module doc of
  // `components/focus-place.ts`.
  useLayoutEffect(() => {
    const acts = abortOnReaderAct();
    addressActs.current = acts;
    return () => acts.abort();
  }, [key]);
  if (!useMarginNeeded(useMarginLayout(props))) return null;
  return (
    <Suspense fallback={<MarginColumnFallback {...props} />}>
      <Margin {...props} addressActs={addressActs} />
    </Suspense>
  );
}

/** Whether the shell mounts the margin: false until the first render where the margin draws
 *  (`draws` of `useMarginLayout`), and true from then on, for the life of the component, so the
 *  margin stays mounted when the reader leaves an issue and what its composer holds is there when
 *  they come back. */
export function useMarginNeeded(layout: MarginLayout): boolean {
  const [needed, setNeeded] = useState(false);
  if (!needed && layout.draws) setNeeded(true);
  return needed;
}
