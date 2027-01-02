import { IconButton, PaletteScope, TextButton, TooltipsOff } from "@legion/design/ui";
import {
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";
import { useLocation } from "react-router-dom";

import { armOnPress } from "../../components/focus-place";
import { abortOnReaderAct } from "../../components/reader-acts";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { DIALOG_SCOPE, useKeymap } from "../../hooks/keymap";
import { useCloseOnLink } from "../../hooks/useCloseOnLink";
import { useColumnSide } from "../../hooks/useColumnEdges";
import { dialogOpen, PHONE_VIEWPORT_QUERY, useDialog, useMediaQuery } from "../../hooks/useDialog";
import { NO_HOVER_PREVIEW_ATTRIBUTE } from "../../lib/ref-preview-card";
import { detailsBackdrop25, pagePaperBg } from "../../theme/classes";
import {
  borderDefault,
  focusVisibleRing,
  pageInkText,
  pageLineBorder,
  railBg,
  railBorder,
  railHoverBg,
  railText,
} from "../../theme/shell-classes";
import {
  DETAILS_ATTRIBUTE,
  DETAILS_KEY,
  DOCKED_DRAWER_HEIGHT,
  DOCKED_DRAWER_QUERY,
  type MarginDrawer,
  takeOpeningControl,
} from "../issue-page/margin-slot";
import { useDetailsFocusKeeper } from "./details-focus-keeper";
import { MarginSheet, type MarginSheetModel } from "./MarginSheet";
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
  // biome-ignore lint/correctness/useExhaustiveDependencies: the address (`key`) is the trigger: each address starts a watch of the reader's acts of its own, and the watch reads nothing of it
  useLayoutEffect(() => {
    if (given !== undefined) return;
    const acts = abortOnReaderAct();
    own.current = acts;
    return () => acts.abort();
  }, [given, key]);
  const model = useMarginSheet(addressActs);
  const {
    columnShown,
    draws,
    drawer,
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
  const { grantComposeFocus, shownCompose } = useMargin();
  const handledCompose = useRef(shownCompose);
  useEffect(() => {
    if (shownCompose === handledCompose.current) return;
    handledCompose.current = shownCompose;
    if (shownCompose !== undefined && railShown) onCollapsedChange?.(false);
    if (shownCompose !== undefined && drawer !== undefined && !drawer.open)
      drawer.setOpen(true, shownCompose.source === "reader" ? "reader" : "automatic");
  }, [drawer, onCollapsedChange, railShown, shownCompose]);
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

  if (!draws) {
    return null;
  }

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
                grantComposeFocus(model.composer.artifact);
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
          // biome-ignore lint/plugin/literal-style: this layer is the page's own, below every design layer: the handle lies over the edge of the margin's content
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
              <IconButton
                icon="chevron-right"
                label="Hide margin"
                onClick={() => onCollapsedChange(true)}
              />
            )
          }
          model={model}
        />
      </div>
    </>
  );
}

// biome-ignore lint/plugin/literal-style: this layer is the page's own, below every design layer: the Details panel lies over the page and under menus and notices
const OVER_THE_PAGE =
  "fixed inset-y-0 right-0 z-40 min-[768px]:top-[var(--issue-identity-height,0px)] shadow-[-12px_0_30px_var(--color-margin-shadow)]";

function appendSilently(place: Element, holder: HTMLElement): void {
  const silence = (event: Event) => {
    if (event.target instanceof Node && holder.contains(event.target)) {
      event.stopImmediatePropagation();
    }
  };
  window.addEventListener("blur", silence, true);
  window.addEventListener("focusout", silence, true);
  try {
    place.append(holder);
  } finally {
    window.removeEventListener("blur", silence, true);
    window.removeEventListener("focusout", silence, true);
  }
}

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
  const wide = useMediaQuery(DOCKED_DRAWER_QUERY);
  const closeButton = useRef<HTMLButtonElement>(null);
  const box = useRef<HTMLElement | null>(null);
  const { open, page, setOpen } = drawer;
  const dock = wide && !isPhoneViewport ? (page?.dock ?? null) : null;
  const docked = dock !== null;
  const home = useRef<HTMLSpanElement>(null);
  const [holder] = useState(() => {
    const element = document.createElement("div");
    element.className = "contents";
    return element;
  });
  useLayoutEffect(() => {
    const place = dock ?? home.current;
    if (place === null || holder.parentElement === place) return;
    if (holder.isConnected && place.isConnected && typeof place.moveBefore === "function") {
      place.moveBefore(holder, null);
      return;
    }
    const focused = document.activeElement;
    const kept = focused instanceof HTMLElement && holder.contains(focused) ? focused : null;
    const field =
      kept instanceof HTMLTextAreaElement || kept instanceof HTMLInputElement ? kept : null;
    const start = field?.selectionStart ?? null;
    const end = field?.selectionEnd ?? null;
    appendSilently(place, holder);
    if (kept === null) return;
    kept.focus({ preventScroll: true });
    if (field !== null && start !== null && end !== null) field.setSelectionRange(start, end);
  }, [dock, holder]);
  useDetailsFocusKeeper(box, open);
  useColumnSide(box, open && !isPhoneViewport);
  const dockedNow = useRef(docked);
  dockedNow.current = docked;
  const setOpenNow = useRef(setOpen);
  setOpenNow.current = setOpen;
  const pageNow = useRef(page);
  pageNow.current = page;
  const openedByCallNow = useRef(drawer.openedByCall);
  openedByCallNow.current = drawer.openedByCall;
  const phoneOpen = open && isPhoneViewport;
  const restorePhone = useMarginDialogReturn(
    phoneOpen,
    PHONE_VIEWPORT_QUERY,
    () => drawer.closedByReader() || model.readerNavigated()
  );
  const sheet = useDialog<HTMLElement>({
    initialFocusRef: closeButton,
    onClose: () => setOpenNow.current(false, "reader"),
    open: phoneOpen,
    restoreFocusTo: restorePhone,
  });
  useKeymap(
    DIALOG_SCOPE,
    open && isPhoneViewport
      ? [
          {
            effect: "moves the reader",
            id: "details.close",
            keys: DETAILS_KEY,
            label: "Open or close Details",
            run: () => setOpenNow.current(false, "reader"),
            when: () => document.activeElement?.closest('[role="dialog"]') === box.current,
          },
        ]
      : []
  );
  const opener = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => {
    const leavesFocus = pageNow.current?.takesLeaveFocus() === true;
    const openingControl = takeOpeningControl(pageNow.current);
    if (!open || isPhoneViewport) return;
    const drawerBox = box.current;
    const active = document.activeElement;
    opener.current =
      openingControl ??
      (active instanceof HTMLElement && active !== document.body && !drawerBox?.contains(active)
        ? active
        : null);
    if (!leavesFocus && openedByCallNow.current !== false) {
      closeButton.current?.focus({ preventScroll: true });
    }
    const closeOnEscape = (event: KeyboardEvent) => {
      if (inputMethodKey(event)) return;
      if (event.key !== "Escape" || event.defaultPrevented) return;
      const target = event.target;
      if (dockedNow.current && !(target instanceof Node && box.current?.contains(target) === true))
        return;
      const field =
        target instanceof HTMLElement &&
        (target.isContentEditable ||
          target.tagName === "SELECT" ||
          target.matches('[role="combobox"]') ||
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
      if (!lost) return;
      const back =
        opener.current === null
          ? document.querySelector<HTMLElement>(`button[${DETAILS_ATTRIBUTE}]`)
          : opener.current.isConnected
            ? opener.current
            : null;
      back?.focus({ preventScroll: true });
    };
  }, [isPhoneViewport, open]);
  useCloseOnLink(box, phoneOpen, () => setOpen(false, "reader"));

  return (
    <>
      {open && !docked ? (
        <div
          aria-hidden="true"
          // biome-ignore lint/plugin/literal-style: this layer is the page's own, below every design layer: the shade lies over the page and under the Details panel
          className={`fixed inset-0 z-40 hidden ${detailsBackdrop25} max-[761px]:block`}
          data-testid="details-shade"
          onClick={() => setOpen(false, "reader")}
        />
      ) : null}
      <span className="contents" ref={home} />
      {createPortal(
        // biome-ignore lint/a11y/useAriaPropsSupportedByRole: aria-modal only applies while the phone's sheet is an open dialog
        <aside
          aria-label={page?.words.details}
          aria-modal={open && isPhoneViewport ? true : undefined}
          className={`flex max-w-full flex-col border-l ${pagePaperBg} ${pageLineBorder} ${pageInkText} ${
            docked ? "sticky top-[var(--issue-identity-height,0px)] shrink-0" : OVER_THE_PAGE
          } ${isPhoneViewport ? "w-full" : ""}`}
          data-docked={docked ? "" : undefined}
          data-testid="desktop-margin-shell"
          {...{ [DETAILS_ATTRIBUTE]: "", [NO_HOVER_PREVIEW_ATTRIBUTE]: "" }}
          hidden={!open}
          ref={(element) => {
            box.current = element;
            sheet.containerRef.current = element;
          }}
          role={isPhoneViewport ? "dialog" : undefined}
          style={
            isPhoneViewport
              ? undefined
              : docked
                ? { height: DOCKED_DRAWER_HEIGHT, width: `${width}px` }
                : { width: `${width}px` }
          }
          tabIndex={isPhoneViewport ? -1 : undefined}
        >
          {isPhoneViewport ? null : (
            <DetailsResizeHandle docked={docked} onWidthChange={onWidthChange} width={width} />
          )}
          {page === undefined ? null : (
            <div
              className={`flex shrink-0 items-center gap-2 border-b px-4 py-3 ${pageLineBorder}`}
            >
              <h2 className="flex-1 text-sm font-semibold" {...page.chrome}>
                {page.words.details}
              </h2>
              <PaletteScope name="page">
                <div className="flex shrink-0">
                  <TooltipsOff>
                    <TextButton
                      data-testid="details-close"
                      onClick={() => setOpen(false, "reader")}
                      ref={closeButton}
                      {...page.chrome}
                    >
                      {page.words.close}
                    </TextButton>
                  </TooltipsOff>
                </div>
              </PaletteScope>
            </div>
          )}
          <MarginSheet drawer model={model} />
        </aside>,
        holder
      )}
    </>
  );
}

function DetailsResizeHandle({
  docked,
  onWidthChange,
  width,
}: {
  docked: boolean;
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
      className={`${docked ? "absolute top-0 -left-1 h-full" : "fixed inset-y-0 h-auto min-[768px]:top-[var(--issue-identity-height,0px)]"} w-2 border-0 border-l cursor-col-resize focus-visible:outline-none focus-visible:ring-2 ${borderDefault} ${focusVisibleRing}`}
      style={docked ? undefined : { right: `${width - 4}px` }}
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
