import { Component, type ReactNode, type RefObject } from "react";

import { PANE_CONTENT_SELECTOR } from "../../components/list-pane/ReadingView";
import { type HeldLine, holdTheLine, lineInTheMiddle } from "../doc/held-line";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";
import { recordSectionPlacement } from "./pane-placement";

const THREAD_SELECTOR = "[data-ask-thread]";

function keepWhileItGrows(
  column: HTMLElement,
  thread: HTMLElement | null,
  line: HeldLine
): () => void {
  let held = line;
  let left = column.scrollTop;
  const hold = () => {
    const kept = held.find(({ element }) => element.isConnected && column.contains(element));
    const before = column.scrollTop;
    if (kept !== undefined) held = holdTheLine(column, held, kept);
    left = column.scrollTop;
    recordSectionPlacement(column, before);
  };
  hold();
  if (thread === null) return () => {};
  const over = new AbortController();
  const sizes = new ResizeObserver(() => {
    if (column.scrollTop !== left || theReaderIsScrolling()) over.abort();
    else hold();
  });
  over.signal.addEventListener("abort", () => sizes.disconnect());
  thread.addEventListener("click", () => over.abort(), { capture: true, signal: over.signal });
  sizes.observe(thread);
  return () => over.abort();
}

interface KeptReadingProps {
  readonly children: ReactNode;
  readonly replies: unknown;
  readonly scroller: RefObject<HTMLElement | null> | undefined;
}

export class KeptReading extends Component<KeptReadingProps, object, HeldLine | null> {
  private release = (): void => {};
  private unwatch = (): void => {};

  componentDidMount(): void {
    this.unwatch = watchTheReadersScroll(() => {});
  }

  getSnapshotBeforeUpdate(before: Readonly<KeptReadingProps>): HeldLine | null {
    const column = this.props.scroller?.current;
    if (before.replies === this.props.replies || column == null || theReaderIsScrolling()) {
      return null;
    }
    const line = lineInTheMiddle(column, PANE_CONTENT_SELECTOR);
    return line?.[0]?.element.closest("[aria-busy='true']") === null ? line : null;
  }

  componentDidUpdate(_before: KeptReadingProps, _state: object, line: HeldLine | null): void {
    const column = this.props.scroller?.current;
    if (line === null || column == null) return;
    this.release();
    this.release = keepWhileItGrows(column, column.querySelector(THREAD_SELECTOR), line);
  }

  componentWillUnmount(): void {
    this.release();
    this.unwatch();
  }

  render(): ReactNode {
    return this.props.children;
  }
}
