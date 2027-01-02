import { type ReactNode, useInsertionEffect, useState } from "react";
import { createPortal } from "react-dom";

export function AnchoredThread({
  children,
  slot,
}: {
  children: ReactNode;
  slot: HTMLElement | undefined;
}): ReactNode {
  const [frame, setFrame] = useState<HTMLElement>();
  if (frame === undefined && slot !== undefined) setFrame(document.createElement("div"));
  useInsertionEffect(() => {
    if (frame === undefined || slot === undefined) return;
    slot.append(frame);
    return () => frame.remove();
  }, [frame, slot]);
  return frame === undefined ? null : createPortal(children, frame);
}
