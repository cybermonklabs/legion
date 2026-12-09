import { Modal } from "@mantine/core";
import { type ReactNode, useEffect } from "react";

import type { DialogProps } from "../dialog";

/** The dialog on Mantine's modal, open while it is drawn, 5rem from the top as today's: Escape
 *  and a press outside close it through `onClose`. The next frame after it opens moves the focus
 *  to `initialFocusRef`, which Mantine would otherwise put on the first control. */
export function DialogMantine({
  backdropClassName,
  children,
  initialFocusRef,
  label,
  onClose,
  panelClassName,
  panelMarks,
}: DialogProps): ReactNode {
  useEffect(() => {
    const frame = requestAnimationFrame(() => initialFocusRef.current?.focus());
    return () => cancelAnimationFrame(frame);
  }, [initialFocusRef]);
  return (
    <Modal.Root onClose={onClose} opened size="24rem" yOffset="5rem" zIndex={40}>
      <Modal.Overlay className={backdropClassName} />
      <Modal.Content aria-label={label} className={panelClassName} {...panelMarks}>
        <Modal.Body>{children}</Modal.Body>
      </Modal.Content>
    </Modal.Root>
  );
}
