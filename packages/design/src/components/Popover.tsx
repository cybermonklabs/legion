import { Popover as BasePopover } from "@base-ui/react/popover";
import { createContext, type Ref, useContext, useEffect, useRef, useState } from "react";
import { inputMethodKey } from "../hooks/inputMethodKey";
import { hearPresses } from "../shell/hear-presses";
import { PANEL_ATTRIBUTE } from "../shell/keymap";
import { scrollToShow, shownSpan } from "./AnchoredPanel";
import { CLIPPING_OVERFLOW, firstFocusableIn, focusableIn } from "./focus-place";
import { type OverlayFinalFocus, useOverlayFinalFocus, usePopupLayerClass } from "./overlay-layer";
import { buttonClassName, POPUP_SURFACE_CLASS } from "./recipes";

const PopoverFocusContext = createContext<OverlayFinalFocus>(() => true);
const PopoverCloseContext = createContext<(outsideEvent?: PointerEvent) => void>(() => {});

export type PopoverProps<Payload = unknown> = BasePopover.Root.Props<Payload> & {
  restoreFocusTo?: () => HTMLElement | false | null | undefined;
};

export function Popover<Payload = unknown>({
  open: controlledOpen,
  defaultOpen = false,
  onOpenChange,
  restoreFocusTo,
  actionsRef,
  ...props
}: PopoverProps<Payload>) {
  const [uncontrolledOpen, setOpen] = useState(defaultOpen);
  const open = controlledOpen ?? uncontrolledOpen;
  const ownActionsRef = useRef<BasePopover.Root.Actions | null>(null);
  const actions = actionsRef ?? ownActionsRef;
  const outsideEventRef = useRef<PointerEvent | null>(null);
  const finalFocus = useOverlayFinalFocus(open, restoreFocusTo);
  return (
    <PopoverFocusContext.Provider value={finalFocus}>
      <PopoverCloseContext.Provider
        value={(outsideEvent) => {
          outsideEventRef.current = outsideEvent ?? null;
          actions.current?.close();
        }}
      >
        <BasePopover.Root
          {...props}
          actionsRef={actions}
          open={open}
          onOpenChange={(next, details) => {
            if (details.event instanceof KeyboardEvent && inputMethodKey(details.event)) {
              details.cancel();
              return;
            }
            const outsideEvent = !next ? outsideEventRef.current : null;
            outsideEventRef.current = null;
            const reported: BasePopover.Root.ChangeEventDetails = outsideEvent
              ? { ...details, reason: "outside-press", event: outsideEvent }
              : details;
            onOpenChange?.(next, reported);
            if (!reported.isCanceled && controlledOpen === undefined) setOpen(next);
          }}
        />
      </PopoverCloseContext.Provider>
    </PopoverFocusContext.Provider>
  );
}

export type PopoverTriggerProps<Payload = unknown> = Omit<
  BasePopover.Trigger.Props<Payload>,
  "className"
> & { className?: string };
export function PopoverTrigger<Payload = unknown>({
  className,
  render,
  ...props
}: PopoverTriggerProps<Payload>) {
  return (
    <BasePopover.Trigger
      {...props}
      render={render}
      className={render ? className : buttonClassName({ className })}
    />
  );
}

const POPOVER_COLLISION_AVOIDANCE = { fallbackAxisSide: "none" } as const;

export type PopoverPopupProps = Omit<BasePopover.Popup.Props, "className" | "finalFocus"> &
  Pick<
    BasePopover.Positioner.Props,
    "side" | "align" | "sideOffset" | "alignOffset" | "anchor" | "collisionAvoidance"
  > & {
    className?: string;
    ref?: Ref<HTMLDivElement>;
    keepFocus?: boolean;
    closeOnTabExit?: boolean;
    closeOnOutsidePointerDown?: boolean;
    scrollOnFocus?: boolean;
  };

/** Define-style popovers opt out of initial focus without adding another focus manager. */
export function PopoverPopup({
  className,
  keepFocus = false,
  closeOnTabExit = false,
  closeOnOutsidePointerDown = false,
  scrollOnFocus = closeOnTabExit,
  initialFocus,
  side,
  align,
  sideOffset = 4,
  alignOffset,
  anchor,
  collisionAvoidance = POPOVER_COLLISION_AVOIDANCE,
  ref,
  ...props
}: PopoverPopupProps) {
  const layer = usePopupLayerClass();
  const finalFocus = useContext(PopoverFocusContext);
  const close = useContext(PopoverCloseContext);
  const cleanupRef = useRef<(() => void) | null>(null);
  const focusedPopupsRef = useRef(new WeakSet<HTMLDivElement>());
  const attachPopup = (popup: HTMLDivElement | null) => {
    cleanupRef.current?.();
    cleanupRef.current = null;
    if (!popup) return;
    if (!focusedPopupsRef.current.has(popup)) {
      focusedPopupsRef.current.add(popup);
      if (closeOnTabExit && !keepFocus && !popup.contains(document.activeElement)) {
        const target =
          initialFocus && typeof initialFocus === "object"
            ? initialFocus.current
            : initialFocus === undefined
              ? (firstFocusableIn(popup, () => true) ?? popup)
              : null;
        target?.focus({ preventScroll: true });
      }
    }
    const cleanups: (() => void)[] = [];
    if (scrollOnFocus) {
      let pressing = false;
      const stopPresses = hearPresses(
        document,
        (event) => {
          pressing = event.target instanceof Node && popup.contains(event.target);
        },
        () => {
          pressing = false;
        }
      );
      const showFocusedControl = (event: FocusEvent) => {
        const control = event.target;
        if (pressing || !(control instanceof Element) || control === popup) return;
        let { top, bottom } = control.getBoundingClientRect();
        for (
          let box = control.parentElement;
          box !== null && box !== popup;
          box = box.parentElement
        ) {
          if (!CLIPPING_OVERFLOW[getComputedStyle(box).overflowY]) continue;
          const cut = shownSpan(box);
          top = Math.max(top, cut.top);
          bottom = Math.min(bottom, cut.bottom);
        }
        if (top > bottom) return;
        let { top: shownTop, bottom: shownBottom } = shownSpan(popup);
        for (const child of popup.children) {
          if (child.contains(control)) continue;
          const style = getComputedStyle(child);
          if (style.position !== "sticky") continue;
          const at = child.getBoundingClientRect();
          if (style.top !== "" && style.top !== "auto") shownTop = Math.max(shownTop, at.bottom);
          else if (style.bottom !== "" && style.bottom !== "auto") {
            shownBottom = Math.min(shownBottom, at.top);
          }
        }
        scrollToShow(popup, { top, bottom }, { top: shownTop, bottom: shownBottom });
      };
      popup.addEventListener("focusin", showFocusedControl);
      cleanups.push(() => {
        popup.removeEventListener("focusin", showFocusedControl);
        stopPresses();
      });
    }
    if (closeOnOutsidePointerDown) {
      const onOutsidePointerDown = (event: PointerEvent) => {
        const target = event.target;
        if (!(target instanceof Node)) return;
        if (popup.contains(target)) return;
        const anchorElement =
          anchor && typeof anchor === "object" && "current" in anchor
            ? anchor.current
            : anchor instanceof Element
              ? anchor
              : null;
        if (anchorElement instanceof Node && anchorElement.contains(target)) return;
        close(event);
      };
      document.addEventListener("pointerdown", onOutsidePointerDown, true);
      cleanups.push(() => {
        document.removeEventListener("pointerdown", onOutsidePointerDown, true);
      });
    }
    cleanupRef.current = () => {
      for (const stop of cleanups) stop();
    };
  };
  useEffect(
    () => () => {
      cleanupRef.current?.();
      cleanupRef.current = null;
    },
    []
  );
  return (
    <BasePopover.Portal>
      <BasePopover.Positioner
        side={side}
        align={align}
        sideOffset={sideOffset}
        alignOffset={alignOffset}
        collisionPadding={8}
        collisionAvoidance={collisionAvoidance}
        anchor={anchor}
        className={layer}
      >
        <BasePopover.Popup
          {...props}
          {...{ [PANEL_ATTRIBUTE]: "" }}
          ref={(element) => {
            attachPopup(element);
            if (typeof ref === "function") return ref(element);
            if (ref) ref.current = element;
          }}
          onKeyDown={(event) => {
            props.onKeyDown?.(event);
            if (
              !closeOnTabExit ||
              event.defaultPrevented ||
              event.key !== "Tab" ||
              inputMethodKey(event) ||
              !(event.target instanceof Node) ||
              !event.currentTarget.contains(event.target)
            )
              return;
            const controls = focusableIn(event.currentTarget).filter((control, _index, all) => {
              if (
                !(control instanceof HTMLInputElement) ||
                control.type !== "radio" ||
                !control.name
              ) {
                return true;
              }
              const group = all.filter(
                (other): other is HTMLInputElement =>
                  other instanceof HTMLInputElement &&
                  other.type === "radio" &&
                  other.name === control.name &&
                  other.form === control.form
              );
              return control === (group.find((radio) => radio.checked) ?? group[0]);
            });
            const edge = event.shiftKey ? controls[0] : controls.at(-1);
            if (edge !== event.target && event.target !== event.currentTarget) return;
            event.preventDefault();
            event.stopPropagation();
            close();
          }}
          initialFocus={keepFocus ? false : initialFocus}
          finalFocus={finalFocus}
          className={[POPUP_SURFACE_CLASS, layer, className].filter(Boolean).join(" ")}
        />
      </BasePopover.Positioner>
    </BasePopover.Portal>
  );
}

export type PopoverCloseProps = Omit<BasePopover.Close.Props, "className"> & { className?: string };
export function PopoverClose({ className, render, ...props }: PopoverCloseProps) {
  return (
    <BasePopover.Close
      {...props}
      render={render}
      className={render ? className : buttonClassName({ className })}
    />
  );
}
