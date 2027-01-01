import { itemFromSearch } from "@legion/contracts/dispatch-href";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type RefObject, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { NavigationType, useLocation, useNavigationType } from "react-router-dom";

import { artifactAtAddress, primarySpec } from "../../api/issue-cache";
import { issueQuery, whoAmIQuery } from "../../api/queries";
import type { Ask, IssueDetails } from "../../api/types";
import { useSending } from "../../hooks/useSending";
import { composerNameOf } from "../conversation/composer-names";
import { useHeldSend, useHeldSends } from "../conversation/held-sends";
import { type AwayDraft, useUnsentDrafts } from "../conversation/unsent-drafts";
import { keptForOtherWords, stoppedOfferOf } from "../conversation/useKeptDrafts";
import type { DecisionDocuments } from "../decision-card/change-anchor";
import { useProjectArtifact } from "../document/useProjectArtifact";
import { writePin } from "../issue/pin-write";
import { eventItemId } from "../issue/pins";
import { useIssuePageChoice } from "../issue-page/choice";
import { useMarginDrawer } from "../issue-page/margin-slot";
import { marginlessThreads, parseIssuePath, parseProjectPath } from "../refs/page-routes";
import { theReaderCameBack } from "../shell/PlaceAfterBack";
import { focusOnDocument } from "../shell/roving";
import { COMPACT_VIEWPORT_QUERY, PHONE_VIEWPORT_QUERY } from "../shell/useDialog";
import type { MarginComposer } from "./CommentsTab";
import type { MarginSheetModel } from "./MarginSheet";
import {
  heldMarginReply,
  marginComposeKeptKey,
  marginComposeSendKey,
  marginReplySendKey,
  useMargin,
  useMarginHeldReplyIds,
  useMarginHover,
} from "./margin-context";
import {
  composerOwner,
  type MarginItem,
  type MarginItemAction,
  type MarginTab,
  marginItemBlockId,
  marginItemId,
  marginItemMarkId,
  threadMarkId,
  useMarginCommentEdit,
  useMarginItems,
  useMarginOwner,
} from "./useMarginItems";
import { useMarginListeners } from "./useMarginListeners";
import { useMarginReply } from "./useMarginReply";

const NO_PHONE_REPLY = marginReplySendKey("");

export function isFoldedAsk(ask: Pick<Ask, "state" | "resolution">): boolean {
  const kind = ask.resolution?.kind;
  return (
    ask.state === "resolved" &&
    (kind === "retracted" || kind === "withdrawn" || kind === "declined")
  );
}

function marginIssueOf(
  issue: IssueDetails
): Pick<IssueDetails, "artifacts" | "key" | "primary_artifact_id"> & { closed: boolean } {
  return {
    artifacts: issue.artifacts,
    closed: issue.closed_at !== null,
    key: issue.key,
    primary_artifact_id: issue.primary_artifact_id,
  };
}

function focusedItemFor(
  items: readonly MarginItem[],
  request: { markId: string; seq: number } | undefined
): { itemId: string; seq: number } | undefined {
  if (request === undefined) {
    return undefined;
  }
  const item = items.find((candidate) => marginItemMarkId(candidate) === request.markId);
  return item === undefined ? undefined : { itemId: marginItemId(item), seq: request.seq };
}

export function useMarginSheet(
  addressActs: RefObject<AbortController | undefined>
): MarginSheetModel {
  const {
    blockFilterId,
    blockPlacements,
    cancelCompose,
    clearBlockFilter,
    composes,
    documentBridge,
    focusBlock,
    focusRequest,
    grantComposeFocus,
    markPlacements,
    placementsReported,
    retypeCompose,
    revealCompose,
    selectItem,
    selectedItemId,
    setHoveredItemId,
    setMarkItemIds,
    shownCompose,
  } = useMargin();
  const { hoveredItemId, hoveredMarkId } = useMarginHover();
  const store = useHeldSends();
  const queryClient = useQueryClient();
  const { hash, key: locationKey, pathname, search } = useLocation();
  const navigationType = useNavigationType();
  const address = `${pathname}${search}${hash}`;
  const previousLocation = useRef({ address, key: locationKey });
  const readerNavigation = useRef(false);
  readerNavigation.current =
    previousLocation.current.key !== locationKey &&
    !(navigationType === NavigationType.Replace && previousLocation.current.address !== address);
  useEffect(() => {
    previousLocation.current = { address, key: locationKey };
    readerNavigation.current = false;
  });
  const newPage = useIssuePageChoice()[0] === "outline";
  const issueRoute = marginlessThreads(pathname, newPage)
    ? undefined
    : parseIssuePath(pathname, search);
  const projectRoute = parseProjectPath(pathname, search);
  const documentRoute = projectRoute?.kind === "document" ? projectRoute : undefined;
  const owner = useMarginOwner();
  const drawer = useMarginDrawer();
  const issueKey = owner?.kind === "issue" ? owner.key : undefined;
  const documentArtifact = useProjectArtifact(documentRoute);
  const routeArtifactSlug = issueRoute?.kind === "artifact" ? issueRoute.slug : documentRoute?.slug;
  const queryItem = itemFromSearch(search);
  const drawerItem = drawer?.page?.routeItem({ hash, pathname, search });
  const routeItemId =
    drawer !== undefined
      ? drawerItem?.id
      : issueRoute?.kind === "ask" || issueRoute?.kind === "comment"
        ? issueRoute.id
        : (documentRoute?.item?.id ?? queryItem?.id);
  const routeItemBesideDocument = drawer === undefined || drawerItem?.besideDocument === true;
  const routeItemKey = routeItemId === undefined ? undefined : `${locationKey}:${routeItemId}`;

  const displayedSelectedItemId = selectedItemId ?? routeItemId;
  const [tab, setTab] = useState<MarginTab>("comments");
  const [expandedOwnerId, setExpandedOwnerId] = useState<string>();
  const [expandedThreadKey, setExpandedThreadKey] = useState<string>();
  useEffect(() => {
    const reset = () => setExpandedThreadKey(undefined);
    window.addEventListener("resize", reset);
    return () => window.removeEventListener("resize", reset);
  }, []);
  const [editingCommentId, setEditingCommentId] = useState<string>();
  const [sheetThread, setSheetThread] = useState<{ key: string; visit?: string }>();
  const [showResolved, setShowResolved] = useState(false);
  const readerClosed = useRef({ review: false, thread: false });
  const openReview = useCallback((ownerId: string) => {
    readerClosed.current.review = false;
    setExpandedOwnerId(ownerId);
  }, []);
  const heldReplyKeys = useMarginHeldReplyIds();
  const marginRef = useRef<HTMLElement>(null);
  const issue = useQuery({
    ...issueQuery(issueKey, newPage),
    enabled: issueKey !== undefined,
    select: marginIssueOf,
  });
  const viewer = useQuery(whoAmIQuery());
  const visibleArtifact =
    documentRoute === undefined
      ? routeArtifactSlug === undefined
        ? primarySpec(issue.data)
        : artifactAtAddress(issue.data?.artifacts, routeArtifactSlug)
      : documentArtifact.data;
  const asksRead = useMemo(
    () => ({
      everyAskAtOnce: newPage,
      issueRead: !issue.isPending,
    }),
    [issue.isPending, newPage]
  );
  const visibleArtifactId = visibleArtifact?.id;
  const shownArtifact =
    drawer !== undefined &&
    issue.data?.artifacts?.some((artifact) => artifact.id === shownCompose?.artifact) === true
      ? shownCompose?.artifact
      : undefined;
  const shownArtifactSend = useHeldSend(
    shownArtifact === undefined ? undefined : marginComposeSendKey(shownArtifact)
  );
  const composeArtifactId =
    shownArtifact !== undefined &&
    (composes.get(shownArtifact)?.open !== undefined || shownArtifactSend !== undefined)
      ? shownArtifact
      : visibleArtifactId;
  const composeElsewhere = composeArtifactId !== visibleArtifactId;
  const arrivalCompose =
    visibleArtifactId === undefined ? undefined : composes.get(visibleArtifactId)?.open;
  const documentCompose =
    composeArtifactId === undefined ? undefined : composes.get(composeArtifactId);
  const pendingCompose = documentCompose?.open;
  const keptAside = useHeldSend(
    composeArtifactId === undefined ? undefined : marginComposeKeptKey(composeArtifactId)
  );
  const unsent = useUnsentDrafts();
  const composeName =
    composeArtifactId === undefined ? "" : composerNameOf(marginComposeSendKey(composeArtifactId));
  const keptDrafts = unsent.useAway(composeName);
  const discardKeptDraft = useCallback(
    (away: AwayDraft) =>
      unsent.forgetAway(composeName, { anchor: away.anchor, replyTo: away.replyTo }),
    [composeName, unsent]
  );
  const asideOffered = useMemo(() => stoppedOfferOf(keptAside) !== undefined, [keptAside]);
  const composeOffers =
    pendingCompose !== undefined &&
    (asideOffered || keptForOtherWords(keptDrafts, pendingCompose.anchor, null) !== undefined);
  const removePin = useCallback(
    (id: string) => {
      if (owner?.kind === "issue") writePin(queryClient, owner.key, { id, op: "unpin" });
    },
    [owner, queryClient]
  );
  const unpin = useCallback(
    (eventId: number) => removePin(eventItemId({ id: eventId })),
    [removePin]
  );
  const placementsPublished =
    placementsReported &&
    visibleArtifact !== undefined &&
    documentBridge?.artifactId === visibleArtifact.id;
  const showsDocumentReply =
    !newPage ||
    ((issueRoute?.kind === "artifact" || placementsPublished) &&
      drawerItem?.besideDocument !== false);
  const shownDocument = showsDocumentReply ? visibleArtifactId : undefined;
  const [documentVisit, setDocumentVisit] = useState<{
    artifact: string | undefined;
    seq: number;
  }>({ artifact: undefined, seq: 0 });
  if (documentVisit.artifact !== shownDocument) {
    setDocumentVisit({ artifact: shownDocument, seq: documentVisit.seq + 1 });
  }
  const visitSeq =
    documentVisit.artifact === shownDocument ? documentVisit.seq : documentVisit.seq + 1;
  const documentReplyVisit =
    shownDocument === undefined ? undefined : `${visitSeq}:${shownDocument}`;
  const sheetThreadKey =
    sheetThread?.visit === undefined || sheetThread.visit === documentReplyVisit
      ? sheetThread?.key
      : undefined;
  const openThread = useCallback(
    (key: string, visit = newPage ? documentReplyVisit : undefined) => {
      readerClosed.current.thread = false;
      setSheetThread((open) =>
        open?.key === key && (open.visit === visit || open.visit === documentReplyVisit)
          ? open
          : { key, visit }
      );
    },
    [documentReplyVisit, newPage]
  );
  // kept for one release: compat-objects
  const readIssueKey = issue.data?.key;
  const primaryArtifactId = issue.data?.primary_artifact_id;
  const issueArtifacts = issue.data?.artifacts;
  const decisionDocuments = useMemo<DecisionDocuments | undefined>(
    () =>
      readIssueKey === undefined || primaryArtifactId === undefined
        ? undefined
        : { artifacts: issueArtifacts, key: readIssueKey, primary_artifact_id: primaryArtifactId },
    [issueArtifacts, primaryArtifactId, readIssueKey]
  );
  const {
    actionFailures,
    answeredAsksPending,
    commentsError,
    commentsFetching,
    commentsPending,
    decisions,
    editComment,
    items,
    marginItems,
    mutateItem,
    needsYou,
    pendingActionIds,
    openAskCount,
    pinned,
    pinnedAsksStatus,
    pinnedConversations,
    pinnedIds,
    resolvedThreads,
    retryAnsweredAsk,
    retryComments,
    retryItem,
    threads,
  } = useMarginItems(owner, tab, visibleArtifact, markPlacements, blockPlacements, blockFilterId, {
    asksRead,
    documentShown: placementsPublished,
    held: heldReplyKeys,
    // kept for one release: compat-objects
    issue: decisionDocuments,
    issueClosed: issue.data?.closed,
    newPage,
    pathname,
  });
  const { onEdit, savingCommentEditId } = useMarginCommentEdit(editComment);

  const askItems = useMemo(
    () =>
      items
        .filter((item): item is Extract<MarginItem, { kind: "ask" }> => item.kind === "ask")
        .map((item) => item.ask),
    [items]
  );
  const foldedAskCount = useMemo(
    () => askItems.filter((ask) => isFoldedAsk(ask)).length,
    [askItems]
  );
  const historicalAsks = useMemo(
    () => askItems.filter((ask) => showResolved || !isFoldedAsk(ask)),
    [askItems, showResolved]
  );
  const markItemIds = useMemo(() => {
    const ids = new Map<string, string>();
    for (const item of marginItems) {
      const markId = marginItemMarkId(item);
      if (markId !== undefined) {
        ids.set(markId, marginItemId(item));
      }
    }
    return ids;
  }, [marginItems]);
  useEffect(() => {
    setMarkItemIds(markItemIds);
    return () => setMarkItemIds(new Map());
  }, [markItemIds, setMarkItemIds]);
  const isClosed = owner?.kind === "document" ? false : issue.data?.closed === true;
  const ownerId =
    owner?.kind === "issue" ? owner.key : owner?.kind === "document" ? owner.artifactId : undefined;
  useEffect(() => {
    if (ownerId !== undefined) {
      setTab("comments");
    }
  }, [ownerId]);
  const threadsByKey = useMemo(
    () => new Map([...threads, ...resolvedThreads].map((thread) => [thread.key, thread])),
    [resolvedThreads, threads]
  );
  const phoneThread = sheetThreadKey === undefined ? undefined : threadsByKey.get(sheetThreadKey);
  const phoneReply = useMarginReply(phoneThread, {
    expanded: phoneThread !== undefined,
    held: heldReplyKeys,
  });
  const { sending: sheetReplySending, sendingNow: sheetReplySendingNow } = useSending(
    phoneReply.mutationKey ?? NO_PHONE_REPLY,
    { untilDeadline: true }
  );
  const closeThread = useCallback(() => {
    if (sheetReplySendingNow()) return;
    readerClosed.current.thread = true;
    setSheetThread(undefined);
  }, [sheetReplySendingNow]);
  const openCompactSheet = useCallback(() => {
    if (ownerId !== undefined && window.matchMedia(COMPACT_VIEWPORT_QUERY).matches) {
      openReview(ownerId);
    }
  }, [openReview, ownerId]);
  const selectedBlockFocus = useRef<string | undefined>(undefined);
  const pickedRoute = useRef<string | undefined>(undefined);
  const showMarginItem = useCallback(
    (id: string) => {
      selectItem(id);
      const thread = threadsByKey.get(id);
      if (thread?.resolved === true) setShowResolved(true);
      return thread;
    },
    [selectItem, threadsByKey]
  );
  const selectMarginItem = useCallback(
    (
      id: string,
      { openPhoneThread = true, visit }: { openPhoneThread?: boolean; visit?: string } = {}
    ) => {
      if (openPhoneThread) pickedRoute.current = routeItemKey;
      const thread = showMarginItem(id);
      if (thread === undefined) {
        setExpandedThreadKey(undefined);
        return;
      }
      if (ownerId !== undefined && window.matchMedia(PHONE_VIEWPORT_QUERY).matches) {
        if (openPhoneThread) {
          openReview(ownerId);
          openThread(thread.key, visit);
        } else if (owner?.kind === "document") {
          openReview(ownerId);
        }
        return;
      }
      setExpandedThreadKey(thread.key);
    },
    [openReview, openThread, owner, ownerId, routeItemKey, showMarginItem]
  );
  const onToggleThread = useCallback(
    (key: string) => {
      const thread = threadsByKey.get(key);
      if (thread === undefined) {
        return;
      }
      selectItem(key);
      if (thread.resolved) {
        setShowResolved(true);
      }
      const blockID = thread.anchor?.block_id;
      if (typeof blockID === "string") {
        selectedBlockFocus.current = undefined;
        focusBlock(blockID);
      }
      if (!thread.anchor?.orphaned) {
        const markId = threadMarkId(thread);
        if (markId !== undefined) {
          documentBridge?.focusMark(markId);
        }
      }
      if (ownerId !== undefined && window.matchMedia(PHONE_VIEWPORT_QUERY).matches) {
        if (expandedThreadKey === key) {
          setExpandedThreadKey(undefined);
          return;
        }
        openReview(ownerId);
        openThread(key);
        return;
      }
      setExpandedThreadKey((current) => (current === key ? undefined : key));
    },
    [
      documentBridge,
      expandedThreadKey,
      focusBlock,
      openReview,
      openThread,
      ownerId,
      selectItem,
      threadsByKey,
    ]
  );
  const sheetExpanded = ownerId !== undefined && expandedOwnerId === ownerId;
  const toggleSheet = useCallback(
    (expanded?: boolean) => {
      const nextExpanded = expanded ?? !sheetExpanded;
      readerClosed.current.review = !nextExpanded;
      if (nextExpanded && !sheetExpanded && composeArtifactId !== undefined) {
        grantComposeFocus(composeArtifactId);
      }
      setExpandedOwnerId(nextExpanded ? ownerId : undefined);
      if (!nextExpanded) {
        closeThread();
      }
    },
    [closeThread, composeArtifactId, grantComposeFocus, ownerId, sheetExpanded]
  );
  const closeComposer = useCallback(
    (composer: MarginComposer, returnToDocument = false) => {
      const { anchor, artifact } = composer;
      const atComposer =
        focusOnDocument() || document.activeElement?.closest("[data-margin-composer]") != null;
      if (
        returnToDocument &&
        anchor !== undefined &&
        composer.kind === "comment" &&
        documentBridge?.artifactId === artifact &&
        documentBridge.focusComment !== undefined &&
        atComposer &&
        sheetThreadKey === undefined
      ) {
        // Move the caret before the box disappears so its focus handoff has nothing to restore.
        documentBridge.focusComment(anchor);
        if (window.matchMedia(COMPACT_VIEWPORT_QUERY).matches) {
          readerClosed.current.review = false;
          setExpandedOwnerId(undefined);
          drawer?.setOpen(false, "automatic");
        }
      }
      if (composer.seq !== undefined) cancelCompose(artifact, composer.seq);
      store.discard(marginComposeSendKey(artifact));
    },
    [cancelCompose, documentBridge, drawer, sheetThreadKey, store]
  );
  const handledShownCompose = useRef<number | undefined>(undefined);
  useEffect(() => {
    if (shownCompose === undefined || handledShownCompose.current === shownCompose.seq) return;
    handledShownCompose.current = shownCompose.seq;
    setTab("comments");
    openCompactSheet();
  }, [openCompactSheet, shownCompose]);
  useEffect(() => {
    if (
      documentCompose?.open !== undefined &&
      isClosed &&
      documentCompose.open.kind !== "comment" &&
      !composeOffers
    ) {
      cancelCompose(documentCompose.open.artifact, documentCompose.seq);
    }
  }, [cancelCompose, composeOffers, documentCompose, isClosed]);
  const arrivedAt = useRef<string | undefined>(undefined);
  const [arrivedOn, setArrivedOn] = useState<string>();
  useEffect(() => {
    if (visibleArtifactId === undefined) {
      arrivedAt.current = undefined;
      setArrivedOn(undefined);
      return;
    }
    if (arrivedAt.current === visibleArtifactId || commentsPending) return;
    arrivedAt.current = visibleArtifactId;
    const sendKey = marginComposeSendKey(visibleArtifactId);
    const keptKey = marginComposeKeptKey(visibleArtifactId);
    const kept = store.get(keptKey);
    if (arrivalCompose === undefined && kept !== undefined && store.get(sendKey) === undefined) {
      store.setAside(keptKey, sendKey);
    }
    const answersArrival = addressActs.current?.signal.aborted !== true && !composeElsewhere;
    if (answersArrival && (store.get(sendKey) !== undefined || arrivalCompose !== undefined)) {
      revealCompose(visibleArtifactId);
    }
    setArrivedOn(visibleArtifactId);
  }, [
    addressActs,
    arrivalCompose,
    commentsPending,
    composeElsewhere,
    revealCompose,
    store,
    visibleArtifactId,
  ]);
  const heldReplyArrival = useRef<string | undefined>(undefined);
  const heldThread = useMemo(() => {
    if (documentReplyVisit === undefined || commentsPending) return undefined;
    for (const thread of threadsByKey.values()) {
      if (heldMarginReply(thread, heldReplyKeys) !== undefined) return thread.key;
    }
    return undefined;
  }, [commentsPending, documentReplyVisit, heldReplyKeys, threadsByKey]);
  const [recovery, setRecovery] = useState<{ thread: string; visit: string }>();
  const recoveredThread = recovery?.visit === documentReplyVisit ? recovery?.thread : undefined;
  const detailsClosedIn = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (drawer === undefined) return;
    if (drawer.open) detailsClosedIn.current = undefined;
    else if (drawer.closedByReader()) detailsClosedIn.current = documentReplyVisit;
  }, [documentReplyVisit, drawer]);
  useEffect(() => {
    if (documentReplyVisit === undefined) {
      heldReplyArrival.current = undefined;
      return;
    }
    if (heldReplyArrival.current === documentReplyVisit || heldThread === undefined) return;
    heldReplyArrival.current = documentReplyVisit;
    if (heldThread === sheetThreadKey || addressActs.current?.signal.aborted === true) return;
    setTab("comments");
    setRecovery({ thread: heldThread, visit: documentReplyVisit });
    selectMarginItem(heldThread, { visit: documentReplyVisit });
    if (drawer?.open === false && detailsClosedIn.current !== documentReplyVisit) {
      drawer.setOpen(true, "automatic");
    }
  }, [addressActs, documentReplyVisit, drawer, heldThread, selectMarginItem, sheetThreadKey]);
  const arriving = visibleArtifactId !== undefined && arrivedOn !== visibleArtifactId;
  const heldCompose = useHeldSend(
    composeArtifactId === undefined ? undefined : marginComposeSendKey(composeArtifactId)
  );
  const heldRequest = heldCompose?.request;
  const turnedAway =
    shownCompose?.turnedAway === true && shownCompose.artifact === composeArtifactId;
  const shownComposer = useMemo<MarginComposer | undefined>(() => {
    if (heldRequest !== undefined && composeArtifactId !== undefined) {
      return {
        anchor: heldRequest.anchor,
        artifact: composeArtifactId,
        kind: heldRequest.kind,
        owner: heldRequest.owner,
        seq: documentCompose?.seq,
        turnedAway,
      };
    }
    if (documentCompose?.open === undefined || owner === undefined) return undefined;
    const { anchor, artifact, kind } = documentCompose.open;
    return {
      anchor,
      artifact,
      kind,
      owner: composerOwner(owner),
      seq: documentCompose.seq,
      turnedAway: false,
    };
  }, [composeArtifactId, documentCompose, heldRequest, owner, turnedAway]);
  const documentItemId = documentRoute?.item?.id;
  useEffect(() => {
    if (documentItemId !== undefined && addressActs.current?.signal.aborted !== true) {
      openCompactSheet();
    }
  }, [addressActs, documentItemId, openCompactSheet]);
  useEffect(() => {
    if (blockFilterId === undefined) {
      return;
    }
    setTab("comments");
    openCompactSheet();
  }, [blockFilterId, openCompactSheet]);

  const handledFocusSequence = useRef<number | undefined>(focusRequest?.seq);
  useEffect(() => {
    if (focusRequest === undefined) {
      handledFocusSequence.current = undefined;
      return;
    }
    if (handledFocusSequence.current === focusRequest.seq) {
      return;
    }
    const item = marginItems.find(
      (candidate) => marginItemMarkId(candidate) === focusRequest.markId
    );
    if (item === undefined) {
      return;
    }
    handledFocusSequence.current = focusRequest.seq;
    selectMarginItem(marginItemId(item));
    setTab("comments");
    openCompactSheet();
    if (drawer !== undefined && !drawer.open) drawer.setOpen(true, "reader");
  }, [drawer, focusRequest, marginItems, openCompactSheet, selectMarginItem]);
  useEffect(() => {
    const selectedItems = [selectedItemId, hoveredItemId]
      .map((itemId) => marginItems.find((candidate) => marginItemId(candidate) === itemId))
      .filter((item): item is MarginItem => item !== undefined);
    const markIds = selectedItems
      .map((item) => marginItemMarkId(item))
      .filter((markId): markId is string => markId !== undefined);
    const blockIds = selectedItems.flatMap((item) => {
      const blockId = marginItemBlockId(item);
      return blockId === undefined ? [] : [blockId];
    });
    documentBridge?.setActiveMarks([...new Set(markIds)]);
    documentBridge?.setActiveBlocks(blockIds);
  }, [documentBridge, hoveredItemId, marginItems, selectedItemId]);

  const onAction = useCallback(
    (id: string, action: MarginItemAction) => {
      mutateItem({ id, kind: action });
    },
    [mutateItem]
  );
  useEffect(() => {
    const item = marginItems.find((candidate) => marginItemId(candidate) === selectedItemId);
    const blockId = item === undefined ? undefined : marginItemBlockId(item);
    if (blockId === undefined) {
      selectedBlockFocus.current = undefined;
      return;
    }
    if (selectedBlockFocus.current === blockId) {
      return;
    }
    selectedBlockFocus.current = blockId;
    if (selectedItemId !== routeItemId || !theReaderCameBack()) focusBlock(blockId);
  }, [focusBlock, marginItems, routeItemId, selectedItemId]);
  const onSelectCard = useCallback(
    (id: string) => {
      selectMarginItem(id);
      const item = marginItems.find((candidate) => marginItemId(candidate) === id);
      const markId = item === undefined ? undefined : marginItemMarkId(item);
      if (markId !== undefined) {
        documentBridge?.focusMark(markId);
      }
    },
    [documentBridge, marginItems, selectMarginItem]
  );
  const focus = focusedItemFor(marginItems, focusRequest);

  const appliedRouteItem = useRef<string | undefined>(undefined);
  const focusedRouteMark = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (routeItemId === undefined || routeItemKey === undefined) {
      appliedRouteItem.current = undefined;
      focusedRouteMark.current = undefined;
      return;
    }
    const item = marginItems.find((candidate) => marginItemId(candidate) === routeItemId);
    if (item === undefined) {
      return;
    }
    if (appliedRouteItem.current !== routeItemKey) {
      appliedRouteItem.current = routeItemKey;
      if (!routeItemBesideDocument) selectItem(routeItemId);
      else if (addressActs.current?.signal.aborted === true) showMarginItem(routeItemId);
      else selectMarginItem(routeItemId, { openPhoneThread: false });
    }
    const markId = marginItemMarkId(item);
    if (
      !routeItemBesideDocument ||
      markId === undefined ||
      !markPlacements.has(markId) ||
      focusedRouteMark.current === `${routeItemKey}:${markId}` ||
      documentBridge === undefined
    ) {
      return;
    }
    focusedRouteMark.current = `${routeItemKey}:${markId}`;
    if (!theReaderCameBack()) documentBridge.focusMark(markId);
  }, [
    addressActs,
    documentBridge,
    marginItems,
    markPlacements,
    routeItemBesideDocument,
    routeItemId,
    routeItemKey,
    selectItem,
    selectMarginItem,
    showMarginItem,
  ]);
  const landedCard =
    routeItemBesideDocument &&
    routeItemKey !== undefined &&
    marginItems.some((candidate) => marginItemId(candidate) === routeItemId)
      ? routeItemKey
      : undefined;

  useMarginListeners({
    composer: shownComposer,
    focus,
    margin: marginRef,
    onSelectCard,
    placementsPublished,
    routeItemBesideDocument,
    routeItemId,
    routeItemKey,
    setHoveredItemId,
    setTab,
    sheetExpanded: drawer === undefined ? sheetExpanded : drawer.open,
    tab,
    visibleArtifact,
  });

  return {
    readerNavigated: () => readerNavigation.current,
    actions: {
      onEditingChange: setEditingCommentId,
      closeComposer,
      discardKeptDraft,
      onAction,
      onComposerKindChange: retypeCompose,
      onEdit,
      onUnpin: unpin,
      onUnpinConversation: removePin,
      onRetryAction: retryItem,
      onRetryAnsweredAsk: retryAnsweredAsk,
      onRetryComments: retryComments,
      onRetryIssue: () => issue.refetch(),
      onToggleResolved: () => setShowResolved((current) => !current),
      onToggleThread,
    },
    composer: shownComposer,
    items: {
      actionFailures,
      answeredAsksPending,
      arriving,
      commentsError,
      commentsFetching,
      commentsPending,
      decisions,
      historicalAsks,
      keptDrafts,
      marginRef,
      isClosed,
      issueError: issue.isError,
      issueFetching: issue.isFetching,
      owner,
      issuePending: issue.isPending,
      needsYou,
      onSelectCard,
      openAskCount,
      pendingActionIds,
      pinned,
      pinnedAsksStatus,
      pinnedConversations,
      pinnedIds,
      resolvedThreads,
      foldedAskCount,
      threads,
      viewerLogin: viewer.data?.login ?? "",
      visibleArtifact,
    },
    filter: {
      blockId: blockFilterId,
      clear: clearBlockFilter,
    },
    placement: {
      blockPlacements,
      markPlacements,
    },
    recoveredReply: recoveredThread !== undefined,
    selection: {
      expandedThreadKey,
      editingCommentId,
      savingCommentEditId,
      hoveredItemId,
      hoveredMarkId,
      landedCard,
      routeMarkedItemId:
        (pickedRoute.current === routeItemKey ? undefined : routeItemId) ?? recoveredThread,
      selectedItemId: displayedSelectedItemId,
      showResolved,
    },
    sheet: {
      closedByReader: (dialog) => readerClosed.current[dialog],
      closeThread,
      expanded: sheetExpanded,
      reply: phoneThread === undefined ? undefined : phoneReply,
      replySending: sheetReplySending,
      thread: phoneThread,
      toggle: toggleSheet,
    },
    tab: {
      set: (next) => {
        if (next === "comments" && tab !== next && composeArtifactId !== undefined) {
          grantComposeFocus(composeArtifactId);
        }
        setTab(next);
      },
      value: tab,
    },
  };
}
