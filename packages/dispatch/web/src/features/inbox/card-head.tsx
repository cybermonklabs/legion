import { type ReactNode, type RefObject, useContext, useRef, useState } from "react";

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
  const drawn: DrawnHead = { controlsRef, head, onRefusalHost: setRefusalHost, refusalHost };
  if (inPaneHead) return <PaneItemHead copy={copy} drawn={drawn} frame={band} />;
  const wrap = head.flow === "wrap";
  const lines =
    head.issue === undefined
      ? ""
      : `gap-y-1 ${wrap ? "pointer-coarse:pt-1 pointer-coarse:pb-0" : ""}`;
  const reading = inReadingView ? "min-h-9 max-md:py-0" : "";
  return (
    <div className="relative @container/askhead">
      <div
        className={`relative grid grid-cols-[minmax(0,1fr)_auto] ${wrap || inReadingView ? "items-start" : "items-center"} gap-x-2 rounded-t-lg px-4 py-2 max-md:px-3 ${lines} ${reading} ${dsCardHead}`}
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
