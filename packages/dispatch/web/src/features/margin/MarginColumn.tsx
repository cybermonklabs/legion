import { lazy, type ReactNode, Suspense, useLayoutEffect, useRef, useState } from "react";
import { useLocation } from "react-router-dom";

import { abortOnReaderAct } from "../../components/reader-acts";
import { MarginCodeComing } from "../issue-page/margin-slot";
import { usePageReadsPending } from "../refs/reference-reads-together";
import type { MarginProps } from "./Margin";
import { MARGIN_COLUMN_CLASS, type MarginLayout, useMarginLayout } from "./useMarginLayout";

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

export function useMarginNeeded(layout: MarginLayout): boolean {
  const [needed, setNeeded] = useState(false);
  if (!needed && layout.draws) setNeeded(true);
  return needed;
}
