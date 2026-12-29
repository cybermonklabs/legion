import {
  createContext,
  type ReactNode,
  type RefObject,
  useContext,
  useLayoutEffect,
  useState,
} from "react";

import { dsCardHead } from "../../theme/classes";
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
  children,
  controls,
  copy,
  frame,
  issue,
  kind,
  refusal,
}: {
  children?: ReactNode;
  // biome-ignore lint/plugin/free-element-prop: the head's own parts, built by AskFrameHead and ThreadHead; this component only stands them in the pane's first line and its second
  controls: ReactNode;
  copy: string | undefined;
  frame?: RefObject<HTMLDivElement | null>;
  // biome-ignore lint/plugin/free-element-prop: the head's own issue place, built by its card
  issue: ReactNode;
  // biome-ignore lint/plugin/free-element-prop: the head's own kind mark, built by its card
  kind: ReactNode;
  // biome-ignore lint/plugin/free-element-prop: the head's refusal host, which the card's writes portal into
  refusal: ReactNode;
}): ReactNode {
  const [line, setLine] = useState<HTMLDivElement | null>(null);
  const [wide, setWide] = useState(false);
  useLayoutEffect(() => {
    const fits = line === null ? undefined : holdsOneLine(line);
    if (fits !== undefined) setWide(fits);
  });
  useLayoutEffect(() => {
    if (line === null || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(() => {
      const fits = holdsOneLine(line);
      if (fits !== undefined) setWide(fits);
    });
    observer.observe(line);
    return () => observer.disconnect();
  }, [line]);
  return (
    <div className="contents" data-ask-card-actions="" data-ask-card-head="" data-ask-copy={copy}>
      <div
        // biome-ignore lint/plugin/layer: the pane's first head line keeps main's strip layer (z-10, as PhoneReadingView's reading strip), above the column's text and below the head's menus and notes
        className="sticky top-0 z-10 rounded-t-lg"
        data-pane-head-line=""
        ref={setLine}
      >
        <div
          className={`@container/askhead relative grid items-center gap-x-2 rounded-t-lg px-4 py-2 max-md:px-3 ${wide ? "grid-cols-[minmax(0,1fr)_auto_auto]" : "grid-cols-[minmax(0,1fr)_auto]"} ${dsCardHead}`}
          ref={frame}
        >
          {issue ?? <span />}
          {wide ? controls : null}
          {kind}
          {children}
          {wide ? refusal : null}
        </div>
      </div>
      {wide ? null : (
        <div
          className={`@container/askhead relative px-4 pb-2 max-md:px-3 ${dsCardHead}`}
          data-pane-head-second=""
        >
          {controls}
          {refusal}
        </div>
      )}
    </div>
  );
}
