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
import { useDelayedFocus } from "../../components/reader-acts";
import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import { pageRowBorder } from "../../theme/classes";
import { pageInkText } from "../../theme/shell-classes";
import { moveTheBox, nearestScroll, placeInView, whereTheReaderIs } from "../doc/readers-place";
import { ISSUE_SIDEBAR_SELECTOR, sidebarRowSelector } from "../issue/IssueSidebar";
import { stateForIssue } from "../issue/pins";
import { SubscribedAgents } from "../issue/SubscribedAgents";
import { buildIssuePath, type IssueRoute, parseIssuePath } from "../refs/page-routes";
import { useKeymap } from "../shell/keymap";
import { focusIsLoose, isPageMainFocus } from "../shell/roving";
import { PHONE_VIEWPORT_QUERY } from "../shell/useDialog";
import { claimBox, overlaps, ownScrollMark, rewatch, watchedIn } from "../shell/ViewportAnchor";
import { pressStillReaders } from "../writes/write-store";
import { outlineItemRoute, useAddressFallback, useAddressTarget } from "./address-target";
import { DetailsErrorLine, useRetryHandOff, useSaidFailure } from "./details-error";
import { useListPages } from "./details-list-pages";
import { DETAILS_ROW_ATTRIBUTE, type DetailsRow, useOpenDetailsAt } from "./details-rows";
import { FocusedNodeFacts } from "./FocusedNodeFacts";
import { type FocusedNode, useFocusedNode } from "./focused-node";
import { HistoryNewest } from "./HistoryNewest";
import { useHandoffFold } from "./HistoryHandoff";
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
import { ANSWER_LINES, CONTROL_LABELS, STATE_LINES } from "./page-words";
import { PROPERTY_LABELS } from "./property-labels";
import { detailsDialogOpeningFocus, useFollowingReaderActs } from "./reader-acts";
import { scrollingAncestor } from "./scroll-box";
import { useFollowing } from "./slots/following";
import { useIssueSubscribers } from "./useIssueSubscribers";

export interface DetailsMoreProps {
  readonly issue: IssueDetails;
  readonly state: UserState | undefined;
}

const HISTORY = '[data-testid="issue-history"]';

const DRAWING_FRAMES = 20;

const FOCUS_FRAMES = 4;

const DETAILS_COLLABORATORS = `aside[${DETAILS_ATTRIBUTE}] [${DETAILS_ROW_ATTRIBUTE}="collaborators"]`;
const SIDEBAR_COLLABORATORS = `${ISSUE_SIDEBAR_SELECTOR} ${sidebarRowSelector(PROPERTY_LABELS.collaborators)}`;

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
  const drawnUnsubscribes = () => [
    ...(subscribersRow.current?.querySelectorAll<HTMLButtonElement>("li > button") ?? []),
  ];
  const afterRetry = () => {
    const writing = subscribers.unsubscribe.isPending ? refused : undefined;
    return (
      drawnUnsubscribes().find(
        (_, index) => writing !== undefined && subscribers.rows[index]?.session_id === writing
      ) ?? subscribersControl.current
    );
  };
  const readRetry = useRetryHandOff(afterRetry);
  const writeRetry = useRetryHandOff(afterRetry);
  const focusInRow = useLeavingWatch<Element>();
  const unsubscribes = useRef<
    readonly { readonly control: HTMLButtonElement; readonly session: string | undefined }[]
  >([]);
  const unsubscribing = useRef<{ readonly press: WritePress; readonly session: string } | null>(
    null
  );
  useLayoutEffect(() => {
    const before = unsubscribes.current;
    const now = drawnUnsubscribes();
    unsubscribes.current = now.map((control, index) => ({
      control,
      session: subscribers.rows[index]?.session_id,
    }));
    const pressed = unsubscribing.current;
    if (pressed === null) return;
    if (subscribers.unsubscribe.isError && !pressStillReaders(pressed.press)) {
      unsubscribing.current = null;
      return;
    }
    const at = before.findIndex(({ session }) => session === pressed.session);
    const gone = before[at]?.control;
    if (gone === undefined || gone.isConnected) return;
    unsubscribing.current = null;
    if (focusInRow.held() !== gone) return;
    focusInRow.take();
    if (!focusIsLoose(subscribersRow.current)) return;
    const next =
      now.slice(at).find((control) => !control.disabled) ??
      now
        .slice(0, at)
        .reverse()
        .find((control) => !control.disabled);
    (next ?? subscribersControl.current)?.focus();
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
              onUnsubscribe={(sessionId) => {
                unsubscribing.current = { press: pressOfWrite(), session: sessionId };
                subscribers.unsubscribe.mutate(sessionId);
              }}
              ownerLabel={issue.key}
              subscribers={subscribers.rows.slice(0, subscriberPages.drawn)}
            />
            {subscriberPages.more(
              subscribers.rows.length,
              (index) => subscribersRow.current?.querySelectorAll("li")[index]
            )}
          </>
        ) : null}
        {}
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
            message={ANSWER_LINES.unsubscribe_failed}
            onRetry={
              refused === undefined
                ? undefined
                : () => {
                    if (!subscribers.unsubscribe.isPending) subscribers.unsubscribe.mutate(refused);
                  }
            }
            refused={subscribers.unsubscribe.isPending}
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

export function DetailsHistory({
  issue,
  state,
  revealSidebar,
}: DetailsMoreProps & { readonly revealSidebar?: () => void }): ReactNode {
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
  const drawer = useMarginDrawer();
  const inSidebar = revealSidebar !== undefined;
  const collaboratorsRow = inSidebar ? SIDEBAR_COLLABORATORS : DETAILS_COLLABORATORS;
  const historyTarget = `${inSidebar ? ISSUE_SIDEBAR_SELECTOR : `aside[${DETAILS_ATTRIBUTE}]`} ${HISTORY}`;
  const revealPanel: ((open: boolean, source: "automatic" | "reader") => void) | undefined =
    revealSidebar ?? drawer?.setOpen;
  const openDetailsAt = useOpenDetailsAt();
  const holdLandedPlace = useLandedPlaceHold(inSidebar ? true : drawer?.open);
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
    if (!opensPanel || revealPanel === undefined) return;
    const landing = watchAddress(
      (into) =>
        isPageMainFocus(into) ||
        detailsDestination(
          into,
          opensCollaborators ? `${collaboratorsRow} button` : historyTarget,
          !inSidebar && drawer?.open === false
        ),
      addressActs.current?.signal
    );
    const expired = landing.signal.aborted;
    if (!expired || !window.matchMedia(PHONE_VIEWPORT_QUERY).matches) {
      if (expired && !drawer?.closedByReader()) drawer?.page?.leaveFocusOnNextOpen();
      revealPanel(true, "automatic");
    }
    if (opensCollaborators && inSidebar) {
      requestAnimationFrame(() => {
        onceInDetails(collaboratorsRow, (row) => {
          if (landing.signal.aborted) return;
          const control = row.querySelector<HTMLElement>("button");
          if (control === null) return;
          placeInView(control, { block: "nearest" });
          control.focus({ preventScroll: true });
        }, DRAWING_FRAMES, landing);
      });
    } else if (opensCollaborators) {
      const waiting = new AbortController();
      addressWait.current = waiting;
      requestAnimationFrame(() =>
        onceInDetails(
          collaboratorsRow,
          () => {
            openDetailsAt("collaborators", false, { focus: landing, reveal: waiting.signal });
            if (!landing.signal.aborted) holdLandedPlace(collaboratorsRow, FOCUS_FRAMES);
          },
          DRAWING_FRAMES,
          waiting,
          false
        )
      );
    }
  }, [
    addressActs,
    collaboratorsRow,
    drawer,
    following,
    holdLandedPlace,
    hash,
    historyTarget,
    inSidebar,
    location,
    revealPanel,
    openDetailsAt,
    opensCollaborators,
    opensPanel,
    pathname,
    search,
    watchAddress,
  ]);
  const [showAll, setShowAll] = useState(false);
  const drawsHistory = showAll || opensHistory || (!inSidebar && drawer?.open === true);
  const open = inSidebar || drawer === undefined || drawer.open;
  useEffect(() => {
    if (opensHistory) setShowAll(true);
  }, [opensHistory]);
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
        const landing = watchChord((into) =>
          detailsDestination(into, historyTarget, !inSidebar && drawer?.open === false)
        );
        const address = buildIssuePath({ key: issue.key, kind: "activity" });
        commandedAddress.current = { source: location, address: navigator.createHref(address) };
        navigate(address);
        revealPanel?.(true, "reader");
        requestAnimationFrame(() => reachInDetails(historyTarget, landing));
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
        if (revealSidebar !== undefined) {
          const target = `${collaboratorsRow} button`;
          const landing = watchChord((into) => detailsDestination(into, target, false));
          revealSidebar();
          requestAnimationFrame(() => reachInDetails(target, landing));
        } else {
          openDetailsAt("collaborators");
        }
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
          {open ? (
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
            open={open}
            state={state}
            visitMark={visitMark.current?.issue === issue.key ? visitMark.current.seq : lastReadSeq}
          />
        </>
      ) : inSidebar ? (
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
