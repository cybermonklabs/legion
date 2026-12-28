import { IconButton } from "@legion/design/ui";
import { type ReactNode, useContext, useId, useRef, useState } from "react";

import { usePanelDismiss } from "../../components/usePanelDismiss";
import { COPY_FALLBACK_ATTRIBUTE } from "../../lib/clipboard";
import { borderDefault, card } from "../../theme/shell-classes";
import { CopyRefButton } from "../refs/CopyRefButton";
import type { DispatchReferenceRoute } from "../refs/routes";
import { ReadingViewSlotsContext } from "./reading-view-slots";

export function CardReferenceMenu({ route }: { route: DispatchReferenceRoute }): ReactNode {
  const reading = useContext(ReadingViewSlotsContext);
  const [open, setOpen] = useState(false);
  const [feedback, setFeedback] = useState<HTMLSpanElement | null>(null);
  const id = useId();
  const panelRef = useRef<HTMLDivElement>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);
  usePanelDismiss({ onOpenChange: setOpen, open, panelRef, triggerRef });
  if (reading !== null) return <CopyRefButton route={route} />;
  return (
    <fieldset
      aria-label="Card reference"
      className="inline-flex min-w-0 max-w-full items-start"
      onBlur={({ currentTarget, relatedTarget }) => {
        if (
          currentTarget.contains(relatedTarget) ||
          relatedTarget?.hasAttribute(COPY_FALLBACK_ATTRIBUTE) === true
        ) {
          return;
        }
        setOpen(false);
      }}
      onKeyDown={(event) => {
        if (open && !event.altKey && !event.ctrlKey && !event.metaKey && /^.$/u.test(event.key)) {
          event.stopPropagation();
        }
      }}
    >
      <IconButton
        aria-controls={id}
        aria-expanded={open}
        icon="more"
        label="More"
        onClick={(event) => {
          if (!open) event.currentTarget.focus({ preventScroll: true });
          setOpen(!open);
        }}
        ref={triggerRef}
      />
      <span className="min-w-0 max-w-48" ref={setFeedback} />
      <div
        className={`absolute end-0 top-full z-20 w-max max-w-full rounded-lg border p-2 shadow-lg ${borderDefault} ${card}`}
        data-anchored-panel=""
        data-design-focus=""
        hidden={!open}
        id={id}
        ref={panelRef}
      >
        <CopyRefButton route={route} showLabel statusIn={feedback} />
      </div>
    </fieldset>
  );
}
