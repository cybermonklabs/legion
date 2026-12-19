import {
  hashKey,
  type Query,
  type QueryClient,
  type QueryKey,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { type ReactNode, useContext, useRef, useState } from "react";

import { askThreadQuery, issueAsksQuery, usersQuery } from "../../api/queries";
import { drawsFailure, drawsLoading } from "../../api/read-failure";
import { promoteFetchOutOf, useReadOnReach } from "../../api/read-purpose";
import type { Ask } from "../../api/types";
import { useHeldThroughAnswer } from "../../components/held-press";
import { MultiSelect } from "../../components/MultiSelect";
import { QueryError } from "../../components/QueryError";
import { usePageWords } from "../../components/tooltips";
import { badgeLow, badgePrimary, pageLabelChip, pagePaneBg } from "../../theme/classes";
import { pageQuietText, textMutedOnSurface } from "../../theme/shell-classes";
import { askArtifactId } from "../inbox/ask-comment";
import { askWaitingOnPerson } from "../inbox/list-row";
import {
  type AskHandOnWrite,
  type AskHandOnWrites,
  AskHandOnWritesContext,
  useAskHandOn,
  useInboxAskHandOn,
} from "../inbox/useAskHandOn";
import {
  badgeReachHandlers,
  badgeSelectBadge,
  badgeSelectPageBadge,
  badgeSelectPageTrigger,
  badgeSelectPageWrapper,
  badgeSelectTrigger,
  badgeSelectWrapper,
} from "../issue/badge-select";
import { ReferenceReadsHeld } from "../refs/reference-reads-held";
import { Timestamp } from "../refs/Timestamp";
import { KeptNoteNotice } from "../writes/KeptWriteNotice";
import { ASK_HAND_ON_WORDS } from "./ask-body-words";
import { authored, type TextMarks } from "./ask-text";
import { inboxQuery } from "../inbox/inbox-query";

/** The row that heads the people: no pick takes it, and it is the value where the server names
 *  nobody. */
const NOBODY = Object.freeze({ label: ASK_HAND_ON_WORDS.nobody, value: "" });

/** The exact ask sources, including the Inbox only when its cached rows contain this ask. */
function askCardReadKeys(client: QueryClient, ask: Ask): QueryKey[] {
  const keys: QueryKey[] = [];
  const inbox = inboxQuery().queryKey;
  if (client.getQueryData(inbox)?.some((row) => row.id === ask.id)) keys.push(inbox);
  keys.push(["ask", ask.id], askThreadQuery(ask.id).queryKey);
  if (ask.issue_key === null) {
    keys.push(["artifact", askArtifactId(ask), "asks"]);
  } else {
    const all = issueAsksQuery(ask.issue_key).queryKey;
    keys.push(all);
    if (ask.state === "open") keys.push([...all, "open"]);
    keys.push([...all, "thread"]);
  }
  return keys;
}

/** Whether the exact cached source `query` leaves an opening uncertain now: a read of it is out,
 *  or a refresh of it is owed that no fetch has paid yet (`isInvalidated`) while something renders
 *  it (`isActive`), such as one the refresh scheduler holds back for its interval. A source that
 *  nothing renders draws none of the card, so a refresh owed to it, which waits for something to
 *  render it again, says nothing about whom the card shows the ask waiting on. */
function sourceUncertain(query: Query | undefined): boolean {
  return (
    query !== undefined &&
    (query.state.fetchStatus !== "idle" || (query.state.isInvalidated && query.isActive()))
  );
}

/** Promotes existing exact ask-source fetches and returns this opening's uncertainty check.
 * A source is uncertain at opening or at the pick where it is uncertain (`sourceUncertain`).
 * Query identity and success counts also catch a later answer before its observer renders,
 * including a replaced query whose count restarted. No clock comparison is needed. */
export function observeAskCardReads(client: QueryClient, ask: Ask): () => boolean {
  const cache = client.getQueryCache();
  let uncertain = false;
  const sources = askCardReadKeys(client, ask).map((queryKey) => {
    const query = cache.get(hashKey(queryKey));
    if (sourceUncertain(query)) uncertain = true;
    promoteFetchOutOf(client, queryKey);
    return { dataUpdateCount: query?.state.dataUpdateCount, query, queryKey };
  });
  return () => {
    for (const source of sources) {
      const query = cache.get(hashKey(source.queryKey));
      if (query !== source.query || query?.state.dataUpdateCount !== source.dataUpdateCount) {
        uncertain = true;
      }
    }
    for (const key of askCardReadKeys(client, ask)) {
      if (sourceUncertain(cache.get(hashKey(key)))) uncertain = true;
      promoteFetchOutOf(client, key);
    }
    return uncertain;
  };
}

/**
 * Who an open ask waits on, and a control that hands it to somebody else, where a host draws it
 * beside the card: a focused ask's facts on the new issue page (`FocusedNodeFacts`), and an Inbox
 * row whose hand-on is out or refused. The card itself hands its ask on from its menu
 * (`useAskCardMenu`'s Hand this question to…, which opens `PeoplePicker`).
 *
 * The badge shows the server's `waiting_on_person`: the explicit recipient, issue assignee, or project default.
 * `MultiSelect` opens its people list, and typing narrows it.
 * Picking somebody else hands the ask on in one step.
 * Picking the marked person writes nothing when the sources are unchanged since opening and no ask read was out, and no refresh of a source something renders was owed unfetched, at opening or at the pick.
 * An unanswered read, an owed refresh not yet fetched of a source something renders, or a source answer or replacement during the opening permits an explicit same-person hand-on, even before the card renders the answer.
 * Closing ends that opening's uncertainty; the next opening judges the sources afresh.
 * `usersQuery` reads everyone who has signed in when the reader first reaches for the control and keeps them for the session.
 * The Inbox row's `issue.assignee` is offered first, since handing the ask back empties its stored target and lets it follow the issue.
 * Other surfaces pass null for `assignee`, so that person appears under their own login instead.
 * The named choice is a label, not the only way to pick them, and the value comes from the ask itself.
 * Nobody heads the list, as it headed the native select the list replaced: a row no pick takes
 * (`disabledOption`), since the route takes a person's email and refuses anything else, and the
 * one marked picked where the server names nobody.
 *
 * Under it, where somebody has already handed the ask on, who did it and when
 * (`asked_of_by`, `asked_of_at`). A refusal shows the server's reason with Retry where the
 * reader pressed it, as `AssignToMe` does; a hand-on of this ask a reload ended without
 * Dispatch's verdict shows there too while the control is drawn, beside its row in Pending
 * changes (`AskHandOnWrite.kept`), with Retry and Discard.
 *
 * Inside an Inbox the write is not the card's: the Inbox holds every card's hand-on, by ask
 * (`useAskHandOnWrites`), reached through the context it provides (`AskHandOnWritesContext`)
 * rather than a prop every host passes down, since the card the reader pressed can be one the
 * Inbox never rendered itself - the decision block its reading column draws through the document
 * page. The optimistic `waiting_on_person` takes the row out of the Inbox's own list the moment
 * the write starts (`isMine`, `inAssigneeFilter`), and the reading column's card goes whenever
 * the reader moves the selection, so the hold outlives the card: the Inbox keeps the row where
 * the reader saw it while the write is out, and the card drawn for the ask again, or the ask's
 * short row beside the column, shows the write's `Handing on…`, its refusal and its Retry. The
 * Inbox keeps only a row it drew: a card can be drawn inside a list that draws no row for its
 * ask - a Reply-thread card, a sibling ask block - and holding that ask would pull it into the
 * reader's list. Outside an Inbox the card makes its own write (`useAskHandOn`), which holds
 * nothing: no list there can drop the card.
 *
 * A host that hands `marks` (`AskBodyProps.marks`) gets the badge and the line under it each in
 * the mark of the body's own words, with each login inside them in the mark of a value; inside
 * `NoTooltips` the time marks itself (`Timestamp`). The list the badge opens is the shared
 * list's own (`MultiSelect`), which draws no mark. A refusal is the server's words, with
 * `QueryError`'s Retry beside them, so it wears the mark of a value, as the body's form wears it
 * for the refusals under its answer box.
 */
export function AskHandOn({
  ask,
  assignee,
  marks,
}: {
  ask: Ask;
  assignee: string | null;
  marks?: TextMarks;
}): ReactNode {
  const writes = useContext(AskHandOnWritesContext);
  return writes === undefined ? (
    <OwnAskHandOn ask={ask} assignee={assignee} marks={marks} />
  ) : (
    <InboxAskHandOn ask={ask} assignee={assignee} marks={marks} writes={writes} />
  );
}

/** The hand-on of a card drawn outside an Inbox, as the card's own write (`useAskHandOn`). */
function OwnAskHandOn({
  ask,
  assignee,
  marks,
}: {
  ask: Ask;
  assignee: string | null;
  marks: TextMarks | undefined;
}): ReactNode {
  return <HandOnControl ask={ask} assignee={assignee} marks={marks} write={useAskHandOn(ask)} />;
}

/** The hand-on of a card drawn inside an Inbox, as the Inbox's write of the ask
 *  (`useInboxAskHandOn`). */
function InboxAskHandOn({
  ask,
  assignee,
  marks,
  writes,
}: {
  ask: Ask;
  assignee: string | null;
  marks: TextMarks | undefined;
  writes: AskHandOnWrites;
}): ReactNode {
  return (
    <HandOnControl
      ask={ask}
      assignee={assignee}
      marks={marks}
      write={useInboxAskHandOn(writes, ask)}
    />
  );
}

/** The badge, the list it opens and the refusal under them, drawn from `write`: the Inbox's
 *  hand-on of the ask, or the card's own. */
function HandOnControl({
  ask,
  assignee,
  marks,
  write,
}: {
  ask: Ask;
  assignee: string | null;
  marks: TextMarks | undefined;
  write: AskHandOnWrite;
}): ReactNode {
  const queryClient = useQueryClient();
  const usersRead = usersQuery();
  const [wanted, reachPeople] = useReadOnReach(usersRead.queryKey);
  // A card far off the screen in a long list (`ReferenceReadsHeld`) follows the people list no
  // more than it reads it, until it comes near.
  const people = useQuery({
    ...usersRead,
    enabled: wanted,
    subscribed: !useContext(ReferenceReadsHeld),
  });
  const [open, setOpen] = useState(false);
  const readCheck = useRef<(() => boolean) | null>(null);
  const page = usePageWords();
  // The trigger is held (`aria-disabled`, which keeps the focus on it) from the pick until the
  // commit after the write's answer (`useHeldThroughAnswer`). Inside an Inbox the write's
  // `pending` and the Inbox's hold on the row come from the same state, so the Inbox lets go of
  // the row in the answer's own commit, while the trigger is still held: where the hand-on takes
  // the ask out of the reader's list, that commit takes the row and this card away. A refusal
  // lets go of the trigger the commit after its answer, with Retry beside it. While held, the
  // list does not open.
  const held = useHeldThroughAnswer(write.pending);
  const waitingOn = askWaitingOnPerson(ask) ?? "";
  // The people are listed only while the list stands open, which is after the reader reached for
  // the control and they were asked for: the query keeps its people for the session, so a card
  // that built its options from whatever another control had already fetched would map every
  // signed-in person on every render of every open ask on the page.
  const logins = (open ? (people.data ?? []) : [])
    .map((user) => user.login)
    .filter((login) => login !== assignee);
  // Whoever holds the ask stays in the list even where the people list does not carry them (it
  // is unread until the reader reaches for the control), so the list always holds the value it
  // marks.
  const others =
    waitingOn === "" || waitingOn === assignee || logins.includes(waitingOn)
      ? logins
      : [waitingOn, ...logins];
  const options = assignee === null ? others : [assignee, ...others];
  const handedOnBy = ask.asked_of_by ?? "";
  const handedOnAt = ask.asked_of_at ?? null;
  const tone = waitingOn === "" ? badgeLow : badgePrimary;
  // Inside `NoTooltips` each colour is one of the new issue page's: the line is its quiet words,
  // and the badge its label chip, or the quiet words on the same ground while `waitingOn` is
  // empty (the ask names no login), as the assignee's badge is drawn there.
  const badgeTone =
    page === null
      ? `${tone.bg} ${tone.text}`
      : waitingOn === ""
        ? `${pagePaneBg} ${pageQuietText}`
        : pageLabelChip;
  // Who the ask waits on, in the badge. Where a host hands `marks` it is one inline item, as the
  // words were one text, so the flex badge keeps the space before the login.
  const askedOf =
    marks === undefined ? (
      `${ASK_HAND_ON_WORDS.asked_of} ${waitingOn}`
    ) : (
      <span>
        {`${ASK_HAND_ON_WORDS.asked_of} `}
        {authored(marks, waitingOn)}
      </span>
    );
  // Inside `NoTooltips` who the ask waits on and who handed it on are values, so each breaks
  // anywhere and the badge's wrapper and the trigger in it narrow to the line rather than keep
  // their width; the trigger still covers the badge however many lines it takes
  // (`badgeSelectPageTrigger`).
  return (
    <div
      className={`mt-1.5 flex flex-wrap items-center gap-x-1.5 gap-y-1 text-xs ${page === null ? textMutedOnSurface : pageQuietText}`}
    >
      {/* The wrapper is the tap target with the focus ring, and the badge inside it is the
          list's trigger. */}
      <span
        className={page === null ? badgeSelectWrapper : badgeSelectPageWrapper}
        data-ask-hand-on={ask.id}
        {...badgeReachHandlers(reachPeople)}
      >
        <MultiSelect
          ariaDisabled={held}
          chevron={false}
          disabledOption={NOBODY}
          emptyMessage={drawsLoading(people) ? "Loading people…" : "Nobody matches that."}
          error={drawsFailure(people) ? "Could not load the people list." : null}
          label={ASK_HAND_ON_WORDS.hand_to}
          mode="single"
          onOpenChange={(next) => {
            const opening = next && !held;
            if (opening && !open) readCheck.current = observeAskCardReads(queryClient, ask);
            setOpen(opening);
          }}
          onPick={(login) => {
            if (login !== waitingOn || (!write.pending && readCheck.current?.() === true)) {
              write.submit(login);
            }
          }}
          open={open}
          optionLabel={(login) =>
            login === assignee ? `${login} ${ASK_HAND_ON_WORDS.assignee}` : login
          }
          options={options}
          searchLabel="Search people"
          triggerClassName={page === null ? badgeSelectTrigger : badgeSelectPageTrigger}
          // The server's own answer, `""` where it names nobody, which only a Dispatch older
          // than every project naming a default answers: the Nobody row holds that value, so it
          // is marked picked and no pick takes it, and the badge's words still name the trigger
          // after the list's name.
          value={waitingOn}
        >
          <span
            className={`${page === null ? badgeSelectBadge : badgeSelectPageBadge} ${badgeTone}`}
            {...marks?.pageChrome}
          >
            {write.pending
              ? ASK_HAND_ON_WORDS.handing_on
              : waitingOn === ""
                ? ASK_HAND_ON_WORDS.asked_of_nobody
                : askedOf}
          </span>
        </MultiSelect>
      </span>
      {handedOnBy === "" || handedOnAt === null ? null : (
        <span
          className={page === null ? undefined : "min-w-0 max-w-full [overflow-wrap:anywhere]"}
          {...marks?.pageChrome}
        >
          {`${ASK_HAND_ON_WORDS.handed_on_by} `}
          {authored(marks, handedOnBy)} <Timestamp at={handedOnAt} />
        </span>
      )}
      <HandOnOutcome className="basis-full" marks={marks} write={write} />
    </div>
  );
}

/**
 * What a hand-on's write ended in, under the control or the turn line that hosts it: a refusal
 * says why, with its Retry, and a hand-on a reload ended without Dispatch's verdict says so, with
 * Retry and Discard (`AskHandOnWrite.kept`). `className` places each line in its host.
 */
export function HandOnOutcome({
  className,
  marks,
  write,
}: {
  className: string;
  marks?: TextMarks;
  write: AskHandOnWrite;
}): ReactNode {
  return (
    <>
      {write.failed ? (
        <div className={className} {...marks?.authorText}>
          <QueryError
            message={write.error ?? ASK_HAND_ON_WORDS.failed}
            onRetry={write.retry}
            retrying={write.pending}
          />
        </div>
      ) : null}
      {write.kept === undefined ? null : <KeptNoteNotice className={className} kept={write.kept} />}
    </>
  );
}
