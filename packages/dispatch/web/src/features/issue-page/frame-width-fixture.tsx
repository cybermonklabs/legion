import { act } from "@testing-library/react";
import type { ReactNode } from "react";
import { BodyFrameSizeContext, createFrameSizeSource, FrameSizeContext } from "./page-frame";

export interface FrameFixture {
  wrapper: (props: { children: ReactNode }) => ReactNode;
  resize(next: number): void;
}

/** Lay out P and B at the same width, with no rail, without changing the window or its queries. */
export function frameAt(width: number): FrameFixture {
  const frame = createFrameSizeSource({ rem: 16, width });
  const sizes = { body: frame, page: frame, rail: createFrameSizeSource({ rem: 16, width: 0 }) };
  return {
    wrapper: function FrameAt({ children }: { children: ReactNode }) {
      return (
        <FrameSizeContext.Provider value={frame}>
          <BodyFrameSizeContext.Provider value={sizes}>{children}</BodyFrameSizeContext.Provider>
        </FrameSizeContext.Provider>
      );
    },
    resize(next: number) {
      act(() => frame.update({ rem: 16, width: next }));
    },
  };
}
