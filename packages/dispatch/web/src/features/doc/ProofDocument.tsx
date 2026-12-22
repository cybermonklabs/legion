import { decodeBlockId } from "@legion/contracts/dispatch-block-ref";
import { isIdPrefix } from "@legion/contracts/dispatch-text-rules";
import type { AnchoredBlockHost } from "@legion/proof-editor";
import { quoteAnchor } from "@legion/proof-editor/display";
import { bindRemoteMarks, FRAGMENT_NAME } from "@legion/proof-editor/roots";
import type {
  DocumentConnection,
  PendingState,
  RefusalOutcome,
} from "@legion/proof-editor/transport";
import { queryOptions, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";
import { Link, useLocation } from "react-router-dom";
import {
  ApiError,
  api,
  isArtifactDeleted,
  isDocumentNewerContent,
  isDocumentRemoved,
  isDocumentSchemaError,
  isDocumentUnloadable,
} from "../../api/client";
import { artifactBlocksQuery, issueAsksQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type {
  Artifact,
  Ask,
  AskWithTrees,
  AuthenticatedUser,
  RequirementCoverage,
  Version,
} from "../../api/types";
import { TruncatedText } from "../../components/TruncatedText";
import { useTooltips } from "../../components/tooltips";
import { copyText } from "../../lib/clipboard";
import { badgeMed, pageFailedText, pageLabelChip, pagePaperBg } from "../../theme/classes";
import {
  dangerText,
  linkHoverText,
  linkText,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { versionsNewestFirst } from "../artifacts/ArtifactHeader";
import {
  ArtifactDropZone,
  ArtifactUploadRow,
  CLOSED_ISSUE_UPLOAD_REFUSAL,
  useArtifactUpload,
} from "../artifacts/ArtifactUpload";
import type { AskAnswered } from "../ask-body/ask-writes";
import { KeptEditsPanel } from "../kept-edits/KeptEdits";
import { recordShownDocument } from "../kept-edits/kept-rows";
import { useMargin } from "../margin/margin-context";
import type { MarginOwner } from "../margin/useMarginItems";
import { blockFragment } from "../refs/block-reference";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { PlainText } from "../refs/plain-text";
import { ReadTogether } from "../refs/reference-reads-together";
import { watchPicturePath } from "../refs/reference-target";
import { buildDispatchReference, documentRoute } from "../refs/routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf, uniquePrefixMatch } from "../refs/text-references";
import { keyTokens, useKeymap, useKeymapScope } from "../shell/keymap";
import { COMPACT_VIEWPORT_QUERY } from "../shell/useDialog";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { AskBlockCard } from "./AskBlockCard";
import type { RequirementBlockHost } from "./ask-block";
import { BLOCK_ID_ATTRIBUTE, BLOCK_ID_SELECTOR } from "./block-id";
import { watchBlockPlaces } from "./block-places";
import { ChangeView } from "./ChangeView";
import { type ConnectionState, colorForLogin, type ShownPending } from "./connection";
import { creationHoldLine } from "./creation-hold-line";
import { DocumentInsertions } from "./DocumentInsertions";
import { DocumentRefPicker } from "./DocumentRefPicker";
import { defineKey, documentPlace, useDocumentDefine } from "./document-define";
import { DocumentReferences, useReferenceClick } from "./document-references";
import type { EditorConstruction, EditorHandle, EditorOptions } from "./editor";
import type { Highlight } from "./highlight";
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
import { compiledBlockSchema, presentedSchemaCreatable } from "./schema";
import { readLineText, useSpecMarks } from "./spec-marks";
import { type AskBlockHost, type ServedAsk, servedAskOfBlock } from "./typed-block-drawing";
import { VersionView } from "./VersionView";

/** Define's key in a document's edit view, where `d` types a letter: free in browsers, macOS and
 *  Dispatch (⌘⌥D is the Dock's); Y is Google Docs' Define key. */
const DEFINE_IN_EDITOR_KEYS = "$mod+Alt+y";

/**
 * The mark the drawn document carries once its editor has built every one of its blocks, which
 * the `<article>` below stamps.
 *
 * The build draws the document a batch of blocks at a time
 * (`@legion/proof-editor`'s `progressive-build.ts`), so a document already holding blocks says
 * nothing about a block it has not reached yet. A reader of the drawn document that has to tell
 * a block this document does not hold from one the build is still on its way to - the Inbox's
 * column, which falls back where the block it was opened at is not there
 * (`inbox/PaneDocument.tsx`) - waits for this mark before it decides.
 */
export const DOCUMENT_DRAWN_ATTRIBUTE = "data-document-drawn";

/** The one block of `root` whose id starts with `prefix`, or undefined where none does or two
 *  or more do (`uniquePrefixMatch`). The editor's own rendered blocks are the answer, the same
 *  `[data-block-id]` elements `focusBlock` looks a whole id up in, so a block link written short
 *  costs no read; a block the editor draws twice carries its id twice, which is that one block. */
function wholeBlockId(root: HTMLElement, prefix: string): string | undefined {
  const ids: string[] = [];
  for (const element of root.querySelectorAll<HTMLElement>(BLOCK_ID_SELECTOR)) {
    ids.push(element.getAttribute(BLOCK_ID_ATTRIBUTE) ?? "");
  }
  return uniquePrefixMatch(ids, prefix);
}

const CONTROL_CHARACTERS = /\p{Cc}/gu;

/** The live document's text as the server reads it now. A read of it decides whether the editor
 * may connect: the server answers `409 DOC_SCHEMA` for a stored tree outside the Proof schema. */
export const liveTextQueryOptions = (artifactId: string) =>
  queryOptions({
    queryKey: ["artifact", artifactId, "text"],
    queryFn: () => api.getArtifactText(artifactId),
  });

/** An ask of the owner's read, with the server's reading of its question beside it, which the
 *  open-decision link draws (`document-open-decision`). */
type OwnerAsk = Ask & Pick<AskWithTrees, "question_tree">;

/** The asks of the document `artifactId`'s owner, in every state: the issue's, under the key and
 * with the read the issue page takes them from (`issueAsksQuery`), or, where `issueKey` is null,
 * the document's own, as a project document's are. A rendered ask block reads who asked from
 * these, and the server's read of its ask (`servedAskOfBlock`). The issue's read answers rows that
 * carry more than an ask, so the options take either read's key and fetch and read both as asks,
 * each with its question's reading. */
export const ownerAsksQueryOptions = (artifactId: string, issueKey: string | null) => {
  const { queryKey, queryFn } =
    issueKey === null
      ? {
          queryKey: ["artifact", artifactId, "asks"],
          queryFn: () => api.listArtifactAsks(artifactId),
        }
      : issueAsksQuery(issueKey);
  return queryOptions<OwnerAsk[], Error, OwnerAsk[], string[]>({ queryKey, queryFn });
};

/** Why an admission left the live editor closed, from its own `/text` read: a tree outside the
 * Proof schema the page offers to repair from markdown, a stored history that cannot load the page
 * offers to rebuild, content the build that answered cannot read yet, which the page reads again
 * on its own, a document that is gone or deleted, whose saved edits the page shows, or any other
 * failure. */
interface AdmissionBlock {
  readonly kind: "repair" | "rebuild" | "newer" | "removed" | "deleted" | "failed";
  readonly message: string;
}

function admissionBlock(error: unknown): AdmissionBlock {
  const message = error instanceof Error ? error.message : String(error);
  if (isDocumentSchemaError(error)) {
    // Only a process of this page's own build says the stored tree is outside every build's
    // schema. Another build's answer, unmarked or marked with its own version, is content that
    // build cannot read, which a replacement from markdown would delete.
    const own = error instanceof ApiError && error.schemaVersion === compiledBlockSchema.version;
    return { kind: own ? "repair" : "newer", message };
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

/** How long a socket the server refused, or a read that found content the build that answered
 * cannot read, waits before its admission reads `/text` again, by how many refusals in a row
 * precede it. Past the last a socket the server closed as rebuilt or as opened before a delete
 * stops reconnecting: a fresh read decides what follows, so a refusal is normally followed by an
 * answer the page acts on, never by an endless reconnect. */
const SCHEMA_REFUSAL_DELAYS_MS = [0, 1_000, 2_000, 4_000, 8_000] as const;

/** How long a read that found content this build cannot read waits past the last of
 * `SCHEMA_REFUSAL_DELAYS_MS`: a release that rolls out a build reading it takes minutes, and the
 * page says it reloads in a minute. */
const NEWER_CONTENT_RELOAD_MS = 60_000;

/** How long after a document view starts loading, its admission's `/text` read and transport
 * import included, the page's reads wait for its first sync before they stop waiting for its first
 * wave of link titles (`ReadTogether`). A socket that connects and never syncs, or an admission that
 * never ends, would otherwise hold the margin's reads, which Dispatch answers over HTTP, for good. A
 * document that has synced by then holds them until its first wave mounts, however long its editor
 * takes to build. */
const FIRST_SYNC_WAIT_MS = 2_500;

/** What the live editor lets the reader do. A closed issue's document takes comments by quote (the
 * bar's Comment, beside Define, which writes nothing): the server admits every socket on a closed
 * issue read-only, so its admission cannot say whether this editor's schema is outdated too. On an
 * open issue a read-only admission means it is, and the document takes nothing until a reload,
 * since this editor's reading of it may not be the server's. A reading column (`page` false)
 * takes neither edits nor comments: a reader who clicks into the text beside a list is only
 * reading. */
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

/** The document chrome reports its state upward so an issue can place its controls in the active
 * Spec tab row. Project document pages retain their artifact-header toolbar. */
export interface DocumentToolbar {
  /** The document the toolbar is of, whose kept rows its connection dot links to. */
  artifactId: string;
  connection: ConnectionState;
  pending: ShownPending | undefined;
  isNamingVersion: boolean;
  requestNamedVersion(): void;
  copyBlockLink(): Promise<boolean>;
  versions: Version[];
}

export interface ProofDocumentProps {
  /** A thread drawn inside the document column, directly below the block it is anchored to, and
   *  the document mark whose quote is highlighted while it is shown: what the Inbox's reading
   *  pane does with the comment thread it selected (`surface="pane"`). The thread reaches the
   *  block through a node view's slot, never injected DOM (`installTypedBlocks`), so it is drawn
   *  only once the editor has drawn that block; a `blockId` the document does not hold draws
   *  nothing, which is what the pane falls back from. Changing the block reopens the editor, so a
   *  host that follows a selection settles it first, as the pane does. */
  anchoredThread?: {
    readonly blockId: string;
    readonly children: ReactNode;
    readonly markId: string | null;
  };
  artifact: Artifact;
  /** The Element Timing identifier the document's first text block that holds words carries,
   *  where its paint is a view's first screen (`lib/first-load.ts`). Fixed for the life of a
   *  mount. */
  firstTextTiming?: string;
  /** Told whether the document holds words, with `firstTextTiming` (`firstTextTimingPlugin`). */
  onFirstText?: (hasWords: boolean) => void;
  highlight: Highlight | undefined;
  highlightTerm?: string;
  /** Enables the insert and table menus, and uploads files into this document. */
  insertMenus?: boolean;
  isClosed: boolean;
  owner: MarginOwner;
  showDiff: boolean;
  /** Called beside the document's own refresh once the server has recorded an answer written in
   *  one of its decision blocks, so a host that selected the question learns it was answered. */
  onAskAnswered?: AskAnswered;
  /** Called with the editor's view as the document constructs it, before its build draws a
   *  block: a host that acts on the view itself - a row of an issue's outline holds every edit
   *  of it to the row's own block (`issue-page/node-caret.ts`) - takes it here, so its hold
   *  stands from the first batch the build draws, which takes the reader's edits
   *  (`@legion/proof-editor`'s `beforeBuild`). */
  onEditorConstructed?(editor: Pick<EditorHandle, "view">): void;
  /** Called with this document's live editor once its build has drawn the document into it -
   *  the same view `onEditorConstructed` was given - and with `undefined` as it tears that
   *  editor down. */
  onEditorHandle?(handle: EditorHandle | undefined): void;
  onToolbarChange?(toolbar: DocumentToolbar | undefined): void;
  /** Called in `pane` only, with the server's reason, when the document cannot be opened: a tree
   *  outside the Proof schema, a history that cannot load, or any other failed admission. The
   *  page offers a repair or a rebuild for those; a column beside a list offers neither, so it
   *  tells its host, which shows the question's card instead. */
  onUnavailable?(reason: string): void;
  onVersionChange(version: number | null): void;
  /** The live spec's coverage read, whose marks each requirement block carries in the slots of
   *  its own node view (`requirement-marks.tsx`): `requirements` is `undefined` while the read is
   *  out and after it failed, and then no block draws a mark. The Spec panel alone passes it.
   *  Passing it at all is what gives the editor's requirement blocks their slots, so it is fixed
   *  for the life of a mount: a new read redraws the marks and builds no new editor. Nothing is
   *  drawn while a `version` is shown. */
  requirementCoverage?: {
    readonly requirements: readonly RequirementCoverage[] | undefined;
  };
  /** Where this document is drawn. `page` (default) is the document's own page, which claims the
   *  page-level singletons: the margin's document registration, the `document` keymap scope, the
   *  `dispatch-search` highlight registry, the Open-decisions navigator, the version toolbar and
   *  the block link in `window.location.hash`. `pane` is a reading column beside something else
   *  (the Inbox's), which claims none of them, publishes no presence and takes no edits; its
   *  decision blocks still host their answer form. Fixed for the life of a mount. */
  surface?: "page" | "pane";
  /** Which history the editor's Undo and Redo take the reader's edits back from
   *  (`@legion/proof-editor`'s `undo`): `shared` (default), this reader's changes to the room's
   *  document, or `local`, the editor's own history. Fixed for the life of a mount. */
  undo?: EditorOptions["undo"];
  user: AuthenticatedUser;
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
    // Inline formatting shares a text run; blocks and hard breaks separate runs.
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
  firstTextTiming,
  onFirstText,
  highlight,
  highlightTerm = "",
  insertMenus = false,
  isClosed,
  owner,
  onAskAnswered,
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
  // The editor is built once for a mount, and tells the latest callback.
  const onFirstTextRef = useRef(onFirstText);
  onFirstTextRef.current = onFirstText;
  const root = useRef<HTMLDivElement>(null);
  const editorRef = useRef<EditorHandle | undefined>(undefined);
  // The editor effect's construction, for the close below: the editor from its construction on,
  // built or still building.
  const constructionRef = useRef<EditorConstruction | undefined>(undefined);
  // The handle this document's references are drawn through, beside the ref the callbacks reach
  // it by: the titles are a render of their own, so the surface that draws them re-renders with
  // the editor it draws into.
  const [editorHandle, setEditorHandle] = useState<EditorHandle | undefined>(undefined);
  // The dispose of the latest focus's re-run after the diagrams draw (`focusInEditor`).
  const disposeRefocusRef = useRef<(() => void) | undefined>(undefined);
  /** The live editor's connection, for a reopened issue's re-admission (`readmit`). */
  const connectionRef = useRef<DocumentConnection | undefined>(undefined);
  /** The live connection an update refusal stopped, from the stop until the teardown after its
   *  outcome settles: its editor takes no edit and it is not admitted again. */
  const stoppedConnectionRef = useRef<DocumentConnection | undefined>(undefined);
  const isClosedRef = useRef(isClosed);
  /** Whether the issue was closed when the access effect last ran, so it sees a reopen. */
  const wasClosedRef = useRef(isClosed);
  const schemaReadOnlyRef = useRef(false);
  const userRef = useRef(user);
  // The thread the host draws below one block, and the mark it highlights: both are read through
  // refs by the editor's own effects, so a host that re-renders rebuilds nothing.
  const [anchoredHost, setAnchoredHost] = useState<AnchoredBlockHost | undefined>(undefined);
  // The requirement blocks' slots the coverage marks are drawn in, as the editor's node views
  // publish them. Whether its blocks have slots is the one thing the editor's effect reads of the
  // coverage, so a new read redraws the marks and rebuilds nothing.
  const [requirementHosts, setRequirementHosts] = useState<readonly RequirementBlockHost[]>([]);
  const hasRequirementSlots = requirementCoverage !== undefined;
  const anchoredBlockId = anchoredThread?.blockId;
  const activeMarkId = anchoredThread?.markId ?? undefined;
  const activeMarkIdRef = useRef(activeMarkId);
  activeMarkIdRef.current = activeMarkId;
  // The host's holds on the editor, read through refs like the mark above, so a host that
  // re-renders reopens nothing.
  const onEditorConstructedRef = useRef(onEditorConstructed);
  onEditorConstructedRef.current = onEditorConstructed;
  const onEditorHandleRef = useRef(onEditorHandle);
  onEditorHandleRef.current = onEditorHandle;
  const [connection, setConnection] = useState<ConnectionState>("connecting");
  const [pending, setPending] = useState<PendingState | undefined>(undefined);
  // How many of the person's edits the server's last refusal of an update cost, how many of those
  // are kept, how many of the kept ones only this tab's memory keeps, and what held creation where
  // the refusal was the creation hold's: they outlive the connection that closed, until this
  // document is opened again.
  const [refusedEdits, setRefusedEdits] = useState<
    Pick<RefusalOutcome, "dropped" | "held" | "kept" | "keptInTab"> | undefined
  >(undefined);
  const shownPending = useMemo<ShownPending | undefined>(
    () =>
      pending === undefined || refusedEdits === undefined
        ? pending
        : {
            ...pending,
            refused: refusedEdits.dropped,
            refusedHeld: refusedEdits.held,
            refusedKept: refusedEdits.kept,
            refusedKeptInTab: refusedEdits.keptInTab,
          },
    [pending, refusedEdits]
  );
  // Whoever waits for this browser's edits of this document to reach the server
  // (`DocumentBridge.whenSent`), beside the state the toolbar renders: the margin asks from a
  // callback the editor holds for the document's lifetime, and the pending reports below answer
  // it. One waiter serves every document this page shows, since each report and each wait names
  // the document it is about.
  const pendingWaiter = useMemo(() => createPendingWaiter(), []);
  const [loadError, setLoadError] = useState<string | undefined>(undefined);
  // Whether the page's reads have stopped waiting for this load's first sync: its connection went
  // offline before it, or `FIRST_SYNC_WAIT_MS` passed without it. Its editor may then never come,
  // so the page's reads stop waiting for this document's first wave (`ReadTogether`), and the
  // provider's reconnect tries, which report `connecting` again, do not hold them again.
  const [syncGivenUp, setSyncGivenUp] = useState(false);
  const [schemaReadOnly, setSchemaReadOnly] = useState(false);
  /** Why the closed document's last Comment opened no composer, for the reader. */
  const [quoteRefusal, setQuoteRefusal] = useState<string | undefined>(undefined);
  const [openDecisionIndex, setOpenDecisionIndex] = useState(0);
  const { createEditor, loadTransport } = useContext(DocumentRuntime);
  const margin = useMargin();
  const { blockPlacements } = margin;
  // The editor effect and its callbacks reach the margin's latest functions through this ref
  // rather than listing them as dependencies, so a margin re-render never rebuilds the editor.
  const marginRef = useRef(margin);
  marginRef.current = margin;
  const queryClient = useQueryClient();
  // Where a `#id` in this document's text resolves: this document, whose question blocks
  // declare the asks it names (`refs.ScopeOf` of a document version is the document).
  const textSource = useMemo(
    () => textSourceOf("artifact", artifact.id, artifact.issue_key),
    [artifact.id, artifact.issue_key]
  );
  const followReference = useReferenceClick();
  // The address's fragment as the dashboard's own navigation leaves it: a click on a link to a
  // block of this document changes it in place, firing no event of the browser's own.
  const { hash: routedHash } = useLocation();
  const documentRef = buildDispatchReference(documentRoute(artifact));
  const tooltips = useTooltips();
  // Inside `NoTooltips` each colour the document's own lines and controls draw is one of the new
  // issue page's: a refusal is its failed red, a reading of the document its muted words, a
  // count its label chip, the open decision a link in the ink, and a control its header
  // control's rule and muted words on the paper. What the editor, the decision blocks and the
  // references draw is theirs.
  const failedText = tooltips ? dangerText : pageFailedText;
  const countChip = tooltips ? `${badgeMed.bg} ${badgeMed.text}` : pageLabelChip;
  const controlOnPage = `${pageLineBorder} ${pagePaperBg} ${pageMutedText}`;
  const artifactQuery = useQuery({
    queryKey: ["artifact", artifact.id],
    queryFn: () => api.getArtifact(artifact.id),
  });
  const liveTextQuery = useQuery(liveTextQueryOptions(artifact.id));
  // The repair replaces this document, so it uploads under the document's own name whatever the
  // picked file is called; a closed issue takes none.
  const uploadOwner = owner.kind === "issue" ? { issue: owner.key } : { project: owner.project };
  const repairUpload = useArtifactUpload(uploadOwner, {
    name: artifact.name,
    refusal: isClosed ? CLOSED_ISSUE_UPLOAD_REFUSAL : null,
  });
  const [admission, setAdmission] = useState<AdmissionBlock | undefined>(undefined);
  // Set while an admission is blocked: admits again, once the next read of the text succeeds.
  const readmitRef = useRef<(() => void) | undefined>(undefined);
  /** Has this document admitted again, the one way in: a blocked admission has no connection to
   *  readmit, so it re-reads the text and connects (`readmitRef`, set only while it is blocked);
   *  a live one asks its connection to be admitted again (`DocumentConnection.readmit` says which
   *  sockets that closes) - which is what a reopened issue needs, since the admission of the
   *  socket it has is the closed issue's. The new admission reaches `onAdmission` and the pending
   *  sync alike, so the rows the read-only admission kept are restored and sent. */
  const readmit = useCallback(() => {
    const blocked = readmitRef.current;
    if (blocked !== undefined) {
      blocked();
      return;
    }
    const live = connectionRef.current;
    if (live === undefined || live === stoppedConnectionRef.current) {
      return;
    }
    live.readmit();
  }, []);
  // A reading column offers no repair and no rebuild: it is not the document's page, and a
  // reader beside a list of questions has not come to mend a document. A blocked admission is
  // reported upward instead (`onUnavailable`), and the host - the Inbox's pane - falls back to
  // the question's own card. The callback is reached through a ref so a host that re-renders
  // with a new closure never re-reports the same block.
  const onUnavailableRef = useRef(onUnavailable);
  onUnavailableRef.current = onUnavailable;
  /** The document's own page, as against the Inbox's reading column: the page claims the
   *  page-level singletons (the keymap scope, the margin, the search highlights and the
   *  toolbar), takes edits, and offers the repair and rebuild prompts. `surface` is fixed for
   *  the life of a mount, so every effect below lists this and none is rebuilt for it. */
  const page = surface === "page";
  /** What the live editor of `connection` lets the reader do: nothing but read while an update
   *  refusal has stopped that connection (`stoppedConnectionRef`), else as `editorAccess` decides.
   *  Like `page`, it is fixed for the life of a mount. */
  const liveAccess = useCallback(
    (connection: DocumentConnection | undefined, closed: boolean) =>
      connection !== undefined && connection === stoppedConnectionRef.current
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
  // Content this build cannot read yet. The page says so and reads again; a reading column says
  // nothing of it, since it has already reported the block upward and its host shows the
  // question's own card instead.
  const newerContent = page && admission?.kind === "newer";
  // An admission the page explains in place of the editor: the repair and rebuild offers, the
  // newer-content note, and a document that is gone or deleted (`isDocumentRemoved`,
  // `isArtifactDeleted`), where the page shows the edits this browser kept of it.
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
  const blockReferencesQuery = useQuery({
    ...artifactBlocksQuery(artifact.id),
    enabled: version === undefined,
  });
  // When the aside is drawn, leave 3rem for its 2.75rem button and a gap.
  const hasBlockReferences = blockReferencesQuery.data?.some(
    (block) => block.references.comments + block.references.asks > 0
  );
  const versionQuery = useQuery({
    enabled: version !== undefined,
    queryKey: ["artifact", artifact.id, "version", version],
    queryFn: () => api.getArtifactVersion(artifact.id, version ?? 0),
  });
  const asksQuery = useQuery(
    ownerAsksQueryOptions(artifact.id, owner.kind === "issue" ? owner.key : null)
  );
  /** Every ask indexed from a typed block of this document, in every state — the rendered blocks
   * read who asked from these, and an answered block still names its asker. */
  const blockAsks = useMemo(
    () =>
      (asksQuery.data ?? []).filter(
        (ask) => typeof ask.block_id === "string" && ask.block_artifact?.id === artifact.id
      ),
    [asksQuery.data, artifact.id]
  );
  // Define reads words where they stand: the document, of an issue or a project, and its
  // decision blocks' asks for words selected in one. A past version shown below defines its own
  // (`VersionView`).
  const definePlace = documentPlace(artifact);
  const definable = definePlace !== undefined;
  const defineRetryKey =
    editorAccess(page, isClosed, schemaReadOnly) === "edit"
      ? keyTokens(DEFINE_IN_EDITOR_KEYS).join(" ")
      : "d";
  const { define, popover: definition } = useDocumentDefine(
    root,
    definePlace,
    blockAsks,
    defineRetryKey
  );
  const blocksReadOnly = isClosed || schemaReadOnly;
  const [askBlockHosts, setAskBlockHosts] = useState<readonly AskBlockHost[]>([]);
  // The server's read of the ask the block `blockId` shows (`servedAskOfBlock`), made once per
  // block for each read of the asks and the live text it is made from: a card keeps its served ask
  // across every draw of the document that reads neither again - a redraw of another block's view,
  // a reference's title - so those draw no card again (`AskBlockCard`). A new read of the asks
  // makes every block's served ask anew.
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
  // The served ask of each mounted block, by block id, read for the cards below and for the
  // editor's refusal of a reading in an open ask, which reads the answer states at each edit: a
  // ref, so the editor made once reads the latest asks read.
  const servedAsks = new Map(
    askBlockHosts.map((host) => {
      const blockId = String(host.node.attrs.blockId);
      return [blockId, servedAsk(blockId)] as const;
    })
  );
  const askStates = useRef<ReadonlyMap<string, string>>(new Map());
  askStates.current = new Map(
    [...servedAsks].flatMap(([blockId, served]) =>
      served === undefined
        ? []
        : [[blockId, "ask" in served ? served.ask.state : served.rendered.state] as const]
    )
  );
  const [isNameDialogOpen, setIsNameDialogOpen] = useState(false);
  // Naming a version is the name dialog's form, which shows a refusal itself; a rebuild shows
  // its own beside its button.
  const nameVersion = useKeyedWrite({
    // `write` comes first: `onSuccess` reads its answer.
    write: (summary: string, bounds) => api.createArtifactVersion(artifact.id, { summary }, bounds),
    method: "POST",
    inline: true,
    label: () => `New version of ${artifact.name}`,
    onSuccess: (created) => {
      // Made either way, so the dialog closes and a second press names nothing twice; with no
      // answer to give, the store has read the document again.
      setIsNameDialogOpen(false);
      if (created === null) return;
      // Over any read of the document still out: asked before the version was made, it would
      // take the version back off the list (`replaceQueryData`).
      replaceQueryData<Artifact>(queryClient, ["artifact", artifact.id], (current) => {
        const source = current ?? artifact;
        return {
          ...source,
          versions: [
            ...(source.versions ?? []).filter(({ number }) => number !== created.number),
            created,
          ],
        };
      });
      onVersionChange(created.number);
    },
  });
  const rebuild = useKeyedWrite({
    inline: true,
    label: () => `Rebuild of ${artifact.name}`,
    onSuccess: () => {
      const reread = queryClient.invalidateQueries({ queryKey: ["artifact", artifact.id] });
      // Outside `NoTooltips` the rebuild stops pending as it lands and the document's reads go on
      // after it, as on `main`. Inside, `onSuccess` returns them, which TanStack Query awaits
      // before the rebuild stops pending: Rebuild stays refused, and keeps the focus, until the
      // rebuilt document is read, and a text read that succeeds then takes the offer off the page.
      if (tooltips) return;
      return reread;
    },
    method: "POST",
    write: (_variables, bounds) => api.rebuildArtifact(artifact.id, undefined, bounds),
  });
  const liveMarkdown = liveTextQuery.data?.markdown ?? "";
  const versionMarkdown =
    versionQuery.data !== undefined && "markdown" in versionQuery.data
      ? versionQuery.data.markdown
      : undefined;
  const versions = useMemo(
    () => versionsNewestFirst(artifactQuery.data?.versions ?? artifact.versions),
    [artifactQuery.data?.versions, artifact.versions]
  );
  // An issue's live spec on its own page marks the blocks its decisions and the person's last
  // read call out, and records what it shows as read.
  const specMarks = useSpecMarks({
    artifact,
    enabled: page && version === undefined && artifact.primary && owner.kind === "issue",
    issueKey: owner.kind === "issue" ? owner.key : "",
    shownVersion: versions[0]?.number,
  });
  // The editor takes the marks when it binds, and every set after that, through its handle:
  // a class Dispatch wrote into the editor's DOM would be read back as an edit.
  const blockMarksRef = useRef(specMarks.marks);
  blockMarksRef.current = specMarks.marks;
  useEffect(() => {
    editorRef.current?.setBlockMarks(specMarks.marks);
  }, [specMarks.marks]);
  isClosedRef.current = isClosed;
  userRef.current = user;

  const requestNamedVersion = useCallback(() => {
    setIsNameDialogOpen(true);
  }, []);
  // The answer itself goes through the shared ask card; the document's own reads (text, blocks,
  // versions) refresh once it lands, since the server's ask node now holds the outcome the block
  // shows and the answer writes one version, which changes only the block's server-owned
  // attributes when the answer is that version's whole change (the server's
  // changesAskAttributesAlone: text a person was editing in the browser can settle into the same
  // version), and a host that selected the question hears of its answer too.
  const blockAnswered = useCallback<AskAnswered>(
    (askId) => {
      void queryClient.invalidateQueries({ queryKey: ["artifact", artifact.id] });
      onAskAnswered?.(askId);
    },
    [queryClient, artifact.id, onAskAnswered]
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
  // Whether this browser holds no edit of this document the server has still to take: the margin
  // waits on it after it has marked the words a comment is to anchor to again, so the mark it
  // sends is one the server can already see. That mark is an edit of its own, so the wait is for
  // a report taken after it (`pending-waiter.ts`); the count is every tab's, so a row another
  // tab cannot send keeps it waiting, and the bound is what ends the wait there. The margin
  // retries either way.
  const whenSent = useCallback(
    (timeoutMs: number): Promise<void> => pendingWaiter.whenSent(artifact.id, timeoutMs),
    [artifact.id, pendingWaiter]
  );
  // Every focus in the live editor - a block link, the margin's mark and block focus, a reader's
  // click to a block - runs `focus` now, and again in the frame after each move of the drawing
  // around its target, until the reader moves on or the limit passes (`refocusWhenSettled`): the
  // page's mermaid diagrams, and this editor's own blocks, whose hosted cards and pictures draw
  // after it opened and push a target below them down. The editor's drawn root is what grows, so
  // it is what is watched. One watch runs at a time: a newer focus drops an older one's, and so
  // does the editor unbinding. `focus` answers whether it found its target, and is told whether
  // to open the folds that hide it: every run does until one has found it, since the reader asked
  // to go there and has not seen it yet, and no run after that does, so a fold the reader closes
  // over the target again stays closed, in a document where that click moves neither the focus
  // nor the selection and so ends no watch.
  const focusInEditor = useCallback((focus: (reveal: boolean) => boolean | undefined) => {
    disposeRefocusRef.current?.();
    let found = focus(true) === true;
    disposeRefocusRef.current = refocusWhenSettled(() => {
      if (focus(!found)) found = true;
    }, editorRef.current?.view.dom);
  }, []);
  // The fragment the block focus last followed, which the focus of a short id rewrites to the
  // whole block's: an address this document wrote itself is no change for it to follow again.
  const followedHashRef = useRef<string | undefined>(undefined);
  // The block the address names, focused in `handle`: a `#b-` hash names a block of the
  // document the reader is on, written whole or short, and an id written short names the one
  // block of this document it starts. A hash naming no block of it focuses nothing.
  const followBlockHash = useCallback(
    (handle: EditorHandle) => {
      const blockLink = window.location.hash;
      if (!blockLink.startsWith("#b-") || blockLink === followedHashRef.current) {
        return;
      }
      followedHashRef.current = blockLink;
      const linkedBlockId = decodeBlockId(blockLink.slice(3));
      if (linkedBlockId === undefined) {
        return;
      }
      // The hash the address holds: the one the reader followed until a short id resolves, the
      // whole block's from then on.
      let linkHash = blockLink;
      focusInEditor((reveal) => {
        // The hash names this block at the first run; a re-run lands only while it still does.
        if (window.location.hash !== linkHash) {
          return false;
        }
        // An id written short names the one block of this document it starts; a whole id is
        // the block's own, with nothing to resolve and no read to make.
        const whole = isIdPrefix(linkedBlockId)
          ? wholeBlockId(handle.view.dom, linkedBlockId)
          : linkedBlockId;
        if (whole === undefined) {
          return false;
        }
        if (whole !== linkedBlockId) {
          // The address carries the whole id from here on, so one copied off the page names
          // the block outright; replacing it leaves no history entry behind, as the rewrite
          // of an item address does.
          linkHash = blockFragment(whole);
          followedHashRef.current = linkHash;
          window.history.replaceState(null, "", linkHash);
        }
        return handle.focusBlock(whole, { reveal });
      });
    },
    [focusInEditor]
  );
  // A `#id` names a question of the text's own document, so a reader who follows one from the
  // margin, or any other `#b-` link of the document already open, stays on this page: the
  // editor is bound already and binds no second time. The focus follows the address instead -
  // the dashboard's own navigation, which changes the hash with no event of its own
  // (`routedHash`), and an assignment to `location.hash`, which fires one.
  useEffect(() => {
    if (!page) {
      return;
    }
    const follow = () => {
      const handle = editorRef.current;
      if (handle !== undefined) {
        followBlockHash(handle);
      }
    };
    // A fragment the dashboard navigated to is a change with no event of its own; the address
    // the browser holds is what `follow` then reads.
    if (routedHash !== "") {
      follow();
    }
    window.addEventListener("hashchange", follow);
    return () => window.removeEventListener("hashchange", follow);
  }, [followBlockHash, page, routedHash]);
  // Google Docs' chord for the selection bar's Comment button, on the button's own path. It is
  // offered while this editor has focus, holds a selection and takes edits; anywhere else - a
  // comment composer, an ask card's field, a read-only or historical document, which cannot hold
  // focus - the chord does nothing. `inEditable` because the editor is where it is pressed. A
  // document is its own scope, since the issue page and a project's document page both render
  // one. A pane pushes no scope: the scope stack belongs to the page the reader is on, and a
  // pane's editor takes no edits, so it would never offer Comment. Define's `d` is offered on
  // both, in the page's scope - the document's, or the Inbox's for a pane - while words of this
  // document are selected outside any text field, and its chord while the editor has the focus.
  /** Whether this editor takes edits, has the focus and holds a selection: where its chords act. */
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
  ]);
  useEffect(() => {
    setOpenDecisionIndex((current) => Math.min(current, Math.max(openBlockAsks.length - 1, 0)));
  }, [openBlockAsks.length]);

  const openDecision = openBlockAsks[Math.min(openDecisionIndex, openBlockAsks.length - 1)];

  // The address names this document by owner and slug, which a removal frees: the address's
  // not-found branch finds the edits this browser kept of it through this record
  // (`KeptEditsNotFound`). An issue's address takes the slug or the file name.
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

  // A pane reports no toolbar: the version controls, the connection dot and the block-link copy
  // belong to the page the document is the page of, never to a column beside a list.
  useEffect(() => {
    if (!page) {
      return;
    }
    onToolbarChange?.({
      artifactId: artifact.id,
      connection,
      pending: shownPending,
      copyBlockLink,
      isNamingVersion: nameVersion.isPending,
      requestNamedVersion,
      versions,
    });
  }, [
    artifact.id,
    connection,
    shownPending,
    copyBlockLink,
    nameVersion.isPending,
    onToolbarChange,
    page,
    requestNamedVersion,
    versions,
  ]);

  // Separate from the reporting effect above (whose cleanup would otherwise fire — and
  // transiently clear the parent's toolbar — on every dependency change, not just on unmount).
  // This one's only job is telling the parent there is no longer a toolbar to show once this
  // artifact's instance is gone, so switching documents can't leave the header holding a stale
  // `requestNamedVersion` that would name a version on the artifact the user navigated away from.
  useEffect(() => {
    if (!page) {
      return;
    }
    return () => onToolbarChange?.(undefined);
  }, [onToolbarChange, page]);

  useEffect(() => {
    const parent = root.current;
    if (parent === null) {
      return;
    }

    let mounted = true;
    let document: DocumentConnection | undefined;
    let editor: EditorHandle | undefined;
    // The editor as it is constructed, before its build draws a block, until its teardown: the
    // handle arrives only after the build's last batch, and the editor is on the screen and takes
    // edits from its first, so the teardown and an admission reach the editor being built through
    // this. Its `destroy` and `setAccess` are the bound handle's own.
    let construction: EditorConstruction | undefined;
    // Whether the host has this effect's editor: its view as it was constructed, or its handle.
    let handedOver = false;
    let disposeEditorBindings: (() => void) | undefined;
    // What lets go of the status corner's creation hold line of this effect's editor: its editor
    // closed (`creationHoldLine`).
    let closeCreationLine: (() => void) | undefined;
    // Sockets the server refused in a row, since this editor last synced or a repair re-admitted it.
    let refusals = 0;
    // Refusals of an update that changed nothing in the store, in a row since this effect began: a
    // sync does not end the run, since each admission restores the same rows and is refused again.
    let updateRefusals = 0;
    // Admission reads in a row that found content this build cannot read yet.
    let newerReads = 0;
    // The connection a `DOCUMENT_SCHEMA_CLOSE_CODE` close other than the rebuild stopped, kept with
    // its editor and its pending rows, offline, while the admission reads the document again
    // (`onOutsideSchemaClose`); and how many of those reads have run since that close.
    let keptOffline: DocumentConnection | undefined;
    let offlineReads = 0;
    let refusalTimer: number | undefined;
    setConnection("connecting");
    setPending(undefined);
    setRefusedEdits(undefined);
    setLoadError(undefined);
    setAdmission(undefined);
    setSyncGivenUp(false);
    schemaReadOnlyRef.current = false;
    setSchemaReadOnly(false);
    // A transport or editor chunk that fails while online (after `DeploymentResilience` has
    // spent its reload) would otherwise leave the document "connecting" forever. Once failed,
    // the live provider's later status events must not repaint the dot over the alert.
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
      const tornDown = editor;
      currentSync = undefined;
      if (mounted && syncWaitOver) setSyncGivenUp(true);
      disposeEditorBindings?.();
      closeCreationLine?.();
      closeCreationLine = undefined;
      keptOffline = undefined;
      // The construction is the editor, built or still building: destroying it tears a bound
      // editor down and stops a build still running alike.
      void construction?.destroy();
      document?.destroy();
      if (editorRef.current === tornDown) {
        editorRef.current = undefined;
      }
      if (constructionRef.current === construction) {
        constructionRef.current = undefined;
      }
      if (connectionRef.current === document) {
        connectionRef.current = undefined;
      }
      if (stoppedConnectionRef.current === document) {
        stoppedConnectionRef.current = undefined;
      }
      // Clear the drawn mark alongside destroying the editor so a sibling or parent effect
      // reading the DOM before React commits `setEditorHandle(undefined)` does not read a
      // torn-down document as completely drawn.
      if (tornDown !== undefined) {
        parent.closest(`[${DOCUMENT_DRAWN_ATTRIBUTE}]`)?.removeAttribute(DOCUMENT_DRAWN_ATTRIBUTE);
      }
      // Capture `tornDown` before clearing `editor` below, since React invokes the updater later.
      setEditorHandle((current) => (current === tornDown ? undefined : current));
      if (handedOver) onEditorHandleRef.current?.(undefined);
      handedOver = false;
      disposeEditorBindings = undefined;
      construction = undefined;
      editor = undefined;
      document = undefined;
    };
    // The editor's place in the page - the margin and a block link - for as long
    // as it is this effect's editor. It returns what undoes it. The typed-block node views are
    // installed by `createEditor`, with the editor library they are written against.
    const bindEditor = (handle: EditorHandle, connection: DocumentConnection) => {
      // The quote the host highlights is drawn as soon as the editor is there, whether the host
      // named its mark before this editor or while it was being built.
      handle.setActiveMarks(activeMarkIdRef.current === undefined ? [] : [activeMarkIdRef.current]);
      handle.setBlockMarks(blockMarksRef.current);
      // False once this editor unbinds, so a focus a frame late never reaches a destroyed editor
      // or leaves a re-run behind for it.
      let bound = true;
      // The hash names a block of the page the reader is on, never one of a document beside its
      // list, so a pane never follows it. A newly bound editor follows the address whatever the
      // editor before it followed: its blocks are drawn again, and the reader is at the link.
      if (page) {
        followedHashRef.current = undefined;
        followBlockHash(handle);
      }
      // The margin's open document is one for the whole page; a pane does not register it.
      if (page) {
        marginRef.current.registerDocument({
          artifactId: artifact.id,
          focusBlock: (blockId) => {
            requestAnimationFrame(() => {
              if (bound) focusInEditor((reveal) => handle.focusBlock(blockId, { reveal }));
            });
          },
          focusMark: (markId) => focusInEditor((reveal) => handle.focusMark(markId, { reveal })),
          removeMark: (markId) => handle.removeMark(markId),
          // The composer keeps the placement it was opened over, or nothing where the editor had
          // none to give; the editor reads an absent one as null. This is where the two meet, so
          // no caller of the bridge has to.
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
        // A hidden editor has no layout. Reporting its zero offsets would make the
        // link hold read a press after the panel is shown again as a placed landing.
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
      // The report of a change waits for the frame that draws it to be laid out, when the sizes
      // that frame changed are known, so it reads every block only where one could have moved.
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
        }
      };
    };
    // A refusal the next admission would meet again: the page reads the text again after the
    // refusal schedule's `attempt`th wait, and past the schedule's end stops and says `failure`.
    const backOff = (attempt: number, failure: string) => {
      const delay = SCHEMA_REFUSAL_DELAYS_MS[attempt];
      if (delay === undefined) {
        reportLoadFailure(new Error(failure));
        return;
      }
      setConnection("connecting");
      refusalTimer = window.setTimeout(admit, delay);
    };
    // What a socket the server closed in place of any sync leaves to do: the server closes one
    // whose page sent history a rebuild of the document replaced (`onOutsideSchema`), and one
    // whose page read the document before a delete that has committed since
    // (`onDeletedSinceOpened`). The page must take a fresh copy of the document, so the editor and
    // its connection go, and the admission reads the text again on the refusal schedule. The run
    // of refusals ends when a socket syncs (`onSynced`), so a server that keeps closing the
    // sockets of either kind is given up on after the same five tries.
    const readAfterRefusal = (sync: { synced: boolean }) => {
      if (!mounted || currentSync !== sync) {
        return;
      }
      teardown();
      backOff(refusals, "the server keeps refusing its connection; reload the page to try again");
      refusals += 1;
    };
    // While an outside-schema close keeps the editor offline (`keptOffline`), the admission reads
    // the text again on the refusal schedule, then once a minute, and never gives up.
    const readWhileOffline = () => {
      const delay = SCHEMA_REFUSAL_DELAYS_MS[offlineReads] ?? NEWER_CONTENT_RELOAD_MS;
      offlineReads += 1;
      refusalTimer = window.setTimeout(admit, delay);
    };
    // Each admission - this mount, a socket the server closed as outside the Proof schema, as
    // rebuilt or as opened before a delete, a socket closed for an update the server refused, and
    // a blocked admission's re-admission - opens a connection, or reopens the one an outside-schema
    // close kept, only once its own fresh `/text` read succeeds,
    // and that read alone decides: a browser editor normalizes a tree it cannot represent and
    // writes the result back. A read that fails closes nothing already open, since only an
    // admission opens anything, so a later refetch that fails - an outage during an artifact
    // event's invalidation, say - leaves a connected editor and its unsent edits alone. A blocked
    // admission waits for the next successful read of the text, which a repair upload or a rebuild
    // brings about, and is admitted again (`readmitRef`). An admission that found content this
    // build cannot read yet reads the text again on its own timer instead. The read's answer
    // carries the document's count of deletes, which the connection it opens sends with every
    // socket, so the server closes a socket whose page read the document before a delete
    // (`DOCUMENT_DELETED_CLOSE_CODE`).
    const admit = () => {
      let deleteCount: number | undefined;
      const textRead = queryClient
        .fetchQuery({ ...liveTextQueryOptions(artifact.id), staleTime: 0 })
        .then(
          (text) => {
            // A server of the build before the count answers none, and the socket sends none.
            deleteCount = typeof text.delete_count === "number" ? text.delete_count : undefined;
            return undefined;
          },
          // An answer that the document is gone or deleted blocks the admission like any other
          // failure, and deletes no saved row: the block shows the rows the browser kept of it.
          (error: unknown) => admissionBlock(error)
        );
      void Promise.all([textRead, loadTransport()])
        .then(([block, connect]) => {
          if (!mounted) {
            return;
          }
          const offline = keptOffline;
          if (offline !== undefined) {
            // The read decides for the editor an outside-schema close kept: an admission reopens
            // its socket, which sends what the person typed meanwhile; a read that failed, or an
            // answer of a build that cannot read the document, leaves it offline and reads again.
            // Any other answer is the document's own, and the page acts on it as on a fresh
            // admission's, which the editor would not survive.
            if (block === undefined) {
              keptOffline = undefined;
              offlineReads = 0;
              offline.reconnect();
              return;
            }
            if (block.kind === "failed" || block.kind === "newer") {
              readWhileOffline();
              return;
            }
            teardown();
          }
          if (block?.kind === "newer") {
            // Nothing on this page repairs it, and a replacement would delete the content. A
            // later read can reach a build that reads it, so the admission reads the text again
            // on the refusal schedule, and then once a minute.
            setConnection("connecting");
            // Each read makes a new block; the one before stays while it says the same, so a
            // retry that finds the same content renders nothing again.
            setAdmission((previous) =>
              previous?.kind === block.kind && previous.message === block.message ? previous : block
            );
            const delay = SCHEMA_REFUSAL_DELAYS_MS[newerReads] ?? NEWER_CONTENT_RELOAD_MS;
            newerReads += 1;
            refusalTimer = window.setTimeout(admit, delay);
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
          const sync = { synced: false };
          currentSync = sync;
          if (syncWaitOver) setSyncGivenUp(true);
          // A refused update stops the editor taking edits at once, since each edit typed from now
          // on would follow the refused one, and keeps it read-only through an access refresh
          // while the pending store settles `outcome`. The connection then goes, and `settled`
          // decides what follows.
          const stopUntil = <T,>(outcome: Promise<T>, settled: (value: T) => void): void => {
            if (!mounted || document !== connection) {
              return;
            }
            stoppedConnectionRef.current = connection;
            construction?.setAccess("read");
            void outcome.then((value) => {
              if (!mounted || document !== connection) {
                return;
              }
              teardown();
              settled(value);
            });
          };
          const connection = connect(artifact.id, {
            deleteCount,
            blockSchema: compiledBlockSchema,
            schemaCreatable: presentedSchemaCreatable,
            onAdmission: (readOnly) => {
              schemaReadOnlyRef.current = readOnly;
              setSchemaReadOnly(readOnly);
              construction?.setAccess(liveAccess(connection, isClosedRef.current));
            },
            onOutsideSchema: () => readAfterRefusal(sync),
            // The process that answered reads the stored document as outside its schema, which
            // may be another build's, or a schema switch closed the socket: the page judges the
            // read, not the close. The editor and the pending rows stay, typing is kept as rows
            // as it is offline, and the admission reads the document again at once.
            onOutsideSchemaClose: () => {
              if (!mounted || document !== connection) {
                return;
              }
              keptOffline = connection;
              offlineReads = 0;
              readWhileOffline();
            },
            // The document was deleted after this connection's read of it, or this connection
            // joined a room that did not hold the document the read answered. The editor and its
            // connection go, and the read that follows answers the count the next connection
            // sends; that connection keeps every row this browser kept at a lower count and sends
            // none of them. A read that finds the document deleted or gone shows the rows the
            // browser kept of it (`admit`).
            onDeletedSinceOpened: () => readAfterRefusal(sync),
            onUpdateRefused: (outcome) =>
              stopUntil(outcome, ({ changed, dropped, held, kept, keptInTab }) => {
                if (dropped > 0) {
                  setRefusedEdits({ dropped, held, kept, keptInTab });
                }
                if (changed) {
                  // The refused content is out of what the store sends, so a fresh read and a new
                  // document cannot meet the same refusal: no back-off.
                  setConnection("connecting");
                  admit();
                  return;
                }
                // A refusal that changed nothing - no message named the update, or the store
                // failed - meets the same refusal at the next admission, so it backs off as a
                // refused socket does, and stops. The notice above still names any edits it cost.
                backOff(
                  updateRefusals,
                  "the server keeps refusing this page's edits; reload the page to try again"
                );
                updateRefusals += 1;
              }),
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
            // Each row this page saves names the signed-in login, whose rows alone, with the rows
            // of no login, it restores and counts, and the document, so the row can be named once
            // the document is gone.
            writer: {
              document: {
                issue: owner.kind === "issue" ? owner.key : null,
                name: artifact.name,
                slug: artifact.slug,
              },
              login: userRef.current.login,
            },
            onSynced: () => {
              if (!mounted || currentSync !== sync) return;
              if (stoppedConnectionRef.current === connection) {
                return;
              }
              sync.synced = true;
              refusals = 0;
              // The status corner says what holds creation from the editor's first decline of a
              // document's first list until the connection learns creation is allowed, or the
              // editor closes (`teardown`).
              const line = creationHoldLine(connection.creation);
              closeCreationLine = line.close;
              void createEditor(parent, {
                // Cursor labels are outside the compact acceptance bar. Even with inline labels,
                // yCursor's edge widget disrupts the mobile browser's post-update text selection.
                // The rule follows the compact layout's own query, COMPACT_VIEWPORT_QUERY, not the
                // window's pixels: that query is in rem, so the layout and the rule switch at one
                // width at any default font size. A pane publishes no presence at all: the reader
                // is skimming a document from a list, not working in it, and the width rule would
                // read the window rather than the column and send it.
                awareness:
                  !page ||
                  (globalThis.document.documentElement.clientWidth > 0 &&
                    window.matchMedia(COMPACT_VIEWPORT_QUERY).matches)
                    ? null
                    : connection.awareness,
                askStateOf: (blockId) => askStates.current.get(blockId),
                firstTextTiming,
                creationHold: line.editor,
                onFirstText: (hasWords: boolean) => onFirstTextRef.current?.(hasWords),
                heatMapMode: "hidden",
                onAskBlockHosts: setAskBlockHosts,
                onDefine: definable ? define : undefined,
                onMarkAction: (action) => {
                  switch (action.kind) {
                    case "comment":
                    case "suggest":
                    case "ask":
                      // The margin owns the mark from here: it removes it when the composer ends
                      // unsaved and retypes it when the composer's kind changes.
                      return marginRef.current.composeForMark({
                        anchor: {
                          artifact: artifact.id,
                          mark_id: action.markId,
                          placement: action.placement ?? undefined,
                          quote: action.quote,
                        },
                        kind: composerKindFor(action.kind),
                      });
                    case "quote-comment": {
                      // A closed issue's document takes no mark: the comment names its text by
                      // quote, and the server writes its mark where the reader selected. The bar
                      // offers Comment only for a selection that holds text; should this reading
                      // of it still find none, the reader is told why no composer opened.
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
                    default:
                      throw new Error(
                        `Dispatch renders mark threads in the margin; popover action ${action.kind} cannot fire`
                      );
                  }
                },
                onMarkClick: (markId) => marginRef.current.focusItemForMark(markId),
                onMarkHover: (markId) => marginRef.current.hoverItemForMark(markId),
                // A pane takes no edits and no comments: a reader who clicks into the text from a
                // list never changes the document they are reading.
                access: editorAccess(page, isClosedRef.current, schemaReadOnlyRef.current),
                user: {
                  color: colorForLogin(userRef.current.login),
                  name: userRef.current.login,
                },
                blockSchema: compiledBlockSchema,
                watchPicture: (route, onPicture) => watchPicturePath(queryClient, route, onPicture),
                // The block the pane's thread hangs under: the node view it names publishes the
                // host slot this page portals the thread into. A document's own page anchors no
                // thread and passes none.
                anchoredBlock:
                  anchoredBlockId === undefined
                    ? undefined
                    : { blockId: anchoredBlockId, onHostChange: setAnchoredHost },
                // The requirement blocks' slots, which the Spec panel's live spec draws the
                // coverage marks in. Every other document passes none.
                requirementSlots: hasRequirementSlots
                  ? { onHostsChange: setRequirementHosts }
                  : undefined,
                // The open document's own reference, never a version's: a pointer names a block
                // of the document by it, so the editor refuses one to a block of a type the
                // pointer's attribute does not allow.
                documentRef,
                // The host takes the editor as it is constructed, for this connection alone
                // while mounted, as the construction and the handle below are.
                beforeBuild: (view) => {
                  if (mounted && document === connection) {
                    handedOver = true;
                    onEditorConstructedRef.current?.({ view });
                  }
                },
                // A construction handed over for a connection a refusal has since torn down, or
                // for an unmounted page, belongs to nothing, and its build stops here.
                onConstructed: (built) => {
                  if (!mounted || document !== connection) {
                    void built.destroy();
                    return;
                  }
                  construction = built;
                  constructionRef.current = built;
                  // An admission or a close that landed since `createEditor` was called, so the
                  // editor has the access from its first batch.
                  built.setAccess(liveAccess(connection, isClosedRef.current));
                },
                undo,
                ydoc: connection.doc,
              })
                .then((handle) => {
                  // An editor created for a connection a refusal has since torn down, or for an
                  // unmounted page, belongs to nothing.
                  if (!mounted || document !== connection) {
                    handle.destroy();
                    return;
                  }
                  editor = handle;
                  editorRef.current = handle;
                  // `@legion/proof-editor` keeps the root hidden until a batch draws a block, so
                  // an empty document stays hidden until the host reveals it.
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
        })
        .catch(reportLoadFailure);
    };
    admit();

    return () => {
      mounted = false;
      window.clearTimeout(refusalTimer);
      window.clearTimeout(syncWait);
      readmitRef.current = undefined;
      teardown();
    };
  }, [
    anchoredBlockId,
    artifact.id,
    createEditor,
    define,
    definable,
    firstTextTiming,
    documentRef,
    focusInEditor,
    followBlockHash,
    hasRequirementSlots,
    liveAccess,
    loadTransport,
    page,
    pendingWaiter,
    queryClient,
    undo,
    whenSent,
  ]);

  // A blocked admission is admitted again by the next successful read of the document's text: the
  // refetch a repair upload's or a rebuild's invalidation makes, or any other. Each successful read
  // moves `dataUpdatedAt`, which is what reruns this.
  const textReadAt = liveTextQuery.isSuccess ? liveTextQuery.dataUpdatedAt : undefined;
  useEffect(() => {
    if (textReadAt !== undefined) {
      readmitRef.current?.();
    }
  }, [textReadAt]);

  // The server admits every socket on a closed issue's document read-only, and decides a socket's
  // admission once, as it connects. A reopened issue's document takes edits again, so the page has
  // its connection admitted again: until the new admission (`onAdmission`) replaces the closed
  // one's, the socket is still read-only, and so is the editor. The reopen's commit closes the
  // issue's rooms on every process that hears it (`issueOpenChanged`), which readmits every
  // browser on them; this covers the sockets that close never reaches, each of which keeps the
  // read-only admission it was given.
  useEffect(() => {
    setQuoteRefusal(undefined);
    constructionRef.current?.setAccess(liveAccess(connectionRef.current, isClosed));
    if (wasClosedRef.current && !isClosed) {
      readmit();
    }
    wasClosedRef.current = isClosed;
  }, [isClosed, liveAccess, readmit]);

  // The quote the host asked for, highlighted without changing the document; naming no mark
  // clears whatever the last one highlighted.
  useEffect(() => {
    editorRef.current?.setActiveMarks(activeMarkId === undefined ? [] : [activeMarkId]);
  }, [activeMarkId]);

  useEffect(() => {
    if (editorHandle === undefined || !page) return;
    const root = editorHandle.view.dom;
    const refresh = () => setSearchHighlights(root, highlightTerm);
    if (!refresh() || highlightTerm === "") return;
    let frame = 0;
    // Decorations can replace text nodes without changing the shared document.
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

  return (
    <section aria-label="Document editor" className="space-y-4">
      <NameVersionDialog
        error={nameVersion.error}
        onClose={() => {
          nameVersion.reset();
          setIsNameDialogOpen(false);
        }}
        onSave={(summary) => nameVersion.mutate(summary)}
        open={isNameDialogOpen}
        saving={nameVersion.isPending}
      />
      {definition}
      {nameVersion.unanswered === undefined ? null : (
        <LandedWithoutAnswer what={`The version “${nameVersion.unanswered.variables}”`} />
      )}
      {isClosed ? <p>This issue is closed. Its document is read-only.</p> : null}
      {newerContent ? (
        <p role="status">
          This document holds content this version of Dispatch cannot show yet. It reloads in a
          minute.
        </p>
      ) : null}
      {quoteRefusal === undefined ? null : <p role="status">{quoteRefusal}</p>}
      {removedAdmission === undefined ? null : (
        // The document is gone or deleted: no room takes what this browser kept of it, and the
        // page keeps every such row and shows it here, where the editor was.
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
            Rebuilding discards the unreadable document history and restores its latest saved
            version.
          </p>
          <button
            // Inside `NoTooltips` the button keeps its focus while it rebuilds: it is
            // `aria-disabled` then, in place of `disabled`, and a press does nothing. Outside it
            // is `disabled` while it rebuilds, as on `main`.
            aria-disabled={(!tooltips && rebuild.isPending) || undefined}
            className={`min-h-11 rounded-lg border px-3 py-2 text-sm font-medium ${tooltips ? `${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}` : controlOnPage}`}
            disabled={tooltips && rebuild.isPending}
            onClick={() => {
              if (rebuild.isPending) return;
              if (
                window.confirm(
                  "Rebuild this document from its latest version? This discards its unreadable history."
                )
              ) {
                rebuild.mutate();
              }
            }}
            type="button"
          >
            {rebuild.isPending ? "Rebuilding…" : "Rebuild from the latest version"}
          </button>
          {rebuild.isError ? (
            <p className={failedText}>
              {/* A rebuild the reader stopped may have been made, and the button above is a
                  press of its own, under a key of its own. */}
              {rebuild.error instanceof SendStoppedError
                ? stoppedWriteNote(`the rebuild of ${artifact.name}`, "made", {
                    anew: "Rebuilding again sends a new rebuild.",
                  })
                : rebuild.error instanceof Error
                  ? rebuild.error.message
                  : "Could not rebuild this document."}
            </p>
          ) : null}
        </div>
      )}
      {/* The server admits a socket read-only for a closed issue as it does for a page the
          fleet's schema numbers do not admit, so the admission alone cannot say whether a reload
          would help. The close state the page holds now decides: while the issue is open, a
          reload opens a new socket the server admits on the issue as it stands, so a reload makes
          the document editable again. A closed issue shows its own line above instead, and a
          socket that is not connected shows nothing: its reconnect's admission decides. */}
      {schemaReadOnly && !isClosed && connection === "connected" ? <p>Reload to edit.</p> : null}
      {/* The Open-decisions navigator walks the page's own document; a pane leaves it to the
          list beside it. Inside `NoTooltips` no title gives back what an ellipsis cut, and the
          question is a value, so it breaks anywhere and the row grows to hold it. */}
      {page && version === undefined && openDecision !== undefined ? (
        <nav
          aria-label="Open decisions"
          className={`flex min-h-11 items-center gap-2 ${tooltips ? "md:h-7 md:min-h-0" : "md:min-h-7"}`}
        >
          <span
            className={`inline-flex h-6 shrink-0 items-center rounded-full px-2 text-xs font-semibold ${countChip}`}
          >
            {openBlockAsks.length === 1
              ? "1 open decision"
              : `${openBlockAsks.length} open decisions`}
          </span>
          {/* A link's words and its `title` hold no markup, so the question is read as its plain
              words: the reading list's `document-open-decision` (`DISPATCH_READING_SURFACES`).
              The question is an ask block of this document, so a `#id` in it names a question
              of this document. */}
          <PlainText
            taskComments={WHOLE_TEXT}
            markdown={openDecision.question}
            source={textSource}
            surface="document-open-decision"
            tree={openDecision.question_tree}
          >
            {(question) => (
              <a
                className={`block min-w-0 max-w-[90ch] ${tooltips ? "truncate" : "[overflow-wrap:anywhere]"} text-sm font-medium underline ${tooltips ? `${linkText} ${linkHoverText}` : pageInkText}`}
                href={blockFragment(openDecision.block_id ?? "")}
                onClick={(event) => {
                  event.preventDefault();
                  const blockID = openDecision.block_id;
                  if (blockID === undefined || blockID === null) {
                    return;
                  }
                  window.location.hash = blockFragment(blockID);
                  focusInEditor((reveal) => editorRef.current?.focusBlock(blockID, { reveal }));
                }}
                // Until the engine has answered, the question as written, so the link is never
                // left with no words: the reading list's `document-open-decision`.
                title={tooltips ? (question ?? openDecision.question) : undefined}
              >
                {tooltips ? (
                  // The same load state: the reading list's `document-open-decision`.
                  <TruncatedText>{question ?? openDecision.question}</TruncatedText>
                ) : (
                  // The same, uncut: the reading list's `document-open-decision`.
                  (question ?? openDecision.question)
                )}
              </a>
            )}
          </PlainText>
          {openBlockAsks.length > 1 ? (
            <button
              aria-label="Next open decision"
              className={`ml-auto flex min-h-11 min-w-11 items-center justify-center rounded-full md:min-h-7 md:min-w-7 ${tooltips ? `${secondaryButtonBorder} ${secondaryButtonHoverBorder} ${secondaryButtonText}` : controlOnPage}`}
              onClick={() =>
                setOpenDecisionIndex((current) => (current + 1) % openBlockAsks.length)
              }
              type="button"
            >
              <svg aria-hidden="true" className="h-3 w-3" fill="none" viewBox="0 0 16 16">
                <path d="m6 3 5 5-5 5" stroke="currentColor" strokeWidth="1.5" />
              </svg>
            </button>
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
      {insertMenus && page ? (
        <DocumentInsertions
          editor={editorHandle}
          enabled={editorAccess(page, isClosed, schemaReadOnly) === "edit" && version === undefined}
          owner={uploadOwner}
        />
      ) : null}
      {/* biome-ignore lint/a11y/useKeyWithClickEvents: dispatch:// link clicks bubble here; the
      editor already handles keyboard activation of its own links. */}
      <article
        aria-label="Document"
        className={`dispatch-doc relative${hasBlockReferences ? " pr-12" : ""}`}
        {...{ [DOCUMENT_DRAWN_ATTRIBUTE]: editorHandle !== undefined || undefined }}
        data-read-only={isClosed || schemaReadOnly}
        hidden={version !== undefined || admissionHidesEditor}
        onClick={followReference}
      >
        <div ref={root} />
        {anchoredThread === undefined || anchoredHost === undefined
          ? null
          : createPortal(anchoredThread.children, anchoredHost.slot, String(anchoredHost.key))}
        {version === undefined && requirementCoverage !== undefined ? (
          <RequirementMarks
            hosts={requirementHosts}
            requirements={requirementCoverage.requirements}
          />
        ) : null}
        {/* The editor paints the body itself and draws its references as decorations: why the
            renderer has no mount here is the reading list's `document-body`
            (`DISPATCH_READING_SURFACES`). The link titles and the ask blocks read their records
            together, in reads of several records (`ReadTogether`), let go once every link title
            has mounted (`DocumentReferences`), unless the page stops waiting for the first sync
            that builds the editor they mount in (`FIRST_SYNC_WAIT_MS`). */}
        <ReadTogether
          waiting={
            version === undefined &&
            shownLoadError === undefined &&
            !admissionHidesEditor &&
            !syncGivenUp
          }
        >
          <DocumentReferences editor={editorHandle} source={textSource} />
          <DocumentRefPicker
            editor={editorHandle}
            enabled={editorAccess(page, isClosed, schemaReadOnly) === "edit"}
            issueKey={owner.kind === "issue" ? owner.key : undefined}
            project={owner.kind === "document" ? owner.project : undefined}
          />
          {askBlockHosts.map((host) => {
            const blockId = String(host.node.attrs.blockId);
            return (
              <AskBlockCard
                ask={blockAsks.find((candidate) => candidate.block_id === blockId)}
                host={host}
                inBody={false}
                key={host.key}
                onAnswered={blockAnswered}
                owner={owner.kind === "document" ? owner : undefined}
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
            className="pointer-events-none absolute top-0 right-0 z-10 w-8"
          >
            {/* One item per block, each button placed against the aside at its block's height:
                the items are static, so the aside stays the box each button is placed in. */}
            <ul>
              {blockReferencesQuery.data
                .filter((block) => block.references.comments + block.references.asks > 0)
                .map((block) => {
                  const count = block.references.comments + block.references.asks;
                  return (
                    <li key={block.id}>
                      <button
                        aria-label={`${count} references on block`}
                        className={`pointer-events-auto absolute right-0 flex min-h-11 min-w-11 items-center justify-center rounded-full text-xs font-semibold ${countChip}${tooltips ? "" : " border"}`}
                        data-block-references={block.id}
                        onClick={() => {
                          marginRef.current.filterToBlock(block.id);
                          focusInEditor((reveal) =>
                            editorRef.current?.focusBlock(block.id, { reveal })
                          );
                        }}
                        style={{ top: `${blockPlacements.get(block.id)?.top ?? 0}px` }}
                        type="button"
                      >
                        {count}
                      </button>
                    </li>
                  );
                })}
            </ul>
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
        // The exact characters a change swaps: the reading list's `change-view-diff`.
        <ChangeView after={liveMarkdown} before={versionMarkdown} />
      ) : (
        // A version answered with no text, a stored file's bytes that a document keeps from the
        // file it was before a Markdown upload made it one, has finished loading: `VersionView`
        // reads the same answer and says it is no document version, where waiting on its
        // markdown would say "Loading" for good.
        <div data-testid="version-view">
          <VersionView
            artifactId={artifact.id}
            asks={blockAsks}
            createdAt={versions.find((item) => item.number === version)?.created_at}
            definePlace={definePlace}
            highlight={highlight}
            issueKey={artifact.issue_key}
            keyScope={page ? "document" : "inbox"}
            owner={owner.kind === "document" ? owner : undefined}
            servedAsk={servedAsk}
            version={version}
          />
        </div>
      )}
    </section>
  );
}
