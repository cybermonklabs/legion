import type { Artifact, DisplayTree } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import {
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
import { useNavigate } from "react-router-dom";
import { whoAmIQuery } from "../../api/queries";
import { isHandedFocus } from "../../components/focus-place";
import { abortOnReaderAct, focusForFollowing } from "../../components/reader-acts";
import { useMediaQuery } from "../../hooks/useDialog";
import { watchPageMainLandings } from "../../lib/page-main";
import { focusIsLoose, focusOnDocument } from "../../lib/roving";
import { textMutedOnCanvas } from "../../theme/classes";
import { EditedMark } from "../refs/PostMarks";
import { buildIssuePath } from "../refs/page-routes";
import { postDeletion } from "../refs/post-marks";
import { PublishedReferenceNames, type PublishedReferences } from "../refs/reference-names";
import { EVENT_FRESH } from "../refs/reference-queries";
import { pointMarks } from "./current-point";
import { ChangeDraftsProvider } from "./DecisionActions";
import { type FocusedNode, isBlurringKeptSlot, useSetFocusedNode } from "./focused-node";
import {
  bringOnScreen,
  FOOT_HEIGHT_PROPERTY,
  IDENTITY_HEIGHT_PROPERTY,
  inRoom,
  KEEPS_FACTS,
} from "./identity-block";
import { pathToTarget } from "./issue-address";
import type { TreeNode } from "./issue-tree";
import { LineAct } from "./LineAct";
import { DETAILS_OR_PHONE_THREAD } from "./margin-slot";
import { DeletedLine, renderNodeLineName, useNodeLine } from "./node-line";
import { useFocusBranch, useTakeOutlineRequest } from "./outline-request";
import { threadMarks } from "./outline-thread-read";
import {
  conversationItem,
  LANDING_WAIT_MS,
  type LandingSight,
  newOwnNode,
  readerWrote,
  useOutlineWriter,
} from "./outline-writer";
import { editNote, NoteOwnAct, noteAfterDraw, type OwnAct } from "./own-act";
import { authorText, pageChrome } from "./page-structure";
import { CONTROL_LABELS, nodeStateWord } from "./page-words";
import { type Press, trackPress, usePressFocus } from "./press-focus";
import { RefusedReadLine } from "./slots/failed-read-line";
import { useFollowing } from "./slots/following";
import { TextMarginThread } from "./TextMargin";
import { CYCLE_STATES, EVERYTHING, TreeRows } from "./TreeRows";
import {
  FAILED_READ_RETRY,
  type FocusedRowNote,
  focusedRowIn,
  focusedRowNote,
  nearestRowIn,
  nodeRowSelectorOf,
  rowSelectorOf,
} from "./tree-focus";
import {
  DRAWN_LEVELS,
  type DrawnRow,
  NARROW_LEVELS,
  NOTHING_OPENED,
  type OpenedBranches,
  pathAlong,
  pathTo,
  treeRows,
} from "./tree-fold";
import { everythingOpened, nodesInOrder, rowKeyOf, rowPathKey } from "./tree-keys";
import { type FailedRead, NO_FAILED_READS } from "./tree-read-state";
import { type OnEditing, useNodeEditing } from "./useNodeEditing";
import { moveToRow, useTreeKeymap } from "./useTreeKeymap";

export function IssueTree({
  addressActs,
  addressKey,
  artifacts,
  context,
  emptyLine,
  failedReads = NO_FAILED_READS,
  filtering,
  focusReveal,
  holdsEscape,
  isClosed,
  keepAddressedMargin = false,
  landingReport,
  onEditing,
  point,
  published,
  readsHeld = true,
  readsSettled = true,
  request,
  reveal,
  root,
  rootRow,
}: {
  addressActs?: RefObject<AbortController | undefined>;
  addressKey?: string;
  artifacts: ReadonlyMap<string, Artifact>;
  context: ReadonlySet<string>;
  emptyLine?: string;
  failedReads?: readonly FailedRead[];
  filtering: boolean;
  focusReveal: boolean;
  holdsEscape: boolean;
  isClosed: boolean;
  keepAddressedMargin?: boolean;
  landingReport?: string;
  onEditing: OnEditing;
  point?: readonly string[];
  published: PublishedReferences;
  readsHeld?: boolean;
  readsSettled?: boolean;
  request?: OutlineRequest;
  reveal: readonly TreeNode[] | undefined;
  root: TreeNode;
  rootRow: boolean;
}): ReactNode {
  const [opened, setOpened] = useState<OpenedBranches>(NOTHING_OPENED);
  const [focused, setFocused] = useState<string | undefined>(undefined);
  const [stop, setStop] = useState<string | undefined>(undefined);
  const [pinned, setPinned] = useState<ReadonlySet<string>>(() => new Set());
  const [focusBranch] = useFocusBranch();
  const branchAtMount = useRef(focusBranch ? request?.id : undefined);
  const [zoom, setZoom] = useState<string | undefined>(branchAtMount.current);
  const [cycle, setCycle] = useState(0);
  const [foldedInEverything, setFoldedInEverything] = useState<ReadonlySet<string>>(NO_FOLDS);
  const [wanted, setWanted] = useState<{
    byKey?: boolean;
    following?: AbortSignal;
    id: string;
    mayFocus?: () => boolean;
  }>();
  const [zoomMade, setZoomMade] = useState<{ readonly lined: boolean }>();
  const [report, setReport] = useState<{ readonly line: string; readonly row?: string }>();
  const zoomed = useMediaQuery(ZOOMED_TREE_QUERY) && rootRow;
  const setFocusedNode = useSetFocusedNode();
  const writer = useOutlineWriter();
  const navigate = useNavigate();
  const takeRequest = useTakeOutlineRequest();
  const reader = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login;
  const body = useRef<HTMLDivElement | null>(null);
  const crumbLine = useRef<HTMLParagraphElement | null>(null);
  const lines = useRef<HTMLDivElement | null>(null);
  const asksLine = failedReads.findIndex((read) => read.bringsQuestions);
  const retryLine = asksLine !== -1 ? asksLine : failedReads.findIndex((read) => read.placesRows);
  const reportHere = useCallback((line: string) => {
    if (line === "") {
      setReport(undefined);
      return;
    }
    const row = focusedRowIn(body.current)?.dataset.rowKey;
    setReport((held) =>
      held?.line === line && held.row === row
        ? held
        : { line, ...(row === undefined ? {} : { row }) }
    );
  }, []);
  const ownAct = useRef<OwnAct | undefined>(undefined);
  const drawnRoot = useRef(root);
  drawnRoot.current = root;
  const noteWrite = useCallback((reference: string) => {
    const tree = drawnRoot.current;
    const node = nodesInOrder(tree).find((drawn) => drawn.reference === reference);
    if (node !== undefined) ownAct.current = { id: node.id, kind: "keep", node, root: tree };
  }, []);
  const noteEdit = useCallback((row: string, block: DisplayTree) => {
    const note = editNote(body.current, row, block, drawnRoot.current);
    if (note !== undefined) ownAct.current = note;
  }, []);
  const { edit, editing, stopEditing } = useNodeEditing({
    artifacts,
    container: body,
    onEditing,
    onOwnEdit: noteEdit,
    onReport: reportHere,
  });

  const [arrival, setArrival] = useState(0);
  const textMargin = useContext(TextMarginThread);
  const marginRow =
    textMargin === undefined ? undefined : rowPathKey(textMargin.reveal.map(({ id }) => id));
  const readerZoom = useRef<{ addressKey: string | undefined }>(undefined);
  const target = reveal?.at(-1);
  const landingKey =
    target === undefined ? undefined : `${addressKey ?? ""}:${target.id}:${arrival}`;
  const [zoomLeftFor, setZoomLeftFor] = useState<string | undefined>(undefined);
  if (focusReveal && landingKey !== zoomLeftFor) {
    setZoomLeftFor(landingKey);
    if (
      landingKey !== undefined &&
      zoom !== undefined &&
      (readerZoom.current === undefined || readerZoom.current.addressKey !== addressKey) &&
      !reveal?.some((up) => up.id === zoom)
    ) {
      setZoom(undefined);
    }
  }
  const [released, setReleased] = useState<{
    readonly ids: ReadonlySet<string>;
    readonly landing: string | undefined;
  }>({ ids: NO_FOLDS, landing: undefined });
  if (released.landing !== undefined && released.landing !== landingKey) {
    setReleased({ ids: NO_FOLDS, landing: undefined });
  }
  const pathHold = useRef<{ readonly ids: readonly string[]; readonly landing?: string }>({
    ids: [],
  });
  const on = zoom ?? (target === undefined ? root.id : (reveal?.at(-2) ?? root).id);
  const rootedAt = zoomed ? on : zoom;
  const addressedRoot = textMargin?.reveal.findIndex((node) => node.id === rootedAt) ?? -1;
  const exactRoot =
    textMargin !== undefined && addressedRoot >= 0
      ? pathAlong(
          root,
          textMargin.reveal.slice(0, addressedRoot + 1).map(({ id }) => id)
        )
      : undefined;
  const rootedPath = exactRoot ??
    (rootedAt === undefined || rootedAt === root.id ? undefined : pathTo(root, rootedAt)) ?? [root];
  const rooted = rootedPath.at(-1) ?? root;
  const zoomRoot = rooted.id === root.id ? undefined : rooted.id;
  const filtered: OpenedBranches = filtering
    ? { ...everythingOpened(rooted), closed: opened.closed }
    : opened;
  const path = reveal ?? [];
  pathHold.current = { ids: path.map((above) => above.id), landing: landingKey };
  const releasedHere = released.landing === landingKey ? released.ids : NO_FOLDS;
  const heldPath =
    releasedHere.size === 0 ? path : path.filter((above) => !releasedHere.has(above.id));
  const openPath = (closed: ReadonlySet<string>): ReadonlySet<string> =>
    heldPath.length === 0 || closed.size === 0
      ? closed
      : withoutIds(
          closed,
          heldPath.map((above) => above.id)
        );
  const shown: OpenedBranches =
    heldPath.length === 0
      ? filtered
      : {
          branches: new Set([...filtered.branches, ...heldPath.map((above) => above.id)]),
          closed: openPath(filtered.closed),
          deeper: new Set([...filtered.deeper, ...path.map((above) => above.id)]),
        };
  const rootedAbove = rootedPath.slice(0, -1).map((one) => one.id);
  const drawn = treeRows(
    rooted,
    cycle === EVERYTHING
      ? { ...everythingOpened(rooted), closed: openPath(foldedInEverything) }
      : shown,
    rootedAbove,
    zoomed ? NARROW_LEVELS : DRAWN_LEVELS
  );
  const head = drawn[0];
  const shownRows =
    head?.kind === "node" && head.node.id === root.id
      ? drawn.slice(1).map((row) => ({ ...row, level: row.level - 1 }))
      : drawn;
  const heldMargin = useRef<{ index: number; row: DrawnRow }>(undefined);
  const marginIndex =
    marginRow === undefined ? -1 : shownRows.findIndex((row) => rowKeyOf(row) === marginRow);
  const visibleMargin = shownRows[marginIndex];
  useLayoutEffect(() => {
    if (visibleMargin !== undefined) {
      heldMargin.current = { index: marginIndex, row: visibleMargin };
    } else if (!keepAddressedMargin) {
      heldMargin.current = undefined;
    }
  }, [keepAddressedMargin, marginIndex, visibleMargin]);
  const hold = keepAddressedMargin ? heldMargin.current : undefined;
  const heldMarginRow = hold?.row.kind === "node" ? hold.row : undefined;
  const heldParent = heldMarginRow === undefined ? undefined : rowPathKey(heldMarginRow.trail);
  const parentDrawn =
    heldParent !== undefined &&
    (heldParent === rowPathKey(rootedPath.map(({ id }) => id)) ||
      shownRows.some(
        (row) => row.kind === "node" && row.expanded !== false && rowKeyOf(row) === heldParent
      ));
  const rows =
    hold !== undefined &&
    heldMarginRow !== undefined &&
    visibleMargin === undefined &&
    rowKeyOf(heldMarginRow) === marginRow &&
    !filtering &&
    parentDrawn &&
    pathTo(root, heldMarginRow.node.id) === undefined
      ? [...shownRows.slice(0, hold.index), heldMarginRow, ...shownRows.slice(hold.index)]
      : shownRows;
  const breadcrumb = rootedAt === undefined ? [] : rootedPath.slice(0, -1);
  const threads = useMemo(() => threadMarks(root), [root]);
  const points = pointMarks(rows, point);

  const onScreenHold = useRef<AbortController | undefined>(undefined);
  useEffect(() => () => onScreenHold.current?.abort(), []);
  const holdOnFocus = useRef<string | undefined>(undefined);
  const [unplaced, setUnplaced] = useState<string | undefined>(undefined);
  const openingRow = useRef<string | undefined>(undefined);
  const zoomLanding = useRef(false);

  const takeFocus = useCallback(
    (row: string, node: TreeNode) => {
      setFocused(row);
      setStop(row);
      setUnplaced(row === openingRow.current || zoomLanding.current ? row : undefined);
      setReport(undefined);
      setFocusedNode(focusedNodeOf(node));
      if (holdOnFocus.current === node.id) {
        holdOnFocus.current = undefined;
        const element = body.current?.querySelector<HTMLElement>(rowSelectorOf(row));
        if (element !== null && element !== undefined) holdInPlaceOf(element, onScreenHold);
      }
    },
    [setFocusedNode]
  );
  const press = usePressFocus<{ readonly node: TreeNode; readonly row: string }>(
    ({ node, row }) => takeFocus(row, node),
    ({ row }) =>
      body.current?.querySelector(rowSelectorOf(row))?.contains(document.activeElement) === true
  );
  const leave = useCallback(() => {
    setFocused(undefined);
    setUnplaced(undefined);
    setReport(undefined);
  }, []);
  const releaseFocus = useReleaseFocus({ editing: editing !== undefined, onLeave: leave });
  const unfold = useCallback(
    (id: string, open: boolean) => {
      setOpened((held) => {
        const branches = new Set(held.branches);
        const closed = new Set(held.closed);
        if (open) {
          branches.add(id);
          closed.delete(id);
        } else {
          branches.delete(id);
          closed.add(id);
        }
        return { branches, closed, deeper: held.deeper };
      });
      const { ids, landing } = pathHold.current;
      const at = open ? -1 : ids.indexOf(id);
      if (at !== -1) {
        setReleased((held) => ({
          ids: new Set([...(held.landing === landing ? held.ids : []), ...ids.slice(at)]),
          landing,
        }));
      }
      if (cycle !== EVERYTHING) return;
      setFoldedInEverything((held) => {
        const next = new Set(held);
        if (open) next.delete(id);
        else next.add(id);
        return next;
      });
    },
    [cycle]
  );
  const openDeeper = useCallback((id: string) => {
    setOpened((held) => ({
      branches: held.branches,
      closed: held.closed,
      deeper: new Set(held.deeper).add(id),
    }));
  }, []);
  const pin = useCallback((row: string) => {
    setPinned((held) => {
      const next = new Set(held);
      if (!next.delete(row)) next.add(row);
      return next;
    });
  }, []);
  const zoomKept = useRef<HTMLElement | null>(null);
  const rootId = root.id;
  const zoomTo = useCallback(
    (id: string) => {
      readerZoom.current = { addressKey };
      setZoom(id);
      const lined = id !== rootId;
      const row = focusedRowIn(body.current);
      zoomLanding.current = lined;
      zoomKept.current = lined ? null : row;
      setZoomMade({ lined });
      setUnplaced(lined ? row?.dataset.rowKey : undefined);
    },
    [addressKey, rootId]
  );

  const unfoldPath = useCallback((above: readonly string[]) => {
    setOpened((held) => ({
      branches: new Set([...held.branches, ...above]),
      closed: withoutIds(held.closed, above),
      deeper: new Set([...held.deeper, ...above]),
    }));
    setFoldedInEverything((held) =>
      above.some((one) => held.has(one)) ? withoutIds(held, above) : held
    );
  }, []);
  const unfoldTo = useCallback(
    (id: string, mayFocus?: () => boolean, following?: AbortSignal): readonly string[] => {
      const above = (pathTo(root, id) ?? []).slice(0, -1).map((node) => node.id);
      unfoldPath(above);
      setWanted({ following, id, mayFocus });
      return above;
    },
    [root, unfoldPath]
  );
  const goToNode = useCallback(
    (id: string, mayFocus?: () => boolean, following?: AbortSignal) => {
      const above = unfoldTo(id, mayFocus, following);
      setZoom((held) =>
        zoomed
          ? held === id
            ? held
            : (above.at(-1) ?? rootId)
          : held === undefined || held === id || above.includes(held)
            ? held
            : rootId
      );
    },
    [rootId, unfoldTo, zoomed]
  );
  const goByKey = useCallback(
    (id: string) => {
      goToNode(id);
      setWanted({ byKey: true, id });
    },
    [goToNode]
  );
  const reach = useCallback(
    (id: string, mayFocus?: () => boolean) => {
      if (mayFocus?.() === false) return;
      const row = body.current?.querySelector<HTMLElement>(nodeRowSelectorOf(id));
      if (row === null || row === undefined) goToNode(id, mayFocus);
      else row.focus();
    },
    [goToNode]
  );

  useEffect(() => {
    if (wanted === undefined) return;
    setWanted(undefined);
    if (wanted.mayFocus?.() === false) return;
    const row = body.current?.querySelector<HTMLElement>(nodeRowSelectorOf(wanted.id));
    if (row === null || row === undefined) return;
    focusForFollowing(wanted.following, row);
    if (wanted.byKey === true && !zoomLanding.current) holdInPlaceOf(row, onScreenHold, true);
  }, [wanted]);

  const zoomHold = useRef<AbortController | undefined>(undefined);
  useEffect(() => () => zoomHold.current?.abort(), []);
  useEffect(() => {
    if (zoomMade === undefined) return;
    if (!zoomMade.lined) {
      const kept = zoomKept.current;
      zoomKept.current = null;
      if (kept === null || focusedRowIn(body.current) !== kept) return;
      bringOnScreen(kept);
      holdInPlaceOf(kept, onScreenHold);
      return;
    }
    zoomLanding.current = false;
    zoomHold.current?.abort();
    zoomHold.current = abortOnReaderAct(() => setUnplaced(undefined));
    const line = crumbLine.current;
    if (line !== null) bringOnScreen(line);
    const row = focusedRowIn(body.current);
    if (row !== null && !firstLineOnScreen(row)) bringOnScreen(row);
  }, [zoomMade]);

  const cycleDrawn = useRef(cycle);
  useEffect(() => {
    if (cycleDrawn.current === cycle) return;
    cycleDrawn.current = cycle;
    const row = focusedRowIn(body.current);
    if (row === null) return;
    bringOnScreen(row);
    holdInPlaceOf(row, onScreenHold);
  }, [cycle]);

  useEffect(() => {
    if (request === undefined || !takeRequest(request)) return;
    if (request.focusBranch && request.id !== undefined) {
      readerZoom.current = { addressKey };
      setZoom(request.id);
      setWanted({ id: request.id });
      return;
    }
    setZoom(undefined);
    if (request.id !== undefined) goToNode(request.id);
  }, [addressKey, goToNode, request, takeRequest]);

  const firstChild = useMemo(
    () => pathToTarget(root, { id: root.id, kind: "children" })?.at(-1)?.id,
    [root]
  );
  useTreeKeymap({
    container: body,
    editing: editing !== undefined,
    holdsEscape,
    ...(firstChild === undefined
      ? {}
      : {
          onChildren: () => {
            reach(firstChild);
            navigate(buildIssuePath({ key: root.id, kind: "children" }));
          },
        }),
    onCycle: () => {
      setCycle((held) => (held + 1) % CYCLE_STATES);
      setFoldedInEverything(NO_FOLDS);
    },
    onEdit: edit,
    onEditEnd: stopEditing,
    onFold: unfold,
    onMove: (row) => holdInPlaceOf(row, onScreenHold, true),
    onOpenDeeper: openDeeper,
    onPin: pin,
    onReport: reportHere,
    onReveal: goByKey,
    onZoom: zoomTo,
    oneNodeAtATime: zoomed,
    readsHeld,
    rows,
    root,
    writer,
    zoom: zoomed ? rooted.id : zoomRoot,
  });

  const keys = rows.map(rowKeyOf);
  const first = rows[0];
  const tabStop =
    stop !== undefined && keys.includes(stop)
      ? stop
      : first === undefined
        ? undefined
        : rowKeyOf(first);

  const opening = useRef<{
    done: boolean;
    failed?: boolean;
    from?: HTMLElement;
    landing?: { readonly from: Element | null; readonly signal: AbortSignal };
    lost?: boolean;
    next?: { readonly frame: number; readonly row: HTMLElement };
    placed?: string;
    question?: string;
    row?: HTMLElement;
  }>({ done: false });
  const taken = useRef<{ readonly acts: AbortController; readonly key: string } | undefined>(
    undefined
  );
  useEffect(() => () => taken.current?.acts.abort(), []);
  const landingAsked = useRef<
    { readonly row: HTMLElement; readonly signal: AbortSignal } | undefined
  >(undefined);
  const targetId = target?.id;
  const namedPost = textMargin?.named;
  const following = useFollowing();
  const takenFor = useRef(following);
  useEffect(() => {
    if (takenFor.current !== following) {
      takenFor.current = following;
      taken.current?.acts.abort();
      taken.current = undefined;
    }
    if (landingKey === undefined || targetId === undefined || !focusReveal) return;
    const held = taken.current?.key === landingKey ? taken.current : undefined;
    const loose = focusIsLoose(body.current);
    if (held !== undefined && (held.acts.signal.aborted || !loose)) return;
    const selector =
      marginRow !== undefined
        ? rowSelectorOf(marginRow)
        : targetId === rootId
          ? tabStop === undefined
            ? undefined
            : rowSelectorOf(tabStop)
          : rows.some((row) => row.kind === "node" && row.node.id === targetId)
            ? nodeRowSelectorOf(targetId)
            : undefined;
    const focusSelector =
      selector === undefined || namedPost === undefined
        ? selector
        : `${selector} [data-text-margin] [data-issue-comment-result="${CSS.escape(namedPost)}"]`;
    const row =
      focusSelector === undefined ? null : body.current?.querySelector<HTMLElement>(focusSelector);
    if (row === null || row === undefined) return;
    if (namedPost !== undefined && !row.hasAttribute("tabindex")) row.tabIndex = -1;
    if (held === undefined) {
      taken.current?.acts.abort();
      const acted = addressActs?.current;
      if (acted?.signal.aborted === true) {
        taken.current = { acts: acted, key: landingKey };
        return;
      }
      taken.current = { acts: abortOnReaderAct(), key: landingKey };
    }
    const asked = landingAsked.current;
    if (asked?.row === row && !asked.signal.aborted) return;
    const landed = landingReport === undefined ? undefined : () => reportHere(landingReport);
    landingAsked.current = {
      row,
      signal: landOnRow(row, onScreenHold, landed, addressActs?.current?.signal).signal,
    };
  }, [
    addressActs,
    focusReveal,
    following,
    landingKey,
    landingReport,
    marginRow,
    namedPost,
    reportHere,
    rootId,
    rows,
    tabStop,
    targetId,
  ]);

  const arrivedFor = useRef(following);
  const pageShown = useRef(false);
  const drawnAgain = useRef<AbortController | undefined>(undefined);
  const drawnBefore = useRef(false);
  const arrive = useCallback((from: HTMLElement | undefined) => {
    const held = opening.current;
    if (held.next !== undefined) cancelAnimationFrame(held.next.frame);
    if (held.landing?.signal.aborted === false) onScreenHold.current?.abort();
    opening.current = from === undefined ? { done: false } : { done: false, from };
    taken.current?.acts.abort();
    taken.current = undefined;
    readerZoom.current = undefined;
    setArrival((count) => count + 1);
  }, []);
  useLayoutEffect(() => {
    pageShown.current = true;
    if (drawnBefore.current) drawnAgain.current = abortOnReaderAct();
    drawnBefore.current = true;
    return () => {
      pageShown.current = false;
      drawnAgain.current?.abort();
      drawnAgain.current = undefined;
    };
  }, []);
  useEffect(() => {
    if (arrivedFor.current === following) return;
    arrivedFor.current = following;
    if (!pageShown.current || focusOnDocument() || !focusIsLoose(body.current)) return;
    arrive(undefined);
  }, [arrive, following]);
  useEffect(() => {
    const listening = new AbortController();
    watchPageMainLandings((main) => {
      if (!pageShown.current || !main.contains(body.current)) return;
      const again = drawnAgain.current;
      drawnAgain.current = undefined;
      if (again === undefined || again.signal.aborted) return;
      again.abort();
      if (!focusIsLoose(body.current)) {
        addressActs?.current?.abort();
        return;
      }
      arrive(main);
    }, listening.signal);
    document.addEventListener(
      "focusout",
      (event) => {
        const held = opening.current;
        if (held.from === undefined || event.target !== held.from) return;
        if (event.relatedTarget !== null || document.activeElement === held.from) return;
        held.from = undefined;
        held.done = true;
        if (held.next !== undefined) cancelAnimationFrame(held.next.frame);
        held.next = undefined;
        addressActs?.current?.abort();
      },
      { capture: true, signal: listening.signal }
    );
    return () => listening.abort();
  }, [addressActs, arrive]);
  // biome-ignore lint/correctness/useExhaustiveDependencies: `arrival` is the trigger: each arrival on the page (`arrive`) starts a watch of the reader's acts of its own, and the watch reads nothing of it
  useEffect(() => {
    const settle = abortOnReaderAct(() => {
      opening.current.done = true;
      holdOnFocus.current = undefined;
      setUnplaced(undefined);
    });
    return () => settle.abort();
  }, [arrival]);
  // biome-ignore lint/correctness/useExhaustiveDependencies: `arrival` is the trigger: each arrival on the page (`arrive`) starts the opening again from the state it put in `opening`, which the effect reads from its ref
  useEffect(() => {
    const held = opening.current;
    if (held.done) return;
    if (!rootRow || targetId !== undefined) {
      held.done = true;
      return;
    }
    if (!readsSettled) return;
    if (held.failed === undefined && addressActs?.current?.signal.aborted === true) {
      held.done = true;
      return;
    }
    let waiting: { readonly id: string | undefined } | undefined;
    const waitingQuestion = (): string | undefined => {
      waiting ??= {
        id:
          held.question ??
          (branchAtMount.current === undefined && held.placed === undefined
            ? nodesInOrder(root).find((node) => node.type === "ask" && node.waiting)?.id
            : undefined),
      };
      return waiting.id;
    };
    if (held.failed === undefined || (held.failed && held.row?.isConnected === false)) {
      held.failed = retryLine !== -1 && waitingQuestion() === undefined;
    }
    const retry =
      held.failed && retryLine !== -1
        ? lines.current?.querySelectorAll<HTMLElement>(FAILED_READ_RETRY)[retryLine]
        : undefined;
    if (retry !== undefined) {
      if (held.landing?.signal.aborted === false && held.row === retry) return;
      if (!openingMayFocus(body.current, held.row)) {
        held.done = true;
        return;
      }
      held.row = retry;
      held.landing = {
        from: document.activeElement,
        signal: landOnRow(
          retry,
          onScreenHold,
          () => {
            held.done = true;
          },
          addressActs?.current?.signal
        ).signal,
      };
      return;
    }
    const question = waitingQuestion();
    const questionRow =
      question === undefined
        ? undefined
        : body.current?.querySelector<HTMLElement>(nodeRowSelectorOf(question));
    const active = document.activeElement;
    if (questionRow?.contains(active) === true) held.row = questionRow;
    const landingWaits = held.landing?.signal.aborted === false;
    const mayFocus = landingWaits
      ? focusIsLoose(body.current) ||
        active === held.landing?.from ||
        held.row?.contains(active) === true
      : openingMayFocus(body.current, held.row);
    if (!mayFocus) {
      held.done = true;
      return;
    }
    if (question !== undefined) {
      if (held.next !== undefined) cancelAnimationFrame(held.next.frame);
      held.next = undefined;
      const openedOn = held.question !== undefined;
      held.question = question;
      if (questionRow === null || questionRow === undefined) {
        const following = addressActs?.current?.signal;
        const stillOpening = (): boolean => {
          if (held.done) return false;
          if (following?.aborted === true || !openingMayFocus(body.current, held.row)) {
            held.done = true;
            return false;
          }
          return true;
        };
        if (!openedOn) {
          holdOnFocus.current = question;
          goToNode(question, stillOpening, following);
          return;
        }
        if (held.row?.isConnected !== false) return;
        held.row = undefined;
        holdOnFocus.current = question;
        unfoldTo(question, stillOpening, following);
        return;
      }
      if (questionRow.contains(active)) return;
      if (landingWaits && questionRow === held.row) return;
      held.row = questionRow;
      held.landing = {
        from: active,
        signal: landOnRow(questionRow, onScreenHold, undefined, addressActs?.current?.signal)
          .signal,
      };
      return;
    }
    const first = rows.find(
      (row) => row.kind === "node" && (held.placed === undefined || row.node.id === held.placed)
    );
    if (first?.kind !== "node") {
      if (held.placed !== undefined) {
        held.done = true;
        held.lost = true;
      }
      return;
    }
    const key = rowKeyOf(first);
    const placed = first.node.id;
    const row = body.current?.querySelector<HTMLElement>(rowSelectorOf(key));
    if (row === null || row === undefined || row === held.next?.row) return;
    if (held.next !== undefined) cancelAnimationFrame(held.next.frame);
    held.next = undefined;
    if (row === held.row) return;
    const following = addressActs?.current?.signal;
    const frame = requestAnimationFrame(() => {
      held.next = undefined;
      if (held.done || !row.isConnected) return;
      if (following?.aborted === true) {
        held.done = true;
        return;
      }
      if (!openingMayFocus(body.current, held.row)) {
        held.done = true;
        return;
      }
      held.row = row;
      held.placed = placed;
      openingRow.current = key;
      row.focus({ preventScroll: true });
      openingRow.current = undefined;
    });
    held.next = { frame, row };
  }, [
    addressActs,
    arrival,
    goToNode,
    readsSettled,
    retryLine,
    root,
    rootRow,
    rows,
    targetId,
    unfoldTo,
  ]);

  const presses = useRef(0);
  useEffect(() => {
    const listening = new AbortController();
    const count = () => {
      presses.current += 1;
    };
    for (const type of READER_PRESSES) {
      window.addEventListener(type, count, { capture: true, signal: listening.signal });
    }
    return () => listening.abort();
  }, []);
  const landedOn = useRef<{ readonly node: string; readonly presses: number } | undefined>(
    undefined
  );
  const heldRow = useRef<
    (FocusedRowNote & { readonly following: string; readonly root: TreeNode }) | undefined
  >(undefined);
  const editingRow = editing?.row;
  useEffect(() => {
    const tree = body.current;
    const order = rows.flatMap((row) => (row.kind === "node" ? [rowKeyOf(row)] : []));
    const held = heldRow.current;
    const openingLost = opening.current.lost === true;
    opening.current.lost = false;
    if (editingRow !== undefined && !order.includes(editingRow)) stopEditing();
    if (
      held !== undefined &&
      !order.includes(held.key) &&
      focusIsLoose(tree) &&
      opening.current.done &&
      landingAsked.current?.signal.aborted !== false
    ) {
      const landed = landedOn.current;
      const read = root !== held.root && following === held.following;
      const own = ownAct.current;
      const acted = own !== undefined && own.id === held.node;
      if (acted) ownAct.current = undefined;
      const caused =
        !read ||
        acted ||
        (landed !== undefined && landed.node === held.node && landed.presses === presses.current);
      if (caused || openingLost) {
        const nearest = nearestRowIn(tree, order, held.index);
        if (nearest !== null) moveToRow(nearest);
      } else {
        leave();
        setFocusedNode(undefined);
      }
    }
    ownAct.current = noteAfterDraw(ownAct.current, root, editingRow);
    const focused = focusedRowNote(tree, order);
    heldRow.current = focused === undefined ? undefined : { ...focused, following, root };
  }, [editingRow, following, leave, root, rows, setFocusedNode, stopEditing]);

  const landing = writer?.landing?.in === "outline" ? writer.landing : undefined;
  const heldAtMount = useRef(landing);
  const landedFrom = useRef<LandingSight | undefined>(undefined);
  const reachWritten = useCallback(
    (id: string, mayFocus?: () => boolean) => {
      if (mayFocus?.() === false) return;
      landedOn.current = { node: id, presses: presses.current };
      reach(id, mayFocus);
    },
    [reach]
  );
  const latest = useRef({ reachWritten, reader, root, writer });
  latest.current = { reachWritten, reader, root, writer };
  useEffect(() => {
    const { writer: line } = latest.current;
    if (landing === undefined || line === undefined) return;
    if (landing === heldAtMount.current) {
      line.landed();
      return;
    }
    const parent = landingParent(root, landing.under);
    if (parent === undefined && !landing.leavesHistory) {
      line.landed();
      return;
    }
    if (landing.to === "self") {
      line.landed();
      if (parent !== undefined) reachWritten(parent.id, landing.mayFocus);
      return;
    }
    const look = newOwnNode(landing, landedFrom.current, parent?.children ?? [], reader);
    if ("sight" in look) {
      landedFrom.current = look.sight;
      return;
    }
    if (look.made === undefined) return;
    line.landed();
    reachWritten(look.made.id, landing.mayFocus);
  }, [landing, reachWritten, reader, root]);
  useEffect(() => {
    if (landing === undefined || landing === heldAtMount.current) return;
    const acted = abortOnReaderAct();
    const late = window.setTimeout(() => {
      const now = latest.current;
      now.writer?.landed();
      if (acted.signal.aborted) return;
      const parent = landingParent(now.root, landing.under);
      if (parent === undefined) return;
      const newest = parent.children
        .filter((child) => readerWrote(child, now.reader))
        .reduce<TreeNode | undefined>(
          (last, child) =>
            last === undefined || (child.at ?? "") >= (last.at ?? "") ? child : last,
          undefined
        );
      now.reachWritten((newest ?? parent).id, landing.mayFocus);
    }, LANDING_WAIT_MS);
    return () => {
      window.clearTimeout(late);
      acted.abort();
    };
  }, [landing]);

  const outline = (
    <div className="mb-3 flex min-w-0 flex-col">
      {}
      {failedReads.length === 0 ? null : (
        <div className="mb-2 flex min-w-0 flex-col gap-2" ref={lines}>
          {failedReads.map((read) => (
            <RefusedReadLine
              error={read.error}
              failure={read.failure}
              hashes={read.hashes}
              key={read.key}
              message={read.message}
              onRetry={read.retry}
              retrying={read.retrying}
              speaks={read.speaks}
            />
          ))}
        </div>
      )}
      {breadcrumb.length === 0 ? null : (
        <p
          className={`flex min-w-0 flex-wrap items-baseline gap-1 text-xs ${textMutedOnCanvas}`}
          ref={crumbLine}
        >
          {breadcrumb.map((above) => (
            <LineAct
              data-crumb={above.id}
              key={above.id}
              line="max-w-full xl:any-pointer-coarse:min-w-11"
              onClick={() => {
                const key = focusedRowIn(body.current)?.dataset.rowKey;
                const trail = rows.find((row) => rowKeyOf(row) === key)?.trail;
                if (trail !== undefined) unfoldPath(trail);
                zoomTo(above.id);
              }}
              tabIndex={-1}
              {...authorText}
            >
              <span className="block py-1 underline">
                {above.id === root.id ? above.id : <CrumbName node={above} />}
              </span>
            </LineAct>
          ))}
          <span {...pageChrome}>/</span>
        </p>
      )}
      <div
        aria-label={CONTROL_LABELS.tree}
        className="@container/issue-tree flex min-w-0 flex-col [&>[data-text-margin-row]]:grid [&>[data-text-margin-row]]:gap-3 @min-[56rem]/issue-tree:[&>[data-text-margin-row]]:grid-cols-[minmax(0,1fr)_minmax(260px,30%)]"
        data-address-reveal={focusReveal && targetId !== rootId ? targetId : undefined}
        onBlur={releaseFocus}
        onMouseDown={press.onMouseDown}
        ref={body}
        role="tree"
      >
        {}
        <ChangeDraftsProvider>
          <TreeRows
            artifacts={artifacts}
            context={context}
            cycle={cycle}
            editing={editing}
            focused={focused}
            isClosed={isClosed}
            onFocus={(row, node) => press.focus({ node, row })}
            onOpenDeeper={openDeeper}
            onPin={pin}
            onToggle={(node, expanded) => unfold(node.id, expanded !== true)}
            pinned={pinned}
            points={points}
            {...(report === undefined
              ? {}
              : { report: { line: report.line, row: report.row ?? tabStop } })}
            rows={rows}
            tabStop={tabStop}
            threads={threads}
            unplaced={editing?.row ?? unplaced}
            zoomRoot={zoomRoot}
          />
        </ChangeDraftsProvider>
      </div>
      {root.children.length === 0 && readsHeld && emptyLine !== undefined ? (
        <p className={`py-1 text-sm ${textMutedOnCanvas}`} {...pageChrome}>
          {emptyLine}
        </p>
      ) : null}
    </div>
  );
  return (
    <PublishedReferenceNames published={published}>
      <NoteOwnAct.Provider value={noteWrite}>{outline}</NoteOwnAct.Provider>
    </PublishedReferenceNames>
  );
}

const NO_FOLDS: ReadonlySet<string> = new Set();

const READER_PRESSES = ["keydown", "pointerdown", "pointerup", "click"] as const;

function withoutIds(ids: ReadonlySet<string>, drop: readonly string[]): ReadonlySet<string> {
  return new Set([...ids].filter((id) => !drop.includes(id)));
}

function CrumbName({ node }: { node: TreeNode }): ReactNode {
  const title = useNodeLine(node, { surface: "outline-crumb" });
  const deleted = postDeletion({ deleted_at: node.deletedAt, deleted_by: node.deletedBy });
  if (deleted !== null) return <DeletedLine deleted={deleted} />;
  return (
    <>
      {title.reads}
      {renderNodeLineName(title, node.type)}
      {title.line === undefined ? null : <EditedMark at={node.editedAt} marks={pageChrome} />}
    </>
  );
}

export function holdOnScreen(row: HTMLElement, untilScrolledAway = false): AbortController {
  const hold = abortOnReaderAct();
  if (typeof ResizeObserver === "undefined") return hold;
  const bodyHeight = () => document.body.getBoundingClientRect().height;
  let placedAtHeight = bodyHeight();
  const grown = new ResizeObserver(() => {
    placedAtHeight = bodyHeight();
    if (row.contains(document.activeElement)) bringOnScreen(row);
    else hold.abort();
  });
  grown.observe(document.body);
  hold.signal.addEventListener("abort", () => grown.disconnect());
  if (untilScrolledAway) {
    const scrolled = () => {
      if (bodyHeight() === placedAtHeight && !inRoom(row)) hold.abort();
    };
    window.addEventListener("scroll", scrolled, { passive: true, signal: hold.signal });
  }
  return hold;
}

export function landOnRow(
  row: HTMLElement,
  held: RefObject<AbortController | undefined>,
  landed?: () => void,
  acts?: AbortSignal
): AbortController {
  const landing = abortOnReaderAct();
  if (acts?.aborted === true) {
    landing.abort();
    return landing;
  }
  held.current?.abort();
  held.current = landing;
  acts?.addEventListener("abort", () => landing.abort(), { once: true, signal: landing.signal });
  const from = document.activeElement;
  const frame = requestAnimationFrame(() => {
    landing.abort();
    if (!row.isConnected) return;
    const now = document.activeElement;
    const stays = now === from || focusOnDocument() || isHandedFocus(now);
    if (!stays && now?.contains(row) !== true) return;
    focusForFollowing(acts, row, { preventScroll: true });
    if (acts?.aborted === true || !row.contains(document.activeElement)) return;
    landed?.();
    bringOnScreen(row);
    holdInPlaceOf(row, held);
  });
  landing.signal.addEventListener("abort", () => cancelAnimationFrame(frame));
  return landing;
}

function holdInPlaceOf(
  row: HTMLElement,
  held: RefObject<AbortController | undefined>,
  untilScrolledAway = false
): void {
  held.current?.abort();
  held.current = holdOnScreen(row, untilScrolledAway);
}

function firstLineOnScreen(row: HTMLElement): boolean {
  const line = (
    row.querySelector<HTMLElement>("[data-node-bullet]") ?? row
  ).getBoundingClientRect();
  const published = getComputedStyle(document.documentElement);
  const band = Number.parseFloat(published.getPropertyValue(IDENTITY_HEIGHT_PROPERTY)) || 0;
  const foot = Number.parseFloat(published.getPropertyValue(FOOT_HEIGHT_PROPERTY)) || 0;
  return line.top >= band && line.bottom <= window.innerHeight - foot;
}

function openingMayFocus(tree: HTMLElement | null, focused: HTMLElement | undefined): boolean {
  return focusIsLoose(tree)
    ? focused?.isConnected !== true
    : focused?.contains(document.activeElement) === true;
}

function landingParent(
  root: TreeNode,
  under: { readonly id: string; readonly kind: string } | undefined
): TreeNode | undefined {
  return under === undefined ? root : pathToTarget(root, { id: under.id, kind: "item" })?.at(-1);
}

export function focusedNodeOf(node: TreeNode): FocusedNode {
  const item = conversationItem(node);
  return {
    ...(node.author === undefined ? {} : { author: node.author }),
    id: node.id,
    ...(item === undefined ? {} : { item }),
    ...(node.reference === undefined ? {} : { reference: node.reference }),
    ...(node.source === undefined ? {} : { source: node.source }),
    ...(node.state === undefined ? {} : { state: nodeStateWord(node.state) }),
    text: node.text,
    ...(node.tree === undefined ? {} : { tree: node.tree }),
    type: node.type,
  };
}

export function useReleaseFocus({
  editing,
  onLeave,
}: {
  readonly editing: boolean;
  readonly onLeave: () => void;
}): (event: { currentTarget: HTMLElement; relatedTarget: EventTarget | null }) => void {
  const setFocusedNode = useSetFocusedNode();
  const left = useRef<HTMLElement | null>(null);
  const leave = useRef(onLeave);
  leave.current = onLeave;
  const leftEditing = useRef<HTMLElement | null>(null);
  const press = useRef<Press | undefined>(undefined);
  const inBox = useRef<AbortController | undefined>(undefined);
  useEffect(() => {
    const release = () => {
      const tree = left.current;
      if (tree === null) return;
      left.current = null;
      if (!tree.contains(document.activeElement)) leave.current();
    };
    const closeOnEscape = (event: KeyboardEvent) => {
      if (event.key === "Escape") release();
    };
    const listening = new AbortController();
    window.addEventListener("keydown", closeOnEscape, { capture: true, signal: listening.signal });
    press.current = trackPress({ onEnd: release, signal: listening.signal, starts: ["mousedown"] });
    return () => {
      listening.abort();
      inBox.current?.abort();
    };
  }, []);
  const keepFacts = useCallback(
    function keep(tree: HTMLElement, to: EventTarget | null) {
      inBox.current?.abort();
      if (to instanceof Node && tree.contains(to)) return;
      if (to instanceof Element && to.closest(DETAILS_OR_PHONE_THREAD) !== null) return;
      const box = to instanceof Element ? to.closest<HTMLElement>(KEEPS_FACTS) : null;
      if (box === null) {
        setFocusedNode(undefined);
        return;
      }
      const watch = new AbortController();
      inBox.current = watch;
      const inTheBox = (next: EventTarget | null) => next instanceof Node && box.contains(next);
      box.addEventListener(
        "focusout",
        (event) => {
          const next = event.relatedTarget;
          if (inTheBox(next)) return;
          if (next !== null) {
            keep(tree, next);
            return;
          }
          queueMicrotask(() => {
            const settled = document.activeElement;
            if (!watch.signal.aborted && !inTheBox(settled)) keep(tree, settled);
          });
        },
        { signal: watch.signal }
      );
    },
    [setFocusedNode]
  );
  const letGo = useCallback(
    (tree: HTMLElement, to: EventTarget | null) => {
      if (to instanceof Node && tree.contains(to)) return;
      if (press.current?.pressing !== true) {
        left.current = null;
        onLeave();
      } else {
        left.current = tree;
      }
      keepFacts(tree, to);
    },
    [keepFacts, onLeave]
  );
  useEffect(() => {
    const tree = leftEditing.current;
    if (editing || tree === null) return;
    leftEditing.current = null;
    letGo(tree, document.activeElement);
  }, [editing, letGo]);
  return useCallback(
    (event: { currentTarget: HTMLElement; relatedTarget: EventTarget | null }) => {
      if (isBlurringKeptSlot()) return;
      if (editing) {
        leftEditing.current = event.currentTarget;
        return;
      }
      letGo(event.currentTarget, event.relatedTarget);
    },
    [editing, letGo]
  );
}

export const ZOOMED_TREE_QUERY = "not all and (min-width: 64rem)";

export interface OutlineRequest {
  readonly focusBranch: boolean;
  readonly id: string | undefined;
  readonly seq: number;
}
