import {
  createContext,
  type ReactNode,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

interface FrameSize {
  readonly width: number;
  readonly rem: number;
}

interface FrameSizeSource {
  read(): FrameSize;
  subscribe(listener: () => void): () => void;
  update(next: FrameSize): void;
}

export function createFrameSizeSource(initial: FrameSize): FrameSizeSource {
  let size = initial;
  const listeners = new Set<() => void>();
  return {
    read: () => size,
    subscribe(listener: () => void) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    update(next: FrameSize) {
      if (size.width === next.width && size.rem === next.rem) return;
      size = next;
      for (const listener of listeners) listener();
    },
  };
}

export const FrameSizeContext = createContext<FrameSizeSource | null>(null);
const noSubscription = () => () => {};

function frameSize(width: number): FrameSize {
  return { width, rem: Number.parseFloat(getComputedStyle(document.documentElement).fontSize) };
}

/**
 * The rail's room is inside the query container, but outside the issue page's own box.
 * The shell supplies the width before the first render. The observer then reads the laid-out box.
 */
export function PageFrame({
  children,
  readInitialWidth,
}: {
  children: ReactNode;
  readInitialWidth: () => number;
}): ReactNode {
  const element = useRef<HTMLDivElement>(null);
  const [size] = useState(() => createFrameSizeSource(frameSize(readInitialWidth())));
  useLayoutEffect(() => {
    const frame = element.current;
    if (frame === null) return;
    size.update(frameSize(frame.getBoundingClientRect().width));
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(([entry]) => {
      if (entry !== undefined) size.update(frameSize(entry.contentRect.width));
    });
    observer.observe(frame);
    return () => observer.disconnect();
  }, [size]);

  return (
    <FrameSizeContext.Provider value={size}>
      <div className="@container/frame" data-page-frame="" ref={element}>
        <div className="pl-[var(--issue-rail-width,0px)] md:[--issue-rail-width:3.5rem]">
          {children}
        </div>
      </div>
    </FrameSizeContext.Provider>
  );
}

/** Only the named frame is observed. A resize rerenders a reader only if its answer changes. */
export function useFrameQuery(query: string): boolean {
  const frame = useContext(FrameSizeContext);
  const [, negated, bound, length, unit] =
    /^(not all and )?\((min|max)-width: (\d+(?:\.\d+)?)(px|rem)\)$/.exec(query) ?? [];
  if (length === undefined) throw new Error(`Unsupported frame query: ${query}`);
  return useSyncExternalStore(frame?.subscribe ?? noSubscription, () => {
    const size = frame?.read();
    if (size === undefined) return false;
    const limit = Number(length) * (unit === "rem" ? size.rem : 1);
    const matches = bound === "min" ? size.width >= limit : size.width <= limit;
    return negated === undefined ? matches : !matches;
  });
}
