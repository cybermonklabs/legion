import { type ReactNode, useRef } from "react";

import {
  ResizeHandle,
  type ResizeHandleProps,
  widthAfterArrow,
} from "../../components/ResizeHandle";
import { useKeymap } from "../../hooks/keymap";

export function WorkspaceSeparator({
  id,
  ...handle
}: ResizeHandleProps & { readonly id: "agent-pane-divider" | "open-agents-resizer" }): ReactNode {
  const ref = useRef<HTMLHRElement>(null);
  useKeymap("agent-live", [
    {
      action: `agent-live.${id}`,
      effect: "moves nothing",
      run: (event) => handle.onResize(widthAfterArrow(event.key, handle)),
      when: () => document.activeElement === ref.current,
    },
  ]);
  return <ResizeHandle {...handle} arrowKeys={false} focusOnPress ref={ref} testId={id} />;
}
