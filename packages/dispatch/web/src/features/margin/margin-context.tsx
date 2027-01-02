import { type MutationKey, partialMatchKey, useQueryClient } from "@tanstack/react-query";
import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { isAnchorMissing } from "../../api/client";
import { causedByReader, firstFocusableIn, focusLost } from "../../components/focus-place";
import { useFocusGrant } from "../../components/reader-acts";
import {
  type AnchorRefusal,
  type ComposerAnchor,
  type ComposerKind,
  editorPlacement,
  markAnchor,
} from "../conversation/composer-model";
import { composerNameOf } from "../conversation/composer-names";
import {
  type HeldSend,
  type HeldSends,
  heldSends,
  useHeldSendsUnder,
} from "../conversation/held-sends";
import { awayDraftOf, type UnsentDrafts, unsentDraftsOf } from "../conversation/unsent-drafts";
import type {
  RecordMarkPlacement,
  RemarkOutcome,
  RemarkRefusal,
  RetypeOutcome,
  RetypeRefusal,
} from "../doc/editor";
import { detailsDialogOpeningFocus } from "../issue-page/reader-acts";
import { quoteInto } from "../threads/quote-reply";
import { endedWithoutVerdict } from "../writes/keyed-write";
import type { MarkPlacement, Thread, ThreadComment } from "./useMarginItems";

export interface DocumentBridge {
  artifactId: string;
  focusComment?(anchor: ComposerAnchor): void;
  focusBlock(blockId: string): void;
  focusMark(markId: string): void;
  removeMark(markId: string): void;
  remarkMark(
    markId: string,
    kind: ComposerKind,
    quote: string,
    placement: RecordMarkPlacement | "apart" | undefined
  ): RemarkOutcome;
  retypeMark(markId: string, kind: ComposerKind): RetypeOutcome;
  setActiveBlocks(blockIds: readonly string[]): void;
  setActiveMarks(markIds: readonly string[]): void;
  whenSent(timeoutMs: number): Promise<void>;
}

export interface ComposerBridge {
  keepDraft(): void;
  mutationKey: MutationKey;
}

const KIND_SWITCH_REFUSALS: Record<RetypeRefusal["refused"], string> = {
  missing:
    "That highlight is gone from the document. Close this composer and select the text again.",
  unmarkable:
    "A suggestion needs whole words inside one table cell. Comment or ask about this selection instead, or close this composer and select again.",
};

const DRAFT_KEPT = "Your draft is kept — select the text again to attach it.";

const REANCHOR_REFUSALS: Record<RemarkRefusal["refused"], (kind: ComposerKind) => string> = {
  ambiguous: (kind) =>
    `The words you selected read in more than one place with the same text around them, so nothing says which one this ${kind} is about. ${DRAFT_KEPT}`,
  gone: (kind) =>
    `The text you selected was changed or deleted, so this ${kind} has nothing to attach to. ${DRAFT_KEPT}`,
  unmarkable: (kind) =>
    `A suggestion needs whole words inside one table cell, so this ${kind} cannot be marked over the text you selected. ${DRAFT_KEPT}`,
  unplaceable: (kind) =>
    `The text you selected is still in the document, but no longer where you selected it, so this ${kind} cannot be attached on its own. ${DRAFT_KEPT}`,
  unremembered: (kind) =>
    `The words you selected read in more than one place, and nothing kept of where you selected them says which one this ${kind} is about. ${DRAFT_KEPT}`,
  unsurrounded: (kind) =>
    `The text around the words you selected changed, so nothing is left to say which reading of them this ${kind} is about. ${DRAFT_KEPT}`,
};

const DOCUMENT_CLOSED_REFUSAL = (kind: ComposerKind): string =>
  `The document you selected the text in is not open, so there is nothing here to attach this ${kind} to. Your draft is kept — open that document and send it again to attach it.`;

export const REANCHOR_IN_PROGRESS = (kind: ComposerKind): string =>
  `Re-attaching this ${kind} to the text you selected, and sending it again…`;

const REANCHOR_SEND_WAIT_MS = 5000;

export const BRIDGE_BIND_WAIT_MS = 10_000;

const QUOTE_KIND_SWITCH_REFUSAL =
  "This comment names its text by quote, with no highlight to change. Close this composer and select the text again.";

interface MarkComposeRequest {
  anchor: ComposerAnchor;
  kind: ComposerKind;
  quoteBlocks?: readonly string[];
}

interface DocumentComposeRequest {
  artifact: string;
  anchor?: ComposerAnchor;
  kind: ComposerKind;
  quoteBlocks?: readonly string[];
}

export interface DocumentCompose {
  readonly open: DocumentComposeRequest | undefined;
  readonly seq: number;
}

export interface ShownCompose {
  artifact: string;
  seq: number;
  source: "reader" | "stored";
  turnedAway: boolean;
}

const MARGIN_COMPOSER_SEND_KEY: MutationKey = ["margin-composer"];

export function marginComposeSendKey(artifactId: string): MutationKey {
  return [...MARGIN_COMPOSER_SEND_KEY, artifactId];
}

export function marginComposeKeptKey(artifactId: string): MutationKey {
  return [...MARGIN_COMPOSER_SEND_KEY, artifactId, "kept"];
}

export const MARGIN_REPLY_SEND_KEY: MutationKey = ["margin-thread-reply"];

export function marginReplySendKey(key: string): MutationKey {
  return [...MARGIN_REPLY_SEND_KEY, key];
}

export function useMarginHeldReplyIds(): ReadonlySet<string> {
  const held = useHeldSendsUnder(MARGIN_REPLY_SEND_KEY);
  return useMemo(
    () =>
      new Set(
        held.flatMap(({ request }) => (request.replyTo === null ? [] : [request.replyTo.id]))
      ),
    [held]
  );
}

export function heldMarginReply(
  thread: Thread,
  held: ReadonlySet<string>
): ThreadComment | undefined {
  return held.has(thread.key) ? thread.root.comment : thread.replies.find(({ id }) => held.has(id));
}

interface OpenCompose extends DocumentComposeRequest {
  reject(reason: Error): void;
  resolve(): void;
}

interface HeldCompose extends DocumentCompose {
  readonly open: OpenCompose | undefined;
}

export interface ZoomFilter {
  shows(blockId: string | null, markId: string | null): boolean;
}

interface MarginContextValue {
  anchorRefusal: AnchorRefusal | undefined;
  blockFilterId: string | undefined;
  blockPlacements: ReadonlyMap<string, MarkPlacement>;
  cancelCompose(artifact: string, seq: number): void;
  clearBlockFilter(): void;
  composeForDocument(
    artifact: string,
    quoteBlocks: readonly string[],
    source?: { snapshot: string; quote: string }
  ): Promise<void>;
  composeForMark(request: MarkComposeRequest): Promise<void>;
  composes: ReadonlyMap<string, DocumentCompose>;
  documentBridge: DocumentBridge | undefined;
  zoomFilter: ZoomFilter | undefined;
  filterToBlock(blockId: string): void;
  focusBlock(blockId: string): void;
  focusItemForMark(markId: string): void;
  focusRequest: { markId: string; seq: number } | undefined;
  grantComposeFocus(artifact: string): void;
  hoverItemForMark(markId: string | null): void;
  markPlacements: ReadonlyMap<string, MarkPlacement>;
  placementsReported: boolean;
  registerDocument(bridge: DocumentBridge | undefined): void;
  revealCompose(artifact: string): void;
  retypeCompose(artifact: string, kind: ComposerKind): string | undefined;
  selectItem(id: string): void;
  selectedItemId: string | undefined;
  setBlockPlacements(placements: ReadonlyMap<string, MarkPlacement>): void;
  setZoomFilter(filter: ZoomFilter | undefined): void;
  setHoveredItemId(id: string | undefined): void;
  setMarkItemIds(markItemIds: ReadonlyMap<string, string>): void;
  setMarkPlacements(placements: ReadonlyMap<string, MarkPlacement>): void;
  shownCompose: ShownCompose | undefined;
  composeFocus: { readonly artifact: string; readonly take: () => boolean } | undefined;
  withdrawPlacements(): void;
}

const unavailableMargin = (): never => {
  throw new Error("MarginProvider is required");
};

const MarginContext = createContext<MarginContextValue>({
  anchorRefusal: undefined,
  blockFilterId: undefined,
  blockPlacements: new Map(),
  cancelCompose: unavailableMargin,
  clearBlockFilter: unavailableMargin,
  composeForDocument: unavailableMargin,
  composeForMark: unavailableMargin,
  composes: new Map(),
  documentBridge: undefined,
  zoomFilter: undefined,
  filterToBlock: unavailableMargin,
  focusBlock: unavailableMargin,
  focusItemForMark: unavailableMargin,
  focusRequest: undefined,
  grantComposeFocus: unavailableMargin,
  hoverItemForMark: unavailableMargin,
  markPlacements: new Map(),
  placementsReported: false,
  registerDocument: unavailableMargin,
  revealCompose: unavailableMargin,
  retypeCompose: unavailableMargin,
  selectItem: unavailableMargin,
  selectedItemId: undefined,
  setBlockPlacements: unavailableMargin,
  setZoomFilter: unavailableMargin,
  setHoveredItemId: unavailableMargin,
  setMarkItemIds: unavailableMargin,
  setMarkPlacements: unavailableMargin,
  shownCompose: undefined,
  composeFocus: undefined,
  withdrawPlacements: unavailableMargin,
});

const MarginHover = createContext<{
  hoveredItemId: string | undefined;
  hoveredMarkId: string | undefined;
}>({ hoveredItemId: undefined, hoveredMarkId: undefined });

const ComposerRegistry = createContext<(composer: ComposerBridge) => () => void>(() => () => {});

const PlacementReports = createContext<(listener: () => void) => () => void>(() => () => {});

function giveWay(
  refused: HeldSend & { readonly status: "refused" },
  aside: MutationKey,
  store: HeldSends,
  unsent: UnsentDrafts
): void {
  if (endedWithoutVerdict(refused.refusal)) {
    store.setAside(refused.mutationKey, aside);
    return;
  }
  unsent.keepAway(composerNameOf(refused.mutationKey), awayDraftOf(refused));
  store.discard(refused.mutationKey);
}

const NO_PLACEMENTS: ReadonlyMap<string, MarkPlacement> = new Map();

function samePlacements(
  held: ReadonlyMap<string, MarkPlacement>,
  next: ReadonlyMap<string, MarkPlacement>
): boolean {
  if (held.size !== next.size) return false;
  const nextEntries = next.entries();
  for (const [id, { pos, top }] of held) {
    const entry = nextEntries.next();
    if (entry.done) return false;
    const [nextId, placement] = entry.value;
    if (nextId !== id || placement.pos !== pos || placement.top !== top) return false;
  }
  return true;
}

export function MarginProvider({ children }: { children: ReactNode }): ReactNode {
  const queryClient = useQueryClient();
  const store = heldSends(queryClient);
  const unsent = unsentDraftsOf(queryClient);
  const [blockFilterId, setBlockFilterId] = useState<string>();
  const [blockPlacements, setBlockPlacements] = useState(NO_PLACEMENTS);
  const [documentBridge, setDocumentBridge] = useState<DocumentBridge>();
  const [zoomFilter, setZoomFilter] = useState<ZoomFilter>();
  const [focusRequest, setFocusRequest] = useState<{ markId: string; seq: number }>();
  const [hoveredItemId, setHoveredItemId] = useState<string>();
  const [hoveredMarkId, setHoveredMarkId] = useState<string>();
  const [markPlacements, setMarkPlacements] = useState(NO_PLACEMENTS);
  const [placementsReported, setPlacementsReported] = useState(false);
  const [composes, setComposes] = useState<ReadonlyMap<string, DocumentCompose>>(() => new Map());
  const [shownCompose, setShownCompose] = useState<ShownCompose>();
  const [selectedItemId, setSelectedItemId] = useState<string>();
  const [anchorRefusal, setAnchorRefusal] = useState<AnchorRefusal>();
  const markItemIds = useRef<ReadonlyMap<string, string>>(new Map());
  const sequence = useRef(0);
  const remarked = useRef(new Set<string>());
  const recovering = useRef(new Set<string>());
  const heldComposes = useRef<ReadonlyMap<string, HeldCompose>>(new Map());
  const bridgeRef = useRef<DocumentBridge | undefined>(undefined);
  const bridgeWaiters = useRef(new Set<(bridge: DocumentBridge) => void>());
  const composers = useRef(new Map<string, ComposerBridge>());
  const reportListeners = useRef(new Set<() => void>());
  const focusGrant = useFocusGrant();
  const [composeFocus, setComposeFocus] = useState<MarginContextValue["composeFocus"]>();
  const grantComposeFocus = useCallback(
    (artifact: string) => {
      let source = document.activeElement;
      focusGrant.grant((into) => {
        if (source !== null && !source.isConnected && !causedByReader(source)) return false;
        if (!(into instanceof HTMLElement)) return false;
        if (detailsDialogOpeningFocus(into)) {
          source = into;
          return true;
        }
        const sheet = into.closest<HTMLElement>('[data-margin-sheet][role="dialog"]');
        const openingStop =
          into.matches('[data-testid="details-close"]') ||
          (sheet !== null && (into === sheet || into === firstFocusableIn(sheet, () => true)));
        if (openingStop) source = into;
        return openingStop;
      });
      setComposeFocus({
        artifact,
        take: () => {
          const lost =
            source !== null && source !== document.body && focusLost() && !causedByReader(source);
          return focusGrant.take() && !lost;
        },
      });
    },
    [focusGrant]
  );
  const show = useCallback(
    (artifact: string, turnedAway: boolean, source: ShownCompose["source"]) => {
      sequence.current += 1;
      grantComposeFocus(artifact);
      setShownCompose({ artifact, seq: sequence.current, source, turnedAway });
    },
    [grantComposeFocus]
  );
  const publishCompose = useCallback((artifact: string, compose: HeldCompose) => {
    const next = new Map(heldComposes.current).set(artifact, compose);
    heldComposes.current = next;
    setComposes(next);
  }, []);
  const unboundRemovals = useRef(new Map<string, Set<string>>());
  const removeMarkOf = useCallback((artifact: string, markId: string) => {
    const bridge = bridgeRef.current;
    if (bridge?.artifactId === artifact) {
      bridge.removeMark(markId);
      return;
    }
    const marks = unboundRemovals.current.get(artifact) ?? new Set<string>();
    unboundRemovals.current.set(artifact, marks.add(markId));
  }, []);
  const whenBridgeBinds = useCallback((): Promise<DocumentBridge | undefined> => {
    if (bridgeRef.current !== undefined) return Promise.resolve(bridgeRef.current);
    return new Promise<DocumentBridge | undefined>((resolve) => {
      const waiter = (bridge: DocumentBridge) => {
        bridgeWaiters.current.delete(waiter);
        clearTimeout(bound);
        resolve(bridge);
      };
      const bound = setTimeout(() => {
        bridgeWaiters.current.delete(waiter);
        resolve(bridgeRef.current);
      }, BRIDGE_BIND_WAIT_MS);
      bridgeWaiters.current.add(waiter);
    });
  }, []);
  const reanchor = useCallback(
    async (held: HeldSend & { status: "refused" }): Promise<void> => {
      const markId = held.request.anchor?.mark_id;
      if (markId === undefined || recovering.current.has(markId)) return;
      recovering.current.add(markId);
      try {
        setAnchorRefusal({ markId, text: REANCHOR_IN_PROGRESS(held.request.kind) });
        const bridge = await whenBridgeBinds();
        const current = store.get(held.mutationKey);
        if (current?.status !== "refused") return;
        const request = current.request;
        const anchor = request.anchor;
        if (anchor?.mark_id !== markId) return;
        const kind = request.kind;
        if (bridge === undefined || bridge.artifactId !== anchor.artifact) {
          setAnchorRefusal({ markId, text: DOCUMENT_CLOSED_REFUSAL(kind) });
          return;
        }
        const outcome = bridge.remarkMark(markId, kind, anchor.quote, editorPlacement(anchor));
        if ("refused" in outcome) {
          setAnchorRefusal({ markId, text: REANCHOR_REFUSALS[outcome.refused](kind) });
          return;
        }
        remarked.current.add(outcome.markId);
        setAnchorRefusal({ markId: outcome.markId, text: REANCHOR_IN_PROGRESS(kind) });
        store.readdress(held.mutationKey, {
          ...request,
          anchor: markAnchor(anchor.artifact, outcome),
        });
        await bridge.whenSent(REANCHOR_SEND_WAIT_MS);
        composers.current.get(composerNameOf(held.mutationKey))?.keepDraft();
        store.retry(held.mutationKey);
      } finally {
        recovering.current.delete(markId);
      }
    },
    [store, whenBridgeBinds]
  );
  useEffect(() => {
    const unsubscribe = store.subscribe(() => {
      for (const [artifact, { open, seq }] of heldComposes.current) {
        if (open === undefined || store.get(marginComposeSendKey(artifact)) === undefined) {
          continue;
        }
        publishCompose(artifact, { open: undefined, seq });
        open.resolve();
      }
    });
    const unlisten = store.onOutcome(({ kind, send }) => {
      const markId = send.request.anchor?.mark_id;
      if (markId === undefined || !partialMatchKey(send.mutationKey, MARGIN_COMPOSER_SEND_KEY)) {
        return;
      }
      if (kind !== "refused") {
        remarked.current.delete(markId);
        setAnchorRefusal((shown) => (shown?.markId === markId ? undefined : shown));
        if (kind === "discarded" && send.request.anchor !== undefined) {
          removeMarkOf(send.request.anchor.artifact, markId);
        }
        return;
      }
      if (
        send.status === "refused" &&
        isAnchorMissing(send.refusal) &&
        !remarked.current.has(markId)
      ) {
        void reanchor(send);
        return;
      }
      if (remarked.current.has(markId)) {
        setAnchorRefusal((shown) => (shown?.markId === markId ? undefined : shown));
      }
    });
    return () => {
      unsubscribe();
      unlisten();
    };
  }, [publishCompose, reanchor, removeMarkOf, store]);

  const compose = useCallback(
    (request: DocumentComposeRequest): Promise<void> =>
      new Promise<void>((resolve, reject) => {
        const { artifact } = request;
        const markId = request.anchor?.mark_id;
        const sendKey = marginComposeSendKey(artifact);
        const held = store.get(sendKey);
        if (held !== undefined && held.status !== "refused") {
          if (markId !== undefined) removeMarkOf(artifact, markId);
          show(artifact, true, "reader");
          reject(new Error("the open composer's send is out"));
          return;
        }
        if (held !== undefined) {
          composers.current.get(composerNameOf(sendKey))?.keepDraft();
          const typedOver = store.get(sendKey);
          giveWay(
            typedOver?.status === "refused" ? typedOver : held,
            marginComposeKeptKey(artifact),
            store,
            unsent
          );
        }
        const open = heldComposes.current.get(artifact)?.open;
        if (
          open !== undefined &&
          open.anchor === undefined &&
          request.anchor === undefined &&
          request.quoteBlocks !== undefined
        ) {
          setBlockFilterId(undefined);
          quoteInto(sendKey, request.quoteBlocks);
          show(artifact, false, "reader");
          resolve();
          return;
        }
        if (open !== undefined) {
          const openMarkId = open.anchor?.mark_id;
          if (openMarkId !== undefined) removeMarkOf(artifact, openMarkId);
          open.reject(new Error("replaced by a newer composer"));
        }
        sequence.current += 1;
        publishCompose(artifact, { open: { ...request, reject, resolve }, seq: sequence.current });
        if (request.quoteBlocks !== undefined) {
          setBlockFilterId(undefined);
          quoteInto(sendKey, request.quoteBlocks);
        }
        show(artifact, false, "reader");
      }),
    [publishCompose, removeMarkOf, show, store, unsent]
  );
  const composeForMark = useCallback(
    (request: MarkComposeRequest) => compose({ ...request, artifact: request.anchor.artifact }),
    [compose]
  );
  const composeForDocument = useCallback(
    (
      artifact: string,
      quoteBlocks: readonly string[],
      source?: { snapshot: string; quote: string }
    ) =>
      compose({
        artifact,
        anchor:
          source === undefined
            ? undefined
            : { artifact, quote: source.quote, source_snapshot: source.snapshot },
        kind: "comment",
        quoteBlocks,
      }),
    [compose]
  );
  const cancelCompose = useCallback(
    (artifact: string, seq: number) => {
      const compose = heldComposes.current.get(artifact);
      const open = compose?.open;
      if (open === undefined || compose?.seq !== seq) return;
      const markId = open.anchor?.mark_id;
      if (markId !== undefined) removeMarkOf(artifact, markId);
      publishCompose(artifact, { open: undefined, seq });
      open.reject(new Error("composer closed"));
    },
    [publishCompose, removeMarkOf]
  );
  const revealCompose = useCallback((artifact: string) => show(artifact, false, "stored"), [show]);
  const retypeCompose = useCallback(
    (artifact: string, kind: ComposerKind): string | undefined => {
      const compose = heldComposes.current.get(artifact);
      const open = compose?.open;
      const held = open === undefined ? store.get(marginComposeSendKey(artifact)) : undefined;
      const anchor = open?.anchor ?? held?.request.anchor;
      const current = open?.kind ?? held?.request.kind;
      if (anchor === undefined || current === kind) return undefined;
      if (anchor.mark_id === undefined) return QUOTE_KIND_SWITCH_REFUSAL;
      const bridge = bridgeRef.current;
      const outcome =
        bridge?.artifactId === artifact
          ? bridge.retypeMark(anchor.mark_id, kind)
          : { refused: "missing" as const };
      if ("refused" in outcome) {
        return KIND_SWITCH_REFUSALS[outcome.refused];
      }
      const retyped = markAnchor(anchor.artifact, outcome);
      if (compose?.open !== undefined) {
        publishCompose(artifact, {
          open: { ...compose.open, anchor: retyped, kind },
          seq: compose.seq,
        });
      } else if (held !== undefined) {
        store.readdress(held.mutationKey, { ...held.request, anchor: retyped, kind });
      }
      return undefined;
    },
    [publishCompose, store]
  );
  const focusItemForMark = useCallback((markId: string) => {
    sequence.current += 1;
    setFocusRequest({ markId, seq: sequence.current });
  }, []);
  const focusBlock = useCallback(
    (blockId: string) => {
      documentBridge?.focusBlock(blockId);
    },
    [documentBridge]
  );
  const hoverItemForMark = useCallback((markId: string | null) => {
    setHoveredMarkId(markId ?? undefined);
    setHoveredItemId(markId === null ? undefined : markItemIds.current.get(markId));
  }, []);
  const selectHoveredItem = useCallback((itemId: string | undefined) => {
    setHoveredMarkId(undefined);
    setHoveredItemId(itemId);
  }, []);
  const setMarkItemIds = useCallback((nextMarkItemIds: ReadonlyMap<string, string>) => {
    markItemIds.current = nextMarkItemIds;
  }, []);
  const withdrawPlacements = useCallback(() => {
    setBlockPlacements(NO_PLACEMENTS);
    setMarkPlacements(NO_PLACEMENTS);
    setPlacementsReported(false);
  }, []);
  const registerDocument = useCallback(
    (bridge: DocumentBridge | undefined) => {
      bridgeRef.current = bridge;
      setDocumentBridge(bridge);
      withdrawPlacements();
      if (bridge !== undefined) {
        const marks = unboundRemovals.current.get(bridge.artifactId);
        unboundRemovals.current.delete(bridge.artifactId);
        for (const markId of marks ?? []) bridge.removeMark(markId);
        for (const waiter of bridgeWaiters.current) waiter(bridge);
      }
    },
    [withdrawPlacements]
  );
  const registerComposer = useCallback((composer: ComposerBridge) => {
    const name = composerNameOf(composer.mutationKey);
    composers.current.set(name, composer);
    return () => {
      if (composers.current.get(name) === composer) composers.current.delete(name);
    };
  }, []);
  const listenToReports = useCallback((listener: () => void) => {
    reportListeners.current.add(listener);
    return () => {
      reportListeners.current.delete(listener);
    };
  }, []);
  const publishBlockPlacements = useCallback((placements: ReadonlyMap<string, MarkPlacement>) => {
    setBlockPlacements((held) => (samePlacements(held, placements) ? held : placements));
    setPlacementsReported(true);
    for (const listener of reportListeners.current) listener();
  }, []);
  const publishMarkPlacements = useCallback((placements: ReadonlyMap<string, MarkPlacement>) => {
    setMarkPlacements((held) => (samePlacements(held, placements) ? held : placements));
    setPlacementsReported(true);
  }, []);
  const filterToBlock = useCallback((blockId: string) => {
    setBlockFilterId(blockId);
  }, []);
  const clearBlockFilter = useCallback(() => {
    setBlockFilterId(undefined);
  }, []);
  const value = useMemo<MarginContextValue>(
    () => ({
      anchorRefusal,
      blockFilterId,
      blockPlacements,
      cancelCompose,
      clearBlockFilter,
      composeForDocument,
      composeForMark,
      composeFocus,
      composes,
      documentBridge,
      zoomFilter,
      filterToBlock,
      focusBlock,
      focusItemForMark,
      focusRequest,
      grantComposeFocus,
      hoverItemForMark,
      markPlacements,
      placementsReported,
      registerDocument,
      revealCompose,
      retypeCompose,
      selectItem: setSelectedItemId,
      selectedItemId,
      setBlockPlacements: publishBlockPlacements,
      setZoomFilter,
      setHoveredItemId: selectHoveredItem,
      setMarkItemIds,
      setMarkPlacements: publishMarkPlacements,
      shownCompose,
      withdrawPlacements,
    }),
    [
      anchorRefusal,
      blockFilterId,
      blockPlacements,
      cancelCompose,
      clearBlockFilter,
      composeForDocument,
      composeFocus,
      composeForMark,
      composes,
      documentBridge,
      zoomFilter,
      filterToBlock,
      focusBlock,
      focusItemForMark,
      focusRequest,
      grantComposeFocus,
      hoverItemForMark,
      markPlacements,
      placementsReported,
      publishBlockPlacements,
      publishMarkPlacements,
      registerDocument,
      revealCompose,
      retypeCompose,
      selectHoveredItem,
      selectedItemId,
      setMarkItemIds,
      shownCompose,
      withdrawPlacements,
    ]
  );
  const hover = useMemo(() => ({ hoveredItemId, hoveredMarkId }), [hoveredItemId, hoveredMarkId]);

  return (
    <ComposerRegistry.Provider value={registerComposer}>
      <PlacementReports.Provider value={listenToReports}>
        <MarginContext.Provider value={value}>
          <MarginHover.Provider value={hover}>{children}</MarginHover.Provider>
        </MarginContext.Provider>
      </PlacementReports.Provider>
    </ComposerRegistry.Provider>
  );
}

export function useMargin(): MarginContextValue {
  return useContext(MarginContext);
}

export function useMarginHover(): {
  hoveredItemId: string | undefined;
  hoveredMarkId: string | undefined;
} {
  return useContext(MarginHover);
}

export function useComposerRegistry(): (composer: ComposerBridge) => () => void {
  return useContext(ComposerRegistry);
}

export function usePlacementReports(): (listener: () => void) => () => void {
  return useContext(PlacementReports);
}
