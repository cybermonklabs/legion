/**
 * The early form of a question written as a decision block, which the reading column draws at its
 * press before its document places it (`DocumentPane`): the reads it draws from and whether an
 * answer of theirs is superseded, the form itself, a malformed block's own content, a retired
 * document's current text, and the decision's footers and the elements each is drawn into.
 */

import type { BlockReadiness } from "@legion/contracts/dispatch-api-v2";
import {
  type DocumentJSON,
  drawDisplayTree,
  findBlockHost,
  type ProseMirrorNode,
} from "@legion/proof-editor/display";
import { hashKey, type QueryKey, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type Dispatch,
  type ReactNode,
  type SetStateAction,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { createPortal } from "react-dom";

import { api } from "../../api/client";
import { askThreadQuery } from "../../api/queries";
import { owesRefresh, subscribeHeardRefreshes } from "../../api/query-refresh";
import type { Ask, AskRead, AskWithTrees } from "../../api/types";
import { InboxOpenPaintScope, useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
import { INBOX_OPEN_BODY_ATTRIBUTE } from "../../lib/timing-contract";
import { dangerText } from "../../theme/shell-classes";
import {
  type AskBlockFooterHost,
  type PlacedAskBlock,
  samePlacedBlock,
} from "../doc/ask-block-footer";
import { askBlockFacts, servedAskOfBlock } from "../doc/typed-block-drawing";
import { tagHolders } from "../refs/MarkdownBody";
import { loadedEngine } from "../refs/markdown-engine";
import type { DocumentOwner as ProjectDocument } from "../refs/routes";
import { hasPendingAskThreadInvalidation } from "./ask-thread-freshness";
import { decisionReadinessQuery, readinessNode, retirementOf } from "./decision-readiness";
import { footerReleases, moveThreadHost, ThreadHost } from "./early-thread";
import type { InboxOpenTiming } from "./inbox-open-timing";
import { blockElement, sectionHeadingId } from "./pane-geometry";

/** A question written as a decision block: drawn at its press from the block's readiness
 *  (`decisionReadinessQuery`), and its footer moved into the block once the editor draws it. */
export interface PaneDecision {
  readonly ask: Ask & Pick<AskWithTrees, "question_tree">;
  /** The Inbox's own read of the ask's thread, which the card under the block is seeded from;
   *  undefined where the column's own read of it already holds it. */
  readonly initialThread: AskRead | undefined;
  /** The open this question's press timed, whose result the early form is once its readiness is
   *  in; undefined where the row's own flow watches for the result. */
  readonly open: InboxOpenTiming | undefined;
  /** The project document holding the block, for an ask on no issue. */
  readonly owner: ProjectDocument | undefined;
}

/** What the early form of a decision draws from, once every fact it needs has answered; `ended`
 *  where one never will, which leaves the question to the column's path with no early form, and
 *  `unreadable` where its document is authoritatively retired but the facts its actions need could
 *  not be read. */
type EarlyDecision =
  | { readonly kind: "ended" }
  | { readonly kind: "unreadable" }
  | { readonly kind: "waiting" }
  | ({ readonly kind: "ready"; readonly retired: boolean } & PlacedAskBlock);

function earlyDecisionOf(
  readiness: BlockReadiness | undefined,
  failed: boolean,
  /** Whether the document's present read says it is retired, read only once the readiness read
   *  failed; undefined until it answers. */
  retiredOnFailure: boolean | undefined,
  ownerRead: boolean,
  isClosed: boolean,
  { ask, artifactId, blockId }: { ask: Ask; artifactId: string; blockId: string }
): EarlyDecision {
  if (readiness === undefined) {
    if (!failed || retiredOnFailure === undefined) return { kind: "waiting" };
    return { kind: retiredOnFailure ? "unreadable" : "ended" };
  }
  // A retired document's room is refused, and the projection gives the disposition apart from
  // retirement. Any other refusal takes the column's path, as the base does; a retired one whose
  // block or disposition could not be read grants nothing and completes nothing.
  const retirement = retirementOf(readiness);
  if (readiness.admission.state === "refused" && retirement === undefined) return { kind: "ended" };
  const node = readinessNode(readiness);
  if (node === undefined) return { kind: retirement === undefined ? "ended" : "unreadable" };
  if (retirement === "unknown") return { kind: "unreadable" };
  if (!ownerRead) return { kind: "waiting" };
  const served = servedAskOfBlock(
    [ask],
    { asks: readiness.ask === null ? [] : [readiness.ask], markdown: "" },
    artifactId,
    blockId
  );
  return {
    facts: askBlockFacts(node, served),
    kind: "ready",
    readOnly: isClosed || (retirement ?? readiness.admission.state) === "read_only",
    retired: retirement !== undefined,
    rowResolution: isClosed,
  };
}

/**
 * Whether the answer the query `queryKey` names holds was composed before a change an event
 * reported. An event's refresh marks the reads it can change stale and records the read it owes
 * them (`refreshQueries`, `owesRefresh`), and the debt holds from the event's arrival, before the
 * feed's batch hands the refresh over (`hearRefresh`, read with `heard`). An answer is superseded
 * while it is marked or owed, whenever it was read: a read already out when the event came lands
 * composed before it, and its success clears the mark but not the debt. It stays superseded until
 * a read begun after the event lands - the one owed, or the column's own -, whose answer settles
 * the event's debt; a read that fails leaves the query marked (TanStack marks a failed fetch
 * invalidated).
 */
function useSupersededAnswer(queryKey: QueryKey): boolean {
  const client = useQueryClient();
  const hash = hashKey(queryKey);
  const store = useMemo(() => {
    const cache = client.getQueryCache();
    return {
      read: () => {
        const query = cache.get(hash);
        if (query?.state.data === undefined) return false;
        return query.state.isInvalidated || owesRefresh(client, query, true);
      },
      subscribe: (changed: () => void) => {
        const stopHearing = subscribeHeardRefreshes(client, changed);
        const stopWatching = cache.subscribe((event) => {
          if (event.type === "updated" && event.query.queryHash === hash) changed();
        });
        return () => {
          stopHearing();
          stopWatching();
        };
      },
    };
  }, [client, hash]);
  return useSyncExternalStore(store.subscribe, store.read);
}

/** A decision block's own content - its paragraphs and lists - drawn read-only by proof-editor's
 *  display entry as the editor draws the block's content, with none of the block's chrome. Inside
 *  an Inbox result each text holder is built tagged with the body's identifier, as the Markdown
 *  painter builds its own (`tagHolders`), and built again for a new one. */
export function BlockContent({ node }: { node: ProseMirrorNode }): ReactNode {
  const identifier = useInboxOpenElementTiming();
  const root = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const element = root.current;
    const engine = loadedEngine();
    if (element === null || engine === undefined) return;
    const drawn = drawDisplayTree(engine.schema.topNodeType.create(null, node), {
      schema: engine.schema,
      serializer: engine.serializer,
    });
    const blocks = [...(drawn.querySelector("[data-proof-block-content]")?.childNodes ?? [])];
    for (const block of blocks) tagHolders(block, identifier);
    element.replaceChildren(...blocks);
  }, [identifier, node]);
  return (
    <div
      className="dispatch-markdown mt-2"
      ref={root}
      {...{ [INBOX_OPEN_BODY_ATTRIBUTE]: identifier === undefined ? undefined : "" }}
    />
  );
}

/** How a block of the retired text waits for the view: `waitForView`. */
const WAITING_STYLE = {
  "contain-intrinsic-block-size": "auto 1lh",
  "content-visibility": "auto",
  "overflow-clip-margin": "8px",
} as const;

function stopWaiting(block: HTMLElement): void {
  for (const property of Object.keys(WAITING_STYLE)) block.style.removeProperty(property);
  block.removeEventListener("contentvisibilityautostatechange", stopWaitingOnceDrawn);
}

/** A waiting block's listener, which takes it out of waiting the first time the browser draws it
 *  (`waitForView`). */
function stopWaitingOnceDrawn(event: Event): void {
  const drawn = (event as Event & { readonly skipped?: boolean }).skipped === false;
  if (drawn && event.currentTarget instanceof HTMLElement) stopWaiting(event.currentTarget);
}

/**
 * Leaves the blocks of `root`, the retired text, that the open does not show out of layout until
 * they near the view (`content-visibility: auto`), so a long text's open lays out the decision's
 * section and four screens either side of it: every block more than four screens past the one
 * holding `block`, and every block more than four screens above the section's heading, waits.
 *
 * The browser lays a waiting block out once it stands within a margin of the view, a screen and a
 * half in Chromium, at its own height. The column opens at most a screen from the section (a kept
 * turn, or a card brought into view), so four screens laid out either side keep every waiting block
 * outside that margin in the open's first frame, which lays out nothing more. Nothing of the
 * section waits: the column's placement measures its heading and the block, and the section bar
 * stands at the heading's place in the column's content and follows a move of it a frame later, so
 * a waiting block above the heading that the reader's scroll brings into layout moves the heading
 * only while it stands more than a screen below the view. Without a heading the column opens at
 * the text's start, so nothing above the block waits.
 *
 * A waiting block stands at one line's height, no taller than any block that holds a line of text,
 * so one that comes into layout as the reader scrolls down grows and pulls no block the browser
 * judged far from view into it unpainted; only a block shorter than a line, such as a rule,
 * shrinks then, by less than a line. The containment that waiting brings stays on a block while it
 * is drawn, and would clip what it paints to its box, a long unbroken word past the column's edge
 * among it, and keep its overflow out of the column's scroll. So a block stops waiting the first
 * time the browser draws it, which is while it nears the view, and from then draws as it would
 * have. That containment kept its children's margins from collapsing through its edges, so a block
 * whose first or last child carries one, a list or a quote, can lose up to that margin as it stops,
 * and what stands under it moves up by as much. Its clip edge stands clear of its box for a frame
 * drawn before that, so a focus ring round a link that starts a line is not cut. A block holding
 * preformatted text, whose lines do not wrap, never waits, so its lines widen the column's scroll
 * from the first frame.
 */
function waitForView(root: HTMLElement, block: HTMLElement, blockId: string): void {
  const topLevel = (element: HTMLElement): HTMLElement => {
    let top = element;
    while (top.parentElement !== null && top.parentElement !== root) top = top.parentElement;
    return top;
  };
  /** Every block from `from` on, nearest first, set waiting, but one holding preformatted text. */
  const waiting = (from: Element | null, step: (each: Element) => Element | null) => {
    const blocks: HTMLElement[] = [];
    for (let each = from; each !== null; each = step(each)) {
      if (
        each instanceof HTMLElement &&
        !each.matches("pre") &&
        each.querySelector("pre") === null
      ) {
        for (const [property, value] of Object.entries(WAITING_STYLE)) {
          each.style.setProperty(property, value);
        }
        each.addEventListener("contentvisibilityautostatechange", stopWaitingOnceDrawn);
        blocks.push(each);
      }
    }
    return blocks;
  };
  const placed = topLevel(block);
  const headingId = sectionHeadingId(root, blockId);
  const heading = headingId === undefined ? null : blockElement(root, headingId);
  const sides = [
    {
      blocks: waiting(placed.nextElementSibling, (each) => each.nextElementSibling),
      near: 0,
      span: (last: HTMLElement) =>
        last.getBoundingClientRect().bottom - placed.getBoundingClientRect().bottom,
    },
  ];
  if (heading !== null) {
    sides.push({
      blocks: waiting(
        topLevel(heading).previousElementSibling,
        (each) => each.previousElementSibling
      ),
      near: 0,
      span: (last: HTMLElement) =>
        heading.getBoundingClientRect().top - last.getBoundingClientRect().top,
    });
  }
  // Each round lets twice as many blocks out as the last on each side still short of its four
  // screens, and reads every side after writing every side, so a round lays the text out once.
  const room = 4 * window.innerHeight;
  for (let batch = 4, open = sides; open.length > 0; batch *= 2) {
    for (const side of open) {
      const end = Math.min(side.blocks.length, side.near + batch);
      for (const each of side.blocks.slice(side.near, end)) stopWaiting(each);
      side.near = end;
    }
    open = open.filter(
      (side) => side.near < side.blocks.length && side.span(side.blocks[side.near - 1]) < room
    );
  }
}

/**
 * A retired document's current text, which no live room opens: drawn read-only by proof-editor's
 * display entry, with no editor or collaboration, from the text read's display tree and its block
 * reading. The selected decision's header is drawn into its block's header slot and its footer's
 * element moved into the footer slot, so what the reader holds in it stays. Its row of the
 * reading list is `inbox-retired-document` (`DISPATCH_READING_SURFACES`): the display draws the
 * tree as the editor does, so the renderer has no mount here.
 */
export function RetiredContext({
  artifactId,
  blockId,
  holdQuestion,
  hold,
  item,
}: {
  artifactId: string;
  blockId: string;
  /** Takes the decision's header and question, drawn once by the pane, into the block. */
  holdQuestion: (target: HTMLElement) => (() => void) | undefined;
  hold: (target: HTMLElement) => (() => void) | undefined;
  item: string;
}): ReactNode {
  const text = useQuery({
    queryFn: () => api.getArtifactTextWithBlocks(artifactId),
    queryKey: ["artifact", artifactId, "text", "blocks"],
  });
  const root = useRef<HTMLDivElement>(null);
  const [slots, setSlots] = useState<
    | { readonly footer: HTMLElement; readonly header: HTMLElement }
    | "missing"
    | "undrawable"
    | undefined
  >(undefined);
  useLayoutEffect(() => {
    const element = root.current;
    const engine = loadedEngine();
    const answer = text.data;
    if (element === null || engine === undefined || answer === undefined) return;
    const tree = answer.markdown_tree as DocumentJSON | undefined;
    let drawn: DocumentFragment | undefined;
    try {
      drawn =
        tree === undefined
          ? undefined
          : drawDisplayTree(tree, {
              blockIds: answer.blocks?.map((block) => block.id),
              schema: engine.schema,
              serializer: engine.serializer,
            });
    } catch {
      // A tree holding what this build's schema lacks draws nothing, and the question stays.
      element.replaceChildren();
      setSlots("undrawable");
      return;
    }
    element.replaceChildren(...(drawn === undefined ? [] : [drawn]));
    const block = findBlockHost(element, blockId);
    const headerSlot = block?.querySelector<HTMLElement>("[data-dispatch-ask-header]") ?? null;
    const footerSlot = block?.querySelector<HTMLElement>("[data-dispatch-ask-footer]") ?? null;
    if (block === null || headerSlot === null || footerSlot === null) {
      setSlots("missing");
      return;
    }
    block.setAttribute("data-inbox-decision", item);
    // The pane's own question stands in the header slot, so the block's source copy of it hides.
    block.querySelector<HTMLElement>("[data-proof-block-content]")?.setAttribute("hidden", "");
    waitForView(element, block, blockId);
    setSlots({ footer: footerSlot, header: headerSlot });
  }, [blockId, item, text.data]);
  return (
    <div data-inbox-retired-context="">
      {text.isError || slots === "undrawable" ? (
        <p className={`mt-2 text-sm ${dangerText}`}>
          The document's current text could not be read.
        </p>
      ) : null}
      {slots === "missing" ? (
        <p className={`mt-2 text-sm ${dangerText}`}>
          The document's current text holds no such question.
        </p>
      ) : null}
      <div className="dispatch-markdown mt-3" ref={root} />
      {typeof slots === "object"
        ? createPortal(<ThreadHost hold={holdQuestion} />, slots.header)
        : null}
      {typeof slots === "object" ? createPortal(<ThreadHost hold={hold} />, slots.footer) : null}
    </div>
  );
}

/** A decision's footer element, which the pane draws the decision's footer into through a portal
 *  of its own (`DecisionFooterPortal`): alone in the early form, then in its block's footer slot,
 *  where it stays once the block has received it. */
export interface DecisionFooter {
  readonly blockId: string;
  readonly element: HTMLElement;
  /** What the block draws in place of its own footer while its decision is not the selected one:
   *  it holds the element in its slot and hands over the footer it would draw itself. */
  readonly host: AskBlockFooterHost;
  /** The footer the block last handed over. */
  readonly own: () => ReactNode;
  readonly report: (own: ReactNode) => void;
  readonly subscribe: (listener: () => void) => () => void;
}

/** A decision's footer element, released once it leaves its block: once the block goes from the
 *  document while another decision is selected, or once another ask's footer takes its place in
 *  the block, so the footers kept are those the document's blocks hold. */
export function createDecisionFooter(
  askId: string,
  blockId: string,
  release: (askId: string, footer: DecisionFooter) => void
): DecisionFooter {
  const element = window.document.createElement("div");
  const listeners = new Set<() => void>();
  let own: ReactNode;
  const report = (next: ReactNode) => {
    own = next;
    for (const listener of listeners) listener();
  };
  // A block the editor draws again takes the element into its new slot in the same commit, so
  // only an element left out of the page has lost its block.
  const hold = (target: HTMLElement) => {
    moveThreadHost(element, target);
    return () =>
      queueMicrotask(() => {
        if (!element.isConnected) release(askId, footer);
      });
  };
  const footer: DecisionFooter = {
    blockId,
    element,
    host: { host: <ThreadHost hold={hold} />, onPlaced: (_block, next) => report(next) },
    own: () => own,
    report,
    subscribe: (listener) => {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
  };
  footerReleases.set(element, () => release(askId, footer));
  return footer;
}

/** One decision's footer in its element: the selected decision's as the pane draws it, and any
 *  other's as its block would draw it itself. Both are one tree, so a change of selection mounts
 *  none of it again, and only the selected one carries the open's scope and mark. */
export function DecisionFooterPortal({
  footer,
  selected,
}: {
  footer: DecisionFooter;
  /** The selected decision, and its footer as the pane draws it where the pane can yet. */
  selected: { readonly drawn: ReactNode; readonly item: string } | undefined;
}): ReactNode {
  const own = useSyncExternalStore(footer.subscribe, footer.own);
  return createPortal(
    <InboxOpenPaintScope threadId={selected?.item}>
      <div data-inbox-decision-footer={selected?.item}>{selected?.drawn ?? own}</div>
    </InboxOpenPaintScope>,
    footer.element
  );
}

/** The footers the blocks of the built document received, by ask id, and that document. */
interface KeptFooters {
  readonly artifactId: string | undefined;
  readonly footers: ReadonlyMap<string, DecisionFooter>;
}

/** The block the selected decision's footer was last placed in, and that decision. */
interface PlacedFooterBlock {
  readonly block: PlacedAskBlock;
  readonly item: string;
}

/** The decision's footers as the pane keeps them (`useDecisionFooters`). */
export interface DecisionFooters {
  /** The selected decision's footer: the one its block holds, or else its early one. */
  readonly currentFooter: DecisionFooter | undefined;
  readonly kept: KeptFooters;
  /** The selected decision's footer its block holds. */
  readonly keptFooter: DecisionFooter | undefined;
  readonly placedBlock: PlacedFooterBlock | undefined;
  readonly setKept: Dispatch<SetStateAction<KeptFooters>>;
  readonly setPlacedBlock: Dispatch<SetStateAction<PlacedFooterBlock | undefined>>;
}

/** The decision's footers as the pane keeps them: the selected decision's footer until its block
 *  receives it, made for each item it is not yet kept for, the footers the blocks of the built
 *  document received, and the block the selected decision's footer was last placed in. */
export function useDecisionFooters(
  decision: PaneDecision | undefined,
  item: string,
  blockId: string
): DecisionFooters {
  const [placedBlock, setPlacedBlock] = useState<PlacedFooterBlock | undefined>(undefined);
  // The selected decision's footer until its block receives it, and the footers the blocks of the
  // built document received, by ask id, which go with their blocks or with the document.
  const [earlyFooter, setEarlyFooter] = useState<
    { readonly footer: DecisionFooter; readonly item: string } | undefined
  >(undefined);
  const [kept, setKept] = useState<KeptFooters>({ artifactId: undefined, footers: new Map() });
  const releaseFooter = useCallback((askId: string, footer: DecisionFooter) => {
    setKept((current) => {
      if (current.footers.get(askId) !== footer) return current;
      const footers = new Map(current.footers);
      footers.delete(askId);
      return { artifactId: current.artifactId, footers };
    });
  }, []);
  const keptFooter = decision === undefined ? undefined : kept.footers.get(item);
  if (decision !== undefined && keptFooter === undefined && earlyFooter?.item !== item) {
    setEarlyFooter({ footer: createDecisionFooter(item, blockId, releaseFooter), item });
  }
  const currentFooter =
    decision === undefined
      ? undefined
      : (keptFooter ?? (earlyFooter?.item === item ? earlyFooter.footer : undefined));
  return { currentFooter, kept, keptFooter, placedBlock, setKept, setPlacedBlock };
}

/** The decision's early reads (`useEarlyDecisionReads`): its block's readiness and the ask its
 *  early form draws, each held back while an event has superseded its answer and the item's early
 *  form has not drawn on this visit (`formUndrawn`), and read again then unless the block drew
 *  its own card first (`blockDrewFirst`). */
export function useEarlyDecisionReads({
  artifactId,
  blockDrewFirst,
  blockId,
  decision,
  formUndrawn,
  item,
}: {
  artifactId: string;
  blockDrewFirst: boolean;
  blockId: string;
  decision: PaneDecision | undefined;
  formUndrawn: boolean;
  item: string;
}) {
  const readiness = useQuery({
    ...decisionReadinessQuery(artifactId, blockId),
    enabled: decision !== undefined,
  });
  // The ask as the Inbox's own read of its thread holds it, which the card's answer and reply
  // writes update, over the row it was opened from: older data never replaces an early answer.
  // The key is shared, so this observer keeps the read's own function and sends it only for an
  // early form that waits on its newer answer (below): a `skipToken` here would replace the
  // function every other reader's refresh runs.
  const askThread = useQuery({
    ...askThreadQuery(decision?.ask.id ?? item),
    enabled: false,
    initialData: decision?.initialThread,
  });
  const decisionAsk = decision === undefined ? undefined : (askThread.data?.ask ?? decision.ask);
  // The early form draws the block's facts from its readiness and the ask's record from that read
  // of the ask, and an event can change either. An answer of either composed before such a change
  // is read again: until the item's early form has drawn on this visit, the column takes the
  // decision as still out, so no footer is chosen and no result is completed from facts already
  // gone. A form already drawn stays until the newer answer lands. An ask event that came while
  // the Inbox's list read was out, before the ask's thread was cached, marked nothing on it but
  // the feed's record (`hasPendingAskThreadInvalidation`), so the ask seeded from that list counts
  // as superseded until a read of it lands on this visit. An ask whose read failed on this visit
  // holds nothing, since no newer answer of it is coming, and the form cannot be stranded; one
  // that failed on an earlier visit is read again. The observer's key is the item's, so the reads
  // since it moved to the ask (`isFetchedAfterMount`) are this visit's.
  const readinessSuperseded = useSupersededAnswer(
    decisionReadinessQuery(artifactId, blockId).queryKey
  );
  const askSuperseded = useSupersededAnswer(askThreadQuery(decision?.ask.id ?? item).queryKey);
  const queryClient = useQueryClient();
  const askPending =
    decision !== undefined &&
    !askThread.isFetchedAfterMount &&
    hasPendingAskThreadInvalidation(queryClient, decision.ask);
  const readinessHeld = formUndrawn && readinessSuperseded;
  const askHeld =
    formUndrawn &&
    (askSuperseded || askPending) &&
    !(askThread.isError && askThread.isFetchedAfterMount);
  const readinessAnswer = readinessHeld || askHeld ? undefined : readiness.data;
  // An early form waiting on a newer answer reads it itself, at once, rather than when the second
  // the scheduler holds its own read to ends: a read begun after the change settles the change's
  // debt as it lands (`owesRefresh`). Each read is sent only while its own answer is superseded: a
  // current one would land no newer, and the form, still waiting on the other, would send it
  // again as each landed. Not once the readiness read has failed, which ends the early stage
  // instead, nor where the block drew its own card first.
  const readsAgain =
    readinessHeld &&
    readiness.data !== undefined &&
    !readiness.isError &&
    readiness.fetchStatus === "idle" &&
    !blockDrewFirst;
  const { refetch } = readiness;
  useEffect(() => {
    if (readsAgain) void refetch({ cancelRefetch: false });
  }, [readsAgain, refetch]);
  const asksAgain =
    askHeld && askThread.data !== undefined && askThread.fetchStatus === "idle" && !blockDrewFirst;
  const { refetch: readAskAgain } = askThread;
  useEffect(() => {
    if (asksAgain) void readAskAgain({ cancelRefetch: false });
  }, [asksAgain, readAskAgain]);
  // A retired document whose disposition and block the readiness gives is drawn with no room,
  // so nothing it draws waits for the settle that keeps a held key from opening rooms.
  const roomFree =
    decision !== undefined &&
    readinessAnswer !== undefined &&
    (retirementOf(readinessAnswer) === "writable" ||
      retirementOf(readinessAnswer) === "read_only") &&
    readinessNode(readinessAnswer) !== undefined;
  return { decisionAsk, readiness, readinessAnswer, roomFree };
}

/** The decision's early form, from its reads and its owner's closed state (`earlyDecisionOf`). */
export function useEarlyForm({
  artifactId,
  ask,
  blockId,
  decided,
  isClosed,
  ownerRead,
  readinessAnswer,
  readinessFailed,
}: {
  artifactId: string;
  ask: Ask | undefined;
  blockId: string;
  decided: boolean;
  isClosed: boolean;
  ownerRead: boolean;
  readinessAnswer: BlockReadiness | undefined;
  readinessFailed: boolean;
}): EarlyDecision | undefined {
  // Where the readiness read fails, the document's present read says whether it is retired: the
  // server's own fact, with no room. A refusal of that read says nothing of retirement.
  const retirementRead = useQuery({
    enabled: decided && readinessFailed,
    queryFn: ({ signal }) => api.artifactRetired(artifactId, signal),
    queryKey: ["artifact", artifactId, "retired"],
  });
  const retiredOnFailure = !readinessFailed
    ? undefined
    : retirementRead.isSuccess
      ? retirementRead.data
      : retirementRead.isError
        ? false
        : undefined;
  return ask === undefined
    ? undefined
    : earlyDecisionOf(readinessAnswer, readinessFailed, retiredOnFailure, ownerRead, isClosed, {
        artifactId,
        ask,
        blockId,
      });
}

/** The selected decision's footer as its block takes it (`AskBlockFooterHost.onPlaced`). */
export function useFooterOnPlaced(footers: DecisionFooters, item: string) {
  const { currentFooter, setKept, setPlacedBlock } = footers;
  // The selected decision's block tells what it reads, and hands over the footer it would draw
  // itself, which the footer draws once another item is selected; the block has then received
  // the footer, which stays its block's.
  const onPlaced = useMemo(
    () =>
      currentFooter === undefined
        ? undefined
        : (block: PlacedAskBlock, own: ReactNode) => {
            currentFooter.report(own);
            setPlacedBlock((current) =>
              current?.item === item && samePlacedBlock(current.block, block)
                ? current
                : { block, item }
            );
            setKept((current) =>
              current.footers.get(item) === currentFooter
                ? current
                : {
                    artifactId: current.artifactId,
                    footers: new Map(current.footers).set(item, currentFooter),
                  }
            );
          },
    [currentFooter, item, setKept, setPlacedBlock]
  );
  return onPlaced;
}
