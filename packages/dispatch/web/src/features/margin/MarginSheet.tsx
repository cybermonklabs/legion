import { Button } from "@legion/design/components/Button";
import { Dialog, DialogPopup } from "@legion/design/components/Dialog";
import { Tab, TabList, TabPanel, Tabs } from "@legion/design/components/FoundationTabs";
import { OverlayModalProvider } from "@legion/design/components/overlay-layer";
import { SurfaceProvider } from "@legion/design/components/surface";
import { FOOT_COMPOSER_FRAME_BOUND, useFootInset } from "@legion/design/hooks/useFootInset";
import { useMediaQuery } from "@legion/design/hooks/useMediaQuery";
import { dragHandleBg, textPrimaryOnSurface } from "@legion/design/theme/classes";
import {
  borderDefault,
  card,
  railHoverBg,
  textMutedOnSurface,
} from "@legion/design/theme/shell-classes";
import {
  type ReactNode,
  type RefObject,
  useCallback,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";
import type { Artifact, Ask, DispatchEvent } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { PageWordsProvider } from "../../components/tooltips";
import type { ComposerKind } from "../conversation/composer-model";
import type { SaveCommentEdit } from "../conversation/send-request";
import type { AwayDraft } from "../conversation/unsent-drafts";
import {
  useMarginDrawer,
  useMarginDrawsSlot,
  useMarginRegistration,
} from "../issue-page/margin-slot";
import { COMPACT_VIEWPORT_QUERY, PHONE_VIEWPORT_QUERY } from "../shell/viewport-queries";
import {
  CommentsTab,
  type MarginComposer,
  MarginComposerSlot,
  MarginKeptDrafts,
} from "./CommentsTab";
import { marginReplySendKey, useMargin } from "./margin-context";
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
    hoveredItemId: string | undefined;
    hoveredMarkId: string | undefined;
    /** The address's landing on a card beside its document, keyed per navigation, once the
     *  margin holds that card (`useMarginSheet.ts`); undefined while the address names none. In
     *  the new issue page's Details, a closed drawer opens for it (`Margin.tsx`). */
    landedCard: string | undefined;
    /** The item marked by the address, distinguished from a reader's pick by `Margin.tsx`;
     *  see the module doc of `packages/design/src/components/focus-place.ts`. */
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
     *  brings back what its reply kept. */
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

interface MarginSheetProps {
  /** The desktop margin is collapsed to its rail: the sheet stays mounted, hidden, holding only
   *  its composer. */
  collapsed?: boolean;
  onCollapse?: () => void;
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
 * `packages/design/AGENTS.md`, "Layout", point 1):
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
 * the document element (`data-margin-sheet-expanded`). While Review's popup is open, its own
 * layer hosts the editor's operative selection bar and Define answer without moving the editor.
 * The layer makes no containing block for fixed descendants. Below `80rem` the bar still docks
 * 12 px above the sheet's top edge (`styles.css`), inside the popup's modal Tab and AT extent.
 */
export function MarginSheet({
  collapsed = false,
  onCollapse,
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
  const isPhoneViewport = useMediaQuery(PHONE_VIEWPORT_QUERY);
  // Below `xl` the margin is a sheet at the foot of the screen, except in Details, which is the
  // same box at every width.
  const compactSheet = isCompactViewport && !drawer;
  // Details is on screen only while it is open: a composer mounted in a closed Details takes the
  // focus once the drawer opens for it (`Margin.tsx`), not while it is hidden.
  const marginDrawer = useMarginDrawer();
  const drawerOpen = marginDrawer?.open === true;
  const sheetDragOrigin = useRef<number | undefined>(undefined);
  const sheetDragMoved = useRef(false);
  const reviewOpen = sheet.expanded && compactSheet;
  const restoreReview = useMarginDialogReturn(
    reviewOpen,
    COMPACT_VIEWPORT_QUERY,
    () => sheet.closedByReader("review") || model.readerNavigated()
  );
  const panelRef = useRef<HTMLElement | null>(null);
  const reviewToggle = useRef<HTMLButtonElement>(null);
  const reviewToggleLabel = `${sheet.expanded ? "Close" : "Open"} review panel (${openAskCount} open ${
    openAskCount === 1 ? "ask" : "asks"
  })`;
  // The selected thread stays in the model, with its reply's send name and draft, while Details
  // is closed. A hidden drawer hosts no phone modal.
  const phoneThread = phoneThreadOf(model, drawer, drawerOpen);
  if (phoneThread !== undefined && visibleArtifact === undefined) {
    throw new Error("A phone margin thread requires its visible artifact.");
  }
  // What the margin's own tabs give way to: the rail it collapses to, or a phone margin thread.
  const covered = collapsed || (isPhoneViewport && phoneThread !== undefined);
  // Collapsed below `xl`, the sheet is a bar fixed at the foot of the screen, in the foot's page
  // layer (`@legion/design/hooks/useFootInset` lists the foot's layers and the elements in each), so the hook
  // holds its band, its box on the screen, and the floats keep clear of it. Expanded, it is a
  // modal sheet over the page, and adds nothing.
  useFootInset(panelRef, compactSheet && owner !== undefined && !sheet.expanded, "page");
  // How tall the sheet stands while it is the modal one, on the document element as
  // `--margin-sheet-height`. The library fixes its bar to the viewport, even while Review hosts
  // it inside the popup, so `styles.css` lifts the bar above the sheet by this height. A reader's
  // preselection can then reach the margin through the bar while Review is open.
  // A ResizeObserver publishes it without a render of this component: a card's own state, a
  // picture loading, or the dvh changing as a phone's toolbar collapses can change the height.
  const modalSheet = compactSheet && sheet.expanded;
  useLayoutEffect(() => {
    const root = document.documentElement;
    const element = panelRef.current;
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
  }, [modalSheet, panelRef]);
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
    <ReviewPanel
      className={
        drawer
          ? "min-h-0 flex-1 overflow-y-auto px-4 pt-1 pb-8"
          : `border-t shadow-[var(--shadow-popup)] ${card} ${
              owner === undefined
                ? "hidden"
                : sheet.expanded
                  ? "max-h-[85dvh] overflow-y-auto p-4"
                  : "h-16 overflow-hidden"
            } xl:h-dvh xl:max-h-dvh xl:w-full xl:overflow-y-auto xl:border-t-0 xl:border-l xl:p-4 xl:shadow-none`
      }
      drawer={drawer}
      expanded={sheet.expanded}
      initialFocus={reviewToggle}
      label={compactSheet ? "Review panel" : "Review margin"}
      marginRef={marginRef}
      onClose={() => sheet.toggle(false)}
      open={reviewOpen}
      panelRef={panelRef}
      restoreFocusTo={restoreReview}
      thread={drawer ? undefined : model}
    >
      <Tabs
        className="contents"
        value={tab.value}
        onValueChange={(value) => {
          if (value === "comments" || value === "pinned") tab.set(value);
        }}
      >
        {compactSheet ? (
          <>
            <div
              aria-hidden="true"
              className={`mx-auto mb-1 h-1 w-10 rounded-full ${dragHandleBg}`}
            />
            <Button
              aria-expanded={sheet.expanded}
              aria-label={reviewToggleLabel}
              className={`h-16 w-full items-center justify-between px-4 text-left font-semibold ${textPrimaryOnSurface}`}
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
              ref={reviewToggle}
              type="button"
              variant="ghost"
            >
              <span>Review ({openAskCount})</span>
            </Button>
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
              <div className={`flex items-center justify-between border-b ${borderDefault}`}>
                <TabList className="border-b-0">
                  {(owner?.kind === "document"
                    ? (["comments"] as MarginTab[])
                    : owner?.kind === "issue"
                      ? (["comments", "pinned"] as MarginTab[])
                      : []
                  ).map((name) => (
                    <Tab className="min-h-11 px-3 py-2" key={name} value={name}>
                      {name === "comments" ? "Comments" : "Pinned"}
                    </Tab>
                  ))}
                </TabList>
                {onCollapse === undefined ? null : (
                  <Button
                    aria-label="Hide margin"
                    className={`hidden min-h-11 min-w-11 xl:inline-flex ${railHoverBg}`}
                    iconOnly
                    onClick={onCollapse}
                    variant="ghost"
                  >
                    <span aria-hidden="true">›</span>
                  </Button>
                )}
              </div>
              {owner === undefined ? (
                <p className={`pt-3 type-body ${textMutedOnSurface}`}>
                  Open an issue or document to review its margin.
                </p>
              ) : null}
              {owner?.kind === "issue" && visibleArtifact === undefined && issuePending ? (
                <p className={`pt-3 type-body ${textMutedOnSurface}`}>Loading margin…</p>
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
                <TabPanel value="pinned">
                  <PinnedTab
                    conversations={pinnedConversations}
                    events={pinned}
                    onUnpin={actions.onUnpin}
                    onUnpinConversation={actions.onUnpinConversation}
                    pinnedIds={pinnedIds}
                  />
                </TabPanel>
              ) : null}
              {filter.blockId === undefined ? null : (
                <div
                  className={`mt-3 flex items-center justify-between gap-2 type-body ${textMutedOnSurface}`}
                >
                  <span>References for this block</span>
                  <Button
                    className={`min-h-11 font-medium ${textPrimaryOnSurface}`}
                    onClick={filter.clear}
                    type="button"
                    variant="ghost"
                  >
                    Clear filter
                  </Button>
                </div>
              )}
            </>
          )}
          <TabPanel className="contents" keepMounted value="comments">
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
                markPlacements={placement.markPlacements}
                blockPlacements={placement.blockPlacements}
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
          </TabPanel>
        </SheetBody>
      </Tabs>
    </ReviewPanel>
  );
}

function phoneThreadOf(model: MarginSheetModel, drawer: boolean, drawerOpen: boolean) {
  return !drawer || drawerOpen ? model.sheet.thread : undefined;
}

/** The phone view belongs to its host popup's portal and focus tree, not the retained sheet. */
export function MarginPhoneThread({
  model,
  drawer,
}: {
  model: MarginSheetModel;
  drawer: boolean;
}): ReactNode {
  const {
    actions,
    items: {
      actionFailure,
      isClosed,
      onSelectCard,
      owner,
      pendingActionIds,
      viewerLogin,
      visibleArtifact,
    },
    selection,
    sheet,
  } = model;
  const isPhoneViewport = useMediaQuery(PHONE_VIEWPORT_QUERY);
  const marginDrawer = useMarginDrawer();
  const phoneThread = phoneThreadOf(model, drawer, marginDrawer?.open === true);
  const threadOpen = isPhoneViewport && phoneThread !== undefined;
  const restoreThread = useMarginDialogReturn(
    threadOpen,
    PHONE_VIEWPORT_QUERY,
    () =>
      sheet.closedByReader("thread") ||
      marginDrawer?.closedByReader() === true ||
      model.readerNavigated()
  );
  const popup = useRef<HTMLDivElement | null>(null);
  const focusReply = useCallback(
    () => popup.current?.querySelector<HTMLTextAreaElement>('textarea[aria-label="Reply"]') ?? true,
    []
  );
  if (
    !isPhoneViewport ||
    phoneThread === undefined ||
    owner === undefined ||
    visibleArtifact === undefined
  ) {
    return null;
  }
  return (
    <Dialog
      open={threadOpen}
      onOpenChange={(next, details) => {
        if (next) return;
        if (sheet.replySending) details.cancel();
        else sheet.closeThread();
      }}
      restoreFocusTo={restoreThread}
    >
      <DialogPopup
        aria-label="Thread"
        className={`inset-0 flex flex-col gap-0! p-0! ${card}`}
        initialFocus={focusReply}
        ref={popup}
        placement="bottom"
        render={<section />}
      >
        <header className={`flex items-center border-b px-4 py-3 ${borderDefault}`}>
          <Button
            className={`min-h-11 font-medium disabled:cursor-not-allowed disabled:opacity-50 ${textPrimaryOnSurface}`}
            disabled={sheet.replySending}
            onClick={sheet.closeThread}
            type="button"
            variant="ghost"
          >
            Back
          </Button>
        </header>
        {/* Firefox makes a box that scrolls and holds controls a Tab stop of its own, which
            Chromium and WebKit do not: -1 takes that stop away. The thread's card holds its
            controls from its head to its foot, the Tab stops that bring each part into view,
            and the arrow keys scroll the box from any of them. */}
        <div className="min-h-0 flex-1 overflow-y-auto px-4" tabIndex={-1}>
          <ThreadCard
            actionFailure={actionFailure?.id === phoneThread.key ? actionFailure : undefined}
            artifactSlug={visibleArtifact.slug}
            className="min-h-full pb-8"
            composerClassName={`fixed inset-x-0 bottom-0 z-popup-modal border-t px-4 pt-4 pb-2 ${FOOT_COMPOSER_FRAME_BOUND} ${card} ${borderDefault}`}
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
      </DialogPopup>
    </Dialog>
  );
}

/**
 * The margin owns its tabs, composer and cards. Details waits for the lazy page's typed
 * registration, then draws those cards above the page-owned panel stage under the page's
 * surface values. The same wrapper survives visibility and layout changes.
 */
export function SheetBody({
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
  const registration = useMarginRegistration();
  const drawsPanel = useMarginDrawsSlot();
  const panelHost = registration?.panelHost;
  const attachPanel = useCallback(
    (host: HTMLDivElement | null) => {
      if (host !== null) return panelHost?.(host);
    },
    [panelHost]
  );
  if (!drawer) {
    return (
      <div className={className} hidden={hidden}>
        {children}
      </div>
    );
  }
  return registration === undefined ? null : (
    <div hidden={hidden}>
      <SurfaceProvider looks={registration.looks}>
        <PageWordsProvider words={registration.words}>
          <div
            className={drawsPanel ? "flex min-w-0 flex-col gap-3" : "contents"}
            data-testid={drawsPanel ? "issue-margin" : undefined}
            ref={drawsPanel ? attachPanel : undefined}
          >
            {/* Anchored cards measure from this origin, so the panel stage is appended after
                the author-text-marked conversation, never above it. */}
            <div className="contents" {...registration.words.authorText}>
              {registration.documentUp ? children : null}
            </div>
          </div>
        </PageWordsProvider>
      </SurfaceProvider>
    </div>
  );
}

/** One retained body: ordinary document flow beside the page, and the foundation's modal
 *  host while the compact panel is expanded. Moving its container never remounts its children. */
function ReviewPanel({
  children,
  className,
  drawer,
  expanded,
  initialFocus,
  label,
  marginRef,
  onClose,
  open,
  panelRef,
  restoreFocusTo,
  thread,
}: {
  children: ReactNode;
  className: string;
  drawer: boolean;
  expanded: boolean;
  initialFocus: RefObject<HTMLButtonElement | null>;
  label: string;
  marginRef: RefObject<HTMLElement | null>;
  onClose: () => void;
  open: boolean;
  panelRef: RefObject<HTMLElement | null>;
  restoreFocusTo: () => HTMLElement | false;
  thread?: MarginSheetModel;
}): ReactNode {
  const content = useMarginContent(open);
  const { attachActionBarHost } = useMargin();
  const barLayer = useRef<HTMLElement | null>(null);
  const attachBarLayer = useCallback(
    (element: HTMLDivElement | null) => {
      barLayer.current = element;
      if (element === null) return;
      const release = attachActionBarHost(element);
      return () => {
        if (barLayer.current === element) barLayer.current = null;
        release();
      };
    },
    [attachActionBarHost]
  );
  const body = createPortal(
    <div
      className={className}
      data-expanded={expanded ? "true" : "false"}
      data-margin-sheet=""
      data-testid="margin-sheet"
      id="review-margin"
      ref={(element) => {
        panelRef.current = element;
        marginRef.current = element;
      }}
    >
      {children}
    </div>,
    content.container
  );
  if (drawer) {
    return (
      <>
        {body}
        <aside aria-label={label} className="contents" ref={content.ordinaryRef} />
      </>
    );
  }
  return (
    <>
      <Dialog
        open={open}
        onOpenChange={(next, details) => {
          if (next) return;
          // Define retains ProofDocument's React ancestry. Let its Base UI Escape handler close
          // that top popup before closing Review, even while focus stays in Review's composer.
          if (
            details.reason === "escape-key" &&
            barLayer.current?.querySelector("[data-define-popover][data-open]") != null
          ) {
            details.cancel();
            details.allowPropagation();
            return;
          }
          onClose();
        }}
        restoreFocusTo={restoreFocusTo}
      >
        <OverlayModalProvider modal={open}>
          {body}
          <aside
            aria-label={label}
            className="fixed inset-x-0 bottom-0 z-popup xl:sticky xl:top-0 xl:z-auto xl:block xl:w-full"
            hidden={content.inDialog}
            ref={content.ordinaryRef}
          />
          {open ? (
            <DialogPopup
              aria-label={label}
              backdrop={{ testId: "review-panel-backdrop" }}
              className="gap-0! border-0! p-0!"
              initialFocus={
                thread?.sheet.thread !== undefined &&
                window.matchMedia(PHONE_VIEWPORT_QUERY).matches
                  ? false
                  : initialFocus
              }
              placement="bottom"
              ref={content.popupRef}
            >
              <div className="contents" data-review-action-bar-host="" ref={attachBarLayer} />
              {thread === undefined ? null : <MarginPhoneThread drawer={false} model={thread} />}
            </DialogPopup>
          ) : null}
        </OverlayModalProvider>
      </Dialog>
      {!open && thread !== undefined ? <MarginPhoneThread drawer={false} model={thread} /> : null}
    </>
  );
}

/** The margin owns this container, not either host's React tree. Only its parent changes:
 *  ordinary hosts carry no Base UI portal or focus manager while the dialog is closed. */
export function useMarginContent(open: boolean) {
  const [container] = useState(() => {
    const element = document.createElement("div");
    element.className = "contents";
    return element;
  });
  const ordinaryElement = useRef<HTMLElement | null>(null);
  const ordinaryRef = useCallback((element: HTMLElement | null) => {
    ordinaryElement.current = element;
  }, []);
  const [popup, setPopup] = useState<HTMLElement | null>(null);
  const focused = useRef<HTMLElement | null>(null);
  // Capture before a host's closing commit can remove the focused node from the document.
  const previousOpen = useRef(open);
  if (previousOpen.current !== open) {
    const active = document.activeElement;
    focused.current = active instanceof HTMLElement && container.contains(active) ? active : null;
    previousOpen.current = open;
  }
  useLayoutEffect(() => {
    const host = open ? popup : ordinaryElement.current;
    if (host === null || container.parentElement === host) return;
    const active = document.activeElement;
    const preserve =
      active instanceof HTMLElement && container.contains(active) ? active : focused.current;
    focused.current = null;
    host.append(container);
    if (!open || host.closest("[inert], [hidden]") !== null) return;
    if (preserve?.isConnected) preserve.focus({ preventScroll: true });
  }, [container, open, popup]);
  useLayoutEffect(() => () => container.remove(), [container]);
  return { container, ordinaryRef, popupRef: setPopup, popup, inDialog: open && popup !== null };
}
