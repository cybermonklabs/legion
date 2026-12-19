import { type ReactNode, Suspense, useLayoutEffect, useRef } from "react";
import { useLocation } from "react-router-dom";

import { abortOnReaderAct } from "../../components/reader-acts";
import { heldLazy } from "../../lib/held-lazy";
import { usePageReadsPending } from "../refs/reference-reads-together";
import type { MarginProps } from "./Margin";
import { MarginCardReads } from "./MarginCardReads";
import { MARGIN_COLUMN_CLASS, useMarginLayout } from "./useMarginLayout";

/**
 * Where the shell places the margin, and where the margin's own code is fetched: after the first
 * paint, not before it, save on an issue page, which draws it as it lands.
 *
 * The margin is mounted on every route, and draws nothing on most of them - it returns null on a
 * desktop route that has no margin (`Margin.tsx`) - but it carries the comment composer, the
 * thread cards and the Markdown surfaces under them, a tenth of what the entry chunk used to
 * make every first page load parse. None of that is on the first frame of a route that has no
 * margin, so the shell loads it the way `features/doc/editor.ts` loads the editor: behind
 * `import()`, beside the component it loads rather than in the shell, since the margin's rule for
 * what it draws is the margin's own (`useMarginLayout.ts`, which this file reads without loading
 * the margin). An issue page and a project's document page draw it, and its cards read what they
 * show as they mount. The entry starts its load beside the landing read of an issue page
 * (`loadMargin`); a document page asks for it once it draws. The margin renders without
 * suspending where its module has arrived by the time the shell draws it (`heldLazy`), so where
 * the page's has too, the margin's reads go out beside the page's.
 *
 * It stays mounted once it arrives, as it always was: the tab, the open thread and the composer
 * the reader left behind on an issue are still there when they come back to it
 * (`useMarginSheet.ts`). On the frames before it arrives the reader sees the page, and beside it
 * what `MarginColumnFallback` draws by the margin's own rule, while the reads its cards make as
 * they mount go out already (`MarginCardReads`): a margin chunk that arrives after the page's own
 * reads have answered delays its cards and adds no wave of reads after them.
 *
 * `MarginColumnFallback` draws:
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
const Margin = heldLazy(() => import("./Margin").then((module) => ({ default: module.Margin })));

/** Fetches the margin's module, which `Margin` above renders: what the entry starts beside the
 *  landing read of an issue page (`app.tsx`, `preloadRouteChunk`). */
export const loadMargin = Margin.load;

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
  return (
    <Suspense
      fallback={
        <>
          <MarginColumnFallback {...props} />
          <MarginCardReads collapsed={props.collapsed} />
        </>
      }
    >
      <Margin {...props} addressActs={addressActs} />
    </Suspense>
  );
}

/** The desktop column's place while the margin's code loads: empty, and hidden from assistive
 *  technology, since there is nothing in it to read yet. Nothing where no column is drawn. */
export function MarginColumnFallback(props: MarginProps): ReactNode {
  // The document and the cards this chunk will mount share their opening reads.
  usePageReadsPending(true);
  const { columnShown, drawer, isCompactViewport, width } = useMarginLayout(props);
  return columnShown && drawer === undefined && !isCompactViewport ? (
    <div
      aria-hidden="true"
      className={`hidden ${MARGIN_COLUMN_CLASS}`}
      style={{ width: `${width}px` }}
    />
  ) : null;
}
