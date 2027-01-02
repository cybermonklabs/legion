import type { Artifact, IssueDetails } from "@legion/contracts";
import { DisclosureButton, PaletteScope } from "@legion/design/ui";
import {
  type FocusEvent,
  type KeyboardEvent,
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
import { RefreshFailed } from "../../../components/RefreshFailed";
import { abortOnReaderAct, focusForFollowing } from "../../../components/reader-acts";
import { KEPT_SCROLLER } from "../../../components/scroll-box-names";
import { textMutedOnCanvas } from "../../../theme/classes";
import {
  pageInkText,
  pageMutedText,
  pageQuietText,
  pressClearanceAround,
} from "../../../theme/shell-classes";
import { useCachedAgentText } from "../../refs/AgentName";
import {
  PublishedReferenceNames,
  type PublishedReferences,
  useKnownReferences,
} from "../../refs/reference-names";
import { parseNodeReference } from "../../refs/routes";
import { focusIsLoose, focusOnDocument } from "../../shell/roving";
import { useLandingLifecycle } from "../address-landing";
import { chipName } from "../first-line";
import { useSetFocusedNode } from "../focused-node";
import { focusedNodeOf, type OutlineRequest, useReleaseFocus } from "../IssueTree";
import { documentOfNode } from "../issue-artifacts";
import type { TreeNode } from "../issue-tree";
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
import { FailedReadLine, RefusedReadLine } from "../slots/failed-read-line";
import { useFollowing } from "../slots/following";
import type { DrawnRow } from "../tree-fold";
import { nodesInOrder, rowKeyOf } from "../tree-keys";
import { useTreeKeymap } from "../useTreeKeymap";
import { DecisionsRow } from "./DecisionsRow";
import { useDecisionsEntries } from "./decisions-entries";
import {
  conversationPath,
  DECISIONS_PART_ORDER,
  type DecisionsEntry,
  type DecisionsPart,
  type NamedEntry,
} from "./decisions-parts";
import { entryStanding } from "./entry-standing";

const HEADED = ["open_questions", "review", "yours"] as const satisfies readonly DecisionsPart[];

const NOTHING = (): void => {};

export function DecisionsFilterBody({
  addressActs,
  artifacts,
  emptyLine,
  failed,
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
}: {
  addressActs?: RefObject<AbortController | undefined>;
  artifacts: ReadonlyMap<string, Artifact>;
  emptyLine: string;
  failed: OutlineReads["failed"];
  holdsEscape: boolean;
  isClosed: boolean;
  issue: IssueDetails;
  namesLine: OutlineReads["names"];
  onRevealDrawn?: (drawn: boolean) => void;
  published: PublishedReferences;
  reader: string | undefined;
  request?: OutlineRequest;
  reveal?: string;
  root: TreeNode;
  view: TreeNode;
}): ReactNode {
  const navigate = useNavigate();
  const {
    changeReads,
    errors,
    failures,
    parts,
    reads,
    readsHeld,
    retry,
    retrying,
    unreadable,
    writeUps,
  } = useDecisionsEntries({ issue, reader, root, view });
  const agentText = useCachedAgentText();
  const threads = useMemo(() => threadMarks(root), [root]);
  const { lines } = useKnownReferences();
  const statementNames = useMemo<ReadonlyMap<string, string>>(() => {
    const names = new Map<string, string>();
    for (const node of nodesInOrder(root)) {
      const reference = node.type === "requirement" ? node.reference : undefined;
      if (reference === undefined || names.has(node.id)) continue;
      const line = lines.get(reference);
      if (line !== undefined) names.set(node.id, chipName(parseNodeReference(reference), line));
    }
    return names;
  }, [lines, root]);
  const setFocusedNode = useSetFocusedNode();
  const writer = useOutlineWriter();
  const body = useRef<HTMLElement | null>(null);
  const tree = useRef<HTMLDivElement | null>(null);
  const footControl = useRef<HTMLButtonElement | null>(null);
  const headings = useId();

  const [focused, setFocused] = useState<string | undefined>(undefined);
  const [stop, setStop] = useState<string | undefined>(undefined);
  const [pinned, setPinned] = useState<ReadonlySet<string>>(() => new Set());
  const [footShown, setFootShown] = useState(false);
  const [everything, setEverything] = useState(false);
  const [wanted, setWanted] = useState<string | undefined>(undefined);
  const [report, setReport] = useState<{ readonly line: string; readonly row?: string }>();
  const reportHere = useCallback((line: string) => {
    const said = line === KEY_REPORTS.whole_tree ? ANSWER_LINES.no_level_above : line;
    const row = document.activeElement?.closest<HTMLElement>("[data-node-row]")?.dataset.nodeId;
    setReport(said === "" ? undefined : { line: said, ...(row === undefined ? {} : { row }) });
  }, []);

  const drawn = useMemo<readonly (DecisionsEntry | NamedEntry)[]>(
    () => [
      ...parts.named,
      ...parts.open_questions,
      ...parts.review,
      ...parts.yours,
      ...(footShown ? parts.agents : []),
    ],
    [footShown, parts]
  );
  const rows = useMemo<DrawnRow[]>(() => {
    const trail = [view.id];
    return drawn.map((entry) => ({ kind: "node", level: 1, node: entry.node, trail }));
  }, [drawn, view.id]);

  const ownReview = useRef<string | undefined>(undefined);
  const takeFocus = useCallback(
    (entry: DecisionsEntry | NamedEntry) => {
      const node = entry.node;
      setFocused(node.id);
      setStop(node.id);
      if (ownReview.current !== node.id) ownReview.current = undefined;
      setReport((held) => (held?.row === node.id ? held : undefined));
      const { state: _nodeState, ...facts } = focusedNodeOf(node);
      const state = entryStanding(entry, agentText.author)?.words;
      setFocusedNode(state === undefined ? facts : { ...facts, state });
    },
    [agentText, setFocusedNode]
  );
  const press = usePressFocus<DecisionsEntry | NamedEntry>(
    takeFocus,
    (entry) => rowOf(body.current, entry.node.id)?.contains(document.activeElement) === true
  );
  const leave = useCallback(() => {
    setFocused(undefined);
    setReport(undefined);
    ownReview.current = undefined;
  }, []);
  const releaseFocus = useReleaseFocus({ editing: false, onLeave: leave });
  const footFocused = useCallback(() => {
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

  const partOf = useMemo(() => {
    const parted = new Map<string, DecisionsPart>();
    for (const part of DECISIONS_PART_ORDER) {
      for (const entry of parts[part]) parted.set(entry.node.id, part);
    }
    return parted;
  }, [parts]);
  const goTo = useCallback(
    (id: string) => {
      if (partOf.get(id) === "agents") setFootShown(true);
      setWanted(id);
    },
    [partOf]
  );
  useEffect(() => {
    if (wanted === undefined) return;
    setWanted(undefined);
    const row = rowOf(body.current, wanted);
    if (row !== null) focusForFollowing(addressActs?.current?.signal, row);
  }, [addressActs, wanted]);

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
  // A node of this view is reached through the write-ups it draws, and its focus is left where
  // the reads leave it rather than scrolled to.
  const landingActs = addressActs ?? opening;
  const landingFollowing = useFollowing();
  const drawnRows = useMemo(() => drawn.map((each) => each.node.id).join(" "), [drawn]);
  const entryOfAddress = useCallback(
    (id: string) => {
      const restated = writeUps?.get(id);
      const entry =
        restated === undefined
          ? drawn.find((each) => each.node.id === id)
          : drawn.find((each) => restated.has(each.node.id));
      return { entry, restated };
    },
    [drawn, writeUps]
  );
  const findRow = useCallback(
    (id: string): HTMLElement | null => {
      const { entry } = entryOfAddress(id);
      if (entry === undefined) return null;
      if (entry.node.type === "reading" && writeUps === undefined) return null;
      return rowOf(body.current, entry.node.id);
    },
    [entryOfAddress, writeUps]
  );
  // The agents' decisions are drawn behind the group the foot opens, so an address that names one
  // of them opens that group. It is the reader's to close again, and a page drawn again keeps it
  // as they left it: this reads the address, not the landing.
  // Each following of an address opens the group its decision is behind once. The reader's own
  // press on the group is theirs after that, for as long as they stay on that address.
  const shownFor = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (reveal === undefined) {
      shownFor.current = undefined;
      return;
    }
    const visit = `${landingFollowing}:${reveal}`;
    if (shownFor.current === visit) return;
    const { entry, restated } = entryOfAddress(reveal);
    if (entry === undefined && restated === undefined && partOf.get(reveal) !== "agents") return;
    shownFor.current = visit;
    if (entry !== undefined || restated !== undefined) return;
    setFootShown(true);
  }, [entryOfAddress, landingFollowing, partOf, reveal]);
  const placeRow = useCallback(
    (row: HTMLElement) => {
      focusForFollowing(landingActs.current?.signal, row);
    },
    [landingActs]
  );
  useLandingLifecycle({
    acts: landingActs,
    drawn: drawnRows,
    find: findRow,
    id: reveal,
    place: placeRow,
  });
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

  const footPlaced = useRef(false);
  const placeFoot = useCallback((): boolean => {
    const control = footControl.current;
    if (!readsHeld || control === null) return false;
    if (body.current?.querySelector(STOP_ROW) != null) return false;
    focusForFollowing(addressActs?.current?.signal, control);
    footPlaced.current = document.activeElement === control;
    return true;
  }, [addressActs, readsHeld]);
  const passFocus = useCallback(
    (event: FocusEvent<HTMLDivElement>) => {
      if (event.target !== event.currentTarget) return;
      const stopRow = body.current?.querySelector<HTMLElement>(STOP_ROW);
      if (stopRow != null) stopRow.focus();
      else placeFoot();
    },
    [placeFoot]
  );
  const footReached = useRef(false);
  const footAgain = useRef<number | undefined>(undefined);
  useEffect(() => {
    if (footReached.current) return;
    if (
      opening.current?.signal.aborted === true ||
      addressActs?.current?.signal.aborted === true ||
      reveal !== undefined ||
      !focusIsLoose(body.current)
    ) {
      footReached.current = true;
      return;
    }
    if (!readsHeld) return;
    footReached.current = true;
    if (!placeFoot()) return;
    footAgain.current = requestAnimationFrame(() => {
      footAgain.current = undefined;
      if (
        opening.current?.signal.aborted !== true &&
        addressActs?.current?.signal.aborted !== true &&
        focusIsLoose(body.current)
      )
        placeFoot();
    });
  });
  useEffect(
    () => () => {
      if (footAgain.current !== undefined) cancelAnimationFrame(footAgain.current);
    },
    []
  );
  useEffect(() => {
    if (!footPlaced.current || drawn.length === 0) return;
    footPlaced.current = false;
    if (document.activeElement === footControl.current) tree.current?.focus();
  });
  useLayoutEffect(() => {
    if (document.activeElement === tree.current) placeFoot();
  });
  const footTaken = (): void => {
    footPlaced.current = false;
  };
  const footRowLeft = (event: KeyboardEvent<HTMLDivElement>): void => {
    if (
      event.key !== "ArrowLeft" ||
      event.defaultPrevented ||
      event.altKey ||
      event.ctrlKey ||
      event.metaKey ||
      event.shiftKey ||
      (event.target instanceof Element && event.target.closest(`[${KEPT_SCROLLER}]`) !== null)
    )
      return;
    event.preventDefault();
    footControl.current?.focus();
  };
  const footRef = useCallback((control: HTMLButtonElement | null) => {
    footControl.current = control;
    if (control === null) return undefined;
    return () => {
      footControl.current = null;
      footPlaced.current = false;
      if (document.activeElement !== control) return;
      queueMicrotask(() => {
        if (!focusOnDocument()) return;
        (body.current?.querySelector<HTMLElement>(STOP_ROW) ?? tree.current)?.focus();
      });
    };
  }, []);

  const stood = useRef({ partOf, parts });
  useLayoutEffect(() => {
    const { partOf: before, parts: shown } = stood.current;
    stood.current = { partOf, parts };
    if (focused === undefined) return;
    const was = before.get(focused);
    const now = partOf.get(focused);
    if (was === undefined || was === now) return;
    const gone = shown[was].find(({ node }) => node.id === focused)?.node.type;
    if (now === undefined && unreadable.some((read) => ROWS_OF_READ[read] === gone)) {
      footFocused();
      return;
    }
    const active = document.activeElement;
    if (active !== null && active !== document.body && active.isConnected) return;
    const pressedHere = was === "review" && ownReview.current === focused;
    if (pressedHere) ownReview.current = undefined;
    const standing: readonly (DecisionsEntry | NamedEntry)[] = now === undefined ? [] : parts[now];
    const entry = standing.find((held) => held.node.id === focused);
    const reviewed =
      pressedHere &&
      entry?.kind === "decision" &&
      (isReader(entry.keptBy, reader) || isReader(entry.change?.by, reader));
    if (now !== undefined && !reviewed) {
      goTo(focused);
      return;
    }
    const next =
      neighbourOf(focused, was, before, partOf) ?? (now === undefined ? undefined : focused);
    const row = next === undefined ? null : rowOf(body.current, next);
    if (row !== null) {
      row.focus();
      return;
    }
    footFocused();
    tree.current?.focus();
  }, [focused, footFocused, goTo, partOf, parts, reader, unreadable]);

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
    editing: false,
    holdsEscape,
    onCycle: () => {
      if (everything && focused !== undefined && partOf.get(focused) === "agents")
        footControl.current?.focus({ preventScroll: true });
      setEverything(!everything);
      setFootShown(!everything);
    },
    onEdit: (_row, node) => {
      const path = conversationPath(node);
      if (path !== undefined) navigate(path);
    },
    onEditEnd: NOTHING,
    onFold: NOTHING,
    onOpenDeeper: NOTHING,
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

  const first = drawn[0]?.node.id;
  const tabStop =
    stop !== undefined && drawn.some((entry) => entry.node.id === stop) ? stop : first;
  const rowFor = (entry: DecisionsEntry | NamedEntry, part: DecisionsPart): ReactNode => {
    const node = entry.node;
    const id = node.id;
    const place = documentOfNode(id, artifacts);
    const mark = threads.get(id);
    return (
      <DecisionsRow
        body={focused === id || pinned.has(id) || everything}
        {...(place === undefined ? {} : { document: place.artifact })}
        entry={entry}
        focused={focused === id}
        isClosed={isClosed}
        key={id}
        level={part === "agents" ? 2 : 1}
        onFocus={() => press.focus(entry)}
        onPin={() => pin(id)}
        onReviewed={() => {
          ownReview.current = id;
          takeFocus(entry);
        }}
        pinned={pinned.has(id)}
        reader={reader}
        {...(report !== undefined && (report.row ?? tabStop) === id ? { report: report.line } : {})}
        review={part === "review"}
        statementNames={statementNames}
        tabStop={tabStop === id}
        {...(mark === undefined ? {} : { threadRead: mark })}
      />
    );
  };
  const failedLines = useRef<HTMLDivElement>(null);
  const foot = `${headings}-agents`;
  const footRows = `${headings}-agents-rows`;
  const drawnBody = (
    <section
      aria-label={PRESET_NAMES.decisions}
      className="mx-auto mt-3 mb-8 flex w-full max-w-[960px] min-w-0 flex-col max-[761px]:mt-2"
      data-decisions-body=""
      onBlur={releaseFocus}
      onFocus={(event) => {
        if (failedLines.current?.contains(event.target) === true) footFocused();
      }}
      onMouseDown={press.onMouseDown}
      ref={body}
    >
      {}
      <div className="contents" ref={failedLines}>
        <RefreshFailed
          className={pressClearanceAround}
          reads={[reads["issue-decisions"], reads.asks]}
          what="the decisions"
        />
        {unreadable.map((read) => (
          <RefusedReadLine
            error={errors[read]}
            failure={failures[read]}
            key={read}
            message={REFUSED_READ_WORDS[read]}
            onRetry={() => retry(read)}
            hashes={[reads[read].hash]}
            retrying={retrying.includes(read)}
            stateNow={reads[read].stateNow}
          />
        ))}
        {failed
          .filter(({ key }) => changeReads.has(key))
          .map((line) => (
            <RefusedReadLine
              error={line.error}
              failure={line.failure}
              hashes={line.hashes}
              key={line.key}
              message={line.message}
              onRetry={line.retry}
              retrying={line.retrying}
            />
          ))}
        {namesLine.map((line) => (
          <FailedReadLine
            error={line.error}
            failure={line.failure}
            key={line.key}
            message={line.message}
            onRetry={line.retry}
            retrying={line.retrying}
          />
        ))}
      </div>
      {}
      <div
        aria-label={CONTROL_LABELS.tree}
        aria-owns={footShown && parts.agents.length > 0 ? footRows : undefined}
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
        {}
        {parts.named.map((entry) => rowFor(entry, "named"))}
        {HEADED.map((part) => {
          const entries: readonly DecisionsEntry[] = parts[part];
          if (entries.length === 0) return null;
          return (
            // biome-ignore lint/a11y/useSemanticElements: a tree owns only its rows and groups of rows; a fieldset is neither.
            <div
              aria-labelledby={`${headings}-${part}`}
              className="flex min-w-0 flex-col"
              data-decisions-part={part}
              key={part}
              role="group"
            >
              {}
              <div
                className="mt-6 mb-1 flex min-w-0 items-baseline gap-2 max-[761px]:mt-4"
                data-decisions-heading=""
              >
                <span
                  className={`text-xs font-semibold ${pageInkText}`}
                  id={`${headings}-${part}`}
                  {...pageChrome}
                >
                  {DECISIONS_WORDS.parts[part]}
                </span>
                <span
                  className={`text-xs ${pageQuietText}`}
                  data-decisions-count=""
                  {...authorText}
                >
                  {entries.length}
                </span>
              </div>
              {entries.map((entry) => rowFor(entry, part))}
            </div>
          );
        })}
      </div>
      {parts.agents.length === 0 ? null : (
        <div className="flex min-w-0 flex-col" data-decisions-part="agents">
          {}
          <div
            className={`mt-6 mb-1 flex min-h-7 w-fit max-w-full min-w-0 text-sm font-medium hover:text-page-ink max-[761px]:mt-4 ${pageMutedText}`}
            data-decisions-foot=""
          >
            <PaletteScope name="page">
              <DisclosureButton
                aria-controls={footShown ? footRows : undefined}
                data-decisions-heading=""
                dense
                id={foot}
                onBlur={footTaken}
                onClick={(event) => {
                  setFootShown(!footShown);
                  event.currentTarget.focus({ preventScroll: true });
                }}
                onFocus={footFocused}
                onKeyDown={footTaken}
                onMouseDown={(event) => event.preventDefault()}
                onPointerDown={footTaken}
                open={footShown}
                ref={footRef}
                {...pageChrome}
              >
                <span>
                  <span data-decisions-count="" {...authorText}>
                    {parts.agents.length}
                  </span>{" "}
                  {parts.agents.length === 1
                    ? DECISIONS_WORDS.agents_one
                    : DECISIONS_WORDS.agents_many}
                </span>
              </DisclosureButton>
            </PaletteScope>
          </div>
          {footShown ? (
            // biome-ignore lint/a11y/useSemanticElements: a tree owns only its rows and groups of rows; a fieldset is neither.
            <div
              aria-labelledby={foot}
              className="flex min-w-0 flex-col"
              id={footRows}
              onKeyDown={footRowLeft}
              role="group"
            >
              {parts.agents.map((entry) => rowFor(entry, "agents"))}
            </div>
          ) : null}
        </div>
      )}
      {}
      {readsHeld &&
      parts.open_questions.length === 0 &&
      parts.review.length === 0 &&
      parts.yours.length === 0 &&
      parts.agents.length === 0 ? (
        <p className={`py-1 text-sm ${textMutedOnCanvas}`} {...pageChrome}>
          {emptyLine}
        </p>
      ) : null}
    </section>
  );
  return <PublishedReferenceNames published={published}>{drawnBody}</PublishedReferenceNames>;
}

function rowOf(container: HTMLElement | null, id: string): HTMLElement | null {
  return (
    container?.querySelector<HTMLElement>(`[data-node-row][data-node-id="${CSS.escape(id)}"]`) ??
    null
  );
}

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

type DecisionsRead = ReturnType<typeof useDecisionsEntries>["unreadable"][number];

const REFUSED_READ_WORDS: Readonly<Record<DecisionsRead, string>> = {
  asks: STATE_LINES.asks_unreadable,
  "issue-decisions": STATE_LINES.issue_decisions_unreadable,
};

const ROWS_OF_READ: Readonly<Record<DecisionsRead, TreeNode["type"]>> = {
  asks: "ask",
  "issue-decisions": "decision",
};

const STOP_ROW = '[data-node-row][tabindex="0"]';
