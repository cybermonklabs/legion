import { useQueryClient } from "@tanstack/react-query";
import { memo, type ReactNode, useCallback, useMemo } from "react";

import type { PageRead } from "../../api/page-error";
import { issueAsksQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { Ask } from "../../api/types";
import { EmptyState } from "../../components/EmptyState";
import { SectionError } from "../../components/SectionError";
import { useHeldThroughPress } from "../../hooks/useHeldThroughPress";
import { useSending } from "../../hooks/useSending";
import { highlightRing, textPrimaryOnSurface } from "../../theme/classes";
import { borderDefault, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import {
  type ComposerAnchor,
  type ComposerKind,
  type ComposerOwner,
  composerAnchorKey,
} from "../conversation/composer-model";
import { useHeldSend, useHeldSends } from "../conversation/held-sends";
import { DraftOffer, KIND_WORDS } from "../conversation/KeptDraftOffers";
import { MentionComposer } from "../conversation/MentionComposer";
import type { SaveCommentEdit } from "../conversation/send-request";
import type { AwayDraft } from "../conversation/unsent-drafts";
import { type OfferedDraft, stoppedOfferOf } from "../conversation/useKeptDrafts";
import { AskCard } from "../inbox/AskCard";
import { MarginReadTogether } from "../refs/reference-reads-together";
import { CardPlacesHeld } from "./card-stack";
import { DecisionList } from "./DecisionCard";
import { marginComposeKeptKey, marginComposeSendKey, useMargin } from "./margin-context";
import { ThreadList } from "./ThreadList";
import type { CommentAction, CommentActionFailure } from "./useCommentActionQueue";
import type {
  DecisionMarginItem,
  MarginItemAction,
  MarginOwner,
  MarkPlacement,
  Thread,
} from "./useMarginItems";

export interface MarginComposer {
  anchor?: ComposerAnchor;
  artifact: string;
  kind: ComposerKind;
  owner: ComposerOwner;
  seq: number | undefined;
  turnedAway: boolean;
}

interface CommentsTabProps {
  actionFailures: ReadonlyMap<string, CommentActionFailure>;
  answeredAsksReads: readonly PageRead[];
  answeredAsksPending: boolean;
  arriving: boolean;
  artifactSlug: string;
  commentsFailure: PageRead | undefined;
  decisionsFailure: PageRead | undefined;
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
  ownerRefused: boolean;
  blockPlacements: ReadonlyMap<string, MarkPlacement>;
  markPlacements: ReadonlyMap<string, MarkPlacement>;
  needsYou: Ask[];
  onAction: (id: string, action: MarginItemAction) => void;
  onEdit: SaveCommentEdit;
  onRetryAction: () => void;
  onSelectCard: (id: string, blockID: string | undefined) => void;
  onToggleThread: (key: string) => void;
  onToggleResolved: () => void;
  pendingActions: ReadonlyMap<string, CommentAction>;
  resolvedThreads: Thread[];
  foldedAskCount: number;
  selectedItemId: string | undefined;
  showResolved: boolean;
  threads: Thread[];
  viewerLogin: string;
}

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
  onClose: (composer: MarginComposer, byReader: boolean, emptyEscape?: boolean) => void;
  onKindChange: (artifact: string, kind: ComposerKind) => string | undefined;
  onScreen: boolean;
}): ReactNode {
  const { anchorRefusal, composeFocus } = useMargin();
  const artifact = composer.artifact;
  const takeAutoFocus = useCallback(
    () => composeFocus?.artifact === artifact && composeFocus.take(),
    [artifact, composeFocus]
  );
  const sendKey = useMemo(() => marginComposeSendKey(artifact), [artifact]);
  const keptKey = useMemo(() => marginComposeKeptKey(artifact), [artifact]);
  const { sending } = useSending(sendKey);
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
  return (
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
        onClose={(byReader, emptyEscape) => onClose(composer, byReader, emptyEscape)}
        onSent={() => {}}
        owner={composer.owner}
        replyTo={null}
        stoppedAside={stoppedAside}
        takeAutoFocus={takeAutoFocus}
        onKindChange={
          composer.anchor?.mark_id === undefined
            ? undefined
            : (kind) => onKindChange(artifact, kind)
        }
      />
    </div>
  );
}

export function MarginKeptDrafts({
  drafts,
  hidden,
  onDiscard,
}: {
  drafts: readonly AwayDraft[];
  hidden: boolean;
  onDiscard: (away: AwayDraft) => void;
}): ReactNode {
  if (drafts.length === 0) return null;
  return (
    <div className="space-y-3 pt-3" hidden={hidden}>
      {drafts.map((away) => (
        <DraftOffer
          body={away.draft.body}
          drop={{ label: "Discard my draft", press: () => onDiscard(away) }}
          key={away.anchor === undefined ? "" : composerAnchorKey(away.anchor)}
          lead={
            away.anchor === undefined
              ? "You wrote this draft on a saved version. It is kept here, and comes back in the next compose you open on this document:"
              : `You wrote this draft${away.kind === undefined || away.kind === "comment" ? "" : ` as ${KIND_WORDS[away.kind]},`} for the words “${away.anchor.quote}”. It is kept here, and offered in the next compose you open on this document:`
          }
          replacement={away.draft.replacement}
        />
      ))}
    </div>
  );
}

export const MarginAskCard = memo(function MarginAskCard({
  artifactSlug,
  ask,
  owner,
  section,
  selected,
}: {
  artifactSlug: string;
  ask: Ask;
  owner: MarginOwner;
  section: "needs-you" | "decided";
  selected: boolean;
}): ReactNode {
  const client = useQueryClient();
  const recordAnswer = useCallback(
    (id: string) => {
      if (!(client instanceof DispatchQueryClient)) return;
      const key =
        owner.kind === "issue"
          ? issueAsksQuery(owner.key).queryKey
          : ["artifact", owner.artifactId, "asks"];
      client.recordAskAnswer(key, id);
    },
    [client, owner]
  );
  return (
    <div
      aria-current={selected ? "true" : undefined}
      // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: the ring keeps the corner of the question's card, which keeps main's class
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
          onAnswered={recordAnswer}
          owner={owner.kind === "document" ? owner : undefined}
          showHighUrgency={section === "needs-you"}
          variant="compact"
        />
      </MarginReadTogether>
    </div>
  );
});

export function CommentsTab({
  actionFailures,
  answeredAsksPending,
  arriving,
  artifactSlug,
  commentsPending,
  expandedThreadKey,
  editingCommentId,
  savingCommentEditId,
  onEditingChange,
  hoveredItemId,
  hoveredMarkId,
  isClosed,
  owner,
  ownerRefused,
  blockPlacements,
  markPlacements,
  onAction,
  onEdit,
  onRetryAction,
  onSelectCard,
  onToggleResolved,
  onToggleThread,
  pendingActions,
  selectedItemId,
  showResolved,
  viewerLogin,
  ...current
}: CommentsTabProps): ReactNode {
  const { drawn, held, holdThroughPress } = useHeldThroughPress(current);
  const asksRefused = current.answeredAsksReads.some(({ kind }) => kind === "refused");
  const { decisions, resolvedThreads, threads } = ownerRefused ? current : drawn;
  const { answeredAsksReads, foldedAskCount, historicalAsks, needsYou } =
    ownerRefused || asksRefused ? current : drawn;
  const { commentsFailure } =
    ownerRefused || current.commentsFailure?.kind === "refused" ? current : drawn;
  const { decisionsFailure } =
    ownerRefused || current.decisionsFailure?.kind === "refused" ? current : drawn;
  const decided =
    commentsFailure !== undefined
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
        onPointerDownCapture={holdThroughPress}
      >
        {askRows}
        {answeredAsksReads.some(({ error }) => error !== undefined) ? (
          <SectionError message="Could not load this document's asks." reads={answeredAsksReads} />
        ) : null}
        {commentsFailure !== undefined ? (
          <SectionError
            message="Could not load this document's comments."
            reads={[commentsFailure]}
          />
        ) : (
          <CardPlacesHeld.Provider value={held}>
            <ThreadList
              actionFailures={actionFailures}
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
              pendingActions={pendingActions}
              resolvedThreads={resolvedThreads}
              selectedItemId={selectedItemId}
              foldedAskCount={foldedAskCount}
              showResolved={showResolved}
              owner={owner}
              threads={threads}
              viewerLogin={viewerLogin}
            />
            {}
            {decisionsFailure !== undefined ? (
              <SectionError
                message="Could not load this issue's decisions."
                reads={[decisionsFailure]}
              />
            ) : owner.kind === "issue" ? (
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
            decisionsFailure === undefined &&
            !commentsPending &&
            !answeredAsksPending ? (
              <EmptyState
                label="Margin review empty state"
                message="No comments, asks, or suggestions on this document."
              />
            ) : null}
          </CardPlacesHeld.Provider>
        )}
      </section>
    </div>
  );
}
