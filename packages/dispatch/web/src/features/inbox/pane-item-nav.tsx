import {
  createContext,
  type ReactNode,
  type RefObject,
  useContext,
  useLayoutEffect,
  useRef,
} from "react";

import { dsCardHead } from "../../theme/classes";
import {
  type DrawnHead,
  HeadControlsPlace,
  HeadIssuePlace,
  HeadKindPlace,
  HeadRefusalPlace,
} from "./head-parts";
import { ReadingViewSlotsContext } from "./reading-view-slots";

const InPaneCardColumn = createContext(false);

export function PaneItemHeadHost({ children }: { children: ReactNode }): ReactNode {
  return <InPaneCardColumn value={true}>{children}</InPaneCardColumn>;
}

export function usePaneItemHead(): boolean {
  const inColumn = useContext(InPaneCardColumn);
  const inReadingView = useContext(ReadingViewSlotsContext) !== null;
  return inColumn && !inReadingView;
}

// biome-ignore lint/plugin/literal-style: the pane's first head line keeps main's strip layer (z-10, as PhoneReadingView's reading strip), above the column's text and below the head's menus; its notes lie inside it at z-20
const STUCK_LINE = "sticky top-0 z-10 rounded-t-lg";

export function PaneItemHead({
  copy,
  drawn,
  frame,
}: {
  copy: string | undefined;
  drawn: DrawnHead;
  frame: RefObject<HTMLDivElement | null>;
}): ReactNode {
  const line = useRef<HTMLDivElement>(null);
  const oneLine = !drawn.phone;
  useLayoutEffect(() => {
    const element = line.current;
    if (element === null) return;
    const column = element.closest<HTMLElement>("[data-inbox-pane-content]");
    const measure = () =>
      column?.style.setProperty("--pane-head-line", `${element.getBoundingClientRect().height}px`);
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return () => observer.disconnect();
  }, []);
  return (
    <div
      className={
        oneLine
          ? `${STUCK_LINE} @container/askhead grid grid-cols-[minmax(0,1fr)_auto] gap-x-2 ${dsCardHead}`
          : "contents"
      }
      data-ask-card-actions=""
      data-ask-card-head=""
      data-ask-copy={copy}
    >
      <div
        className={oneLine ? "col-span-full row-start-1 grid grid-cols-subgrid" : STUCK_LINE}
        data-pane-head-line=""
        ref={line}
      >
        <div
          className={`relative grid items-center gap-x-2 px-4 py-2 max-md:px-3 ${oneLine ? "col-span-full grid-cols-subgrid" : `@container/askhead grid-cols-[minmax(0,1fr)_auto] rounded-t-lg ${dsCardHead}`}`}
          ref={frame}
        >
          {drawn.stacked ? <HeadIssuePlace drawn={drawn} /> : <span />}
          <HeadKindPlace drawn={drawn} inPane />
          <HeadRefusalPlace drawn={drawn} />
        </div>
      </div>
      <div
        className={
          oneLine
            ? "relative col-start-1 row-start-1 min-w-0 self-center py-2 pl-4"
            : `@container/askhead relative px-4 pb-2 max-md:px-3 ${dsCardHead}`
        }
        data-pane-head-second={oneLine ? undefined : ""}
      >
        <HeadControlsPlace below={!oneLine} drawn={drawn} />
      </div>
    </div>
  );
}
