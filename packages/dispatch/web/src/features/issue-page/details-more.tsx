import {
  type ComponentProps,
  type FocusEvent,
  memo,
  type ReactNode,
  type Ref,
  type RefObject,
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
import { useDelayedFocus } from "../../components/reader-acts";
import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import { pageRowBorder } from "../../theme/classes";
import { pageInkText } from "../../theme/shell-classes";
import { moveTheBox, nearestScroll, placeInView, whereTheReaderIs } from "../doc/readers-place";
import { stateForIssue } from "../issue/pins";
import { SubscribedAgents } from "../issue/SubscribedAgents";
import { buildIssuePath, type IssueRoute, parseIssuePath } from "../refs/page-routes";
import { useKeymap } from "../shell/keymap";
import { focusIsLoose, isPageMainFocus } from "../shell/roving";
import { PHONE_VIEWPORT_QUERY } from "../shell/useDialog";
import { claimBox, overlaps, ownScrollMark, rewatch, watchedIn } from "../shell/ViewportAnchor";
import { outlineItemRoute, useAddressFallback, useAddressTarget } from "./address-target";
import { DetailsErrorLine, useRetryHandOff, useSaidFailure } from "./details-error";
import { useListPages } from "./details-leaves";
import { DETAILS_ROW_ATTRIBUTE, type DetailsRow, useOpenDetailsAt } from "./details-rows";
import { FocusedNodeFacts } from "./FocusedNodeFacts";
import { type FocusedNode, useFocusedNode } from "./focused-node";
import { useHandoffFold } from "./HistoryHandoff";
import {
  type AddressedHistory,
  type AddressedTurn,
  HISTORY_HEADING_LANDED_EVENT,
} from "./history-landing";
import { useHistoryReads } from "./history-reads";
import { IssueCollaboratorList } from "./IssueCollaboratorList";
import { IssueHistory } from "./IssueHistory";
import { type IssueAddress, issueAddress } from "./issue-address";
import { LegionBlock, LegionRunsFollower } from "./LegionBlock";
import {
  DETAILS_ATTRIBUTE,
  useDetailsDrawn,
  useDetailsReadEffect,
  useMarginDrawer,
  useMarginDrawerControls,
} from "./margin-slot";
import { useOutlineReads } from "./outline-reads";
import { authorText, PROPERTY_LABELS, pageChrome } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS, issueStatusWord, STATE_LINES } from "./page-words";
import { detailsDialogOpeningFocus, useFollowingReaderActs } from "./reader-acts";
import { scrollingAncestor } from "./scroll-box";
import { useFollowing } from "./slots/following";
import { useIssueSubscribers } from "./useIssueSubscribers";

/** What each of Details' three places below is handed: the issue as the details slot reads it,
 *  and the reader's own state of every issue. */
export interface DetailsMoreProps {
  readonly issue: IssueDetails;
  readonly state: UserState | undefined;
}

/** The history in Details (`IssueHistory.tsx`), which `t v` puts the focus in. */
const HISTORY = '[data-testid="issue-history"]';

/** How many frames a key or an address waits for Details to draw what it opened before it gives
 *  up on reaching it, as the view row's chords wait (`useIssueKeymap.ts`). */
const DRAWING_FRAMES = 20;

/** How many frames past the two the opener takes to focus the row's control (`useOpenDetailsAt`)
 *  the hold of the landed place waits for that focus before it holds nothing. */
const FOCUS_FRAMES = 4;

/** The collaborators' row inside Details, which `t o` and its address open Details at. */
const COLLABORATORS_ROW = `aside[${DETAILS_ATTRIBUTE}] [${DETAILS_ROW_ATTRIBUTE}="collaborators"]`;

/** The history inside Details, which `t v` puts the focus on. */
const HISTORY_IN_DETAILS = `aside[${DETAILS_ATTRIBUTE}] ${HISTORY}`;

/**
 * The people of the issue, under Opened by in Details' People section: the sessions subscribed
 * to it, counted, each with Unsubscribe, 20 at a time with Show more under them; and everyone who
 * worked it, running or not, which the nine-tab page gave a tab of its own. The collaborators
 * are read only once a reader opens their list, or once `/issues/<key>/collaborators` opens it,
 * so the People section costs the page one request on any other address: the subscribers' count.
 */
export function DetailsPeople({ issue }: DetailsMoreProps): ReactNode {
  const { pathname } = useLocation();
  const following = useFollowing();
  const opensCollaborators = parseIssuePath(pathname)?.kind === "collaborators";
  const collaboratorsFollowing = opensCollaborators ? following : undefined;
  return <PeopleRows collaboratorsFollowing={collaboratorsFollowing} issue={issue} />;
}

/**
 * The People rows of `DetailsPeople` for the issue. The address reaches them only as the
 * following of the collaborators' address the reader is at (`collaboratorsFollowing`), so an
 * address that opens no collaborators - a press of the view row - draws them no more.
 */
const PeopleRows = memo(function PeopleRows({
  collaboratorsFollowing,
  issue,
}: {
  /** The following of `/issues/<key>/collaborators` the reader is at, else undefined. */
  readonly collaboratorsFollowing: string | undefined;
  readonly issue: IssueDetails;
}): ReactNode {
  const subscribers = useIssueSubscribers(issue.key);
  // The session the last Unsubscribe was for: where Dispatch refused it, Retry sends it again.
  const refused = subscribers.unsubscribe.variables;
  // The refusal the row says: the last Unsubscribe's, and still while the one its Retry sent
  // again is out, so the line, and its Retry with a reader's focus, stays until that one is
  // answered; a refusal that repeats is counted anew (`useSaidFailure`).
  const unsubscribeRefusal = useSaidFailure(subscribers.unsubscribe);
  const [subscribersOpen, setSubscribersOpen] = useState(false);
  const [collaboratorsOpen, setCollaboratorsOpen] = useState(collaboratorsFollowing !== undefined);
  // Each following of the address opens the list, as it opens Details (`DetailsHistory`). Closing
  // it again is the reader's until the next, so this only ever opens.
  useEffect(() => {
    if (collaboratorsFollowing !== undefined) setCollaboratorsOpen(true);
  }, [collaboratorsFollowing]);
  const subscribersRow = useRef<HTMLDivElement>(null);
  const subscribersControl = useRef<HTMLButtonElement>(null);
  const collaboratorsControl = useRef<HTMLButtonElement>(null);
  const subscriberPages = useListPages();
  // Each agent's Unsubscribe as the page draws it now, in the list's order: `SubscribedAgents`
  // draws one row per agent, the first of `rows` the list's pages draw, its Unsubscribe its
  // button.
  const drawnUnsubscribes = () => [
    ...(subscribersRow.current?.querySelectorAll<HTMLButtonElement>("li > button") ?? []),
  ];
  // A control of the Subscribers row that the reader's own press takes away hands the focus on in
  // the row rather than let it fall to the page, as Unpin in Pinned hands it on (`IssuePins.tsx`):
  // an Unsubscribe the reader pressed and confirmed, which goes with its agent's row once its
  // write lands and the agents are read again, to the Unsubscribe drawn in its place once the
  // list is drawn again - the next agent's, or the first of the next page's where the row was the
  // last one drawn - else the one before it; a Retry the reader pressed, which goes with its line
  // once what it sent again has landed or been read, to the Unsubscribe whose write is out
  // (`useRetryHandOff`); each else to the Subscribers control. A control that goes with no press
  // of the reader's - an agent another session unsubscribes, a line a read that answers on its
  // own takes away - leaves the focus on the page's body, as on every page of Dispatch, and
  // nothing in the row takes it. The Confirm dialog gives the focus back to the Unsubscribe it
  // opened from itself (`useDialog`).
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
  // The control of the row the focus is on (`onFocus` below), held while the focus stays in the
  // row (`useLeavingWatch`): an Unsubscribe that leaves once the reader has moved the focus out of
  // the row, or pressed outside it, did not hold the focus, and the body keeps it. One that leaves
  // while it is held hands on a focus on the body, or on an element that holds the row, where
  // Safari's pointer press in the row puts it (`focusIsLoose`). The Confirm dialog is drawn inside
  // the row, so its round trip keeps the watch, and its give-back names the Unsubscribe again.
  // Then each agent's Unsubscribe as the last drawing left it, with the session it is of; and the
  // session whose Unsubscribe the reader pressed and confirmed, until that Unsubscribe leaves the
  // page or its write fails, which took nothing away.
  const focusInRow = useLeavingWatch<Element>();
  const unsubscribes = useRef<
    readonly { readonly control: HTMLButtonElement; readonly session: string | undefined }[]
  >([]);
  const unsubscribing = useRef<string | null>(null);
  useLayoutEffect(() => {
    const before = unsubscribes.current;
    const now = drawnUnsubscribes();
    unsubscribes.current = now.map((control, index) => ({
      control,
      session: subscribers.rows[index]?.session_id,
    }));
    const pressed = unsubscribing.current;
    if (pressed === null) return;
    if (subscribers.unsubscribe.isError) {
      unsubscribing.current = null;
      return;
    }
    const at = before.findIndex(({ session }) => session === pressed);
    const gone = before[at]?.control;
    if (gone === undefined || gone.isConnected) return;
    // A press belongs to the Unsubscribe it was made on: once that leaves, with the focus or not,
    // the press answers no later loss.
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
                unsubscribing.current = sessionId;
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
        {/* Neither Retry is disabled while what it sent is out, since Chromium drops the focus of
            a focused button that turns disabled to the page: its line stays, the read's Retry
            reads busy and a press then joins the read that is out, and the write's Retry takes
            no press (`refused`) and a press then is dropped. Each failure is drawn afresh, so one
            that repeats in the same words is said again. */}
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

/**
 * The facts of the row the reader's focus is on, between Details' sections and Pinned, with the
 * controls today's cards had for it and what
 * references it. Until the outline gives a row the focus, and whenever the reader is on no row,
 * the focus is the issue, so the facts are the issue's own: its kind, its title and its status.
 */
export function DetailsFocusedNode({ issue, state }: DetailsMoreProps): ReactNode {
  const focusedNode = useFocusedNode();
  const node: FocusedNode = focusedNode ?? {
    id: issue.key,
    state: issueStatusWord(issue.status),
    text: issue.title,
    type: "issue",
  };
  return (
    <FocusedNodeFacts
      isClosed={issue.closed_at !== null}
      issueKey={issue.key}
      issueTitle={issue.title}
      node={node}
      state={state}
    />
  );
}

/**
 * The issue's history, under Pinned, and the addresses and keys that open Details at it.
 *
 * `/issues/<key>/activity`, and the address of a turn of a thread the history holds, open
 * Details at the history - its heading brought into view, or that turn marked, drawn and brought
 * into view; a handoff's page address, `/issues/<key>/handoffs/<id>`, opens it at the entry that
 * holds that handoff, marked, with the handoff open (`useHandoffFold`), and `/issues/<key>/steps`
 * at the newest run (`IssueHistory`'s `addressed`); `/issues/<key>/collaborators` opens Details
 * at the collaborators' row of the People section (`useOpenDetailsAt`), whose list
 * `DetailsPeople` opens. Each address opens Details once per following of it (`useFollowing`),
 * and the reader's own Close is the later word for as long as they stay there. This place is
 * drawn outside every section Details can collapse, so it is mounted for the life of the panel
 * and keeps the following it last opened for, the reader's read mark for the visit, which the
 * history is handed, and the handoffs they folded. `t v` and `t o` open `/activity` and
 * `/collaborators` and put the focus in what they open.
 *
 * The history's log is read only while Details is open or an address opens it, so a load that
 * leaves Details shut costs no request for it. Whether an item's address names a turn of a
 * thread the history holds is the outline's own landing's answer (`AddressedHistoryTurn`), so
 * Details opens at that turn exactly when the outline lands on the turn's nearest drawn ancestor
 * and says there that the thread is in the history.
 *
 * Directly above the history, outside the three sections and with no fold control of its own,
 * stands the Legion block (`LegionBlock`), drawn only while Details is open, beside the one part
 * that reads the issue's runs again as their revision moves (`LegionRunsFollower`): the two
 * observe one live view of the issue's Legion state, so Details open holds one subscription of
 * it and Details shut holds none.
 *
 * HistoryEntries and its disabled hooks stay mounted while Details is shut. A press first draws
 * their busy place and queues the prepared reads without a component update. History's promises
 * hold only its own stage, which draws Pinned and the whole first page independently of
 * Development. After both sections paint, the remaining parts and Legion block draw. An address
 * that takes over a staged press completes every stage before its history landing may settle.
 */
export function DetailsHistory({
  issue,
  openingReads,
  state,
}: DetailsMoreProps & { openingReads?: Set<string> }): ReactNode {
  const location = useLocation();
  const { hash, pathname, search } = location;
  const following = useFollowing();
  const navigate = useNavigate();
  const { navigator } = useContext(UNSAFE_NavigationContext);
  const route = parseIssuePath(pathname);
  const addressed =
    route === undefined ? undefined : issueAddress(route, search, hash, primarySpec(issue)?.slug);
  // An address naming an ask, a comment or a message of the outline, and opening no document:
  // the one address the outline's landing can take for a turn of the history.
  const namesItem =
    route !== undefined &&
    addressed !== undefined &&
    outlineItemRoute(route, search, addressed) !== undefined;
  // A turn of a thread the history holds (`agents-only.ts`) is no row of the outline: it is an
  // entry of the history, which Details opens at, with the turn marked and brought into view once
  // for each following of its address. The turn is the one `AddressedHistoryTurn` told for the
  // following the reader is at; until it tells, the one it told for the following before - at
  // another address, maybe a row's, or at this one under another fragment or key - is no answer
  // here.
  const [turn, setTurn] = useState<AddressedTurn | undefined>(undefined);
  const item = namesItem && turn?.following === following ? turn : undefined;
  // A handoff's page address and `/steps` name a place in the history: the entry that holds the
  // handoff, or the newest run, for the following of the address the reader is at.
  const handoff: Extract<AddressedHistory, { kind: "handoff" }> | undefined =
    route?.kind === "handoff" ? { following, id: route.handoffId, kind: "handoff" } : undefined;
  const inHistory: AddressedHistory | undefined =
    handoff ?? (route?.kind === "steps" ? { following, kind: "steps" } : undefined);
  const opensHistory = route?.kind === "activity" || inHistory !== undefined || item !== undefined;
  const opensCollaborators = route?.kind === "collaborators";
  const opensPanel = opensCollaborators || opensHistory;
  const drawer = useMarginDrawerControls();
  const openDetails = drawer?.setOpen;
  const openDetailsAt = useOpenDetailsAt();
  const holdLandedPlace = useLandedPlaceHold(drawer !== undefined);
  const addressActs = useFollowingReaderActs();
  const watchAddress = useDelayedFocus();
  const watchChord = useDelayedFocus();
  // Details opens once per following of an address that opens it (`opensPanel`): a link the reader
  // follows to the address they are on, and a fragment the browser changes under the one key it
  // gives every entry it makes, are each a following of their own and open it again, and the
  // reader's Close stands for the rest of the following. `openedFor` holds the following Details
  // last opened for while the reader stays at it, and none once they are at another following that
  // opens no Details. So an item's agents' turn, taken back until the outline's reads answer and
  // told again at the same following, opens nothing the reader closed; and Back to an earlier entry
  // of `/activity` or `/collaborators` from an address that opens no Details opens it again. Where
  // Details has no drawer to open, each following is noted as opened all the same.
  const openedFor = useRef<string | undefined>(undefined);
  // A reveal outlives a reader act, but not the following or the page that asked for it.
  const addressWait = useRef<AbortController | undefined>(undefined);
  // A chord owns its open and landing. Its next navigation consumes this mark once, so the
  // address effect does not start a second request; Back/Forward is a fresh address following.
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
    if (!opensPanel || openDetails === undefined) return;
    // Whether this request opens Details is read once, before it opens: the watch accepts the
    // drawer's opening stop only for the opening it asked for.
    const opening = drawer?.isOpen() === false;
    const landing = watchAddress(
      (into) =>
        isPageMainFocus(into) ||
        detailsDestination(
          into,
          opensCollaborators ? `${COLLABORATORS_ROW} button` : HISTORY_IN_DETAILS,
          opening
        ),
      addressActs.current?.signal
    );
    const expired = landing.signal.aborted;
    if (!expired || !window.matchMedia(PHONE_VIEWPORT_QUERY).matches) {
      if (expired && !drawer?.closedByReader()) drawer?.page?.leaveFocusOnNextOpen();
      openDetails(true, "automatic");
    }
    // An expired desktop address still reveals People without focus; a phone keeps its modal
    // closed. See the module doc of `components/focus-place.ts`. A reader-close choice also keeps
    // the drawer closed, without cancelling the live following's row reveal and placement.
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
  // The reader's read mark for this visit, where the history draws the line that says what is
  // new: where it stood when the history first drew for this issue, or its busy place did, and
  // lower once it has been moved back elsewhere, never higher. The prepared reads and entries
  // share this mark, so an open after the reader's mark moved elsewhere keeps the original line.
  const lastReadSeq = stateForIssue(state, issue.key).last_read_seq;
  const visitMark = useRef<{ readonly issue: string; readonly seq: number } | undefined>(undefined);
  const held = visitMark.current?.issue === issue.key ? visitMark.current : undefined;
  if (state !== undefined && (held === undefined ? opensHistory : lastReadSeq < held.seq)) {
    visitMark.current = { issue: issue.key, seq: lastReadSeq };
  }
  const mark = visitMark.current?.issue === issue.key ? visitMark.current.seq : lastReadSeq;
  const reads = useHistoryReads(issue, mark);
  useDetailsReadEffect((current) => {
    if (
      state !== undefined &&
      (current?.open === true || opensHistory) &&
      visitMark.current?.issue !== issue.key
    ) {
      visitMark.current = { issue: issue.key, seq: lastReadSeq };
    }
    const open = current === undefined || current.open;
    const ready = current?.pressed !== true || current.readsReady === true;
    const active = current?.open === true || (current === undefined && opensHistory);
    const holdRead = current?.holdRead;
    reads.setActive(
      active && ready,
      open,
      holdRead === undefined ? undefined : (read, required) => holdRead("history", read, required)
    );
  });
  // The handoffs folded during this issue's visit, shared with the handoff address's opener.
  // A handoff's page address opens its fields once for each following.
  const fold = useHandoffFold(issue.key, handoff);
  useKeymap("issue", [
    // Each chord opens its address and reaches its section in Details, as the view chords do.
    {
      effect: "moves the reader",
      id: "tab-activity",
      keys: "t v",
      label: CONTROL_LABELS.open_history,
      run: () => {
        const opening = drawer?.isOpen() === false;
        const landing = watchChord((into) => detailsDestination(into, HISTORY_IN_DETAILS, opening));
        const address = buildIssuePath({ key: issue.key, kind: "activity" });
        commandedAddress.current = { source: location, address: navigator.createHref(address) };
        navigate(address);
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
        const address = buildIssuePath({ key: issue.key, kind: "collaborators" });
        commandedAddress.current = { source: location, address: navigator.createHref(address) };
        openDetailsAt("collaborators");
        navigate(address);
        holdLandedPlace(COLLABORATORS_ROW, FOCUS_FRAMES);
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
      <DrawnHistory
        activityFollowing={route?.kind === "activity" ? following : undefined}
        addressed={inHistory}
        fold={fold}
        issue={issue}
        item={item}
        lastReadSeq={lastReadSeq}
        opensHistory={opensHistory}
        openingReads={openingReads}
        reads={reads}
        state={state}
        visitMark={visitMark}
      />
    </>
  );
}

/** Opening and paint subscriptions stay below routing, key bindings and the prepared reads. */
function DrawnHistory({
  activityFollowing,
  addressed,
  issue,
  item,
  lastReadSeq,
  opensHistory,
  visitMark,
  ...props
}: Omit<
  ComponentProps<typeof IssueHistory>,
  "activityFollowing" | "open" | "sliced" | "visitMark" | "waiting"
> & {
  activityFollowing: string | undefined;
  lastReadSeq: number;
  opensHistory: boolean;
  visitMark: RefObject<{ readonly issue: string; readonly seq: number } | undefined>;
}): ReactNode {
  const drawer = useMarginDrawer();
  const historyDrawn = useDetailsDrawn("history");
  // Where the margin is a column there is no staged opening, and the Legion block keeps its
  // drawer-only rule. A landing waits until intrinsic placeholders are gone from the commit.
  const partsDrawn = useDetailsDrawn("parts");
  const landingReady = drawer?.pressed !== true || partsDrawn;
  const drawsHistory = historyDrawn || opensHistory;
  const open = drawer === undefined || drawer.open;
  const waiting = !open || !drawsHistory;
  const legionOpen = open && (partsDrawn || opensHistory);
  const mark = visitMark.current?.issue === issue.key ? visitMark.current.seq : lastReadSeq;
  return (
    <>
      {legionOpen ? <LegionBlock issueKey={issue.key} /> : null}
      {legionOpen ? <LegionRunsFollower issueKey={issue.key} /> : null}
      <IssueHistory
        {...props}
        activityFollowing={landingReady ? activityFollowing : undefined}
        addressed={landingReady ? addressed : undefined}
        issue={issue}
        item={landingReady ? item : undefined}
        open={open}
        visitMark={mark}
        waiting={waiting}
      />
    </>
  );
}

/**
 * Tells `onTurn` the turn of a thread the history holds that `address` names, for the
 * following the reader is at (`useFollowing`), as the outline lands on it: the outline's own
 * decision (`address-target.ts`'s `useAddressFallback`, its `agents-only` kind), over the tree
 * and the reads `slots/body.tsx` hands it (`useOutlineReads`), so it is told once every read the
 * tree is built from has answered, as the outline lands on the turn's nearest drawn ancestor, and
 * taken back as the outline lets go of it. Those reads are the outline's own, under its keys and
 * with its freshness, so this costs no request of its own.
 *
 * Drawn only while the address names an ask, a comment or a message of the outline, the only
 * address that can name such a turn, so the tree is built here only then. It draws nothing.
 */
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

/**
 * Runs `then` with what a Details-scoped `selector` names once it is mounted; normally it must
 * also be drawn, but an address can first reveal a row inside a closed section or drawer.
 * The selector includes its `aside`. A page that never mounts it runs nothing.
 */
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

/** Puts the focus on what `selector` names inside Details, once Details has drawn it; a page
 *  that never draws it leaves the focus where it was. */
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

/** The drawer's opening stop and this request's destination, not another row's controls. */
function detailsDestination(into: Node, target: string, opening: boolean): boolean {
  return (
    into instanceof Element &&
    ((opening &&
      (into.matches(`aside[${DETAILS_ATTRIBUTE}] [data-testid="details-close"]`) ||
        detailsDialogOpeningFocus(into))) ||
      into === document.querySelector(target))
  );
}

/**
 * What starts the hold of the place a key or an address lands the focus at in Details
 * (`holdLandedPlace`), called right after Details is asked to open there. A hold already running
 * ends first, and Details closing or the page going ends it too. `open` is whether Details is
 * open, undefined where the page draws no Details drawer - every page but the new issue page -
 * where nothing is held.
 */
function useLandedPlaceHold(drawn: boolean): (target: string, frames: number) => void {
  const release = useRef<(() => void) | undefined>(undefined);
  useDetailsReadEffect((drawer) => {
    if (drawer?.open === false) release.current?.();
  });
  useEffect(() => () => release.current?.(), []);
  return useCallback(
    (target: string, frames: number) => {
      release.current?.();
      release.current = drawn ? holdLandedPlace(target, frames) : undefined;
    },
    [drawn]
  );
}

/**
 * Keeps the focus a key or an address put in Details where it landed in Details' view: the
 * Collaborators control, which `t o` and its address focus two frames after they bring its row
 * into view (`useOpenDetailsAt`), and the history, which `t v` focuses once Details draws it. A
 * row above it that reads what it shows once Details opens - Blocked by, which reads the titles
 * of the issues it names - grows when that read lands, after the focus, and would push the
 * focused element down, out of the view where the reader sees the focus; a focused element
 * keeps its own place, as the CSS scroll-anchoring spec takes the focused element first.
 * So once the focus is inside `target` - up to `frames` frames are waited for it, and nothing is
 * held if it never gets there - each change of height of the content of Details' scrolling box
 * around the focused element, at every depth (`watchedIn`), scrolls the box by as far as the
 * focused element then stands from the top kept. That top is measured afresh each time, so a move
 * anything else made, the browser's own scroll anchoring among them, is made good rather than
 * added to.
 *
 * The opener brings the control's whole row into the view, not the control itself: a row taller
 * than the view - the collaborators' row with its list open - that the box comes to from below,
 * once the reader has read far down Details, shows its foot, and the control at its head stays
 * above the view. So as the focus lands, a focused element no taller than the view and not wholly
 * in it is brought into it first, by the least scroll that shows it whole (`nearest`). An element
 * taller than the view, as the history `t v` focuses, is left where it is: its heading's own
 * landing places it (below). Where that landing already fired before the focus arrived and a row
 * above the history changed height in between, the hold brings the heading back to the top of
 * Details' box. That scroll is the hold's own, and the hold claims the box before its event is
 * raised, so neither the hold nor the history's anchor takes it for the reader's.
 *
 * The top kept is where the reader last saw the element: where the focus found it, once brought
 * into the view, and again where each scroll of the box the hold did not make itself left it -
 * the reader's wheel, a key, a drag, the browser's own anchoring. The hold tells its own scroll
 * from those by a mark of its own, built by the same rule as the history's anchor's
 * (`ownScrollMark`), since both scroll Details' box and the event of one's scroll can reach the
 * other. While a scroll has left the element wholly outside the view, the hold yields: it
 * corrects nothing, so whatever keeps the rows in view keeps them - the browser's own anchoring,
 * or the history's anchor where it keeps a place - and a scroll that brings the element back into
 * the view takes it as the place again.
 *
 * One keeper keeps Details' box at a time. While the hold keeps a top, it claims the box
 * (`claimBox`): the history's anchor lets its own place there go, keeps none and moves the box for
 * nothing, so no change of height is made good toward two places, the focused element's and an
 * entry of the history's. The hold gives the box back as it yields and as it ends, and the
 * anchor keeps places again by its own rules from the next one it records: an act of the
 * reader's, the history's own `keepRow`, a scroll.
 *
 * The reader's act that takes the box back, as `ViewportAnchor`'s `takeBox` states, ends the
 * hold, and its claim with it (`claimBox`'s `end`), and the history's anchor keeps the entry that
 * act names from then on. So a new event above the reader's entry, or an entry above it that
 * grows, leaves that entry where the reader sees it, where the hold of the history's top would
 * keep the heading and let the entry move.
 *
 * One move is the place the key asked for rather than one to make good: `t v` often reaches the
 * history while its list is still the loading line, at the end of what Details holds, and once
 * the list is drawn the history's own landing brings its heading to the top of Details' view
 * (`IssueHistory.tsx`). The heading says so with an event that bubbles through the focused
 * history (`HISTORY_HEADING_LANDED_EVENT`), and the top kept from then on is the one that landing
 * left.
 *
 * The hold lasts while the focus stays on the element and the reader names no place in the
 * history: a key, a press, the wheel or a touch that leaves the focus there and names none leaves
 * the hold on. The focus leaving the element ends it, and so do the reader's act that names a
 * place in the history and (`useLandedPlaceHold`) Details closing, the page going and the next
 * landing. Returns what ends the hold.
 */
function holdLandedPlace(target: string, frames: number): () => void {
  let frame = 0;
  let stop: (() => void) | undefined;
  // The element whose landing (`HISTORY_HEADING_LANDED_EVENT`, which the history's heading
  // raises itself) fired last while the hold was waiting for the focus to reach `target`: when
  // the log is cached, the heading can land on the first frame and a row above the history can
  // change height before `findFocus` runs two frames later, pulling the heading out of the top
  // of Details' view.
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
    // The wait ends here, with the focus found or not, and its watch of the landings with it.
    document.removeEventListener(HISTORY_HEADING_LANDED_EVENT, noteLanding);
    if (!focused) return;
    // The box that scrolls the control, inside Details' own `aside`: the history's anchor finds
    // the box it keeps a place in by the same rule (`scrollingAncestor`), so the hold claims the
    // very box the anchor scrolls.
    const details = control.closest(`aside[${DETAILS_ATTRIBUTE}]`);
    const scroller = scrollingAncestor(control);
    if (
      scroller === null ||
      scroller === details ||
      (details !== null && !details.contains(scroller))
    ) {
      return;
    }
    // The control's top as the place to keep, or null while it lies wholly outside the view; and
    // the claim of the box (`claimBox`) while a top is kept, which the history's anchor ends, and
    // the hold with it, as the reader takes the box back (`takeBox`).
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
    // The hold moves Details' box alone, never the page under it, and marks each move its own.
    const own = ownScrollMark();
    const scrollOwn = (by: number) => {
      const before = whereTheReaderIs(scroller);
      moveTheBox(scroller, by);
      own.move(before, whereTheReaderIs(scroller));
    };
    // Where the focused control holds a heading that landed before `findFocus` ran - the
    // history's, which `t v` focuses - that heading is brought back to the top of Details' box
    // whatever the section's height: a row above the history can shrink or grow in that window
    // and pull the heading off the top, and the section is taller than the view so
    // `nearestScroll` would leave it there. Every other control no taller than the view is
    // brought into it before its top is kept: the opener brings the control's row into the view,
    // not the control, and `nearestScroll` brings it in by its top from above the view and by its
    // foot from below it.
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
    // What of the box's content around the control is watched, brought up to that content as it
    // is at each change: what is drawn around the control later is watched from then on.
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
  // The opener focuses the control in its second frame, and this looks in that frame, after it.
  frame = requestAnimationFrame(() => {
    frame = requestAnimationFrame(() => findFocus(frames));
  });
  return release;
}

/** One row of Details that its own control names, as `IssueMargin.tsx`'s `Row wide` draws it
 *  (the prototype's `.frow`); `row` names the row a control elsewhere opens Details at
 *  (`details-rows.ts`). */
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
