import { createContext } from "react";

interface FrameSize {
  readonly width: number;
  readonly rem: number;
}

interface FrameSizeSource {
  read(): FrameSize;
  subscribe(listener: () => void): () => void;
  update(next: FrameSize): void;
}

/** A frame's stable measurement source. Construction reads it without subscribing to resizes. */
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
