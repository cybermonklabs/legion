import type { IssueDetails, UserState } from "@legion/contracts";
import { itemFromSearch } from "@legion/contracts/dispatch-href";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useCallback, useContext, useEffect, useRef, useState } from "react";
import {
  NavigationType,
  UNSAFE_NavigationContext,
  useLocation,
  useNavigate,
  useNavigationType,
} from "react-router-dom";
import { primarySpec } from "../../api/issue-cache";
import { issueAsksQuery } from "../../api/queries";
import { useDelayedFocus } from "../../components/reader-acts";
import { moveTheBox, nearestScroll, placeInView, whereTheReaderIs } from "../doc/readers-place";
import { keptConversationSwitch } from "../issue/conversation-switch";
import { stateForIssue } from "../issue/pins";
import { type ItemRoute, isItemRoute } from "../issue/useItemLanding";
import { buildIssuePath, type IssueRoute, parseIssuePath } from "../refs/page-routes";
import { EVENT_FRESH } from "../refs/reference-queries";
import { useKeymap } from "../shell/keymap";
import { isPageMainFocus } from "../shell/roving";
import { PHONE_VIEWPORT_QUERY } from "../shell/useDialog";
import { claimBox, overlaps, ownScrollMark, rewatch, watchedIn } from "../shell/viewport-watch";
import { historyIds, issueAsks, isThreadsOnly } from "./agents-only";
import { DETAILS_ROW_ATTRIBUTE, useOpenDetailsAt } from "./details-rows";
import { FocusedNodeFacts } from "./FocusedNodeFacts";
import { type FocusedNode, useFocusedNode } from "./focused-node";
import { useHandoffFold } from "./HistoryHandoff";
import { HistoryNewest } from "./HistoryNewest";
import {
  type AddressedHistory,
  type AddressedTurn,
  HISTORY_HEADING_LANDED_EVENT,
} from "./history-landing";
import { IssueHistory } from "./IssueHistory";
import { type IssueAddress, issueAddress } from "./issue-address";
import { LegionBlock, LegionRunsFollower } from "./LegionBlock";
import { DETAILS_ATTRIBUTE, useMarginDrawer } from "./margin-slot";
import { CONTROL_LABELS } from "./page-words";
import { detailsDialogOpeningFocus, useFollowingReaderActs } from "./reader-acts";
import { scrollingAncestor } from "./scroll-box";
import { type ContinuedFollowing, useFollowing } from "./slots/following";
import { issueCommentsQuery, issueMessagesQuery } from "./useIssueTree";

export interface DetailsMoreProps {
  readonly issue: IssueDetails;
  readonly state: UserState | undefined;
}

const HISTORY = '[data-testid="issue-history"]';

const DRAWING_FRAMES = 20;

const FOCUS_FRAMES = 4;

const COLLABORATORS_ROW = `aside[${DETAILS_ATTRIBUTE}] [${DETAILS_ROW_ATTRIBUTE}="collaborators"]`;

const HISTORY_IN_DETAILS = `aside[${DETAILS_ATTRIBUTE}] ${HISTORY}`;

export function DetailsFocusedNode({ issue, state }: DetailsMoreProps): ReactNode {
  const focusedNode = useFocusedNode();
  const node: FocusedNode = focusedNode ?? { id: issue.key, text: issue.title, type: "issue" };
  return (
    <FocusedNodeFacts
      isClosed={issue.closed_at !== null}
      issueKey={issue.key}
      issueStatus={focusedNode === undefined ? issue.status : undefined}
      issueTitle={issue.title}
      node={node}
      state={state}
    />
  );
}

export function DetailsHistory({ issue, state }: DetailsMoreProps): ReactNode {
  const location = useLocation();
  const { hash, pathname, search } = location;
  const following = useFollowing();
  const navigate = useNavigate();
  const { navigator } = useContext(UNSAFE_NavigationContext);
  const route = parseIssuePath(pathname);
  const addressed =
    route === undefined ? undefined : issueAddress(route, search, hash, primarySpec(issue)?.slug);
  const named =
    route === undefined || addressed === undefined
      ? undefined
      : addressedItem(route, search, addressed);
  const [turn, setTurn] = useState<AddressedTurn | undefined>(undefined);
  const item = named !== undefined && turn?.following === following ? turn : undefined;
  const handoff: Extract<AddressedHistory, { kind: "handoff" }> | undefined =
    route?.kind === "handoff" ? { following, id: route.handoffId, kind: "handoff" } : undefined;
  const opensHistory = route?.kind === "activity" || handoff !== undefined || item !== undefined;
  const opensCollaborators = route?.kind === "collaborators";
  const opensPanel = opensCollaborators || opensHistory;
  const drawer = useMarginDrawer();
  const openDetails = drawer?.setOpen;
  const openDetailsAt = useOpenDetailsAt();
  const holdLandedPlace = useLandedPlaceHold(drawer?.open);
  const addressActs = useFollowingReaderActs();
  const watchAddress = useDelayedFocus();
  const watchChord = useDelayedFocus();
  const openedFor = useRef<string | undefined>(undefined);
  const openedShut = useRef(false);
  const navigationType = useNavigationType();
  const addressWait = useRef<AbortController | undefined>(undefined);
  const commandedAddress = useRef<
    { readonly source: typeof location; readonly address: string } | undefined
  >(undefined);
  useEffect(
    () => () => {
      addressWait.current?.abort();
      if (openedFor.current === following) openedFor.current = undefined;
    },
    [following]
  );
  useEffect(() => {
    if (openedFor.current === following) return;
    openedFor.current = opensPanel ? following : undefined;
    const command = commandedAddress.current;
    if (command !== undefined && command.source !== location) {
      commandedAddress.current = undefined;
      if (command.address === `${pathname}${search}${hash}`) return;
    }
    if (!opensPanel || openDetails === undefined || drawer?.closedByReader() === true) return;
    const landing = watchAddress(
      (into) =>
        isPageMainFocus(into) ||
        detailsDestination(
          into,
          opensCollaborators ? `${COLLABORATORS_ROW} button` : HISTORY_IN_DETAILS,
          drawer?.open === false
        ),
      addressActs.current?.signal
    );
    const expired = landing.signal.aborted;
    if (!expired || !window.matchMedia(PHONE_VIEWPORT_QUERY).matches) {
      if (expired && !drawer?.closedByReader()) drawer?.page?.leaveFocusOnNextOpen();
      if (drawer?.open === false) openedShut.current = true;
      openDetails(true, "automatic");
    }
    if (opensCollaborators) {
      const waiting = new AbortController();
      addressWait.current = waiting;
      requestAnimationFrame(() =>
        onceInDetails(
          COLLABORATORS_ROW,
          () => {
            openDetailsAt("collaborators", false, { focus: landing, reveal: waiting.signal });
            if (!landing.signal.aborted) holdLandedPlace(COLLABORATORS_ROW, FOCUS_FRAMES);
          },
          DRAWING_FRAMES,
          waiting,
          false
        )
      );
    }
  }, [
    addressActs,
    drawer,
    following,
    holdLandedPlace,
    hash,
    location,
    openDetails,
    openDetailsAt,
    opensCollaborators,
    opensPanel,
    pathname,
    search,
    watchAddress,
  ]);
  useEffect(() => {
    if (opensPanel || !openedShut.current) return;
    openedShut.current = false;
    if (navigationType === NavigationType.Pop) drawer?.setOpen(false, "automatic");
  }, [drawer, navigationType, opensPanel]);
  const drawsHistory = drawer?.open === true || opensHistory;
  const open = drawer === undefined || drawer.open;
  const lastReadSeq = stateForIssue(state, issue.key).last_read_seq;
  const visitMark = useRef<{ readonly issue: string; readonly seq: number } | undefined>(undefined);
  const held = visitMark.current?.issue === issue.key ? visitMark.current : undefined;
  if (state !== undefined && (held === undefined ? drawsHistory : lastReadSeq < held.seq)) {
    visitMark.current = { issue: issue.key, seq: lastReadSeq };
  }
  const fold = useHandoffFold(issue.key, handoff);
  const [shownWhole, setShownWhole] = useState<string | undefined>(undefined);
  if (opensHistory && shownWhole !== issue.key) setShownWhole(issue.key);
  const showAll = opensHistory || shownWhole === issue.key;
  const commandDetails = (kind: "activity" | "collaborators"): void => {
    const address = {
      pathname: buildIssuePath({ key: issue.key, kind }),
      search: keptConversationSwitch(search),
    };
    commandedAddress.current = { source: location, address: navigator.createHref(address) };
    if (drawer?.open === false) openedShut.current = true;
    if (kind === "collaborators") openDetailsAt("collaborators");
    navigate(address);
  };
  const showWholeHistory = () => {
    setShownWhole(issue.key);
    requestAnimationFrame(() =>
      document.querySelector<HTMLElement>(`${HISTORY_IN_DETAILS} h2`)?.focus()
    );
  };
  useKeymap("issue", [
    {
      effect: "moves the reader",
      id: "tab-activity",
      keys: "t v",
      label: CONTROL_LABELS.open_history,
      run: () => {
        const landing = watchChord((into) =>
          detailsDestination(into, HISTORY_IN_DETAILS, drawer?.open === false)
        );
        commandDetails("activity");
        openDetails?.(true, "reader");
        requestAnimationFrame(() => reachInDetails(HISTORY_IN_DETAILS, landing));
        holdLandedPlace(HISTORY_IN_DETAILS, DRAWING_FRAMES);
      },
    },
    {
      effect: "moves the reader",
      id: "tab-collaborators",
      keys: "t o",
      label: CONTROL_LABELS.open_collaborators,
      run: () => {
        commandDetails("collaborators");
        holdLandedPlace(COLLABORATORS_ROW, FOCUS_FRAMES);
      },
    },
  ]);
  return (
    <>
      {named === undefined ? null : (
        <AddressedHistoryTurn issue={issue} item={named} onTurn={setTurn} />
      )}
      {drawsHistory && !showAll ? (
        <HistoryNewest fold={fold} issue={issue} onShowAll={showWholeHistory} state={state} />
      ) : drawsHistory ? (
        <>
          {open ? (
            <>
              <LegionBlock issueKey={issue.key} />
              <LegionRunsFollower issueKey={issue.key} />
            </>
          ) : null}
          <IssueHistory
            activityFollowing={route?.kind === "activity" ? following : undefined}
            addressed={handoff}
            fold={fold}
            issue={issue}
            item={item}
            open={open}
            state={state}
            visitMark={visitMark.current?.issue === issue.key ? visitMark.current.seq : lastReadSeq}
          />
        </>
      ) : null}
    </>
  );
}

function addressedItem(
  route: IssueRoute,
  search: string,
  address: Pick<IssueAddress, "documentItem" | "target">
): ItemRoute | undefined {
  if (address.target?.kind !== "item" || address.documentItem !== undefined) return undefined;
  if (isItemRoute(route)) return route;
  const item = itemFromSearch(search);
  return item === null || item === undefined
    ? undefined
    : { id: item.id, key: route.key, kind: item.kind };
}

function AddressedHistoryTurn({
  issue,
  item,
  onTurn,
}: {
  issue: IssueDetails;
  item: ItemRoute;
  onTurn: (turn: AddressedTurn | undefined) => void;
}): null {
  const { key, open_asks: openAsks } = issue;
  const following = useFollowing();
  const navigate = useNavigate();
  const { data: asks } = useQuery({ ...issueAsksQuery(key), ...EVENT_FRESH });
  const { data: comments } = useQuery({ ...issueCommentsQuery(key), ...EVENT_FRESH });
  const { data: messages } = useQuery({ ...issueMessagesQuery(key), ...EVENT_FRESH });
  const record =
    item.kind === "message"
      ? messages?.find(
          (thread) =>
            isThreadsOnly(thread) &&
            [thread.message, ...(thread.replies ?? [])].some(({ id }) => id === item.id)
        )?.message.id
      : undefined;
  useEffect(() => {
    if (record === undefined) return;
    const to = buildIssuePath({ key, kind: "threads", record });
    const state: ContinuedFollowing = { continuedFrom: { address: to, following } };
    navigate(to, { replace: true, state });
  }, [following, key, navigate, record]);
  const inHistory =
    asks !== undefined &&
    comments !== undefined &&
    messages !== undefined &&
    historyIds(comments, messages, issueAsks(openAsks, asks)).has(item.id);
  useEffect(() => {
    if (!inHistory) return;
    onTurn({ following, id: item.id });
    return () => onTurn(undefined);
  }, [following, inHistory, item.id, onTurn]);
  return null;
}

function onceInDetails(
  selector: string,
  then: (found: HTMLElement) => void,
  left = DRAWING_FRAMES,
  landing?: AbortController,
  drawn = true
): void {
  if (landing?.signal.aborted === true) return;
  const found = document.querySelector<HTMLElement>(selector);
  if (found === null || (drawn && found.closest("[hidden]") !== null)) {
    if (left > 0)
      requestAnimationFrame(() => onceInDetails(selector, then, left - 1, landing, drawn));
    else landing?.abort();
    return;
  }
  then(found);
}

function reachInDetails(selector: string, landing: AbortController): void {
  onceInDetails(
    selector,
    (found) => {
      landing.abort();
      found.focus({ preventScroll: true });
      placeInView(found, { block: "nearest" });
    },
    DRAWING_FRAMES,
    landing
  );
}

function detailsDestination(into: Node, target: string, opening: boolean): boolean {
  return (
    into instanceof Element &&
    ((opening &&
      (into.matches(`aside[${DETAILS_ATTRIBUTE}] [data-testid="details-close"]`) ||
        detailsDialogOpeningFocus(into))) ||
      into === document.querySelector(target))
  );
}

function useLandedPlaceHold(open: boolean | undefined): (target: string, frames: number) => void {
  const release = useRef<(() => void) | undefined>(undefined);
  useEffect(() => {
    if (open === false) release.current?.();
  }, [open]);
  useEffect(() => () => release.current?.(), []);
  const drawn = open !== undefined;
  return useCallback(
    (target: string, frames: number) => {
      release.current?.();
      release.current = drawn ? holdLandedPlace(target, frames) : undefined;
    },
    [drawn]
  );
}

function holdLandedPlace(target: string, frames: number): () => void {
  let frame = 0;
  let stop: (() => void) | undefined;
  let landed: Element | undefined;
  const noteLanding = (event: Event) => {
    if (event.target instanceof Element) landed = event.target;
  };
  document.addEventListener(HISTORY_HEADING_LANDED_EVENT, noteLanding);
  function release(): void {
    cancelAnimationFrame(frame);
    document.removeEventListener(HISTORY_HEADING_LANDED_EVENT, noteLanding);
    stop?.();
    stop = undefined;
  }
  const findFocus = (left: number): void => {
    const control = document.activeElement;
    const focused =
      control instanceof HTMLElement && document.querySelector(target)?.contains(control) === true;
    if (!focused && left > 0) {
      frame = requestAnimationFrame(() => findFocus(left - 1));
      return;
    }
    document.removeEventListener(HISTORY_HEADING_LANDED_EVENT, noteLanding);
    if (!focused) return;
    const details = control.closest(`aside[${DETAILS_ATTRIBUTE}]`);
    const scroller = scrollingAncestor(control);
    if (
      scroller === null ||
      scroller === details ||
      (details !== null && !details.contains(scroller))
    ) {
      return;
    }
    let kept: number | null = null;
    let claim: (() => void) | undefined;
    const keepTop = () => {
      const at = control.getBoundingClientRect();
      kept = overlaps(at, scroller.getBoundingClientRect()) ? at.top : null;
      if (kept !== null) {
        claim ??= claimBox(scroller, release);
        return;
      }
      claim?.();
      claim = undefined;
    };
    const own = ownScrollMark();
    const scrollOwn = (by: number) => {
      const before = whereTheReaderIs(scroller);
      moveTheBox(scroller, by);
      own.move(before, whereTheReaderIs(scroller));
    };
    const landing = control.getBoundingClientRect();
    const view = scroller.getBoundingClientRect();
    if (landed !== undefined && control.contains(landed)) {
      const drift = landed.getBoundingClientRect().top - view.top;
      if (drift !== 0) scrollOwn(drift);
    } else if (landing.height <= view.height) {
      const by = nearestScroll(landing, view);
      if (by !== 0) scrollOwn(by);
    }
    keepTop();
    let watched: ReadonlySet<Element> = new Set();
    const watch = () => {
      const now = watchedIn(control, scroller);
      rewatch(sizes, watched, now);
      watched = now;
    };
    const sizes = new ResizeObserver(() => {
      if (document.activeElement !== control) {
        release();
        return;
      }
      watch();
      if (kept === null) return;
      const drift = control.getBoundingClientRect().top - kept;
      if (drift !== 0) scrollOwn(drift);
    });
    const scrolled = () => {
      if (!own.take(scroller.scrollTop)) keepTop();
    };
    watch();
    control.addEventListener("focusout", release);
    control.addEventListener(HISTORY_HEADING_LANDED_EVENT, keepTop);
    scroller.addEventListener("scroll", scrolled, { passive: true });
    stop = () => {
      own.end();
      claim?.();
      claim = undefined;
      sizes.disconnect();
      control.removeEventListener("focusout", release);
      control.removeEventListener(HISTORY_HEADING_LANDED_EVENT, keepTop);
      scroller.removeEventListener("scroll", scrolled);
    };
  };
  frame = requestAnimationFrame(() => {
    frame = requestAnimationFrame(() => findFocus(frames));
  });
  return release;
}
