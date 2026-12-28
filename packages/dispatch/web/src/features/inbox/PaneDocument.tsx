import { foldAnchor } from "@legion/proof-editor/fold-anchor";
import { queryOptions, useQuery } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { api } from "../../api/client";
import { issueQuery, whoAmIQuery } from "../../api/queries";
import type { Artifact, AuthenticatedUser } from "../../api/types";
import { ARM_ON_PRESS } from "../../components/focus-place";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { quoteAccentBorder } from "../../theme/classes";
import { focusVisibleRing } from "../../theme/shell-classes";
import type { AskAnswered } from "../ask-body/ask-writes";
import { BLOCK_ID_ATTRIBUTE, BLOCK_ID_SELECTOR } from "../doc/block-id";
import {
  DOCUMENT_DRAWN_ATTRIBUTE,
  liveTextQueryOptions,
  ProofDocument,
  type ProofDocumentProps,
} from "../doc/ProofDocument";
import { moveTheBox, putTheBoxAt } from "../doc/readers-place";
import { cancelBlockScroll, scrollBlockToTop, scrollElementToTop } from "../doc/scroll-block";
import { DOCUMENT_SETTLE_MS } from "./column-limit";
import { holdSection, recordSectionPlacement, type SectionHold } from "./pane-placement";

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

function bringMarkIntoView(content: HTMLElement, markId: string, column: HTMLElement): void {
  const spans = content.querySelectorAll(`[data-id="${CSS.escape(markId)}"]`);
  if (spans.length === 0) {
    return;
  }
  let top = Number.POSITIVE_INFINITY;
  let bottom = Number.NEGATIVE_INFINITY;
  for (const span of spans) {
    const rect = foldAnchor(span).getBoundingClientRect();
    top = Math.min(top, rect.top);
    bottom = Math.max(bottom, rect.bottom);
  }
  const box = column.getBoundingClientRect();
  if (top < box.top) {
    moveTheBox(column, -Math.ceil(box.top - top));
  } else if (bottom > box.bottom) {
    moveTheBox(column, Math.min(Math.ceil(bottom - box.bottom), Math.floor(top - box.top)));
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
  children,
  content,
  head,
  label = "Selected question",
  scroller,
  sectionBar,
}: {
  children: ReactNode;
  content?: RefObject<HTMLDivElement | null>;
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

export interface DocumentAtBlock {
  readonly artifact: Artifact | undefined;
  readonly blockFound: boolean | undefined;
  readonly content: RefObject<HTMLDivElement | null>;
  readonly failed: boolean;
  readonly isClosed: boolean;
  readonly onUnavailable: () => void;
  readonly ready: boolean;
  readonly scroller: RefObject<HTMLDivElement | null>;
  readonly sectionBar: SectionBar | undefined;
  readonly sectionBlockId: string | undefined;
  readonly showsDocument: boolean;
  readonly skipToBlock: () => void;
  readonly user: AuthenticatedUser | undefined;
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

  // The phone decision opens at its shared head, including when the reader moves between
  // decisions that reuse this scroller. Do not reset it on later editor redraws.
  useLayoutEffect(() => {
    const column = scroller.current;
    if (openAt === "start" && column !== null && column.scrollTop !== 0) putTheBoxAt(column, 0);
  }, [item, openAt]);

  const user = useQuery(whoAmIQuery()).data;
  const issue = useQuery({
    ...issueQuery(issueKey ?? undefined),
    enabled: issueKey !== null,
  });
  const artifactQuery = useQuery({ ...artifactQueryOptions(artifactId), enabled: settled });
  const textQuery = useQuery({ ...liveTextQueryOptions(artifactId), enabled: settled });

  const artifact = artifactQuery.data;
  const [unavailable, setUnavailable] = useState<string | undefined>(undefined);
  const failed = artifactQuery.isError || textQuery.isError || unavailable === artifactId;
  const showsDocument = !failed && artifact !== undefined;

  useEffect(() => {
    setSectionBar(undefined);
    setSectionBlockId(undefined);
    setBlockFound(undefined);
    const column = scroller.current;
    const drawn = content.current;
    if (column === null || drawn === null || !showsDocument) {
      return;
    }
    if (openAt === "section" && placement.current?.item !== item) {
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
      if (hold?.writes() === true && (headingId === undefined || heading !== null)) {
        const before = column.scrollTop;
        if (heading === null) {
          putTheBoxAt(column, 0);
        } else {
          scrollElementToTop(heading, column);
        }
        if (markId !== null) {
          bringMarkIntoView(drawn, markId, column);
        }
        recordSectionPlacement(column, before);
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

  useEffect(() => {
    return () => {
      placement.current?.hold.release();
      placement.current = undefined;
      cancelBlockScroll();
    };
  }, [item, openAt]);

  const skipToBlock = useCallback(() => {
    const column = scroller.current;
    if (column !== null) {
      placement.current?.hold.release();
      scrollBlockToTop(blockId, column, content.current ?? undefined);
    }
  }, [blockId]);

  return {
    artifact,
    blockFound,
    content,
    failed,
    isClosed: issue.data !== undefined && issue.data.closed_at !== null,
    onUnavailable: () => setUnavailable(artifactId),
    ready: settled && artifact !== undefined && user !== undefined && textQuery.data !== undefined,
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
  artifact: Artifact;
  document: DocumentAtBlock;
  hostedBlockId?: string;
  onAskAnswered?: AskAnswered;
  user: AuthenticatedUser;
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

export function DocumentPane({
  after,
  anchoredThread,
  around,
  artifactId,
  blockId,
  fallback,
  head,
  hostedBlockId,
  issueKey,
  item,
  label,
  loadingName,
  onAskAnswered,
  openAt = "section",
  paneBody,
}: {
  after?: ReactNode;
  anchoredThread: ProofDocumentProps["anchoredThread"];
  around?: (document: ReactNode, at: DocumentAtBlock) => ReactNode;
  artifactId: string;
  blockId: string;
  fallback: ReactNode;
  head?: ((document: DocumentAtBlock) => ReactNode) | null;
  hostedBlockId?: string;
  issueKey: string | null;
  item: string;
  label?: string;
  loadingName: string;
  onAskAnswered?: AskAnswered;
  openAt?: "section" | "start";
  paneBody?: "ask" | "document";
}): ReactNode {
  const document = useDocumentAtBlock({
    artifactId,
    blockId,
    issueKey,
    item,
    markId: anchoredThread?.markId ?? null,
    openAt,
  });
  const { artifact, blockFound, failed, user } = document;

  const body = (): ReactNode => {
    if (
      failed ||
      (blockFound === false && (anchoredThread !== undefined || hostedBlockId !== undefined))
    ) {
      return fallback;
    }
    const drawn =
      !document.ready || artifact === undefined || user === undefined ? (
        <div data-inbox-document-loading="">
          <LoadingSkeleton label={`Opening ${loadingName}`} />
        </div>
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
    const wrapped = around === undefined ? drawn : around(drawn, document);
    return paneBody === undefined ? wrapped : <div data-inbox-pane-body={paneBody}>{wrapped}</div>;
  };

  return (
    <PaneFrame
      content={document.content}
      head={head?.(document) ?? null}
      label={label}
      scroller={document.scroller}
      sectionBar={document.sectionBar}
    >
      {body()}
      {after}
    </PaneFrame>
  );
}
