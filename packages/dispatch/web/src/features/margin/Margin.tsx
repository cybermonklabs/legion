import { Button } from "@legion/design/components/Button";
import { Dialog, DialogPopup } from "@legion/design/components/Dialog";
import { dialogOpen } from "@legion/design/components/dialog-stack";
import { armOnPress } from "@legion/design/components/focus-place";
import { OverlayModalProvider } from "@legion/design/components/overlay-layer";
import { abortOnReaderAct } from "@legion/design/components/reader-acts";
import { useMediaQuery } from "@legion/design/hooks/useMediaQuery";
import { DIALOG_SCOPE, useKeymap } from "@legion/design/shell/keymap";
import {
  borderDefault,
  focusVisibleRing,
  railBg,
  railBorder,
  railText,
} from "@legion/design/theme/shell-classes";
import { SPACE_SCALE } from "@legion/design/theme/tokens";
import { type ReactNode, type RefObject, useEffect, useLayoutEffect, useRef } from "react";
import { createPortal } from "react-dom";
import { useLocation } from "react-router-dom";
import {
  DETAILS_ATTRIBUTE,
  DETAILS_ROW_REQUEST_EVENT,
  type MarginDrawer,
} from "../issue-page/margin-slot";
import { NO_HOVER_PREVIEW_ATTRIBUTE } from "../refs/ref-preview-card";
import { PHONE_VIEWPORT_QUERY } from "../shell/viewport-queries";
import { useDetailsFocusKeeper } from "./details-focus-keeper";
import {
  MarginPhoneThread,
  MarginSheet,
  type MarginSheetModel,
  useMarginContent,
} from "./MarginSheet";
import { useMargin } from "./margin-context";
import {
  clampMarginWidth,
  DEFAULT_MARGIN_WIDTH,
  MARGIN_WIDTH_STEP,
  MIN_MARGIN_WIDTH,
  maxMarginWidth,
} from "./margin-width";
import { useMarginDialogReturn } from "./useMarginDialogReturn";
import { MARGIN_COLUMN_CLASS, useMarginLayout } from "./useMarginLayout";
import { useMarginSheet } from "./useMarginSheet";

export interface MarginProps {
  addressActs?: RefObject<AbortController | undefined>;
  collapsed?: boolean;
  onCollapsedChange?(collapsed: boolean): void;
  onWidthChange?(width: number): void;
  width?: number;
}

export function Margin({
  addressActs: given,
  collapsed,
  onCollapsedChange,
  onWidthChange,
  width,
}: MarginProps): ReactNode {
  const { key } = useLocation();
  const own = useRef<AbortController | undefined>(undefined);
  const addressActs = given ?? own;
  useLayoutEffect(() => {
    if (given !== undefined) return;
    const acts = abortOnReaderAct();
    own.current = acts;
    return () => acts.abort();
  }, [given, key]);
  const model = useMarginSheet(addressActs);
  const {
    columnShown,
    drawer,
    hasMargin,
    isCompactViewport,
    railShown,
    width: marginWidth,
  } = useMarginLayout({ collapsed, width });
  const resizePointer = useRef<
    { pointerId: number; startWidth: number; startX: number } | undefined
  >(undefined);
  const maxWidth = maxMarginWidth();
  const setClampedMarginWidth = (nextWidth: number) => {
    onWidthChange?.(clampMarginWidth(nextWidth));
  };
  // Each new showing of a compose opens the rail; collapsing it while that compose is on
  // screen keeps it collapsed. In the issue page's frame, a new reader request opens Details,
  // while a stored compose's return preserves the following's explicit reader close.
  const { grantComposeFocus, shownCompose } = useMargin();
  const handledCompose = useRef(shownCompose);
  useEffect(() => {
    if (shownCompose === handledCompose.current) return;
    handledCompose.current = shownCompose;
    if (shownCompose !== undefined && railShown) onCollapsedChange?.(false);
    if (shownCompose !== undefined && drawer !== undefined && !drawer.open)
      drawer.setOpen(true, shownCompose.source === "reader" ? "reader" : "automatic");
  }, [drawer, onCollapsedChange, railShown, shownCompose]);
  // In the drawer, a card the reader picks - a mark they pressed in a document, a link that names
  // a thread - is drawn in the margin, so a closed drawer opens for it as it does for a compose:
  // the card is what the reader asked to see. So is the card an address lands on beside its
  // document (`?mark=`, or an item at a pinned version), on the load that follows the link as on
  // a move: the drawer opens once per navigation, the first time the margin holds that card, and
  // a reader who closes it keeps it closed (`MarginDrawer.closedByReader`). Opening Details puts
  // the focus on its Close, so that card opens it only while the address's watch is live
  // (`addressActs`); see the module doc of `packages/design/src/components/focus-place.ts`. An
  // address that names a node of the issue's outline marks that item and is no pick: it lands on
  // the node, and Details stays as it was (R20). Every other page has no drawer, and nothing here
  // runs there.
  const pickedCard = model.selection.selectedItemId;
  const routeMarked = model.selection.routeMarkedItemId;
  const handledCard = useRef(pickedCard);
  const landedCard = model.selection.landedCard;
  const handledLanding = useRef<string | undefined>(undefined);
  useEffect(() => {
    const picked =
      pickedCard !== handledCard.current && pickedCard !== undefined && pickedCard !== routeMarked;
    const landed =
      landedCard !== handledLanding.current &&
      landedCard !== undefined &&
      addressActs.current?.signal.aborted !== true;
    handledCard.current = pickedCard;
    handledLanding.current = landedCard;
    if ((picked || landed) && drawer !== undefined && !drawer.open)
      drawer.setOpen(true, picked ? "reader" : "automatic");
  }, [addressActs, drawer, landedCard, pickedCard, routeMarked]);

  if (drawer !== undefined) {
    return (
      <DetailsDrawer
        drawer={drawer}
        model={model}
        onWidthChange={setClampedMarginWidth}
        width={marginWidth}
      />
    );
  }

  // A margin is a property of a document surface. On a route that has none - the Inbox, a
  // project, Settings, Agents - the desktop column takes no width at all, rather than spending
  // 384 px, a third of a 1280 px viewport, saying so in a sentence. The reader's own collapse
  // preference is untouched, so it returns as they left it on the next issue or document.
  // `routeHasMargin` is the one answer the shell reserves its gutter from too. A send the margin
  // had out when the reader left is the held-send store's, which keeps it for their return.
  if (!isCompactViewport && !hasMargin) {
    return null;
  }

  // Where the margin stands is CSS's, from the same `xl:` breakpoint the shell's `xl:flex` reads
  // (`web/src/app.tsx`): the desktop column, the rail, and the compact sheet that the wrapper's
  // `display: contents` hands to the shell. The browser applies those classes in the frame the
  // window crosses 1280 px, and `isCompactViewport` follows a task or two later, so the state
  // chooses what the margin holds - a column's controls, or a sheet's - and never where its box
  // goes. A route with no margin, and a margin collapsed to its rail, draw no column; the shell
  // pads the rail's gutter.
  return (
    <>
      {railShown ? (
        <aside
          aria-label="Collapsed margin"
          className={`fixed inset-y-0 right-0 z-popup hidden w-14 justify-center border-l p-2 xl:flex ${railBorder} ${railBg} ${railText}`}
          data-testid="margin-rail"
        >
          <Button
            aria-label="Show margin"
            className="min-h-11 min-w-11"
            iconOnly
            onClick={(event) => {
              armOnPress(event);
              if (model.composer !== undefined) {
                grantComposeFocus(model.composer.anchor.artifact);
              }
              onCollapsedChange?.(false);
            }}
            type="button"
            variant="ghost"
          >
            <span aria-hidden="true">‹</span>
          </Button>
        </aside>
      ) : null}
      <div
        className={`contents ${columnShown ? MARGIN_COLUMN_CLASS : "xl:hidden"}`}
        data-testid={isCompactViewport ? undefined : "desktop-margin-shell"}
        style={{ width: `${marginWidth}px` }}
      >
        <hr
          aria-controls="review-margin"
          aria-label="Resize margin"
          aria-orientation="vertical"
          aria-valuemax={maxWidth}
          aria-valuemin={MIN_MARGIN_WIDTH}
          aria-valuenow={marginWidth}
          className={`absolute top-0 -left-1 z-popup hidden h-full w-2 border-0 border-l cursor-col-resize focus-visible:outline-none focus-visible:ring-2 xl:block ${borderDefault} ${focusVisibleRing}`}
          onDoubleClick={() => setClampedMarginWidth(DEFAULT_MARGIN_WIDTH)}
          onKeyDown={(event) => {
            if (event.key !== "ArrowLeft" && event.key !== "ArrowRight") {
              return;
            }
            event.preventDefault();
            setClampedMarginWidth(
              marginWidth + (event.key === "ArrowLeft" ? MARGIN_WIDTH_STEP : -MARGIN_WIDTH_STEP)
            );
          }}
          onPointerCancel={(event) => {
            if (resizePointer.current?.pointerId === event.pointerId) {
              resizePointer.current = undefined;
            }
          }}
          onPointerDown={(event) => {
            if (event.button !== 0) {
              return;
            }
            event.preventDefault();
            event.currentTarget.setPointerCapture(event.pointerId);
            resizePointer.current = {
              pointerId: event.pointerId,
              startWidth: marginWidth,
              startX: event.clientX,
            };
          }}
          onPointerMove={(event) => {
            const pointer = resizePointer.current;
            if (pointer?.pointerId !== event.pointerId) {
              return;
            }
            setClampedMarginWidth(pointer.startWidth + pointer.startX - event.clientX);
          }}
          onPointerUp={(event) => {
            if (resizePointer.current?.pointerId !== event.pointerId) {
              return;
            }
            resizePointer.current = undefined;
            event.currentTarget.releasePointerCapture(event.pointerId);
          }}
          tabIndex={0}
        />
        <MarginSheet
          collapsed={railShown}
          onCollapse={
            isCompactViewport || onCollapsedChange === undefined
              ? undefined
              : () => onCollapsedChange(true)
          }
          model={model}
        />
      </div>
    </>
  );
}

/** The attribute a link in Details carries, or an element around it, where following that link
 *  leaves the phone's Details sheet open (`DetailsDrawer`'s `closeOnLink`): a history turn's time
 *  link, for one. Every other link followed inside the sheet closes it. */
export const KEEPS_DETAILS_ATTRIBUTE = "data-keeps-details";

/**
 * The new issue page's panel as a drawer, Details, which opens over the right of the page rather
 * than keeping a column of its own (R14, the prototype's `#details`), so
 * the page's own column is the window less the navigation rail. It keeps what the margin's
 * column had: the width the reader gave it, kept across loads, and the handle that resizes it,
 * at its leading edge; its collapse is the drawer closed, as every load opens it. It casts the
 * prototype's edge shadow at every width. Below the phone's width it is the phone's sheet, the
 * whole screen wide, and holds the focus while it is open as any sheet does; at 760 px and below
 * the prototype's shade covers the page under it, and a press on the shade closes it.
 *
 * Its head names it and closes it, in the words the page's root hands the shell
 * (`MarginDrawer.page`), and draws nothing before the root has; Escape closes it too. Under its
 * head it draws only what the page put in the margin's slot (`MarginSheet`'s `drawer`).
 */
function DetailsDrawer({
  drawer,
  model,
  onWidthChange,
  width,
}: {
  drawer: MarginDrawer;
  model: MarginSheetModel;
  onWidthChange: (width: number) => void;
  width: number;
}): ReactNode {
  const isPhoneViewport = useMediaQuery(PHONE_VIEWPORT_QUERY);
  const closeButton = useRef<HTMLButtonElement>(null);
  const box = useRef<HTMLElement | null>(null);
  const { open, page, setOpen } = drawer;
  useDetailsFocusKeeper(box, open);
  // The shell hands a new `setOpen` whenever its drawer changes - a new `page` among them - so
  // the effects below read the latest through these refs and run on `open` alone: a drawer that
  // stays open neither moves the focus nor records a new opener.
  const setOpenNow = useRef(setOpen);
  setOpenNow.current = setOpen;
  const pageNow = useRef(page);
  pageNow.current = page;
  // Base UI owns the phone sheet's focus trap, scroll lock and dismissal.
  const phoneOpen = open && isPhoneViewport;
  const content = useMarginContent(phoneOpen);
  const restorePhone = useMarginDialogReturn(
    phoneOpen,
    PHONE_VIEWPORT_QUERY,
    () => drawer.closedByReader() || model.readerNavigated()
  );
  // An open dialog masks every global binding, `Shift+M` among them, so the sheet binds its own
  // in the dialog's scope: it closes Details, as the global one does at every other width, while
  // Details is the innermost dialog the focus is in. A dialog over it - another layer, or a
  // thread's own dialog drawn inside it - holds the focus, and the key leaves Details open.
  useKeymap(
    DIALOG_SCOPE,
    open && isPhoneViewport
      ? [
          {
            // Closing Details gives the focus back to what opened it.
            effect: "moves the reader",
            id: "details.close",
            keys: "Shift+M",
            label: "Open or close Details",
            run: () => setOpenNow.current(false, "reader"),
            when: () => document.activeElement?.closest('[role="dialog"]') === content.popup,
          },
        ]
      : []
  );
  // From the phone's width up the drawer sits beside the page the reader keeps working in, so it
  // holds no focus of its own: opening it puts the focus on its Close - unless the page asked this
  // one open to leave the focus where it is (`MarginDrawerPage.takesLeaveFocus`), as the new
  // page's Details control does - and closing it - by Close, by Escape, or by the page's own
  // control - gives the focus back to where it was taken from when that focus is still in the
  // drawer or nowhere. Both happen in the commit that opens or closes it, so a focus the reader
  // moves the moment it has closed is never taken back.
  const opener = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => {
    // A request the open did not take - the phone's sheet takes the focus as a dialog - is
    // answered here, so that it leaves no later open the focus where it is.
    const leavesFocus = pageNow.current?.takesLeaveFocus() === true;
    if (!open || isPhoneViewport) return;
    // The drawer as it is now: the commit that closes it detaches the `aside`'s ref before this
    // effect's cleanup runs, so the cleanup cannot read `box`.
    const drawerBox = box.current;
    const active = document.activeElement;
    opener.current =
      active instanceof HTMLElement && active !== document.body && !drawerBox?.contains(active)
        ? active
        : null;
    if (!leavesFocus) closeButton.current?.focus({ preventScroll: true });
    // Escape closes the drawer before the page's own Escape does anything else: the press is the
    // drawer's alone. A field keeps its own Escape, which leaves the field, wherever it is -
    // inside the drawer or beside it. So does a layer over the drawer or inside it: an open
    // dialog - the navigation's sheet, the list of keys - closes on its own Escape and leaves the
    // drawer open under it, with the focus on the dialog itself (its first frame), on its field,
    // or gone to the page (a press on the list's text), and a menu open in the drawer closes
    // before the drawer does, since Escape closes the innermost layer.
    const closeOnEscape = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented) return;
      const target = event.target;
      const field =
        target instanceof HTMLElement &&
        (target.isContentEditable ||
          target.tagName === "SELECT" ||
          target.tagName === "TEXTAREA" ||
          (target instanceof HTMLInputElement &&
            !["button", "checkbox", "radio", "reset", "submit"].includes(target.type)));
      if (field) return;
      if (target instanceof Element && target.closest('[role="dialog"]') !== null) return;
      if (dialogOpen()) return;
      if (box.current?.querySelector('[role="menu"]') != null) return;
      event.preventDefault();
      setOpenNow.current(false, "reader");
    };
    document.addEventListener("keydown", closeOnEscape);
    return () => {
      document.removeEventListener("keydown", closeOnEscape);
      const focus = document.activeElement;
      const lost = focus === null || focus === document.body || drawerBox?.contains(focus) === true;
      if (lost && opener.current?.isConnected === true) {
        opener.current.focus({ preventScroll: true });
      }
    };
  }, [box, isPhoneViewport, open]);
  // On a phone the sheet covers the whole page, so a link followed inside it - a pin, an entry
  // of the history, a file - would land under it: the sheet closes as the link is followed. A
  // link that carries `KEEPS_DETAILS_ATTRIBUTE`, or stands inside an element that does, leaves
  // it open. The listener is the DOM's own, in the capture phase, because a panel the page draws
  // into the drawer through a portal is outside the drawer's React tree, and a React handler here
  // never sees its clicks.
  useEffect(() => {
    const surface = content.popup ?? box.current;
    if (surface === null || !open || !isPhoneViewport) return;
    const closeOnLink = (event: MouseEvent) => {
      if (!(event.target instanceof Element)) return;
      const link = event.target.closest("a[href]");
      if (
        link !== null &&
        !link.hasAttribute("download") &&
        link.getAttribute("target") === null &&
        link.closest(`[${KEEPS_DETAILS_ATTRIBUTE}]`) === null
      ) {
        setOpenNow.current(false, "reader");
      }
    };
    surface.addEventListener("click", closeOnLink, true);
    return () => surface.removeEventListener("click", closeOnLink, true);
  }, [content.popup, isPhoneViewport, open]);
  useEffect(() => {
    const popup = content.popup;
    const drawerBox = box.current;
    if (popup === null || drawerBox === null || !open || !isPhoneViewport) return;
    const forwardRowRequest = (event: Event) => {
      if (event.target === popup && event instanceof CustomEvent) {
        drawerBox.dispatchEvent(new CustomEvent(event.type, { detail: event.detail }));
      }
    };
    popup.addEventListener(DETAILS_ROW_REQUEST_EVENT, forwardRowRequest);
    return () => popup.removeEventListener(DETAILS_ROW_REQUEST_EVENT, forwardRowRequest);
  }, [content.popup, isPhoneViewport, open]);

  return (
    <Dialog
      open={phoneOpen}
      modal={isPhoneViewport}
      onOpenChange={(next) => {
        if (!next) setOpenNow.current(false, "reader");
      }}
      restoreFocusTo={restorePhone}
    >
      <OverlayModalProvider modal={open}>
        {createPortal(
          <aside
            aria-label={page?.words.details}
            className={`relative flex h-dvh max-w-full flex-col border-l shadow-[var(--shadow-popup)] bg-surface border-border text-text ${
              isPhoneViewport ? "w-full" : ""
            }`}
            data-testid="desktop-margin-shell"
            {...(phoneOpen ? {} : { [DETAILS_ATTRIBUTE]: "" })}
            {...{ [NO_HOVER_PREVIEW_ATTRIBUTE]: "" }}
            hidden={!open}
            tabIndex={phoneOpen ? -1 : undefined}
            ref={(element) => {
              box.current = element;
            }}
            style={isPhoneViewport ? undefined : { width: `${width}px` }}
          >
            {isPhoneViewport ? null : (
              <DetailsResizeHandle onWidthChange={onWidthChange} width={width} />
            )}
            {page === undefined ? null : (
              <div className="flex shrink-0 items-center gap-2 border-b border-border px-4 py-3">
                <h2 className="flex-1 type-body font-semibold" {...page.chrome}>
                  {page.words.details}
                </h2>
                <Button
                  className="rounded-control border-border-strong bg-surface text-text-muted"
                  data-testid="details-close"
                  onClick={() => setOpen(false, "reader")}
                  ref={closeButton}
                  type="button"
                  {...page.chrome}
                >
                  {page.words.close}
                </Button>
              </div>
            )}
            <MarginSheet drawer model={model} />
          </aside>,
          content.container
        )}
        <div
          className={`fixed inset-y-0 right-0 z-modal max-w-full ${isPhoneViewport ? "w-full" : ""}`}
          hidden={!open || content.inDialog}
          ref={content.ordinaryRef}
        />
        {phoneOpen ? (
          <DialogPopup
            aria-label={page?.words.details}
            backdrop={{
              tone: "light",
              className: "hidden max-[761px]:block",
              testId: "details-shade",
            }}
            className="w-full gap-0! border-0! p-0!"
            {...{ [DETAILS_ATTRIBUTE]: "" }}
            initialFocus={() => {
              const close = closeButton.current;
              if (
                close?.isConnected &&
                box.current?.hidden === false &&
                window.matchMedia(PHONE_VIEWPORT_QUERY).matches
              ) {
                close.focus({ preventScroll: true });
              }
              return false;
            }}
            placement="right"
            panelMarker={false}
            ref={content.popupRef}
            render={<aside />}
          >
            <MarginPhoneThread drawer model={model} />
          </DialogPopup>
        ) : null}
      </OverlayModalProvider>
    </Dialog>
  );
}

/**
 * Details' resize handle: dragged, pressed with the arrow keys, or double-pressed back to the
 * default width, as the margin column's own handle is. It is fixed to the screen at the drawer's
 * leading edge, four pixels of it over the page to its left, so it is grabbable however far the
 * page under the drawer is scrolled.
 */
function DetailsResizeHandle({
  onWidthChange,
  width,
}: {
  onWidthChange: (width: number) => void;
  width: number;
}): ReactNode {
  const resizePointer = useRef<
    { pointerId: number; startWidth: number; startX: number } | undefined
  >(undefined);
  return (
    <hr
      aria-controls="review-margin"
      aria-label="Resize margin"
      aria-orientation="vertical"
      aria-valuemax={maxMarginWidth()}
      aria-valuemin={MIN_MARGIN_WIDTH}
      aria-valuenow={width}
      className={`fixed top-0 z-popup-modal h-dvh w-2 border-0 border-l cursor-col-resize focus-visible:outline-none focus-visible:ring-2 ${borderDefault} ${focusVisibleRing}`}
      style={{ right: `${width - SPACE_SCALE[1]}px` }}
      onDoubleClick={() => onWidthChange(DEFAULT_MARGIN_WIDTH)}
      onKeyDown={(event) => {
        if (event.key !== "ArrowLeft" && event.key !== "ArrowRight") {
          return;
        }
        event.preventDefault();
        onWidthChange(width + (event.key === "ArrowLeft" ? MARGIN_WIDTH_STEP : -MARGIN_WIDTH_STEP));
      }}
      onPointerCancel={(event) => {
        if (resizePointer.current?.pointerId === event.pointerId) {
          resizePointer.current = undefined;
        }
      }}
      onPointerDown={(event) => {
        if (event.button !== 0) {
          return;
        }
        event.preventDefault();
        event.currentTarget.setPointerCapture(event.pointerId);
        resizePointer.current = {
          pointerId: event.pointerId,
          startWidth: width,
          startX: event.clientX,
        };
      }}
      onPointerMove={(event) => {
        const pointer = resizePointer.current;
        if (pointer?.pointerId !== event.pointerId) {
          return;
        }
        onWidthChange(pointer.startWidth + pointer.startX - event.clientX);
      }}
      onPointerUp={(event) => {
        if (resizePointer.current?.pointerId !== event.pointerId) {
          return;
        }
        resizePointer.current = undefined;
        event.currentTarget.releasePointerCapture(event.pointerId);
      }}
      tabIndex={0}
    />
  );
}
