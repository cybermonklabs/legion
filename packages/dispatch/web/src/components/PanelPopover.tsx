import {
  Popover,
  PopoverPopup,
  type PopoverPopupProps,
  type PopoverProps,
} from "@legion/design/ui";
import {
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { hearPresses } from "../features/issue-page/focus-keeper";
import { dialogOpenWithin } from "../features/shell/useDialog";
import { scrollPanelToShow } from "./AnchoredPanel";
import { firstFocusableIn } from "./focus-place";
import { EnclosingPanel, usePanelNesting } from "./panel-nesting";

const COLLISION = { align: "shift", fallbackAxisSide: "none", side: "flip" } as const;

export interface PanelPopoverProps
  extends Pick<PopoverPopupProps, "id" | "side" | "sideOffset">,
    Pick<PopoverProps, "tabLeavesTo"> {
  readonly align?: "left" | "right";
  readonly anchorRef: RefObject<HTMLButtonElement | null>;
  readonly children: ReactNode;
  readonly className: string;
  readonly "data-testid"?: string;
  readonly escapeAnywhere?: boolean;
  readonly focusOnOpen?: boolean;
  readonly label: string | undefined;
  readonly onOpenChange: (open: boolean) => void;
  readonly open: boolean;
}

export function PanelPopover({
  align = "left",
  anchorRef,
  children,
  className,
  escapeAnywhere = false,
  focusOnOpen = true,
  label,
  onOpenChange,
  open,
  tabLeavesTo = "trigger",
  ...placed
}: PanelPopoverProps): ReactNode {
  const [popup, setPopup] = useState<HTMLDivElement | null>(null);
  const { hold, inner } = usePanelNesting(popup, anchorRef, () => onOpenChange(false));
  const takesFocus = useRef(focusOnOpen);
  takesFocus.current = focusOnOpen;
  useLayoutEffect(() => {
    if (popup === null || !takesFocus.current || popup.contains(document.activeElement)) return;
    const first = firstFocusableIn(popup, () => true) ?? popup;
    const chosen = first
      .closest("[role='radiogroup']")
      ?.querySelector<HTMLElement>("[role='radio'][aria-checked='true']");
    (chosen ?? first).focus({ preventScroll: true });
  }, [popup]);
  const [anchorOut, setAnchorOut] = useState(false);
  const shut = useRef(onOpenChange);
  shut.current = onOpenChange;
  useLayoutEffect(() => {
    const anchor = anchorRef.current;
    if (popup === null || anchor === null) return;
    const look = () => {
      const { bottom, height, top, width } = anchor.getBoundingClientRect();
      if (width === 0 && height === 0) shut.current(false);
      else setAnchorOut(bottom <= 0 || top >= window.innerHeight);
    };
    const place = new IntersectionObserver(look);
    const size = new ResizeObserver(look);
    place.observe(anchor);
    size.observe(anchor);
    return () => {
      place.disconnect();
      size.disconnect();
    };
  }, [popup, anchorRef]);
  useEffect(() => {
    if (popup === null) return;
    let pressing = false;
    const reveal = ({ target }: FocusEvent) => {
      if (!pressing && target instanceof Element && target !== popup)
        scrollPanelToShow(popup, target);
    };
    const stopPresses = hearPresses(
      document,
      ({ target }) => {
        pressing = target instanceof Node && popup.contains(target);
      },
      () => {
        pressing = false;
      }
    );
    popup.addEventListener("focusin", reveal);
    return () => {
      stopPresses();
      popup.removeEventListener("focusin", reveal);
    };
  }, [popup]);
  const change: PopoverProps["onOpenChange"] = (next, details) => {
    const { event, reason } = details;
    const onAnchor = event.target instanceof Node && anchorRef.current?.contains(event.target);
    const pressedIn =
      onAnchor || !(event.target instanceof Element)
        ? popup
        : (event.target.closest("[data-anchored-panel]") ?? (escapeAnywhere ? popup : null));
    const escaped = reason === "escape-key";
    if (escaped && (pressedIn === null || dialogOpenWithin([pressedIn, ...inner]))) {
      details.cancel();
      details.allowPropagation();
      return;
    }
    if (reason === "focus-out" || (reason === "outside-press" && onAnchor)) {
      details.cancel();
      return;
    }
    if (popup?.contains(document.activeElement) || (escaped && escapeAnywhere))
      anchorRef.current?.focus();
    onOpenChange(next);
  };
  return (
    <Popover
      onOpenChange={change}
      open={open}
      restoreFocusTo={() => false}
      tabLeavesTo={tabLeavesTo}
    >
      {open ? (
        <PopoverPopup
          {...placed}
          align={align === "right" ? "end" : "start"}
          anchor={anchorRef}
          aria-label={label}
          className={className}
          collisionAvoidance={COLLISION}
          keepFocus
          ref={setPopup}
          sticky={anchorOut}
        >
          <EnclosingPanel.Provider value={hold}>{children}</EnclosingPanel.Provider>
        </PopoverPopup>
      ) : null}
    </Popover>
  );
}
