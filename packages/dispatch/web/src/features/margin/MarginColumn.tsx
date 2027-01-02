import { lazy, type ReactNode, Suspense, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { useLocation } from "react-router-dom";

import { abortOnReaderAct } from "../../components/reader-acts";
import { PHONE_VIEWPORT_QUERY, useMediaQuery } from "../../hooks/useDialog";
import { DOCKED_DRAWER_HEIGHT, DOCKED_DRAWER_QUERY } from "../issue-page/margin-slot";
import { usePageReadsPending } from "../refs/reference-reads-together";
import type { MarginProps } from "./Margin";
import { MARGIN_COLUMN_CLASS, type MarginLayout, useMarginLayout } from "./useMarginLayout";

const Margin = lazy(() => import("./Margin").then((module) => ({ default: module.Margin })));

export function MarginColumn(props: MarginProps): ReactNode {
  const { key } = useLocation();
  const addressActs = useRef<AbortController | undefined>(undefined);
  // biome-ignore lint/correctness/useExhaustiveDependencies: the address (`key`) is the trigger: each address starts a watch of the reader's acts of its own, and the watch reads nothing of it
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

export function MarginColumnFallback(props: MarginProps): ReactNode {
  usePageReadsPending(true);
  const { columnShown, drawer, isCompactViewport, width } = useMarginLayout(props);
  const wide = useMediaQuery(DOCKED_DRAWER_QUERY);
  const phone = useMediaQuery(PHONE_VIEWPORT_QUERY);
  const dock = drawer?.open === true && wide && !phone ? (drawer.page?.dock ?? null) : null;
  if (dock !== null) {
    return createPortal(
      <div
        aria-hidden="true"
        className="shrink-0"
        style={{ height: DOCKED_DRAWER_HEIGHT, width: `${width}px` }}
      />,
      dock
    );
  }
  return columnShown && drawer === undefined && !isCompactViewport ? (
    <div
      aria-hidden="true"
      className={`hidden ${MARGIN_COLUMN_CLASS}`}
      style={{ width: `${width}px` }}
    />
  ) : null;
}
