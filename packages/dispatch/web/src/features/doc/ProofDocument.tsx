import type {
  Artifact,
  ArtifactText,
  Ask,
  AskWithTrees,
  RequirementCoverage,
  Version,
} from "@legion/contracts";
import { decodeBlockId } from "@legion/contracts/dispatch-block-ref";
import { isIdPrefix } from "@legion/contracts/dispatch-text-rules";
import { Button, IconButton, PaletteScope, TextButton } from "@legion/design/ui";
import type { AnchoredBlockHost } from "@legion/proof-editor";
import { quoteAnchor } from "@legion/proof-editor/display";
import { createEditingSession, type EditingSession } from "@legion/proof-editor/editing-session";
import { bindRemoteMarks, FRAGMENT_NAME } from "@legion/proof-editor/roots";
import type {
  DocumentConnection,
  PendingState,
  RefusalOutcome,
} from "@legion/proof-editor/transport";
import { installPagehideSave } from "@legion/proof-editor/unload-fallback";
import { queryOptions, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useEffectEvent,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { Link, useLocation, useNavigate } from "react-router-dom";
import { versionsNewestFirst } from "../../api/artifact-version";
import {
  api,
  isArtifactDeleted,
  isDocumentLive,
  isDocumentLoads,
  isDocumentNewerContent,
  isDocumentRemoved,
  isDocumentSchemaError,
  isDocumentUnloadable,
} from "../../api/client";
import {
  artifactBlocksQuery,
  artifactQueryOptions,
  issueAsksQuery,
  issueDocumentAsksQuery,
  type SignedInUser,
} from "../../api/queries";
import {
  invalidateWaitingForPaused,
  lastReadContext,
  replaceQueryData,
} from "../../api/query-client";
import { useReadBound } from "../../api/read-bound";
import { backgroundRead, readContext, readingAs } from "../../api/read-purpose";
import type { ShownArtifact } from "../../api/read-shapes";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { armHeldClick } from "../../components/held-press";
import { TruncatedText } from "../../components/TruncatedText";
import { useTooltips } from "../../components/tooltips";
import { keyTokens, useKeymap, useKeymapScope } from "../../hooks/keymap";
import { COMPACT_VIEWPORT_QUERY } from "../../hooks/useDialog";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { copyText } from "../../lib/clipboard";
import { badgeMed, pageFailedText, pageLabelChip } from "../../theme/classes";
import {
  dangerText,
  linkHoverText,
  linkText,
  pageInkText,
  pageMutedText,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import {
  ArtifactDropZone,
  ArtifactUploadRow,
  CLOSED_ISSUE_UPLOAD_REFUSAL,
  useArtifactUpload,
} from "../artifacts/ArtifactUpload";
import type { AskAnswered } from "../ask-body/ask-writes";
import { editorPlacement, markAnchor } from "../conversation/composer-model";
import { AskCard } from "../inbox/AskCard";
import { DefinePopover } from "../inbox/DefinePopover";
import { KeptEditsPanel } from "../kept-edits/KeptEdits";
import { keptInputSettled, recordShownDocument } from "../kept-edits/kept-rows";
import { useMargin, type ZoomFilter } from "../margin/margin-context";
import type { MarginOwner } from "../margin/useMarginItems";
import { blockFragment } from "../refs/block-reference";
import { canOpenLink, useLinkOpener } from "../refs/link-open";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { PlainText } from "../refs/plain-text";
import { ReadTogether } from "../refs/reference-reads-together";
import { watchPicturePath } from "../refs/reference-target";
import { buildDispatchReference, type DocumentOwner, documentRoute } from "../refs/routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { documentSourceOf } from "../refs/text-references";
import { entryNow, theReaderCameBack } from "../shell/PlaceAfterBack";
import {
  DOCUMENT_PLACE,
  heldKeysNow,
  leaveCursor,
  leftCursor,
  onHeldKeys,
  onLeaving,
} from "../shell/typing-hold";
import { doubtedNote } from "../writes/keyed-write";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { AnchoredThread } from "./AnchoredThread";
import { AskBlockCard } from "./AskBlockCard";
import { aDialogIsOpen, afterTheLastDialog } from "./after-dialogs";
import type { RequirementBlockHost } from "./ask-block";
import { watchBlockPlaces } from "./block-places";
import { useBuildBehind } from "./build-behind";
import { ChangeView } from "./ChangeView";
import {
  type ConnectionState,
  colorForLogin,
  SCHEMA_REFUSAL_DELAYS_MS,
  type ShownPending,
} from "./connection";
import { DispatchBusy } from "./DispatchBusy";
import { DocumentInsertions } from "./DocumentInsertions";
import { DocumentRefPicker } from "./DocumentRefPicker";
import { defineKey, documentPlace, useDocumentDefine } from "./document-define";
import { documentFoldEntry, documentFoldStore } from "./document-folds";
import { classifyIssueQueryParagraph, DocumentParagraphs } from "./document-paragraphs";
import { documentQuoteKey, useDocumentQuoteReply } from "./document-quote";
import { DocumentReferences } from "./document-references";
import type { EditorConstruction, EditorHandle, EditorOptions } from "./editor";
import { EditorTableControls, useEditorTableFrames } from "./editor-table-frames";
import { useFollowedHash } from "./followed-hash";
import { HeldKeysLine, type TextIs } from "./HeldKeysLine";
import type { Highlight } from "./highlight";
import { useKeptServedAsks } from "./kept-served-asks";
import { cursorLeftIn, returnToTheCursor } from "./left-cursor";
import {
  liveTextQueryOptions,
  readLiveTextAnew,
  refreshReadsBesideText,
  useTextAgainOnFocus,
} from "./live-text";
import { drawLostDocumentLine } from "./lost-document-line";
import {
  blockOffsets,
  blockPlacements as collectBlockPlacements,
  composerKindFor,
  markPlacements,
  selectionBarKindFor,
} from "./marks";
import { NameVersionDialog } from "./NameVersionDialog";
import { createPendingWaiter } from "./pending-waiter";
import { refocusWhenSettled } from "./refocus-when-settled";
import { RequirementMarks } from "./requirement-marks";
import { DocumentRuntime } from "./runtime";
import { compiledBlockSchema, compiledSchemaCreatable } from "./schema";
import { readLineText, useSpecMarks } from "./spec-marks";
import { type AskBlockHost, type ServedAsk, servedAskOfBlock } from "./typed-block-drawing";
import { UnsavedInput } from "./UnsavedInput";
import { VersionView } from "./VersionView";

const DEFINE_IN_EDITOR_KEYS = "$mod+Alt+y";

export const DOCUMENT_DRAWN_ATTRIBUTE = "data-document-drawn";

function linkedBlock(hash: string): string | undefined {
  return hash.startsWith("#b-") ? decodeBlockId(hash.slice(3)) : undefined;
}

const READER_ZOOM = { readerZoom: true } as const;

function isReaderZoom(state: unknown): boolean {
  return (
    typeof state === "object" &&
    state !== null &&
    "readerZoom" in state &&
    state.readerZoom === true
  );
}

function editorZoom(handle: EditorHandle): ZoomFilter | undefined {
  if (!handle.zoomActive()) return undefined;
  return { shows: (blockId, markId) => handle.zoomShows(blockId, markId) };
}

function followedAddress(hash: string): string | undefined {
  const entry = entryNow();
  return entry === undefined ? undefined : `${entry} ${hash}`;
}

const AWAITED_ZOOM: ZoomFilter = { shows: () => false };

function addressZoom(live: boolean): ZoomFilter | undefined {
  return live && linkedBlock(window.location.hash) !== undefined ? AWAITED_ZOOM : undefined;
}

const CONTROL_CHARACTERS = /\p{Cc}/gu;

type OwnerAsk = Ask & Pick<AskWithTrees, "question_tree">;

export const ownerAsksQueryOptions = (
  artifactId: string,
  issueKey: string | null,
  isSpec = false
) => {
  const { queryKey, queryFn } =
    issueKey === null
      ? {
          queryKey: ["artifact", artifactId, "asks"],
          queryFn: () => api.listArtifactAsks(artifactId),
        }
      : isSpec
        ? issueDocumentAsksQuery(issueKey, artifactId)
        : issueAsksQuery(issueKey);
  return queryOptions<OwnerAsk[], Error, OwnerAsk[], string[]>({ queryKey, queryFn });
};

interface AdmissionBlock {
  readonly kind: "repair" | "rebuild" | "newer" | "removed" | "deleted" | "failed";
  readonly message: string;
}

function admissionBlock(error: unknown): AdmissionBlock {
  const message = error instanceof Error ? error.message : String(error);
  if (isDocumentSchemaError(error)) {
    return { kind: "repair", message };
  }
  if (isDocumentUnloadable(error)) {
    return { kind: "rebuild", message };
  }
  if (isDocumentNewerContent(error)) {
    return { kind: "newer", message };
  }
  if (isDocumentRemoved(error)) {
    return { kind: "removed", message };
  }
  if (isArtifactDeleted(error)) {
    return { kind: "deleted", message };
  }
  return { kind: "failed", message };
}

const NEWER_CONTENT_RELOAD_MS = 60_000;

const FIRST_SYNC_WAIT_MS = 2_500;
function editorAccess(
  page: boolean,
  isClosed: boolean,
  schemaReadOnly: boolean
): NonNullable<EditorOptions["access"]> {
  if (!page) {
    return "read";
  }
  if (isClosed) {
    return "comment";
  }
  return schemaReadOnly ? "read" : "edit";
}

export interface DocumentToolbar {
  artifactId: string;
  connection: ConnectionState;
  pending: ShownPending | undefined;
  isNamingVersion: boolean;
  requestNamedVersion(): void;
  copyBlockLink(): Promise<boolean>;
  versions: Version[];
  versionCount?: number | undefined;
  approvedVersion?: number | undefined;
}

export interface ProofDocumentProps {
  anchoredThread?: {
    readonly blockId: string;
    readonly children: ReactNode;
    readonly markId: string | null;
  };
  artifact: ShownArtifact;
  closeComparison?: (() => void) | undefined;
  factsInHeader?: boolean;
  firstTextTiming?: string;
  onFirstText?: (hasWords: boolean) => void;
  highlight: Highlight | undefined;
  highlightTerm?: string;
  hostedBlockId?: string;
  insertions?: "files" | "menus";
  isClosed: boolean;
  owner: MarginOwner;
  showDiff: boolean;
  onAskAnswered?: AskAnswered;
  onBusy?(): void;
  onEditorConstructed?(editor: Pick<EditorHandle, "view">): void;
  onEditorHandle?(handle: EditorHandle | undefined): void;
  onToolbarChange?(toolbar: DocumentToolbar | undefined): void;
  onUnavailable?(reason: string): void;
  onVersionChange(version: number | null): void;
  requirementCoverage?: {
    readonly requirements: readonly RequirementCoverage[] | undefined;
  };
  surface?: "page" | "pane";
  undo?: EditorOptions["undo"];
  user: SignedInUser;
  version?: number;
}

interface SearchHighlightSupport {
  readonly CSS?: {
    readonly highlights?: {
      set(name: string, highlight: unknown): void;
    };
  };
  readonly Highlight?: new (...ranges: Range[]) => unknown;
}

function setSearchHighlights(root: HTMLElement, query: string): boolean {
  const { CSS, Highlight } = window as unknown as SearchHighlightSupport;
  if (CSS?.highlights === undefined || Highlight === undefined) {
    return false;
  }
  const ranges: Range[] = [];
  if (query !== "") {
    const lowerQuery = query.toLowerCase();
    const nodes: Text[] = [];
    let text = "";
    const markRun = () => {
      const lowerText = text.toLowerCase();
      let index = 0;
      let offset = 0;
      for (let start = lowerText.indexOf(lowerQuery); start !== -1; ) {
        while (offset + nodes[index].length <= start) {
          offset += nodes[index].length;
          index += 1;
        }
        const range = document.createRange();
        range.setStart(nodes[index], start - offset);
        const end = start + query.length;
        while (offset + nodes[index].length < end) {
          offset += nodes[index].length;
          index += 1;
        }
        range.setEnd(nodes[index], end - offset);
        ranges.push(range);
        start = lowerText.indexOf(lowerQuery, end);
      }
      nodes.length = 0;
      text = "";
    };
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_TEXT);
    let block: Element | undefined;
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      if (node.nodeName === "BR") {
        markRun();
      } else if (node.nodeType === Node.TEXT_NODE) {
        const owner =
          node.parentElement?.closest(
            "p, pre, h1, h2, h3, h4, h5, h6, li, td, th, div, section, article, blockquote"
          ) ?? root;
        if (owner !== block) {
          markRun();
          block = owner;
        }
        nodes.push(node as Text);
        text += node.nodeValue ?? "";
      }
    }
    markRun();
  }
  CSS.highlights.set("dispatch-search", new Highlight(...ranges));
  return true;
}

export function ProofDocument({
  anchoredThread,
  artifact,
  closeComparison,
  factsInHeader,
  firstTextTiming,
  onFirstText,
  highlight,
  highlightTerm = "",
  hostedBlockId,
  insertions,
  isClosed,
  owner,
  onAskAnswered,
  onBusy,
  onEditorConstructed,
  onEditorHandle,
  onToolbarChange,
  onUnavailable,
  onVersionChange,
  requirementCoverage,
  showDiff,
  surface = "page",
  undo = "shared",
  user,
  version,
}: ProofDocumentProps): ReactNode {
  const onFirstTextRef = useRef(onFirstText);
  onFirstTextRef.current = onFirstText;
  const root = useRef<HTMLDivElement>(null);
  const editorRef = useRef<EditorHandle | undefined>(undefined);
  const constructionRef = useRef<EditorConstruction | undefined>(undefined);
  const sessionRef = useRef<EditingSession | undefined>(undefined);
  const [editorHandle, setEditorHandle] = useState<EditorHandle | undefined>(undefined);
  const [cursorGone, setCursorGone] = useState(false);
  const disposeRefocusRef = useRef<(() => void) | undefined>(undefined);
  const connectionRef = useRef<DocumentConnection | undefined>(undefined);
  const refusedConnectionRef = useRef<DocumentConnection | undefined>(undefined);
  const isClosedRef = useRef(isClosed);
  const wasClosedRef = useRef(isClosed);
  const schemaReadOnlyRef = useRef(false);
  const userRef = useRef(user);
  const artifactRef = useRef(artifact);
  artifactRef.current = artifact;
  const [anchoredHost, setAnchoredHost] = useState<AnchoredBlockHost | undefined>(undefined);
  const [requirementHosts, setRequirementHosts] = useState<readonly RequirementBlockHost[]>([]);
  const hasRequirementSlots = requirementCoverage !== undefined;
  const anchoredBlockId = anchoredThread?.blockId;
  const activeMarkId = anchoredThread?.markId ?? undefined;
  const activeMarkIdRef = useRef(activeMarkId);
  activeMarkIdRef.current = activeMarkId;
  const onEditorConstructedRef = useRef(onEditorConstructed);
  onEditorConstructedRef.current = onEditorConstructed;
  const onEditorHandleRef = useRef(onEditorHandle);
  onEditorHandleRef.current = onEditorHandle;
  const closeComparisonRef = useRef(closeComparison);
  closeComparisonRef.current = closeComparison;
  const onBusyRef = useRef(onBusy);
  onBusyRef.current = onBusy;
  const [connection, setConnection] = useState<ConnectionState>("connecting");
  const [busy, setBusy] = useState(false);
  const [pending, setPending] = useState<PendingState | undefined>(undefined);
  const [refusedEdits, setRefusedEdits] = useState<
    Pick<RefusalOutcome, "dropped" | "kept" | "keptInTab"> | undefined
  >(undefined);
  const shownPending = useMemo<ShownPending | undefined>(
    () =>
      pending === undefined || refusedEdits === undefined
        ? pending
        : {
            ...pending,
            refused: refusedEdits.dropped,
            refusedKept: refusedEdits.kept,
            refusedKeptInTab: refusedEdits.keptInTab,
          },
    [pending, refusedEdits]
  );
  const pendingWaiter = useMemo(() => createPendingWaiter(), []);
  const [loadError, setLoadError] = useState<string | undefined>(undefined);
  const [syncGivenUp, setSyncGivenUp] = useState(false);
  const [refusing, setRefusing] = useState(false);
  const [schemaReadOnly, setSchemaReadOnly] = useState(false);
  const [quoteRefusal, setQuoteRefusal] = useState<string | undefined>(undefined);
  const [openDecisionIndex, setOpenDecisionIndex] = useState(0);
  const { createEditor, loadTransport } = useContext(DocumentRuntime);
  const margin = useMargin();
  const { blockPlacements } = margin;
  const marginRef = useRef(margin);
  marginRef.current = margin;
  const queryClient = useQueryClient();
  const textSource = useMemo(
    () => documentSourceOf(artifact.id, artifact.issue_key),
    [artifact.id, artifact.issue_key]
  );
  const { openTableFrames, tables } = useEditorTableFrames(artifact.id);
  const openLink = useLinkOpener();
  const { search, state: addressState } = useLocation();
  const followed = useFollowedHash();
  const navigate = useNavigate();
  const navigateRef = useRef(navigate);
  navigateRef.current = navigate;
  const zoomedByReaderRef = useRef(false);
  zoomedByReaderRef.current = isReaderZoom(addressState);
  const documentRef = buildDispatchReference(documentRoute(artifact));
  const quoteReply = useDocumentQuoteReply(
    artifact,
    surface === "page",
    undefined,
    setQuoteRefusal,
    editorRef
  );
  const quoteVersion = useDocumentQuoteReply(
    artifact,
    surface === "page",
    version,
    setQuoteRefusal
  );
  const tooltips = useTooltips();
  const failedText = tooltips ? dangerText : pageFailedText;
  const palette = tooltips ? null : "page";
  const countPill = `flex h-6 shrink-0 items-center rounded-full px-2 text-xs font-semibold ${tooltips ? `${badgeMed.bg} ${badgeMed.text}` : pageLabelChip}`;
  const versionCount =
    "version_count" in artifact && typeof artifact.version_count === "number"
      ? artifact.version_count
      : undefined;
  const withVersions = "versions" in artifact ? artifact : undefined;
  const artifactQuery = useQuery({
    ...artifactQueryOptions(artifact.id),
    enabled: versionCount === undefined,
  });
  const liveTextQuery = useQuery(liveTextQueryOptions(artifact.id));
  const uploadOwner = owner.kind === "issue" ? { issue: owner.key } : { project: owner.project };
  const [admission, setAdmission] = useState<AdmissionBlock | undefined>(undefined);
  const readmitRef = useRef<(() => void) | undefined>(undefined);
  const readmit = useCallback(() => {
    const blocked = readmitRef.current;
    if (blocked !== undefined) {
      blocked();
      return;
    }
    const live = connectionRef.current;
    if (live === undefined || live === refusedConnectionRef.current) {
      return;
    }
    live.readmit();
  }, []);
  const onUnavailableRef = useRef(onUnavailable);
  onUnavailableRef.current = onUnavailable;
  const page = surface === "page";
  const leaveTheCursor = useCallback(() => {
    const construction = constructionRef.current;
    if (construction === undefined) return;
    leaveCursor(construction.view.dom, (field) => cursorLeftIn(construction, field));
  }, []);
  useEffect(() => onLeaving(leaveTheCursor), [leaveTheCursor]);
  const liveAccess = useCallback(
    (connection: DocumentConnection | undefined, closed: boolean) =>
      connection !== undefined && connection === refusedConnectionRef.current
        ? "read"
        : editorAccess(page, closed, schemaReadOnlyRef.current),
    [page]
  );
  useEffect(() => {
    if (page || admission === undefined) {
      return;
    }
    onUnavailableRef.current?.(admission.message);
  }, [admission, page]);
  const repairError = page && admission?.kind === "repair" ? admission : undefined;
  const rebuildError = page && admission?.kind === "rebuild" ? admission : undefined;
  const recoveryKey = liveTextQueryOptions(artifact.id).queryKey;
  const [, holdThroughRecovery] = useReadBound(recoveryKey);
  const awaitingRecovery = repairError !== undefined || rebuildError !== undefined;
  const recoveryDrawn = useRef<Promise<void> | undefined>(undefined);
  useEffect(() => {
    if (!awaitingRecovery) return;
    const drawn = Promise.withResolvers<void>();
    recoveryDrawn.current = drawn.promise;
    return () => {
      drawn.resolve();
      if (recoveryDrawn.current === drawn.promise) recoveryDrawn.current = undefined;
    };
  }, [awaitingRecovery]);
  const recoverAfterWrite = (press: WritePress) =>
    holdThroughRecovery(
      invalidateWaitingForPaused(queryClient, ["artifact", artifact.id]).then(() =>
        queryClient.getQueryState(recoveryKey)?.status === "success"
          ? recoveryDrawn.current
          : undefined
      ),
      press
    );
  const readRebuilt = (press: WritePress | undefined) =>
    press === undefined
      ? queryClient.invalidateQueries({ queryKey: ["artifact", artifact.id] })
      : recoverAfterWrite(press);
  const repairUpload = useArtifactUpload(uploadOwner, {
    name: artifact.name,
    refusal: isClosed ? CLOSED_ISSUE_UPLOAD_REFUSAL : null,
    onReplaced: recoverAfterWrite,
  });
  const newerContent = page && admission?.kind === "newer";
  const removedAdmission =
    page && (admission?.kind === "removed" || admission?.kind === "deleted")
      ? { kind: admission.kind, message: admission.message }
      : undefined;
  const admissionHidesEditor =
    repairError !== undefined ||
    rebuildError !== undefined ||
    newerContent ||
    removedAdmission !== undefined;
  const shownLoadError = admission?.kind === "failed" ? admission.message : loadError;
  const awaitsEditor =
    version === undefined && shownLoadError === undefined && !admissionHidesEditor && !syncGivenUp;
  const blockReferencesQuery = useQuery({
    ...artifactBlocksQuery(artifact.id),
    enabled: version === undefined,
  });
  const hasBlockReferences = blockReferencesQuery.data?.some(
    (block) => block.references.comments + block.references.asks > 0
  );
  const versionQuery = useQuery({
    enabled: version !== undefined,
    queryKey: ["artifact", artifact.id, "version", version],
    queryFn: () => api.getArtifactVersion(artifact.id, version ?? 0),
  });
  const asksQuery = useQuery(
    ownerAsksQueryOptions(artifact.id, owner.kind === "issue" ? owner.key : null, artifact.primary)
  );
  const blockAsks = useMemo(
    () =>
      (asksQuery.data ?? []).filter(
        (ask) => typeof ask.block_id === "string" && ask.block_artifact?.id === artifact.id
      ),
    [asksQuery.data, artifact.id]
  );
  const definePlace = documentPlace(artifact);
  const definable = definePlace !== undefined;
  const defineRetryKey =
    editorAccess(page, isClosed, schemaReadOnly) === "edit"
      ? keyTokens(DEFINE_IN_EDITOR_KEYS).join(" ")
      : "d";
  const { define, definition } = useDocumentDefine(root, definePlace, blockAsks, defineRetryKey);
  const blocksReadOnly = isClosed || schemaReadOnly;
  const [askBlockHosts, setAskBlockHosts] = useState<readonly AskBlockHost[]>([]);
  const servedAsk = useMemo(() => {
    const asks = asksQuery.data ?? [];
    const byBlock = new Map<string, ServedAsk | undefined>();
    return (blockId: string): ServedAsk | undefined => {
      if (!byBlock.has(blockId)) {
        byBlock.set(blockId, servedAskOfBlock(asks, liveTextQuery.data, artifact.id, blockId));
      }
      return byBlock.get(blockId);
    };
  }, [artifact.id, asksQuery.data, liveTextQuery.data]);
  const documentProject = owner.kind === "document" ? owner.project : undefined;
  const documentSlug = owner.kind === "document" ? owner.slug : undefined;
  const foldEntry = documentFoldEntry(
    user.login,
    owner.kind === "issue" ? owner.key : owner.project,
    artifact.id
  );
  const blockOwner = useMemo<DocumentOwner | undefined>(
    () =>
      documentProject === undefined || documentSlug === undefined
        ? undefined
        : { project: documentProject, slug: documentSlug },
    [documentProject, documentSlug]
  );
  const servedAsks = useKeptServedAsks(askBlockHosts, servedAsk);
  const askStates = useRef<ReadonlyMap<string, string>>(new Map());
  askStates.current = new Map(
    [...servedAsks].flatMap(([blockId, served]) =>
      served === undefined
        ? []
        : [[blockId, "ask" in served ? served.ask.state : served.rendered.state] as const]
    )
  );
  const [isNameDialogOpen, setIsNameDialogOpen] = useState(false);
  const nameSubmitGuard = useSubmitGuard();
  const nameVersion = useKeyedWrite({
    write: (summary: string, bounds) => api.createArtifactVersion(artifact.id, { summary }, bounds),
    method: "POST",
    inline: true,
    label: () => `New version of ${artifact.name}`,
    onSettled: nameSubmitGuard.release,
    onSuccess: (created) => {
      setIsNameDialogOpen(false);
      if (created === null) return;
      replaceQueryData<Artifact>(queryClient, ["artifact", artifact.id], (current) => {
        const source = current ?? withVersions;
        return (
          source && {
            ...source,
            versions: [
              ...(source.versions ?? []).filter(({ number }) => number !== created.number),
              created,
            ],
          }
        );
      });
      onVersionChange(created.number);
    },
  });
  const rebuild = useKeyedWrite({
    inline: true,
    label: () => `Rebuild of ${artifact.name}`,
    method: "POST",
    write: (_variables, bounds) => api.rebuildArtifact(artifact.id, undefined, bounds),
    onMutate: tooltips ? pressOfWrite : undefined,
    onError: (error, _variables, press) =>
      isDocumentLoads(error) || isDocumentLive(error) ? readRebuilt(press) : undefined,
    onSuccess: (_result, _variables, press) => readRebuilt(press),
  });
  const liveMarkdown = liveTextQuery.data?.markdown ?? "";
  const versionMarkdown =
    versionQuery.data !== undefined && "markdown" in versionQuery.data
      ? versionQuery.data.markdown
      : undefined;
  const versions = useMemo(() => {
    if (versionCount === undefined) {
      return versionsNewestFirst(artifactQuery.data?.versions ?? withVersions?.versions ?? null);
    }
    const kept = withVersions?.versions ?? [];
    const selected = versionQuery.data;
    return versionsNewestFirst(
      selected !== undefined &&
        "markdown" in selected &&
        !kept.some((item) => item.number === selected.number)
        ? [...kept, selected]
        : kept
    );
  }, [artifactQuery.data?.versions, withVersions?.versions, versionCount, versionQuery.data]);
  const specMarks = useSpecMarks({
    artifact,
    enabled: page && version === undefined && artifact.primary && owner.kind === "issue",
    issueKey: owner.kind === "issue" ? owner.key : "",
    shownVersion: versions[0]?.number,
  });
  const blockMarksRef = useRef(specMarks.marks);
  blockMarksRef.current = specMarks.marks;
  useEffect(() => {
    editorRef.current?.setBlockMarks(specMarks.marks);
  }, [specMarks.marks]);
  isClosedRef.current = isClosed;
  userRef.current = user;

  const { isPending: isNamingVersion, reset: resetNameVersion } = nameVersion;
  const requestNamedVersion = useCallback(() => {
    if (nameSubmitGuard.held()) return;
    resetNameVersion();
    setIsNameDialogOpen(true);
  }, [nameSubmitGuard, resetNameVersion]);
  const blockAnswered = useCallback<AskAnswered>(
    (askId) => {
      void queryClient.invalidateQueries({ queryKey: ["artifact", artifact.id] });
      onAskAnswered?.(askId);
    },
    [queryClient, artifact.id, onAskAnswered]
  );
  const hostedBlockCard = useCallback(
    (ask: Ask): ReactNode => (
      <AskCard
        ask={ask}
        frame="block"
        markRead
        onAnswered={blockAnswered}
        owner={blockOwner}
        thread="collapsed"
        variant="compact"
      />
    ),
    [blockAnswered, blockOwner]
  );
  const openBlockAsks = useMemo(
    () =>
      blockAsks
        .filter((ask) => ask.state === "open")
        .map((ask) => ({
          ...ask,
          question: ask.question.replace(CONTROL_CHARACTERS, ""),
        })),
    [blockAsks]
  );

  const copyBlockLink = useCallback(async (): Promise<boolean> => {
    const blockId = editorRef.current?.blockIdAtSelection();
    if (blockId === null || blockId === undefined) {
      return false;
    }
    return copyText(
      `${window.location.origin}${window.location.pathname}${blockFragment(blockId)}`
    );
  }, []);
  const whenSent = useCallback(
    (timeoutMs: number): Promise<void> => pendingWaiter.whenSent(artifact.id, timeoutMs),
    [artifact.id, pendingWaiter]
  );
  const focusInEditor = useCallback((focus: (reveal: boolean) => boolean | undefined) => {
    disposeRefocusRef.current?.();
    let found = focus(true) === true;
    disposeRefocusRef.current = refocusWhenSettled(() => {
      if (focus(!found)) found = true;
    }, editorRef.current?.view.dom);
  }, []);
  const followedHashRef = useRef<string | undefined>(undefined);
  const showsLive = useRef(version === undefined);
  showsLive.current = version === undefined;
  const [zoomFilter, setZoomFilter] = useState<ZoomFilter>();
  const showZoom = useCallback((filter: ZoomFilter | undefined) => {
    setZoomFilter(filter);
  }, []);
  const outlineZoom = useCallback((): NonNullable<EditorOptions["outlineZoom"]> => {
    const { hash } = window.location;
    const address = showsLive.current ? linkedBlock(hash) : undefined;
    const fragment = (blockId: string | null) => (blockId === null ? "" : blockFragment(blockId));
    return {
      address,
      documentName: artifactRef.current.name,
      href: (blockId) => `${window.location.pathname}${window.location.search}${fragment(blockId)}`,
      onZoom: (blockId, how) => {
        zoomedByReaderRef.current = true;
        navigateRef.current(
          { hash: fragment(blockId), search: window.location.search },
          { replace: how === "replace", state: READER_ZOOM }
        );
      },
      onShown: () => {
        const handle = editorRef.current;
        if (handle !== undefined) showZoom(editorZoom(handle));
      },
    };
  }, [showZoom]);
  const followedAddresses = useRef(new Set<string>());
  const followBlockHash = useCallback(
    (handle: EditorHandle, blockLink: string, { highlight }: { highlight: boolean }) => {
      if (!showsLive.current) return;
      const linkedBlockId = linkedBlock(blockLink);
      if (
        !highlight ||
        linkedBlockId === undefined ||
        zoomedByReaderRef.current ||
        blockLink === followedHashRef.current ||
        theReaderCameBack()
      ) {
        handle.zoom(linkedBlockId ?? null);
        return;
      }
      followedHashRef.current = blockLink;
      let linkHash = blockLink;
      focusInEditor((reveal) => {
        if (!showsLive.current || window.location.hash !== linkHash) {
          return false;
        }
        const zoomed = handle.zoom(linkedBlockId);
        const whole = isIdPrefix(linkedBlockId) ? zoomed : linkedBlockId;
        if (whole === null) {
          return false;
        }
        if (whole !== linkedBlockId) {
          linkHash = blockFragment(whole);
          followedHashRef.current = linkHash;
          window.history.replaceState(window.history.state, "", linkHash);
          const address = followedAddress(linkHash);
          if (address !== undefined) followedAddresses.current.add(address);
        }
        return handle.focusBlock(whole, { reveal, scroll: false });
      });
    },
    [focusInEditor]
  );
  useLayoutEffect(() => {
    if (!page) return;
    showZoom(addressZoom(showsLive.current));
    return () => showZoom(undefined);
  }, [page, showZoom]);
  useLayoutEffect(() => {
    if (!page) return;
    marginRef.current.setZoomFilter(version === undefined ? zoomFilter : undefined);
    return () => marginRef.current.setZoomFilter(undefined);
  }, [page, version, zoomFilter]);
  useEffect(() => {
    editorRef.current?.setDocumentName(artifact.name);
  }, [artifact.name]);
  useEffect(() => {
    followedHashRef.current = undefined;
    const handle = editorRef.current;
    if (!page || version !== undefined || handle === undefined) return;
    const address = followedAddress(followed.hash);
    const returned = address !== undefined && followedAddresses.current.has(address);
    if (address !== undefined) followedAddresses.current.add(address);
    followBlockHash(handle, followed.hash, { highlight: !returned });
  }, [followBlockHash, followed, page, version]);
  const editingSelection = () => {
    const view = editorRef.current?.view;
    return view?.editable === true && view.hasFocus() && !view.state.selection.empty;
  };
  useKeymapScope(page ? "document" : null);
  useKeymap(page ? "document" : "inbox", [
    ...(page
      ? [
          {
            effect: "moves the reader" as const,
            id: "comment-on-selection",
            inEditable: true,
            keys: "$mod+Alt+m",
            label: "Comment on selection",
            run: () => editorRef.current?.commentOnSelection(),
            when: editingSelection,
          },
          {
            effect: "moves the reader" as const,
            id: "open-link",
            inEditable: true,
            keys: "Alt+Enter",
            label: "Open the link at the caret",
            palette: false,
            run: (event: KeyboardEvent) => {
              if (!event.repeat) editorRef.current?.openLinkAtCaret();
            },
            when: () => {
              const editor = editorRef.current;
              if (editor?.view.hasFocus() !== true) return false;
              const target = editor.linkAtCaret();
              return target !== null && canOpenLink(target);
            },
          },
        ]
      : []),
    ...(page && definable
      ? [
          {
            effect: "moves nothing" as const,
            id: "define-selection-in-editor",
            inEditable: true,
            keys: DEFINE_IN_EDITOR_KEYS,
            label: "Define the selected words",
            run: () => editorRef.current?.defineSelection(),
            when: editingSelection,
          },
        ]
      : []),
    ...(definable ? [defineKey(root, () => editorRef.current)] : []),
    documentQuoteKey(() => editorRef.current, quoteReply),
    documentQuoteKey(() => editorRef.current, quoteReply, true),
  ]);
  useEffect(() => {
    setOpenDecisionIndex((current) => Math.min(current, Math.max(openBlockAsks.length - 1, 0)));
  }, [openBlockAsks.length]);

  const openDecision = openBlockAsks[Math.min(openDecisionIndex, openBlockAsks.length - 1)];

  useEffect(() => {
    if (!page) {
      return;
    }
    if (owner.kind === "issue") {
      for (const slug of [artifact.slug, artifact.name]) {
        recordShownDocument({ issue: owner.key }, slug, artifact.id);
      }
    } else {
      recordShownDocument({ project: owner.project }, owner.slug, artifact.id);
    }
  }, [artifact.id, artifact.name, artifact.slug, owner, page]);

  const approval = artifact.approval;
  const approvedVersion =
    approval?.state === "approved" || approval?.state === "stale"
      ? (approval.version ?? undefined)
      : undefined;
  useEffect(() => {
    if (!page) {
      return;
    }
    onToolbarChange?.({
      artifactId: artifact.id,
      connection,
      pending: shownPending,
      copyBlockLink,
      isNamingVersion,
      requestNamedVersion,
      versions,
      versionCount,
      approvedVersion,
    });
  }, [
    artifact.id,
    connection,
    shownPending,
    copyBlockLink,
    isNamingVersion,
    onToolbarChange,
    page,
    requestNamedVersion,
    versions,
    versionCount,
    approvedVersion,
  ]);

  useEffect(() => {
    if (!page) {
      return;
    }
    return () => onToolbarChange?.(undefined);
  }, [onToolbarChange, page]);

  const writerDocument = useEffectEvent(() => ({
    issue: owner.kind === "issue" ? owner.key : null,
    name: artifact.name,
    slug: artifact.slug,
  }));
  useLayoutEffect(
    () => () => {
      leaveTheCursor();
      sessionRef.current?.takeUnreadInput();
    },
    [leaveTheCursor]
  );

  const returnTheCursor = useCallback(() => {
    const construction = constructionRef.current;
    if (construction === undefined) return;
    const cursor = leftCursor(construction.view.dom);
    if (cursor === undefined || aDialogIsOpen()) return;
    const answer = returnToTheCursor(construction, cursor);
    if (answer === "back") followedHashRef.current = window.location.hash;
    setCursorGone(answer === "gone");
  }, []);

  useEffect(() => {
    const parent = root.current;
    if (parent === null) {
      return;
    }

    let mounted = true;
    let document: DocumentConnection | undefined;
    let editor: EditorHandle | undefined;
    let construction: EditorConstruction | undefined;
    const session = createEditingSession(artifact.id);
    sessionRef.current = session;
    installPagehideSave();
    let handedOver = false;
    let disposeEditorBindings: (() => void) | undefined;
    let refusals = 0;
    let updateRefusals = 0;
    let newerReads = 0;
    let refusalTimer: number | undefined;
    setConnection("connecting");
    setPending(undefined);
    setRefusedEdits(undefined);
    setLoadError(undefined);
    setAdmission(undefined);
    setSyncGivenUp(false);
    schemaReadOnlyRef.current = false;
    setSchemaReadOnly(false);
    let failed = false;
    let currentSync: { synced: boolean } | undefined;
    let syncWaitOver = false;
    const syncWait = window.setTimeout(() => {
      syncWaitOver = true;
      if (mounted && currentSync?.synced !== true) setSyncGivenUp(true);
    }, FIRST_SYNC_WAIT_MS);
    const reportLoadFailure = (error: unknown) => {
      if (!mounted) {
        return;
      }
      failed = true;
      setConnection("failed");
      setLoadError(error instanceof Error ? error.message : String(error));
    };
    const teardown = () => {
      leaveTheCursor();
      const tornDown = editor;
      currentSync = undefined;
      if (mounted && syncWaitOver) setSyncGivenUp(true);
      disposeEditorBindings?.();
      session.close();
      if (editorRef.current === tornDown) {
        editorRef.current = undefined;
      }
      if (constructionRef.current === construction) {
        constructionRef.current = undefined;
      }
      if (connectionRef.current === document) {
        connectionRef.current = undefined;
      }
      if (refusedConnectionRef.current === document) {
        refusedConnectionRef.current = undefined;
        setRefusing(false);
      }
      if (tornDown !== undefined) {
        parent.closest(`[${DOCUMENT_DRAWN_ATTRIBUTE}]`)?.removeAttribute(DOCUMENT_DRAWN_ATTRIBUTE);
      }
      setEditorHandle((current) => (current === tornDown ? undefined : current));
      setCursorGone(false);
      followedHashRef.current = undefined;
      if (handedOver) onEditorHandleRef.current?.(undefined);
      handedOver = false;
      disposeEditorBindings = undefined;
      construction = undefined;
      editor = undefined;
      document = undefined;
    };
    const bindEditor = (handle: EditorHandle, connection: DocumentConnection) => {
      handle.setActiveMarks(activeMarkIdRef.current === undefined ? [] : [activeMarkIdRef.current]);
      handle.setBlockMarks(blockMarksRef.current);
      let bound = true;
      if (page) {
        const address = followedAddress(window.location.hash);
        followBlockHash(handle, window.location.hash, {
          highlight:
            leftCursor(handle.view.dom) === undefined &&
            (address === undefined || !followedAddresses.current.has(address)),
        });
        if (address !== undefined) followedAddresses.current.add(address);
        showZoom(editorZoom(handle));
      }
      if (page) {
        marginRef.current.registerDocument({
          artifactId: artifact.id,
          focusComment: (anchor) => {
            if (bound) handle.focusComment({ ...anchor, placement: editorPlacement(anchor) });
          },
          focusBlock: (blockId) => {
            closeComparisonRef.current?.();
            requestAnimationFrame(() => {
              if (bound) focusInEditor((reveal) => handle.focusBlock(blockId, { reveal }));
            });
          },
          focusMark: (markId) => {
            const focus = () => focusInEditor((reveal) => handle.focusMark(markId, { reveal }));
            if (closeComparisonRef.current === undefined) {
              focus();
              return;
            }
            closeComparisonRef.current();
            requestAnimationFrame(() => {
              if (bound) focus();
            });
          },
          removeMark: (markId) => handle.removeMark(markId),
          remarkMark: (markId, kind, quote, placement) =>
            handle.remarkMark(markId, selectionBarKindFor(kind), quote, placement ?? null),
          retypeMark: (markId, kind) => handle.retypeMark(markId, selectionBarKindFor(kind)),
          setActiveBlocks: (blockIds) => handle.setActiveBlocks(blockIds),
          setActiveMarks: (markIds) => handle.setActiveMarks(markIds),
          whenSent,
        });
      }
      const unbindRemoteMarks = bindRemoteMarks(connection.doc, handle);
      const fragment = connection.doc.getXmlFragment(FRAGMENT_NAME);
      let frame = 0;
      const publish = () => {
        const report = window.__dispatchPlacementReport;
        const started = report === undefined ? 0 : performance.now();
        const reads = places.reads;
        if (handle.view.dom.getClientRects().length === 0) {
          marginRef.current.withdrawPlacements();
          return;
        }
        const { doc } = handle.view.state;
        const marks = markPlacements(doc, handle.markOffsets());
        marginRef.current.setMarkPlacements(marks);
        const blocks = collectBlockPlacements(doc, places.read());
        marginRef.current.setBlockPlacements(blocks);
        report?.({
          blocks,
          fullRead: () => ({
            blocks: collectBlockPlacements(handle.view.state.doc, blockOffsets(handle.view.dom)),
            marks: markPlacements(handle.view.state.doc, handle.markOffsets()),
          }),
          marks,
          ms: performance.now() - started,
          readBlocks: places.reads !== reads,
        });
      };
      const publishPlacements = () => {
        cancelAnimationFrame(frame);
        frame = requestAnimationFrame(() => places.settle());
      };
      const places = watchBlockPlaces(handle.view.dom, {
        changed: publishPlacements,
        laidOut: publish,
      });
      publishPlacements();
      fragment.observeDeep(publishPlacements);
      return () => {
        bound = false;
        disposeRefocusRef.current?.();
        disposeRefocusRef.current = undefined;
        cancelAnimationFrame(frame);
        places.dispose();
        unbindRemoteMarks();
        fragment.unobserveDeep(publishPlacements);
        if (page) {
          marginRef.current.registerDocument(undefined);
          showZoom(addressZoom(showsLive.current));
        }
      };
    };
    const backOff = (attempt: number, failure: string, after?: Promise<void>) => {
      const delay = SCHEMA_REFUSAL_DELAYS_MS[attempt];
      if (delay === undefined) {
        if (after === undefined) reportLoadFailure(new Error(failure));
        else void after.then(() => reportLoadFailure(new Error(failure)));
        return;
      }
      setConnection("connecting");
      refusalTimer = window.setTimeout(
        after === undefined ? reopen : () => void after.then(reopen),
        delay
      );
    };
    const readAfterRefusal = (sync: { synced: boolean }) => {
      if (!mounted || currentSync !== sync) {
        return;
      }
      const tornDown = session.saveUnreadInput().then(() => {
        if (mounted && currentSync === sync) teardown();
      });
      backOff(
        refusals,
        "the server keeps refusing its connection; reload the page to try again",
        tornDown
      );
      refusals += 1;
    };
    let openedText: ArtifactText | undefined;
    const admit = (reopening = false) => {
      let deleteCount: number | undefined;
      let cachedText: ArtifactText | undefined;
      const textRead = (
        reopening
          ? readLiveTextAnew(queryClient, artifact.id)
          : queryClient.fetchQuery({ ...liveTextQueryOptions(artifact.id), staleTime: 0 })
      ).then(
        (text) => {
          deleteCount = typeof text.delete_count === "number" ? text.delete_count : undefined;
          cachedText = queryClient.getQueryData(liveTextQueryOptions(artifact.id).queryKey);
          return undefined;
        },
        (error: unknown) => admissionBlock(error)
      );
      void Promise.all([textRead, loadTransport(), keptInputSettled(userRef.current.login)])
        .then(([block, connect]) => {
          if (!mounted) {
            return;
          }
          if (block?.kind === "newer") {
            setConnection("connecting");
            setAdmission((previous) =>
              previous?.kind === block.kind && previous.message === block.message ? previous : block
            );
            const delay = SCHEMA_REFUSAL_DELAYS_MS[newerReads] ?? NEWER_CONTENT_RELOAD_MS;
            newerReads += 1;
            refusalTimer = window.setTimeout(() => readingAs(backgroundRead(), admit), delay);
            return;
          }
          if (block !== undefined) {
            setConnection("failed");
            setAdmission(block);
            readmitRef.current = () => {
              readmitRef.current = undefined;
              refusals = 0;
              setAdmission(undefined);
              setConnection("connecting");
              admit();
            };
            return;
          }
          newerReads = 0;
          setAdmission(undefined);
          setBusy(false);
          if (reopening && cachedText !== openedText) {
            refreshReadsBesideText(queryClient, artifactRef.current);
          }
          openedText = cachedText;
          const sync = { synced: false };
          currentSync = sync;
          if (syncWaitOver) setSyncGivenUp(true);
          const connection = connect(artifact.id, {
            deleteCount,
            schemaCreatable: compiledSchemaCreatable,
            schemaVersion: compiledBlockSchema.version,
            onAdmission: (readOnly) => {
              schemaReadOnlyRef.current = readOnly;
              setSchemaReadOnly(readOnly);
              if (readOnly) leaveTheCursor();
              construction?.setAccess(liveAccess(connection, isClosedRef.current));
            },
            onBusy: (refused) => {
              if (!mounted || currentSync !== sync) return;
              if (refused && !page && editor === undefined) {
                onBusyRef.current?.();
                return;
              }
              setBusy(refused);
            },
            onOutsideSchema: () => readAfterRefusal(sync),
            onDeletedSinceOpened: () => readAfterRefusal(sync),
            readUnreadInput: () => {
              if (mounted && document === connection) session.takeUnreadInput();
            },
            onUpdateRefused: (outcome) => {
              if (!mounted || document !== connection) {
                return;
              }
              refusedConnectionRef.current = connection;
              setRefusing(true);
              leaveTheCursor();
              construction?.setAccess("read");
              void outcome.then(({ changed, dropped, kept, keptInTab }) => {
                if (!mounted || document !== connection) {
                  return;
                }
                teardown();
                if (dropped > 0) {
                  setRefusedEdits({ dropped, kept, keptInTab });
                }
                if (changed) {
                  setConnection("connecting");
                  reopen();
                  return;
                }
                backOff(
                  updateRefusals,
                  "the server keeps refusing this page's edits; reload the page to try again"
                );
                updateRefusals += 1;
              });
            },
            onStatus: (status) => {
              if (mounted && currentSync === sync && !failed) {
                setConnection(status);
              }
              if (mounted && currentSync === sync && status === "offline" && !sync.synced) {
                setSyncGivenUp(true);
              }
            },
            onPending: (state) => {
              if (mounted) {
                setPending(state);
                pendingWaiter.report(artifact.id, state);
              }
            },
            writer: {
              get document() {
                return writerDocument();
              },
              login: userRef.current.login,
            },
            onSynced: () => {
              if (!mounted || currentSync !== sync) return;
              if (refusedConnectionRef.current === connection) {
                return;
              }
              sync.synced = true;
              refusals = 0;
              void createEditor(parent, {
                awareness:
                  !page ||
                  (globalThis.document.documentElement.clientWidth > 0 &&
                    window.matchMedia(COMPACT_VIEWPORT_QUERY).matches)
                    ? null
                    : connection.awareness,
                askStateOf: (blockId) => askStates.current.get(blockId),
                firstTextTiming,
                onFirstText: (hasWords: boolean) => onFirstTextRef.current?.(hasWords),
                heatMapMode: "hidden",
                onAskBlockHosts: setAskBlockHosts,
                openLink,
                caretShortcutInHost: page,
                onDefine: definable ? define : undefined,
                onQuoteReply: quoteReply,
                onMarkAction: (action) => {
                  switch (action.kind) {
                    case "comment":
                    case "suggest":
                    case "ask":
                      return marginRef.current.composeForMark({
                        anchor: markAnchor(artifact.id, action),
                        kind: composerKindFor(action.kind),
                      });
                    case "quote-comment": {
                      const doc = editor?.view.state.doc;
                      const anchor =
                        doc === undefined ? undefined : quoteAnchor(doc, action.from, action.to);
                      if (anchor === undefined) {
                        setQuoteRefusal(
                          "This selection holds no text to quote. Select text to comment on it."
                        );
                        return;
                      }
                      setQuoteRefusal(undefined);
                      return marginRef.current.composeForMark({
                        anchor: { artifact: artifact.id, ...anchor },
                        kind: "comment",
                      });
                    }
                  }
                },
                onMarkClick: (markId) => marginRef.current.focusItemForMark(markId),
                onMarkHover: (markId) => marginRef.current.hoverItemForMark(markId),
                access: editorAccess(page, isClosedRef.current, schemaReadOnlyRef.current),
                user: {
                  color: colorForLogin(userRef.current.login),
                  name: userRef.current.login,
                },
                blockSchema: compiledBlockSchema,
                watchPicture: (route, onPicture) => watchPicturePath(queryClient, route, onPicture),
                anchoredBlock:
                  anchoredBlockId === undefined
                    ? undefined
                    : { blockId: anchoredBlockId, onHostChange: setAnchoredHost },
                requirementSlots: hasRequirementSlots
                  ? { onHostsChange: setRequirementHosts }
                  : undefined,
                documentRef,
                outlineRows: true,
                outlineFoldStore: documentFoldStore(foldEntry),
                outlineZoom: page ? outlineZoom() : undefined,
                beforeBuild: (view) => {
                  if (mounted && document === connection) {
                    handedOver = true;
                    onEditorConstructedRef.current?.({ view });
                  }
                },
                onConstructed: (built) => {
                  if (!mounted || document !== connection) {
                    void built.destroy();
                    return;
                  }
                  construction = built;
                  constructionRef.current = built;
                  session.mount(built);
                  built.setAccess(liveAccess(connection, isClosedRef.current));
                },
                onBatch: () => () => {
                  if (mounted && document === connection) returnTheCursor();
                },
                tableFrames: openTableFrames(),
                undo,
                ydoc: connection.doc,
              })
                .then((handle) => {
                  if (!mounted || document !== connection) {
                    handle.destroy();
                    return;
                  }
                  editor = handle;
                  editorRef.current = handle;
                  handle.reveal();
                  setEditorHandle(handle);
                  handedOver = true;
                  onEditorHandleRef.current?.(handle);
                  disposeEditorBindings = bindEditor(handle, connection);
                })
                .catch(reportLoadFailure);
            },
          });
          document = connection;
          connectionRef.current = connection;
          session.open(connection);
        })
        .catch(reportLoadFailure);
    };
    const reopen = () => readingAs(backgroundRead(), () => admit(true));
    admit();

    return () => {
      mounted = false;
      window.clearTimeout(refusalTimer);
      window.clearTimeout(syncWait);
      readmitRef.current = undefined;
      teardown();
      if (sessionRef.current === session) sessionRef.current = undefined;
    };
  }, [
    anchoredBlockId,
    artifact.id,
    createEditor,
    define,
    definable,
    firstTextTiming,
    documentRef,
    foldEntry,
    focusInEditor,
    followBlockHash,
    hasRequirementSlots,
    leaveTheCursor,
    liveAccess,
    loadTransport,
    openLink,
    outlineZoom,
    page,
    openTableFrames,
    pendingWaiter,
    queryClient,
    quoteReply,
    returnTheCursor,
    showZoom,
    undo,
    whenSent,
  ]);

  const textReadAt = liveTextQuery.isSuccess ? liveTextQuery.dataUpdatedAt : undefined;
  useEffect(() => {
    if (textReadAt === undefined || admission === undefined) return;
    const { queryKey } = liveTextQueryOptions(artifact.id);
    const text = queryClient.getQueryCache().find({ exact: true, queryKey });
    const refreshed = text !== undefined && lastReadContext(text)?.purpose === "background";
    readingAs(refreshed ? backgroundRead() : readContext(), () => readmitRef.current?.());
  }, [admission, artifact.id, queryClient, textReadAt]);

  useTextAgainOnFocus({
    artifact,
    artifactId: artifact.id,
    failed: admission !== undefined || liveTextQuery.isError,
    watches: page,
  });
  useEffect(() => {
    const reconnect = () => connectionRef.current?.reconnect();
    window.addEventListener("focus", reconnect);
    return () => window.removeEventListener("focus", reconnect);
  }, []);

  useEffect(() => {
    setQuoteRefusal(undefined);
    if (isClosed) leaveTheCursor();
    constructionRef.current?.setAccess(liveAccess(connectionRef.current, isClosed));
    if (wasClosedRef.current && !isClosed) {
      readmit();
    }
    wasClosedRef.current = isClosed;
  }, [isClosed, leaveTheCursor, liveAccess, readmit]);

  useEffect(returnTheCursor);
  useEffect(() => afterTheLastDialog(returnTheCursor), [returnTheCursor]);

  useEffect(() => {
    editorRef.current?.setActiveMarks(activeMarkId === undefined ? [] : [activeMarkId]);
  }, [activeMarkId]);

  useEffect(() => {
    if (editorHandle === undefined || !page) return;
    const root = editorHandle.view.dom;
    const refresh = () => setSearchHighlights(root, highlightTerm);
    if (!refresh() || highlightTerm === "") return;
    let frame = 0;
    const observer = new MutationObserver(() => {
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(refresh);
    });
    observer.observe(root, { characterData: true, childList: true, subtree: true });
    return () => {
      observer.disconnect();
      cancelAnimationFrame(frame);
      setSearchHighlights(root, "");
    };
  }, [editorHandle, highlightTerm, page]);

  useEffect(() => {
    drawLostDocumentLine();
    return drawLostDocumentLine;
  }, []);
  const allHeldKeys = useSyncExternalStore(onHeldKeys, heldKeysNow);
  const heldKeys = allHeldKeys?.document === artifact.id ? allHeldKeys : undefined;
  const admittedReadOnly = schemaReadOnly && !isClosed && connection === "connected";
  const buildBehind = useBuildBehind(admittedReadOnly);
  const textIs = ((): TextIs => {
    if (admittedReadOnly && buildBehind) return "of a retired build";
    if (isClosed || schemaReadOnly || shownLoadError !== undefined) return "closed";
    if (admission !== undefined && !newerContent) return "closed";
    if ((editorHandle === undefined && !cursorGone) || refusing) return "coming back";
    if (editorAccess(page, isClosed, schemaReadOnly) === "edit") return "there";
    const question = heldKeys?.question;
    const boxIsBack =
      question === undefined
        ? anchoredThread !== undefined
        : openBlockAsks.some((ask) => ask.block_id === question);
    return boxIsBack ? "there" : "closed";
  })();

  return (
    <section
      aria-label="Document editor"
      className="space-y-4"
      {...{ [DOCUMENT_PLACE]: artifact.id }}
    >
      <NameVersionDialog
        error={nameVersion.error}
        onClose={() => {
          if (!nameSubmitGuard.held()) resetNameVersion();
          setIsNameDialogOpen(false);
        }}
        onSave={(summary) => nameSubmitGuard.guard(() => nameVersion.mutate(summary))}
        open={isNameDialogOpen}
        saving={isNamingVersion}
      />
      {definition === undefined ? null : <DefinePopover {...definition} />}
      {nameVersion.unanswered === undefined ? null : (
        <LandedWithoutAnswer what={`The version “${nameVersion.unanswered.variables}”`} />
      )}
      {rebuild.unanswered === undefined ? null : (
        <LandedWithoutAnswer what={`The rebuild of ${artifact.name}`} />
      )}
      {isClosed ? <p>This issue is closed. Its document is read-only.</p> : null}
      {newerContent ? (
        <p role="status">
          This document holds content this version of Dispatch cannot show yet. It reloads in a
          minute.
        </p>
      ) : null}
      {busy ? <DispatchBusy /> : null}
      {rebuild.data?.source === "saved_version" ? (
        <p role="status">
          Dispatch rebuilt this document from version {rebuild.data.source_version}, its latest
          saved version. Any edits made after that version are gone.
        </p>
      ) : null}
      {quoteRefusal === undefined ? null : <p role="status">{quoteRefusal}</p>}
      <UnsavedInput artifactId={artifact.id} />
      <HeldKeysLine held={heldKeys} text={textIs} />
      {removedAdmission === undefined ? null : (
        <div className="space-y-3" data-testid="removed-document">
          <p className={failedText} role="alert">
            {removedAdmission.message}
          </p>
          <KeptEditsPanel
            answer={{ kind: removedAdmission.kind }}
            artifactId={artifact.id}
            login={user.login}
          />
        </div>
      )}
      {repairError === undefined ? null : (
        <div className="space-y-3" role="alert">
          <p className={failedText}>{repairError.message}</p>
          <p>Upload markdown to replace and repair this document.</p>
          <ArtifactDropZone upload={repairUpload}>
            <ArtifactUploadRow upload={repairUpload} />
          </ArtifactDropZone>
        </div>
      )}
      {rebuildError === undefined ? null : (
        <div className="space-y-3" role="alert">
          <p className={failedText}>{rebuildError.message}</p>
          <p>
            A rebuild gives this document a new history. It keeps every edit that Dispatch could add
            to its text, if its stored updates still give a document that Dispatch can read and
            store. If not, it restores the latest saved version, and later edits are gone.
          </p>
          <PaletteScope name={palette}>
            <Button
              onClick={(event) => {
                armHeldClick(event);
                if (window.confirm("Rebuild this document? This replaces its stored history.")) {
                  rebuild.mutate();
                }
              }}
              pending={rebuild.isPending}
            >
              {rebuild.isPending ? "Rebuilding…" : "Rebuild this document"}
            </Button>
          </PaletteScope>
          {rebuild.isError ? (
            <p className={failedText}>
              {}
              {doubtedNote(
                rebuild.error,
                `the rebuild of ${artifact.name}`,
                "made",
                "Rebuilding again sends a new rebuild."
              ) ??
                (rebuild.error instanceof Error
                  ? rebuild.error.message
                  : "Could not rebuild this document.")}
            </p>
          ) : null}
        </div>
      )}
      {}
      {admittedReadOnly && heldKeys === undefined ? <p>Reload to edit.</p> : null}
      {}
      {page && version === undefined && openDecision !== undefined ? (
        <nav
          aria-label="Open decisions"
          className={`flex min-h-11 items-center gap-2 ${tooltips ? "md:h-7 md:min-h-0" : "md:min-h-7"}`}
        >
          <span className={countPill}>
            {openBlockAsks.length === 1
              ? "1 open decision"
              : `${openBlockAsks.length} open decisions`}
          </span>
          {}
          <PlainText
            taskComments={WHOLE_TEXT}
            markdown={openDecision.question}
            source={textSource}
            surface="document-open-decision"
            tree={openDecision.question_tree}
          >
            {(question, label) => (
              <Link
                className={`block min-w-0 max-w-[90ch] ${tooltips ? "truncate" : "[overflow-wrap:anywhere]"} text-sm font-medium underline ${tooltips ? `${linkText} ${linkHoverText}` : pageInkText}`}
                title={tooltips ? (label ?? openDecision.question) : undefined}
                to={{ hash: blockFragment(openDecision.block_id ?? ""), search }}
              >
                {tooltips ? (
                  <TruncatedText>{question ?? openDecision.question}</TruncatedText>
                ) : (
                  (question ?? openDecision.question)
                )}
              </Link>
            )}
          </PlainText>
          {openBlockAsks.length > 1 ? (
            <span className="ml-auto flex">
              <PaletteScope name={palette}>
                <IconButton
                  icon="chevron-right"
                  label="Next open decision"
                  onClick={() =>
                    setOpenDecisionIndex((current) => (current + 1) % openBlockAsks.length)
                  }
                />
              </PaletteScope>
            </span>
          ) : null}
        </nav>
      ) : null}
      {specMarks.changed === undefined ? null : (
        <p className={`text-sm ${tooltips ? textSecondaryOnCanvas : pageMutedText}`} role="status">
          {readLineText(specMarks.changed)}
        </p>
      )}
      {shownLoadError === undefined || admissionHidesEditor ? null : (
        <p className={failedText} role="alert">
          This document could not load: {shownLoadError}
        </p>
      )}
      {insertions !== undefined && page ? (
        <DocumentInsertions
          editor={editorHandle}
          menus={insertions === "menus"}
          enabled={editorAccess(page, isClosed, schemaReadOnly) === "edit" && version === undefined}
          owner={uploadOwner}
          session={sessionRef}
        />
      ) : null}
      <article
        aria-busy={(!page && awaitsEditor && editorHandle === undefined) || undefined}
        aria-label="Document"
        // biome-ignore lint/plugin/literal-style: not a gap: the room of a block count, a button 44 px wide with 4 px before it
        className={`dispatch-doc relative${!page || hasBlockReferences ? " pr-12" : ""}`}
        {...{ [DOCUMENT_DRAWN_ATTRIBUTE]: editorHandle !== undefined || undefined }}
        data-read-only={isClosed || schemaReadOnly}
        hidden={version !== undefined || admissionHidesEditor}
      >
        <div ref={root} />
        {anchoredThread === undefined ? null : (
          <AnchoredThread key={anchoredThread.blockId} slot={anchoredHost?.slot}>
            {anchoredThread.children}
          </AnchoredThread>
        )}
        {version === undefined && requirementCoverage !== undefined ? (
          <RequirementMarks
            hosts={requirementHosts}
            requirements={requirementCoverage.requirements}
          />
        ) : null}
        {}
        <ReadTogether waiting={awaitsEditor}>
          <EditorTableControls tables={tables} />
          <DocumentReferences editor={editorHandle} source={textSource} />
          {version === undefined && !admissionHidesEditor ? (
            <DocumentParagraphs
              classifier={page ? undefined : classifyIssueQueryParagraph}
              editor={editorHandle}
            />
          ) : null}
          <DocumentRefPicker
            editor={editorHandle}
            enabled={editorAccess(page, isClosed, schemaReadOnly) === "edit"}
            issueKey={owner.kind === "issue" ? owner.key : undefined}
            project={owner.kind === "document" ? owner.project : undefined}
          />
          {askBlockHosts.map((host) => {
            const blockId = String(host.node.attrs.blockId);
            if (blockId === hostedBlockId) return null;
            return (
              <AskBlockCard
                ask={blockAsks.find((candidate) => candidate.block_id === blockId)}
                host={host}
                hostedCard={hostedBlockCard}
                inBody={false}
                key={host.key}
                owner={blockOwner}
                readOnly={blocksReadOnly}
                rowResolution={isClosed}
                served={servedAsks.get(blockId)}
              />
            );
          })}
        </ReadTogether>
        {hasBlockReferences && blockReferencesQuery.data !== undefined ? (
          <aside
            aria-label="Block references"
            className="pointer-events-none absolute top-0 right-0 w-12"
          >
            {}
            <PaletteScope name={palette}>
              <ul>
                {blockReferencesQuery.data
                  .filter(
                    (block) =>
                      block.references.comments + block.references.asks > 0 &&
                      (zoomFilter?.shows(block.id, null) ?? true)
                  )
                  .map((block) => {
                    const count = block.references.comments + block.references.asks;
                    return (
                      <li
                        className="pointer-events-auto absolute right-0 flex any-pointer-coarse:-mt-2"
                        key={block.id}
                        style={{ top: `${blockPlacements.get(block.id)?.top ?? 0}px` }}
                      >
                        <TextButton
                          aria-label={`${count} references on block`}
                          corner="full"
                          data-block-references={block.id}
                          onClick={() => {
                            marginRef.current.filterToBlock(block.id);
                            focusInEditor((reveal) =>
                              editorRef.current?.focusBlock(block.id, { reveal })
                            );
                          }}
                          tone="inherit"
                          wrap
                        >
                          <span className="flex items-center justify-center any-pointer-coarse:size-11">
                            <span className={`${countPill}${tooltips ? "" : " border"}`}>
                              {count}
                            </span>
                          </span>
                        </TextButton>
                      </li>
                    );
                  })}
              </ul>
            </PaletteScope>
          </aside>
        ) : null}
      </article>
      {version === undefined ? null : versionQuery.isError ? (
        <section aria-label={`Document version ${version}`} className="space-y-3">
          <p>
            No version {version} of {artifact.name}.
          </p>
          <Link
            to={
              owner.kind === "document"
                ? buildProjectPath({
                    kind: "document",
                    project: owner.project,
                    slug: owner.slug,
                  })
                : artifact.primary
                  ? buildIssuePath({ key: owner.key, kind: "spec" })
                  : buildIssuePath({
                      key: owner.key,
                      kind: "artifact",
                      slug: artifact.slug,
                    })
            }
          >
            View current version
          </Link>
        </section>
      ) : versionQuery.isPending ? (
        <p>Loading version…</p>
      ) : showDiff && versionMarkdown !== undefined ? (
        <ChangeView after={liveMarkdown} before={versionMarkdown} />
      ) : (
        <div data-testid="version-view">
          <VersionView
            artifactId={artifact.id}
            asks={blockAsks}
            createdAt={versions.find((item) => item.number === version)?.created_at}
            definePlace={definePlace}
            factsInHeader={factsInHeader}
            highlight={highlight}
            issueKey={artifact.issue_key}
            keyScope={page ? "document" : "inbox"}
            onQuoteReply={quoteVersion}
            owner={owner.kind === "document" ? owner : undefined}
            servedAsk={servedAsk}
            version={version}
          />
        </div>
      )}
    </section>
  );
}
