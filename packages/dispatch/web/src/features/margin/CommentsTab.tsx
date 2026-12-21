import { type ReactNode, useCallback, useMemo, useRef } from "react";

import type { Ask } from "../../api/types";
import { EmptyState } from "../../components/EmptyState";
import { QueryError } from "../../components/QueryError";
import { useSending } from "../../hooks/useSending";
import { highlightRing, textPrimaryOnSurface } from "../../theme/classes";
import { borderDefault, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import type { ComposerAnchor, ComposerKind, ComposerOwner } from "../conversation/composer-model";
import { useHeldSend, useHeldSends } from "../conversation/held-sends";
import { DraftOffer, KIND_WORDS } from "../conversation/KeptDraftOffers";
import { MentionComposer } from "../conversation/MentionComposer";
import type { SaveCommentEdit } from "../conversation/send-request";
import type { AwayDraft } from "../conversation/unsent-drafts";
import { type OfferedDraft, stoppedOfferOf } from "../conversation/useKeptDrafts";
import { AskCard } from "../inbox/AskCard";
import { MarginReadTogether } from "../refs/reference-reads-together";
import { DecisionList } from "./DecisionCard";
import { marginComposeKeptKey, marginComposeSendKey, useMargin } from "./margin-context";
import { ThreadList } from "./ThreadList";
import type { CommentActionFailure } from "./useCommentActionQueue";
import type {
  DecisionMarginItem,
  MarginItemAction,
  MarginOwner,
  MarkPlacement,
  Thread,
} from "./useMarginItems";

/** The composer on the open document: the compose the reader has open, or the one the held-send
 *  store holds for the document - out, or refused - from Send on. At most one per document. */
export interface MarginComposer {
  anchor: ComposerAnchor;
  kind: ComposerKind;
  /** Where its sends go: the owner it was opened under. */
  owner: ComposerOwner;
  /** The compose it is, by the number it opened under (`DocumentCompose.seq`): the open compose,
   *  and after its Send the held send's, which keeps the number. A send held since before a
   *  reload has none. `MarginSheet` keys the composer by it, so each compose draws its own. */
  seq: number | undefined;
  /** A newer selection-bar action had to wait for its send. */
  turnedAway: boolean;
}

interface CommentsTabProps {
  actionFailure: CommentActionFailure | undefined;
  answeredAsksPending: boolean;
  /** The margin has not yet arrived on the document (`MarginSheetModel`'s `arriving`): the card
   *  list is `aria-busy` until it has. The tabs above the list stay outside it. */
  arriving: boolean;
  artifactSlug: string;
  commentsError: boolean;
  commentsPending: boolean;
  decisions: readonly DecisionMarginItem[];
  expandedThreadKey: string | undefined;
  editingCommentId: string | undefined;
  savingCommentEditId: string | undefined;
  onEditingChange(id: string | undefined): void;
  historicalAsks: Ask[];
  hoveredItemId: string | undefined;
  hoveredMarkId: string | undefined;
  isClosed: boolean;
  owner: MarginOwner;
  blockPlacements: ReadonlyMap<string, MarkPlacement>;
  markPlacements: ReadonlyMap<string, MarkPlacement>;
  needsYou: Ask[];
  onAction: (id: string, action: MarginItemAction) => void;
  onEdit: SaveCommentEdit;
  onRetryAction: () => void;
  onRetryAnsweredAsk: (() => void) | undefined;
  onRetryComments: () => void;
  onSelectCard: (id: string, blockID: string | undefined) => void;
  onToggleThread: (key: string) => void;
  onToggleResolved: () => void;
  pendingActionIds: ReadonlySet<string>;
  resolvedThreads: Thread[];
  foldedAskCount: number;
  selectedItemId: string | undefined;
  showResolved: boolean;
  threads: Thread[];
  viewerLogin: string;
}

/** The composer on the open document. `MarginSheet` keeps it mounted, hidden, under the Pinned
 *  tab, a phone margin thread and the rail the margin collapses to, so an unsent draft stays with
 *  it; a send it has out, and that send's refusal, are the held-send store's, so they stay with
 *  the document whatever unmounts the composer. On a closed issue a comment compose - one the
 *  selection bar opened by quote, since the closed document takes no mark - shows and sends; a
 *  suggestion or ask compose shows only its send or its refusal. While a newer selection-bar
 *  action waits on its send, it says so. A compose request, its live arrival, or an explicit reader
 *  opening grants its first autofocus (`composeFocus`). It waits until the composer is on screen:
 *  a compose can mount before the compact sheet, rail or Comments tab opens. Later openings keep
 *  the composer's autofocus-once state. See the module doc of `components/focus-place.ts`. */
export function MarginComposerSlot({
  composer,
  hidden,
  isClosed,
  onClose,
  onKindChange,
  onScreen,
}: {
  composer: MarginComposer;
  hidden: boolean;
  isClosed: boolean;
  /** The compose ends: by the reader's own Close, Escape or Discard (`byReader`), or as its send
   *  lands. */
  onClose: (composer: MarginComposer, byReader: boolean) => void;
  onKindChange: (artifact: string, kind: ComposerKind) => string | undefined;
  /** The reader can see it: the margin's tabs are not covered, the compact sheet is open, and the
   *  Comments tab shows. */
  onScreen: boolean;
}): ReactNode {
  const { anchorRefusal, composeFocus } = useMargin();
  const artifact = composer.anchor.artifact;
  const takeAutoFocus = useCallback(
    () => composeFocus?.artifact === artifact && composeFocus.take(),
    [artifact, composeFocus]
  );
  const sendKey = useMemo(
    () => marginComposeSendKey(composer.anchor.artifact),
    [composer.anchor.artifact]
  );
  // Where a stopped compose of this document waits once a newer compose took its place.
  const keptKey = useMemo(
    () => marginComposeKeptKey(composer.anchor.artifact),
    [composer.anchor.artifact]
  );
  const { sending } = useSending(sendKey);
  // That stopped compose as this compose offers it, with the presses that move it: Use my draft
  // carries it into this compose's own name at its words and in its kind, and Discard my draft
  // drops it where it waits. Built once per held send, so its words are worked out once.
  const store = useHeldSends();
  const keptAside = useHeldSend(keptKey);
  const owner = composer.owner;
  const stoppedAside = useMemo((): OfferedDraft | undefined => {
    const offer = stoppedOfferOf(keptAside);
    if (offer === undefined) return undefined;
    return {
      ...offer,
      drop: () => store.discard(keptKey),
      take: (at) => store.carryInto(keptKey, sendKey, { owner, replyTo: null }, at),
    };
  }, [keptAside, keptKey, owner, sendKey, store]);
  // `MentionComposer` calls `onSent` and then `onClose` as a send lands, whose landing hands the
  // focus on itself (its held Send).
  const sentJustNow = useRef(false);
  return (
    // The margin scrolls this into its scrollport when it opens: a composer the reader started
    // from the document renders at the top of the margin's scroll content, which can be thousands
    // of pixels above wherever the margin is parked.
    <div data-margin-composer="" hidden={hidden}>
      {composer.turnedAway && sending ? (
        <p className={`pt-3 text-sm ${textMutedOnSurfaceMuted}`} role="status">
          Still sending this one. Select the text again once it's sent.
        </p>
      ) : null}
      <MentionComposer
        anchor={composer.anchor}
        anchorRefusal={anchorRefusal}
        autoFocus={onScreen}
        box="margin-composer"
        closed={isClosed}
        frame="pt-3"
        kind={composer.kind}
        mutationKey={sendKey}
        onClose={() => {
          onClose(composer, !sentJustNow.current);
          sentJustNow.current = false;
        }}
        onSent={() => {
          sentJustNow.current = true;
        }}
        owner={composer.owner}
        replyTo={null}
        stoppedAside={stoppedAside}
        takeAutoFocus={takeAutoFocus}
        onKindChange={(kind) => onKindChange(composer.anchor.artifact, kind)}
      />
    </div>
  );
}

/**
 * What the margin's compose kept for words of the open document (`AwayDraft.anchor`), while no
 * compose is open on it (`useMarginSheet`'s `keptDrafts`). A reload, a sign-in after a lapse and
 * an issue's closing each end a compose with nothing the reader pressed, and the next compose on
 * the document would offer only the newest of its drafts, so the margin draws each here with the
 * words it was written for, the kind it was written as, and Discard my draft. A compose opened on
 * the document offers it beside its field, where Use my draft takes it in.
 */
export function MarginKeptDrafts({
  drafts,
  hidden,
  onDiscard,
}: {
  drafts: readonly AwayDraft[];
  hidden: boolean;
  onDiscard: (away: AwayDraft) => void;
}): ReactNode {
  const kept = drafts.filter(
    (away): away is AwayDraft & { anchor: ComposerAnchor } => away.anchor !== undefined
  );
  if (kept.length === 0) return null;
  return (
    <div className="space-y-3 pt-3" hidden={hidden}>
      {kept.map((away) => (
        <DraftOffer
          body={away.draft.body}
          drop={{ label: "Discard my draft", press: () => onDiscard(away) }}
          // The words each draft was written for, as the document has them: `anchor-quote`.
          key={`${away.anchor.mark_id ?? ""}:${away.anchor.occurrence ?? ""}:${away.anchor.quote}`}
          // Those words again, named in the line over the draft: `anchor-quote`.
          lead={`You wrote this draft${away.kind === undefined || away.kind === "comment" ? "" : ` as ${KIND_WORDS[away.kind]},`} for the words “${away.anchor.quote}”. It is kept here, and offered in the next compose you open on this document:`}
          replacement={away.draft.replacement}
        />
      ))}
    </div>
  );
}

export function MarginAskCard({
  artifactSlug,
  ask,
  owner,
  section,
  selected,
}: {
  artifactSlug: string;
  ask: Ask;
  owner: MarginOwner;
  /** Which group the card is listed under: an open ask waiting on the reader, or a decided one. */
  section: "needs-you" | "decided";
  selected: boolean;
}): ReactNode {
  return (
    <div
      aria-current={selected ? "true" : undefined}
      className={selected ? `rounded-xl ${highlightRing}` : undefined}
      data-margin-item={ask.id}
      data-margin-section={section}
    >
      <MarginReadTogether gathered={section === "needs-you"}>
        <AskCard
          ask={ask}
          artifactSlug={artifactSlug}
          documentLink={false}
          markRead
          owner={owner.kind === "document" ? owner : undefined}
          variant="compact"
        />
      </MarginReadTogether>
    </div>
  );
}

export function CommentsTab({
  actionFailure,
  answeredAsksPending,
  arriving,
  artifactSlug,
  commentsError,
  commentsPending,
  decisions,
  expandedThreadKey,
  editingCommentId,
  savingCommentEditId,
  onEditingChange,
  historicalAsks,
  hoveredItemId,
  hoveredMarkId,
  isClosed,
  owner,
  blockPlacements,
  markPlacements,
  needsYou,
  onAction,
  onEdit,
  onRetryAction,
  onRetryAnsweredAsk,
  onRetryComments,
  onSelectCard,
  onToggleResolved,
  onToggleThread,
  pendingActionIds,
  resolvedThreads,
  foldedAskCount,
  selectedItemId,
  showResolved,
  threads,
  viewerLogin,
}: CommentsTabProps): ReactNode {
  // Every ask card, open and decided, is one keyed list with the `Needs you` heading as an item
  // in it (the Inbox's pattern): an ask the reader answers moves from the open group to the
  // decided one within the same parent, so React moves its card rather than remounting it, and
  // the thread's reply the reader has started typing stays where they typed it.
  const decided = commentsError
    ? []
    : historicalAsks.filter((ask) => !needsYou.some((open) => open.id === ask.id));
  const askRows: ReactNode[] = [];
  if (needsYou.length > 0) {
    askRows.push(
      <h2 className={`text-sm font-semibold ${textPrimaryOnSurface}`} key="needs-you">
        Needs you
      </h2>
    );
  }
  for (const [section, asks] of [
    ["needs-you", needsYou],
    ["decided", decided],
  ] as const) {
    for (const ask of asks) {
      askRows.push(
        <MarginAskCard
          artifactSlug={artifactSlug}
          ask={ask}
          key={ask.id}
          owner={owner}
          section={section}
          selected={selectedItemId === ask.id || hoveredItemId === ask.id}
        />
      );
    }
    if (section === "needs-you" && asks.length > 0) {
      askRows.push(<hr className={borderDefault} key="needs-you-end" />);
    }
  }
  return (
    <div className="space-y-3 pt-3">
      <section
        aria-busy={arriving || undefined}
        aria-label="Margin review items"
        className="space-y-3"
      >
        {askRows}
        {onRetryAnsweredAsk === undefined ? null : (
          <QueryError
            message="Could not load this document's asks."
            onRetry={onRetryAnsweredAsk}
            retrying={answeredAsksPending}
          />
        )}
        {commentsError ? (
          <QueryError
            message="Could not load this document's comments."
            onRetry={onRetryComments}
          />
        ) : (
          <>
            <ThreadList
              actionFailure={actionFailure}
              artifactSlug={artifactSlug}
              expandedThreadKey={expandedThreadKey}
              editingCommentId={editingCommentId}
              savingCommentEditId={savingCommentEditId}
              onEditingChange={onEditingChange}
              hoveredItemId={hoveredItemId}
              hoveredMarkId={hoveredMarkId}
              isClosed={isClosed}
              blockPlacements={blockPlacements}
              markPlacements={markPlacements}
              onAction={onAction}
              onEdit={onEdit}
              onRetryAction={onRetryAction}
              onSelect={onSelectCard}
              onToggle={onToggleThread}
              onToggleResolved={onToggleResolved}
              pendingActionIds={pendingActionIds}
              resolvedThreads={resolvedThreads}
              selectedItemId={selectedItemId}
              foldedAskCount={foldedAskCount}
              showResolved={showResolved}
              owner={owner}
              threads={threads}
              viewerLogin={viewerLogin}
            />
            {/* Decisions stand beside an issue's spec alone (`useMarginItems`). */}
            {owner.kind === "issue" ? (
              <DecisionList
                blockPlacements={blockPlacements}
                decisions={decisions}
                hoveredItemId={hoveredItemId}
                isClosed={isClosed}
                issueKey={owner.key}
                onSelect={onSelectCard}
                selectedItemId={selectedItemId}
              />
            ) : null}
            {threads.length === 0 &&
            resolvedThreads.length === 0 &&
            historicalAsks.length === 0 &&
            needsYou.length === 0 &&
            decisions.length === 0 &&
            !commentsPending &&
            !answeredAsksPending ? (
              <EmptyState
                label="Margin review empty state"
                message="No comments, asks, or suggestions on this document."
              />
            ) : null}
          </>
        )}
      </section>
    </div>
  );
}
