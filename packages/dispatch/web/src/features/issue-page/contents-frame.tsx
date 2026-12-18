import { type ReactNode, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { useLocation } from "react-router-dom";

import { pageHairBorder, pagePaneBg, pagePaperBg } from "../../theme/classes";
import {
  focusVisibleRing,
  pageInkText,
  pageLineBorder,
  pageMutedText,
} from "../../theme/shell-classes";
import { pageChrome } from "../issue/text-marks";
import { NO_HOVER_PREVIEW_ATTRIBUTE } from "../refs/ref-preview-card";
import { useDialog } from "../shell/useDialog";
import { ContentsChosen } from "./contents-chosen";
import { issueAddress } from "./issue-address";
import { useContentsPaneFit } from "./page-frame";
import { CONTROL_LABELS } from "./page-words";
import type { SlotProps } from "./slot-props";
import { ContentsSlot } from "./slots/contents";

/**
 * The Contents pane at the left of the issue page (R14, R8, the prototype's `#left`).
 * It draws `slots/contents.tsx` beside the outline where it fits the body frame B
 * (`useContentsPaneFit`): a quarter of B, held to 280-420 px, from a B of 64 rem (1024 px at the
 * default font size) where the column keeps 600 px beside it. Elsewhere the Outline control opens
 * the same slot in a sheet (`OutlineSheet`). Views without an outline use the whole column.
 *
 * It stands under the band that stays at the top of the screen (`identity-block.ts`'s
 * `--issue-identity-height`) and ends at the window's foot: as tall as the window less that band
 * and less how far below the band the row it stands in starts (`COLUMNS_DROP_PROPERTY`) - the
 * properties line, the view row and, below 1280 px, the folded sidebar, until the page scrolls
 * them away under the band - so it grows to the window less the band as it sticks. It scrolls
 * what it holds inside itself.
 */
export function IssueContentsPane(props: SlotProps): ReactNode {
  const fit = useContentsPaneFit();
  const { hash, search } = useLocation();
  // Only Conversation draws the outline beside it: every filter draws its own view, and the
  // issue's own address opens Dashboard unless it names a node or a words filter.
  const outline = issueAddress(props.route, search, hash, undefined).preset === "conversation";
  if (fit === undefined || !fit.stands || !outline) return null;
  return (
    <aside
      aria-label={CONTROL_LABELS.contents}
      className={`sticky top-[var(--issue-identity-height,0px)] flex h-[calc(100dvh-var(--issue-identity-height,0px)-var(--issue-columns-drop,0px))] shrink-0 flex-col overflow-y-auto border-r ${pageLineBorder} ${pagePaneBg}`}
      data-testid="issue-contents"
      style={{ width: `${fit.width}px` }}
    >
      <ContentsSlot {...props} />
    </aside>
  );
}

/**
 * Where the Contents pane does not fit the body frame (`useContentsPaneFit`), the Outline control
 * beside the view control opens this sheet
 * from 56 px below the top to the foot of the page (the prototype's `#viewbar .ob` and `#sheet`).
 * The sheet holds, from its
 * head down, `tools` - the controls the view row moves here on a phone, which a later part
 * hands it - and `slots/contents.tsx`, whose list closes the sheet once an entry is chosen
 * (`contents-chosen.ts`'s `useContentsChosen`). Escape and its Close close it.
 */
export function OutlineSheet({
  slot,
  tools,
}: {
  /** The page's slot props, which the sheet hands `slots/contents.tsx`. */
  slot: SlotProps;
  tools?: ReactNode;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const closeButton = useRef<HTMLButtonElement>(null);
  const dialog = useDialog<HTMLDivElement>({
    initialFocusRef: closeButton,
    onClose: () => setOpen(false),
    open,
  });
  return (
    <>
      {/* The prototype's `#viewbar .ob`: 34 px, beside the view control, inside the view row,
          which takes the header's 24 px target size rather than the 44 px floor. */}
      <button
        aria-expanded={open}
        aria-haspopup="dialog"
        className={`shrink-0 rounded-lg border px-3 py-1.5 text-sm leading-5 font-semibold ${pageHairBorder} ${pagePaperBg} ${pageInkText} ${focusVisibleRing}`}
        onClick={(event) => {
          // The sheet gives the focus back to what held it as it opened. Safari focuses no button
          // a pointer presses, and a press here that closed the view chooser's menu took the
          // focus off the menu to the body: so the control takes it first, and Escape and Close
          // come back to it.
          event.currentTarget.focus();
          setOpen(true);
        }}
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
              {/* Firefox makes a box that scrolls and holds controls a Tab stop of its own, which
                  Chromium and WebKit do not: -1 takes that stop away, while each entry of the
                  list still takes the focus by Tab and is scrolled into view. */}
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
