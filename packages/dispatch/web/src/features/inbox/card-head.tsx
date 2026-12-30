import { type ReactNode, useContext, useRef, useState } from "react";

import { dsCardHead } from "../../theme/classes";
import { PHONE_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import { useHeadNote } from "./head-note";
import {
  type DrawnHead,
  HeadControlsPlace,
  HeadIssuePlace,
  HeadKindPlace,
  type HeadPlaces,
  HeadRefusalPlace,
  type MovedPart,
} from "./head-parts";
import { useCompactKind } from "./kind-fit";
import { PaneItemHead, usePaneItemHead } from "./pane-item-nav";
import { ReadingViewSlotsContext } from "./reading-view-slots";

export function CardHead({
  copy,
  head,
}: {
  copy: string | undefined;
  head: HeadPlaces;
}): ReactNode {
  const inReadingView = useContext(ReadingViewSlotsContext) !== null;
  const inPaneHead = usePaneItemHead();
  const band = useRef<HTMLDivElement>(null);
  const [controls, setControls] = useState<HTMLSpanElement | null>(null);
  const [refusalHost, setRefusalHost] = useState<HTMLSpanElement | null>(null);
  const moved = useRef<MovedPart | null>(null);
  useHeadNote(band, refusalHost);
  const phone = useMediaQuery(PHONE_VIEWPORT_QUERY);
  const stacked = phone && head.issue !== undefined;
  const drawn: DrawnHead = {
    compactKind: useCompactKind(band, phone ? controls : null, head),
    controlsRef: setControls,
    head,
    moved,
    onRefusalHost: setRefusalHost,
    phone,
    refusalHost,
    stacked,
  };
  if (inPaneHead) return <PaneItemHead copy={copy} drawn={drawn} frame={band} />;
  const wrap = head.flow === "wrap";
  const lines = stacked ? `gap-y-1 ${wrap ? "pointer-coarse:pt-1 pointer-coarse:pb-0" : ""}` : "";
  const reading = inReadingView ? "min-h-9 max-md:py-0" : "";
  return (
    <div className="relative @container/cardhead">
      <div
        className={`relative grid grid-cols-[minmax(0,1fr)_auto] ${wrap || inReadingView ? "items-start" : "items-center"} gap-x-2 rounded-t-lg px-4 py-2 max-md:px-3 ${lines} ${reading} ${dsCardHead}`}
        data-ask-card-actions=""
        data-ask-card-head=""
        data-ask-copy={copy}
        ref={band}
      >
        {stacked ? <HeadIssuePlace drawn={drawn} /> : null}
        <HeadControlsPlace below={stacked} drawn={drawn} />
        <HeadKindPlace drawn={drawn} />
        <HeadRefusalPlace drawn={drawn} />
      </div>
    </div>
  );
}
