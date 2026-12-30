import {
  type ReactNode,
  type RefObject,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { dsCardHead } from "../../theme/classes";
import { useHeadNote } from "./head-note";
import {
  type DrawnHead,
  HeadControlsPlace,
  HeadIssuePlace,
  HeadKindPlace,
  type HeadPlaces,
  HeadRefusalPlace,
} from "./head-parts";
import { keepHeadHeight, STUCK_HEAD } from "./pane-head";
import { PaneItemHead, usePaneItemHead } from "./pane-item-nav";
import { ReadingViewSlotsContext } from "./reading-view-slots";

export function CardHead({
  controlsRef,
  copy,
  frame,
  head,
}: {
  controlsRef?: (element: HTMLSpanElement | null) => void;
  copy: string | undefined;
  frame?: RefObject<HTMLDivElement | null>;
  head: HeadPlaces;
}): ReactNode {
  const inReadingView = useContext(ReadingViewSlotsContext) !== null;
  const inPaneHead = usePaneItemHead();
  const ownFrame = useRef<HTMLDivElement>(null);
  const band = frame ?? ownFrame;
  const [refusalHost, setRefusalHost] = useState<HTMLSpanElement | null>(null);
  useHeadNote(band, refusalHost);
  const row = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    if (inReadingView && row.current !== null) return keepHeadHeight(row.current);
  }, [inReadingView]);
  const drawn: DrawnHead = { controlsRef, head, onRefusalHost: setRefusalHost, refusalHost };
  if (inPaneHead) return <PaneItemHead copy={copy} drawn={drawn} frame={band} />;
  const wrap = head.flow === "wrap";
  const columns =
    head.issue === undefined
      ? "grid-cols-[minmax(0,1fr)_auto]"
      : `grid-cols-[minmax(0,1fr)_auto_auto] @max-[44rem]/askhead:grid-cols-[minmax(0,1fr)_auto] @max-[44rem]/askhead:gap-y-1 ${wrap ? "@max-[44rem]/askhead:pointer-coarse:pt-1 @max-[44rem]/askhead:pointer-coarse:pb-0" : ""}`;
  const reading = !inReadingView ? "" : wrap ? "min-h-9 max-md:py-0" : "max-md:py-0";
  return (
    <div
      className={`@container/askhead ${inReadingView ? STUCK_HEAD : "relative"}`}
      data-pane-head={inReadingView ? "" : undefined}
      ref={row}
    >
      <div
        className={`relative grid ${wrap ? "items-start" : "items-center"} gap-x-2 ${inReadingView ? "" : "rounded-t-lg"} px-4 py-2 max-md:px-3 ${columns} ${reading} ${dsCardHead}`}
        data-ask-card-actions=""
        data-ask-card-head=""
        data-ask-copy={copy}
        ref={band}
      >
        <HeadIssuePlace drawn={drawn} />
        <HeadControlsPlace drawn={drawn} />
        <HeadKindPlace drawn={drawn} />
        <HeadRefusalPlace drawn={drawn} />
      </div>
    </div>
  );
}
