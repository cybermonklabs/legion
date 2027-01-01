import { Button, Tab, TabList, Tabs } from "@legion/design/ui";
import { type ReactNode, type RefObject, useCallback, useLayoutEffect, useRef } from "react";

import type { Artifact, Ask, DispatchEvent } from "../../api/types";
import { armHeldClick } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { useFocusOrigin } from "../../hooks/useFocusOrigin";
import { FOOT_COMPOSER_FRAME_BOUND, useFootInset } from "../../hooks/useFootInset";
import { dragHandleBg, textPrimaryOnSurface } from "../../theme/classes";
import { backdrop50, borderDefault, card, textMutedOnSurface } from "../../theme/shell-classes";
import type { ComposerKind } from "../conversation/composer-model";
import type { SaveCommentEdit } from "../conversation/send-request";
import type { AwayDraft } from "../conversation/unsent-drafts";
import { useMarginDrawer, useMarginSlotFill } from "../issue-page/margin-slot";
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
import { PinnedTab } from "./PinnedTab";
import { ThreadCard } from "./ThreadCard";
import type { PinnedAsksStatus } from "./useAnsweredAsks";
import { useCardReturn } from "./useCardReturn";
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
import type { CardListening } from "./useMarginListeners";
import type { MarginReply } from "./useMarginReply";

type MarginDialog = "review" | "thread";

export interface MarginSheetModel {
  readerNavigated: () => boolean;
  actions: {
    closeComposer: (composer: MarginComposer, returnToDocument?: boolean) => void;
    onAction: (id: string, action: MarginItemAction) => void;
    onComposerKindChange: (artifact: string, kind: ComposerKind) => string | undefined;
    onEdit: SaveCommentEdit;
    onRetryAction: () => void;
    discardKeptDraft: (away: AwayDraft) => void;
    onUnpin: (eventId: number) => void;
    onUnpinConversation: (id: string) => void;
    onRetryAnsweredAsk: (() => Promise<unknown>) | undefined;
    onRetryComments: () => Promise<unknown>;
    onRetryIssue: () => Promise<unknown>;
    onToggleThread: (key: string) => void;
    onEditingChange: (id: string | undefined) => void;
    onToggleResolved: () => void;
  };
  composer: MarginComposer | undefined;
  items: {
    actionFailures: ReadonlyMap<string, CommentActionFailure>;
    answeredAsksPending: boolean;
    arriving: boolean;
    commentsError: boolean;
    commentsFetching: boolean;
    commentsPending: boolean;
    decisions: readonly DecisionMarginItem[];
    historicalAsks: Ask[];
    listenForCards: CardListening;
    marginRef: RefObject<HTMLElement | null>;
    isClosed: boolean;
    issueError: boolean;
    issueFetching: boolean;
    owner: MarginOwner | undefined;
    issuePending: boolean;
    keptDrafts: readonly AwayDraft[];
    needsYou: Ask[];
    onSelectCard: (id: string, blockID?: string) => void;
    openAskCount: number;
    pendingActionIds: ReadonlySet<string>;
    pinned: DispatchEvent[];
    pinnedLoading: boolean;
    pinnedAsksStatus?: PinnedAsksStatus | undefined;
    pinnedConversations: PinnedConversationCard[];
    pinnedIds: string[];
    resolvedThreads: Thread[];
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
    landedCard: string | undefined;
    routeMarkedItemId: string | undefined;
    selectedItemId: string | undefined;
    showResolved: boolean;
  };
  recoveredReply?: boolean;
  sheet: {
    closedByReader: (dialog: MarginDialog) => boolean;
    closeThread: () => void;
    expanded: boolean;
    reply: MarginReply | undefined;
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

const SHEET_EXPANDED_ATTRIBUTE = "data-margin-sheet-expanded";

interface MarginSheetProps {
  collapsed?: boolean;
  // biome-ignore lint/plugin: a free element prop; the shared design's migration replaces it
  desktopControl?: ReactNode;
  drawer?: boolean;
  model: MarginSheetModel;
}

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
      actionFailures,
      answeredAsksPending,
      arriving,
      commentsError,
      commentsFetching,
      commentsPending,
      decisions,
      historicalAsks,
      listenForCards,
      marginRef,
      isClosed,
      issueError,
      issueFetching,
      owner,
      issuePending,
      keptDrafts,
      openAskCount,
      pendingActionIds,
      pinned,
      pinnedLoading,
      pinnedAsksStatus,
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
  const compactSheet = isCompactViewport && !drawer;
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
  const { containerRef: dialogRef } = useDialog<HTMLElement>({
    onClose: () => sheet.toggle(false),
    open: reviewOpen,
    restoreFocusTo: restoreReview,
  });
  const composeClosed = useRef(false);
  const { from: composeOpenerRef, onFocus: noteComposeOpener } = useFocusOrigin("first");
  const commentsTab = useRef<HTMLButtonElement>(null);
  const composeLeft = useFocusHandOff(() => {
    const opener = composeOpenerRef.current;
    return opener?.isConnected === true ? opener : commentsTab.current;
  }, composeClosed);
  const composeRef = useCallback(
    (element: HTMLElement | null) => {
      if (element !== null) {
        composeOpenerRef.current = null;
        composeClosed.current = false;
      }
      return composeLeft(element);
    },
    [composeLeft, composeOpenerRef]
  );

  const reviewToggleLabel = `${sheet.expanded ? "Close" : "Open"} review panel (${openAskCount} open ${
    openAskCount === 1 ? "ask" : "asks"
  })`;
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
  const threadCard = useCardReturn({
    listShown: drawer ? drawerOpen : sheet.expanded,
    margin: marginRef,
    openThread: phoneThread?.key,
    tab: tab.value,
    withoutCard: () => (sheet.closedByReader("thread") ? commentsTab.current : null),
  });
  const { containerRef: threadDialogRef } = useDialog<HTMLElement>({
    onClose: sheet.closeThread,
    open: threadOpen,
    restoreFocusTo: () => (restoreThread() === null ? null : threadCard.target()),
  });
  const covered = collapsed || (isPhoneViewport && phoneThread !== undefined);
  useFootInset(dialogRef, compactSheet && owner !== undefined && !sheet.expanded, "page");
  const modalSheet = compactSheet && sheet.expanded;
  useLayoutEffect(() => {
    const root = document.documentElement;
    const element = dialogRef.current;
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
  }, [dialogRef, modalSheet]);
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
          // biome-ignore lint/plugin: a numeric layer; the shared design's migration replaces it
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
            ? // biome-ignore lint/plugin: a spacing value outside the scale; the shared design's migration replaces it
              "min-h-0 flex-1 overflow-y-auto px-4 pt-1.5 pb-8"
            : // biome-ignore lint/plugin: numeric layers; the shared design's migration replaces them
              `fixed inset-x-0 bottom-0 ${sheet.expanded && isCompactViewport ? "z-30" : "z-10"} border-t shadow-[0_-8px_24px_var(--color-sheet-shadow)] ${card} ${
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
          dialogRef.current = element;
          marginRef.current = element;
          if (element === null) return;
          const stopListening = listenForCards(element);
          return () => {
            stopListening();
            dialogRef.current = null;
            marginRef.current = null;
          };
        }}
        role={sheet.expanded && compactSheet ? "dialog" : undefined}
      >
        {compactSheet ? (
          <>
            <div
              aria-hidden="true"
              className={`mx-auto mb-1 h-1 w-10 rounded-full ${dragHandleBg}`}
            />
            {/* biome-ignore lint/plugin: a native button; the shared design's migration replaces it */}
            <button
              aria-expanded={sheet.expanded}
              aria-label={reviewToggleLabel}
              className={`flex h-16 w-full items-center justify-between px-4 text-left text-sm font-semibold ${textPrimaryOnSurface}`}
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
        {}
        <SheetBody
          className={sheet.expanded ? "px-4 pb-4 xl:px-0 xl:pb-0" : "hidden xl:block"}
          drawer={drawer}
          hidden={covered}
          recoveredReply={model.recoveredReply === true}
        >
          {covered ? null : (
            <>
              <div className={`flex items-center justify-between border-b ${borderDefault}`}>
                <Tabs onValueChange={tab.set} value={tab.value}>
                  <TabList lineBelow={false}>
                    {(owner?.kind === "document"
                      ? (["comments"] as MarginTab[])
                      : owner?.kind === "issue"
                        ? (["comments", "pinned"] as MarginTab[])
                        : []
                    ).map((name) => (
                      <Tab
                        key={name}
                        ref={name === "comments" ? commentsTab : undefined}
                        value={name}
                      >
                        {name === "comments" ? "Comments" : "Pinned"}
                      </Tab>
                    ))}
                  </TabList>
                </Tabs>
                {desktopControl === undefined ? null : (
                  <span className="hidden xl:flex">{desktopControl}</span>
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
                    retryLabel={issueFetching ? "Retrying…" : "Retry"}
                    retrying={issueFetching}
                  />
                </div>
              ) : null}
              {tab.value === "pinned" && owner?.kind === "issue" ? (
                <PinnedTab
                  asksStatus={pinnedAsksStatus}
                  conversations={pinnedConversations}
                  events={pinned}
                  eventsLoading={pinnedLoading}
                  onUnpin={actions.onUnpin}
                  onUnpinConversation={actions.onUnpinConversation}
                  pinnedIds={pinnedIds}
                />
              ) : null}
              {filter.blockId === undefined ? null : (
                <div
                  className={`mt-3 flex items-center justify-between gap-2 text-sm xl:any-pointer-coarse:mt-4 ${textMutedOnSurface}`}
                >
                  <span>References for this block</span>
                  <Button
                    onClick={(event) => {
                      armHeldClick(event);
                      filter.clear();
                    }}
                    variant="ghost"
                  >
                    Clear filter
                  </Button>
                </div>
              )}
            </>
          )}
          {}
          {composer === undefined ? null : (
            // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the focus handler only notes where the focus first came into the compose from, for the compose's hand-off as it closes (`useFocusHandOff`), so the box needs no role of its own.
            <div
              className="contents"
              key={`${composer.artifact}:${composer.seq ?? ""}`}
              onFocus={noteComposeOpener}
              ref={composeRef}
            >
              <MarginComposerSlot
                composer={composer}
                hidden={tab.value !== "comments"}
                isClosed={isClosed}
                onClose={(closed, byReader, emptyEscape) => {
                  composeClosed.current = byReader;
                  actions.closeComposer(closed, !byReader || emptyEscape);
                }}
                onKindChange={actions.onComposerKindChange}
                onScreen={
                  !covered &&
                  tab.value === "comments" &&
                  (drawer ? drawerOpen : sheet.expanded || !isCompactViewport)
                }
              />
            </div>
          )}
          {}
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
              actionFailures={actionFailures}
              answeredAsksPending={answeredAsksPending}
              arriving={arriving}
              artifactSlug={visibleArtifact.slug}
              commentsError={commentsError}
              commentsFetching={commentsFetching}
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
              onSelectCard={(id, blockId) => {
                threadCard.pressed(id);
                onSelectCard(id, blockId);
              }}
              onToggleResolved={actions.onToggleResolved}
              onToggleThread={(key) => {
                threadCard.pressed(key);
                actions.onToggleThread(key);
              }}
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
          // biome-ignore lint/plugin: a native dialog section; the shared design's migration replaces it
          <section
            aria-label="Thread"
            aria-modal="true"
            // biome-ignore lint/plugin: a numeric layer; the shared design's migration replaces it
            className={`fixed inset-0 z-20 flex flex-col ${card}`}
            role="dialog"
            ref={threadDialogRef}
          >
            <header className={`flex items-center border-b px-4 py-3 ${borderDefault}`}>
              <Button onClick={sheet.closeThread} pending={sheet.replySending} variant="ghost">
                Back
              </Button>
            </header>
            {}
            <div className="min-h-0 flex-1 overflow-y-auto px-4" tabIndex={-1}>
              <ThreadCard
                actionFailure={actionFailures.get(phoneThread.key)}
                artifactSlug={visibleArtifact.slug}
                // biome-ignore lint/plugin: a spacing value outside the scale; the shared design's migration replaces it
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
                reply={sheet.reply}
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

function SheetBody({
  children,
  className,
  drawer,
  hidden,
  recoveredReply,
}: {
  children: ReactNode;
  className: string;
  drawer: boolean;
  hidden: boolean;
  recoveredReply: boolean;
}): ReactNode {
  const fill = useMarginSlotFill();
  if (!drawer) {
    return (
      <div className={className} hidden={hidden}>
        {children}
      </div>
    );
  }
  return fill === undefined ? null : <div hidden={hidden}>{fill(children, recoveredReply)}</div>;
}
