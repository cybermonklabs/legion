import { type ReactNode, type RefObject, useLayoutEffect, useRef } from "react";

import type { Artifact, Ask, DispatchEvent } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { FOOT_COMPOSER_FRAME_BOUND, useFootInset } from "../../hooks/useFootInset";
import {
  activeTabIndicatorBorder,
  activeTabIndicatorText,
  dragHandleBg,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  backdrop50,
  borderDefault,
  card,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import type { ComposerKind } from "../conversation/composer-model";
import type { SaveCommentEdit } from "../conversation/send-request";
import type { AwayDraft } from "../conversation/unsent-drafts";
import {
  useMarginDrawer,
  useMarginSidebarBoxRef,
  useMarginSlotFill,
} from "../issue-page/margin-slot";
import {
  COMPACT_VIEWPORT_QUERY,
  PHONE_VIEWPORT_QUERY,
  useDialog,
  useMediaQuery,
} from "../shell/useDialog";
import {
  CommentsTab,
  type MarginComposer,
  MarginComposerSlot,
  MarginKeptDrafts,
} from "./CommentsTab";
import { DETAILS_SHEET_QUERY } from "./details-sheet-query";
import { marginReplySendKey } from "./margin-context";
import { PinnedTab } from "./PinnedTab";
import { ThreadCard } from "./ThreadCard";
import type { CommentActionFailure } from "./useCommentActionQueue";
import { useMarginDialogReturn } from "./useMarginDialogReturn";
import type {
  DecisionMarginItem,
  MarginItemAction,
  MarginOwner,
  MarginTab,
  MarkPlacement,
  PinnedConversationCard,
  Thread,
} from "./useMarginItems";

type MarginDialog = "review" | "thread";

export interface MarginSheetModel {
  /** A reader navigation closing a host in this commit, never an automatic address correction. */
  readerNavigated: () => boolean;
  actions: {
    /** The composer's Close, Escape and Discard: the open compose ends unsaved, and a refusal the
     *  store holds for the document goes, its mark with it. */
    closeComposer: (composer: MarginComposer) => void;
    onAction: (id: string, action: MarginItemAction) => void;
    /** The kind switch of the composer on the document `artifact` (`retypeCompose`). */
    onComposerKindChange: (artifact: string, kind: ComposerKind) => string | undefined;
    onEdit: SaveCommentEdit;
    onRetryAction: () => void;
    /** Discard my draft on a draft the compose kept for words of the document (`keptDrafts`). */
    discardKeptDraft: (away: AwayDraft) => void;
    onUnpin: (eventId: number) => void;
    onUnpinConversation: (id: string) => void;
    onRetryAnsweredAsk: (() => void) | undefined;
    onRetryComments: () => void;
    onRetryIssue: () => void;
    onToggleThread: (key: string) => void;
    onEditingChange: (id: string | undefined) => void;
    onToggleResolved: () => void;
  };
  /** The composer on the open document, if the reader has one there. */
  composer: MarginComposer | undefined;
  items: {
    actionFailure: CommentActionFailure | undefined;
    answeredAsksPending: boolean;
    /** The margin has not yet arrived on the open document (`useMarginSheet`): its threads are
     *  not in, or it has not yet shown again what it holds there, a compose that comes back with
     *  the arrival included. The margin's card list (`CommentsTab`) is `aria-busy` until then. */
    arriving: boolean;
    asksPending: boolean;
    commentsError: boolean;
    commentsPending: boolean;
    /** The decisions beside the spec's blocks, in the spec's order; none beside any other
     *  document. */
    decisions: readonly DecisionMarginItem[];
    historicalAsks: Ask[];
    marginRef: RefObject<HTMLElement | null>;
    isClosed: boolean;
    issueError: boolean;
    owner: MarginOwner | undefined;
    issuePending: boolean;
    /** What the margin's compose kept for words of the open document (`AwayDraft.anchor`), which
     *  the margin draws while no compose is open there. */
    keptDrafts: readonly AwayDraft[];
    needsYou: Ask[];
    onSelectCard: (id: string, blockID?: string) => void;
    openAskCount: number;
    pendingActionIds: ReadonlySet<string>;
    pinned: DispatchEvent[];
    pinnedConversations: PinnedConversationCard[];
    pinnedIds: string[];
    resolvedThreads: Thread[];
    /** Retracted and withdrawn asks hidden behind the same toggle as resolved threads. */
    foldedAskCount: number;
    threads: Thread[];
    viewerLogin: string;
    visibleArtifact: Artifact | undefined;
  };
  placement: {
    blockPlacements: ReadonlyMap<string, MarkPlacement>;
    markPlacements: ReadonlyMap<string, MarkPlacement>;
  };
  selection: {
    expandedThreadKey: string | undefined;
    editingCommentId: string | undefined;
    savingCommentEditId: string | undefined;
    /** The reader's newest press on a mark of the document, once that mark has a card here: the
     *  card and the press's number (`MarginProvider`'s `focusRequest`). A press on the mark of the
     *  card already selected changes no selection, so `Margin.tsx` reads this to open Details for
     *  it. Undefined before any press, and while the pressed mark has no card. */
    focus?: { readonly itemId: string; readonly seq: number };
    hoveredItemId: string | undefined;
    hoveredMarkId: string | undefined;
    /** The address's landing on a card beside its document, keyed per navigation, once the
     *  margin holds that card (`useMarginSheet.ts`); undefined while the address names none. In
     *  the new issue page's Details, a closed drawer opens for it (`Margin.tsx`). */
    landedCard: string | undefined;
    /** The item marked by the address, distinguished from a reader's pick by `Margin.tsx`;
     *  see the module doc of `components/focus-place.ts`. */
    routeMarkedItemId: string | undefined;
    selectedItemId: string | undefined;
    showResolved: boolean;
  };
  sheet: {
    /** The accepted reader close, cleared by the next opening of that dialog. */
    closedByReader: (dialog: MarginDialog) => boolean;
    /** Back and Escape: refused while the thread's reply is out, until the send's deadline.
     *  Otherwise they close the thread and discard no reply, draft or refusal, as a Conversation
     *  phone thread's Back does: a send past its deadline goes on, and opening the thread again
     *  brings back what its reply kept (`useMarginSheet.closeThread`). */
    closeThread: () => void;
    expanded: boolean;
    /** That reply is out: Back holds. */
    replySending: boolean;
    thread: Thread | undefined;
    toggle: (expanded?: boolean) => void;
  };
  filter: {
    blockId: string | undefined;
    clear(): void;
  };
  tab: {
    set: (tab: MarginTab) => void;
    value: MarginTab;
  };
}

/** The document element's attribute that says a margin sheet stands expanded, which
 *  `styles.css` docks the editor's selection bar by. */
const SHEET_EXPANDED_ATTRIBUTE = "data-margin-sheet-expanded";

/**
 * The places the compact sheet gives its cards: none, so its cards stack from the top of their
 * column in the margin's own order rather than each wanting its mark's height (`useCardStack`).
 *
 * Below `xl` the sheet is a modal at the foot of the screen, over the document rather than
 * beside it, so no card of it stands beside its mark. And it is as tall as what it holds, up to
 * 85dvh, with its foot fixed to the screen's: a card placed against its mark from the sheet is
 * placed from a top that the card's own place moves, since that place sets the column's height,
 * the column's height the sheet's, and the sheet's height its top. Each placement asks for the
 * next, one render after another. Where a card's height leaves the sheet's growth and its
 * shrinking near even - one line fewer as its window widens - each pass moves it a few pixels,
 * the passes run past the renders React allows in a row (its error #185), and the margin stops
 * drawing. The column from `xl` up, and Details, have boxes their content does not size, and
 * keep their placements.
 */
const STACKED: ReadonlyMap<string, MarkPlacement> = new Map();

interface MarginSheetProps {
  /** The desktop margin is collapsed to its rail: the sheet stays mounted, hidden, holding only
   *  its composer. */
  collapsed?: boolean;
  desktopControl?: ReactNode;
  /** The sheet is the body of the new issue page's Details drawer (`Margin.tsx`'s
   *  `DetailsDrawer`): a box that scrolls inside the drawer at every width, with no sheet of its
   *  own below `xl`, which draws only what the page put in the margin's slot - the slot's fill,
   *  handed this sheet's content - and nothing while the page has put nothing there
   *  (R14). False everywhere else. */
  drawer?: boolean;
  model: MarginSheetModel;
}

/**
 * The document's review margin. Its groups, in this order (the layout rule of
 * `packages/dispatch/web/src/AGENTS.md`, dispatch://INFRA-5200):
 *
 * 1. Compact toggle: below `xl`, the sheet's handle and its Open / Close review panel button,
 *    one row at the foot of the screen while the sheet is collapsed.
 * 2. Tabs and desktop control: the margin's tabs, then the control that collapses the margin to
 *    its rail. The control is drawn from `xl` up only; below it the tabs have the row alone.
 * 3. Filter and Clear: while a reader has filtered the margin to one block from the document,
 *    "References for this block" and Clear filter, on a row of their own under the tabs; the
 *    words wrap inside their item, and Clear keeps its place at the row's end.
 * 4. Composer and content: the margin's compose, then the cards of the open tab, one per line.
 * 5. Phone thread: on a phone an opened thread is a full-screen view in place of the body, with
 *    its own composer at the foot; Back returns to the list.
 *
 * Below `xl` the margin is a sheet fixed at the foot of the screen, collapsed to its toggle or
 * expanded as a modal dialog up to 85dvh; from `xl` up it is a sticky column beside the
 * document. While it is expanded it publishes its height as `--margin-sheet-height`, and marks
 * the document element (`data-margin-sheet-expanded`), and below `80rem` the editor's selection
 * bar docks 12 px above the sheet's top edge (`styles.css`), so the bar neither covers the
 * sheet's controls nor leaves the reader's reach.
 */
export function MarginSheet({
  collapsed = false,
  desktopControl,
  drawer = false,
  model,
}: MarginSheetProps): ReactNode {
  const {
    actions,
    composer,
    items: {
      actionFailure,
      answeredAsksPending,
      arriving,
      asksPending,
      commentsError,
      commentsPending,
      decisions,
      historicalAsks,
      marginRef,
      isClosed,
      issueError,
      owner,
      issuePending,
      keptDrafts,
      openAskCount,
      pendingActionIds,
      pinned,
      pinnedConversations,
      pinnedIds,
      needsYou,
      onSelectCard,
      resolvedThreads,
      foldedAskCount,
      threads,
      viewerLogin,
      visibleArtifact,
    },
    filter,
    placement,
    selection,
    sheet,
    tab,
  } = model;
  const isCompactViewport = useMediaQuery(COMPACT_VIEWPORT_QUERY);
  const isPhoneViewport = useMediaQuery(drawer ? DETAILS_SHEET_QUERY : PHONE_VIEWPORT_QUERY);
  // Below `xl` the margin is a sheet at the foot of the screen, except in Details, which is the
  // same box at every width.
  const compactSheet = isCompactViewport && !drawer;
  // Details is on screen only while it is open: a composer mounted in a closed Details takes the
  // focus once the drawer opens for it (`Margin.tsx`), not while it is hidden.
  const marginDrawer = useMarginDrawer();
  const drawerOpen = marginDrawer?.open === true;
  const sidebarBoxRef = useMarginSidebarBoxRef();
  const sheetDragOrigin = useRef<number | undefined>(undefined);
  const sheetDragMoved = useRef(false);
  const reviewOpen = sheet.expanded && compactSheet;
  const restoreReview = useMarginDialogReturn(
    reviewOpen,
    COMPACT_VIEWPORT_QUERY,
    () => sheet.closedByReader("review") || model.readerNavigated()
  );
  const dialog = useDialog<HTMLElement>({
    onClose: () => sheet.toggle(false),
    open: reviewOpen,
    restoreFocusTo: restoreReview,
  });

  const reviewToggleLabel = `${sheet.expanded ? "Close" : "Open"} review panel (${openAskCount} open ${
    openAskCount === 1 ? "ask" : "asks"
  })`;
  // The selected thread stays in the model, with its reply's send name and draft, while Details
  // is closed. A hidden drawer hosts no phone modal.
  const phoneThread = !drawer || drawerOpen ? sheet.thread : undefined;
  if (phoneThread !== undefined && visibleArtifact === undefined) {
    throw new Error("A phone margin thread requires its visible artifact.");
  }
  const threadOpen = isPhoneViewport && phoneThread !== undefined;
  const restoreThread = useMarginDialogReturn(
    threadOpen,
    PHONE_VIEWPORT_QUERY,
    () =>
      sheet.closedByReader("thread") ||
      marginDrawer?.closedByReader() === true ||
      model.readerNavigated()
  );
  const threadDialog = useDialog<HTMLElement>({
    onClose: sheet.closeThread,
    open: threadOpen,
    restoreFocusTo: restoreThread,
  });
  // What the margin's own tabs give way to: the rail it collapses to, or a phone margin thread.
  const covered = collapsed || (isPhoneViewport && phoneThread !== undefined);
  // Collapsed below `xl`, the sheet is a bar fixed at the foot of the screen, in the foot's page
  // layer (`hooks/useFootInset.ts` lists the foot's layers and the elements in each), so the hook
  // holds its band, its box on the screen, and the floats keep clear of it. Expanded, it is a
  // modal sheet over the page, and adds nothing. The dialog's container is this same `<aside>`.
  useFootInset(dialog.containerRef, compactSheet && owner !== undefined && !sheet.expanded, "page");
  // How tall the sheet stands while it is the modal one, on the document element as
  // `--margin-sheet-height`. The editor's selection bar is no element of ours - the library
  // fixes it at the foot of a touch screen, where this sheet is - so `styles.css` lifts the bar
  // above the sheet by this height, and the reader can still send a selection of the document to
  // the margin's view while the panel is open (dispatch://INFRA-5200). A ResizeObserver on the
  // sheet publishes it, since the sheet's height follows its content up to 85dvh with no render
  // of this component: a card's own state, a picture loading, or the dvh changing as a phone's
  // toolbar collapses all change it.
  const modalSheet = compactSheet && sheet.expanded;
  useLayoutEffect(() => {
    const root = document.documentElement;
    const element = dialog.containerRef.current;
    if (!modalSheet || element === null) return;
    const publish = () => {
      const height = Math.round(element.getBoundingClientRect().height);
      root.style.setProperty("--margin-sheet-height", `${height}px`);
    };
    publish();
    const sizes = new ResizeObserver(publish);
    sizes.observe(element);
    return () => {
      sizes.disconnect();
      root.style.removeProperty("--margin-sheet-height");
    };
  }, [dialog.containerRef, modalSheet]);
  // Whether a sheet stands expanded, on the document element, which `styles.css` reads to dock
  // the editor's selection bar: by the sheet's own expanded state alone, in Details and the
  // column as in the compact sheet, the state its `data-expanded` says. An attribute rather than
  // a `:has()` search for the sheet: under one, every element the page adds would have the
  // browser search the whole document for it again.
  useLayoutEffect(() => {
    if (!sheet.expanded) return;
    document.documentElement.setAttribute(SHEET_EXPANDED_ATTRIBUTE, "");
    return () => {
      document.documentElement.removeAttribute(SHEET_EXPANDED_ATTRIBUTE);
    };
  }, [sheet.expanded]);

  return (
    <>
      {sheet.expanded && compactSheet ? (
        <div
          aria-hidden="true"
          className={`fixed inset-0 z-[9] ${backdrop50}`}
          onClick={() => sheet.toggle(false)}
        />
      ) : null}
      {/* biome-ignore lint/a11y/useAriaPropsSupportedByRole: aria-modal only applies while the compact review sheet is an open dialog */}
      <aside
        aria-label={compactSheet ? "Review panel" : "Review margin"}
        aria-modal={sheet.expanded && compactSheet ? true : undefined}
        className={
          drawer
            ? "min-h-0 flex-1 overflow-y-auto px-4 pt-1.5 pb-8"
            : `fixed inset-x-0 bottom-0 ${sheet.expanded && isCompactViewport ? "z-30" : "z-10"} border-t shadow-[0_-8px_24px_var(--color-sheet-shadow)] ${card} ${
                owner === undefined
                  ? "hidden"
                  : sheet.expanded
                    ? "max-h-[85dvh] overflow-y-auto p-4"
                    : "h-16 overflow-hidden"
              } xl:sticky xl:top-0 xl:block xl:h-dvh xl:max-h-dvh xl:w-full xl:overflow-y-auto xl:border-t-0 xl:border-l xl:p-4 xl:shadow-none`
        }
        data-expanded={sheet.expanded ? "true" : "false"}
        data-margin-sheet=""
        data-testid="margin-sheet"
        id="review-margin"
        ref={(element) => {
          dialog.containerRef.current = element;
          marginRef.current = element;
        }}
        role={sheet.expanded && compactSheet ? "dialog" : undefined}
      >
        {compactSheet ? (
          <>
            <div
              aria-hidden="true"
              className={`mx-auto mb-1 h-1 w-10 rounded-full ${dragHandleBg}`}
            />
            <button
              aria-expanded={sheet.expanded}
              aria-label={reviewToggleLabel}
              // The label starts on the page's own content edge, 24 px, which the body it
              // stands under keeps (`app.tsx`'s `p-6`): it stood 8 px inside it (the design's
              // Part 5, 21.2 rule 1; the triage's item 32).
              className={`flex h-16 w-full items-center justify-between px-6 text-left text-sm font-semibold ${textPrimaryOnSurface}`}
              onClick={() => {
                if (sheetDragMoved.current) {
                  sheetDragMoved.current = false;
                  return;
                }
                sheet.toggle();
              }}
              onPointerDown={(event) => {
                sheetDragOrigin.current = event.clientY;
              }}
              onPointerUp={(event) => {
                const origin = sheetDragOrigin.current;
                sheetDragOrigin.current = undefined;
                if (origin === undefined || Math.abs(event.clientY - origin) < 12) {
                  return;
                }
                sheetDragMoved.current = true;
                sheet.toggle(event.clientY < origin);
              }}
              type="button"
            >
              <span>Review ({openAskCount})</span>
            </button>
          </>
        ) : null}
        {/* The tabs and what they show. Mounted under a phone margin thread and under the
            collapsed rail too, holding only the composer then, so an unsent draft survives
            whatever the margin shows over it; a send it has out, and that send's refusal, are the
            held-send store's, and survive anything. */}
        <SheetBody
          className={sheet.expanded ? "px-4 pb-4 xl:px-0 xl:pb-0" : "hidden xl:block"}
          drawer={drawer}
          hidden={covered}
        >
          {covered ? null : (
            <>
              {/* Today's issue page draws its sidebar's groups here, above the tabs, while the
                  margin is a column (`useMarginSidebarBox`; the design's 11.2, and
                  `issue/IssuePage.tsx`: "the sidebar stands in it, above Comments and Pinned";
                  INFRA-6758's architect, 2026-11-30). Every other page leaves the box empty,
                  and an empty box takes no room. The groups take nothing from where a card
                  stands against its mark: the cards are placed from the start of their own
                  region, and a landing scrolls the margin so the linked card stands at its
                  mark, with the groups scrolled out of the way (`useCardHold.ts`). */}
              {compactSheet || drawer ? null : (
                <div
                  className={`mb-4 border-b pb-4 empty:hidden ${borderDefault}`}
                  data-margin-sidebar=""
                  ref={sidebarBoxRef}
                />
              )}
              <div className={`flex items-center justify-between border-b ${borderDefault}`}>
                <div className="flex" role="tablist">
                  {(owner?.kind === "document"
                    ? (["comments"] as MarginTab[])
                    : owner?.kind === "issue"
                      ? (["comments", "pinned"] as MarginTab[])
                      : []
                  ).map((name) => (
                    <button
                      aria-selected={tab.value === name}
                      className={
                        tab.value === name
                          ? `min-h-11 border-b-2 px-3 py-2 text-sm font-semibold ${activeTabIndicatorBorder} ${activeTabIndicatorText}`
                          : `min-h-11 px-3 py-2 text-sm ${textSecondaryOnSurface}`
                      }
                      key={name}
                      onClick={() => tab.set(name)}
                      role="tab"
                      type="button"
                    >
                      {name === "comments" ? "Comments" : "Pinned"}
                    </button>
                  ))}
                </div>
                {desktopControl === undefined ? null : (
                  <span className="hidden xl:block">{desktopControl}</span>
                )}
              </div>
              {owner === undefined ? (
                <p className={`pt-3 text-sm ${textMutedOnSurface}`}>
                  Open an issue or document to review its margin.
                </p>
              ) : null}
              {owner?.kind === "issue" && visibleArtifact === undefined && issuePending ? (
                <p className={`pt-3 text-sm ${textMutedOnSurface}`}>Loading margin…</p>
              ) : null}
              {owner?.kind === "issue" && visibleArtifact === undefined && issueError ? (
                <div className="pt-3">
                  <QueryError
                    message="Could not load this issue's margin."
                    onRetry={actions.onRetryIssue}
                  />
                </div>
              ) : null}
              {tab.value === "pinned" && owner?.kind === "issue" ? (
                <PinnedTab
                  conversations={pinnedConversations}
                  events={pinned}
                  onUnpin={actions.onUnpin}
                  onUnpinConversation={actions.onUnpinConversation}
                  pinnedIds={pinnedIds}
                />
              ) : null}
              {filter.blockId === undefined ? null : (
                <div
                  className={`mt-3 flex items-center justify-between gap-2 text-sm ${textMutedOnSurface}`}
                >
                  <span>References for this block</span>
                  <button
                    className={`min-h-11 font-medium ${textPrimaryOnSurface}`}
                    onClick={filter.clear}
                    type="button"
                  >
                    Clear filter
                  </button>
                </div>
              )}
            </>
          )}
          {/* Keyed by its document and its compose: a newer compose on the document is the host's
              move for the one before it, so it draws a composer of its own, which takes nothing
              of that compose's draft, while Send, a kind switch and a re-written mark keep the
              one the reader is writing in. */}
          {composer === undefined ? null : (
            <MarginComposerSlot
              composer={composer}
              hidden={tab.value !== "comments"}
              isClosed={isClosed}
              key={`${composer.anchor.artifact}:${composer.seq ?? ""}`}
              onClose={actions.closeComposer}
              onKindChange={actions.onComposerKindChange}
              onScreen={
                !covered &&
                tab.value === "comments" &&
                (drawer ? drawerOpen : sheet.expanded || !isCompactViewport)
              }
            />
          )}
          {/* With no compose open on the document, what the margin's compose kept for its words
              is drawn here: the compose that held it ended with nothing the reader pressed - a
              reload, a sign-in after a lapse, its issue's closing - and nothing else would show
              it until the next compose on the document. */}
          {composer === undefined && visibleArtifact !== undefined ? (
            <MarginKeptDrafts
              drafts={keptDrafts}
              hidden={tab.value !== "comments"}
              onDiscard={actions.discardKeptDraft}
            />
          ) : null}
          {tab.value === "comments" &&
          !covered &&
          owner !== undefined &&
          visibleArtifact !== undefined ? (
            <CommentsTab
              actionFailure={actionFailure}
              answeredAsksPending={answeredAsksPending}
              arriving={arriving}
              artifactSlug={visibleArtifact.slug}
              asksPending={asksPending}
              commentsError={commentsError}
              commentsPending={commentsPending}
              decisions={decisions}
              expandedThreadKey={selection.expandedThreadKey}
              editingCommentId={selection.editingCommentId}
              savingCommentEditId={selection.savingCommentEditId}
              onEditingChange={actions.onEditingChange}
              historicalAsks={historicalAsks}
              hoveredItemId={selection.hoveredItemId}
              hoveredMarkId={selection.hoveredMarkId}
              isClosed={isClosed}
              owner={owner}
              markPlacements={compactSheet ? STACKED : placement.markPlacements}
              blockPlacements={compactSheet ? STACKED : placement.blockPlacements}
              needsYou={needsYou}
              onAction={actions.onAction}
              onEdit={actions.onEdit}
              onRetryAction={actions.onRetryAction}
              onRetryAnsweredAsk={actions.onRetryAnsweredAsk}
              onRetryComments={actions.onRetryComments}
              onSelectCard={onSelectCard}
              onToggleResolved={actions.onToggleResolved}
              onToggleThread={actions.onToggleThread}
              pendingActionIds={pendingActionIds}
              resolvedThreads={resolvedThreads}
              foldedAskCount={foldedAskCount}
              selectedItemId={selection.selectedItemId}
              showResolved={selection.showResolved}
              threads={threads}
              viewerLogin={viewerLogin}
            />
          ) : null}
        </SheetBody>
        {isPhoneViewport &&
        phoneThread !== undefined &&
        owner !== undefined &&
        visibleArtifact !== undefined ? (
          <section
            aria-label="Thread"
            aria-modal="true"
            className={`fixed inset-0 z-20 flex flex-col ${card}`}
            role="dialog"
            ref={threadDialog.containerRef}
          >
            <header className={`flex items-center border-b px-4 py-3 ${borderDefault}`}>
              <button
                className={`min-h-11 text-sm font-medium disabled:cursor-not-allowed disabled:opacity-50 ${textPrimaryOnSurface}`}
                disabled={sheet.replySending}
                onClick={sheet.closeThread}
                type="button"
              >
                Back
              </button>
            </header>
            {/* Firefox makes a box that scrolls and holds controls a Tab stop of its own, which
                Chromium and WebKit do not: -1 takes that stop away. The thread's card holds its
                controls from its head to its foot, the Tab stops that bring each part into view,
                and the arrow keys scroll the box from any of them. */}
            <div className="min-h-0 flex-1 overflow-y-auto px-4" tabIndex={-1}>
              <ThreadCard
                actionFailure={actionFailure?.id === phoneThread.key ? actionFailure : undefined}
                artifactSlug={visibleArtifact.slug}
                className="min-h-full pb-32"
                composerClassName={`fixed inset-x-0 bottom-0 z-10 border-t px-4 pt-4 pb-2 ${FOOT_COMPOSER_FRAME_BOUND} ${card} ${borderDefault}`}
                expanded
                hovered={selection.hoveredMarkId === phoneThread.anchor?.mark_id}
                editingCommentId={selection.editingCommentId}
                savingCommentEditId={selection.savingCommentEditId}
                onEditingChange={actions.onEditingChange}
                isClosed={isClosed}
                onAction={actions.onAction}
                onEdit={actions.onEdit}
                onRetryAction={actions.onRetryAction}
                onSelect={() =>
                  onSelectCard(phoneThread.key, phoneThread.anchor?.block_id ?? undefined)
                }
                onToggle={sheet.closeThread}
                owner={owner}
                pendingAction={pendingActionIds.has(phoneThread.key)}
                replyMutationKey={marginReplySendKey(phoneThread.key)}
                thread={phoneThread}
                viewerLogin={viewerLogin}
              />
            </div>
          </section>
        ) : null}
      </aside>
    </>
  );
}

/**
 * The box under the sheet's head: the margin's tabs, its composer and its cards. Everywhere but
 * the new issue page's Details it is the sheet's own box. In Details it draws only what the page
 * put in the margin's slot (`margin-slot.tsx`), which is handed this content and answers what is
 * drawn in its place, and nothing while the page has put nothing there, so the content is drawn
 * once per load rather than plain first and again inside the page's panel (R14).
 */
function SheetBody({
  children,
  className,
  drawer,
  hidden,
}: {
  children: ReactNode;
  className: string;
  drawer: boolean;
  hidden: boolean;
}): ReactNode {
  const fill = useMarginSlotFill();
  if (!drawer) {
    return (
      <div className={className} hidden={hidden}>
        {children}
      </div>
    );
  }
  return fill === undefined ? null : <div hidden={hidden}>{fill(children)}</div>;
}
