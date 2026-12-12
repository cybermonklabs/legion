import { Popover as BasePopover } from "@base-ui/react/popover";
import {
  createContext,
  type Ref,
  type RefCallback,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { inputMethodKey } from "../hooks/inputMethodKey";
import { hearPresses } from "../shell/hear-presses";
import { PANEL_ATTRIBUTE } from "../shell/keymap";
import { CLIPPING_OVERFLOW, firstFocusableIn, focusableIn } from "./focus-place";
import { type OverlayFinalFocus, useOverlayFinalFocus, usePopupLayerClass } from "./overlay-layer";
import { scrollToShow, shownSpan } from "./panel-geometry";
import {
  awaitPanelElement,
  closeUnderDialogs,
  EnclosingPanel,
  type HoldPanel,
  type OpenPanel,
} from "./panel-nesting";
import { buttonClassName, POPUP_SURFACE_CLASS } from "./recipes";

const PopoverFocusContext = createContext<OverlayFinalFocus>(() => true);
const PopoverCloseContext = createContext<(outsideEvent?: PointerEvent | "dialog") => void>(
  () => {}
);

/** The open state, trigger and popup of this popover, and the target-owned Escape route from
 *  a nested panel back to the enclosing popover that contains its target. */
interface PopoverOwner {
  readonly open: boolean;
  readonly trigger: RefObject<HTMLButtonElement | null>;
  readonly popup: RefObject<HTMLDivElement | null>;
  readonly closeForEscape: (target: EventTarget | null) => void;
}

/** The popover around a popup or a trigger; null outside a `Popover`. */
const PopoverOwnerContext = createContext<PopoverOwner | null>(null);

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
  const closedByDialogRef = useRef(false);
  const baseFinalFocus = useOverlayFinalFocus(open, restoreFocusTo);
  const finalFocus = useCallback<OverlayFinalFocus>(
    (closeType) => {
      if (closedByDialogRef.current) {
        closedByDialogRef.current = false;
        return false;
      }
      return baseFinalFocus(closeType);
    },
    [baseFinalFocus]
  );
  const trigger = useRef<HTMLButtonElement | null>(null);
  const popup = useRef<HTMLDivElement | null>(null);
  const enclosing = useContext(PopoverOwnerContext);
  const owner = useMemo<PopoverOwner>(
    () => ({
      open,
      trigger,
      popup,
      closeForEscape: (target) => {
        if (
          target instanceof Node &&
          (popup.current?.contains(target) || trigger.current?.contains(target))
        ) {
          actions.current?.close();
        } else {
          enclosing?.closeForEscape(target);
        }
      },
    }),
    [actions, enclosing, open]
  );
  const closePopover = useCallback((outsideEvent?: PointerEvent | "dialog") => {
    if (outsideEvent === "dialog") {
      closedByDialogRef.current = true;
      outsideEventRef.current = null;
    } else {
      closedByDialogRef.current = false;
      outsideEventRef.current = outsideEvent ?? null;
    }
    actions.current?.close();
  }, []);
  return (
    <PopoverOwnerContext.Provider value={owner}>
      <PopoverFocusContext.Provider value={finalFocus}>
        <PopoverCloseContext.Provider value={closePopover}>
          <BasePopover.Root
            {...props}
            actionsRef={actions}
            open={open}
            onOpenChange={(next, details) => {
              if (details.event instanceof KeyboardEvent && inputMethodKey(details.event)) {
                details.cancel();
                details.allowPropagation();
                return;
              }
              const outsideEvent = !next ? outsideEventRef.current : null;
              outsideEventRef.current = null;
              const reported: BasePopover.Root.ChangeEventDetails = outsideEvent
                ? { ...details, reason: "outside-press", event: outsideEvent }
                : details;
              onOpenChange?.(next, reported);
              // Base UI dismisses the leaf first, even after focus has moved back to its
              // parent. A target-owned panel can decline that Escape; let the enclosing
              // popover that contains its target close through Base UI's public action.
              if (
                reported.reason === "escape-key" &&
                reported.isCanceled &&
                reported.isPropagationAllowed
              ) {
                enclosing?.closeForEscape(reported.event.target);
              }
              if (!reported.isCanceled && controlledOpen === undefined) setOpen(next);
            }}
          />
        </PopoverCloseContext.Provider>
      </PopoverFocusContext.Provider>
    </PopoverOwnerContext.Provider>
  );
}

export type PopoverTriggerProps<Payload = unknown> = Omit<
  BasePopover.Trigger.Props<Payload>,
  "className"
> & { className?: string };
export function PopoverTrigger<Payload = unknown>({
  className,
  render,
  ref,
  ...props
}: PopoverTriggerProps<Payload>) {
  const trigger = useContext(PopoverOwnerContext)?.trigger;
  const triggerRef = useCallback<RefCallback<HTMLButtonElement>>(
    (element) => {
      if (trigger) trigger.current = element;
      if (typeof ref === "function") return ref(element);
      if (ref) ref.current = element;
    },
    [ref, trigger]
  );
  return (
    <BasePopover.Trigger
      {...props}
      ref={triggerRef}
      render={render}
      className={render ? className : buttonClassName({ className })}
    />
  );
}

const POPOVER_COLLISION_AVOIDANCE = { fallbackAxisSide: "none" } as const;

/** The element a popup's `anchor` names, where it names one: a ref's element, or an element. */
function anchorNamed(anchor: PopoverPopupProps["anchor"]): Element | null {
  const named =
    anchor && typeof anchor === "object" && "current" in anchor ? anchor.current : anchor;
  return named instanceof Element ? named : null;
}

export type PopoverPopupProps = Omit<BasePopover.Popup.Props, "className" | "finalFocus"> &
  Pick<
    BasePopover.Positioner.Props,
    "side" | "align" | "sideOffset" | "alignOffset" | "anchor" | "collisionAvoidance"
  > & {
    /** The public portal destination; omitted keeps Base UI's ordinary portal placement. */
    container?: BasePopover.Portal.Props["container"];
    className?: string;
    /** Semantic popup role; "tooltip" sets role="tooltip" internally for delegated hover previews. */
    kind?: "dialog" | "tooltip";
    ref?: Ref<HTMLDivElement>;
    keepFocus?: boolean;
    closeOnTabExit?: boolean;
    closeOnOutsidePointerDown?: boolean;
    scrollOnFocus?: boolean;
  };

/**
 * Define-style popovers opt out of initial focus without adding another focus manager.
 *
 * While its popover stands open the popup counts itself among the open panels, by the control
 * it hangs off, its `anchor` or else its trigger, and by the panels opened from inside it
 * (`countOpenPanel`): a focus in it is then a legacy dialog's own where that control is inside
 * the dialog, as a shared panel's is (`dialogOwnsFocus`), and so is a focus in a popup or a
 * shared panel opened from inside it (`EnclosingPanel`). Base UI keeps the popup's focus,
 * dismissal and Escape: a dialog that opens closes no popup through this count. Base UI mounts
 * the popup's element in the commits after the one that opens it, so until then the popup says
 * its element is still to mount (`awaitPanelElement`), and a dialog opened in that commit waits
 * for it (`hearOwnPanelsMount`).
 */
export function PopoverPopup({
  className,
  container,
  kind = "dialog",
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
  children,
  ...props
}: PopoverPopupProps) {
  const contextLayer = usePopupLayerClass();
  const anchorInModal = Boolean(
    anchorNamed(anchor)?.closest('[role="dialog"], [role="alertdialog"], dialog[open]')
  );
  const layer = contextLayer === "z-popup-modal" || anchorInModal ? "z-popup-modal" : "z-popup";
  const finalFocus = useContext(PopoverFocusContext);
  const close = useContext(PopoverCloseContext);
  const owner = useContext(PopoverOwnerContext);
  const enclosing = useContext(EnclosingPanel);
  // Read when a dialog asks what the popup hangs off (`ownership`), so it is the newest.
  const anchorProp = useRef(anchor);
  anchorProp.current = anchor;
  const trigger = owner?.trigger;
  // The panels opened from inside this popup that stand open now, each counted by `hold`.
  const [inner] = useState(() => new Set<HTMLElement>());
  const [ownership] = useState<OpenPanel>(() => ({
    anchor: () => anchorNamed(anchorProp.current) ?? trigger?.current ?? null,
    inner,
  }));
  const hold = useCallback<HoldPanel>(
    (panel) => {
      inner.add(panel);
      const release = enclosing?.(panel);
      return () => {
        inner.delete(panel);
        release?.();
      };
    },
    [enclosing, inner]
  );
  const [popupElement, setPopupElement] = useState<HTMLDivElement | null>(null);
  const open = owner?.open === true;
  // Counted while the popover stands open, and by the panel this popup was opened from inside. A
  // layout effect, so a dialog that opens in a later commit finds it counted as it reads where
  // the focus is, and a commit that closes it stops the count before such a dialog reads.
  useLayoutEffect(() => {
    if (!open) return;
    if (popupElement === null || !popupElement.isConnected) return awaitPanelElement(ownership);
    const stopCounting = closeUnderDialogs(popupElement, ownership.anchor, inner, () =>
      close("dialog")
    );
    const release = enclosing?.(popupElement);
    return () => {
      stopCounting();
      release?.();
    };
  }, [close, enclosing, inner, open, ownership, popupElement]);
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
        if (anchorNamed(anchor)?.contains(target) === true) return;
        if (trigger?.current?.contains(target)) return;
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
    <BasePopover.Portal container={container}>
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
          {...(kind === "tooltip" ? { role: "tooltip" } : {})}
          {...{ [PANEL_ATTRIBUTE]: "" }}
          ref={(element) => {
            if (owner) owner.popup.current = element;
            attachPopup(element);
            if (element !== null) setPopupElement(element);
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
        >
          <EnclosingPanel.Provider value={hold}>{children}</EnclosingPanel.Provider>
        </BasePopover.Popup>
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
