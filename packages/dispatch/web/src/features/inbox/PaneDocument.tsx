import { foldAnchor, openSourceAround } from "@legion/proof-editor/fold-anchor";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Component,
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { type PageRead, readState, usePageRead } from "../../api/page-error";
import {
  artifactQueryOptions,
  artifactRowQuery,
  issueQuery,
  type SignedInUser,
  whoAmIQuery,
} from "../../api/queries";
import type { ShownArtifact } from "../../api/read-shapes";
import { ARM_ON_PRESS, focusLost, focusNoScroll } from "../../components/focus-place";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { PANE_SCROLLER_SELECTOR } from "../../components/list-pane/ReadingView";
import { PageError } from "../../components/PageError";
import { QueryError } from "../../components/QueryError";
import { RefreshFailed } from "../../components/RefreshFailed";
import { moveTheBox, putTheBoxAt } from "../../lib/readers-place";
import type { AskAnswered } from "../ask-body/ask-writes";
import { BLOCK_ID_ATTRIBUTE, BLOCK_ID_SELECTOR } from "../doc/block-id";
import { liveTextQueryOptions, useTextAgainOnFocus } from "../doc/live-text";
import {
  DOCUMENT_DRAWN_ATTRIBUTE,
  ProofDocument,
  type ProofDocumentProps,
} from "../doc/ProofDocument";
import {
  cancelBlockScroll,
  scrollBlockToTop,
  scrollElementToTop,
  stuckHeadRoom,
} from "../doc/scroll-block";
import { DOCUMENT_SETTLE_MS } from "./column-limit";
import { holdSection, recordSectionPlacement, type SectionHold } from "./pane-placement";
import { PANE_FILL, PaneScrollContext, type SectionBar } from "./pane-scroll";

export const PANE_DOCUMENT_LOADING_SELECTOR = "[data-inbox-document-loading]";

function blockElement(root: ParentNode, blockId: string): HTMLElement | null {
  return root.querySelector<HTMLElement>(`[${BLOCK_ID_ATTRIBUTE}="${CSS.escape(blockId)}"]`);
}

function sectionHeadingId(content: HTMLElement, blockId: string): string | undefined {
  const blocks = [...content.querySelectorAll<HTMLElement>(BLOCK_ID_SELECTOR)];
  const at = blocks.findIndex((block) => block.dataset.blockId === blockId);
  for (let index = at - 1; index >= 0; index -= 1) {
    const block = blocks[index];
    if (/^H[1-6]$/.test(block.tagName)) {
      return block.dataset.blockId;
    }
  }
  return undefined;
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

const ANCHORED_COMMENT = "[data-dispatch-thread-slot] [data-inbox-thread-turn]";

function bringMarkIntoView(content: HTMLElement, markId: string, column: HTMLElement): void {
  const spans = content.querySelectorAll(`[data-id="${CSS.escape(markId)}"]`);
  if (spans.length === 0) {
    return;
  }
  let top = Number.POSITIVE_INFINITY;
  let bottom = Number.NEGATIVE_INFINITY;
  for (const span of spans) {
    openSourceAround(span);
    const rect = foldAnchor(span).getBoundingClientRect();
    top = Math.min(top, rect.top);
    bottom = Math.max(bottom, rect.bottom);
  }
  const shown = content.querySelector(ANCHORED_COMMENT)?.getBoundingClientRect() ?? { bottom, top };
  const box = column.getBoundingClientRect();
  const under = box.top + stuckHeadRoom(column);
  const by = Math.min(
    Math.max(Math.ceil(shown.bottom - box.bottom), Math.min(0, Math.floor(top - under))),
    Math.floor(shown.top - under)
  );
  if (by !== 0) {
    moveTheBox(column, by);
  }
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
  after,
  children,
  content,
  label = "Selected question",
  scroller,
  sectionBar,
}: {
  // biome-ignore lint/plugin/free-element-prop: the pane places it under the card of whichever item it shows; DonePane draws an answered item's tail there, and DonePane imports this file
  after?: ReactNode;
  children: ReactNode;
  content?: RefObject<HTMLDivElement | null>;
  label?: string;
  scroller?: RefObject<HTMLElement | null>;
  sectionBar?: SectionBar;
}): ReactNode {
  const pane = { after, content, scroller, sectionBar };
  return (
    <section
      aria-label={label}
      className="flex h-full min-h-0 flex-col gap-3"
      data-testid="inbox-pane"
      id="inbox-pane"
      {...ARM_ON_PRESS}
    >
      <PaneScrollContext value={pane}>{children}</PaneScrollContext>
    </section>
  );
}

interface PaneFocusProps {
  readonly children: ReactNode;
  readonly item: string;
}

interface PaneFocus {
  readonly around: ParentNode;
  readonly column: Element;
}

const PANE_COLUMN = `${PANE_SCROLLER_SELECTOR}, [data-held-foot-slot]`;

export class KeptPaneFocus extends Component<PaneFocusProps, object, PaneFocus | null> {
  getSnapshotBeforeUpdate(before: Readonly<PaneFocusProps>): PaneFocus | null {
    const column = document.activeElement?.closest(PANE_COLUMN);
    const around = column?.closest("#inbox-pane")?.parentNode;
    if (column == null || around == null || before.item !== this.props.item) return null;
    return { around, column };
  }

  componentDidUpdate(_before: PaneFocusProps, _state: object, held: PaneFocus | null): void {
    if (held === null || held.column.isConnected || !focusLost()) return;
    const scroller = held.around.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR);
    if (scroller !== null) focusNoScroll(scroller);
  }

  render(): ReactNode {
    return this.props.children;
  }
}

export interface DocumentAtBlock {
  readonly artifact: ShownArtifact | undefined;
  readonly blockFound: boolean | undefined;
  readonly content: RefObject<HTMLDivElement | null>;
  readonly failed: boolean;
  readonly isClosed: boolean;
  readonly onBusy: () => void;
  readonly onUnavailable: () => void;
  readonly reads: readonly PageRead[];
  readonly ready: boolean;
  readonly scroller: RefObject<HTMLDivElement | null>;
  readonly sectionBar: SectionBar | undefined;
  readonly sectionBlockId: string | undefined;
  readonly showsDocument: boolean;
  readonly releasePlacement: () => void;
  readonly retry: () => void;
  readonly retrying: boolean;
  readonly skipToBlock: () => void;
  readonly user: SignedInUser | undefined;
}

function useDocumentAtBlock({
  artifactId,
  blockId,
  issueKey,
  item,
  markId,
  openAt,
}: {
  artifactId: string;
  blockId: string;
  issueKey: string | null;
  item: string;
  markId: string | null;
  openAt: "section" | "start";
}): DocumentAtBlock {
  const scroller = useRef<HTMLDivElement>(null);
  const content = useRef<HTMLDivElement>(null);
  const [sectionBar, setSectionBar] = useState<SectionBar | undefined>(undefined);
  const [sectionBlockId, setSectionBlockId] = useState<string | undefined>(undefined);
  const [blockFound, setBlockFound] = useState<boolean | undefined>(undefined);
  const placement = useRef<{ hold: SectionHold; item: string } | undefined>(undefined);
  const settled = useSettledOnDocument(artifactId);

  // biome-ignore lint/correctness/useExhaustiveDependencies: `item` is the trigger: another item opens at the start of the column, which keeps its scroller, and the effect reads nothing of the item
  useLayoutEffect(() => {
    const column = scroller.current;
    if (openAt === "start" && column !== null && column.scrollTop !== 0) putTheBoxAt(column, 0);
  }, [item, openAt]);

  const user = useQuery(whoAmIQuery()).data;
  const issue = useQuery({
    ...issueQuery(issueKey ?? undefined),
    enabled: issueKey !== null,
  });
  const queryClient = useQueryClient();
  const withVersions = artifactQueryOptions(artifactId).queryKey;
  const readWithVersions = () =>
    readState(queryClient, withVersions).replaced
      ? undefined
      : queryClient.getQueryState(withVersions);
  const artifactQuery = useQuery({
    ...artifactRowQuery(artifactId),
    enabled: settled,
    initialData: () => readWithVersions()?.data,
    initialDataUpdatedAt: () => {
      const read = readWithVersions();
      const current = readState(queryClient, withVersions).kind === "current";
      return !current || read?.isInvalidated === true ? 0 : read?.dataUpdatedAt;
    },
  });
  const textQuery = useQuery({ ...liveTextQueryOptions(artifactId), enabled: settled });
  const artifactRead = usePageRead(artifactRowQuery(artifactId).queryKey, artifactQuery);
  const textRead = usePageRead(liveTextQueryOptions(artifactId).queryKey, textQuery);

  const artifact = artifactQuery.data;
  const [busy, setBusy] = useState<string | undefined>(undefined);
  const [unavailable, setUnavailable] = useState<string | undefined>(undefined);
  const refused = artifactRead.replaced || textRead.replaced;
  if ((refused || textQuery.isSuccess) && unavailable !== undefined) setUnavailable(undefined);
  const failed = refused || busy === artifactId || unavailable === artifactId;
  const showsDocument = !failed && artifact !== undefined;
  useTextAgainOnFocus({
    artifact,
    artifactId,
    failed: textQuery.isError,
    watches: settled && textQuery.data !== undefined,
  });

  useEffect(() => {
    setSectionBar(undefined);
    setSectionBlockId(undefined);
    setBlockFound(undefined);
    const column = scroller.current;
    const drawn = content.current;
    if (column === null || drawn === null || !showsDocument) {
      return;
    }
    if (placement.current?.item !== item) {
      placement.current?.hold.release();
      placement.current = { hold: holdSection(column), item };
    }
    const place = () => {
      const hold = placement.current?.hold;
      const block = blockElement(drawn, blockId);
      if (block === null) {
        if (drawn.querySelector(`[${DOCUMENT_DRAWN_ATTRIBUTE}]`) === null) {
          return;
        }
        hold?.drawing();
        setBlockFound(false);
        return;
      }
      hold?.drawing();
      setBlockFound(true);
      const headingId = sectionHeadingId(drawn, blockId);
      const heading = headingId === undefined ? null : blockElement(drawn, headingId);
      setSectionBlockId(headingId);
      const placesAtStart = openAt === "start" || headingId === undefined;
      if (hold?.writes() === true && (placesAtStart || heading !== null)) {
        const before = column.scrollTop;
        if (placesAtStart || heading === null) {
          putTheBoxAt(column, 0);
        } else {
          scrollElementToTop(heading, column);
        }
        if (markId !== null) {
          bringMarkIntoView(drawn, markId, column);
        }
        recordSectionPlacement(column, before);
        if (openAt === "start") hold.release();
      }
      const bar = sectionBarOf(drawn, heading, block);
      setSectionBar((current) => (sameBar(current, bar) ? current : bar));
    };
    place();
    const drawing = new MutationObserver(place);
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
    };
  }, [blockId, item, markId, openAt, showsDocument]);

  // biome-ignore lint/correctness/useExhaustiveDependencies: `item` is what this effect is of - it holds the placement for as long as that item is the open one - and the release below reads only refs and the setter of `busy`.
  useEffect(() => {
    return () => {
      placement.current?.hold.release();
      placement.current = undefined;
      cancelBlockScroll();
      setBusy(undefined);
    };
  }, [item, openAt]);

  const skipToBlock = useCallback(() => {
    const column = scroller.current;
    if (column !== null) {
      placement.current?.hold.release();
      scrollBlockToTop(blockId, column, content.current ?? undefined);
    }
  }, [blockId]);

  const retry = () => {
    setBusy(undefined);
    setUnavailable(undefined);
    void queryClient.refetchQueries({
      predicate: ({ state }) => state.status === "error",
      queryKey: ["artifact", artifactId],
      type: "active",
    });
  };

  const releasePlacement = useCallback(() => {
    placement.current?.hold.release();
    cancelBlockScroll();
  }, []);

  return {
    artifact,
    blockFound,
    content,
    failed,
    isClosed: issue.data !== undefined && issue.data.closed_at !== null,
    onBusy: () => setBusy(artifactId),
    onUnavailable: () => setUnavailable(artifactId),
    reads: [artifactRead, textRead],
    releasePlacement,
    ready:
      failed ||
      (settled && artifact !== undefined && user !== undefined && textQuery.data !== undefined),
    retry,
    retrying: artifactQuery.isFetching || textQuery.isFetching,
    scroller,
    sectionBar,
    sectionBlockId,
    showsDocument,
    skipToBlock,
    user,
  };
}

function PaneDocument({
  anchoredThread,
  artifact,
  document,
  hostedBlockId,
  onAskAnswered,
  user,
}: {
  anchoredThread: ProofDocumentProps["anchoredThread"];
  artifact: ShownArtifact;
  document: DocumentAtBlock;
  hostedBlockId?: string;
  onAskAnswered?: AskAnswered;
  user: SignedInUser;
}): ReactNode {
  return (
    <ProofDocument
      anchoredThread={anchoredThread}
      artifact={artifact}
      highlight={undefined}
      hostedBlockId={hostedBlockId}
      isClosed={document.isClosed}
      key={artifact.id}
      onAskAnswered={onAskAnswered}
      onBusy={document.onBusy}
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
      showDiff={false}
      surface="pane"
      user={user}
    />
  );
}

function noVersionChange(): void {}

export function DocumentLoading({ name }: { name: string }): ReactNode {
  return (
    <div data-inbox-document-loading="">
      <LoadingSkeleton label={`Opening ${name}`} />
    </div>
  );
}

export function DocumentPane({
  after,
  anchoredThread,
  around,
  artifactId,
  blockId,
  fallback,
  hostedBlockId,
  issueKey,
  item,
  label,
  loadingName,
  onAskAnswered,
  paneBody,
}: {
  // biome-ignore lint/plugin/free-element-prop: the pane places it under the card of whichever item it shows; DonePane draws an answered item's tail there, and DonePane imports this file
  after?: ReactNode;
  anchoredThread: ProofDocumentProps["anchoredThread"];
  // biome-ignore lint/plugin/free-element-prop: the caller wraps the document this pane draws in its card, whose head it reads from the document (at); a typed place would make PaneDocument build the ask card
  around?: (document: ReactNode, at: DocumentAtBlock) => ReactNode;
  artifactId: string;
  blockId: string;
  // biome-ignore lint/plugin/free-element-prop: drawn in place of a document that cannot be opened, as an error boundary's fallback is; each caller draws its own card there
  fallback: ReactNode;
  hostedBlockId?: string;
  issueKey: string | null;
  item: string;
  label?: string;
  loadingName: string;
  onAskAnswered?: AskAnswered;
  paneBody?: "ask" | "document";
}): ReactNode {
  const openAt = hostedBlockId === undefined ? "section" : "start";
  const document = useDocumentAtBlock({
    artifactId,
    blockId,
    issueKey,
    item,
    markId: anchoredThread?.markId ?? null,
    openAt,
  });
  const { artifact, blockFound, failed, user } = document;
  const saysUnread = failed && hostedBlockId !== undefined;
  const fallsBack =
    (failed && !saysUnread) ||
    (blockFound === false && (anchoredThread !== undefined || hostedBlockId !== undefined));

  const body = (): ReactNode => {
    if (fallsBack) {
      return fallback;
    }
    const unread = `Could not open ${artifact?.name ?? loadingName}.`;
    const drawn = saysUnread ? (
      document.reads.some(({ replaced }) => replaced) ? (
        <PageError message={unread} reads={document.reads} />
      ) : (
        <QueryError message={unread} onRetry={document.retry} retrying={document.retrying} />
      )
    ) : !document.ready || artifact === undefined || user === undefined ? (
      <DocumentLoading name={loadingName} />
    ) : (
      <PaneDocument
        anchoredThread={anchoredThread}
        artifact={artifact}
        document={document}
        hostedBlockId={hostedBlockId}
        onAskAnswered={onAskAnswered}
        user={user}
      />
    );
    const shown = (
      <>
        <RefreshFailed
          className="mb-3"
          drawn={!saysUnread}
          reads={document.reads}
          what="this document"
        />
        {drawn}
      </>
    );
    const wrapped = around === undefined ? shown : around(shown, document);
    return paneBody === undefined ? (
      wrapped
    ) : (
      <div className={PANE_FILL} data-inbox-pane-body={paneBody}>
        {wrapped}
      </div>
    );
  };

  return (
    <PaneFrame
      after={after}
      content={document.content}
      label={label}
      scroller={document.scroller}
      sectionBar={document.sectionBar}
    >
      <KeptPaneFocus item={item}>{body()}</KeptPaneFocus>
    </PaneFrame>
  );
}
