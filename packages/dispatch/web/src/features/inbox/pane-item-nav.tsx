import {
  createContext,
  type ReactNode,
  type RefObject,
  useContext,
  useLayoutEffect,
  useRef,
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

const ONE_LINE_FROM_REM = { titled: 96, untitled: 44 } as const;

function holdsOneLine(line: HTMLElement, fromRem: number): boolean | undefined {
  if (line.clientWidth === 0) return undefined;
  const rem = Number.parseFloat(getComputedStyle(document.documentElement).fontSize) || 16;
  return line.clientWidth >= fromRem * rem;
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
  const [wide, setWide] = useState(false);
  const fromRem = ONE_LINE_FROM_REM[drawn.head.issue === undefined ? "untitled" : "titled"];
  useLayoutEffect(() => {
    const element = line.current;
    if (element === null) return;
    const column = element.closest<HTMLElement>("[data-inbox-pane-content]");
    const measure = () => {
      column?.style.setProperty("--pane-head-line", `${element.getBoundingClientRect().height}px`);
      const fits = holdsOneLine(element, fromRem);
      if (fits !== undefined) setWide(fits);
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return () => observer.disconnect();
  }, [fromRem]);
  return (
    <div
      className={
        wide ? `${STUCK_LINE} grid grid-cols-[minmax(0,1fr)_auto_auto] gap-x-2` : "contents"
      }
      data-ask-card-actions=""
      data-ask-card-head=""
      data-ask-copy={copy}
    >
      <div
        className={wide ? "col-span-full row-start-1 grid grid-cols-subgrid" : STUCK_LINE}
        data-pane-head-line=""
        ref={line}
      >
        <div
          className={`relative grid items-center gap-x-2 rounded-t-lg px-4 py-2 max-md:px-3 ${wide ? "col-span-full grid-cols-subgrid" : "@container/askhead grid-cols-[minmax(0,1fr)_auto]"} ${dsCardHead}`}
          ref={frame}
        >
          {drawn.head.issue === undefined ? <span /> : <HeadIssuePlace drawn={drawn} />}
          <HeadKindPlace drawn={drawn} />
          <HeadRefusalPlace drawn={drawn} />
        </div>
      </div>
      <div
        className={
          wide
            ? "relative col-start-2 row-start-1 min-w-0 self-center py-2"
            : `ds-press-below @container/askhead relative px-4 pb-2 max-md:px-3 ${dsCardHead}`
        }
        data-pane-head-second={wide ? undefined : ""}
      >
        <HeadControlsPlace drawn={drawn} />
      </div>
    </div>
  );
}
