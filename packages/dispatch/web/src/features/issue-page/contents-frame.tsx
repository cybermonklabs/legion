import { Button, PaletteScope } from "@legion/design/ui";
import { type ReactNode, type RefObject, useLayoutEffect, useRef, useState } from "react";
import { useLocation } from "react-router-dom";

import { remPixels } from "../../lib/rem-pixels";
import { pagePaneBg } from "../../theme/classes";
import { pageInkText, pageLineBorder } from "../../theme/shell-classes";
import { NO_HOVER_PREVIEW_ATTRIBUTE } from "../refs/ref-preview-card";
import { AppDialog } from "../shell/AppDialog";
import { ContentsChosen } from "./contents-chosen";
import { DETAILS_DOCK_ATTRIBUTE } from "./DrawerDock";
import { issueAddress } from "./issue-address";
import { pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";
import type { SlotProps } from "./slot-props";
import { ContentsSlot } from "./slots/contents";

export const PAGE_INSET = "px-3 md:px-6";

export function computeContentsPaneFit({
  frameWidth,
  insetPx,
  railWidth,
  remPx,
}: {
  readonly frameWidth: number;
  readonly insetPx: number;
  readonly railWidth: number;
  readonly remPx: number;
}): { readonly width: number; readonly stands: boolean } {
  const width = Math.min(420, Math.max(280, Math.round(frameWidth / 4)));
  const remainingBody = frameWidth - railWidth - insetPx * 2 - width;
  return { stands: frameWidth >= 64 * remPx && remainingBody >= 600, width };
}

export function useContentsPaneWidth(body: HTMLDivElement | null): number | undefined {
  const [width, setWidth] = useState<number>();
  useLayoutEffect(() => {
    if (body === null) return;
    const main = body.closest("main");
    const dock = body.querySelector<HTMLElement>(`:scope > [${DETAILS_DOCK_ATTRIBUTE}]`);
    const measure = () => {
      const rem = remPixels() || 16;
      const rail =
        main === null ? 0 : Number.parseFloat(getComputedStyle(main).paddingInlineStart) || 0;
      const { stands, width: pane } = computeContentsPaneFit({
        frameWidth: body.clientWidth + rail - (dock?.offsetWidth ?? 0),
        insetPx: 1.5 * rem,
        railWidth: rail,
        remPx: rem,
      });
      setWidth(stands ? pane : undefined);
    };
    measure();
    const sizes = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
    sizes?.observe(body);
    if (dock !== null) sizes?.observe(dock);
    window.addEventListener("resize", measure);
    return () => {
      sizes?.disconnect();
      window.removeEventListener("resize", measure);
    };
  }, [body]);
  return width;
}

function useContentsPaneHeight(ref: RefObject<HTMLElement | null>, shown: boolean): void {
  useLayoutEffect(() => {
    if (!shown) return;
    const pane = ref.current;
    const body = pane?.parentElement;
    if (pane == null || body == null) return;
    let lastTop: number | undefined;
    const measure = () => {
      const top = Math.max(0, body.getBoundingClientRect().top);
      if (top === lastTop) return;
      lastTop = top;
      pane.style.setProperty("--issue-contents-top", `${top}px`);
    };
    const sizes = new ResizeObserver(measure);
    const issuePage = body.closest("[data-issue-page]");
    if (issuePage !== null) sizes.observe(issuePage);
    window.addEventListener("scroll", measure, { passive: true });
    window.addEventListener("resize", measure);
    measure();
    return () => {
      sizes.disconnect();
      window.removeEventListener("scroll", measure);
      window.removeEventListener("resize", measure);
      pane.style.removeProperty("--issue-contents-top");
    };
  }, [ref, shown]);
}

export function IssueContentsPane({
  width,
  ...props
}: SlotProps & { width: number | undefined }): ReactNode {
  const pane = useRef<HTMLElement>(null);
  const { hash, search } = useLocation();
  const outline = issueAddress(props.route, search, hash, undefined).preset === "conversation";
  const shown = width !== undefined && outline;
  useContentsPaneHeight(pane, shown);
  if (!shown) return null;
  return (
    <aside
      aria-label={CONTROL_LABELS.contents}
      className={`sticky top-[var(--issue-identity-height,0px)] flex shrink-0 flex-col overflow-y-auto border-r ${pageLineBorder} ${pagePaneBg}`}
      data-testid="issue-contents"
      ref={pane}
      style={{
        height:
          "max(0px, calc(100dvh - max(var(--issue-identity-height, 0px), var(--issue-contents-top, 0px))))",
        width,
      }}
    >
      <ContentsSlot {...props} />
    </aside>
  );
}

export function OutlineSheet({ slot }: { slot: SlotProps }): ReactNode {
  const [open, setOpen] = useState(false);
  const closeButton = useRef<HTMLButtonElement>(null);
  const close = () => setOpen(false);
  return (
    <>
      {}
      <PaletteScope name="page">
        <Button
          aria-expanded={open}
          aria-haspopup="dialog"
          onClick={(event) => {
            event.currentTarget.focus();
            setOpen(true);
          }}
          {...pageChrome}
        >
          {CONTROL_LABELS.outline}
        </Button>
      </PaletteScope>
      {}
      {open ? (
        <AppDialog
          className="flex flex-col"
          data-testid="issue-outline-sheet"
          padded={false}
          initialFocusRef={closeButton}
          label={CONTROL_LABELS.contents}
          onClose={close}
          placement="bottom"
        >
          <div
            className={`flex min-h-0 flex-1 flex-col ${pagePaneBg} ${pageInkText}`}
            {...{ [NO_HOVER_PREVIEW_ATTRIBUTE]: "" }}
          >
            <div className="flex shrink-0 items-start justify-end px-3 pt-2">
              <PaletteScope name="page">
                <Button onClick={close} ref={closeButton} {...pageChrome}>
                  {CONTROL_LABELS.close}
                </Button>
              </PaletteScope>
            </div>
            {}
            <div className="flex min-h-0 flex-1 flex-col overflow-y-auto" tabIndex={-1}>
              <ContentsChosen.Provider value={close}>
                <ContentsSlot {...slot} />
              </ContentsChosen.Provider>
            </div>
          </div>
        </AppDialog>
      ) : null}
    </>
  );
}
