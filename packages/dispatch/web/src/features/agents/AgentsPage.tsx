import type { Agent } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import {
  type ReactNode,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";
import { userAgentStateQuery } from "../../api/queries";
import { useOpenedGroups } from "../../components/CappedGroup";
import { EmptyState } from "../../components/EmptyState";
import { controlsLikeRow, focusNoScroll, inSightWhole } from "../../components/focus-place";
import { KeptSelection } from "../../components/KeptSelection";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { PageHeader } from "../../components/PageHeader";
import { AgentListRefilling } from "../../components/QueryError";
import { RowWindow } from "../../components/RowWindow";
import { MD_VIEWPORT_QUERY, useMediaQuery } from "../../hooks/useDialog";
import { placeInView } from "../../lib/readers-place";
import { closestMatching, focusOnDocument } from "../../lib/roving";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  dangerText,
  linkHoverText,
  linkText,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { useSessionAskCounts } from "../inbox/useInboxCount";
import { useAgentRows } from "../refs/agent-registry";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { AgentRow } from "./AgentRow";
import { type AgentGroup, groupAgents } from "./agent-groups";
import { isNarrowed, matchesFilters, searchWords, useAgentFilters } from "./agent-search";
import { type NeedsYouBySession, sessionTallies } from "./ask-tally";
import { BroadcastComposer } from "./BroadcastComposer";
import { BroadcastSends, useBroadcastQueue } from "./BroadcastSends";
import { compositionDelivery, useBroadcastComposition } from "./broadcast-composition";
import { composedBroadcast } from "./broadcast-plan";
import { EndedAgentsWithReplies } from "./EndedAgentsWithReplies";
import {
  AGENT_FOLD_SELECTOR,
  AGENT_LIST_SELECTOR,
  AGENT_ROW_SELECTOR,
  foldToggleOf,
  listItemKey,
  listItemNode,
  useAgentsKeymap,
} from "./keyboard";
import { type ListSection, machineSections, stateSections } from "./logic/agent-sections";
import { useAgentPinWrite, usePinnedAgents } from "./pins";
import { toggleMatching } from "./selection";
import { AgentFilterBar } from "./ui/AgentFilterBar";
import { AgentsListItem } from "./ui/AgentsListItem";
import { BroadcastFoot } from "./ui/BroadcastFoot";
import { GroupHeading } from "./ui/GroupHeading";
import { MachineHeading } from "./ui/MachineHeading";
import { RecipientPressAnchor } from "./ui/RecipientPressAnchor";
import { SelectionHeader } from "./ui/SelectionHeader";
import { useAgentPods } from "./useAgentPods";

/** One item of the page's list: a section's heading, or a session's row under it. */
type ListItem =
  | { kind: "heading"; key: string; section: ListSection }
  | { kind: "row"; key: string; section: ListSection; agent: Agent };

const ROW_ESTIMATE_PX = 58;
const ROW_OVERSCAN = 16;

function listRow(agent: Agent, section: ListSection) {
  return { agent, key: agent.session_id, kind: "row" as const, section };
}

type SectionFolds = Readonly<Record<string, boolean>>;

/** The row `sessionID` draws, drawn or kept hidden, inside `list`. */
function rowNode(list: HTMLElement | null, sessionID: string): HTMLElement | null {
  return (
    [...(list?.querySelectorAll<HTMLElement>(AGENT_ROW_SELECTOR) ?? [])].find(
      (node) => node.dataset.agentRow === sessionID
    ) ?? null
  );
}

/** The rows `list` draws now, in the order the page shows them: a row kept mounted but hidden in
 *  a collapsed section is none of them. */
function drawnRows(list: HTMLElement | null): HTMLElement[] {
  return [...(list?.querySelectorAll<HTMLElement>(AGENT_ROW_SELECTOR) ?? [])].filter(
    (node) => !node.hidden
  );
}

/** How long after the Agents page mounts the reads that place a row in its group may hold its
 *  list: a first screen has 2.5 s, and this leaves the rows' own draw the rest. A read that fails
 *  and is tried again twice, 500 ms apart, usually ends inside it, so on that path too each row is
 *  first drawn in the group the answer gives it. */
export const GROUPING_HOLD_MS = 2_000;

/** What puts a session in Needs you while either read that places a row in its group has not
 *  answered: nothing. */
const NO_NEEDS_YOU: NeedsYouBySession = new Map();

/** Whether `read`, one of the reads that place a row in its group, has its first fetch since the
 *  page mounted out, retries included: a fetch is running (`isFetching`), and the read has neither
 *  answered nor failed for good on this mount (`isFetchedAfterMount`). That fetch is the read's
 *  first load, or the refetch of an answer the cache kept from an earlier visit that an event or
 *  its age has made stale: the new answer can move a row out of the group the kept one gives it.
 *  A later fetch of a read that failed is also out, but TanStack keeps the count of that failure,
 *  so it is not a first fetch. A read the page does not ask, one whose kept answer is fresh, so
 *  that the mount fetches nothing, and one whose fetch the network has paused are not fetching,
 *  so they are not out either. */
function firstFetchOut(read: {
  readonly isFetchedAfterMount: boolean;
  readonly isFetching: boolean;
}): boolean {
  return read.isFetching && !read.isFetchedAfterMount;
}

/** What the page draws of each read that places a row in its group while its hold may still be
 *  on: the answer, and the fetch state the hold reads (`firstFetchOut`). */
const GROUPING_PROPS_IN_HOLD: ("data" | "isFetchedAfterMount" | "isFetching")[] = [
  "data",
  "isFetchedAfterMount",
  "isFetching",
];

/** What the page draws of each such read once its hold has ended: the answer alone. */
const GROUPING_PROPS_AFTER_HOLD: "data"[] = ["data"];

/**
 * Whether the list's first draw waits for the reads that place a row in its group, given whether
 * either of them has its first fetch since the mount out (`firstFetchOut`). A row drawn before
 * their answers is drawn in a group an answer can move it out of, and a press on it as it moves
 * reaches no row. A return to the page is no different: the refetch of an answer the cache kept
 * can move a row as far as a first answer can. So the list waits from the page's mount until no
 * such fetch is out - each read has answered, failed for good, had its fetch paused by the
 * network, or fetched nothing because its kept answer is fresh - or until `GROUPING_HOLD_MS` has
 * passed, whichever comes first. After that time the rows are drawn from what the cache holds - a
 * kept answer, or with none, as after a read that failed - and the answer can still move them
 * when it comes. Once the hold ends, it does not start again while the page stays mounted: a
 * later fetch, or a paused fetch that goes on, would put the loading state in place of rows that
 * hold the reader's draft, selection or focus. The timer starts at the mount, and is cleared when
 * the hold ends, so a grouping that answered in time causes no render when the time runs out.
 */
function useGroupingHold(out: boolean): boolean {
  const [ended, setEnded] = useState(!out);
  if (!ended && !out) setEnded(true);
  useEffect(() => {
    if (ended) return;
    const timer = window.setTimeout(() => setEnded(true), GROUPING_HOLD_MS);
    return () => window.clearTimeout(timer);
  }, [ended]);
  return !ended && out;
}

/**
 * The Agents page. Its groups, top to bottom, each on a line of its own: Header (the heading,
 * then one line of the description and Broadcasts, which wraps one item at a time), the
 * list's state (refilling, or a refresh that failed), Filter (`AgentFilterBar`), Selection
 * (`SelectionHeader`), the list (one `AgentRow` per session, in its sections, drawn in a window),
 * Foot (the sends, then the composer, `BroadcastComposer`) and the ended agents with replies.
 * Each lays out its own entries; the Foot sticks to the bottom of the screen. Which rows the
 * reader opened, and whose roles they opened past "+N", are the page's, since a row the window
 * stops drawing loses its own state.
 */
export function AgentsPage(): ReactNode {
  useDocumentTitle("Agents · Dispatch");
  const { agents, current, error, isError, isPending, refilling } = useAgentRows();
  // Which side of Tailwind's `md` the page is on, read once for the list rather than once per
  // row: it decides what each row's directory shows, and a list of two hundred rows is two
  // hundred listeners otherwise.
  const mdViewport = useMediaQuery(MD_VIEWPORT_QUERY);
  const sessions = useMemo(() => agents.map((agent) => agent.session_id), [agents]);
  const pods = useAgentPods(sessions);
  // The page reads the fetch state of the two reads that place a row in its group for its hold
  // alone (`firstFetchOut`), and TanStack draws a caller again whenever a property it has read
  // changes, for as long as it stays mounted. So once the hold has ended (`holdEnded`) the page
  // hears only of each read's answer, and a read asked again that answers what it holds draws it
  // no more.
  const holdEnded = useRef(false);
  const groupingProps = useCallback(
    () => (holdEnded.current ? GROUPING_PROPS_AFTER_HOLD : GROUPING_PROPS_IN_HOLD),
    []
  );
  // Each session's counts of the asks it wrote that the Inbox lists, and their issue keys
  // (`useSessionAskCounts`). The page reads the read's state as well as its data (`firstFetchOut`).
  const sessionCountsRead = useSessionAskCounts(groupingProps);
  const sessionCounts = sessionCountsRead.data;
  // The pins are the person's, not this browser's (INFRA-812): the Agents page reads them from
  // the viewer's agent state and writes them to Dispatch, so a pin made here is in the rail and
  // in the person's other browsers at once.
  const pinned = usePinnedAgents();
  const writePin = useAgentPinWrite();
  // The viewer's own state for each session, which the rows already read for their unread
  // badges: one query, one answer, and the replies they have not read are what put a session in
  // Needs you beside the asks that wait on them.
  const agentStateRead = useQuery({ ...userAgentStateQuery(), notifyOnChangeProps: groupingProps });
  const agentStates = agentStateRead.data ?? {};
  // Whether the grouping is the answered one. Until the session counts and the agent state have
  // each answered, no session is put in Needs you (`grouped`), and each group heading is drawn
  // without its count rather than with one taken from a read that has not come in (or whose first
  // read failed). Until then a machine's heading leaves out how many of its agents match, too. Every
  // pill of a row or of a machine is absent at zero, so none of them draws a number from such a read
  // either. The rows themselves wait for both reads while `useGroupingHold` holds them
  // (`groupingHeld`), so a row is first drawn in the group their answers put it in. A row drawn
  // before the grouping is answered is placed in Active, Idle or Quiet by its own activity.
  const groupingAnswered = sessionCounts !== undefined && agentStateRead.data !== undefined;
  const groupingHeld = useGroupingHold(
    firstFetchOut(sessionCountsRead) || firstFetchOut(agentStateRead)
  );
  // The hold ends once on a mount (`useGroupingHold`), so from the commit it ends in, the reads
  // tell the page of their answers alone (`groupingProps`).
  useEffect(() => {
    if (!groupingHeld) holdEnded.current = true;
  }, [groupingHeld]);
  // Count agent-turn asks independently: subtracting from open_asks would charge the reader's
  // questions to the agent. Snoozing defers the reader's work, not whose turn it is.
  const tallies = useMemo(() => sessionTallies(sessionCounts ?? []), [sessionCounts]);
  const needsYouBySession = tallies.waitingOnYou;
  const waitingOnAgentBySession = tallies.waitingOnAgent;
  const issueKeysBySession = tallies.issueKeys;
  // The grouping and the whole narrowing are the page's address, owned by `agent-search.ts`: the
  // grouping (`?by=`), the free-text query (`?q=`), the groups (`?group=`), the machines
  // (`?machine=`) and the roles (`?role=`), each absent until the reader picks something. A
  // machine's page links here with its own name in `?machine=`, which is this filter with that one
  // host ticked, and `/agents?role=<token>` is the page a `dispatch://role/<token>` reference
  // opens, which is that filter with one role ticked.
  const [filters, setFilters] = useAgentFilters();
  // The picked roles no live session carries, which the empty state names rather than letting
  // the reader read this list as every role there is: a role is here only while a session
  // holds it.
  const unheldRoles = filters.roles.filter(
    (role) => !agents.some((agent) => (agent.roles ?? []).includes(role))
  );
  const searchInputRef = useRef<HTMLInputElement>(null);
  // Selection is what the human ticked, not what the filters currently show: narrowing the
  // list after ticking a row must not quietly drop that row from the send. Every selected
  // session is named in the composer, so nothing is hidden either way.
  // The draft (message and mode), the selection and a restored request are page state, in one
  // owner (`useBroadcastComposition`). Restore draft, on a send the server refused, puts them
  // back; any message or selection here was started after Send cleared both, so Restore draft
  // refuses rather than replace it - the same test the queue uses to hold off opening a broadcast
  // while another is begun.
  const composition = useBroadcastComposition();
  const { draft, selected, setSelected } = composition;
  const delivery = compositionDelivery(composition, agents);
  const composing = draft.trim() !== "" || selected.size > 0;
  const queue = useBroadcastQueue(composing);
  const restoreRefusal = composing
    ? "Restore draft would replace the broadcast you have started. Send it, or clear its message and selection, first."
    : null;
  const showComposer = selected.size > 0 && agents.length > 0;
  // Whether the reader opened the composer's recipients past their "+N". The page holds it, not
  // the composer, which an empty agent list unmounts while the selection stands; a selection the
  // reader empties (a Send, Clear, the last chip's ✕) starts the next one closed.
  const [chosenOpen, setChosenOpen] = useState(false);
  if (selected.size === 0 && chosenOpen) setChosenOpen(false);
  // Not memoised: the grouping is a function of the clock, and is recomputed on every render of
  // this page. Every listed session is grouped, the ones the filters exclude included: their
  // rows stay mounted, hidden, like a collapsed section's. Needs you takes both reads: while either
  // has not answered, neither puts a session there, so no row is drawn there from half of what
  // places it.
  const grouped = groupingAnswered
    ? groupAgents(agents, pinned, needsYouBySession, agentStates, Date.now())
    : groupAgents(agents, pinned, NO_NEEDS_YOU, {}, Date.now());
  const words = searchWords(filters.search);
  const matches = (agent: Agent, group: AgentGroup) =>
    matchesFilters(agent, group, filters, words, issueKeysBySession.get(agent.session_id) ?? []);
  const byMachine = filters.grouping === "machine";
  const narrowed = isNarrowed(filters);
  const sections = byMachine ? machineSections(grouped, matches) : stateSections(grouped, matches);
  // The rows the filters match, in the order the page shows them - section by section. Select-all
  // ticks this set in order and the composer names the selection in tick order, so a set ordered
  // any other way (the registry's own, say) would name the recipients in an order the reader
  // never sees, and send them in it.
  const matching = sections.flatMap((section) => section.matching);
  /** The row a pin was made from while it held focus, and where that row stood among the rows the
   *  list drew, until the render that moves it. A pin no longer moves a row out of its group
   *  (D3), but it does move it within one - pinned rows come first - and React moves its node,
   *  which can drop focus to the document. Focus follows the row to where it lands, or to its
   *  section's heading when the row is hidden there, as `IssueBoard`'s `moveFocus` lands on a
   *  collapsed rail, so the next `j`/`k` go on from the reader's place rather than from the top
   *  (`useAgentsKeymap` steps from a heading too). The place is the one the row after it moves
   *  into, which takes the focus where the moved row's own control ends out of the reader's
   *  sight. Null while no pin is waiting. */
  const focusAfterPin = useRef<{ readonly place: number; readonly sessionID: string } | null>(null);
  const togglePin = (sessionID: string) => {
    if (
      closestMatching(document.activeElement, AGENT_ROW_SELECTOR)?.dataset.agentRow === sessionID
    ) {
      focusAfterPin.current = {
        place: drawnRows(listRef.current).findIndex((node) => node.dataset.agentRow === sessionID),
        sessionID,
      };
    }
    // The write never rejects and answers only for the shell's migration (`useAgentPinWrite`).
    void writePin(sessionID, !pinned.includes(sessionID));
  };
  const select = (sessionID: string, next: boolean) => {
    setSelected((current) => {
      const updated = new Set(current);
      if (next) updated.add(sessionID);
      else updated.delete(sessionID);
      return updated;
    });
  };
  // On every load each state is open and each machine is closed, so that the list of machines
  // starts short; a fold the reader makes lasts while this page stays mounted. A search opens every
  // section, and by machine a filter does too, since that is how a reader finds a session they
  // cannot see: meanwhile the sections read `searchFolds`, reset to open each time a search
  // starts, and clearing the query hands them back to the reader's own state, untouched by the
  // search.
  const [folds, setFolds] = useState<SectionFolds>({});
  const searching = byMachine ? narrowed : words.length > 0;
  const [searchFolds, setSearchFolds] = useState<SectionFolds>({});
  const [wasSearching, setWasSearching] = useState(searching);
  if (searching !== wasSearching) {
    setWasSearching(searching);
    if (searching) setSearchFolds({});
  }
  const shown = searching ? searchFolds : folds;
  const isOpen = (section: ListSection) => shown[section.id] ?? (!byMachine || searching);
  const toggleSection = (section: ListSection) => {
    const open = !isOpen(section);
    const set = searching ? setSearchFolds : setFolds;
    set((current) => ({ ...current, [section.id]: open }));
  };
  const listRef = useRef<HTMLElement>(null);
  // Which rows are open, and which the reader has ever opened. The page holds both rather than
  // each row: the window draws every opened row wherever it has scrolled to (D1), and a row
  // that kept its own answer would have nothing to tell the window.
  const [expandedRows, setExpandedRows] = useState<ReadonlySet<string>>(() => new Set());
  const [openedRows, setOpenedRows] = useState<ReadonlySet<string>>(() => new Set());
  const openedRoles = useOpenedGroups();
  const expandRow = (sessionID: string, open: boolean) => {
    setExpandedRows((current) => {
      const next = new Set(current);
      if (open) next.add(sessionID);
      else next.delete(sessionID);
      return next;
    });
    if (open) {
      setOpenedRows((current) =>
        current.has(sessionID) ? current : new Set(current).add(sessionID)
      );
    }
  };
  /** The list item that holds keyboard focus, which the window draws however far it has scrolled:
   *  an item unmounted under the reader drops focus to the document body, which silently turns off
   *  every binding that acts on the row in hand (`keyboard.ts`). `focusedRow` is the last row that
   *  held it: it stays mounted when the focus goes to a heading, so closing its section hides it. */
  const [focusedItem, setFocusedItem] = useState<string | null>(null);
  const [focusedRow, setFocusedRow] = useState<string | null>(null);
  /** The item `j` or `k` last asked for, until the render that draws it puts focus there: a fresh
   *  object each ask, so the ask renders and the focus lands even when the item it names is the
   *  one `focusedItem` already holds - a focus inside that item named it, and a focus outside the
   *  list since left the name standing. */
  const [focusAsked, setFocusAsked] = useState<{ readonly key: string } | null>(null);
  // One list, keyed by session, with each section's heading as an item between the rows - the
  // Inbox's pattern (`Inbox.tsx`) - of which the window draws a part. A row that moves from one
  // section to another moves within the one parent, so React moves its node instead of remounting
  // it: nothing a row holds is ever handed from one instance to another. One flat array, not one
  // per section: each array in the children is a slot of its own, and a row changing slots would
  // remount.
  const drawnSections =
    byMachine && narrowed ? sections.filter(({ matching }) => matching.length > 0) : sections;
  const items: ListItem[] = drawnSections.flatMap((section) => [
    { key: `group:${section.id}`, kind: "heading" as const, section },
    ...(isOpen(section) ? section.matching : []).map((agent) => listRow(agent, section)),
  ]);
  const kept = new Set(openedRows);
  for (const key of [focusedItem, focusedRow]) if (key !== null) kept.add(key);
  useAgentsKeymap(
    {
      focusItem: (key) => {
        setFocusedItem(key);
        setFocusAsked({ key });
      },
      items: items.map((item) => ({
        key: item.key,
        stop: item.kind === "row" || (byMachine && !isOpen(item.section)),
      })),
    },
    searchInputRef
  );
  // A layout effect, so the frame that paints the item the keys moved to already has focus on it.
  // The item is drawn because `kept` holds it, and it stays drawn because `focusedItem` does.
  useLayoutEffect(() => {
    if (focusAsked === null) return;
    const node = listItemNode(listRef.current, focusAsked.key);
    if (node !== null) {
      placeInView(closestMatching(node, AGENT_FOLD_SELECTOR) ?? node, { block: "nearest" });
    }
    node?.focus();
  }, [focusAsked]);
  // A layout effect, so the frame the move paints already has focus where the row went.
  // biome-ignore lint/correctness/useExhaustiveDependencies: `pinned` is the trigger, not a read
  useLayoutEffect(() => {
    const pin = focusAfterPin.current;
    if (pin === null) return;
    focusAfterPin.current = null;
    const { place, sessionID } = pin;
    const row = rowNode(listRef.current, sessionID);
    if (row === null) return;
    // A row the pin leaves hidden is in a collapsed section: it held focus, so the filters match
    // it, and a pin changes neither what they read nor which section the row is in.
    const target = row.hidden ? foldToggleOf(row) : row;
    // Only the focus the move took is the page's to give back: still on the row, now hidden, or
    // dropped to the document.
    const focused = document.activeElement;
    // The move can leave the focus on a control of the row itself, which the browser puts back
    // where the row now stands: measured in WebKit at 390x664, Unpin on the first of three
    // pinned agents left the focus on that row's Pin at 816 px in a 664 px window. A landing is
    // one the reader can see, and nothing scrolls to reach it, so the focus goes with no scroll
    // to the control standing where this one does in the row now at the moved row's place
    // (`controlsLikeRow`), else that row's first control. A control the reader can see whole
    // keeps the focus, so the page still follows the row wherever it stays in sight.
    if (focused instanceof HTMLElement && focused !== row && row.contains(focused)) {
      if (inSightWhole(focused, new Map())) return;
      const at = drawnRows(listRef.current)[place];
      if (at === undefined || at === row) return;
      for (const control of controlsLikeRow(at, focused, row)) {
        if (focusNoScroll(control)) return;
      }
      return;
    }
    if (focused !== row && !focusOnDocument()) return;
    if (focused !== target) target?.focus();
  }, [pinned]);
  const agentRow = (agent: Agent, section: ListSection, hidden: boolean) => (
    <AgentRow
      agent={agent}
      expanded={expandedRows.has(agent.session_id)}
      hidden={hidden}
      liveAgents={current ? agents : undefined}
      mdViewport={mdViewport}
      needsYou={needsYouBySession.get(agent.session_id) ?? 0}
      onExpand={(open) => expandRow(agent.session_id, open)}
      onPin={() => togglePin(agent.session_id)}
      onSelect={(next) => select(agent.session_id, next)}
      opened={openedRows.has(agent.session_id)}
      onRolesOpen={openedRoles.stateFor(agent.session_id).onOpenChange}
      pinned={pinned.includes(agent.session_id)}
      rolesOpen={openedRoles.stateFor(agent.session_id).open}
      section={section.id}
      selected={selected.has(agent.session_id)}
      pod={pods.rows.get(agent.session_id)}
      unreadReplies={agentStates[agent.session_id]?.unread_replies ?? 0}
      waitingOnAgent={waitingOnAgentBySession.get(agent.session_id) ?? 0}
    />
  );
  // A row the reader has opened that the list no longer holds - its section is closed, or the
  // filters exclude it - stays mounted and hidden among the drawn items, in the same parent and
  // under the same key, so a fold and a filter discard no draft, as a scroll discards none. Its
  // item is the same element a drawn one is, so a row moving between the two is moved rather
  // than remounted, and hidden with its row, so it is no item a screen reader counts.
  const listed = new Set(items.map((item) => item.key));
  const keptAside = sections.flatMap((section) =>
    section.agents
      .filter((agent) => kept.has(agent.session_id) && !listed.has(agent.session_id))
      .map((agent) => listRow(agent, section))
  );
  const sectionHeading = (section: ListSection) => {
    const { heading, id, matching } = section;
    const fold = { expanded: isOpen(section), onToggle: () => toggleSection(section) };
    return heading.kind === "machine" ? (
      <MachineHeading
        {...fold}
        machine={heading.machine}
        matching={narrowed && groupingAnswered ? matching.length : undefined}
        needsYou={heading.needsYou}
        section={id}
      />
    ) : (
      <GroupHeading
        {...fold}
        agents={matching}
        counted={groupingAnswered}
        group={heading.group}
        selected={selected}
      />
    );
  };

  const listItem = (item: ListItem) => {
    const hidden = !listed.has(item.key);
    return (
      <AgentsListItem hidden={hidden}>
        {item.kind === "row"
          ? agentRow(item.agent, item.section, hidden)
          : sectionHeading(item.section)}
      </AgentsListItem>
    );
  };

  // The skeleton holds until a first read of the list settles (`useAgentRows`) and while the
  // reads that group its rows hold it (`groupingHeld`, from `useGroupingHold`): a poll that is out
  // keeps the page the last read settled, its header, its rows and its note of a failure.
  if (isPending || groupingHeld) return <LoadingSkeleton label="Loading agents" />;
  // A refresh that fails keeps the list it has: unmounting every row would throw away what each
  // holds - a draft, a send's refusal, an upload. With no rows there is nothing to keep. A list
  // that is refilling is no failure to report, and the page says so in its place.
  if (isError && agents.length === 0 && !refilling) {
    return <p className={dangerText}>Could not load agents: {error}</p>;
  }

  return (
    <section
      aria-label="Agents"
      onFocus={(event) => {
        setFocusedItem(listItemKey(event.target) ?? focusedItem);
        setFocusedRow(
          closestMatching(event.target, AGENT_ROW_SELECTOR)?.dataset.agentRow ?? focusedRow
        );
      }}
      ref={listRef}
    >
      <PageHeader title="Agents">
        <p className={`mt-1 flex flex-wrap items-center gap-2 text-sm ${textMutedOnCanvas}`}>
          <span>Live Envoy sessions and their Dispatch activity.</span>
          <Link className={`${linkText} ${linkHoverText}`} to="/agents/broadcasts">
            Broadcasts
          </Link>
        </p>
      </PageHeader>
      {refilling ? (
        <AgentListRefilling className={`mb-3 text-sm ${textSecondaryOnCanvas}`} />
      ) : isError ? (
        <p className={`mb-3 text-sm ${dangerText}`} role="alert">
          Could not refresh agents: {error}
        </p>
      ) : null}
      {pods.error === undefined ? null : (
        <p className={`mb-3 text-sm ${dangerText}`} data-testid="agent-pods-error" role="alert">
          Could not read the pods' state, use, spend and logs: {pods.error}
          {pods.rows.size === 0 ? "" : " The pod lines below are from an earlier read."}
        </p>
      )}
      {/* Only a current list says nobody is connected: one that failed or is refilling keeps
          the rows it had, and an empty one it had says nothing about now. */}
      {agents.length === 0 ? (
        current ? (
          <EmptyState label="Agents empty state" message="No agents are connected." />
        ) : null
      ) : (
        <>
          <AgentFilterBar
            agents={agents}
            filters={filters}
            onFilters={setFilters}
            searchInputRef={searchInputRef}
          />
          <SelectionHeader
            current={current}
            listed={agents}
            matching={matching}
            onClear={() => setSelected(() => new Set())}
            onToggle={() => setSelected((current) => toggleMatching(matching, current))}
            selected={selected}
          />
          {matching.length === 0 && current ? (
            <EmptyState
              label="Agents filtered empty state"
              // A role nothing live holds is not a role Dispatch can show as stopped: the
              // registry lists sessions, and a role is here only while a session carries it.
              // The words say so, rather than letting the reader read the list as every role
              // there is.
              message={
                unheldRoles.length > 0 && unheldRoles.length === filters.roles.length
                  ? `No live session holds ${unheldRoles.join(", ")}. Outside an issue, this list holds only the roles a live session carries; Dispatch keeps no list of every role.`
                  : "No agent matches these filters."
              }
            />
          ) : null}
          <KeptSelection within={AGENT_LIST_SELECTOR}>
            <RecipientPressAnchor>
              <RowWindow
                aside={keptAside}
                estimate={() => ROW_ESTIMATE_PX}
                kept={[...kept]}
                label="Agents"
                overscan={ROW_OVERSCAN}
                rowKey={({ key }) => key}
                rows={items}
                total={items.length}
              >
                {listItem}
              </RowWindow>
            </RecipientPressAnchor>
          </KeptSelection>
        </>
      )}
      {/* The sends sit outside the composer and outside the list, so a send's row outlives both:
          the composer goes at every press, and the list empties when no agent is connected. On a
          narrow or short screen only the composer sticks (the wrapper is `contents`), and the
          strip stays at the end of the list: the composer alone fills the screen's budget. */}
      {queue.rows.length === 0 && !showComposer ? null : (
        <BroadcastFoot>
          {queue.rows.length === 0 ? null : (
            <BroadcastSends
              className="narrow-or-short:mt-3"
              onDiscard={queue.dismiss}
              onRestore={(row) => {
                queue.dismiss(row);
                if (row.status === "failed") composition.restore(row.send, row.error);
              }}
              onRetry={queue.retry}
              onStop={queue.stop}
              restoreRefusal={restoreRefusal}
              rows={queue.rows}
            />
          )}
          {showComposer ? (
            <BroadcastComposer
              agents={agents}
              body={draft}
              chosenOpen={chosenOpen}
              delivery={delivery}
              fieldRef={composition.field}
              mode={{
                composed: composedBroadcast(
                  { ...composition, delivery },
                  { agents, current, refilling }
                ),
                defaulted: composition.delivery === null,
                kind: "broadcast",
                onSend: (send) => {
                  queue.enqueue(send);
                  composition.sent();
                },
              }}
              onBody={composition.setDraft}
              onDelivery={composition.setDelivery}
              onChosenOpen={setChosenOpen}
              onDeselect={(sessionID) => select(sessionID, false)}
              pageFoot
              selected={selected}
            />
          ) : null}
        </BroadcastFoot>
      )}
      {/* A session the list does not hold has ended only when the list is current. */}
      {current ? <EndedAgentsWithReplies live={agents} /> : null}
    </section>
  );
}
