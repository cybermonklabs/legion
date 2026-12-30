import { foldAnchor, openSourceAround } from "@legion/proof-editor/fold-anchor";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Component,
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { errorWorthRetry } from "../../api/client";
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
import { moveTheBox, putTheBoxAt } from "../../lib/readers-place";
import type { AskAnswered } from "../ask-body/ask-writes";
import { BLOCK_ID_ATTRIBUTE, BLOCK_ID_SELECTOR } from "../doc/block-id";
import { liveTextQueryOptions, useTextAgainOnFocus } from "../doc/live-text";
import {
  DOCUMENT_DRAWN_ATTRIBUTE,
  type HostedBlock,
  ProofDocument,
  type ProofDocumentProps,
} from "../doc/ProofDocument";
import {
  cancelBlockScroll,
  scrollBlockToTop,
  scrollElementToTop,
  stuckHeadRoom,
} from "../doc/scroll-block";
import type { AskBlockSlots } from "../doc/typed-block-drawing";
import { useProjectKeys } from "../refs/project-keys";
import { DOCUMENT_SETTLE_MS, HOSTED_BLOCK_WAIT_MS, REFERENCE_NAMES_WAIT_MS } from "./column-limit";
import { failedUnread } from "./first-read";
import { holdSection, recordSectionPlacement, type SectionHold } from "./pane-placement";
import { PANE_FILL, PaneScrollContext, type SectionBar } from "./pane-scroll";
import { holdsUnnamedReference } from "./unnamed-references";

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

function hostedElement(root: ParentNode, blockId: string): HTMLElement | null {
  return root.querySelector<HTMLElement>(`[data-dispatch-ask-block="${CSS.escape(blockId)}"]`);
}

function opensAtSection(heading: HTMLElement | null): "heading" | "start" {
  return heading === null ? "start" : "heading";
}

function opensAt(
  column: HTMLElement,
  heading: HTMLElement | null,
  block: HTMLElement
): "block" | "heading" | "start" {
  const options = [...block.querySelectorAll("[data-ask-option-key]")].at(-1);
  const top = heading === null ? column.firstElementChild : foldAnchor(heading);
  const from = (top ?? column).getBoundingClientRect().top;
  const room = column.clientHeight - (heading === null ? 0 : stuckHeadRoom(column));
  return (options ?? block).getBoundingClientRect().bottom - from <= room
    ? opensAtSection(heading)
    : "block";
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
  readonly scroller: Element;
}

export class KeptPaneFocus extends Component<PaneFocusProps, object, PaneFocus | null> {
  getSnapshotBeforeUpdate(before: Readonly<PaneFocusProps>): PaneFocus | null {
    const scroller = document.activeElement?.closest(PANE_SCROLLER_SELECTOR);
    const around = scroller?.closest("#inbox-pane")?.parentNode;
    if (scroller == null || around == null || before.item !== this.props.item) return null;
    return { around, scroller };
  }

  componentDidUpdate(_before: PaneFocusProps, _state: object, held: PaneFocus | null): void {
    if (held === null || held.scroller.isConnected || !focusLost()) return;
    const scroller = held.around.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR);
    if (scroller !== null) focusNoScroll(scroller);
  }

  render(): ReactNode {
    return this.props.children;
  }
}

export interface DocumentFailure {
  readonly error: unknown;
  readonly reason: string;
  readonly retry: () => void;
  readonly retrying: boolean;
}

export interface DocumentAtBlock {
  readonly artifact: ShownArtifact | undefined;
  readonly content: RefObject<HTMLDivElement | null>;
  readonly failure: DocumentFailure | undefined;
  readonly hostedBlock: HostedBlock | undefined;
  readonly isClosed: boolean;
  readonly onBusy: () => void;
  readonly onUnavailable: () => void;
  readonly ready: boolean;
  readonly scroller: RefObject<HTMLDivElement | null>;
  readonly sectionBar: SectionBar | undefined;
  readonly sectionBlockId: string | undefined;
  readonly skipToBlock: () => void;
  readonly slots: AskBlockSlots | undefined;
  readonly user: SignedInUser | undefined;
}

interface Placement {
  readonly hold: SectionHold;
  readonly visit: string;
  at?: "block" | "heading" | "start";
}

function useDocumentAtBlock({
  artifactId,
  blockId,
  hosted,
  issueKey,
  item,
  loadingName,
  markId,
}: {
  artifactId: string;
  blockId: string;
  hosted: boolean;
  issueKey: string | null;
  item: string;
  loadingName: string;
  markId: string | null;
}): DocumentAtBlock {
  const scroller = useRef<HTMLDivElement>(null);
  const content = useRef<HTMLDivElement>(null);
  const [sectionBar, setSectionBar] = useState<SectionBar | undefined>(undefined);
  const [sectionBlockId, setSectionBlockId] = useState<string | undefined>(undefined);
  const [attempt, setAttempt] = useState(0);
  const visit = `${item} ${blockId} ${attempt}`;
  const [blockGoneAt, setBlockGoneAt] = useState<string | undefined>(undefined);
  const [undrawnAt, setUndrawnAt] = useState<string | undefined>(undefined);
  const [filled, setFilled] = useState<{ blockId: string; slots: AskBlockSlots } | undefined>(
    undefined
  );
  const given = filled?.blockId === blockId ? filled.slots : undefined;
  const [namedAt, setNamedAt] = useState<string | undefined>(undefined);
  const slots = namedAt === visit ? given : undefined;
  const projects = useProjectKeys();
  const drawn = useRef(false);
  const placement = useRef<Placement | undefined>(undefined);
  const placeNow = useRef<(() => void) | undefined>(undefined);
  const settled = useSettledOnDocument(artifactId);

  const user = useQuery(whoAmIQuery()).data;
  const issue = useQuery({
    ...issueQuery(issueKey ?? undefined),
    enabled: issueKey !== null,
  });
  const queryClient = useQueryClient();
  const readWithVersions = () =>
    queryClient.getQueryState(artifactQueryOptions(artifactId).queryKey);
  const artifactQuery = useQuery({
    ...artifactRowQuery(artifactId),
    initialData: () => readWithVersions()?.data,
    initialDataUpdatedAt: () => {
      const read = readWithVersions();
      return read?.isInvalidated === true ? 0 : read?.dataUpdatedAt;
    },
  });
  const textQuery = useQuery(liveTextQueryOptions(artifactId));

  const artifact = artifactQuery.data;
  const [busy, setBusy] = useState<string | undefined>(undefined);
  const [unavailable, setUnavailable] = useState<string | undefined>(undefined);
  const [retrying, setRetrying] = useState<string | undefined>(undefined);
  const refused = unavailable === artifactId;
  const blockGone = blockGoneAt === visit;
  const fails =
    busy === artifactId ||
    failedUnread(artifactQuery) ||
    failedUnread(textQuery) ||
    (refused && textQuery.isError) ||
    retrying === artifactId ||
    blockGone ||
    undrawnAt === visit;
  const showsDocument = !fails && artifact !== undefined;
  useEffect(() => {
    if (refused && !textQuery.isError) setUnavailable(undefined);
  }, [refused, textQuery.isError]);
  useTextAgainOnFocus({
    artifact,
    artifactId,
    failed: textQuery.isError,
    watches: settled && textQuery.data !== undefined,
  });
  const ready =
    settled && artifact !== undefined && user !== undefined && textQuery.data !== undefined;
  const waitsForBlock = hosted && ready && !fails && slots === undefined;

  const hostedBlock = useMemo<HostedBlock | undefined>(
    () =>
      hosted
        ? {
            blockId,
            onSlots: (slots) => setFilled(slots === undefined ? undefined : { blockId, slots }),
            onUndrawn: () => setUndrawnAt(visit),
          }
        : undefined,
    [blockId, hosted, visit]
  );

  useEffect(() => {
    setSectionBar(undefined);
    setSectionBlockId(undefined);
    const column = scroller.current;
    const root = content.current;
    if (column === null || root === null || !showsDocument) {
      return;
    }
    if (placement.current?.visit !== visit) {
      placement.current?.hold.release();
      placement.current = { hold: holdSection(column), visit };
    }
    const place = () => {
      const held = placement.current;
      const block = hosted ? hostedElement(root, blockId) : blockElement(root, blockId);
      if (block === null) {
        if (root.querySelector(`[${DOCUMENT_DRAWN_ATTRIBUTE}]`) === null) {
          return;
        }
        held?.hold.drawing();
        setBlockGoneAt(visit);
        return;
      }
      held?.hold.drawing();
      if (hosted && !drawn.current) {
        return;
      }
      const headingId = sectionHeadingId(root, blockId);
      const heading = headingId === undefined ? null : blockElement(root, headingId);
      setSectionBlockId(headingId);
      if (held?.hold.writes() === true && (headingId === undefined || heading !== null)) {
        const before = column.scrollTop;
        held.at ??= hosted ? opensAt(column, heading, block) : opensAtSection(heading);
        const target = held.at === "block" ? block : heading;
        if (held.at === "start" || target === null) {
          putTheBoxAt(column, 0);
        } else {
          scrollElementToTop(target, column);
        }
        if (markId !== null) {
          bringMarkIntoView(root, markId, column);
        }
        recordSectionPlacement(column, before);
        if (hosted) held.hold.release();
      }
      const bar = sectionBarOf(root, heading, block);
      setSectionBar((current) => (sameBar(current, bar) ? current : bar));
    };
    placeNow.current = place;
    place();
    const drawing = new MutationObserver(place);
    drawing.observe(root, {
      attributes: true,
      characterData: true,
      childList: true,
      subtree: true,
    });
    const resizing = new ResizeObserver(place);
    resizing.observe(root);
    return () => {
      placeNow.current = undefined;
      drawing.disconnect();
      resizing.disconnect();
    };
  }, [blockId, hosted, markId, showsDocument, visit]);

  useLayoutEffect(() => {
    const root = content.current;
    const block = root === null ? null : hostedElement(root, blockId);
    if (given === undefined || namedAt === visit || root === null || block === null) return;
    const named = () => setNamedAt(visit);
    const read = () => {
      const headingId = sectionHeadingId(root, blockId);
      const heading = headingId === undefined ? null : blockElement(root, headingId);
      if (!holdsUnnamedReference(heading ?? block, block, projects)) named();
    };
    read();
    const naming = new MutationObserver(read);
    naming.observe(root, { attributes: true, childList: true, subtree: true });
    const limit = window.setTimeout(named, REFERENCE_NAMES_WAIT_MS);
    return () => {
      naming.disconnect();
      window.clearTimeout(limit);
    };
  }, [blockId, given, namedAt, projects, visit]);

  useLayoutEffect(() => {
    drawn.current = slots !== undefined;
    if (slots !== undefined) placeNow.current?.();
  }, [slots]);

  useEffect(() => {
    if (!waitsForBlock) return;
    const wait = window.setTimeout(() => setUndrawnAt(visit), HOSTED_BLOCK_WAIT_MS);
    return () => window.clearTimeout(wait);
  }, [visit, waitsForBlock]);

  // biome-ignore lint/correctness/useExhaustiveDependencies: `visit` is what this effect is of - it holds the placement for as long as that visit to the item is the open one - and the release below reads only refs and the setter of `busy`.
  useEffect(() => {
    return () => {
      placement.current?.hold.release();
      placement.current = undefined;
      cancelBlockScroll();
      setBusy(undefined);
    };
  }, [visit]);

  const skipToBlock = useCallback(() => {
    const column = scroller.current;
    if (column !== null) {
      placement.current?.hold.release();
      scrollBlockToTop(blockId, column, content.current ?? undefined);
    }
  }, [blockId]);

  const { refetch: readArtifact } = artifactQuery;
  const { refetch: readText } = textQuery;
  const retry = useCallback(() => {
    setBusy(undefined);
    setRetrying(artifactId);
    void Promise.all([readArtifact(), readText()]).then(([, text]) => {
      setRetrying((current) => (current === artifactId ? undefined : current));
      if (text.isError) return;
      setUnavailable(undefined);
      setAttempt((count) => count + 1);
    });
  }, [artifactId, readArtifact, readText]);

  const name = artifact?.name ?? loadingName;
  return {
    artifact,
    content,
    failure: fails
      ? {
          error:
            busy === artifactId
              ? undefined
              : errorWorthRetry(
                  [artifactQuery, textQuery]
                    .filter((read) => read.isError)
                    .map((read) => read.error)
                ),
          reason: blockGone ? `The question is no longer in ${name}.` : `Could not open ${name}.`,
          retry,
          retrying: retrying === artifactId,
        }
      : undefined,
    hostedBlock,
    isClosed: issue.data !== undefined && issue.data.closed_at !== null,
    onBusy: () => setBusy(artifactId),
    onUnavailable: () => setUnavailable(artifactId),
    ready,
    scroller,
    sectionBar,
    sectionBlockId,
    skipToBlock,
    slots,
    user,
  };
}

function PaneDocument({
  anchoredThread,
  artifact,
  document,
  onAskAnswered,
  user,
}: {
  anchoredThread: ProofDocumentProps["anchoredThread"];
  artifact: ShownArtifact;
  document: DocumentAtBlock;
  onAskAnswered?: AskAnswered;
  user: SignedInUser;
}): ReactNode {
  return (
    <ProofDocument
      anchoredThread={anchoredThread}
      artifact={artifact}
      highlight={undefined}
      hostedBlock={document.hostedBlock}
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
  hosted = false,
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
  around: (document: ReactNode, at: DocumentAtBlock) => ReactNode;
  artifactId: string;
  blockId: string;
  // biome-ignore lint/plugin/free-element-prop: the caller draws its own card when the document cannot be read, with the reason and the Retry this pane hands it
  fallback: (failure: DocumentFailure) => ReactNode;
  hosted?: boolean;
  issueKey: string | null;
  item: string;
  label?: string;
  loadingName: string;
  onAskAnswered?: AskAnswered;
  paneBody?: "ask" | "document";
}): ReactNode {
  const document = useDocumentAtBlock({
    artifactId,
    blockId,
    hosted,
    issueKey,
    item,
    loadingName,
    markId: anchoredThread?.markId ?? null,
  });
  const { artifact, failure, ready, slots, user } = document;

  const body = (): ReactNode => {
    if (failure !== undefined) {
      return fallback(failure);
    }
    const opened = ready && artifact !== undefined && user !== undefined;
    const drawn = !hosted || slots !== undefined;
    const wrapped = around(
      <>
        {opened && drawn ? null : <DocumentLoading name={loadingName} />}
        {opened ? (
          <div className={drawn ? undefined : "invisible absolute inset-x-0 h-0 overflow-hidden"}>
            <PaneDocument
              anchoredThread={anchoredThread}
              artifact={artifact}
              document={document}
              onAskAnswered={onAskAnswered}
              user={user}
            />
          </div>
        ) : null}
      </>,
      document
    );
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
