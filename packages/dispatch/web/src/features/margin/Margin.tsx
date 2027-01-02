import { Button, IconButton, PaletteScope } from "@legion/design/ui";
import {
  type CSSProperties,
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useRef,
} from "react";
import { useLocation } from "react-router-dom";

import { armOnPress } from "../../components/focus-place";
import { ResizeHandle } from "../../components/ResizeHandle";
import { abortOnReaderAct } from "../../components/reader-acts";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { DIALOG_SCOPE, useKeymap } from "../../hooks/keymap";
import { useCloseOnLink } from "../../hooks/useCloseOnLink";
import { useColumnSide } from "../../hooks/useColumnEdges";
import { dialogOpen, PHONE_VIEWPORT_QUERY, useDialog, useMediaQuery } from "../../hooks/useDialog";
import { NO_HOVER_PREVIEW_ATTRIBUTE } from "../../lib/ref-preview-card";
import { detailsBackdrop25, pagePaperBg } from "../../theme/classes";
import {
  pageInkText,
  pageLineBorder,
  railBg,
  railBorder,
  railText,
} from "../../theme/shell-classes";
import { DETAILS_ATTRIBUTE, type MarginDrawer } from "../issue-page/margin-slot";
import { useDetailsFocusKeeper } from "./details-focus-keeper";
import { MarginSheet, type MarginSheetModel } from "./MarginSheet";
import { useMargin } from "./margin-context";
import {
  clampMarginWidth,
  DEFAULT_MARGIN_WIDTH,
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

function MarginEdge({
  className,
  onWidthChange,
  style,
  width,
}: {
  className: string;
  onWidthChange(width: number): void;
  style?: CSSProperties;
  width: number;
}): ReactNode {
  return (
    <ResizeHandle
      className={className}
      controls="review-margin"
      label="Resize margin"
      max={maxMarginWidth()}
      min={MIN_MARGIN_WIDTH}
      onReset={() => onWidthChange(DEFAULT_MARGIN_WIDTH)}
      onResize={onWidthChange}
      reversed
      style={style}
      value={width}
    />
  );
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
          <div className="contents [&>button]:static [&>button]:before:absolute [&>button]:before:inset-0 [&>button]:before:translate-none">
            <PaletteScope name="rail">
              <IconButton
                icon="chevron-left"
                label="Show margin"
                onClick={(event) => {
                  armOnPress(event);
                  if (model.composer !== undefined) {
                    grantComposeFocus(model.composer.artifact);
                  }
                  onCollapsedChange?.(false);
                }}
              />
            </PaletteScope>
          </div>
        </aside>
      ) : null}
      <div
        className={`contents ${columnShown ? MARGIN_COLUMN_CLASS : "xl:hidden"}`}
        data-testid={isCompactViewport ? undefined : "desktop-margin-shell"}
        style={{ width: `${marginWidth}px` }}
      >
        <MarginEdge
          // biome-ignore lint/plugin/literal-style: this layer is the page's own, below every design layer: the handle lies over the edge of the margin's content
          className="absolute top-0 -left-1 z-20 hidden h-full w-2 xl:block"
          onWidthChange={setClampedMarginWidth}
          width={marginWidth}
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
  useColumnSide(box, open && !isPhoneViewport);
  const setOpenNow = useRef(setOpen);
  setOpenNow.current = setOpen;
  const pageNow = useRef(page);
  pageNow.current = page;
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
            keys: "Shift+M",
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
    if (!open || isPhoneViewport) return;
    const drawerBox = box.current;
    const active = document.activeElement;
    opener.current =
      active instanceof HTMLElement && active !== document.body && !drawerBox?.contains(active)
        ? active
        : null;
    if (!leavesFocus) closeButton.current?.focus({ preventScroll: true });
    const closeOnEscape = (event: KeyboardEvent) => {
      if (inputMethodKey(event)) return;
      if (event.key !== "Escape" || event.defaultPrevented) return;
      const target = event.target;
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
      if (lost && opener.current?.isConnected === true) {
        opener.current.focus({ preventScroll: true });
      }
    };
  }, [isPhoneViewport, open]);
  useCloseOnLink(box, phoneOpen, () => setOpen(false, "reader"));

  return (
    <>
      {open ? (
        <div
          aria-hidden="true"
          // biome-ignore lint/plugin/literal-style: this layer is the page's own, below every design layer: the shade lies over the page and under the Details panel
          className={`fixed inset-0 z-40 hidden ${detailsBackdrop25} max-[761px]:block`}
          data-testid="details-shade"
          onClick={() => setOpen(false, "reader")}
        />
      ) : null}
      {/* biome-ignore lint/a11y/useAriaPropsSupportedByRole: aria-modal only applies while the phone's sheet is an open dialog */}
      <aside
        aria-label={page?.words.details}
        aria-modal={open && isPhoneViewport ? true : undefined}
        // biome-ignore lint/plugin/literal-style: this layer is the page's own, below every design layer: the Details panel lies over the page and under menus and notices
        className={`fixed inset-y-0 right-0 z-40 flex max-w-full flex-col border-l min-[768px]:top-[var(--issue-identity-height,0px)] shadow-[-12px_0_30px_var(--color-margin-shadow)] ${pagePaperBg} ${pageLineBorder} ${pageInkText} ${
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
        tabIndex={isPhoneViewport ? -1 : undefined}
      >
        {isPhoneViewport ? null : (
          <MarginEdge
            className="fixed inset-y-0 h-auto w-2 min-[768px]:top-[var(--issue-identity-height,0px)]"
            onWidthChange={onWidthChange}
            style={{ right: `${width - 4}px` }}
            width={width}
          />
        )}
        {page === undefined ? null : (
          <div className={`flex shrink-0 items-center gap-2 border-b px-4 py-3 ${pageLineBorder}`}>
            <h2 className="flex-1 text-sm font-semibold" {...page.chrome}>
              {page.words.details}
            </h2>
            <PaletteScope name="page">
              <Button
                data-testid="details-close"
                onClick={() => setOpen(false, "reader")}
                ref={closeButton}
                {...page.chrome}
              >
                {page.words.close}
              </Button>
            </PaletteScope>
          </div>
        )}
        <MarginSheet drawer model={model} />
      </aside>
    </>
  );
}
