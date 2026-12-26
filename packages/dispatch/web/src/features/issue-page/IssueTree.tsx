import { useQuery } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { type Location, useLocation, useNavigate } from "react-router-dom";

import { whoAmIQuery } from "../../api/queries";
import type { Artifact, DisplayTree } from "../../api/types";
import { abortOnReaderAct, focusForFollowing } from "../../components/reader-acts";
import {
  cancelOpeningCheckpoint,
  holdOpeningCheckpoint,
  noteOpening,
  openingIdentity,
  runOpeningFrame,
} from "../../lib/opening-diagnostic";
import { textMutedOnCanvas } from "../../theme/classes";
import { EditedMark } from "../refs/PostMarks";
import { buildIssuePath, parseIssuePath } from "../refs/page-routes";
import { postDeletion } from "../refs/post-marks";
import { PublishedReferenceNames, type PublishedReferences } from "../refs/reference-names";
import { EVENT_FRESH } from "../refs/reference-target";
import {
  focusIsLoose,
  focusOnDocument,
  isPageMainFocus,
  ownPageMainFocus,
  watchFocusLeaving,
} from "../shell/roving";
import { useMediaQuery } from "../shell/useDialog";
import { pointMarks } from "./current-point";
import { ChangeDraftsProvider } from "./DecisionActions";
import { type FocusedNode, isBlurringKeptSlot, useSetFocusedNode } from "./focused-node";
import {
  bringOnScreen,
  FOOT_BOX,
  FOOT_HEIGHT_PROPERTY,
  IDENTITY_HEIGHT_PROPERTY,
} from "./identity-block";
import { pathToTarget } from "./issue-address";
import type { TreeNode } from "./issue-tree";
import { DETAILS_ATTRIBUTE } from "./margin-slot";
import { DeletedLine, lineOrKindWord, useNodeLine } from "./node-line";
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
import { FailedReadLine } from "./slots/failed-read-line";
import { continuesFollowing, useFollowing } from "./slots/following";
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
  NARROW_LEVELS,
  NOTHING_OPENED,
  type OpenedBranches,
  pathTo,
  treeRows,
  zoomBreadcrumb,
} from "./tree-fold";
import { everythingOpened, nodesInOrder, rowKeyOf } from "./tree-keys";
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
  const [wanted, setWanted] = useState<{ id: string; mayFocus?: () => boolean }>();
  const [zoomMade, setZoomMade] = useState<{ readonly lined: boolean }>();
  const [report, setReport] = useState<{ readonly line: string; readonly row?: string }>();
  const zoomed = useMediaQuery(ZOOMED_TREE_QUERY) && rootRow;
  const setFocusedNode = useSetFocusedNode();
  const writer = useOutlineWriter();
  const navigate = useNavigate();
  const location = useLocation();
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

  const target = reveal?.at(-1);
  const landingKey = target === undefined ? undefined : `${addressKey ?? ""}:${target.id}`;
  const [zoomLeftFor, setZoomLeftFor] = useState<string | undefined>(undefined);
  if (focusReveal && landingKey !== zoomLeftFor) {
    setZoomLeftFor(landingKey);
    if (landingKey !== undefined && zoom !== undefined && !reveal?.some((up) => up.id === zoom)) {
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
  const rootedPath = (rootedAt === undefined || rootedAt === root.id
    ? undefined
    : pathTo(root, rootedAt)) ?? [root];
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
  const rows =
    head?.kind === "node" && head.node.id === root.id
      ? drawn.slice(1).map((row) => ({ ...row, level: row.level - 1 }))
      : drawn;
  const breadcrumb: readonly TreeNode[] =
    rootedAt === undefined ? [] : zoomBreadcrumb(root, rootedAt);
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
      setZoom(id);
      const lined = id !== rootId;
      const row = focusedRowIn(body.current);
      zoomLanding.current = lined;
      zoomKept.current = lined ? null : row;
      setZoomMade({ lined });
      setUnplaced(lined ? row?.dataset.rowKey : undefined);
    },
    [rootId]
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
    (id: string, mayFocus?: () => boolean): readonly string[] => {
      const above = (pathTo(root, id) ?? []).slice(0, -1).map((node) => node.id);
      unfoldPath(above);
      setWanted({ id, mayFocus });
      return above;
    },
    [root, unfoldPath]
  );
  const goToNode = useCallback(
    (id: string, mayFocus?: () => boolean) => {
      const above = unfoldTo(id, mayFocus);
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
    body.current?.querySelector<HTMLElement>(nodeRowSelectorOf(wanted.id))?.focus();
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
      setZoom(request.id);
      setWanted({ id: request.id });
      return;
    }
    setZoom(undefined);
    if (request.id !== undefined) goToNode(request.id);
  }, [goToNode, request, takeRequest]);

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
    onOpenDeeper: openDeeper,
    onPin: pin,
    onReport: reportHere,
    onReveal: goToNode,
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

  const taken = useRef<{ readonly acts: AbortController; readonly key: string } | undefined>(
    undefined
  );
  useEffect(() => () => taken.current?.acts.abort(), []);
  const landingAsked = useRef<
    { readonly row: HTMLElement; readonly signal: AbortSignal } | undefined
  >(undefined);
  const targetId = target?.id;
  useEffect(() => {
    if (landingKey === undefined || targetId === undefined || !focusReveal) return;
    const held = taken.current?.key === landingKey ? taken.current : undefined;
    const loose = focusIsLoose(body.current);
    if (held !== undefined && (held.acts.signal.aborted || !loose)) return;
    const selector =
      targetId === rootId
        ? tabStop === undefined
          ? undefined
          : rowSelectorOf(tabStop)
        : rows.some((row) => row.kind === "node" && row.node.id === targetId)
          ? nodeRowSelectorOf(targetId)
          : undefined;
    const row = selector === undefined ? null : body.current?.querySelector<HTMLElement>(selector);
    if (row === null || row === undefined) return;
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
    landingKey,
    landingReport,
    reportHere,
    rootId,
    rows,
    tabStop,
    targetId,
  ]);

  const opening = useRef<Opening>({ addressKey, done: false, location });
  const [mainHandoff, setMainHandoff] = useState<Location>();
  useLayoutEffect(() => {
    const previous = opening.current;
    noteOpening("opening-arrival", {
      addressKey,
      arrival: openingIdentity(location),
      continued: continuesFollowing(location, previous.addressKey),
      previous: openingState(previous),
    });
    if (previous.location !== location) {
      if (continuesFollowing(location, previous.addressKey)) previous.location = location;
      else {
        previous.done = true;
        const droppedRow =
          parseIssuePath(previous.location.pathname)?.key === rootId &&
          parseIssuePath(location.pathname)?.key === rootId &&
          heldRow.current !== undefined &&
          body.current?.querySelector(rowSelectorOf(heldRow.current.key)) === null &&
          focusIsLoose(body.current);
        if (holdOnFocus.current === previous.question) holdOnFocus.current = undefined;
        const key = previous.row?.dataset.rowKey;
        if (key !== undefined) setUnplaced((unplaced) => (unplaced === key ? undefined : unplaced));
        cancelOpening(previous);
        opening.current = { addressKey, done: droppedRow, location };
        noteOpening("opening-renewed", {
          previous: openingState(previous),
          current: openingState(opening.current),
        });
      }
    }
    const held = opening.current;
    noteOpening("opening-terminalizer-arm", {
      ...openingState(held),
      arrival: openingIdentity(location),
    });
    held.addressKey = addressKey;
    if (held.from === undefined) held.from = document.activeElement;
    const end = () => {
      if (opening.current !== held) return;
      noteOpening("opening-terminalize", openingState(held));
      held.done = true;
      const key = held.row?.dataset.rowKey;
      cancelOpening(held);
      if (holdOnFocus.current === held.question) holdOnFocus.current = undefined;
      if (key !== undefined) setUnplaced((unplaced) => (unplaced === key ? undefined : unplaced));
      noteOpening("opening-terminalized", openingState(held));
    };
    const settle = abortOnReaderAct(() => {
      noteOpening("opening-reader-act", openingState(held));
      end();
    });
    const followingActs = addressActs?.current;
    if (followingActs?.signal.aborted === true) end();
    else {
      followingActs?.signal.addEventListener("abort", end, { once: true, signal: settle.signal });
    }
    const main = body.current?.closest("main") ?? null;
    let observing = true;
    const stop = watchFocusLeaving((into) => {
      if (opening.current !== held || held.done) return true;
      if (isPageMainFocus(into, location)) {
        setMainHandoff(location);
        return true;
      }
      if (held.row?.contains(into) === true || held.next?.row.contains(into) === true) return true;
      if (
        held.row === undefined &&
        held.question !== undefined &&
        holdOnFocus.current === held.question
      ) {
        const row = body.current?.querySelector<HTMLElement>(nodeRowSelectorOf(held.question));
        if (row?.contains(into) === true) {
          held.row = row;
          return true;
        }
      }
      if (held.row?.isConnected === false && into === document.body) return true;
      return (
        held.row === undefined &&
        (into === held.from ||
          (into instanceof Element &&
            into !== main &&
            body.current !== null &&
            into.contains(body.current)))
      );
    }, end);
    const blur = (event: FocusEvent) => {
      const from = event.target;
      if (
        event.relatedTarget !== null ||
        !(from instanceof Element) ||
        (held.row?.contains(from) !== true && from !== held.from)
      ) {
        return;
      }
      queueMicrotask(() => {
        if (observing && from.isConnected) end();
      });
    };
    document.addEventListener("focusout", blur, true);
    const release =
      main !== null &&
      rootRow &&
      targetId === undefined &&
      parseIssuePath(location.pathname)?.key === rootId
        ? ownPageMainFocus(main, location, () => {
            if (opening.current !== held) return false;
            if (
              held.done ||
              addressActs?.current?.signal.aborted === true ||
              (held.row?.isConnected === true &&
                !held.row.contains(document.activeElement) &&
                held.landing?.acts.signal.aborted !== false)
            ) {
              end();
              return true;
            }
            if (held.row?.isConnected === true && held.row.contains(document.activeElement)) {
              return true;
            }
            setMainHandoff(location);
            return false;
          })
        : undefined;
    return () => {
      noteOpening("opening-terminalizer-cleanup", openingState(held));
      observing = false;
      release?.();
      stop();
      settle.abort();
      document.removeEventListener("focusout", blur, true);
      cancelOpening(held);
    };
  }, [addressActs, addressKey, location, rootId, rootRow, targetId]);
  useEffect(() => {
    const held = opening.current;
    const detail = () => ({
      ...openingState(held),
      addressKey,
      arrival: openingIdentity(location),
      current: opening.current === held,
      failedReads: failedReads.map((read) => read.key),
      readsHeld,
      readsSettled,
      rootId,
      rootRow,
      rows: rows.flatMap((row) => (row.kind === "node" ? [row.node.id] : [])),
      signal: openingIdentity(addressActs?.current?.signal),
      signalAborted: addressActs?.current?.signal.aborted,
      targetId,
      tree: body.current,
    });
    const blocked = (reason: string) =>
      noteOpening("opening-blocked-before-checkpoint", { ...detail(), reason });
    noteOpening("opening-effect", detail());
    if (held.done) {
      blocked("terminal");
      return;
    }
    if (
      !rootRow ||
      targetId !== undefined ||
      (addressKey !== undefined && parseIssuePath(location.pathname)?.key !== rootId)
    ) {
      blocked("ineligible-address");
      held.done = true;
      return;
    }
    if (!readsSettled) {
      blocked("reads-pending");
      return;
    }
    const continueOpening = () => {
      noteOpening("opening-checkpoint-release", detail());
      if (opening.current !== held || held.done) {
        noteOpening("opening-release-stale-or-terminal", detail());
        return;
      }
      if (held.failed === undefined && addressActs?.current?.signal.aborted === true) {
        held.done = true;
        noteOpening("opening-cancel-following", detail());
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
        if (held.landing?.acts.signal.aborted === false && held.row === retry) return;
        if (!openingMayFocus(body.current, held.row)) {
          if (held.row === undefined && document.activeElement === held.from) return;
          noteOpening("opening-cancel-retry-focus", detail());
          held.done = true;
          return;
        }
        held.row = retry;
        held.landing = {
          from: document.activeElement,
          acts: landOnRow(
            retry,
            onScreenHold,
            () => {
              if (opening.current === held) held.done = true;
            },
            addressActs?.current?.signal
          ),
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
      const landingWaits = held.landing?.acts.signal.aborted === false;
      const mayFocus = landingWaits
        ? focusIsLoose(body.current) ||
          active === held.landing?.from ||
          held.row?.contains(active) === true
        : openingMayFocus(body.current, held.row);
      if (!mayFocus) {
        if (held.row === undefined && active === held.from) return;
        noteOpening("opening-cancel-effect-focus", detail());
        held.done = true;
        return;
      }
      if (question !== undefined) {
        if (held.next !== undefined) cancelAnimationFrame(held.next.frame);
        held.next = undefined;
        const openedOn = held.question !== undefined;
        held.question = question;
        if (questionRow === null || questionRow === undefined) {
          if (!openedOn) {
            holdOnFocus.current = question;
            goToNode(question, () => opening.current === held && !held.done);
            return;
          }
          if (held.row?.isConnected !== false) return;
          held.row = undefined;
          holdOnFocus.current = question;
          unfoldTo(question, () => opening.current === held && !held.done);
          return;
        }
        if (questionRow.contains(active)) return;
        if (landingWaits && questionRow === held.row) return;
        held.row = questionRow;
        held.landing = {
          acts: landOnRow(questionRow, onScreenHold, undefined, addressActs?.current?.signal),
          from: active,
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
      const frameDetail = { ...detail(), row };
      noteOpening("tree-frame-schedule", frameDetail);
      const frame = requestAnimationFrame(() =>
        runOpeningFrame(() => {
          if (opening.current !== held) {
            noteOpening("tree-frame-stale", detail());
            return;
          }
          held.next = undefined;
          if (held.done || addressActs?.current?.signal.aborted === true || !row.isConnected) {
            noteOpening("tree-frame-refused", { ...detail(), row });
            return;
          }
          if (!openingMayFocus(body.current, held.row)) {
            noteOpening("tree-frame-focus-refused", { ...detail(), row });
            held.done = true;
            return;
          }
          held.row = row;
          held.placed = placed;
          openingRow.current = key;
          try {
            focusForFollowing(addressActs?.current?.signal, row, { preventScroll: true });
            noteOpening("tree-frame-focused", {
              ...detail(),
              focused: row.contains(document.activeElement),
              row,
            });
          } finally {
            openingRow.current = undefined;
          }
        }, frameDetail)
      );
      held.next = { frame, row };
    };
    if (holdOpeningCheckpoint(continueOpening, detail())) {
      return () => cancelOpeningCheckpoint(continueOpening);
    }
    continueOpening();
  }, [
    addressActs,
    addressKey,
    goToNode,
    location,
    mainHandoff,
    readsSettled,
    retryLine,
    root,
    rootId,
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
  const following = useFollowing();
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
            <FailedReadLine
              failure={read.failure}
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
            <button
              className="dispatch-inline-link min-h-0! min-w-0! max-w-full py-1 text-left underline [overflow-wrap:anywhere]"
              data-crumb={above.id}
              key={above.id}
              onClick={() => {
                const key = focusedRowIn(body.current)?.dataset.rowKey;
                const trail = rows.find((row) => rowKeyOf(row) === key)?.trail;
                if (trail !== undefined) unfoldPath(trail);
                zoomTo(above.id);
              }}
              onMouseDown={(event) => event.preventDefault()}
              tabIndex={-1}
              type="button"
              {...authorText}
            >
              {above.id === root.id ? above.id : <CrumbName node={above} />}
            </button>
          ))}
          <span {...pageChrome}>/</span>
        </p>
      )}
      <div
        aria-label={CONTROL_LABELS.tree}
        className="flex min-w-0 flex-col"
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

interface Opening {
  addressKey: string | undefined;
  done: boolean;
  failed?: boolean;
  from?: Element | null;
  landing?: { readonly acts: AbortController; readonly from: Element | null };
  location: Location;
  lost?: boolean;
  next?: { readonly frame: number; readonly row: HTMLElement };
  placed?: string;
  question?: string;
  row?: HTMLElement;
}

function openingState(opening: Opening): Record<string, unknown> {
  return {
    addressKey: opening.addressKey,
    done: opening.done,
    failed: opening.failed,
    from: opening.from,
    grant: openingIdentity(opening),
    landing: openingIdentity(opening.landing?.acts),
    landingAborted: opening.landing?.acts.signal.aborted,
    landingFrom: opening.landing?.from,
    location: openingIdentity(opening.location),
    locationKey: opening.location.key,
    locationPath: `${opening.location.pathname}${opening.location.search}${opening.location.hash}`,
    lost: opening.lost,
    nextFrame: opening.next?.frame,
    nextRow: opening.next?.row,
    placed: opening.placed,
    question: opening.question,
    row: opening.row,
  };
}

function cancelOpening(opening: Opening): void {
  noteOpening("opening-cancel-work", openingState(opening));
  if (opening.next !== undefined) cancelAnimationFrame(opening.next.frame);
  opening.next = undefined;
  const landing = opening.landing?.acts;
  if (landing?.signal.aborted === false) {
    landing.abort();
    if (opening.row?.contains(document.activeElement) !== true) opening.row = undefined;
  }
  opening.landing = undefined;
}

function withoutIds(ids: ReadonlySet<string>, drop: readonly string[]): ReadonlySet<string> {
  return new Set([...ids].filter((id) => !drop.includes(id)));
}

function CrumbName({ node }: { node: TreeNode }): ReactNode {
  const { line, reads } = useNodeLine(node, { surface: "outline-crumb" });
  const deleted = postDeletion({ deleted_at: node.deletedAt, deleted_by: node.deletedBy });
  if (deleted !== null) return <DeletedLine deleted={deleted} />;
  return (
    <>
      {reads}
      {lineOrKindWord(line, node.type)}
      {line === undefined ? null : <EditedMark at={node.editedAt} marks={pageChrome} />}
    </>
  );
}

export function holdOnScreen(row: HTMLElement): AbortController {
  const hold = abortOnReaderAct();
  if (typeof ResizeObserver === "undefined") return hold;
  const grown = new ResizeObserver(() => {
    if (row.contains(document.activeElement)) bringOnScreen(row);
    else hold.abort();
  });
  grown.observe(document.body);
  hold.signal.addEventListener("abort", () => grown.disconnect());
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
    if (now !== from && !focusOnDocument() && now?.contains(row) !== true) return;
    focusForFollowing(acts, row, { preventScroll: true });
    if (row.contains(document.activeElement)) landed?.();
    bringOnScreen(row);
    holdInPlaceOf(row, held);
  });
  landing.signal.addEventListener("abort", () => cancelAnimationFrame(frame));
  return landing;
}

function holdInPlaceOf(row: HTMLElement, held: RefObject<AbortController | undefined>): void {
  held.current?.abort();
  held.current = holdOnScreen(row);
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
      if (to instanceof Element && to.closest(`[${DETAILS_ATTRIBUTE}]`) !== null) return;
      const box = to instanceof Element ? to.closest<HTMLElement>(FOOT_BOX) : null;
      if (box === null) {
        setFocusedNode(undefined);
        return;
      }
      const watch = new AbortController();
      inBox.current = watch;
      box.addEventListener(
        "focusout",
        (event) => {
          const next = event.relatedTarget;
          if (!(next instanceof Node && box.contains(next))) keep(tree, next);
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
