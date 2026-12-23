import { Popover, PopoverPopup } from "@legion/design/ui/popover";
import { type ReactNode, type RefObject, useCallback, useContext } from "react";

import { closeUnderDialogs, EnclosingPanel } from "./panel-nesting";

export interface ControlPopupProps {
  readonly align: "left" | "right";
  readonly anchor: RefObject<HTMLButtonElement | null>;
  readonly children: (close: () => void, container: RefObject<HTMLDivElement | null>) => ReactNode;
  readonly className?: string;
  readonly id: string;
  readonly label?: string;
  readonly onOpenChange: (open: boolean) => void;
  readonly onReadyChange: (ready: boolean) => void;
  readonly popup: RefObject<HTMLDivElement | null>;
}

const NO_INNER_PORTALS: ReadonlySet<HTMLElement> = new Set();

export function ControlPopup({
  align,
  anchor,
  children,
  className,
  id,
  label,
  onOpenChange,
  onReadyChange,
  popup,
}: ControlPopupProps): ReactNode {
  const hold = useContext(EnclosingPanel);
  const attachPopup = useCallback(
    (node: HTMLDivElement | null) => {
      popup.current = node;
      if (node === null) return;
      // A portalled Filter or View still belongs to Options or More.
      const release = hold?.(node);
      const stop = closeUnderDialogs(node, anchor, NO_INNER_PORTALS, () => onOpenChange(false));
      onReadyChange(true);
      return () => {
        release?.();
        stop();
        popup.current = null;
        onReadyChange(false);
      };
    },
    [anchor, hold, onOpenChange, onReadyChange, popup]
  );
  return (
    <Popover
      onOpenChange={(next, details) => {
        // Positioner's anchor does not register the native button as a Base UI trigger.
        // Leave its press to the button's own toggle, and allow focus to return to it by Tab.
        const event = details.event;
        const button = anchor.current;
        if (
          button !== null &&
          ((details.reason === "outside-press" && event.composedPath().includes(button)) ||
            (details.reason === "focus-out" &&
              event instanceof FocusEvent &&
              event.relatedTarget === button))
        ) {
          details.cancel();
          return;
        }
        onOpenChange(next);
      }}
      open
      restoreFocusTo={() => {
        const button = anchor.current;
        if (!button?.isConnected) return false;
        const doc = button.ownerDocument;
        const active = doc.activeElement;
        // An outside press that already moved focus should keep its own target.
        return active === doc.body || active === button || popup.current?.contains(active)
          ? button
          : false;
      }}
    >
      <PopoverPopup
        align={align === "left" ? "start" : "end"}
        anchor={anchor}
        aria-label={label}
        className={`overflow-visible! ${className ?? ""}`}
        id={id}
        ref={attachPopup}
      >
        {children(() => onOpenChange(false), popup)}
        {/* The native anchor is not a Base UI trigger. Keep native Tab order inside the popup,
            then return focus to that anchor without closing the popup. */}
        {/* biome-ignore lint/a11y/noStaticElementInteractions: the Tab boundary forwards focus immediately. */}
        <span
          className="sr-only top-0 left-0"
          onFocus={() => {
            const button = anchor.current;
            if (button?.isConnected) button.focus({ preventScroll: true });
            else onOpenChange(false);
          }}
          // biome-ignore lint/a11y/noNoninteractiveTabindex: focus never stays on this boundary.
          tabIndex={0}
        />
      </PopoverPopup>
    </Popover>
  );
}
