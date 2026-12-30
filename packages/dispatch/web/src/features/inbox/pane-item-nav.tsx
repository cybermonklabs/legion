import {
  createContext,
  type ReactNode,
  type RefObject,
  useContext,
  useLayoutEffect,
  useState,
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

const WIDE_HEAD_REM = 44;

function holdsOneLine(line: HTMLElement): boolean | undefined {
  if (line.clientWidth === 0) return undefined;
  const rem = Number.parseFloat(getComputedStyle(document.documentElement).fontSize) || 16;
  return line.clientWidth >= WIDE_HEAD_REM * rem;
}

export function PaneItemHead({
  copy,
  drawn,
  frame,
}: {
  copy: string | undefined;
  drawn: DrawnHead;
  frame: RefObject<HTMLDivElement | null>;
}): ReactNode {
  const [line, setLine] = useState<HTMLDivElement | null>(null);
  const [wide, setWide] = useState(false);
  useLayoutEffect(() => {
    if (line === null) return;
    const column = line.closest<HTMLElement>("[data-inbox-pane-content]");
    const measure = () => {
      column?.style.setProperty("--pane-head-line", `${line.getBoundingClientRect().height}px`);
      const fits = holdsOneLine(line);
      if (fits !== undefined) setWide(fits);
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(line);
    return () => observer.disconnect();
  }, [line]);
  return (
    <div className="contents" data-ask-card-actions="" data-ask-card-head="" data-ask-copy={copy}>
      <div
        // biome-ignore lint/plugin/literal-style: the pane's first head line keeps main's strip layer (z-10, as PhoneReadingView's reading strip), above the column's text and below the head's menus; its notes lie inside it at z-20
        className="sticky top-0 z-10 rounded-t-lg"
        data-pane-head-line=""
        ref={setLine}
      >
        <div
          className={`@container/askhead relative grid items-center gap-x-2 rounded-t-lg px-4 py-2 max-md:px-3 ${wide ? "grid-cols-[minmax(0,1fr)_auto_auto]" : "grid-cols-[minmax(0,1fr)_auto]"} ${dsCardHead}`}
          ref={frame}
        >
          {drawn.head.issue === undefined ? <span /> : <HeadIssuePlace drawn={drawn} />}
          {wide ? <HeadControlsPlace drawn={drawn} /> : null}
          <HeadKindPlace drawn={drawn} />
          <HeadRefusalPlace drawn={drawn} />
        </div>
      </div>
      {wide ? null : (
        <div
          className={`@container/askhead relative px-4 pb-2 max-md:px-3 ${dsCardHead}`}
          data-pane-head-second=""
        >
          <HeadControlsPlace drawn={drawn} />
        </div>
      )}
    </div>
  );
}
