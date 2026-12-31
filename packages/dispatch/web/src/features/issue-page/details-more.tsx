import {
  type FocusEvent,
  memo,
  type ReactNode,
  type Ref,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { UNSAFE_NavigationContext, useLocation, useNavigate } from "react-router-dom";

import { primarySpec } from "../../api/issue-cache";
import type { IssueDetails, UserState } from "../../api/types";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { focusForFollowing, useDelayedFocus } from "../../components/reader-acts";
import { ListMoreControl } from "../../components/ShowMore";
import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import { pageRowBorder } from "../../theme/classes";
import { pageInkText } from "../../theme/shell-classes";
import {
  moveTheBox,
  nearestScroll,
  placeInView,
  scrollportHeight,
  whereTheReaderIs,
} from "../doc/readers-place";
import { stateForIssue } from "../issue/pins";
import { SubscribedAgents, subscriberProperty } from "../issue/SubscribedAgents";
import { UNSUBSCRIBE_SENDING, unsubscribeFailure } from "../issue/unsubscribe-words";
import { buildIssuePath, type IssueRoute, parseIssuePath } from "../refs/page-routes";
import { ISSUE_SIDEBAR_SELECTOR, sidebarRowSelector } from "../issue/IssueSidebar";
import { useKeymap } from "../shell/keymap";
import { focusIsLoose, isPageMainFocus } from "../shell/roving";
import { PHONE_VIEWPORT_QUERY } from "../shell/useDialog";
import { claimBox, overlaps, ownScrollMark, rewatch, watchedIn } from "../shell/ViewportAnchor";
import { pressStillReaders } from "../writes/write-store";
import { outlineItemRoute, useAddressFallback, useAddressTarget } from "./address-target";
import { DetailsErrorLine, useRetryHandOff, useSaidFailure } from "./details-error";
import { useListPages } from "./details-leaves";
import { DETAILS_ROW_ATTRIBUTE, type DetailsRow, useOpenDetailsAt } from "./details-rows";
import { FocusedNodeFacts } from "./FocusedNodeFacts";
import { type FocusedNode, useFocusedNode } from "./focused-node";
import { useHandoffFold } from "./HistoryHandoff";
import { HistoryNewest } from "./HistoryNewest";
import {
  type AddressedHistory,
  type AddressedTurn,
  HISTORY_HEADING_LANDED_EVENT,
} from "./history-landing";
import { IssueCollaboratorList } from "./IssueCollaboratorList";
import { IssueHistory } from "./IssueHistory";
import { type IssueAddress, issueAddress } from "./issue-address";
import { LegionBlock, LegionRunsFollower } from "./LegionBlock";
import { DETAILS_ATTRIBUTE, useMarginDrawer } from "./margin-slot";
import { useOutlineReads } from "./outline-reads";
import { authorText, pageChrome } from "./page-structure";
import { CONTROL_LABELS, STATE_LINES } from "./page-words";
import { PROPERTY_LABELS } from "./property-labels";
import { detailsDialogOpeningFocus, useFollowingReaderActs } from "./reader-acts";
import { scrollingAncestor } from "./scroll-box";
import { useFollowing } from "./slots/following";
import { useIssueSubscribers } from "./useIssueSubscribers";

export interface DetailsMoreProps {
  readonly issue: IssueDetails;
  readonly state: UserState | undefined;
}

interface DrawnUnsubscribe {
  readonly control: HTMLButtonElement;
  readonly subscriber: string | undefined;
}

const HISTORY_REGION = `section[aria-label="${CONTROL_LABELS.history}"][tabindex="-1"]`;

const DRAWING_FRAMES = 20;

const FOCUS_FRAMES = 4;

const DETAILS_PANEL = `aside[${DETAILS_ATTRIBUTE}]`;
const DETAILS_COLLABORATORS = `${DETAILS_PANEL} [${DETAILS_ROW_ATTRIBUTE}="collaborators"]`;
const SIDEBAR_COLLABORATORS = `${ISSUE_SIDEBAR_SELECTOR} ${sidebarRowSelector(PROPERTY_LABELS.collaborators)}`;
const SIDEBAR_HISTORY = `${ISSUE_SIDEBAR_SELECTOR} ${HISTORY_REGION}`;

export function DetailsPeople({ issue }: DetailsMoreProps): ReactNode {
  const { pathname } = useLocation();
  const following = useFollowing();
  const opensCollaborators = parseIssuePath(pathname)?.kind === "collaborators";
  const collaboratorsFollowing = opensCollaborators ? following : undefined;
  return <PeopleRows collaboratorsFollowing={collaboratorsFollowing} issue={issue} />;
}

const PeopleRows = memo(function PeopleRows({
  collaboratorsFollowing,
  issue,
}: {
  readonly collaboratorsFollowing: string | undefined;
  readonly issue: IssueDetails;
}): ReactNode {
  const subscribers = useIssueSubscribers(issue.key);
  const refused = subscribers.unsubscribe.variables;
  const unsubscribeRefusal = useSaidFailure(subscribers.unsubscribe);
  const [subscribersOpen, setSubscribersOpen] = useState(false);
  const [collaboratorsOpen, setCollaboratorsOpen] = useState(collaboratorsFollowing !== undefined);
  useEffect(() => {
    if (collaboratorsFollowing !== undefined) setCollaboratorsOpen(true);
  }, [collaboratorsFollowing]);
  const subscribersRow = useRef<HTMLDivElement>(null);
  const subscribersControl = useRef<HTMLButtonElement>(null);
  const collaboratorsControl = useRef<HTMLButtonElement>(null);
  const subscriberPages = useListPages();
  const drawnUnsubscribes = (): readonly DrawnUnsubscribe[] =>
    [...(subscribersRow.current?.querySelectorAll("li") ?? [])].flatMap((row) => {
      const control = row.querySelector<HTMLButtonElement>(":scope > button");
      return control === null ? [] : [{ control, subscriber: row.dataset.detailsProperty }];
    });
  const writing = subscribers.unsubscribe.isPending ? refused : undefined;
  const afterRetry = () =>
    drawnUnsubscribes().find(
      ({ subscriber }) => writing !== undefined && subscriber === subscriberProperty(writing)
    )?.control ?? subscribersControl.current;
  const readRetry = useRetryHandOff(afterRetry);
  const writeRetry = useRetryHandOff(afterRetry);
  const focusInRow = useLeavingWatch<Element>();
  const unsubscribes = useRef<readonly DrawnUnsubscribe[]>([]);
  const unsubscribing = useRef<{ readonly press: WritePress; readonly session: string } | null>(
    null
  );
  useLayoutEffect(() => {
    const before = unsubscribes.current;
    const now = drawnUnsubscribes();
    unsubscribes.current = now;
    const pressed = unsubscribing.current;
    if (pressed === null) return;
    if (subscribers.unsubscribe.isError && !pressStillReaders(pressed.press)) {
      unsubscribing.current = null;
      return;
    }
    const at = before.findIndex(
      ({ subscriber }) => subscriber === subscriberProperty(pressed.session)
    );
    const gone = before[at]?.control;
    if (gone === undefined || gone.isConnected) return;
    unsubscribing.current = null;
    if (focusInRow.held() !== gone) return;
    focusInRow.take();
    if (!focusIsLoose(subscribersRow.current)) return;
    const removable = new Set(
      subscribers.rows.flatMap((row) => (row.removable ? [subscriberProperty(row.session_id)] : []))
    );
    const canPress = ({ subscriber }: DrawnUnsubscribe) =>
      subscriber !== undefined && removable.has(subscriber);
    const next = now.slice(at).find(canPress) ?? now.slice(0, at).reverse().find(canPress);
    (next?.control ?? subscribersControl.current)?.focus();
  });
  return (
    <>
      <WideRow
        onFocus={(event) =>
          focusInRow.start(event.target, (node) => subscribersRow.current?.contains(node) === true)
        }
        ref={subscribersRow}
      >
        <button
          aria-expanded={subscribersOpen}
          className={`flex min-h-11 items-center gap-2 rounded-lg text-sm font-medium md:min-h-8 ${pageInkText}`}
          onClick={() => setSubscribersOpen((open) => !open)}
          ref={subscribersControl}
          type="button"
          {...pageChrome}
        >
          <span>
            {subscribers.counted ? `${PROPERTY_LABELS.subscribers}:` : PROPERTY_LABELS.subscribers}
          </span>
          {subscribers.counted ? <span {...authorText}>{subscribers.rows.length}</span> : null}
        </button>
        {subscribersOpen ? (
          <>
            <SubscribedAgents
              drawn={subscriberPages.drawn}
              onUnsubscribe={(sessionId) => {
                unsubscribing.current = { press: pressOfWrite(), session: sessionId };
                subscribers.unsubscribe.mutate(sessionId);
              }}
              ownerLabel={issue.key}
              subscribers={subscribers.rows}
              unsubscribing={writing}
            />
            <ListMoreControl
              more={subscriberPages.more(subscribers.rows.length, {
                entry: (index) => subscribersRow.current?.querySelectorAll("li")[index],
              })}
            />
          </>
        ) : null}
        {subscribers.error ? (
          <DetailsErrorLine
            error={subscribers.failure}
            failure={subscribers.errorUpdateCount}
            message={STATE_LINES.subscribers_unreadable}
            onRetry={subscribers.refetch}
            {...readRetry}
            retrying={subscribers.fetching}
          />
        ) : null}
        {unsubscribeRefusal === null ? null : (
          <DetailsErrorLine
            failure={unsubscribeRefusal.count}
            message={unsubscribeFailure(unsubscribeRefusal.error)}
            onRetry={() => {
              if (!subscribers.unsubscribe.isPending) subscribers.unsubscribe.retry();
            }}
            refused={subscribers.unsubscribe.isPending ? UNSUBSCRIBE_SENDING : undefined}
            {...writeRetry}
          />
        )}
      </WideRow>
      <WideRow row="collaborators">
        <button
          aria-expanded={collaboratorsOpen}
          className={`flex min-h-11 items-center gap-2 rounded-lg text-sm font-medium md:min-h-8 ${pageInkText}`}
          onClick={() => setCollaboratorsOpen((open) => !open)}
          ref={collaboratorsControl}
          type="button"
          {...pageChrome}
        >
          <span>{PROPERTY_LABELS.collaborators}</span>
        </button>
        {collaboratorsOpen ? (
          <div className="w-full" {...authorText}>
            <IssueCollaboratorList issueKey={issue.key} owner={collaboratorsControl} />
          </div>
        ) : null}
      </WideRow>
    </>
  );
});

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

interface PanelLanding {
  readonly kind: "activity" | "collaborators";
  readonly focus: AbortController;
  readonly followSignal?: AbortSignal;
  readonly source: "automatic" | "reader";
  readonly turnId?: string;
  readonly waiting?: AbortController;
}

type HoldLandedPlace = (target: string, frames: number) => void;

export function SidebarHistory({
  issue,
  open,
  reveal,
  state,
}: DetailsMoreProps & { readonly open: boolean; readonly reveal: () => void }): ReactNode {
  const openSidebar = useCallback(
    ({ focus, followSignal, kind, source, turnId }: PanelLanding, hold: HoldLandedPlace) => {
      if (
        source === "automatic" &&
        focus.signal.aborted &&
        window.matchMedia(PHONE_VIEWPORT_QUERY).matches
      ) {
        return;
      }
      reveal();
      if (kind === "collaborators") {
        requestAnimationFrame(() => reachInPanel(`${SIDEBAR_COLLABORATORS} button`, focus));
        if (source === "automatic" && !focus.signal.aborted) {
          hold(SIDEBAR_COLLABORATORS, FOCUS_FRAMES);
        }
      } else if (source === "reader") {
        requestAnimationFrame(() => reachInPanel(SIDEBAR_HISTORY, focus));
      } else if (turnId !== undefined && !open) {
        const turn = `${SIDEBAR_HISTORY} article[data-history-item="${CSS.escape(turnId)}"][aria-current="true"]`;
        requestAnimationFrame(() =>
          reachAddressedTurn(`${turn} a[data-history-time]`, focus, followSignal)
        );
      }
    },
    [open, reveal]
  );
  return (
    <HistoryPanel
      collaboratorsRow={SIDEBAR_COLLABORATORS}
      historyTarget={SIDEBAR_HISTORY}
      issue={issue}
      open={open}
      reveal={openSidebar}
      showNewest
      state={state}
    />
  );
}

export function DetailsHistory({ issue, state }: DetailsMoreProps): ReactNode {
  const drawer = useMarginDrawer();
  const openDetailsAt = useOpenDetailsAt();
  const openDetails = useCallback(
    ({ focus, kind, source, waiting }: PanelLanding, hold: HoldLandedPlace) => {
      if (source === "reader") {
        if (kind === "collaborators") {
          openDetailsAt("collaborators");
        } else {
          drawer?.setOpen(true, "reader");
          requestAnimationFrame(() => reachInPanel(`${DETAILS_PANEL} ${HISTORY_REGION}`, focus));
        }
        return;
      }
      if (drawer === undefined) return;
      const expired = focus.signal.aborted;
      if (!expired || !window.matchMedia(PHONE_VIEWPORT_QUERY).matches) {
        if (expired && !drawer.closedByReader()) drawer.page?.leaveFocusOnNextOpen();
        drawer.setOpen(true, "automatic");
      }
      if (kind !== "collaborators" || waiting === undefined) return;
      requestAnimationFrame(() =>
        onceInPanel(
          DETAILS_COLLABORATORS,
          () => {
            openDetailsAt("collaborators", false, { focus, reveal: waiting.signal });
            if (!focus.signal.aborted) hold(DETAILS_COLLABORATORS, FOCUS_FRAMES);
          },
          DRAWING_FRAMES,
          waiting,
          false
        )
      );
    },
    [drawer, openDetailsAt]
  );
  return (
    <HistoryPanel
      collaboratorsRow={DETAILS_COLLABORATORS}
      historyTarget={`${DETAILS_PANEL} ${HISTORY_REGION}`}
      issue={issue}
      open={drawer?.open}
      openingFocus={drawer?.open === false ? detailsOpeningFocus : undefined}
      reveal={openDetails}
      scrollBoundary={DETAILS_PANEL}
      showNewest={false}
      state={state}
    />
  );
}

function HistoryPanel({
  collaboratorsRow,
  historyTarget,
  issue,
  open,
  openingFocus,
  reveal,
  scrollBoundary,
  showNewest,
  state,
}: DetailsMoreProps & {
  readonly collaboratorsRow: string;
  readonly historyTarget: string;
  readonly open: boolean | undefined;
  readonly openingFocus?: (into: Element) => boolean;
  readonly reveal: (landing: PanelLanding, hold: HoldLandedPlace) => void;
  readonly scrollBoundary?: string;
  readonly showNewest: boolean;
}): ReactNode {
  const location = useLocation();
  const { hash, pathname, search } = location;
  const following = useFollowing();
  const navigate = useNavigate();
  const { navigator } = useContext(UNSAFE_NavigationContext);
  const route = parseIssuePath(pathname);
  const addressed =
    route === undefined ? undefined : issueAddress(route, search, hash, primarySpec(issue)?.slug);
  const namesItem =
    route !== undefined &&
    addressed !== undefined &&
    outlineItemRoute(route, search, addressed) !== undefined;
  const [turn, setTurn] = useState<AddressedTurn | undefined>(undefined);
  const item = namesItem && turn?.following === following ? turn : undefined;
  const handoff: Extract<AddressedHistory, { kind: "handoff" }> | undefined =
    route?.kind === "handoff" ? { following, id: route.handoffId, kind: "handoff" } : undefined;
  const inHistory: AddressedHistory | undefined =
    handoff ?? (route?.kind === "steps" ? { following, kind: "steps" } : undefined);
  const opensHistory = route?.kind === "activity" || inHistory !== undefined || item !== undefined;
  const opensCollaborators = route?.kind === "collaborators";
  const opensPanel = opensCollaborators || opensHistory;
  const collaboratorsControl = `${collaboratorsRow} button`;
  const holdLandedPlace = useLandedPlaceHold(open, scrollBoundary);
  const addressActs = useFollowingReaderActs();
  const watchAddress = useDelayedFocus();
  const watchChord = useDelayedFocus();
  const openedFor = useRef<string | undefined>(undefined);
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
    if (!opensPanel) return;
    const followSignal = addressActs.current?.signal;
    const landing = watchAddress(
      (into) =>
        isPageMainFocus(into) ||
        panelDestination(
          into,
          opensCollaborators ? collaboratorsControl : historyTarget,
          openingFocus
        ),
      followSignal
    );
    addressWait.current?.abort();
    const waiting = new AbortController();
    addressWait.current = waiting;
    reveal(
      {
        focus: landing,
        followSignal,
        kind: opensCollaborators ? "collaborators" : "activity",
        source: "automatic",
        ...(item === undefined ? {} : { turnId: item.id }),
        waiting,
      },
      holdLandedPlace
    );
  }, [
    addressActs,
    collaboratorsControl,
    following,
    hash,
    historyTarget,
    holdLandedPlace,
    item,
    location,
    openingFocus,
    opensCollaborators,
    opensPanel,
    pathname,
    reveal,
    search,
    watchAddress,
  ]);
  const [showAll, setShowAll] = useState(false);
  const drawsHistory = opensHistory || (showNewest ? showAll : open === true);
  useEffect(() => {
    if (showNewest && opensHistory) setShowAll(true);
  }, [opensHistory, showNewest]);
  const lastReadSeq = stateForIssue(state, issue.key).last_read_seq;
  const visitMark = useRef<{ readonly issue: string; readonly seq: number } | undefined>(undefined);
  const held = visitMark.current?.issue === issue.key ? visitMark.current : undefined;
  if (state !== undefined && (held === undefined ? drawsHistory : lastReadSeq < held.seq)) {
    visitMark.current = { issue: issue.key, seq: lastReadSeq };
  }
  const fold = useHandoffFold(issue.key, handoff);
  useKeymap("issue", [
    {
      effect: "moves the reader",
      id: "tab-activity",
      keys: "t v",
      label: CONTROL_LABELS.open_history,
      run: () => {
        const landing = watchChord((into) => panelDestination(into, historyTarget, openingFocus));
        const address = buildIssuePath({ key: issue.key, kind: "activity" });
        commandedAddress.current = { source: location, address: navigator.createHref(address) };
        navigate(address);
        reveal({ focus: landing, kind: "activity", source: "reader" }, holdLandedPlace);
        holdLandedPlace(historyTarget, DRAWING_FRAMES);
      },
    },
    {
      effect: "moves the reader",
      id: "tab-collaborators",
      keys: "t o",
      label: CONTROL_LABELS.open_collaborators,
      run: () => {
        const address = buildIssuePath({ key: issue.key, kind: "collaborators" });
        commandedAddress.current = { source: location, address: navigator.createHref(address) };
        const landing = watchChord((into) =>
          panelDestination(into, collaboratorsControl, openingFocus)
        );
        reveal({ focus: landing, kind: "collaborators", source: "reader" }, holdLandedPlace);
        navigate(address);
        holdLandedPlace(collaboratorsRow, FOCUS_FRAMES);
      },
    },
  ]);
  return (
    <>
      {namesItem ? (
        <AddressedHistoryTurn
          address={addressed}
          issue={issue}
          onTurn={setTurn}
          route={route}
          search={search}
        />
      ) : null}
      {drawsHistory ? (
        <>
          {open !== false ? (
            <>
              <LegionBlock issueKey={issue.key} />
              <LegionRunsFollower issueKey={issue.key} />
            </>
          ) : null}
          <IssueHistory
            activityFollowing={route?.kind === "activity" ? following : undefined}
            addressed={inHistory}
            fold={fold}
            issue={issue}
            item={item}
            mayLand={showNewest ? () => addressActs.current?.signal.aborted !== true : undefined}
            open={open !== false}
            state={state}
            visitMark={visitMark.current?.issue === issue.key ? visitMark.current.seq : lastReadSeq}
          />
        </>
      ) : showNewest ? (
        <HistoryNewest fold={fold} issue={issue} onShowAll={() => setShowAll(true)} state={state} />
      ) : null}
    </>
  );
}

function AddressedHistoryTurn({
  address,
  issue,
  onTurn,
  route,
  search,
}: {
  address: IssueAddress;
  issue: IssueDetails;
  onTurn: (turn: AddressedTurn | undefined) => void;
  route: IssueRoute;
  search: string;
}): null {
  const following = useFollowing();
  const { reads, readsHeld, root } = useOutlineReads(issue);
  const { reveal } = useAddressTarget(root, address);
  const fallback = useAddressFallback({
    address,
    issue,
    reads,
    readsHeld,
    reveal,
    root,
    route,
    search,
  });
  const id = fallback?.kind === "agents-only" ? fallback.id : undefined;
  useEffect(() => {
    if (id === undefined) return;
    onTurn({ following, id });
    return () => onTurn(undefined);
  }, [following, id, onTurn]);
  return null;
}

function onceInPanel(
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
      requestAnimationFrame(() => onceInPanel(selector, then, left - 1, landing, drawn));
    else landing?.abort();
    return;
  }
  then(found);
}

function reachInPanel(selector: string, landing: AbortController): void {
  onceInPanel(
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

function reachAddressedTurn(
  selector: string,
  landing: AbortController,
  followSignal: AbortSignal | undefined
): void {
  if (landing.signal.aborted) return;
  const focus = () => {
    const control = document.querySelector<HTMLElement>(selector);
    if (control === null || control.closest("[hidden]") !== null || landing.signal.aborted) return;
    landing.abort();
    focusForFollowing(followSignal, control, { preventScroll: true });
    if (document.activeElement === control) placeInView(control, { block: "nearest" });
  };
  const sidebar = document.querySelector(ISSUE_SIDEBAR_SELECTOR)?.closest("aside");
  const observer = new MutationObserver(focus);
  observer.observe(sidebar ?? document.body, {
    attributeFilter: ["aria-current", "hidden"],
    childList: true,
    subtree: true,
  });
  landing.signal.addEventListener("abort", () => observer.disconnect(), { once: true });
  focus();
}

function detailsOpeningFocus(into: Element): boolean {
  return (
    into.matches(`${DETAILS_PANEL} [data-testid="details-close"]`) ||
    detailsDialogOpeningFocus(into)
  );
}

function panelDestination(
  into: Node,
  target: string,
  openingFocus?: (into: Element) => boolean
): boolean {
  return (
    into instanceof Element &&
    (openingFocus?.(into) === true || into === document.querySelector(target))
  );
}

function useLandedPlaceHold(open: boolean | undefined, boundary?: string): HoldLandedPlace {
  const release = useRef<(() => void) | undefined>(undefined);
  useEffect(() => {
    if (open === false) release.current?.();
  }, [open]);
  useEffect(() => () => release.current?.(), []);
  const drawn = open !== undefined;
  return useCallback(
    (target: string, frames: number) => {
      release.current?.();
      release.current = drawn ? holdLandedPlace(target, frames, boundary) : undefined;
    },
    [boundary, drawn]
  );
}

function holdLandedPlace(target: string, frames: number, boundary?: string): () => void {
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
    const panel = boundary === undefined ? null : control.closest(boundary);
    const scroller = scrollingAncestor(control);
    if (panel !== null && (scroller === null || scroller === panel || !panel.contains(scroller))) {
      return;
    }
    const root = scroller ?? document.scrollingElement ?? document.documentElement;
    const scrollEvents = scroller ?? window;
    const scrollView = () => {
      const height = scrollportHeight(scroller);
      return scroller?.getBoundingClientRect() ?? { top: 0, bottom: height, height };
    };
    let kept: number | null = null;
    let claim: (() => void) | undefined;
    const keepTop = () => {
      const at = control.getBoundingClientRect();
      kept = overlaps(at, scrollView()) ? at.top : null;
      if (kept !== null) {
        claim ??= claimBox(root, release);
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
    const view = scrollView();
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
      const now = watchedIn(control, root);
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
      if (!own.take(whereTheReaderIs(scroller))) keepTop();
    };
    watch();
    control.addEventListener("focusout", release);
    control.addEventListener(HISTORY_HEADING_LANDED_EVENT, keepTop);
    scrollEvents.addEventListener("scroll", scrolled, { passive: true });
    stop = () => {
      own.end();
      claim?.();
      claim = undefined;
      sizes.disconnect();
      control.removeEventListener("focusout", release);
      control.removeEventListener(HISTORY_HEADING_LANDED_EVENT, keepTop);
      scrollEvents.removeEventListener("scroll", scrolled);
    };
  };
  frame = requestAnimationFrame(() => {
    frame = requestAnimationFrame(() => findFocus(frames));
  });
  return release;
}

function WideRow({
  children,
  onFocus,
  ref,
  row,
}: {
  children: ReactNode;
  onFocus?: (event: FocusEvent<HTMLDivElement>) => void;
  ref?: Ref<HTMLDivElement>;
  row?: DetailsRow;
}): ReactNode {
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the handler only notes which of the row's controls the focus is on, so the row needs no role of its own.
    <div
      className={`grid min-w-0 grid-cols-1 gap-2.5 border-b py-2 text-sm leading-5 ${pageRowBorder}`}
      onFocus={onFocus}
      ref={ref}
      {...(row === undefined ? {} : { [DETAILS_ROW_ATTRIBUTE]: row })}
    >
      <div
        className={`flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-1 [overflow-wrap:break-word] ${pageInkText}`}
      >
        {children}
      </div>
    </div>
  );
}
