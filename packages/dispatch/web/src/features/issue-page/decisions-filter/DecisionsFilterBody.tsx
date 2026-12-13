import {
  type FocusEvent,
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { useNavigate } from "react-router-dom";

import type { Artifact, IssueDetails } from "../../../api/types";
import { abortOnReaderAct, focusForFollowing } from "../../../components/reader-acts";
import { useLeavingWatch } from "../../../hooks/useFocusHandOff";
import { textMutedOnCanvas } from "../../../theme/classes";
import { pageInkText, pageQuietText } from "../../../theme/shell-classes";
import { useCachedAgentText } from "../../refs/AgentName";
import {
  PublishedReferenceNames,
  type PublishedReferences,
  useKnownReferences,
} from "../../refs/reference-names";
import { parseNodeReference } from "../../refs/routes";
import { chipName } from "../first-line";
import { useSetFocusedNode } from "../focused-node";
import { focusedNodeOf, type OutlineRequest, useReleaseFocus } from "../IssueTree";
import { documentOfNode } from "../issue-artifacts";
import type { TreeNode } from "../issue-tree";
import type { OutlineSource } from "../outline/outline-source";
import type { OutlineReads } from "../outline-reads";
import { useTakeOutlineRequest } from "../outline-request";
import { threadMarks } from "../outline-thread-read";
import { useOutlineWriter } from "../outline-writer";
import { authorText, KEY_REPORTS, pageChrome } from "../page-structure";
import {
  ANSWER_LINES,
  CONTROL_LABELS,
  DECISIONS_WORDS,
  isReader,
  PRESET_NAMES,
  STATE_LINES,
} from "../page-words";
import { usePressFocus } from "../press-focus";
import { FailedReadLine } from "../slots/failed-read-line";
import { ShowNext } from "../threads/ShowNext";
import { FAILED_READ_RETRY } from "../tree-focus";
import type { DrawnRow } from "../tree-fold";
import { nodesInOrder, rowKeyOf } from "../tree-keys";
import { useTreeKeymap } from "../useTreeKeymap";
import { DecisionsRow } from "./DecisionsRow";
import { useDecisionsEntries } from "./decisions-entries";
import { DECISIONS_PAGE_SIZE, decisionsWindow, entryIsWaiting } from "./decisions-items";
import {
  conversationPath,
  DECISIONS_PART_ORDER,
  type DecisionsEntry,
  type DecisionsPart,
  type NamedEntry,
} from "./decisions-parts";
import { entryStanding } from "./entry-standing";

/** All five parts share one paging and focus rule. */
const HEADED = [
  "open_questions",
  "review",
  "yours",
  "others",
  "agents",
] as const satisfies readonly DecisionsPart[];

/** What a key that folds, zooms or opens a branch does here, where the list holds none. */
const NOTHING = (): void => {};

/** Whole shared entries in the five Decisions parts. Each part reveals twenty more at a press,
 * keeps its exact remaining count, and focuses its first new entry. The canonical source
 * replaces legacy Decisions reads; grouping, marks and review counts come from read fields. */
export function DecisionsFilterBody({
  addressActs,
  artifacts,
  emptyLine,
  holdsEscape,
  isClosed,
  issue,
  namesLine,
  onRevealDrawn,
  published,
  reader,
  request,
  reveal,
  root,
  view,
  source,
}: {
  /** The following's reader-act watch for its landing; see `components/focus-place.ts`'s module doc. */
  addressActs?: RefObject<AbortController | undefined>;
  /** Each artifact of the issue by its slug, which is how a decision names the document a Keep
   *  is written against (`issue-artifacts.ts`). */
  artifacts: ReadonlyMap<string, Artifact>;
  /** What the page says where the issue holds no ask and no decision the filter draws, once
   *  the reads that say which asks and decisions there are hold their answers. */
  emptyLine: string;
  /** Whether the page takes Escape from a row before the list is left: a filter by words to
   *  clear or a view to turn off comes first in the key table's order
   *  (`slots/view-decisions.tsx`). */
  holdsEscape: boolean;
  /** Whether the issue is closed, which Keep and Change are refused on. */
  isClosed: boolean;
  issue: IssueDetails;
  /** The names' line while the page's names reads stand failed (`outline-reads.ts`'s
   *  `useOutlineReads`), the outline's own: its words and a Retry that asks those reads again, and
   *  none while they do not stand failed. Every reference the rows draw waits on those names
   *  (`published`), so while they stand failed each is drawn as its address; the line says why.
   *  The body draws it over the list after the lines of its own reads, as the outline draws it
   *  after the lines of the reads its rows come from. */
  namesLine: OutlineReads["names"];
  /** Told whether the list draws the node the address names (`reveal`), where the page draws
   *  the outline in the view's place if it does not (`slots/view-decisions.tsx`): given only
   *  while every read the tree is built from holds its answer. The body tells it as soon as it
   *  can say, and again each time what it draws changes; the stage acts on the first of these
   *  for each following of an address that names a node beside the view (`slots/stage.tsx`). */
  onRevealDrawn?: (drawn: boolean) => void;
  /** What the page publishes of its one batched names read (`useIssueTree.ts`'s `published`),
   *  which the body hands every row it draws in the render that draws it
   *  (`PublishedReferenceNames`), as the outline does (`IssueTree`'s `published`): a reference
   *  the page is asking for waits on the page's answer from a row's first render, rather than
   *  being read again by the row (R8). */
  published: PublishedReferences;
  /** Who is reading, whose entries stand in Your decisions rather than Decided by others. */
  reader: string | undefined;
  /** What the page last asked of the outline: go to a node, which the Contents pane's list
   *  asks (`outline-request.tsx`). Each ask is acted on once. */
  request?: OutlineRequest;
  /** The node the address names, which takes the focus once per address (R19): its own row, or
   *  for a write-up of an answered question - a `reading` node under it - which is no row here,
   *  the row of the question it answers, where the list draws one. Undefined where the address
   *  names no node or the tree holds none it names. */
  reveal?: string;
  /** The whole tree, which holds each ask and each decision and each statement a tie names. */
  root: TreeNode;
  /** The tree as the Decisions filter leaves it (`presetView`). */
  view: TreeNode;
  source?: OutlineSource;
}): ReactNode {
  const navigate = useNavigate();
  const { failures, parts, readsHeld, retry, retrying, unreadable, writeUps } = useDecisionsEntries(
    { issue, reader, root, view, source }
  );
  // The page's one rule for naming a person (`AgentText.author`), which the panel's facts of the
  // focused row name its keeper by: a name, never an id (R9, R22).
  const agentText = useCachedAgentText();
  // Where each thread of the issue is marked read in the reader's Inbox: its newest write's row.
  const threads = useMemo(() => threadMarks(root), [root]);
  // The name each statement takes on a decision's "informs" line, as every chip of the page
  // names a block (`chipName`), so a statement reads here as the outline's chip for it reads: by
  // the line the names store projects beside its name from the reading the page published for
  // it, its first block that holds words (`KnownReferences.lines`), cut to a chip's room, which
  // each row draws as it is. One the store holds no line for yet is named by nothing until it
  // does, as a chip draws nothing until its name comes. A statement drawn under two parents is
  // one node, so its first placement in the page's reading order names it.
  const { lines } = useKnownReferences();
  const statementNames = useMemo<ReadonlyMap<string, string>>(() => {
    const names = new Map<string, string>();
    if (source !== undefined) {
      for (const node of source.nodes.values()) {
        if (node.supertag === "requirement" || node.supertag === "criterion")
          names.set(node.id, node.text);
      }
      return names;
    }
    for (const node of nodesInOrder(root)) {
      const reference = node.type === "requirement" ? node.reference : undefined;
      if (reference === undefined || names.has(node.id)) continue;
      const line = lines.get(reference);
      if (line !== undefined) names.set(node.id, chipName(parseNodeReference(reference), line));
    }
    return names;
  }, [lines, root, source]);
  const setFocusedNode = useSetFocusedNode();
  const writer = useOutlineWriter();
  const body = useRef<HTMLElement | null>(null);
  const tree = useRef<HTMLDivElement | null>(null);
  const headings = useId();

  const [focused, setFocused] = useState<string | undefined>(undefined);
  // Where the list's one tab stop rests, which outlives the focus leaving it (R9).
  const [stop, setStop] = useState<string | undefined>(undefined);
  const [pinned, setPinned] = useState<ReadonlySet<string>>(() => new Set());
  const [shown, setShown] = useState<Partial<Record<DecisionsPart, number>>>({});
  // The node a key or the page is taking the reader to, once its row is drawn.
  const [wanted, setWanted] = useState<{ id: string; mayFocus?: () => boolean }>();
  // A key with no destination reports on its row, or on the list's tab stop.
  const [report, setReport] = useState<{ readonly line: string; readonly row?: string }>();
  const reportHere = useCallback((line: string) => {
    const said = line === KEY_REPORTS.whole_tree ? ANSWER_LINES.no_level_above : line;
    const row = document.activeElement?.closest<HTMLElement>("[data-node-row]")?.dataset.nodeId;
    setReport(said === "" ? undefined : { line: said, ...(row === undefined ? {} : { row }) });
  }, []);

  const drawn = useMemo<readonly (DecisionsEntry | NamedEntry)[]>(
    () => [
      ...parts.named,
      ...HEADED.flatMap(
        (part) => decisionsWindow<DecisionsEntry>(parts[part], shown[part]).entries
      ),
    ],
    [parts, shown]
  );
  // All five parts share one outline level and one keyboard order.
  const rows = useMemo<DrawnRow[]>(() => {
    const trail = [view.id];
    return drawn.map((entry) => ({ kind: "node", level: 1, node: entry.node, trail }));
  }, [drawn, view.id]);

  // Only a confirmed review after this row's press advances to its review neighbour.
  const ownReview = useLeavingWatch<{ readonly nodeId: string }>();
  const takeFocus = useCallback(
    (entry: DecisionsEntry | NamedEntry) => {
      const node = entry.node;
      setFocused(node.id);
      setStop(node.id);
      if (ownReview.held()?.nodeId !== node.id) ownReview.take();
      // A move to a row is the reader going on from what a key reported.
      setReport((held) => (held?.row === node.id ? held : undefined));
      // The panel's facts of the focused node are the outline's, but for how the node stands,
      // which they say as the row reads it, so the two never differ: an entry the row reads no
      // standing for says none, whatever state its node holds.
      const { state: _nodeState, ...facts } = focusedNodeOf(node);
      const state = entryStanding(entry, agentText.author)?.words;
      setFocusedNode(state === undefined ? facts : { ...facts, state });
    },
    [agentText, ownReview, setFocusedNode]
  );
  // Delay pointer-driven focus until the click lands, so focused acts do not move its target.
  const press = usePressFocus<DecisionsEntry | NamedEntry>(
    takeFocus,
    (entry) => rowOf(body.current, entry.node.id)?.contains(document.activeElement) === true
  );
  // The focus leaving the list with no press under way, by Tab or a script, lets go at once of
  // what the row opened, what a key reported and the reader's own review. A press on another
  // control of the page keeps them until that press has ended and its click has landed, or until
  // Escape, so nothing moves under the pointer (`useReleaseFocus`, decision 105 as amended). The
  // panel goes back to the issue's own facts as the focus leaves, unless it went to Details,
  // where a reader reads the node's. No row of the list is edited in place.
  const leave = useCallback(() => {
    setFocused(undefined);
    setReport(undefined);
    ownReview.take();
  }, [ownReview]);
  const releaseFocus = useReleaseFocus({ editing: false, onLeave: leave });
  // A Retry or paging control is inside the list but off every row.
  const clearRowFocus = useCallback(() => {
    leave();
    setFocusedNode(undefined);
  }, [leave, setFocusedNode]);
  const pin = useCallback((id: string) => {
    setPinned((held) => {
      const next = new Set(held);
      if (!next.delete(id)) next.add(id);
      return next;
    });
  }, []);

  // Full membership, including entries beyond each part's current page.
  const partOf = useMemo(() => {
    const parted = new Map<string, DecisionsPart>();
    for (const part of DECISIONS_PART_ORDER) {
      for (const entry of parts[part]) parted.set(entry.node.id, part);
    }
    return parted;
  }, [parts]);
  // Addresses and keyboard moves reveal every preceding page in the target's own part.
  const goTo = useCallback(
    (id: string, mayFocus?: () => boolean) => {
      const part = partOf.get(id);
      if (part !== undefined) {
        const index = parts[part].findIndex((entry) => entry.node.id === id);
        const extent = Math.ceil((index + 1) / DECISIONS_PAGE_SIZE) * DECISIONS_PAGE_SIZE;
        setShown((held) => ({
          ...held,
          [part]: Math.max(held[part] ?? DECISIONS_PAGE_SIZE, extent),
        }));
      }
      setWanted({ id, mayFocus });
    },
    [partOf, parts]
  );
  useEffect(() => {
    if (wanted === undefined) return;
    setWanted(undefined);
    if (wanted.mayFocus?.() === false) return;
    const row = rowOf(body.current, wanted.id);
    if (row !== null) focusForFollowing(addressActs?.current?.signal, row);
  }, [addressActs, wanted]);

  // What the page asked for, each ask acted on once. The page holds what an outline or a view
  // took, so a view drawn again does not act on the last ask twice (`outline-request.tsx`).
  const takeRequest = useTakeOutlineRequest();
  useEffect(() => {
    if (request === undefined || !takeRequest(request)) return;
    if (request.id !== undefined) goTo(request.id);
  }, [goTo, request, takeRequest]);

  const opening = useRef<AbortController | undefined>(undefined);
  useLayoutEffect(() => {
    if (addressActs !== undefined) return;
    const acts = abortOnReaderAct();
    opening.current = acts;
    return () => acts.abort();
  }, [addressActs]);
  // Restated decisions land on their answered question. A later page keeps the original
  // following's permission through the render that reveals it, rather than granting it again.
  const taken = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (reveal === undefined || taken.current === reveal) return;
    const signal = (addressActs ?? opening).current?.signal;
    if (signal?.aborted === true) {
      taken.current = reveal;
      return;
    }
    const restated = writeUps?.get(reveal);
    const entry =
      restated === undefined
        ? drawn.find((each) => each.node.id === reveal)
        : drawn.find((each) => restated.has(each.node.id));
    if (entry === undefined) {
      if (restated === undefined && partOf.has(reveal)) {
        goTo(reveal, () => signal?.aborted !== true);
      }
      return;
    }
    if (entry.node.type === "reading" && writeUps === undefined) return;
    const row = rowOf(body.current, entry.node.id);
    if (row === null) return;
    taken.current = reveal;
    focusForFollowing(signal, row);
  }, [addressActs, drawn, goTo, partOf, reveal, writeUps]);
  // Tell the stage whether this following's address is drawn here. A write-up lands on the
  // answered question; other nodes use their row before the parts or their entry in a part.
  // The stage chooses its fallback before the browser paints.
  useLayoutEffect(() => {
    if (onRevealDrawn === undefined) return;
    if (reveal === undefined) {
      onRevealDrawn(false);
      return;
    }
    const restated = writeUps?.get(reveal);
    if (restated !== undefined) {
      onRevealDrawn(drawn.some((entry) => restated.has(entry.node.id)));
      return;
    }
    onRevealDrawn(true);
  }, [drawn, onRevealDrawn, reveal, writeUps]);

  // Tree focus is an explicit request from the stage or keyboard. All five parts share the
  // same row tab stop.
  const passFocus = useCallback(
    (event: FocusEvent<HTMLDivElement>) => {
      if (event.target !== event.currentTarget) return;
      const row = body.current?.querySelector<HTMLElement>(STOP_ROW);
      if (row != null) focusForFollowing((addressActs ?? opening).current?.signal, row);
    },
    [addressActs]
  );

  // Keep focus on an entry that moves after a read. A confirmed review made on this row
  // advances to its next review neighbour, then its previous neighbour, then its new part.
  const stood = useRef(partOf);
  useLayoutEffect(() => {
    const before = stood.current;
    stood.current = partOf;
    if (focused === undefined) return;
    const was = before.get(focused);
    const now = partOf.get(focused);
    if (was === undefined || was === now) return;
    const active = document.activeElement;
    if (active !== null && active !== document.body && active.isConnected) return;
    const pressed = ownReview.held();
    const pressedHere = was === "review" && pressed?.nodeId === focused;
    const standing: readonly (DecisionsEntry | NamedEntry)[] = now === undefined ? [] : parts[now];
    const entry = standing.find((held) => held.node.id === focused);
    const reviewed =
      pressedHere &&
      entry?.kind === "decision" &&
      (isReader(entry.keptBy, reader) || isReader(entry.change?.by, reader));
    // A live regroup or removal never grants a hand-off. Only this row's confirmed review
    // can spend its still-live press, including when its next neighbour needs another page.
    if (!reviewed || pressed === undefined) {
      ownReview.take();
      return;
    }
    const next = neighbourOf(focused, was, before, partOf) ?? focused;
    const row = rowOf(body.current, next);
    if (row !== null) {
      ownReview.take();
      row.focus();
      return;
    }
    goTo(next, () => ownReview.held() === pressed && ownReview.take() === pressed);
  }, [focused, goTo, ownReview, partOf, parts, reader]);

  // Question and decision keys walk every part, including unrevealed pages, then other nodes.
  const keyOrder = useMemo<TreeNode>(() => {
    const seen = new Set([root.id, view.id]);
    const leaves: TreeNode[] = [];
    const add = (node: TreeNode): void => {
      if (seen.has(node.id)) return;
      seen.add(node.id);
      const checks =
        node.type === "requirement" ? node.children.filter((child) => child.type === "check") : [];
      leaves.push({ ...node, children: checks.map((check) => ({ ...check, children: [] })) });
    };
    for (const part of DECISIONS_PART_ORDER) {
      for (const entry of parts[part]) add(entry.node);
    }
    for (const node of nodesInOrder(root)) add(node);
    return { ...view, children: leaves };
  }, [parts, root, view]);
  // Page to an entry here, or open a node that belongs only to Conversation.
  const goToOrOpen = useCallback(
    (id: string) => {
      if (partOf.has(id)) {
        goTo(id);
        return;
      }
      const node = keyOrder.children.find((leaf) => leaf.id === id);
      const path = node === undefined ? undefined : conversationPath(node);
      if (path !== undefined) navigate(path);
    },
    [goTo, keyOrder, navigate, partOf]
  );

  useTreeKeymap({
    container: body,
    // The view edits no row: Enter opens the node in the conversation (`onEdit`), so no row's
    // caret is ever held for the editing to end.
    editing: false,
    holdsEscape,
    onCycle: NOTHING,
    // Enter on a row goes to its node in the conversation, where the node is edited: this
    // filter draws each entry and edits none (the prototype's `openDecItem`).
    onEdit: (_row, node) => {
      const path = conversationPath(node);
      if (path !== undefined) navigate(path);
    },
    onEditEnd: NOTHING,
    onFold: NOTHING,
    onOpenDeeper: NOTHING,
    // `o` names the row by its key (`rowKeyOf`), the view's id before the node's, and the list
    // pins a row by its node's id, as the row's own control does.
    onPin: (rowKey) => {
      const row = rows.find((each) => rowKeyOf(each) === rowKey);
      if (row?.kind === "node") pin(row.node.id);
    },
    onReport: reportHere,
    onReveal: goToOrOpen,
    onZoom: NOTHING,
    oneNodeAtATime: false,
    readsHeld,
    rows,
    root: keyOrder,
    writer,
    zoom: undefined,
  });

  const first =
    drawn.find((entry) => entry.kind !== "named" && entryIsWaiting(entry))?.node.id ??
    drawn.find((entry) => entry.life !== "overtaken")?.node.id ??
    drawn[0]?.node.id;
  const tabStop =
    stop !== undefined && drawn.some((entry) => entry.node.id === stop) ? stop : first;
  const rowFor = (entry: DecisionsEntry | NamedEntry, part: DecisionsPart): ReactNode => {
    const node = entry.node;
    const id = node.id;
    const place = documentOfNode(id, artifacts);
    const mark = threads.get(id);
    return (
      <DecisionsRow
        body={focused === id || pinned.has(id)}
        {...(place === undefined ? {} : { document: place.artifact })}
        entry={entry}
        focused={focused === id}
        issueKey={issue.key}
        isClosed={isClosed}
        key={id}
        level={1}
        onFocus={() => press.focus(entry)}
        onPin={() => pin(id)}
        // A Keep pressed or a Change sent is the press over: its click has landed, so the row
        // takes the focus at once rather than once the press's end comes, which the write's
        // answer can come before, and the decision would leave the review list from a row the
        // list did not yet hold the reader on.
        onReviewed={() => {
          const row = rowOf(body.current, id);
          if (row !== null) ownReview.start({ nodeId: id }, (into) => row.contains(into));
          takeFocus(entry);
        }}
        pinned={pinned.has(id)}
        reader={reader}
        {...(report !== undefined && (report.row ?? tabStop) === id ? { report: report.line } : {})}
        review={part === "review" && entry.kind !== "named" && entryIsWaiting(entry)}
        statementNames={statementNames}
        tabStop={tabStop === id}
        {...(mark === undefined ? {} : { threadRead: mark })}
      />
    );
  };
  // The lines the body says over the list: each read that says which entries there are and
  // stands refused, the decisions before the questions, then the names' line (`namesLine`), as
  // the outline draws it after the lines of the reads its rows come from (`outline-reads.ts`'s
  // `useOutlineReads`).
  const failedLines = [
    ...unreadable.map((read) => ({
      failure: failures[read],
      key: read,
      message: REFUSED_READ_WORDS[read],
      retry: () => retry(read),
      retrying: retrying.includes(read),
    })),
    ...namesLine,
  ];
  const drawnBody = (
    // One landmark and one tree contain the five parts and every page already revealed.
    <section
      aria-label={PRESET_NAMES.decisions}
      className="mx-auto mt-3.5 mb-[120px] flex w-full max-w-[960px] min-w-0 flex-col max-[761px]:mt-2.5"
      data-decisions-body=""
      onBlur={releaseFocus}
      // Failed-read controls leave row focus without leaving the list.
      onFocus={(event) => {
        if (event.target.matches(FAILED_READ_RETRY)) clearRowFocus();
      }}
      // A press in the list, whose focus a row takes once the press is over (`press`).
      onMouseDown={press.onMouseDown}
      ref={body}
    >
      {/* Each line, as the page's one line for a failed read draws it, in the order above. The
          lines stand over the tree and never in it: a tree holds rows and groups of rows alone.
          A refused read's line stands in place of the entries the read would give: the tree is
          built from the same reads (`useIssueTree.ts`), so a read that holds nothing gives the
          list no entry of its own, and no part is drawn for it. The names place no entry, so
          their line takes none away. Each line's alert is keyed by its read's count of failures,
          so a run that ends with no new refusal, cancelled or paused offline, says nothing
          again. */}
      {failedLines.map((line) => (
        <FailedReadLine
          failure={line.failure}
          key={line.key}
          message={line.message}
          onRetry={line.retry}
          retrying={line.retrying}
        />
      ))}
      {/* Script focus returns to the current tab stop. Pressing a heading must not scroll to it. */}
      <div
        aria-label={CONTROL_LABELS.tree}
        className="flex min-w-0 flex-col"
        onFocus={passFocus}
        onMouseDown={(event) => {
          const target = event.target;
          if (!(target instanceof Element) || target.closest("[data-node-row]") === null)
            event.preventDefault();
        }}
        ref={tree}
        role="tree"
        tabIndex={-1}
      >
        {/* A named non-entry remains before the five parts, outside their counts. */}
        {parts.named.map((entry) => rowFor(entry, "named"))}
        {HEADED.map((part) => {
          const page = decisionsWindow<DecisionsEntry>(parts[part], shown[part]);
          const entries: readonly DecisionsEntry[] = parts[part];
          if (entries.length === 0) return null;
          return (
            // biome-ignore lint/a11y/useSemanticElements: a tree owns only its rows and groups of rows; a fieldset is neither.
            <div
              aria-labelledby={`${headings}-${part}`}
              className="flex min-w-0 flex-col"
              data-decisions-part={part}
              data-decisions-foot={part === "agents" ? "" : undefined}
              key={part}
              role="group"
            >
              {/* Open/review counts exclude overtaken entries; paging still includes them. */}
              <div
                className="mt-[22px] mb-1 flex min-w-0 items-baseline gap-2.5 max-[761px]:mt-[18px]"
                data-decisions-heading=""
              >
                <h2
                  className={`text-xs leading-[18px] font-semibold tracking-[0.08em] uppercase ${pageInkText}`}
                  id={`${headings}-${part}`}
                  {...pageChrome}
                >
                  {part === "agents"
                    ? entries.length === 1
                      ? DECISIONS_WORDS.agents_one
                      : DECISIONS_WORDS.agents_many
                    : DECISIONS_WORDS.parts[part]}
                </h2>
                <span
                  className={`text-xs leading-[18px] ${pageQuietText}`}
                  data-decisions-count=""
                  {...authorText}
                >
                  {part === "open_questions" || part === "review"
                    ? entries.filter(entryIsWaiting).length
                    : entries.length}
                </span>
              </div>
              {page.entries.map((entry) => rowFor(entry, part))}
              <ShowNext
                busy={false}
                left={page.left}
                onShow={() => {
                  const next = entries[page.shown];
                  setShown((held) => ({ ...held, [part]: page.shown + DECISIONS_PAGE_SIZE }));
                  if (next !== undefined) setWanted({ id: next.node.id });
                }}
              />
            </div>
          );
        })}
      </div>
      {/* The issue holds no question and no decision the view draws. The node an address
          names is no entry of the list, so its row and this line are drawn together. Until the
          reads that say which questions and decisions there are hold their answers
          (`decisions-entries.ts`), a list with nothing in it may be one whose entries have not
          arrived, or whose read was refused and says so in its own line, so no line says the
          issue holds nothing, as the outline draws none then (`slots/body.tsx`). */}
      {readsHeld &&
      parts.open_questions.length === 0 &&
      parts.review.length === 0 &&
      parts.yours.length === 0 &&
      parts.others.length === 0 &&
      parts.agents.length === 0 ? (
        <p className={`py-1 text-sm ${textMutedOnCanvas}`} {...pageChrome}>
          {emptyLine}
        </p>
      ) : null}
    </section>
  );
  return <PublishedReferenceNames published={published}>{drawnBody}</PublishedReferenceNames>;
}

/** The row of node `id` inside `container`, or null where it draws none. */
function rowOf(container: HTMLElement | null, id: string): HTMLElement | null {
  return (
    container?.querySelector<HTMLElement>(`[data-node-row][data-node-id="${CSS.escape(id)}"]`) ??
    null
  );
}

/** The entry that stood after `id` in `part` as `before` drew the list, else the one before
 *  it, of those that stand in `part` still (`now`); undefined where none does. Each map holds
 *  the entries in the order the page draws them. */
function neighbourOf(
  id: string,
  part: DecisionsPart,
  before: ReadonlyMap<string, DecisionsPart>,
  now: ReadonlyMap<string, DecisionsPart>
): string | undefined {
  const stood = [...before].flatMap(([entry, held]) => (held === part ? [entry] : []));
  const at = stood.indexOf(id);
  const stays = (entry: string) => now.get(entry) === part;
  return stood.slice(at + 1).find(stays) ?? stood.slice(0, at).reverse().find(stays);
}

/** The two reads the seam says may be refused, by the names it gives them. */
type DecisionsRead = ReturnType<typeof useDecisionsEntries>["unreadable"][number];

/** What the body says of each read that stands refused, in the page's words: the decisions for
 *  the decisions read, and the questions for the asks. A read the seam adds fails this until the
 *  body has a line for it. */
const REFUSED_READ_WORDS: Readonly<Record<DecisionsRead, string>> = {
  asks: STATE_LINES.asks_unreadable,
  "issue-decisions": STATE_LINES.issue_decisions_unreadable,
};

/** The list's one tab-stop row, wherever its part stands. */
const STOP_ROW = '[data-node-row][tabindex="0"]';
