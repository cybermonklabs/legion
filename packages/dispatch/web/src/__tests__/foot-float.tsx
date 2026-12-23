import { type CSSProperties, type ReactNode, useRef } from "react";

import { useFootInset } from "../hooks/useFootInset";

interface FootFloatProps {
  readonly active?: boolean;
  readonly boxHeight?: number;
  readonly height?: number;
  readonly style?: CSSProperties;
  readonly testId?: string;
}

export function FootFloat({
  active = true,
  boxHeight = 48,
  height = window.innerHeight,
  style,
  testId = "foot-float",
}: FootFloatProps): ReactNode {
  const ref = useRef<HTMLDivElement | null>(null);
  useFootInset(ref, active, "status");
  return (
    <div
      data-testid={testId}
      ref={(node) => {
        ref.current = node;
        if (node !== null) {
          node.getBoundingClientRect = () =>
            new DOMRect(600, height - 16 - boxHeight, 300, boxHeight);
        }
      }}
      style={style}
    />
  );
}
