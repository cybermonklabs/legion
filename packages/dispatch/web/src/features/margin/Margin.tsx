import { type ReactNode, type RefObject, useEffect, useLayoutEffect, useRef } from "react";
import { useLocation } from "react-router-dom";

import { armOnPress } from "../../components/focus-place";
import { abortOnReaderAct } from "../../components/reader-acts";
import { detailsBackdrop25, pageHairBorder, pagePaperBg } from "../../theme/classes";
import {
  borderDefault,
  focusVisibleRing,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  railBg,
  railBorder,
  railHoverBg,
  railText,
} from "../../theme/shell-classes";
import { DETAILS_ATTRIBUTE, type MarginDrawer } from "../issue-page/margin-slot";
import { NO_HOVER_PREVIEW_ATTRIBUTE } from "../refs/ref-preview-card";
import { DIALOG_SCOPE, useKeymap } from "../shell/keymap";
import { dialogOpen, useDialog, useMediaQuery } from "../shell/useDialog";
import { useDetailsFocusKeeper } from "./details-focus-keeper";
import { DETAILS_SHEET_QUERY } from "./details-sheet-query";
import { MarginSheet, type MarginSheetModel } from "./MarginSheet";
import { useMargin } from "./margin-context";
import {
  clampMarginWidth,
  DEFAULT_MARGIN_WIDTH,
  MARGIN_WIDTH_STEP,
  MIN_MARGIN_WIDTH,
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
    maxWidth,
    railShown,
    width: marginWidth,
  } = useMarginLayout({ collapsed, width });
  const resizePointer = useRef<
    { pointerId: number; startWidth: number; startX: number } | undefined
  >(undefined);
  const setClampedMarginWidth = (nextWidth: number) => {
    onWidthChange?.(clampMarginWidth(nextWidth, maxWidth));
  };
  // Each new showing of a compose opens the rail; collapsing it while that compose is on
  // screen keeps it collapsed. In the issue page's frame, a new reader request opens Details,
  // while a stored compose's return preserves the following's explicit reader close.
  const { focusRequest, grantComposeFocus, shownCompose } = useMargin();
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
  // (`addressActs`); see the module doc of `components/focus-place.ts`. An address that names a
  // node of the issue's outline marks that item and is no pick: it lands on the node, and Details
  // stays as it was (R20). A press on the mark of the card already selected picks that card again
  // with no change of selection, so the press itself is read: a newer press than this margin has
  // seen, which the margin has resolved to that selected card (`selection.focus`). So a press on
  // the card the reader closed Details on opens it again. Keep the last resolved sequence while
  // its card is absent, as when a document is hidden and reports its layout again: the card's
  // return must not replay that press.
  // A press present when this margin mounted, a press on a mark with no card, and a press that
  // selects another card are not read as such: the last opens Details through its change of
  // selection, once. The provider's last request initializes the sequence even if its card is
  // absent when the margin mounts, so a remount cannot replay that request either.
  // Every other page has no drawer, and nothing here runs there.
  const pickedCard = model.selection.selectedItemId;
  const routeMarked = model.selection.routeMarkedItemId;
  const handledCard = useRef(pickedCard);
  const pressedCard = model.selection.focus?.itemId;
  const press = model.selection.focus?.seq;
  const handledPress = useRef(focusRequest?.seq);
  const landedCard = model.selection.landedCard;
  const handledLanding = useRef<string | undefined>(undefined);
  useEffect(() => {
    const picked =
      pickedCard !== handledCard.current && pickedCard !== undefined && pickedCard !== routeMarked;
    const freshPress = press !== undefined && press > (handledPress.current ?? 0);
    const pickedAgain = freshPress && pressedCard !== undefined && pressedCard === pickedCard;
    const landed =
      landedCard !== handledLanding.current &&
      landedCard !== undefined &&
      addressActs.current?.signal.aborted !== true;
    handledCard.current = pickedCard;
    if (freshPress) handledPress.current = press;
    handledLanding.current = landedCard;
    if ((picked || pickedAgain || landed) && drawer !== undefined && !drawer.open)
      drawer.setOpen(true, picked || pickedAgain ? "reader" : "automatic");
  }, [addressActs, drawer, landedCard, pickedCard, press, pressedCard, routeMarked]);

  if (drawer !== undefined) {
    return (
      <DetailsDrawer
        drawer={drawer}
        maxWidth={maxWidth}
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
          className={`fixed inset-y-0 right-0 z-10 hidden w-14 justify-center border-l p-2 xl:flex ${railBorder} ${railBg} ${railText}`}
          data-testid="margin-rail"
        >
          <button
            aria-label="Show margin"
            className={`min-h-11 min-w-11 rounded-lg text-sm font-medium ${railHoverBg}`}
            onClick={(event) => {
              armOnPress(event);
              if (model.composer !== undefined) {
                grantComposeFocus(model.composer.anchor.artifact);
              }
              onCollapsedChange?.(false);
            }}
            type="button"
          >
            <span aria-hidden="true">‹</span>
          </button>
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
          className={`absolute top-0 -left-1 z-20 hidden h-full w-2 border-0 border-l cursor-col-resize focus-visible:outline-none focus-visible:ring-2 xl:block ${borderDefault} ${focusVisibleRing}`}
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
          desktopControl={
            isCompactViewport || onCollapsedChange === undefined ? undefined : (
              <button
                aria-label="Hide margin"
                className={`min-h-11 min-w-11 rounded-lg text-sm font-medium ${railHoverBg}`}
                onClick={() => onCollapsedChange(true)}
                type="button"
              >
                <span aria-hidden="true">›</span>
              </button>
            )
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
 * Details opens to the right of the new issue page's column above 761 px. The shell gives
 * `main` a right margin equal to the drawer's width. The reader can resize it from its leading
 * edge, and the width preference survives reloads. The shell starts the drawer closed on a fresh
 * load. At 761 px and below, Details is a full-screen sheet that holds focus while open.
 * The shade covers the page, and pressing it closes the sheet.
 *
 * Its head names it and closes it, in the words the page's root hands the shell
 * (`MarginDrawer.page`), and draws nothing before the root has; Escape closes it too. Under its
 * head it draws only what the page put in the margin's slot (`MarginSheet`'s `drawer`).
 */
function DetailsDrawer({
  drawer,
  maxWidth,
  model,
  onWidthChange,
  width,
}: {
  drawer: MarginDrawer;
  maxWidth: number;
  model: MarginSheetModel;
  onWidthChange: (width: number) => void;
  width: number;
}): ReactNode {
  const isPhoneViewport = useMediaQuery(DETAILS_SHEET_QUERY);
  const closeButton = useRef<HTMLButtonElement>(null);
  const box = useRef<HTMLElement | null>(null);
  const { open, page, setOpen } = drawer;
  useDetailsFocusKeeper(box, open);
  // The shell hands a new `setOpen` whenever its drawer changes - a new `page` among them - so
  // the effects below read the latest `setOpen` through a ref and run on `open` alone: a drawer
  // that stays open neither moves the focus nor records a new opener.
  const setOpenNow = useRef(setOpen);
  setOpenNow.current = setOpen;
  // The phone's sheet covers the page, so it is a dialog: the focus stays inside it, the page
  // under it does not scroll, and Escape closes it and gives the focus back (`useDialog`).
  const phoneOpen = open && isPhoneViewport;
  const restorePhone = useMarginDialogReturn(
    phoneOpen,
    DETAILS_SHEET_QUERY,
    () => drawer.closedByReader() || model.readerNavigated()
  );
  const sheet = useDialog<HTMLElement>({
    initialFocusRef: closeButton,
    onClose: () => setOpenNow.current(false, "reader"),
    open: phoneOpen,
    restoreFocusTo: restorePhone,
  });
  // An open dialog masks global bindings, so the phone's sheet binds its own `Shift+M` in the
  // dialog's scope. It closes Details only while Details is the innermost dialog the focus is in.
  // A dialog over it - another layer, or a thread's own dialog drawn inside it - holds the focus,
  // and the key leaves Details open.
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
            when: () => document.activeElement?.closest('[role="dialog"]') === box.current,
          },
        ]
      : []
  );
  // Above the phone's width the drawer stands beside the page without trapping the focus.
  // Opening it puts the focus on its Close. Close, Escape and the page's own control return lost
  // focus in the closing commit if the opener is still connected. A redrawn opener can take
  // focus by id after that commit, but never after the reader moves focus elsewhere.
  const redrawnOpener = useRef<{ id: string; drawerBox: HTMLElement | null } | null>(null);
  useLayoutEffect(() => {
    if (open) redrawnOpener.current = null;
    if (!open || isPhoneViewport) return;
    // The drawer as it is now: the commit that closes it detaches the `aside`'s ref before this
    // effect's cleanup runs, so the cleanup cannot read `box`.
    const drawerBox = box.current;
    const active = document.activeElement;
    const opener =
      active instanceof HTMLElement && active !== document.body && !drawerBox?.contains(active)
        ? active
        : null;
    const openerId = opener?.id;
    closeButton.current?.focus({ preventScroll: true });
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
      if (!detailsFocusLost(drawerBox)) return;
      if (opener?.isConnected === true) {
        opener.focus({ preventScroll: true });
      } else if (openerId) {
        redrawnOpener.current = { id: openerId, drawerBox };
      }
    };
  }, [isPhoneViewport, open]);
  // Only a committed close can start the wait. Reopening or unmounting cancels it.
  useLayoutEffect(() => {
    if (open) return;
    const pending = redrawnOpener.current;
    redrawnOpener.current = null;
    if (pending !== null) return waitForRedrawnOpener(pending.id, pending.drawerBox);
  }, [open]);
  // On a phone the sheet covers the whole page, so a link followed inside it - a pin, an entry
  // of the history, a file - would land under it: the sheet closes as the link is followed. A
  // link that carries `KEEPS_DETAILS_ATTRIBUTE`, or stands inside an element that does, leaves
  // it open. The listener is the DOM's own, in the capture phase, because a panel the page draws
  // into the drawer through a portal is outside the drawer's React tree, and a React handler here
  // never sees its clicks.
  useEffect(() => {
    const drawerBox = box.current;
    if (drawerBox === null || !open || !isPhoneViewport) return;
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
    drawerBox.addEventListener("click", closeOnLink, true);
    return () => drawerBox.removeEventListener("click", closeOnLink, true);
  }, [isPhoneViewport, open]);

  return (
    <>
      {open && isPhoneViewport ? (
        <div
          aria-hidden="true"
          className={`fixed inset-0 z-40 ${detailsBackdrop25}`}
          data-testid="details-shade"
          onClick={() => setOpen(false, "reader")}
        />
      ) : null}
      {/* biome-ignore lint/a11y/useAriaPropsSupportedByRole: aria-modal only applies while the phone's sheet is an open dialog */}
      <aside
        aria-label={page?.words.details}
        aria-modal={open && isPhoneViewport ? true : undefined}
        className={`fixed inset-y-0 right-0 z-40 flex max-w-full flex-col border-l shadow-[-12px_0_30px_var(--color-margin-shadow)] ${pagePaperBg} ${pageLineBorder} ${pageInkText} ${
          isPhoneViewport ? "w-full" : ""
        }`}
        data-testid="desktop-margin-shell"
        {...{ [DETAILS_ATTRIBUTE]: "", [NO_HOVER_PREVIEW_ATTRIBUTE]: "" }}
        hidden={!open}
        ref={(element) => {
          box.current = element;
          sheet.containerRef.current = element;
        }}
        role={isPhoneViewport ? "dialog" : undefined}
        style={isPhoneViewport ? undefined : { width: `${width}px` }}
        // On the phone the sheet is a modal dialog, so a press on its text keeps the focus in it:
        // with no focusable box there the press moves the focus to the body, and the sheet's own
        // `Shift+M` above, which acts only while the focus is inside, no longer closes it.
        tabIndex={isPhoneViewport ? -1 : undefined}
      >
        {isPhoneViewport ? null : (
          <DetailsResizeHandle maxWidth={maxWidth} onWidthChange={onWidthChange} width={width} />
        )}
        {page === undefined ? null : (
          <div
            className={`flex shrink-0 items-center gap-2 border-b px-4 pt-3.5 pb-2.5 ${pageLineBorder}`}
          >
            <h2 className="flex-1 text-sm font-semibold" {...page.chrome}>
              {page.words.details}
            </h2>
            <button
              className={`rounded-[7px] border px-3 py-[3px] text-sm font-medium ${pageHairBorder} ${pagePaperBg} ${pageMutedText} ${focusVisibleRing}`}
              data-testid="details-close"
              onClick={() => setOpen(false, "reader")}
              ref={closeButton}
              type="button"
              {...page.chrome}
            >
              {page.words.close}
            </button>
          </div>
        )}
        <MarginSheet drawer model={model} />
      </aside>
    </>
  );
}

function detailsFocusLost(drawerBox: HTMLElement | null): boolean {
  const focus = document.activeElement;
  return focus === null || focus === document.body || drawerBox?.contains(focus) === true;
}

function waitForRedrawnOpener(id: string, drawerBox: HTMLElement | null): () => void {
  // Closing widens the frame after the closing commit. Its ResizeObserver delivers after the
  // first frame's animation callbacks and the frame's store redraws the controls synchronously,
  // so the second frame can find the opener even if the first cannot.
  let framesLeft = 2;
  let frame: number | undefined;
  const cancel = () => {
    if (frame !== undefined) cancelAnimationFrame(frame);
    document.removeEventListener("focusin", cancel, true);
  };
  const restore = () => {
    const lost = detailsFocusLost(drawerBox);
    const replacement = lost ? document.getElementById(id) : null;
    if (lost && replacement === null && framesLeft > 0) {
      framesLeft -= 1;
      frame = requestAnimationFrame(restore);
    } else {
      cancel();
      replacement?.focus({ preventScroll: true });
    }
  };
  document.addEventListener("focusin", cancel, true);
  restore();
  return cancel;
}

/**
 * Details' resize handle: dragged, pressed with the arrow keys, or double-pressed back to the
 * default width, as the margin column's own handle is. It is fixed to the screen at the drawer's
 * leading edge, with four pixels over the column to its left. It stays within reach as the
 * column scrolls.
 */
function DetailsResizeHandle({
  maxWidth,
  onWidthChange,
  width,
}: {
  maxWidth: number;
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
      aria-valuemax={maxWidth}
      aria-valuemin={MIN_MARGIN_WIDTH}
      aria-valuenow={width}
      className={`fixed top-0 z-50 h-dvh w-2 border-0 border-l cursor-col-resize focus-visible:outline-none focus-visible:ring-2 ${borderDefault} ${focusVisibleRing}`}
      style={{ right: `${width - 4}px` }}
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
