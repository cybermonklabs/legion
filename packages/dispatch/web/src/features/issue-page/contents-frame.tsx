import { Button, Dialog, DialogPopup, DialogTrigger } from "@legion/design";
import { useMediaQuery } from "@legion/design/hooks/useMediaQuery";
import { type ReactNode, useRef, useState } from "react";
import { useLocation } from "react-router-dom";
import { NO_HOVER_PREVIEW_ATTRIBUTE } from "../refs/ref-preview-card";
import { ContentsChosen } from "./contents-chosen";
import { issueAddress } from "./issue-address";
import { pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";
import type { SlotProps } from "./slot-props";
import { ContentsSlot } from "./slots/contents";

/** The width the Contents pane stands beside the outline from (R8, R14): 1024 px, in `rem` so
 *  it switches with Tailwind's `lg:` at any default font size. */
export const CONTENTS_PANE_QUERY = "(min-width: 64rem)";

export const PAGE_INSET = "px-3 min-[761px]:px-6";

/**
 * The Contents pane at the left of the issue page (R14, R8, the
 * prototype's `#left`), which draws `slots/contents.tsx`. It is drawn from 1024 px up with no
 * view on, beside the outline; under a view it is not drawn, and the view's body has the whole
 * width (the architect's ruling 5), and neither is it on Dashboard, which draws no outline
 * (dispatch://INFRA-5702/spec#b-r-new-page). Below 1024 px the same slot is in the sheet the
 * Outline control opens (`OutlineSheet`).
 *
 * It stands under the band that stays at the top of the screen (`identity-block.ts`'s
 * `--issue-identity-height`), as tall as the window less that band, and scrolls what it holds
 * inside itself.
 */
export function IssueContentsPane(props: SlotProps): ReactNode {
  const paned = useMediaQuery(CONTENTS_PANE_QUERY);
  const { hash, search } = useLocation();
  // Only Conversation draws the outline beside it: every filter draws its own view, and the
  // issue's own address opens Dashboard unless it names a node or a words filter.
  const outline = issueAddress(props.route, search, hash, undefined).preset === "conversation";
  if (!paned || !outline) return null;
  return (
    <aside
      aria-label={CONTROL_LABELS.contents}
      className="sticky top-[var(--issue-identity-height,calc(var(--space-1)*0))] flex h-[calc(100dvh-var(--issue-identity-height,calc(var(--space-1)*0)))] w-60 shrink-0 flex-col overflow-y-auto border-r border-border bg-surface min-[1241px]:w-64"
      data-testid="issue-contents"
    >
      <ContentsSlot {...props} />
    </aside>
  );
}

/**
 * The Outline sheet shares the pane's contents below 1024 px. Its ordinary children keep the
 * view row's tools before the contents.
 */
export function OutlineSheet({
  slot,
  children,
}: {
  /** The page's slot props, which the sheet hands `slots/contents.tsx`. */
  slot: SlotProps;
  children?: ReactNode;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const closeButton = useRef<HTMLButtonElement>(null);
  const chosen = useRef(false);
  return (
    <Dialog
      onOpenChange={(next) => {
        if (next) chosen.current = false;
        setOpen(next);
      }}
      open={open}
      restoreFocusTo={() => (chosen.current ? false : undefined)}
    >
      <DialogTrigger
        aria-expanded={open}
        render={
          <Button
            className="shrink-0"
            onClick={(event) => event.currentTarget.focus()}
            {...pageChrome}
          />
        }
      >
        {CONTROL_LABELS.outline}
      </DialogTrigger>
      <DialogPopup
        aria-label={CONTROL_LABELS.contents}
        className="top-[calc(var(--space-8)+var(--space-6))] min-h-0 w-full max-w-none gap-0! bg-surface p-0!"
        data-testid="issue-outline-sheet"
        initialFocus={closeButton}
        placement="bottom"
        {...{ [NO_HOVER_PREVIEW_ATTRIBUTE]: "" }}
      >
        <div className="flex shrink-0 items-start gap-2 px-3 pt-3">
          <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2">{children}</div>
          <Button onClick={() => setOpen(false)} ref={closeButton} {...pageChrome}>
            {CONTROL_LABELS.close}
          </Button>
        </div>
        {/* Firefox otherwise adds a stop for the scroller as well as its controls. */}
        <div className="flex min-h-0 flex-1 flex-col overflow-y-auto" tabIndex={-1}>
          <ContentsChosen.Provider
            value={() => {
              chosen.current = true;
              setOpen(false);
            }}
          >
            <ContentsSlot {...slot} />
          </ContentsChosen.Provider>
        </div>
      </DialogPopup>
    </Dialog>
  );
}
