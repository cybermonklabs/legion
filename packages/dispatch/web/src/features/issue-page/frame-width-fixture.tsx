import { act } from "@testing-library/react";
import type { ReactNode } from "react";
import { createFrameSizeSource, FrameSizeContext } from "./page-frame";

export interface FrameFixture {
  wrapper: (props: { children: ReactNode }) => ReactNode;
  resize(next: number): void;
}

/** Lay out the frame without changing the window or any of its media queries. */
export function frameAt(width: number): FrameFixture {
  const frame = createFrameSizeSource({ rem: 16, width });
  return {
    wrapper: function FrameAt({ children }: { children: ReactNode }) {
      return <FrameSizeContext.Provider value={frame}>{children}</FrameSizeContext.Provider>;
    },
    resize(next: number) {
      act(() => frame.update({ rem: 16, width: next }));
    },
  };
}
