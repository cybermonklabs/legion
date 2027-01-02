import type { MyReplyRow } from "@legion/contracts";
import { type KeyboardEvent, type ReactNode, useContext, useId, useRef, useState } from "react";

import { CopyButton } from "../../components/CopyButton";
import { dsGhostControl, dsPageGhostControl, MoreIcon } from "../../components/design-controls";
import { firstFocusableIn } from "../../components/focus-place";
import { RefusalHost } from "../../components/refusal-host";
import { useTooltips } from "../../components/tooltips";
import { usePanelDismiss } from "../../components/usePanelDismiss";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { COPY_FALLBACK_ATTRIBUTE } from "../../lib/clipboard";
import { pageHairBorder, pageMenu, pagePaperBg } from "../../theme/classes";
import { pageInkText } from "../../theme/shell-classes";
import { ReviewsDialog } from "../doc/ApprovalChip";
import { CopyRefButton } from "../refs/CopyRefButton";
import type { DispatchReferenceRoute } from "../refs/routes";
import { WorkspaceLink } from "../refs/WorkspaceLink";
import { roveFocus } from "../shell/roving";
import { type AssignFacts, HeadAssign } from "./AssignToMe";
import { MuteControl } from "./DismissControl";
import { HeadActsContext, HeadMenuSectionContext } from "./head-acts";

const ITEMS = '[role="menuitem"], [role="menuitemcheckbox"]';

function walkMenuItems(event: KeyboardEvent<HTMLElement>): void {
  const { currentTarget: menu, key, target } = event;
  if (key !== "ArrowDown" && key !== "ArrowUp") return;
  if (!(target instanceof HTMLElement) || !menu.contains(target)) return;
  event.preventDefault();
  roveFocus([...menu.querySelectorAll<HTMLElement>(ITEMS)], target, key === "ArrowDown" ? 1 : -1);
}

function answerControlNear(
  from: HTMLElement | null,
  askId: string | undefined
): HTMLElement | undefined {
  if (from === null || askId === undefined) return undefined;
  const selector = `form[data-ask-answer-form="${CSS.escape(askId)}"]`;
  for (let box = from.parentElement; box !== null; box = box.parentElement) {
    const form = box.querySelector(selector);
    if (form === null) continue;
    return (
      firstFocusableIn(
        box,
        (control) => form.id !== "" && control.getAttribute("form") === form.id
      ) ?? firstFocusableIn(form, () => true)
    );
  }
  return undefined;
}

export function AskMoreMenu({
  acts,
  askId,
  assign,
  label,
  mute,
  namesQuestion,
  onNextChange,
  onShowInDocument,
  onSkipToAnswer,
  openPage,
  reference,
  refusalIn,
  reviews,
  sectionOf,
  sessionAuthor,
}: {
  acts?: { readonly className: string; readonly of: string } | undefined;
  askId?: string;
  assign?: { readonly className: string; readonly facts: AssignFacts } | undefined;
  label: string;
  mute?: { readonly className: string; readonly thread: MyReplyRow } | undefined;
  namesQuestion: boolean;
  onNextChange?: () => void;
  onShowInDocument?: () => void;
  onSkipToAnswer?: () => void;
  openPage: string | undefined;
  reference: DispatchReferenceRoute | undefined;
  refusalIn?: HTMLElement | null;
  reviews?: { readonly artifactId: string; readonly issueKey: string | null } | undefined;
  sectionOf?: string | undefined;
  sessionAuthor: { id: string; title?: string; tmux?: string } | undefined;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const [reviewsOpen, setReviewsOpen] = useState(false);
  const panelId = useId();
  const panel = useRef<HTMLSpanElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const [statusHost, setStatusHost] = useState<HTMLSpanElement | null>(null);
  const [failureHost, setFailureHost] = useState<HTMLSpanElement | null>(null);
  const tooltips = useTooltips();
  const headActs = useContext(HeadActsContext);
  const menuSection = useContext(HeadMenuSectionContext);
  const shutAndHandOn = (to: HTMLElement | undefined) => {
    setOpen(false);
    (to ?? trigger.current)?.focus({ preventScroll: true });
  };
  const closeMenu = () => {
    const menu = panel.current;
    if (menu !== null && (!menu.hidden || menu.contains(menu.ownerDocument.activeElement))) {
      shutAndHandOn(undefined);
    }
  };
  const section = sectionOf === undefined ? null : menuSection(sectionOf, closeMenu);
  const empty =
    (acts === undefined || headActs(acts.of) === null) &&
    section === null &&
    assign === undefined &&
    mute === undefined &&
    onNextChange === undefined &&
    onShowInDocument === undefined &&
    onSkipToAnswer === undefined &&
    openPage === undefined &&
    reference === undefined &&
    reviews === undefined &&
    sessionAuthor === undefined;
  if (empty && open) setOpen(false);
  usePanelDismiss({
    dialogScope: "[data-ask-card]",
    onOpenChange: setOpen,
    open,
    panelRef: panel,
    triggerRef: trigger,
  });
  if (empty) return null;
  const name = namesQuestion ? `More for ${label}` : "More";
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: the More button and its menu as one unit: focus that leaves both closes the menu, and while the menu is open the page's letter and digit keys stand down; the button and the menu items are its controls
    <span
      className="relative inline-flex"
      onBlur={({ currentTarget, relatedTarget }) => {
        if (
          !open ||
          currentTarget.contains(relatedTarget) ||
          relatedTarget?.hasAttribute(COPY_FALLBACK_ATTRIBUTE) === true
        )
          return;
        setOpen(false);
      }}
      onKeyDown={(event) => {
        if (open && !event.altKey && !event.ctrlKey && !event.metaKey && /^.$/u.test(event.key))
          event.stopPropagation();
      }}
      onKeyDownCapture={(event) => {
        if (open && event.key === "Escape" && !inputMethodKey(event)) {
          event.preventDefault();
        }
      }}
    >
      {/* biome-ignore lint/plugin/native-control: the head's More trigger, a ghost control (dsGhostControl) that narrows below 14 rem of head and is held at 44 px on a coarse pointer by styles.css; the design IconButton takes no className, so it cannot do either */}
      <button
        aria-controls={panelId}
        aria-expanded={open}
        aria-haspopup="menu"
        aria-label={name}
        className={`${tooltips ? dsGhostControl : dsPageGhostControl} ask-tight:justify-center ask-tight:px-1 @min-[14rem]/askhead:ask-tight:min-w-7 @max-[14rem]/askhead:pointer-fine:px-1`}
        data-ask-more=""
        onClick={(event) => {
          if (!open) event.currentTarget.focus({ preventScroll: true });
          setOpen((was) => !was);
        }}
        ref={trigger}
        tabIndex={0}
        title={tooltips ? name : undefined}
        type="button"
      >
        <MoreIcon />
      </button>
      {/* biome-ignore lint/plugin/native-control: the head's own More menu, walked by its own walkMenuItems; the design Menu is a Base UI popup with its own focus and layer, so it cannot hold these rows unchanged */}
      <span
        aria-label={name}
        // biome-ignore lint/plugin/literal-style: pageMenu now only dresses the shared popover (#16649), so this plain menu hangs itself from the trigger and keeps main's page-menu layer (z-30), under the issue's Details and Contents at z-40 and z-50 as its sibling notes do
        className={`${pageMenu} absolute top-full right-0 z-30 mt-1 flex flex-col gap-1 border text-sm ${pagePaperBg} ${pageInkText}`}
        data-anchored-panel=""
        data-ask-more-menu=""
        hidden={!open}
        id={panelId}
        onKeyDown={walkMenuItems}
        ref={panel}
        role="menu"
        tabIndex={-1}
      >
        {assign === undefined ? null : (
          <span className={`flex px-2 empty:hidden ${assign.className}`}>
            <RefusalHost.Provider value={refusalIn ?? null}>
              <HeadAssign
                {...assign.facts}
                inMenu
                onSettled={open && refusalIn != null ? () => shutAndHandOn(undefined) : undefined}
              />
            </RefusalHost.Provider>
          </span>
        )}
        {acts === undefined ? null : (
          <span className={`flex flex-col empty:hidden ${acts.className}`}>
            {headActs(acts.of, () => shutAndHandOn(undefined))}
          </span>
        )}
        {mute === undefined ? null : (
          <span className={`flex px-2 empty:hidden ${mute.className}`}>
            <MuteControl place="menu" thread={mute.thread} />
          </span>
        )}
        {!open || section === null ? null : (
          <span className="flex flex-col empty:hidden" data-head-menu-section="">
            {section}
          </span>
        )}
        {onSkipToAnswer === undefined ? null : (
          // biome-ignore lint/plugin/native-control: a row of the More menu above, drawn as its Open page link is; the design MenuItem stands only in the design Menu
          <button
            className="rounded-md px-2 py-1 text-left hover:underline"
            onClick={() => {
              const answer = answerControlNear(trigger.current, askId);
              onSkipToAnswer();
              answer?.scrollIntoView({ block: "center" });
              shutAndHandOn(answer);
            }}
            role="menuitem"
            type="button"
          >
            Skip to the answer
          </button>
        )}
        {onShowInDocument === undefined ? null : (
          // biome-ignore lint/plugin/native-control: a row of the More menu above, drawn as its Open page link is; the design MenuItem stands only in the design Menu
          <button
            className="rounded-md px-2 py-1 text-left hover:underline"
            onClick={() => {
              onShowInDocument();
              shutAndHandOn(undefined);
            }}
            role="menuitem"
            type="button"
          >
            Show in the document
          </button>
        )}
        {onNextChange === undefined ? null : (
          // biome-ignore lint/plugin/native-control: a row of the More menu above, drawn as its Open page link is; the design MenuItem stands only in the design Menu
          <button
            className="rounded-md px-2 py-1 text-left hover:underline"
            onClick={() => {
              onNextChange();
              shutAndHandOn(undefined);
            }}
            role="menuitem"
            type="button"
          >
            Next change
          </button>
        )}
        {openPage === undefined ? null : (
          <WorkspaceLink
            className="rounded-md px-2 py-1 hover:underline"
            data-inbox-owner=""
            role="menuitem"
            to={openPage}
          >
            Open page
          </WorkspaceLink>
        )}
        {reviews === undefined ? null : (
          // biome-ignore lint/plugin/native-control: a row of the More menu above, drawn as its Open page link is; the design MenuItem stands only in the design Menu
          <button
            aria-haspopup="dialog"
            className="rounded-md px-2 py-1 text-left hover:underline"
            data-ask-reviews=""
            onClick={() => {
              setOpen(false);
              setReviewsOpen(true);
            }}
            role="menuitem"
            type="button"
          >
            Reviews
          </button>
        )}
        {reference === undefined ? null : (
          <>
            <span className="flex items-center justify-between gap-2 px-2">
              Copy reference
              <CopyRefButton
                copiedMark={open}
                failureIn={open ? failureHost : (refusalIn ?? failureHost)}
                role="menuitem"
                route={reference}
                statusIn={open ? undefined : statusHost}
              />
            </span>
            <span
              className="block px-2 whitespace-normal [overflow-wrap:anywhere] empty:hidden"
              data-ask-copy-failure=""
              ref={setFailureHost}
            />
          </>
        )}
        {sessionAuthor === undefined ? null : (
          <span className="flex flex-wrap items-center gap-2 px-2">
            <CopyButton look="row" role="menuitem" value={sessionAuthor.id} what="session ID">
              Copy ID
            </CopyButton>
            {sessionAuthor.title === undefined ? null : (
              <CopyButton
                look="row"
                role="menuitem"
                value={sessionAuthor.title}
                what="session title"
              >
                Copy title
              </CopyButton>
            )}
            {sessionAuthor.tmux === undefined ? null : (
              <CopyButton role="menuitem" showsValue value={sessionAuthor.tmux} what="tmux target">
                <code className="font-mono">{sessionAuthor.tmux}</code>
              </CopyButton>
            )}
          </span>
        )}
      </span>
      <span
        aria-label="Reference copy status"
        // biome-ignore lint/plugin/literal-style: the head's lasting notes keep the card's menu layer (z-30, as the More menu above); the issue's Details and Contents still open at z-40 and z-50, so --layer-popup (400) would draw this note over them
        className={`absolute top-full right-0 z-30 mt-1 rounded-md border px-2 py-1 text-xs whitespace-nowrap empty:hidden ${pageHairBorder} ${pagePaperBg}`}
        data-ask-copy-status=""
        ref={setStatusHost}
        role="status"
      />
      {reviews === undefined || !reviewsOpen ? null : (
        <ReviewsDialog
          artifactId={reviews.artifactId}
          issueKey={reviews.issueKey}
          onClose={() => setReviewsOpen(false)}
          restoreFocusTo={() => trigger.current}
        />
      )}
    </span>
  );
}
