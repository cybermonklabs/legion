import { lazy, type ReactNode, Suspense, useRef, useState } from "react";
import { useLocation } from "react-router-dom";

import { usePageReadsPending } from "../refs/reference-reads-together";
import { AddressActsWatch } from "./AddressActsWatch";
import type { MarginProps } from "./Margin";
import { MARGIN_COLUMN_CLASS, type MarginLayout, useMarginLayout } from "./useMarginLayout";

const Margin = lazy(() => import("./Margin").then((module) => ({ default: module.Margin })));

export function MarginColumn(props: MarginProps): ReactNode {
  const { key } = useLocation();
  const addressActs = useRef<AbortController | undefined>(undefined);
  const watch = <AddressActsWatch actsRef={addressActs} key={key} />;
  if (!useMarginNeeded(useMarginLayout(props))) return watch;
  return (
    <>
      {watch}
      <Suspense fallback={<MarginColumnFallback {...props} />}>
        <Margin {...props} addressActs={addressActs} />
      </Suspense>
    </>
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
  return columnShown && drawer === undefined && !isCompactViewport ? (
    <div
      aria-hidden="true"
      className={`hidden ${MARGIN_COLUMN_CLASS}`}
      style={{ width: `${width}px` }}
    />
  ) : null;
}
