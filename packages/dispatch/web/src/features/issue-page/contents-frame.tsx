import { type ReactNode, useCallback, useEffect, useRef, useState } from "react";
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
import { useDialog, useMediaQuery } from "../shell/useDialog";
import { ContentsChosen } from "./contents-chosen";
import { useOpenedDocument } from "./document-address";
import { issueAddress } from "./issue-address";
import { pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";
import type { SlotProps } from "./slot-props";
import { ContentsSlot } from "./slots/contents";

/** The width the Contents pane stands beside the outline from (R8, R14): 1024 px, in `rem` so
 *  it switches with Tailwind's `lg:` at any default font size. */
export const CONTENTS_PANE_QUERY = "(min-width: 64rem)";

/** The page's inset from the edges of its column, the prototype's: 28 px from the phone's width
 *  up, 14 px below it. The view row takes it, and so does the frame around the box every view
 *  draws its content in (`IssueOutlinePage.tsx`), so the Contents pane stands inside it too. */
export const PAGE_INSET = "px-3.5 md:px-7";

/**
 * The Contents pane at the left of the issue page (R14, R8, the
 * prototype's `#left`), which draws `slots/contents.tsx`. It is drawn from 1024 px up with no
 * view on, beside the outline; under a view it is not drawn, and the view has the whole of the
 * box below, and neither is it on Dashboard, which draws no outline
 * (dispatch://INFRA-5702/spec#b-r-new-page). Below 1024 px the same slot is in the sheet the
 * Outline control opens (`OutlineSheet`).
 *
 * It stands at the left edge of the box every view draws its content in, the whole width inside
 * the page's inset (`pageColumn`, R24, which `IssueOutlinePage.tsx` draws), and
 * keeps 28 px of room at its right before the column of the outline, which ends at the box's
 * right edge, where every view's content ends. It stands under the band that stays at the top of
 * the screen (`identity-block.ts`'s `--issue-identity-height`), as tall as the window less that
 * band, and scrolls what it holds inside itself.
 */
export function IssueContentsPane(props: SlotProps): ReactNode {
  const paned = useMediaQuery(CONTENTS_PANE_QUERY);
  const { hash, search } = useLocation();
  // Part N's: a document drawn in place of the outline draws no Contents pane (its R2, root
  // R14); Documents' list is no Conversation, so the rule below leaves it out too.
  const opened = useOpenedDocument(props.issue, props.route);
  // Only Conversation draws the outline beside it: every filter draws its own view, and the
  // issue's own address opens Dashboard unless it names a node or a words filter.
  const outline = issueAddress(props.route, search, hash, undefined).preset === "conversation";
  if (!paned || !outline) return null;
  if (opened !== undefined) return null;
  return (
    <aside
      aria-label={CONTROL_LABELS.contents}
      className={`sticky top-[var(--issue-identity-height,0px)] mr-7 flex h-[calc(100dvh-var(--issue-identity-height,0px))] w-[240px] shrink-0 flex-col overflow-y-auto border-r min-[1241px]:w-[260px] ${pageLineBorder} ${pagePaneBg}`}
      data-testid="issue-contents"
    >
      <ContentsSlot {...props} />
    </aside>
  );
}

/**
 * What the page keeps behind the Outline control below 1024 px, as the 390 px picture draws it
 * (the prototype's `#viewbar .ob` and `#sheet`): the control beside the one view control, and the
 * sheet it opens over the page, from 56 px under the top to the foot. The sheet holds, from its
 * head down, `tools` - the controls the view row moves here on a phone, which a later part
 * hands it - and `slots/contents.tsx`, whose list closes the sheet once an entry is chosen or
 * Focus branch is pressed (`contents-chosen.ts`'s `useContentsChosen`). Escape and its Close
 * close it; so does a press on the Outline control while the sheet is open, as a disclosure
 * toggle; and so does a press on the page outside it, which goes on to what it pressed. The
 * toggle leaves the focus on the control, so the next Tab goes on from the control in the page:
 * the dialog gives the focus back to the element that held it as the sheet opened, which is the
 * control, since the control takes the focus as it opens the sheet where a press does not focus
 * a button in every browser (WebKit).
 *
 * The sheet is open at the place it was opened at, the address's path and fragment, and only
 * there: a move to another view, a document or another node closes it in the render that draws
 * the move, whatever in the sheet made it - a brief row, a link in the sentences or in an entry's
 * words, a tool of the view row. Its dialog gives the focus back to the Outline control then, the
 * view row's control the reader pressed, which a view opened keeps it on as it does for a press
 * on the row's other controls, and a node landed on takes it from. A change of the search alone
 * keeps it open: the words typed into the filter in the sheet, and a version picked under a view
 * (`?v=`), unless the pick leaves the node the address's fragment named.
 */
export function OutlineSheet({
  slot,
  tools,
}: {
  /** The page's slot props, which the sheet hands `slots/contents.tsx`. */
  slot: SlotProps;
  tools?: ReactNode;
}): ReactNode {
  const { hash, pathname } = useLocation();
  const place = `${pathname}${hash}`;
  // Where the reader opened the sheet, or undefined while it is shut.
  const [openAt, setOpenAt] = useState<string | undefined>(undefined);
  const open = openAt === place;
  const closeButton = useRef<HTMLButtonElement>(null);
  const control = useRef<HTMLButtonElement>(null);
  const afterClose = useRef<(() => void) | undefined>(undefined);
  const close = useCallback((after?: () => void) => {
    afterClose.current = after;
    setOpenAt(undefined);
  }, []);
  const dialog = useDialog<HTMLDivElement>({
    initialFocusRef: closeButton,
    onClose: () => close(),
    open,
  });
  // A move away shut the sheet as it drew; it stays shut on a way back to where it was opened.
  useEffect(() => {
    if (openAt !== undefined && openAt !== place) setOpenAt(undefined);
  }, [openAt, place]);
  useEffect(() => {
    if (open) return;
    const run = afterClose.current;
    if (run === undefined) return;
    afterClose.current = undefined;
    run();
  }, [open]);
  // A press that starts on the page outside the sheet closes it first, and goes on to what it
  // pressed. The sheet draws no backdrop and leaves the 56 px above it pressable, and every layer
  // a control there opens stood under it: the view chooser's menu (`IssuePresets.tsx`, `z-30` in
  // the view row's stacking context), Details (`slots/details.tsx`, `z-40`), the issue's actions
  // menu (`IssueActionsMenu.tsx`, `z-30`), the phone navigation drawer (`shell-navigation.tsx`,
  // `z-30`) and Edit title's field. A close and not a z-index: each layer keeps the order its own
  // file gives it, and the sheet is a modal dialog (`useDialog`) whose Tab trap and scroll lock
  // would hold the page under a layer drawn over it. Read on the document in the capture phase, so
  // a control that stops its press on the way to it cannot keep the sheet open; React draws the
  // close in the microtask after this listener, with the dialog's focus back on the Outline control
  // there, before the press focuses its control and that control opens its layer, so the close
  // takes no focus from the layer. A press in the sheet, or in a layer a control in the sheet
  // opened (`inSheetOrItsLayer`), keeps the sheet open. A press on the Outline control is left to
  // the control's click, which closes the open sheet as a toggle: closed here, the sheet would be
  // shut by the time the click came, and the click would open it again.
  useEffect(() => {
    if (!open) return;
    const pressed = (event: PointerEvent) => {
      const sheet = dialog.containerRef.current;
      const target = event.target;
      if (sheet === null || !(target instanceof Node)) return;
      if (control.current?.contains(target) === true || inSheetOrItsLayer(sheet, target)) return;
      close();
    };
    document.addEventListener("pointerdown", pressed, true);
    return () => document.removeEventListener("pointerdown", pressed, true);
  }, [close, dialog.containerRef, open]);
  return (
    <>
      {/* The prototype's `#viewbar .ob`: 34 px, beside the view control, inside the view row,
          which takes the header's 24 px target size rather than the 44 px floor. */}
      <button
        aria-expanded={open}
        aria-haspopup="dialog"
        className={`shrink-0 rounded-lg border px-3 py-1.5 text-sm leading-5 font-semibold ${pageHairBorder} ${pagePaperBg} ${pageInkText} ${focusVisibleRing}`}
        onClick={(event) => {
          if (open) {
            close(() => control.current?.focus());
            return;
          }
          // The sheet gives the focus back to what held it as it opened. Safari focuses no button
          // a pointer presses, and a press here that closed the view chooser's menu took the
          // focus off the menu to the body: so the control takes it first, and Escape and Close
          // come back to it.
          event.currentTarget.focus();
          setOpenAt(place);
        }}
        ref={control}
        type="button"
        {...pageChrome}
      >
        {CONTROL_LABELS.outline}
      </button>
      {/* Drawn in the body, not in the view row, which is sticky on a phone and so a stacking
          context of its own: there the sheet would stand under the shell's status corner. Out
          of `<main>`, it carries the frame's mark itself, so its references open no card on
          hover. */}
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
              <ContentsChosen.Provider value={close}>
                <div className="flex shrink-0 items-start gap-2 px-3.5 pt-2.5">
                  <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2">{tools}</div>
                  <button
                    className={`rounded-[7px] border px-3 py-[3px] text-sm font-medium ${pageHairBorder} ${pagePaperBg} ${pageMutedText} ${focusVisibleRing}`}
                    onClick={() => close()}
                    ref={closeButton}
                    type="button"
                    {...pageChrome}
                  >
                    {CONTROL_LABELS.close}
                  </button>
                </div>
                <div className="flex min-h-0 flex-1 flex-col overflow-y-auto">
                  <ContentsSlot {...slot} />
                </div>
              </ContentsChosen.Provider>
            </div>,
            document.body
          )
        : null}
    </>
  );
}

/** Whether `target` is in the Outline sheet's element `sheet`, or in a layer a control in the
 *  sheet opened and names (`aria-controls`) wherever the layer is drawn. Name version's dialog is
 *  drawn in place, inside the sheet's tools (`NameVersionDialog.tsx`); the version control's list
 *  is portalled to the body (`MultiSelect`'s `AnchoredPanel`), and its trigger in the sheet names
 *  it while it is open. */
function inSheetOrItsLayer(sheet: HTMLElement, target: Node): boolean {
  for (
    let at = target instanceof Element ? target : target.parentElement;
    at !== null;
    at = at.parentElement
  ) {
    if (at === sheet) return true;
    if (at.id !== "" && sheet.querySelector(`[aria-controls~="${CSS.escape(at.id)}"]`) !== null) {
      return true;
    }
  }
  return false;
}
