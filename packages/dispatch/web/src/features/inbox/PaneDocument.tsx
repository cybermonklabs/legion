import { foldAnchor } from "@legion/proof-editor/fold-anchor";
import { queryOptions, useQuery } from "@tanstack/react-query";
import {
  createContext,
  memo,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";

import { api } from "../../api/client";
import { issueQuery, whoAmIQuery } from "../../api/queries";
import type { Artifact, Ask, AuthenticatedUser, MyReplyThreadRow } from "../../api/types";
import { ARM_ON_PRESS } from "../../components/focus-place";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import { compareTimestamps } from "../../lib/timestamps";
import { INBOX_OPEN_BODY_ATTRIBUTE } from "../../lib/timing-contract";
import { quoteAccentBorder } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  focusVisibleRing,
  surfaceBg,
  textMutedOnSurfaceMuted,
} from "../../theme/shell-classes";
import { markdownText } from "../ask-body/ask-text";
import type { AskAnswered } from "../ask-body/ask-writes";
import { AskBlockFooter, AskBlockHeaderContent } from "../doc/AskBlockFooter";
import { askBlockFooterChoice, askBlockHeaderChoice } from "../doc/ask-block-footer";
import type { EditorHandle } from "../doc/editor";
import {
  DOCUMENT_DRAWN_ATTRIBUTE,
  liveTextQueryOptions,
  ProofDocument,
  type ProofDocumentProps,
  useDecisionAnswered,
} from "../doc/ProofDocument";
import { moveTheBox, placeInView, putTheBoxAt } from "../doc/readers-place";
import { cancelBlockScroll, scrollBlockToTop, scrollElementToTop } from "../doc/scroll-block";
import { askTextSource } from "../refs/text-references";
import { AskFactsUnknown } from "./AskCard";
import { DOCUMENT_SETTLE_MS } from "./column-limit";
import { readinessNode } from "./decision-readiness";
import {
  type DocumentThreadPlacement,
  DocumentThreadPlacementContext,
} from "./document-thread-placement";
import {
  BlockContent,
  DecisionFooterPortal,
  type PaneDecision,
  RetiredContext,
  useDecisionFooters,
  useEarlyDecisionReads,
  useEarlyForm,
  useFooterOnPlaced,
} from "./early-decision";
import {
  type EarlyThread,
  keepTheirTurn,
  moveThreadHost,
  outsideAt,
  questionTurn,
  type TheirTurn,
  ThreadHost,
  turnAt,
  turnInView,
} from "./early-thread";
import { InboxOpenContext, useInboxOpenResult } from "./inbox-open-timing";
import {
  blockElement,
  boxOf,
  sectionHeadingId,
  type VisibleBox,
  visibleBox,
} from "./pane-geometry";
import { holdSection, type SectionHold } from "./pane-placement";
import { ThreadAlone } from "./ThreadAlone";
import { ThreadBody, type TurnActions } from "./ThreadBody";

export const EARLY_READ_GRACE_MS = 200;

export const FIRST_DRAW_WAIT_MS = 15_000;

export const PANE_DOCUMENT_LOADING_SELECTOR = "[data-inbox-document-loading]";

export const artifactQueryOptions = (artifactId: string) =>
  queryOptions({
    queryFn: () => api.getArtifact(artifactId),
    queryKey: ["artifact", artifactId],
  });

interface SectionBar {
  height: number;
  top: number;
}

function sectionBarOf(
  content: HTMLElement,
  heading: HTMLElement | null,
  block: HTMLElement
): SectionBar | undefined {
  if (heading === null) {
    return undefined;
  }
  const contentTop = content.getBoundingClientRect().top;
  const top = foldAnchor(heading).getBoundingClientRect().top - contentTop;
  const blockRect = foldAnchor(block).getBoundingClientRect();
  return { height: blockRect.top - contentTop - top + blockRect.height, top };
}

function sameBar(left: SectionBar | undefined, right: SectionBar | undefined): boolean {
  return left?.height === right?.height && left?.top === right?.top;
}

function leastMove(top: number, bottom: number, box: VisibleBox): number {
  if (top < box.top) return -Math.ceil(box.top - top);
  if (bottom > box.bottom) {
    return Math.min(Math.ceil(bottom - box.bottom), Math.floor(top - box.top));
  }
  return 0;
}

function decisionQuestion(item: string): string {
  const block = `[data-inbox-decision="${CSS.escape(item)}"]`;
  return (
    `${block}:not([data-ask-original]) > [data-proof-block-content]:not([hidden]) > :first-child, ` +
    `${block} > [data-dispatch-ask-header] [data-ask-question]`
  );
}

function bringIntoView(
  content: HTMLElement,
  selector: string,
  column: HTMLElement,
  hiddenOnly: boolean,
  question: string | null
): void {
  const at = boxOf(content, selector);
  if (at === undefined) {
    return;
  }
  const box = visibleBox(column);
  if (hiddenOnly && at.top < box.bottom && at.bottom > box.top) return;
  const asked =
    question === null || at.bottom - at.top <= box.height ? undefined : boxOf(content, question);
  const aim = asked !== undefined && at.top - asked.top < box.height ? asked.top : undefined;
  moveTheBox(
    column,
    aim === undefined ? leastMove(at.top, at.bottom, box) : Math.floor(aim - box.top)
  );
}

export function useSettledOnDocument(artifactId: string): boolean {
  const [settled, setSettled] = useState<string | undefined>(undefined);
  useEffect(() => {
    if (settled === artifactId) {
      return;
    }
    const timer = window.setTimeout(() => setSettled(artifactId), DOCUMENT_SETTLE_MS);
    return () => window.clearTimeout(timer);
  }, [artifactId, settled]);
  return settled === artifactId;
}

export function PaneFrame({
  children,
  content,
  head,
  label = "Selected question",
  scroller,
  sectionBar,
}: {
  children: ReactNode;
  content?: RefObject<HTMLDivElement | null>;
  // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
  head: ReactNode;
  label?: string;
  scroller?: RefObject<HTMLElement | null>;
  sectionBar?: SectionBar;
}): ReactNode {
  return (
    <section
      aria-label={label}
      className="flex h-full min-h-0 flex-col gap-3"
      data-testid="inbox-pane"
      id="inbox-pane"
      {...ARM_ON_PRESS}
    >
      {head}
      {}
      <section
        aria-label="Question body"
        className={`min-h-0 flex-1 overflow-y-auto outline-none focus-visible:ring-2 ${focusVisibleRing}`}
        data-inbox-pane-scroller=""
        data-testid="inbox-pane-scroller"
        ref={scroller}
        // biome-ignore lint/a11y/noNoninteractiveTabindex: A region is not interactive, and this one is deliberately in the tab order: it is the column's one focus stop, and the keyboard reaches the document through it.
        tabIndex={0}
      >
        {}
        <div className="relative">
          {sectionBar === undefined ? null : (
            <div
              className={`pointer-events-none absolute left-0 border-l-2 ${quoteAccentBorder}`}
              data-testid="pane-section-bar"
              style={{ height: `${sectionBar.height}px`, top: `${sectionBar.top}px` }}
            />
          )}
          {}
          <div className={sectionBar === undefined ? "xl:pl-3" : "pl-3"} data-inbox-pane-content="" ref={content}>
            {children}
          </div>
        </div>
      </section>
    </section>
  );
}

interface DocumentAtBlock {
  readonly artifact: Artifact | undefined;
  readonly blockFound: boolean | undefined;
  readonly content: RefObject<HTMLDivElement | null>;
  readonly documentRoot: RefObject<HTMLDivElement | null>;
  readonly editorDrawn: boolean;
  readonly failed: boolean;
  readonly fellBack: (item: string) => void;
  readonly holdTheirTurn: (turn: TheirTurn) => void;
  readonly isClosed: boolean;
  readonly onEditorHandle: (handle: EditorHandle | undefined) => void;
  readonly onUnavailable: () => void;
  readonly ownerRead: boolean;
  readonly ready: boolean;
  readonly scroller: RefObject<HTMLDivElement | null>;
  readonly sectionBar: SectionBar | undefined;
  readonly sectionBlockId: string | undefined;
  readonly showsDocument: boolean;
  readonly skipToBlock: () => void;
  readonly user: AuthenticatedUser | undefined;
  readonly writes: () => boolean;
}

function useDocumentAtBlock({
  artifactId,
  blockId,
  early,
  inView,
  inViewHiddenOnly,
  inViewQuestion,
  roomFree,
  issueKey,
  item,
}: {
  artifactId: string;
  blockId: string;
  early: EarlyThread | undefined;
  inView: string | null;
  inViewHiddenOnly: boolean;
  inViewQuestion: string | null;
  roomFree: boolean;
  issueKey: string | null;
  item: string;
}): DocumentAtBlock {
  const scroller = useRef<HTMLDivElement>(null);
  const content = useRef<HTMLDivElement>(null);
  const documentRoot = useRef<HTMLDivElement>(null);
  const [sectionBar, setSectionBar] = useState<SectionBar | undefined>(undefined);
  const [sectionBlockId, setSectionBlockId] = useState<string | undefined>(undefined);
  const [found, setFound] = useState<{ readonly item: string; readonly found: boolean }>();
  const blockFound = found?.item === item ? found.found : undefined;
  const [drawnEditor, setDrawnEditor] = useState<string | undefined>(undefined);
  const placement = useRef<{ hold: SectionHold; item: string } | undefined>(undefined);
  const settled = useSettledOnDocument(artifactId);
  const earlyRef = useRef(early);
  earlyRef.current = early;
  const mark = inViewHiddenOnly ? null : inView;
  const hasEarly = early !== undefined;
  useLayoutEffect(() => {
    const column = scroller.current;
    if (hasEarly && column !== null) {
      placement.current = {
        hold: holdSection(column, { opening: () => earlyRef.current?.opening() === true }),
        item,
      };
    }
    return () => {
      placement.current?.hold.release();
      placement.current = undefined;
      cancelBlockScroll();
    };
  }, [hasEarly, item]);

  const user = useQuery(whoAmIQuery()).data;
  const issue = useQuery({
    ...issueQuery(issueKey ?? undefined),
    enabled: issueKey !== null,
  });
  const artifactQuery = useQuery({ ...artifactQueryOptions(artifactId), enabled: settled });
  const textQuery = useQuery({
    ...liveTextQueryOptions(artifactId),
    enabled: settled && !roomFree,
  });

  const artifact = artifactQuery.data;
  const [unavailable, setUnavailable] = useState<string | undefined>(undefined);
  const failed =
    !roomFree && (artifactQuery.isError || textQuery.isError || unavailable === artifactId);
  const showsDocument = roomFree || (!failed && artifact !== undefined);

  useLayoutEffect(() => {
    setSectionBar(undefined);
    setSectionBlockId(undefined);
    setFound(undefined);
    setDrawnEditor(undefined);
    const column = scroller.current;
    const drawn = content.current;
    const root = documentRoot.current;
    if (column === null || drawn === null || root === null || !showsDocument) {
      return;
    }
    if (placement.current?.item !== item) {
      placement.current?.hold.release();
      placement.current = {
        hold: holdSection(column, { opening: () => earlyRef.current?.opening() === true }),
        item,
      };
    }
    const place = () => {
      const hold = placement.current?.hold;
      const documentDrawn = root.querySelector(`[${DOCUMENT_DRAWN_ATTRIBUTE}]`) !== null;
      setDrawnEditor(documentDrawn ? artifactId : undefined);
      const block = blockElement(root, blockId);
      if (block === null) {
        if (!documentDrawn) {
          return;
        }
        hold?.drawing();
        setFound((current) =>
          current?.item === item && !current.found ? current : { found: false, item }
        );
        return;
      }
      const early = earlyRef.current?.holds() === true;
      if (!early || documentDrawn) hold?.drawing();
      setFound((current) =>
        current?.item === item && current.found ? current : { found: true, item }
      );
      const headingId = sectionHeadingId(root, blockId);
      const heading = headingId === undefined ? null : blockElement(root, headingId);
      setSectionBlockId(headingId);
      if (hold?.writes() === true && !early) {
        const turn = earlyRef.current?.theirTurn.current;
        if (turn !== undefined) {
          keepTheirTurn(
            turn,
            column,
            mark === null ? undefined : { content: drawn, selector: mark }
          );
        } else if (headingId === undefined || heading !== null) {
          if (heading === null) {
            putTheBoxAt(column, 0);
          } else {
            scrollElementToTop(heading, column);
          }
          if (inView !== null) {
            bringIntoView(drawn, inView, column, inViewHiddenOnly, inViewQuestion);
          }
        }
      }
      const bar = sectionBarOf(drawn, heading, block);
      setSectionBar((current) => (sameBar(current, bar) ? current : bar));
    };
    let frame: number | undefined;
    const nextFrame = () => {
      frame ??= requestAnimationFrame(() => {
        frame = undefined;
        place();
      });
    };
    place();
    const drawing = new MutationObserver(nextFrame);
    drawing.observe(drawn, {
      attributes: true,
      characterData: true,
      childList: true,
      subtree: true,
    });
    const resizing = new ResizeObserver(place);
    resizing.observe(drawn);
    return () => {
      drawing.disconnect();
      resizing.disconnect();
      if (frame !== undefined) cancelAnimationFrame(frame);
    };
  }, [artifactId, blockId, inView, inViewHiddenOnly, inViewQuestion, item, mark, showsDocument]);

  const onEditorHandle = useCallback(
    (handle: EditorHandle | undefined) => {
      const root = documentRoot.current;
      if (handle === undefined || root === null) return;
      setDrawnEditor(artifactId);
      const at = blockElement(root, blockId) !== null;
      setFound((current) =>
        current?.item === item && current.found === at ? current : { found: at, item }
      );
    },
    [artifactId, blockId, item]
  );

  const skipToBlock = useCallback(() => {
    const column = scroller.current;
    if (column !== null) {
      placement.current?.hold.release();
      scrollBlockToTop(blockId, column, content.current ?? undefined);
    }
  }, [blockId]);

  const writes = useCallback(() => placement.current?.hold.writes() === true, []);

  useEffect(() => {
    const column = scroller.current;
    const drawn = content.current;
    if (!hasEarly || column === null || drawn === null) {
      return;
    }
    const keep = () => {
      const turn = earlyRef.current?.theirTurn.current;
      if (turn !== undefined && earlyRef.current?.holds() === true && writes()) {
        keepTheirTurn(turn, column);
      }
    };
    let frame: number | undefined;
    const nextFrame = () => {
      frame ??= requestAnimationFrame(() => {
        frame = undefined;
        keep();
      });
    };
    const changes = new MutationObserver(nextFrame);
    changes.observe(drawn, {
      attributes: true,
      characterData: true,
      childList: true,
      subtree: true,
    });
    const sizes = new ResizeObserver(keep);
    sizes.observe(drawn);
    return () => {
      changes.disconnect();
      sizes.disconnect();
      if (frame !== undefined) cancelAnimationFrame(frame);
    };
  }, [hasEarly, writes]);

  const fellBack = useCallback(
    (fallen: string) => {
      const column = scroller.current;
      const turn = earlyRef.current?.theirTurn.current;
      if (placement.current?.item !== fallen) return;
      if (column !== null && turn !== undefined && writes()) keepTheirTurn(turn, column);
      placement.current.hold.release();
    },
    [writes]
  );

  const holdTheirTurn = useCallback(
    (turn: TheirTurn) => {
      const column = scroller.current;
      const drawn = content.current;
      if (column === null) return;
      keepTheirTurn(
        turn,
        column,
        mark !== null && drawn !== null && writes() ? { content: drawn, selector: mark } : undefined
      );
    },
    [mark, writes]
  );

  return {
    artifact,
    blockFound,
    content,
    documentRoot,
    editorDrawn: drawnEditor === artifactId,
    failed,
    fellBack,
    holdTheirTurn,
    isClosed: issue.data !== undefined && issue.data.closed_at !== null,
    onEditorHandle,
    onUnavailable: () => setUnavailable(artifactId),
    ownerRead: issueKey === null || issue.isSuccess || issue.isError,
    ready: settled && artifact !== undefined && user !== undefined && textQuery.data !== undefined,
    scroller,
    sectionBar,
    sectionBlockId,
    showsDocument,
    skipToBlock,
    user,
    writes,
  };
}

function PaneDocument({
  anchoredThread,
  artifact,
  document,
  keptDecisionFooters,
  onAskAnswered,
  selectedDecision,
  user,
}: {
  anchoredThread: ProofDocumentProps["anchoredThread"];
  artifact: Artifact;
  document: DocumentAtBlock;
  keptDecisionFooters: ProofDocumentProps["keptDecisionFooters"];
  onAskAnswered?: AskAnswered;
  selectedDecision: ProofDocumentProps["selectedDecision"];
  user: AuthenticatedUser;
}): ReactNode {
  return (
    <ProofDocument
      anchoredThread={anchoredThread}
      artifact={artifact}
      highlight={undefined}
      isClosed={document.isClosed}
      keptDecisionFooters={keptDecisionFooters}
      key={artifact.id}
      onAskAnswered={onAskAnswered}
      onEditorHandle={document.onEditorHandle}
      onUnavailable={document.onUnavailable}
      onVersionChange={noVersionChange}
      owner={
        artifact.issue_key === null
          ? {
              artifactId: artifact.id,
              kind: "document",
              project: artifact.project,
              slug: artifact.slug,
            }
          : { kind: "issue", key: artifact.issue_key }
      }
      selectedDecision={selectedDecision}
      showDiff={false}
      surface="pane"
      user={user}
    />
  );
}

function noVersionChange(): void {}

export interface PaneThread {
  readonly blockId: string;
  readonly body: "ask" | "document";
  readonly markId: string | null;
  readonly row: MyReplyThreadRow;
  readonly turnActions?: TurnActions;
}

export interface DocumentPaneProps {
  // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
  after?: ReactNode;
  artifactId: string;
  blockId: string;
  decision?: PaneDecision;
  // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
  fallback: ReactNode;
  // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
  head: (document: DocumentAtBlock) => ReactNode;
  issueKey: string | null;
  item: string;
  label?: string;
  loadingName: string;
  onAskAnswered?: AskAnswered;
  paneBody?: "ask" | "document";
  thread?: PaneThread;
}

const DocumentOwnerContext = createContext<((pane: DocumentPaneProps) => () => void) | undefined>(
  undefined
);

export function DocumentOwner({ children }: { children: ReactNode }): ReactNode {
  const [pane, setPane] = useState<DocumentPaneProps | undefined>(undefined);
  const hand = useCallback((next: DocumentPaneProps) => {
    setPane(next);
    return () => setPane((current) => (current === next ? undefined : current));
  }, []);
  return (
    <DocumentOwnerContext value={hand}>
      {children}
      {pane === undefined ? null : <DocumentPaneBody {...pane} />}
    </DocumentOwnerContext>
  );
}

function sameFields(left: object, right: object): boolean {
  const ours: readonly (readonly [string, unknown])[] = Object.entries(left);
  const theirs = new Map<string, unknown>(Object.entries(right));
  if (ours.length !== theirs.size) return false;
  return ours.every(([key, was]) => theirs.has(key) && Object.is(was, theirs.get(key)));
}

export function DocumentPane(pane: DocumentPaneProps): ReactNode {
  const hand = useContext(DocumentOwnerContext);
  const answered = useRef(pane.onAskAnswered);
  answered.current = pane.onAskAnswered;
  const onAskAnswered = useCallback<AskAnswered>((askId) => answered.current?.(askId), []);
  const next: DocumentPaneProps = {
    ...pane,
    onAskAnswered: pane.onAskAnswered === undefined ? undefined : onAskAnswered,
  };
  const handed = useRef(next);
  if (!sameFields(handed.current, next)) {
    handed.current = next;
  }
  const kept = handed.current;
  useLayoutEffect(() => hand?.(kept), [hand, kept]);
  return hand === undefined ? <DocumentPaneBody {...kept} /> : null;
}

const STATE_ORDER: Record<Ask["state"], number> = { open: 0, answered: 1, resolved: 2 };

function noEarlier(row: string | null, read: string | null): boolean {
  return read === null || (row !== null && compareTimestamps(row, read) >= 0);
}

export function askRowAsNew(row: Ask, read: Ask): boolean {
  return (
    (row.revision ?? 0) >= (read.revision ?? 0) &&
    noEarlier(row.edited_at, read.edited_at) &&
    noEarlier(row.asked_of_at, read.asked_of_at) &&
    STATE_ORDER[row.state] >= STATE_ORDER[read.state]
  );
}

const DocumentPaneBody = memo(function DocumentPaneBody({
  after,
  artifactId,
  blockId,
  decision,
  fallback,
  head,
  issueKey,
  item,
  label,
  loadingName,
  onAskAnswered,
  paneBody,
  thread,
}: DocumentPaneProps): ReactNode {
  const [threadHost] = useState(() => window.document.createElement("div"));
  const [questionHost] = useState(() => window.document.createElement("div"));
  const [placed, setPlaced] = useState(false);
  const placedRef = useRef(false);
  const [drawnItem, setDrawnItem] = useState<string | undefined>(undefined);
  const [readingItem, setReadingItem] = useState<string | undefined>(undefined);
  const [builtFor, setBuiltFor] = useState<string | undefined>(undefined);
  const [earlyItem, setEarlyItem] = useState<string | undefined>(undefined);
  const [lateItem, setLateItem] = useState<string | undefined>(undefined);
  const [visit, setVisit] = useState({ drawn: false, item });
  if (visit.item !== item) setVisit({ drawn: false, item });
  const footers = useDecisionFooters(decision, item, blockId);
  const { currentFooter, kept, keptFooter, placedBlock, setKept } = footers;
  const host = currentFooter?.element ?? threadHost;
  const itemRef = useRef(item);
  itemRef.current = item;
  const theirTurn = useRef<TheirTurn | undefined>(undefined);
  const openingDone = useRef(false);
  const fellBeforeOpening = useRef(false);
  const standingOpen = useRef<HTMLElement | null | undefined>(undefined);
  const fallenOutside = useRef(false);
  const hasThread = thread !== undefined;
  const hasEarly = hasThread || decision !== undefined;
  const drawnSelector = hasThread
    ? `[data-inbox-thread="${CSS.escape(item)}"]`
    : `[data-inbox-decision-footer="${CSS.escape(item)}"]`;
  const drawnSelectorRef = useRef(drawnSelector);
  drawnSelectorRef.current = drawnSelector;
  const startedFor = useRef<string | undefined>(undefined);
  const toldOpen = useRef<
    { readonly firstUnread: HTMLElement | null; readonly threadId: string } | undefined
  >(undefined);
  const early = useMemo<EarlyThread | undefined>(
    () =>
      hasEarly
        ? {
            holds: () =>
              !placedRef.current && host.querySelector(drawnSelectorRef.current) !== null,
            opening: () => hasThread && !openingDone.current,
            theirTurn,
          }
        : undefined,
    [hasEarly, hasThread, host]
  );
  useLayoutEffect(() => {
    theirTurn.current = undefined;
    openingDone.current = false;
    fellBeforeOpening.current = false;
    standingOpen.current = undefined;
    fallenOutside.current = false;
    startedFor.current = item;
  }, [item]);
  const formUndrawn =
    decision !== undefined && !(visit.item === item && visit.drawn) && keptFooter === undefined;
  const { decisionAsk, readiness, readinessAnswer, roomFree } = useEarlyDecisionReads({
    artifactId,
    blockDrewFirst: lateItem === item,
    blockId,
    decision,
    formUndrawn,
    item,
  });
  const document = useDocumentAtBlock({
    artifactId,
    blockId,
    early,
    inView:
      thread !== undefined
        ? thread.markId === null
          ? null
          : `[data-id="${CSS.escape(thread.markId)}"]`
        : decision === undefined
          ? null
          : `[data-ask-card="${CSS.escape(item)}"], [data-ask-record="${CSS.escape(item)}"]`,
    inViewHiddenOnly: thread === undefined,
    inViewQuestion: decision === undefined ? null : decisionQuestion(item),
    issueKey,
    item,
    roomFree,
  });
  const { artifact, blockFound, failed, user } = document;
  const earlyForm = useEarlyForm({
    artifactId,
    ask: decisionAsk,
    blockId,
    decided: decision !== undefined,
    isClosed: document.isClosed,
    ownerRead: document.ownerRead,
    readinessAnswer,
    readinessFailed: readiness.isError,
  });
  const malformed = earlyForm?.kind === "ready" && earlyForm.facts.malformedReason !== undefined;
  const malformedNode = useMemo(
    () => (malformed && readinessAnswer !== undefined ? readinessNode(readinessAnswer) : undefined),
    [malformed, readinessAnswer]
  );
  const earlyReadsOut = decision !== undefined && earlyForm?.kind === "waiting";
  useEffect(() => {
    if (!earlyReadsOut) return;
    const grace = window.setTimeout(() => setReadingItem(item), EARLY_READ_GRACE_MS);
    return () => {
      window.clearTimeout(grace);
      setReadingItem((current) => (current === item ? undefined : current));
    };
  }, [earlyReadsOut, item]);
  const retired = earlyForm?.kind === "ready" && earlyForm.retired;
  const unreadable = earlyForm?.kind === "unreadable";
  const fresh = keptFooter === undefined && earlyItem !== item && lateItem !== item;
  if (decision !== undefined && blockFound === true && fresh) {
    setLateItem(item);
  }
  if (
    earlyForm?.kind === "ready" &&
    keptFooter === undefined &&
    earlyItem !== item &&
    (retired || (lateItem !== item && !document.editorDrawn))
  ) {
    setEarlyItem(item);
  }
  if (earlyItem === item && earlyForm?.kind === "ready" && visit.item === item && !visit.drawn) {
    setVisit({ drawn: true, item });
  }
  const blockGone = decision !== undefined && !retired && blockFound === false;
  if ((earlyForm?.kind === "ended" || lateItem === item) && drawnItem !== item) {
    setDrawnItem(item);
  }
  const movesFooter =
    decision !== undefined &&
    (keptFooter !== undefined || (earlyItem === item && earlyForm?.kind === "ready"));
  const fallsBack =
    !retired && !unreadable && !earlyReadsOut && (failed || (hasThread && blockFound === false));
  const fallFrom = useRef<{ readonly item: string; readonly top: number } | undefined>(undefined);
  if (!fallsBack) {
    fallFrom.current = undefined;
  } else if (fallFrom.current?.item !== item && document.scroller.current !== null) {
    fallFrom.current = { item, top: document.scroller.current.scrollTop };
  }
  const noResult = blockGone && !(visit.item === item && visit.drawn);
  useInboxOpenResult(
    decision?.open,
    decision !== undefined &&
      !unreadable &&
      !noResult &&
      (earlyForm?.kind !== "waiting" || lateItem === item || fallsBack)
      ? decision.ask
      : undefined,
    item,
    "ask",
    earlyForm?.kind === "ready" ? readinessAnswer : undefined
  );
  const builds =
    !retired &&
    !unreadable &&
    !fallsBack &&
    !failed &&
    document.ready &&
    artifact !== undefined &&
    user !== undefined &&
    (!hasEarly || drawnItem === item || readingItem === item || builtFor === artifactId);
  if (builds && builtFor !== artifactId) setBuiltFor(artifactId);
  const keptFor = builds ? artifactId : undefined;
  if (kept.artifactId !== keptFor) setKept({ artifactId: keptFor, footers: new Map() });

  useLayoutEffect(() => {
    if (!hasEarly) return;
    let frame: number | undefined;
    let drawn = false;
    const complete = () =>
      host.querySelector(drawnSelector) !== null &&
      host.querySelector("[data-markdown-pending]") === null;
    const check = () => {
      if (drawn || frame !== undefined || !complete()) return;
      frame = requestAnimationFrame(() => {
        frame = requestAnimationFrame(() => {
          frame = undefined;
          if (!complete()) return;
          drawn = true;
          setDrawnItem(item);
        });
      });
    };
    const watch = new MutationObserver(check);
    watch.observe(host, { attributes: true, childList: true, subtree: true });
    check();
    const bound = window.setTimeout(() => setDrawnItem(item), FIRST_DRAW_WAIT_MS);
    return () => {
      watch.disconnect();
      window.clearTimeout(bound);
      if (frame !== undefined) cancelAnimationFrame(frame);
    };
  }, [drawnSelector, hasEarly, host, item]);

  const writes = document.writes;
  const scroller = document.scroller;
  const fellBack = document.fellBack;
  const holdTheirTurn = useRef(document.holdTheirTurn);
  holdTheirTurn.current = document.holdTheirTurn;
  const openThread = useCallback(
    (threadId: string, firstUnread: HTMLElement | null) => {
      const column = scroller.current;
      if (threadId !== itemRef.current) return;
      if (placedRef.current) {
        if (openingDone.current) return;
        openingDone.current = true;
        const opensAt = firstUnread ?? host.querySelector<HTMLElement>("[data-inbox-thread-turn]");
        if (opensAt === null || column === null || !writes()) return;
        const box = visibleBox(column);
        const start = opensAt.getBoundingClientRect().top;
        if (start >= box.top && start < box.bottom) return;
        placeInView(opensAt, { block: "start" });
        theirTurn.current = turnAt(opensAt, column);
        holdTheirTurn.current(theirTurn.current);
        return;
      }
      openingDone.current = true;
      standingOpen.current = firstUnread;
      if (firstUnread !== null && column !== null && (writes() || fallenOutside.current)) {
        placeInView(firstUnread, { block: "start" });
        theirTurn.current = turnAt(firstUnread, column);
      }
      fallenOutside.current = false;
      if (fellBeforeOpening.current) fellBack(threadId);
    },
    [fellBack, host, scroller, writes]
  );
  const placement = useMemo<DocumentThreadPlacement>(
    () => ({
      failed: (threadId) => {
        if (threadId !== itemRef.current) return;
        setDrawnItem(threadId);
        openingDone.current = true;
        if (fellBeforeOpening.current) fellBack(threadId);
      },
      opened: (threadId, firstUnread) => {
        if (startedFor.current === threadId) openThread(threadId, firstUnread);
        else toldOpen.current = { firstUnread, threadId };
      },
      reading: (threadId) => {
        if (threadId !== itemRef.current) return () => {};
        const grace = window.setTimeout(() => setReadingItem(threadId), EARLY_READ_GRACE_MS);
        return () => {
          window.clearTimeout(grace);
          setReadingItem((current) => (current === threadId ? undefined : current));
        };
      },
    }),
    [fellBack, openThread]
  );
  useLayoutEffect(() => {
    const told = toldOpen.current;
    toldOpen.current = undefined;
    if (told !== undefined) openThread(told.threadId, told.firstUnread);
  });

  const holdQuestion = useCallback(
    (target: HTMLElement) => {
      moveThreadHost(questionHost, target);
      return undefined;
    },
    [questionHost]
  );
  const holdAlone = useCallback(
    (target: HTMLElement) => {
      moveThreadHost(host, target);
      return undefined;
    },
    [host]
  );
  const hasDecision = decision !== undefined;
  const holdUnderBlock = useCallback(
    (target: HTMLElement) => {
      const column = scroller.current;
      const opened = theirTurn.current;
      if (
        column !== null &&
        early?.holds() === true &&
        (!writes() || opened === undefined || !host.contains(opened.element))
      ) {
        theirTurn.current = !hasDecision
          ? turnInView(host, column)
          : writes()
            ? undefined
            : (questionTurn(questionHost, target, column) ?? turnInView(host, column));
      }
      moveThreadHost(host, target);
      placedRef.current = true;
      standingOpen.current = undefined;
      fallenOutside.current = false;
      setPlaced(true);
      return () => {
        placedRef.current = false;
        setPlaced(false);
      };
    },
    [early, hasDecision, host, questionHost, scroller, writes]
  );
  useLayoutEffect(() => {
    const turn = theirTurn.current;
    if (placed && turn !== undefined) holdTheirTurn.current(turn);
  }, [placed]);
  useLayoutEffect(() => {
    fellBeforeOpening.current = false;
    fallenOutside.current = false;
    if (!hasThread || !fallsBack) return;
    const column = scroller.current;
    const card = host.closest("[data-inbox-pane-fallback]");
    const from = fallFrom.current;
    const outside =
      column !== null && card !== null && from?.item === item && outsideAt(card, column, from.top);
    if (!openingDone.current) {
      fellBeforeOpening.current = true;
      fallenOutside.current = outside;
      return;
    }
    const held = writes();
    fellBack(item);
    if (!outside || held) return;
    const opensAt = standingOpen.current;
    if (opensAt === undefined) fallenOutside.current = true;
    else if (opensAt !== null) placeInView(opensAt, { block: "start" });
  }, [fallsBack, fellBack, hasThread, host, item, scroller, writes]);
  const onPlaced = useFooterOnPlaced(footers, item);
  const decisionAnswered = useDecisionAnswered(artifactId, onAskAnswered);

  const underBlock = placed && !fallsBack;
  const footerInBlock = underBlock || keptFooter !== undefined;
  const decisionBlock = !movesFooter
    ? undefined
    : footerInBlock && placedBlock?.item === item
      ? placedBlock.block
      : earlyForm?.kind === "ready"
        ? earlyForm
        : undefined;
  const blockAsk = decisionBlock?.ask;
  const footerAsk =
    blockAsk !== undefined &&
    decisionAsk !== undefined &&
    blockAsk.id === decisionAsk.id &&
    askRowAsNew(blockAsk, decisionAsk)
      ? blockAsk
      : decisionAsk;
  const decisionFooter =
    decisionAsk === undefined || decisionBlock === undefined
      ? undefined
      : askBlockFooterChoice({ ...decisionBlock, ask: footerAsk });
  const footerMoves = keptFooter !== undefined || decisionFooter !== undefined;
  const blockFooter = useMemo(
    () => (onPlaced === undefined || !footerMoves ? undefined : { hold: holdUnderBlock, onPlaced }),
    [footerMoves, holdUnderBlock, onPlaced]
  );
  const decisionHeader =
    decision === undefined ||
    decisionAsk === undefined ||
    decisionFooter === undefined ||
    earlyForm?.kind !== "ready" ? null : (
      <>
        <AskBlockHeaderContent
          ask={decisionAsk}
          choice={askBlockHeaderChoice(decisionFooter, earlyForm.facts, decisionAsk)}
          facts={earlyForm.facts}
          owner={decision.owner}
        />
        {earlyForm.retired ? (
          <p className={`mb-2 text-sm font-medium ${textMutedOnSurfaceMuted}`}>
            This document is retired.
          </p>
        ) : null}
      </>
    );
  const alone = (): ReactNode => {
    if (thread !== undefined) {
      return underBlock ? null : (
        <ThreadAlone body={thread.body} early={!fallsBack} fallback={fallsBack} thread={thread.row}>
          <ThreadHost hold={holdAlone} />
        </ThreadAlone>
      );
    }
    if (unreadable) {
      return (
        <div data-inbox-pane-body={paneBody} data-inbox-pane-fallback="">
          <p className={`text-sm font-medium ${textMutedOnSurfaceMuted}`}>
            This document is retired.
          </p>
          <p className={`mt-1 mb-2 text-sm ${dangerText}`}>
            This question's facts could not be read.
          </p>
          <InboxOpenContext value={undefined}>
            <AskFactsUnknown value>{fallback}</AskFactsUnknown>
          </InboxOpenContext>
        </div>
      );
    }
    if (fallsBack) return fallback;
    if (
      decision === undefined ||
      decisionAsk === undefined ||
      decisionFooter === undefined ||
      earlyForm?.kind !== "ready"
    ) {
      return null;
    }
    if (footerInBlock || blockGone) return null;
    return (
      <div data-inbox-pane-body={paneBody} data-inbox-pane-early="">
        <InboxOpenPaintScope threadId={item}>
          <section
            aria-label="Decision"
            className={`rounded-lg border p-4 ${borderDefault} ${surfaceBg}`}
            data-inbox-decision={item}
          >
            <ThreadHost hold={holdQuestion} />
            <ThreadHost hold={holdAlone} />
          </section>
        </InboxOpenPaintScope>
      </div>
    );
  };
  const drawsDocument =
    thread === undefined
      ? (!failed || earlyReadsOut) && !unreadable && (builds || decisionFooter === undefined)
      : builds;
  const selectedFooter =
    decision === undefined ||
    decisionAsk === undefined ||
    decisionFooter === undefined ||
    decisionBlock === undefined ? undefined : (
      <AskBlockFooter
        ask={footerAsk}
        choice={decisionFooter}
        detached={false}
        facts={decisionBlock.facts}
        inBody={false}
        onAnswered={decisionAnswered}
        owner={decision.owner}
        sourceRetired={earlyForm?.kind === "ready" && earlyForm.retired}
      />
    );
  const decisionFooters = new Map(kept.footers);
  if (keptFooter === undefined && currentFooter !== undefined && selectedFooter !== undefined) {
    decisionFooters.set(item, currentFooter);
  }
  const keptHosts = new Map(
    [...kept.footers].flatMap(([askId, footer]) =>
      askId === item ? [] : [[footer.blockId, footer.host] as const]
    )
  );
  const body = (
    <>
      {alone()}
      <div ref={document.documentRoot}>
        {}
        {retired &&
        earlyForm?.kind === "ready" &&
        decisionFooter !== undefined &&
        drawnItem === item ? (
          <RetiredContext
            artifactId={artifactId}
            blockId={blockId}
            holdQuestion={holdQuestion}
            hold={holdUnderBlock}
            item={item}
          />
        ) : null}
        {drawsDocument ? (
          <div data-inbox-pane-body={paneBody}>
            {builds ? (
              <PaneDocument
                anchoredThread={
                  thread === undefined
                    ? undefined
                    : {
                        blockId: thread.blockId,
                        children: <ThreadHost hold={holdUnderBlock} />,
                        markId: thread.markId,
                      }
                }
                artifact={artifact}
                document={document}
                keptDecisionFooters={keptHosts}
                onAskAnswered={onAskAnswered}
                selectedDecision={
                  decision === undefined
                    ? undefined
                    : {
                        blockId,
                        footer: blockFooter,
                        threadId: item,
                      }
                }
                user={user}
              />
            ) : (
              <div data-inbox-document-loading="">
                <LoadingSkeleton label={`Opening ${loadingName}`} />
              </div>
            )}
          </div>
        ) : null}
      </div>
      {thread !== undefined
        ? createPortal(
            <DocumentThreadPlacementContext value={placement}>
              <InboxOpenPaintScope threadId={item}>
                <ThreadBody
                  openAtFirstUnread={!underBlock}
                  quote={fallsBack}
                  thread={thread.row}
                  turnActions={thread.turnActions}
                />
              </InboxOpenPaintScope>
            </DocumentThreadPlacementContext>,
            host
          )
        : null}
      {[...decisionFooters].map(([askId, footer]) => (
        <DecisionFooterPortal footer={footer} item={askId === item ? item : undefined} key={askId}>
          {askId === item ? selectedFooter : undefined}
        </DecisionFooterPortal>
      ))}
      {decisionHeader !== null &&
      earlyForm?.kind === "ready" &&
      decisionAsk !== undefined &&
      (!footerInBlock || retired)
        ? createPortal(
            <InboxOpenPaintScope threadId={item}>
              {decisionHeader}
              {malformedNode === undefined ? (
                <div className="mt-2" data-ask-question="" {...{ [INBOX_OPEN_BODY_ATTRIBUTE]: "" }}>
                  {markdownText({
                    markdown: earlyForm.facts.question,
                    source: askTextSource(decisionAsk),
                    surface: "ask-card-question",
                    tree:
                      earlyForm.facts.question === decisionAsk.question
                        ? decisionAsk.question_tree
                        : undefined,
                  })}
                </div>
              ) : (
                <BlockContent node={malformedNode} />
              )}
            </InboxOpenPaintScope>,
            questionHost
          )
        : null}
    </>
  );

  return (
    <PaneFrame
      content={document.content}
      head={head(document)}
      label={label}
      scroller={document.scroller}
      sectionBar={fallsBack ? undefined : document.sectionBar}
    >
      {body}
      {after}
    </PaneFrame>
  );
});
