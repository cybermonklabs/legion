import { type ReactNode, type RefObject, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { useLocation } from "react-router-dom";

import { pageHairBorder, pagePaneBg, pagePaperBg } from "../../theme/classes";
import {
  focusVisibleRing,
  pageInkText,
  pageLineBorder,
  pageMutedText,
} from "../../theme/shell-classes";
import { NO_HOVER_PREVIEW_ATTRIBUTE } from "../refs/ref-preview-card";
import { useDialog } from "../shell/useDialog";
import { ContentsChosen } from "./contents-chosen";
import { issueAddress } from "./issue-address";
import { pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";
import type { SlotProps } from "./slot-props";
import { ContentsSlot } from "./slots/contents";

export const PAGE_INSET = "px-3.5 md:px-6";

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
    const measure = () => {
      const rem = Number.parseFloat(getComputedStyle(document.documentElement).fontSize) || 16;
      const rail =
        main === null
          ? 0
          : Number.parseFloat(getComputedStyle(main).paddingInlineStart) || 0;
      const { stands, width: pane } = computeContentsPaneFit({
        frameWidth: body.clientWidth + rail,
        insetPx: 1.5 * rem,
        railWidth: rail,
        remPx: rem,
      });
      setWidth(stands ? pane : undefined);
    };
    measure();
    const sizes = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
    sizes?.observe(body);
    window.addEventListener("resize", measure);
    return () => {
      sizes?.disconnect();
      window.removeEventListener("resize", measure);
    };
  }, [body]);
  return width;
}

function useContentsPaneBounds(ref: RefObject<HTMLElement | null>, shown: boolean): void {
  useLayoutEffect(() => {
    if (!shown) return;
    const pane = ref.current;
    const body = pane?.parentElement;
    if (pane == null || body == null) return;
    const root = pane.ownerDocument.documentElement;
    let lastTop: number | undefined;
    let lastRight: number | undefined;
    const measure = () => {
      const top = Math.max(0, body.getBoundingClientRect().top);
      const { right } = pane.getBoundingClientRect();
      if (top !== lastTop) {
        lastTop = top;
        pane.style.setProperty("--issue-contents-top", `${top}px`);
      }
      if (right !== lastRight) {
        lastRight = right;
        root.style.setProperty("--issue-contents-right", `${right}px`);
      }
    };
    const sizes = new ResizeObserver(measure);
    sizes.observe(pane);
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
      root.style.removeProperty("--issue-contents-right");
    };
  }, [ref, shown]);
}

export function IssueContentsPane({ width, ...props }: SlotProps & { width: number | undefined }): ReactNode {
  const pane = useRef<HTMLElement>(null);
  const { hash, search } = useLocation();
  const outline = issueAddress(props.route, search, hash, undefined).preset === "conversation";
  const shown = width !== undefined && outline;
  useContentsPaneBounds(pane, shown);
  if (!shown) return null;
  return (
    <aside
      aria-label={CONTROL_LABELS.contents}
      className={`sticky top-[var(--issue-identity-height,0px)] flex shrink-0 flex-col overflow-y-auto border-r ${pageLineBorder} ${pagePaneBg}`}
      data-testid="issue-contents"
      ref={pane}
      style={{
        height: "max(0px, calc(100dvh - max(var(--issue-identity-height, 0px), var(--issue-contents-top, 0px))))",
        width,
      }}
    >
      <ContentsSlot {...props} />
    </aside>
  );
}

export function OutlineSheet({ slot, tools }: { slot: SlotProps; tools?: ReactNode }): ReactNode {
  const [open, setOpen] = useState(false);
  const closeButton = useRef<HTMLButtonElement>(null);
  const dialog = useDialog<HTMLDivElement>({
    initialFocusRef: closeButton,
    onClose: () => setOpen(false),
    open,
  });
  return (
    <>
      {}
      <button
        aria-expanded={open}
        aria-haspopup="dialog"
        className={`shrink-0 rounded-lg border px-3 py-1.5 text-sm leading-5 font-semibold ${pageHairBorder} ${pagePaperBg} ${pageInkText} ${focusVisibleRing}`}
        onClick={(event) => {
          event.currentTarget.focus();
          setOpen(true);
        }}
        type="button"
        {...pageChrome}
      >
        {CONTROL_LABELS.outline}
      </button>
      {}
      {open
        ? createPortal(
            <div
              aria-label={CONTROL_LABELS.contents}
              aria-modal="true"
              className={`fixed inset-x-0 top-14 bottom-0 z-50 flex flex-col rounded-t-[14px] shadow-[0_-10px_30px_var(--color-contents-shadow)] ${pagePaneBg} ${pageInkText}`}
              data-testid="issue-outline-sheet"
              ref={dialog.containerRef}
              role="dialog"
              {...{ [NO_HOVER_PREVIEW_ATTRIBUTE]: "" }}
            >
              <div className="flex shrink-0 items-start gap-2 px-3.5 pt-2.5">
                <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2">{tools}</div>
                <button
                  className={`rounded-[7px] border px-3 py-[3px] text-sm font-medium ${pageHairBorder} ${pagePaperBg} ${pageMutedText} ${focusVisibleRing}`}
                  onClick={() => setOpen(false)}
                  ref={closeButton}
                  type="button"
                  {...pageChrome}
                >
                  {CONTROL_LABELS.close}
                </button>
              </div>
              {}
              <div className="flex min-h-0 flex-1 flex-col overflow-y-auto" tabIndex={-1}>
                <ContentsChosen.Provider value={() => setOpen(false)}>
                  <ContentsSlot {...slot} />
                </ContentsChosen.Provider>
              </div>
            </div>,
            document.body
          )
        : null}
    </>
  );
}
