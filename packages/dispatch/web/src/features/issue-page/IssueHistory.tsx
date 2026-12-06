import {
  replaceEqualDeep,
  useInfiniteQuery,
  useQueries,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { type ReactNode, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";

import { api } from "../../api/client";
import { type EventPages, mergeEventPages } from "../../api/event-feed";
import {
  handoffsQuery,
  issueAsksQuery,
  issueCheckResultsQuery,
  issueStepsQuery,
} from "../../api/queries";
import type { UserState } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import { pageInkText, pageMutedText, pageQuietText } from "../../theme/shell-classes";
import { dateKey } from "../activity/activity-model";
import { nearestScroll } from "../doc/readers-place";
import { writePin } from "../issue/pin-write";
import { eventItemId, isPinnedEvent, stateForIssue } from "../issue/pins";
import { HISTORY_ENTRY_ATTRIBUTE } from "../margin/details-focus-keeper";
import { EVENT_FRESH, standsFailed } from "../refs/reference-target";
import { overlaps, ViewportAnchor } from "../shell/ViewportAnchor";
import { useCatchUp } from "../steps/StepsTab";
import { issueAsks } from "./agents-only";
import { DetailsErrorLine, retryRead } from "./details-error";
import { ENTRY_CONTROLS, SHOW_MORE_CONTROL, ShowMoreWords } from "./details-leaves";
import type { HandoffFold } from "./HistoryHandoff";
import { useHandoffBodies } from "./handoff-band";
import { Entry, runKeys } from "./history-entries";
import {
  type AddressedHistory,
  type AddressedTurn,
  useHistoryLanding,
  useHistoryLandings,
} from "./history-landing";
import { historyLogKey, issueUnreadBoundaryQuery } from "./history-log";
import {
  addressedPlace,
  buildHistory,
  HISTORY_EXCLUDED_TYPES,
  HISTORY_PAGE,
  historyBlocks,
  historyDownTo,
  placeUnder,
  turnPlace,
} from "./history-model";
import { comparePlaces, type HistoryPlace } from "./history-place";
import { HistoryTasks } from "./history-tasks";
import { DETAILS_ATTRIBUTE } from "./margin-slot";
import { useOutlineWriter } from "./outline-writer";
import { authorText, pageChrome } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS, STATE_LINES } from "./page-words";
import { abortOnReaderAct } from "./reader-acts";
import { scrollingAncestor } from "./scroll-box";
import type { PageIssue } from "./slot-props";
import { issueCommentsQuery, issueMessagesQuery } from "./useIssueTree";

/** How many events a page of the log holds, as the server answers it. */
const PAGE = 200;

/** A day's line, the prototype's `.hdl`: 12 px on 18 px at weight 600 in the muted grey, 5 px
 *  above and below, its words as written. */
const DAY_LINE = `py-[5px] text-xs leading-[18px] font-semibold ${pageMutedText}`;

/**
 * The issue's history, a list in the panel (`history-model.ts`): newest first, every day drawn
 * open under a line that names it, which is no control. It draws its first `HISTORY_PAGE`
 * entries, and one control under the last entry drawn draws the next ones (Show more); each of
 * those draws first reads older pages of the log until more entries are read than it draws, or
 * the log has ended, so Show more says how many entries are left while any may be. An event
 * is one line with its pin; a run of the issue's steps is one entry with its task and its fields,
 * and holds the handoff it reports; a handoff no run reports is an entry of its own; each handoff
 * holds its fields, open until the reader folds them (`HistoryHandoff`), and that fold lasts as
 * long as `DetailsHistory` holds it (`fold`); a run of uploads - one author's newest upload and
 * their uploads made at most a minute before it, with no other author's upload between them - is
 * one entry that opens each file, each with its own upload's pin, drawn under one key as the run
 * grows or a newer upload splits it (`runKeys`); a thread the history holds (`agents-only.ts`: a
 * thread the Legion daemon began, whoever wrote in it, or an agents' post tied to no text) is one
 * entry drawn whole, each turn's words whole at any length, with the marks of a post its author
 * corrected and with its Reply, which sets the line at the foot of the outline to reply to it.
 * What the line then sends lands here, not in the outline (`HeldLanding`): the reader's new turn
 * in that thread takes the focus once a read draws it, wholly in Details' view. Once a person has
 * written in an agents' post, the outline draws it and this list no longer does. The list waits
 * for its first answer of the runs and of the handoffs, and says under its heading where either
 * read failed, with a Retry, above the line of the newest run's experiment; under that line and
 * above the list stands one group for each task of the runs read that the plan says something of
 * or that has no run (`HistoryTasks`), in the server's order.
 *
 * `/activity`, `t v`, the address of a turn of such a thread, a handoff's page address and
 * `/steps` open Details here:
 * at `/activity` the heading is brought into Details' view once for each following of that
 * address (`useFollowing`), `t v` pressed there among them, except a reader's coming back to the
 * history they left drawn, who finds it where they left it;
 * `item` is the turn such an address names, which is marked, drawn with every entry above its
 * thread, and brought into view once for each following of its address;
 * `addressed` is the handoff or the newest run the other two name, whose entry is drawn however
 * old it is, with no page of the log read for it, and brought into view once for each following
 * of its address, the handoff's entry marked; a handoff the list does not hold is said to be
 * none, and an address that names no entry lands on the heading. It writes no read mark.
 * The line that says what is new is drawn at `visitMark`,
 * where the reader's mark stood as the history first drew in this visit, which
 * `DetailsHistory` holds while Details is shut and this list is not drawn: so a later move of
 * the mark, from another page or tab, leaves the line where the reader found it.
 *
 * On a phone Details is a sheet over the page, and a link followed in it closes it
 * (`Margin.tsx`), so a link of the history that leaves it - a file, a document, a row of the
 * outline - closes it. A turn's own time is that turn's address, which opens Details here, so
 * it keeps Details open (`KEEPS_DETAILS_ATTRIBUTE`); a turn's Reply, a button, closes it itself,
 * so that the line at the foot can take the focus. What the line then sends opens it again where
 * its landing is the history's (`HeldLanding.opensDetails`), and the history, which the close took
 * off the page with how far it was drawn, is drawn down to the thread the reply answers to land
 * it there, reading the log on for that thread where the log, read anew, does not reach it yet;
 * a close of Details before a read draws the reply ends its landing. A reply that lands in the
 * outline, as a person's reply to an agents' comment tied to no text does (decision 573), leaves
 * Details shut.
 */
export function IssueHistory({
  activityFollowing,
  addressed,
  fold,
  issue,
  item,
  open,
  state,
  visitMark,
}: {
  /** The following of `/activity` the reader is on (`useFollowing`), or undefined at any other
   *  address: each following of `/activity` brings the history's heading into Details' view
   *  once. */
  activityFollowing: string | undefined;
  /** The handoff or the newest run the address names, which the list draws and brings into view
   *  once for each following of that address, the handoff's entry marked. */
  addressed: AddressedHistory | undefined;
  /** The handoffs the reader folded on the issue's page, which `DetailsHistory` holds
   *  (`useHandoffFold`), so a fold outlives this list. */
  fold: HandoffFold;
  issue: PageIssue;
  /** The turn the address names, which the list marks, draws and brings into view once for each
   *  following of that address. */
  item: AddressedTurn | undefined;
  /** Whether Details is open (`DetailsHistory`): where it is a column of the page rather than a
   *  drawer, wherever it is drawn. The runs are read and the handoffs' bodies are read only while
   *  it is. */
  open: boolean;
  state: UserState | undefined;
  /** The reader's read mark for this visit (`DetailsHistory`), where the line that says what is
   *  new is drawn. */
  visitMark: number;
}): ReactNode {
  const issueKey = issue.key;
  const queryClient = useQueryClient();
  // The history's own filtered read of the log, leaving out the post-write event types it never
  // draws (`HISTORY_EXCLUDED_TYPES`), under its own key so it never shares Activity's unfiltered
  // cache. `eventRefreshTargets` invalidates `["events", issueKey]`, which covers this key too.
  const log = useInfiniteQuery({
    initialPageParam: null as number | null,
    queryKey: historyLogKey(issueKey),
    queryFn: ({ pageParam }) =>
      api.getIssueEvents(
        issueKey,
        pageParam === null
          ? { exclude_types: HISTORY_EXCLUDED_TYPES, limit: PAGE, order: "desc" }
          : { before: pageParam, exclude_types: HISTORY_EXCLUDED_TYPES, limit: PAGE }
      ),
    // A page can hold more than the server's 200 once a read of this key's own log sits above a
    // full response (mergeEventPages); it is still a full page with older events beneath it.
    getNextPageParam: (page) => (page.length >= PAGE ? page.at(-1)?.seq : undefined),
    // A refetch whose read predates an event held in page 0 must not take that event back.
    structuralSharing: (current, incoming) =>
      replaceEqualDeep(
        current,
        mergeEventPages(current as EventPages | undefined, incoming as EventPages)
      ),
  });
  // The first event of the whole log past the reader's read mark, shared with the Conversation
  // tab under its key: every thread carries `seq` 0, since the filtered log leaves out the events
  // that write a post, so its first turn's `created_at` against this moment tells whether the
  // thread is new (`history-model.ts`).
  const unreadBoundary = useQuery({
    ...issueUnreadBoundaryQuery(issueKey, visitMark),
    enabled: visitMark > 0 && issue.last_seq > visitMark,
  });
  const unreadFrom = unreadBoundary.data?.[0]?.created_at;
  // The issue's threads the history draws, read whole as Details opens, under the keys the
  // outline reads them by (`useIssueTree.ts`), so a view that read them whole - Conversation the
  // comments, Spec and Decisions the asks - costs this none, and an open of Details reads the
  // cache however long ago the view read it: never stale here, since the view's own reads and
  // every invalidation keep them current. No view reads the whole messages list, which holds
  // the threads the history draws and the outline leaves out, and only Conversation the whole
  // comments, so the opening of Details is the act that reads them (dispatch://INFRA-6679 K3,
  // K8). The asks tell a reply under a question, the outline's, from one under an approval
  // request.
  const comments = useQuery({
    ...issueCommentsQuery(issueKey),
    staleTime: Number.POSITIVE_INFINITY,
  });
  const messages = useQuery({
    ...issueMessagesQuery(issueKey),
    staleTime: Number.POSITIVE_INFINITY,
  });
  const asks = useQuery({ ...issueAsksQuery(issueKey), staleTime: Number.POSITIVE_INFINITY });
  // The runs of the issue's steps, each one entry, read as the Steps tab reads them: through its
  // catch-up while Details is open (`useCatchUp`), and through Retry, never on their own - the
  // query is never enabled and has no retry policy, so the catch-up's read is the one request
  // an opening sends, and nothing reads after Details shuts. Each refresh the event feed sends
  // the read, and each move of the runs' revision (`LegionRunsFollower`), starts the catch-up
  // again. A write of a run appends no event, so a run arrives by those reads alone.
  const runs = useQuery({ ...issueStepsQuery(issueKey), enabled: false, retry: false });
  useCatchUp(issueKey, open);
  // The bodies of the handoffs it draws, read only while Details is open, for the entries within
  // one screen of its view, once the history has landed (`useHandoffBodies`).
  const bodies = useHandoffBodies(issueKey, open);
  // Every handoff of the issue, with no body: each is drawn from its entry here, never from its
  // event, whose arrival reads the list again (`api/event-refresh.ts`).
  const handoffs = useQuery(handoffsQuery(issueKey));
  const issueState = stateForIssue(state, issueKey);
  const events = useMemo(() => log.data?.pages.flat() ?? [], [log.data]);
  // The blocks of the checks the log's refused-check lines name, the one line that names a
  // check's block.
  const refusedChecks = useMemo(
    () => [
      ...new Set(
        events.flatMap((event) =>
          event.type === "block.invalid" && event.payload.block_type === "check"
            ? [event.payload.block_id]
            : []
        )
      ),
    ],
    [events]
  );
  // Each such check's words alone, with no result (`results?check=<block id>&results=none`,
  // dispatch://INFRA-6679 K1), as the history reads a check's words and nothing else
  // (`historyBlocks`): a refused check's line names the check's block by its words instead of
  // its id. Under the per-check key with its result mode, so Verification's whole read of the
  // same check never shares this answer. A history that holds no such line sends none of it.
  const refused = useQueries({
    combine: (answers) => ({
      checks: answers.flatMap((answer) => answer.data?.checks ?? []),
      held: answers.every((answer) => answer.data !== undefined),
      reads: answers,
    }),
    queries: refusedChecks.map((check) => ({
      ...issueCheckResultsQuery(issueKey, { check, results: "none" }),
      ...EVENT_FRESH,
    })),
  });
  // The failure each of those reads' lines last gave the focus for, by the line's key, and the
  // box the lines stand in (`threadLines`, below).
  const saidFailures = useRef(new Map<string, number>());
  const threadLinesBox = useRef<HTMLDivElement | null>(null);
  // When the oldest event read so far was made, while older pages remain: a thread that began
  // before it waits for its page (`HistoryInput.loadedFrom`).
  const older = log.hasNextPage;
  const loadedFrom = useMemo(
    () =>
      older
        ? events.reduce<(typeof events)[number] | undefined>(
            (oldest, event) => (oldest === undefined || event.seq < oldest.seq ? event : oldest),
            undefined
          )?.created_at
        : undefined,
    [events, older]
  );
  // What the address names in the history, kept once the reader follows another address of the
  // issue, so the entry it drew stays drawn there however old it is (`HistoryInput.addressed`),
  // and no page of the log is read for it then either.
  const [kept, setKept] = useState<AddressedHistory | undefined>(undefined);
  if (addressed !== undefined && kept?.following !== addressed.following) setKept(addressed);
  // The day the reader is in, read every render so a midnight rollover moves the `Today` label;
  // the model is rebuilt only when one of its reads changes.
  const today = dateKey(new Date().toISOString());
  const days = useMemo(() => {
    // The outline's own ask input (`tree-drafts.ts`), so no turn is in both or neither.
    const everyAsk = issueAsks(issue.open_asks, asks.data);
    // The blocks are known once every read they come from has answered: the asks read, and the
    // read of each check a line names the block of. A read that failed before it answered holds
    // no answer, so until it does no line says that a block is gone.
    const answered = asks.data !== undefined && refused.held;
    return buildHistory({
      artifacts: issue.artifacts ?? [],
      asks: everyAsk,
      blocks: answered ? historyBlocks(issueKey, everyAsk, refused.checks) : undefined,
      comments: comments.data,
      events,
      handoffs: handoffs.data,
      issueCreatedAt: issue.created_at,
      lastReadSeq: visitMark,
      ...(kept === undefined ? {} : { addressed: kept }),
      ...(loadedFrom === undefined ? {} : { loadedFrom }),
      messages: messages.data,
      runs: runs.data,
      today,
      ...(unreadFrom === undefined ? {} : { unreadFrom }),
    });
  }, [
    asks.data,
    comments.data,
    events,
    handoffs.data,
    issue.artifacts,
    issue.created_at,
    issue.open_asks,
    issueKey,
    kept,
    loadedFrom,
    messages.data,
    refused.checks,
    refused.held,
    runs.data,
    today,
    unreadFrom,
    visitMark,
  ]);
  // The key each run of uploads is drawn under, held from one render to the next by its files'
  // uploads (`runKeys`), so a run a newer upload joins is drawn on, not drawn anew, and so is the
  // newer part of a run that upload splits.
  const runKeyOfUpload = useRef(new Map<number, string>());
  const drawnIds = useMemo(() => runKeys(days, runKeyOfUpload.current), [days]);
  // How far down the history is drawn (`historyDownTo`): to the place of the last entry drawn
  // (`HistoryPlace`), so an entry that arrives above it is drawn and takes no entry drawn out from
  // under the reader. Until that place is held, the first `HISTORY_PAGE` entries are drawn. It is
  // held from the render in which the log and every read the threads come from have answered, so
  // that a thread those reads bring stands among the first entries rather than above them, once
  // the log holds more entries than that or has ended (`short`).
  const [end, setEnd] = useState<HistoryPlace | undefined>(undefined);
  const firstEnd = useMemo(() => placeUnder(days, undefined, HISTORY_PAGE), [days]);
  const shownEnd = end ?? firstEnd;
  // The runs and the list of handoffs have each answered: an answer, or a failure, which is an
  // answer too (`standsFailed`). Until both have, the history draws its loading line and holds no
  // place, so no entry moves on its first draw as a run takes a handoff into its entry.
  const timelineAnswered =
    (runs.data !== undefined || runs.errorUpdateCount > 0) &&
    (handoffs.data !== undefined || handoffs.errorUpdateCount > 0);
  const settled =
    log.data !== undefined &&
    comments.status !== "pending" &&
    messages.status !== "pending" &&
    asks.status !== "pending" &&
    timelineAnswered;
  // Whether a press of the control, or of the next page's Retry in its place, waits for the next
  // entries it asked for, which are drawn once the log holds enough of them (`short`).
  const [asked, setAsked] = useState(false);
  // The entry of the thread that holds the turn the address names, which is drawn however far
  // under the entries drawn it stands, with every entry above it.
  const itemId = item?.id;
  const itemPlace = useMemo(
    () => (itemId === undefined ? undefined : turnPlace(days, itemId)),
    [days, itemId]
  );
  // The entry the address names, or last named on this page (`kept`): the one that holds the
  // handoff, or the newest run. It is drawn however far under the entries drawn it stands, with
  // every entry above it, and where it is older than the log read so far (`loadedFrom`) it stands
  // under every entry read, and the history reads on for none of them until a press asks.
  const keptPlace = useMemo(
    () => (kept === undefined ? undefined : addressedPlace(days, kept)),
    [days, kept]
  );
  const keptBeyond =
    keptPlace !== undefined &&
    loadedFrom !== undefined &&
    compareTimestamps(keptPlace.at, loadedFrom) < 0;
  // The writer's landing where it is the history's (`HeldLanding.in`), which this list lands
  // (`useHistoryLanding`), and the thread one the writer opened Details for answers
  // (`HeldLanding.opensDetails`), which is drawn however far under the entries drawn it stands, as
  // the thread of the turn an address names is: on a phone a turn's Reply closed Details, which
  // took this list off the page with how far Show more had drawn it, so the list mounts again over
  // its first entries, and a thread under them would draw no turn for the landing to go to.
  const writer = useOutlineWriter();
  const landing = writer?.landing?.in === "history" ? writer.landing : undefined;
  const reopenedFor = landing?.opensDetails === true ? landing.under?.id : undefined;
  const landingPlace = useMemo(
    () => (reopenedFor === undefined ? undefined : turnPlace(days, reopenedFor)),
    [days, reopenedFor]
  );
  // A landing the writer opened Details for whose thread the history does not draw yet: the log
  // is read on for it (`seeksThread`), and the landing waits while it is (`useHistoryLanding`).
  const landingUnread = reopenedFor !== undefined && landingPlace === undefined;
  const drawn = useMemo(() => historyDownTo(days, shownEnd), [days, shownEnd]);
  // Whether a press of Show more reads the log's next page before it draws the next entries:
  // while an older page is unread and `HISTORY_PAGE` or fewer entries are read and not drawn.
  const pressReads = older && drawn.left <= HISTORY_PAGE;
  // Whether the history reads the log's next page before it draws on. Its first entries wait
  // until it holds more than `HISTORY_PAGE`, and the next ones a press asks for until more than
  // `HISTORY_PAGE` are read and not drawn (`pressReads`), or in either case until the log has
  // ended: so each of those draws leaves an entry read and not drawn while an older page is
  // unread, and Show more says how many. Once the first entries are drawn (`end`), nothing but a
  // press reads on for the entries drawn next (`seeksThread` still reads on for the thread of an
  // address or of the writer's landing that the history does not hold yet): a history drawn down
  // to every entry read, as to the thread of the turn an address names where that thread is the
  // oldest entry read, reads the next page only when Show more is pressed, and Show more says
  // "0+" until then (R9). Nor do the first entries read on where the history is drawn down to the
  // entry a handoff's address or `/steps` names that stands older than the log read so far
  // (`keptBeyond`), whose pages between are read at a press.
  const short = asked ? pressReads : end === undefined && older && drawn.left === 0 && !keptBeyond;
  // The failure of the last read of the log's next page, which the history holds itself until a
  // next page lands. TanStack Query derives `isFetchNextPageError` from the log's last fetch, so
  // a refetch of the log, which a live event sends, would take that failure away, and with it the
  // Retry under the reader's focus, and would let the history read the page again unasked. It is
  // taken as a read of the next page (`readOlderPage`) ends in failure, with the log's count of
  // failures then (`errorUpdateCount`), which keys the line that says it, so a refetch that fails
  // after it does not say it again, and with the number of pages the log then held: a next page
  // that lands adds one, where a refetch reads the pages held again. A read of the next page the
  // reader's press sends again keeps it while that read is out, and so does a refetch that ends
  // that read before it lands. It goes once the log holds no next page, or no page.
  const [heldFailure, setHeldFailure] = useState<{ failure: number; pages: number }>();
  const pagesHeld = log.data?.pages.length ?? 0;
  const pageFailure =
    log.isFetchNextPageError && !log.isFetchingNextPage
      ? heldFailure?.failure === log.errorUpdateCount && heldFailure.pages === pagesHeld
        ? heldFailure
        : { failure: log.errorUpdateCount, pages: pagesHeld }
      : heldFailure !== undefined && log.hasNextPage && pagesHeld <= heldFailure.pages
        ? heldFailure
        : undefined;
  if (pageFailure !== heldFailure) setHeldFailure(pageFailure);
  const nextPageFailed = pageFailure !== undefined;
  const readFailed = log.isError || nextPageFailed;
  // A failed read of the log stops the reading on: the history draws what it holds, and the next
  // page's Retry reads on from there (`failed` below). The next page's failure stops it until a
  // next page lands, whatever a refetch of the log does meanwhile, but while a read of that page
  // that the reader pressed for is out.
  const stopped = (nextPageFailed && !log.isFetchingNextPage) || (log.isError && !log.isFetching);
  // The first entries wait under the loading line while the history reads on for them; a press
  // of Show more made before the threads' reads answer finds them drawn, and keeps them.
  const firstFill = end === undefined && !asked && short && !stopped;
  const listDrawn = log.data !== undefined && !firstFill && timelineAnswered;
  // Whether a press waits for the pages its next entries are read from.
  const pressWaits = asked && !stopped;
  // Each move of the place is drawn in the render that finds it, before React commits anything:
  // to the thread of the turn the address names, else, once the threads' reads have settled, to
  // the entry a handoff's address or `/steps` names, else to the thread of the writer's landing,
  // where it stands under the entries drawn.
  const reach = [itemPlace, settled ? keptPlace : undefined, landingPlace].find(
    (place) => place !== undefined && (shownEnd === undefined || comparePlaces(place, shownEnd) < 0)
  );
  let nextEnd = end;
  if (asked && !short) {
    setAsked(false);
    nextEnd = placeUnder(days, shownEnd, HISTORY_PAGE);
  } else if (reach !== undefined) {
    nextEnd = reach;
  } else if (end === undefined && settled && (!short || stopped)) {
    nextEnd = shownEnd;
  }
  if (nextEnd !== end) setEnd(nextEnd);
  // The address of a turn of a thread that began before the oldest event read so far names an
  // entry the history does not hold yet (`HistoryInput.loadedFrom`), and so can the landing the
  // writer opened Details for: nothing reads the log while Details is shut, so its pages can
  // leave the cache before the reply is sent, and the log read anew holds its first page alone. So
  // the log is read on, one page at a time, until that thread is in or the log has ended; the
  // history is then drawn down to that thread, where the landing below marks the address's turn
  // and brings it on screen, and the writer's lands on the reader's new turn
  // (`useHistoryLanding`). It waits for the comments and messages the threads are drawn from,
  // before which no thread is drawn at all, and for every read in flight, so each page is one
  // request. A read that failed stops it: a failed next page says so with its Retry until a next
  // page lands, whatever a refetch of the log does after it (`pageFailure`), and a refetch that
  // failed over the pages held draws no line, which leaves the control under the entries to read
  // on.
  const seeksThread =
    ((item !== undefined && itemPlace === undefined) || landingUnread) &&
    comments.data !== undefined &&
    messages.data !== undefined &&
    log.hasNextPage &&
    !log.isFetching &&
    !readFailed;
  // The read of the next page while it is out, from a press of Show more, of the next page's
  // Retry, or the history's own reading on: a press made meanwhile joins it and sends nothing,
  // where the render's `isFetchingNextPage` can be older than a second press made before React
  // draws the first one's read. It is marked here, and not joined by `cancelRefetch: false`,
  // which joins whatever read of the log is out: a refetch a live event sent, common on a busy
  // issue, would take the press and read no page. A press with no such read out reads the next
  // page as `fetchNextPage` does by default, ending a refetch that is out. The read's end is
  // drawn again once it is no longer marked, since the render its page lands in can come first,
  // and the history reads on from that one.
  const olderRead = useRef<Promise<unknown> | null>(null);
  const [, setOlderReadsEnded] = useState(0);
  const readOlderPage = () => {
    if (olderRead.current !== null) return;
    olderRead.current = log.fetchNextPage().finally(() => {
      olderRead.current = null;
      setOlderReadsEnded((ended) => ended + 1);
    });
  };
  // The history reads on, a page at a time, for the thread of the turn an address names or of the
  // writer's landing, or for the entries it draws next (`short`), once the threads' reads have
  // answered, while no read of the log is out, and never after one failed: the next page's
  // failure, which a refetch leaves standing, is read again only by a press.
  const readsOn = seeksThread || (short && settled && !log.isFetching && !readFailed);
  useEffect(() => {
    if (readsOn) readOlderPage();
  });
  const togglePin = (eventId: number) =>
    writePin(queryClient, issueKey, (dismissed) => ({
      id: eventItemId({ id: eventId }),
      op: isPinnedEvent(dismissed, eventId) ? "unpin" : "pin",
    }));
  // The history's anchor, which keeps the reader's place in Details (`ViewportAnchor` below).
  const anchor = useRef<ViewportAnchor>(null);
  const heading = useRef<HTMLHeadingElement>(null);
  // The handoff the page address names, where it names one, and the entry of the list that holds
  // it, or the newest run at `/steps`: marked (`Entry`'s `addressed`) where it holds a handoff,
  // and its fields drawn open (`useHandoffFold`).
  const addressedHandoff = addressed?.kind === "handoff" ? addressed : undefined;
  const addressedHere = addressed === undefined ? undefined : keptPlace;
  // What an address names - a turn, the heading at `/activity`, or the entry a handoff's address
  // or `/steps` names - is brought into Details' view once for each following of that address,
  // as the list first draws it there, and kept there by the history's anchor
  // (`useHistoryLandings`).
  const landed = useHistoryLandings({
    activityFollowing,
    addressed,
    addressedEntry: addressedHere?.id,
    anchor,
    heading,
    item,
    listDrawn,
  });
  // The bodies' loader starts once the history has landed where the address it is at lands it,
  // after the landings above; the handoff such an address names, where the history draws it, is
  // the first it asks for.
  useEffect(() => {
    if (listDrawn && landed()) {
      bodies.band.landed(
        addressedHandoff !== undefined && addressedHere !== undefined
          ? addressedHandoff.id
          : undefined
      );
    }
  });
  // The history is newest first, so every event the feed prepends lands above a reader who is
  // down in it: the anchor holds the entry they are on where it was, in the box it scrolls in -
  // Details' own, or the document outside the shell. It follows each entry's own id
  // (`data-history-entry`), not its `data-event-seq`: every thread carries seq 0, since the
  // filtered log leaves out the events that write a post, so a thread's seq names no one entry.
  // That box is found once the list is drawn; moving the panel to another host remounts it.
  const anchorRoot = useRef<HTMLElement | null>(null);
  const scroller = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => {
    if (listDrawn) scroller.current = scrollingAncestor(anchorRoot.current);
  }, [listDrawn]);
  // The band of the handoffs' bodies is the view of that box, one screen above and below it.
  useLayoutEffect(() => {
    if (!listDrawn) return;
    bodies.band.observeIn(scroller.current);
    return () => bodies.band.stop();
  }, [bodies.band, listDrawn]);
  // A reader whose focus is on another control of the box the history scrolls in - a chord
  // left it on the collaborators, a field of Details is being edited - is reading that control,
  // not the history: the history holds no place then, or holding one would scroll the box off
  // what the reader is on as the history fills in beneath it.
  const holdsPlace = () => {
    const active = document.activeElement;
    const box = scroller.current;
    return (
      box === null ||
      active === null ||
      !box.contains(active) ||
      anchorRoot.current?.closest("section")?.contains(active) === true
    );
  };
  // The control under the last entry drawn, Show more, draws the next entries and moves the
  // focus to the first entry it added, as Show more under every other list of Details does
  // (`details-leaves.tsx`'s `useListPages`), whether the control stays or goes: to that entry's
  // first control, wherever it stands, and where it holds none - a run that reports no handoff -
  // to the entry itself, which takes a focus moved to it and names its run (`Entry`). Only a
  // press that adds no entry - a page whose events are all events the outline draws - hands the
  // focus on otherwise: to a control the press added that the reader can see, one under the
  // entries drawn before the press before one above them, as the next entries are drawn where the
  // control stood; else any the press added; else the control again, where entries or pages are
  // left; else the last control drawn before the press, which stood just above it; and only then
  // the heading, above the whole list. A press that reads older pages first moves it once they
  // have landed and its entries are drawn.
  // A control of the history that goes away under the reader's focus so leaves the focus in the
  // history, never on the page, as Details' Unpin does (`IssuePins.tsx`). The Retry of a failed
  // next page, which stands where the control stood, hands it on the same way; the Retry of a
  // failed read of the log, gone once the read lands, hands it to the heading. None of them is
  // disabled while it reads, since Chromium drops the focus of a focused button that turns
  // disabled to the page, so the focus stays on the control pressed while its read is out, and a
  // press of it then joins that read rather than ending it and sending another (`readOlderPage`
  // for a page, `retryRead` for the log). Each press, made with the focus on its control, is held
  // until what it asked for is drawn, and a press of the control already held keeps the first
  // press's hold, the controls drawn before it with it, so the press that joins changes nothing of
  // the hand-on; then a focus left on the page moves, and so does one still on that control once
  // what it asked for is drawn, while a read that failed leaves it there, beside the line that
  // says so. A reader who has put the focus elsewhere by then keeps it there. From the press until
  // its reads settle, Details keeps the place of the entry next to the pressed control
  // (`keepEntryBeside`), so the entries drawn under it leave that entry where the reader saw it.
  // The one move of Details a hand-on makes is to bring the element it gives the focus to into
  // Details' view, by the least scroll (`handTo`), and keep it wholly there as it grows
  // (`keepFocusedInView`): the first entry a press draws can stand below the view, as under a new
  // day's line, where a keyboard reader would not see the focus. The entry the focus moved to is
  // then the place Details holds as the entries above it change height (`ViewportAnchor` records
  // the place at every focus moved into its rows).
  const pressed = useRef<
    | {
        /** The controls and the entries drawn as the press was made. */
        readonly before: HeldParts;
        readonly control: Element;
        readonly kind: "more";
        /** Whether the press reads older pages of the log before it draws (`pressReads`). */
        readonly reads: boolean;
      }
    | { readonly control: Element; readonly kind: "retry" }
  >(undefined);
  const more = useRef<HTMLButtonElement>(null);
  const failure = useRef<HTMLDivElement>(null);
  const controlsOfList = () => [
    ...(anchorRoot.current?.querySelectorAll<HTMLElement>(ENTRY_CONTROLS) ?? []),
  ];
  const entriesOfList = () => [
    ...(anchorRoot.current?.querySelectorAll<HTMLElement>(
      `[data-history-day] > ol > [${HISTORY_ENTRY_ATTRIBUTE}]`
    ) ?? []),
  ];
  const heldParts = (): HeldParts => ({
    controls: new Set(controlsOfList()),
    entries: new Set(entriesOfList()),
  });
  // The place Details keeps from a press of Show more or of either Retry that sends a read,
  // made with the focus on its control or not, until the reads it sent settle: that of the
  // entry next to the control, the list's last over Show more and the next page's Retry, its
  // first under the log's Retry. The control is outside the entries, so while the focus is on
  // it no act of the reader's names a place, and entries that grow above it as the next ones are
  // drawn would take the entries under them, the new ones with them, out of Details' view. The
  // history's anchor keeps it (`keepRow`).
  const keeping = useRef(false);
  const keepEntryBeside = (control: "above" | "under") => {
    const entries = anchorRoot.current?.querySelectorAll<HTMLElement>(
      `[${HISTORY_ENTRY_ATTRIBUTE}]`
    );
    keeping.current = true;
    anchor.current?.keepRow(
      entries === undefined ? null : entries.item(control === "under" ? entries.length - 1 : 0)
    );
  };
  // The keeping of the element the last hand-on gave the focus to in Details' view
  // (`keepFocusedInView`): the next hand-on ends it, and so does the history going.
  const focusKept = useRef<AbortController | null>(null);
  useEffect(() => () => focusKept.current?.abort(), []);
  // Brings `element` wholly into Details' view by the least scroll, the one `block: "nearest"`
  // makes (`nearestScroll`): each hand-on of a press below (`handTo`), and the landing of a write
  // that answered a turn here (`useHistoryLanding`), which brings the turn there before its
  // control takes the focus. The scroll is of Details' box alone, never of the page under it, and
  // the history's anchor takes it for its own (`scrollBox`), so its event records no place.
  const bringIntoBox = (element: HTMLElement) => {
    const box = scroller.current;
    if (box === null) return;
    const by = nearestScroll(element.getBoundingClientRect(), box.getBoundingClientRect());
    if (by !== 0) anchor.current?.scrollBox(by);
  };
  // Gives `element` the focus, brought first into Details' view (`bringIntoBox`). The scroll comes
  // before the focus, which then scrolls nothing (`preventScroll`), so that the focus moving into
  // the entries, which the anchor records as the reader's place, is recorded where the reader
  // sees it. The element can grow after the focus, as a reference in an entry's line does once its
  // target's name is read, so it is kept wholly in Details' view by the same least scroll until
  // the reader acts (`keepFocusedInView`). It can also stop being a link, as such a reference does
  // once its target answers that it is missing: the focus then goes on to the entry's first
  // control left, the same way.
  const handTo = (element: HTMLElement) => {
    focusKept.current?.abort();
    focusKept.current = null;
    bringIntoBox(element);
    element.focus({ preventScroll: true });
    const box = scroller.current;
    if (box !== null) {
      focusKept.current = keepFocusedInView(
        element,
        box,
        (by) => anchor.current?.scrollBox(by),
        handTo
      );
    }
  };
  useLayoutEffect(() => {
    const press = pressed.current;
    const reads = press?.kind === "retry" || press?.reads === true;
    if (press === undefined || (reads && (log.isFetching || pressWaits))) return;
    pressed.current = undefined;
    const active = document.activeElement;
    const onPage = active === null || active === document.body;
    const onPressedAfterRead = active === press.control && !(reads && readFailed);
    if (!onPage && !onPressedAfterRead) return;
    if (press.kind === "retry") {
      const retried = failure.current?.querySelector("button") ?? heading.current;
      if (retried !== null) handTo(retried);
      return;
    }
    // The entries it drew stand under every control drawn before it, where Show more stood, once
    // the entry next to the pressed control is back where it stood: the place kept from the press
    // (`keepEntryBeside`), which `ViewportAnchor` restored in this commit before this runs.
    const { controls, entries } = press.before;
    const lastBefore = [...controls].filter((control) => control.isConnected).at(-1);
    const isBelow = (element: HTMLElement) =>
      lastBefore === undefined ||
      (lastBefore.compareDocumentPosition(element) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0;
    const firstAdded = entriesOfList().find((entry) => !entries.has(entry) && isBelow(entry));
    const first = firstAdded?.querySelector<HTMLElement>(ENTRY_CONTROLS) ?? firstAdded;
    if (first != null) {
      handTo(first);
      return;
    }
    const added = controlsOfList().filter((control) => !controls.has(control));
    const view = scroller.current?.getBoundingClientRect() ?? {
      bottom: window.innerHeight,
      top: 0,
    };
    const inView = (control: HTMLElement) => {
      const at = control.getBoundingClientRect();
      return at.height > 0 && at.top >= view.top && at.bottom <= view.bottom;
    };
    const target =
      added.find((control) => isBelow(control) && inView(control)) ??
      added.find(inView) ??
      added.find(isBelow) ??
      added[0] ??
      more.current ??
      lastBefore ??
      heading.current;
    if (target !== null) handTo(target);
  });
  // The place kept from the press goes once the reads it sent have settled, after the hand-on,
  // whatever that did: the focus it moved into the entries is the reader's place from then on,
  // which the anchor recorded as the focus moved and leaves alone here, and a focus it left
  // where the reader put it names no place in the history.
  useLayoutEffect(() => {
    if (!keeping.current || log.isFetching || pressWaits) return;
    keeping.current = false;
    anchor.current?.keepRow(null);
  });
  // A write from the line at the foot that answered a turn of a thread this history holds is the
  // history's to land (`useHistoryLanding`). A landing whose thread is not drawn yet waits while
  // the history reads the log on for that thread, and no longer: a read that failed stops that
  // reading (`seeksThread`) and ends the landing, and the reader has the failed read's Retry line
  // where the next page's read failed, or Show more under the entries where a refetch over the
  // pages held failed.
  useHistoryLanding({
    bringIntoBox,
    days,
    endLanding: writer?.landed,
    handTo,
    landing,
    list: anchorRoot,
    open,
    readsOnForThread: landingUnread && log.hasNextPage && !readFailed,
  });
  // The history draws the log it holds whatever the last read's outcome. The log's own line
  // stands under the heading, in place of the loading line, while the log stands failed
  // (`standsFailed`). A failed next page is said where Show more is, below the pages held, and
  // its Retry reads that page again; that line stays until a next page lands, while the page is
  // read again and whatever a refetch of the log does meanwhile (`pageFailure`). Where every
  // entry read is drawn, the Retry stands in Show more's place and Show more is not drawn: a
  // press of either reads that page.
  const logFailed = standsFailed(log);
  const saysFailure = logFailed || nextPageFailed;
  const failed = saysFailure ? (
    <div ref={failure}>
      <DetailsErrorLine
        error={log.error}
        failure={pageFailure?.failure ?? log.errorUpdateCount}
        message={ANSWER_LINES.history_unreadable}
        onRetry={() => {
          // The next page's Retry stands where Show more stood, and does its work and hands the
          // focus on as it does; the log's Retry, under the heading, to the heading. Neither is
          // disabled while it reads, since Chromium drops the focus of a focused button that
          // turns disabled to the page, so a read that fails again leaves the focus on it; it
          // reads busy while its own read is out, and a press then joins that read rather than
          // ending it and sending another: the next page's as `readOlderPage` says, which ends a
          // refetch of the log that is out, the log's by `retryRead`, which the query decides as
          // the press lands, as the render's `isFetching` can be older than a second press made
          // before React draws the first one's read.
          const active = document.activeElement;
          if (
            active !== null &&
            failure.current?.contains(active) === true &&
            pressed.current?.control !== active
          ) {
            pressed.current = nextPageFailed
              ? { before: heldParts(), control: active, kind: "more", reads: true }
              : { control: active, kind: "retry" };
          }
          keepEntryBeside(nextPageFailed ? "under" : "above");
          if (nextPageFailed) {
            setAsked(true);
            readOlderPage();
          } else void retryRead(log)();
        }}
        retrying={nextPageFailed ? log.isFetchingNextPage : log.isFetching}
      />
    </div>
  ) : null;
  // Show more reads busy while the history reads older pages for the next entries it draws.
  const readsPage = short && !stopped;
  // Each read of what the history draws beside its log that stands failed (`standsFailed`): the
  // comments, the messages and the asks Details' opening read, and each refused check's words,
  // each with a Retry that asks that read alone again, under the heading, as the log's own line
  // stands (dispatch://INFRA-6679's act table). A line's Retry takes the focus once for each
  // failure it says, where the focus is in Details or nowhere, as the answer to the opening.
  const threadLines = [
    { key: "comments", message: STATE_LINES.comments_unreadable, read: comments },
    { key: "messages", message: STATE_LINES.messages_unreadable, read: messages },
    { key: "asks", message: STATE_LINES.asks_unreadable, read: asks },
    ...refused.reads.map((read, index) => ({
      key: `check:${refusedChecks[index] ?? ""}`,
      message: STATE_LINES.results_unreadable,
      read,
    })),
  ].filter(({ read }) => standsFailed(read));
  const threadFailure = threadLines.find(
    ({ key, read }) => read.errorUpdateCount > (saidFailures.current.get(key) ?? 0)
  );
  // biome-ignore lint/correctness/useExhaustiveDependencies: `threadFailure` is new on each render; its key and count are what the effect acts on
  useEffect(() => {
    if (threadFailure === undefined) return;
    saidFailures.current.set(threadFailure.key, threadFailure.read.errorUpdateCount);
    const active = document.activeElement;
    const details = threadLinesBox.current?.closest(`aside[${DETAILS_ATTRIBUTE}]`);
    if (active !== null && active !== document.body && details?.contains(active) !== true) return;
    threadLinesBox.current
      ?.querySelector<HTMLElement>(`[data-history-read="${threadFailure.key}"] button`)
      ?.focus();
  }, [threadFailure?.key, threadFailure?.read.errorUpdateCount]);
  // The history reads busy while a read it draws from is out (`settled`): the threads Details'
  // opening read come in after its log, and its loading line stands until the log answers.
  const busy = !settled || refused.reads.some((read) => read.isPending);

  return (
    <section
      aria-busy={busy || undefined}
      aria-label={CONTROL_LABELS.history}
      className="flex min-w-0 flex-col gap-1 outline-none"
      data-testid="issue-history"
      tabIndex={-1}
    >
      <h2
        className={`text-sm font-semibold outline-none ${pageInkText}`}
        ref={heading}
        tabIndex={-1}
        {...pageChrome}
      >
        {CONTROL_LABELS.history}
      </h2>
      {nextPageFailed ? null : failed}
      {threadLines.length === 0 ? null : (
        <div className="flex min-w-0 flex-col gap-1" ref={threadLinesBox}>
          {threadLines.map(({ key, message, read }) => (
            <div data-history-read={key} key={key}>
              <DetailsErrorLine
                error={read.error}
                failure={read.errorUpdateCount}
                message={message}
                onRetry={() => void read.refetch({ cancelRefetch: false })}
                retrying={read.isFetching}
              />
            </div>
          ))}
        </div>
      )}
      <HistoryTasks
        handoffId={addressedHandoff?.id}
        handoffs={handoffs}
        heading={heading}
        runs={runs}
      />
      {!listDrawn && !logFailed ? (
        <p className={`text-xs ${pageQuietText}`} {...pageChrome}>
          {ANSWER_LINES.loading_history}
        </p>
      ) : listDrawn ? (
        <ViewportAnchor
          enabled={holdsPlace}
          item={HISTORY_ENTRY_ATTRIBUTE}
          ownsScrollAnchoring
          ref={anchor}
          rootRef={anchorRoot}
          scroller={scroller}
        >
          <ol
            aria-label={CONTROL_LABELS.history_list}
            className="flex min-w-0 flex-col gap-1"
            {...authorText}
          >
            {drawn.days.map((day) => (
              <li className="flex min-w-0 flex-col" data-history-day={day.date} key={day.date}>
                <p className={DAY_LINE}>{day.label}</p>
                <ol className="flex min-w-0 flex-col">
                  {day.entries.map((entry) => {
                    const drawnId = drawnIds.get(entry.id) ?? entry.id;
                    return (
                      <Entry
                        addressed={addressedHandoff === undefined ? undefined : addressedHere?.id}
                        bodies={bodies.value}
                        drawnId={drawnId}
                        fold={fold}
                        entry={entry}
                        issueKey={issueKey}
                        item={item?.id}
                        key={drawnId}
                        onPin={togglePin}
                        pinned={(id) => isPinnedEvent(issueState.dismissed ?? [], id)}
                      />
                    );
                  })}
                </ol>
              </li>
            ))}
          </ol>
        </ViewportAnchor>
      ) : null}
      {nextPageFailed ? failed : null}
      {listDrawn && (drawn.left > 0 || (log.hasNextPage && !nextPageFailed)) ? (
        <button
          aria-busy={readsPage || undefined}
          className={`${SHOW_MORE_CONTROL} self-start`}
          onClick={(event) => {
            // Not disabled while its pages are read, since Chromium drops the focus of a focused
            // button that turns disabled to the page: a press then joins the read of the page
            // that is out (`readOlderPage`), and keeps the first press's hold. It draws the next
            // entries at once where more than `HISTORY_PAGE` are read and not drawn, or the log
            // has ended, and else reads older pages first until it can (`pressReads`, `short`).
            const control = event.currentTarget;
            if (document.activeElement === control && pressed.current?.control !== control) {
              pressed.current = { before: heldParts(), control, kind: "more", reads: pressReads };
            }
            keepEntryBeside("under");
            if (pressReads) {
              setAsked(true);
              readOlderPage();
            } else {
              setEnd((held) => placeUnder(days, held ?? shownEnd, HISTORY_PAGE));
            }
          }}
          ref={more}
          type="button"
          {...pageChrome}
        >
          {readsPage ? (
            ANSWER_LINES.loading_older
          ) : (
            // The count is of the entries read and not drawn, with "+" while an older page of
            // the log is unread: "0+" where every entry read is drawn and no read of the next
            // page has failed, since once the first entries are drawn only a press reads on for
            // the entries drawn next (`short`; `seeksThread` still reads on for the thread of an
            // address or of the writer's landing that the history does not hold yet): the history
            // drawn down to the thread of the turn an address names, or of the writer's landing,
            // where that thread is the oldest entry read; the history drawn down to the entry a
            // handoff's address or `/steps` names that stands older than the log read so far
            // (`keptBeyond`); a first view whose reading on a refetch that failed over the pages
            // held stopped; or the entries left under the last one drawn gone from the history,
            // as a thread a person wrote in goes to the outline.
            // Where the next page's read failed, its Retry stands in this control's place instead.
            // The control stands only while an entry read is left to draw or an older page is
            // unread, so it always says a count, and it goes once the log has ended with every
            // entry drawn.
            <ShowMoreWords
              count={
                <span data-history-left="" {...authorText}>
                  {log.hasNextPage ? `${drawn.left}+` : drawn.left}
                </span>
              }
            />
          )}
        </button>
      ) : null}
    </section>
  );
}

/** What a press of Show more found drawn: each control of the list, and each entry. */
interface HeldParts {
  readonly controls: ReadonlySet<HTMLElement>;
  readonly entries: ReadonlySet<HTMLElement>;
}

/**
 * Keeps `element`, which a hand-on of the history just gave the focus to, wholly in the view of
 * `box`, Details' own, through its own later changes of height, by the least scroll
 * (`nearestScroll`), which `moveBy` makes. The element can grow after the hand-on: a reference
 * in an entry's line is drawn by its address until the names of the references are read, then by
 * its target's name, which can wrap over several lines and take the focused link's foot below the
 * view, where a keyboard reader no longer sees the whole focus. An element taller than the view,
 * or one that lies wholly outside it, is left where it is: the reader's place went elsewhere then.
 * Chromium's resize observer reports no change of an element drawn inline, as a link in a line of
 * words is, so the entry the element stands in is watched, else the element itself. A browser
 * calls resize observers back in the order they were made, so the history's anchor, whose
 * observer is made as the list mounts, first puts back the element's top where a growth moved it
 * (`ViewportAnchor`'s `contentResized`), and this then brings the element's foot into the view.
 * The keeping ends as the focus leaves the element and at the reader's first act, a key, a press,
 * a wheel or a touch (`abortOnReaderAct`; the press that made the hand-on came before it).
 * Where the element stops being a control before the reader acts and the focus falls to nothing
 * with it, the focus goes to the first control left in the entry the element stood in, given by
 * `handOn`, which keeps that control in view the same way. A reference link does so once its
 * target answers that it is missing: its renderer takes its `href` away and leaves its words as
 * plain text (`RefLink`), and Chromium then moves the focus off it to the body, with a `focusout`
 * that names no next element. The entry is found again by its id, as React can draw it anew. A
 * focus that moved to another element, or off an element that is still a control, is the
 * reader's or the page's, and stays there. Chromium sends a removed element a `focusout` too, a
 * browser may send it none, so a removal is also heard from a mutation observer of Details' box;
 * the `focusout` is read once the change that sent it is done.
 * Returns the keeping, which aborting ends sooner, as the next hand-on does.
 */
function keepFocusedInView(
  element: HTMLElement,
  box: HTMLElement,
  moveBy: (by: number) => void,
  handOn: (control: HTMLElement) => void
): AbortController {
  const kept = abortOnReaderAct();
  const entry = element.closest<HTMLElement>(`[${HISTORY_ENTRY_ATTRIBUTE}]`);
  const entryId = entry?.getAttribute(HISTORY_ENTRY_ATTRIBUTE);
  // The focus has left the element: the keeping ends, and the focus goes on where the element
  // stopped being a control and took the focus to nothing with it.
  const left = () => {
    if (kept.signal.aborted) return;
    kept.abort();
    const active = document.activeElement;
    const stands = element.isConnected && element.matches(ENTRY_CONTROLS);
    if (entryId == null || stands || (active !== null && active !== document.body)) return;
    const control = box
      .querySelector(`[${HISTORY_ENTRY_ATTRIBUTE}="${CSS.escape(entryId)}"]`)
      ?.querySelector<HTMLElement>(ENTRY_CONTROLS);
    if (control != null) handOn(control);
  };
  const sizes = new ResizeObserver(() => {
    if (document.activeElement !== element) {
      left();
      return;
    }
    const at = element.getBoundingClientRect();
    const view = box.getBoundingClientRect();
    if (at.height > view.height || !overlaps(at, view)) return;
    const by = nearestScroll(at, view);
    if (by !== 0) moveBy(by);
  });
  const removals = new MutationObserver(() => {
    if (!element.isConnected) left();
  });
  kept.signal.addEventListener("abort", () => {
    sizes.disconnect();
    removals.disconnect();
  });
  sizes.observe(entry ?? element);
  if (entryId != null) removals.observe(box, { childList: true, subtree: true });
  element.addEventListener("focusout", () => queueMicrotask(left), { signal: kept.signal });
  return kept;
}
