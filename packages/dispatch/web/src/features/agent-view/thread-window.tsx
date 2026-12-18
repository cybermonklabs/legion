import { ThreadPrimitive, useAuiState } from "@assistant-ui/react";
import { AGENT_STREAM_LIMITS } from "@legion/contracts/agent-stream";
import { defaultRangeExtractor, type Range, useVirtualizer } from "@tanstack/react-virtual";
import {
  type ComponentProps,
  type ReactNode,
  type RefObject,
  useCallback,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { readDispatchMarks, turnKey } from "./dispatch-marks";
import type { LivePlace } from "./live-views";

/**
 * Whether the thread draws only the turns around the reader: once "Load earlier turns" has added
 * pages (`earlierPages`, which a line's own reads do not count) and the view holds more than one
 * replay of turns. A session as it opens is never windowed, so the browser's find reaches every
 * turn of it.
 */
export function windowsThread(turns: number, earlierPages: number): boolean {
  return earlierPages > 0 && turns > AGENT_STREAM_LIMITS.historyMessages;
}

/** The height a turn not yet drawn is held at until it is drawn and measured. */
const ESTIMATED_TURN_PX = 120;
const OVERSCAN_TURNS = 6;

/** A drawn turn's height unrounded, so the turn held in its place takes exactly its room. */
function drawnHeight(element: Element): number {
  return element.getBoundingClientRect().height;
}

/** The scroll writes are the follow hook's alone (`useLiveFollow`), which holds the reader's turn
 *  where it was when a turn above it is drawn and measured; the virtualizer's own adjustment
 *  would move it a second time. */
const NEVER_ADJUST = () => false;

type WindowProps = {
  components: ComponentProps<typeof ThreadPrimitive.MessageByIndex>["components"];
  place: RefObject<LivePlace | null>;
  target: string | undefined;
};

/**
 * The thread's turns with only those around the reader drawn, through `@tanstack/react-virtual`.
 * Every other turn keeps an element of its own in the flow, at its measured height (estimated
 * until it has been drawn) and under its turn key in `data-message-id`, so the follow hook still
 * finds every turn of the transcript in order, puts the reader's turn back after a page of
 * history, and reads the reader's place from the turn at the top of the viewport. Always drawn
 * whatever the scroll: the turn the reader's place names (`place`), the turn the view is about to
 * scroll to (`target`), and the newest turn, where a following reader is. Nothing is drawn in the
 * render before the viewport is attached, which is the first of the thread's mount: the window
 * starts from the viewport as it stands.
 */
export function ThreadWindow({
  viewport,
  ...window
}: WindowProps & { viewport: HTMLElement | null }): ReactNode {
  return viewport === null ? null : <WindowedTurns {...window} viewport={viewport} />;
}

function WindowedTurns({
  components,
  place,
  target,
  viewport,
}: WindowProps & { viewport: HTMLElement }): ReactNode {
  const messages = useAuiState((state) => state.thread.messages);
  const keys = useMemo(
    () => messages.map((message) => turnKey(message.metadata.custom, message.id)),
    [messages]
  );
  const indexOf = useMemo(() => new Map(keys.map((key, index) => [key, index])), [keys]);
  const list = useRef<HTMLDivElement>(null);
  const [scrollMargin, setScrollMargin] = useState(0);
  const getItemKey = useCallback((index: number) => keys[index] ?? index, [keys]);
  const rangeExtractor = useCallback(
    (range: Range) => {
      const indexes = new Set(defaultRangeExtractor(range));
      const held = place.current;
      for (const key of [held?.id, held?.dispatchTurn, target]) {
        const index = key === undefined ? undefined : indexOf.get(key);
        if (index !== undefined) indexes.add(index);
      }
      if (range.count > 0) indexes.add(range.count - 1);
      return [...indexes].sort((left, right) => left - right);
    },
    [indexOf, place, target]
  );
  // The virtualizer reads its box only once it has mounted, and a box of no size draws no turn at
  // all, so its first render takes the viewport as it stands: the turns in view, and the reader's.
  const [startedAt] = useState(() => ({
    offset: viewport.scrollTop,
    rect: { height: viewport.clientHeight, width: viewport.clientWidth },
  }));
  const virtualizer = useVirtualizer({
    count: messages.length,
    estimateSize: () => ESTIMATED_TURN_PX,
    getItemKey,
    getScrollElement: () => viewport,
    initialOffset: startedAt.offset,
    initialRect: startedAt.rect,
    measureElement: drawnHeight,
    overscan: OVERSCAN_TURNS,
    rangeExtractor,
    scrollMargin,
  });
  virtualizer.shouldAdjustScrollPositionOnItemSizeChange = NEVER_ADJUST;
  // The rows above the turns, the history's own, put the first turn this far down the viewport.
  useLayoutEffect(() => {
    const top = list.current?.offsetTop;
    if (top !== undefined && Math.abs(top - scrollMargin) >= 1) setScrollMargin(top);
  });
  const drawn = new Set(virtualizer.getVirtualItems().map((item) => item.index));
  const sizes = virtualizer.measurementsCache;
  return (
    <div ref={list}>
      {messages.map((message, index) => {
        const key = keys[index] ?? message.id;
        return drawn.has(index) ? (
          // A block formatting context of its own, so the turn's margin is inside the height
          // measured, as it is inside the room its held element takes.
          <div
            className="flow-root"
            data-index={index}
            key={`drawn:${key}`}
            ref={virtualizer.measureElement}
          >
            <ThreadPrimitive.MessageByIndex components={components} index={index} />
          </div>
        ) : (
          <div
            aria-hidden="true"
            data-dispatch-turn={readDispatchMarks(message.metadata.custom).dispatchTurn}
            data-message-id={key}
            key={`held:${key}`}
            style={{ height: sizes[index]?.size ?? ESTIMATED_TURN_PX }}
          />
        );
      })}
    </div>
  );
}
