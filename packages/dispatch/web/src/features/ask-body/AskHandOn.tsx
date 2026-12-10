import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useContext, useState } from "react";

import { usersQuery, whoAmIQuery } from "../../api/queries";
import type { Ask } from "../../api/types";
import { dsGhostTriggerValue } from "../../components/design-controls";
import { useHeldThroughAnswer } from "../../components/held-press";
import { MultiSelect } from "../../components/MultiSelect";
import { QueryError } from "../../components/QueryError";
import { usePageWords } from "../../components/tooltips";
import {
  badgeLow,
  dsOrangeText,
  pageLabelChip,
  pagePaneBg,
  surfaceMutedHoverBg,
} from "../../theme/classes";
import {
  pageQuietText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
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
  badgeSelectDesignTrigger,
  badgeSelectDesignWrapper,
  badgeSelectPageBadge,
  badgeSelectPageTrigger,
  badgeSelectPageWrapper,
} from "../issue/badge-select";
import { ReferenceReadsHeld } from "../refs/reference-reads-held";
import { Timestamp } from "../refs/Timestamp";
import { KeptNoteNotice } from "../writes/KeptWriteNotice";
import { ASK_HAND_ON_WORDS, ASK_LINE_WORDS } from "./ask-body-words";
import { authored, ownWords, type TextMarks } from "./ask-text";

/** The row that heads the people: no pick takes it, and it is the value where the server names
 *  nobody. */
const NOBODY = Object.freeze({ label: ASK_HAND_ON_WORDS.nobody, value: "" });

/** What the hand-on is drawn from: the ask, who holds its issue, and the card's form. */
interface HandOnProps {
  ask: Ask;
  assignee: string | null;
  /** The ask card's form of the line, above. */
  framed?: boolean;
  marks?: TextMarks;
  /** In the card's form, "Waiting on ‹agent›" where an agent holds the turn. */
  waitingOnAgent?: ReactNode;
}

/**
 * Who an open ask waits on, and a control that hands it to somebody else, where a host draws it
 * beside the card: a focused ask's facts on the new issue page (`FocusedNodeFacts`), and an Inbox
 * row whose hand-on is out or refused. The card itself hands its ask on from its menu
 * (`useAskCardMenu`'s Hand this question to…, which opens `PeoplePicker`).
 *
 * The badge is the server's own answer (`waiting_on_person`: the explicit recipient,
 * else the assignee of its issue, else the default assignee of its project, which every project
 * names), and it is the trigger of the shared list's single pick (`MultiSelect`), whose text box
 * narrows the people as the reader types: a pick of somebody else is the hand-on, in one step,
 * and a pick of the person it already waits on writes nothing, as a `<select>` set to the value
 * it holds fires nothing. Its people are everyone who has signed in (`usersQuery`, read only
 * once the reader reaches for the control and then kept for the session), with the assignee of
 * the ask's own issue offered first where the card has it - `assignee` is the Inbox row's
 * `issue.assignee`, the one read that hydrates the issue, and null on every other surface -
 * since handing the ask back to them is what empties the stored field and lets the ask follow
 * its issue again. Where it is null that person is still in the people list, under their own
 * login: the named choice is a label, not the only way to pick them, and the control's own
 * value comes from the ask itself.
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
 *
 * The ask card draws it in its own form (`framed`, the design's Part 2, 9.2 row 9): whose turn it
 * is and who it is asked of on one line under the thread, the person named once, as the control
 * that hands the question on. The control is the same shared list; `framed` is the look its
 * trigger takes, a ghost control of the design language rather than the tinted badge. Where the
 * question waits on the person it is asked of the trigger reads "Waiting on you", in the one
 * orange, or "Waiting on ‹login›" for somebody else; after an ask-back the agent it waits on
 * stands first in words (`waitingOnAgent`) and the trigger reads "Asked of you" or
 * "Asked of ‹login›"; asked of nobody, "Waiting on a person" stands before "Asked of nobody".
 */
export function AskHandOn(props: HandOnProps): ReactNode {
  const writes = useContext(AskHandOnWritesContext);
  return writes === undefined ? (
    <OwnAskHandOn {...props} />
  ) : (
    <InboxAskHandOn {...props} writes={writes} />
  );
}

/** The hand-on of a card drawn outside an Inbox, as the card's own write (`useAskHandOn`). */
function OwnAskHandOn(props: HandOnProps): ReactNode {
  return <HandOnControl {...props} write={useAskHandOn(props.ask)} />;
}

/** The hand-on of a card drawn inside an Inbox, as the Inbox's write of the ask
 *  (`useInboxAskHandOn`). */
function InboxAskHandOn({
  writes,
  ...props
}: HandOnProps & { writes: AskHandOnWrites }): ReactNode {
  return <HandOnControl {...props} write={useInboxAskHandOn(writes, props.ask)} />;
}

/** The badge, the list it opens and the refusal under them, drawn from `write`: the Inbox's
 *  hand-on of the ask, or the card's own. */
function HandOnControl({
  ask,
  assignee,
  framed = false,
  marks,
  waitingOnAgent,
  write,
}: HandOnProps & { write: AskHandOnWrite }): ReactNode {
  // Who reads the card, which the card's form names "you": read once for the session, as the
  // shell reads it before any page draws.
  const viewer = useQuery({ ...whoAmIQuery(), enabled: framed }).data?.login;
  const [wanted, setWanted] = useState(false);
  // A card far off the screen in a long list (`ReferenceReadsHeld`) follows the people list no
  // more than it reads it, until it comes near.
  const people = useQuery({
    ...usersQuery(),
    enabled: wanted,
    subscribed: !useContext(ReferenceReadsHeld),
  });
  const [open, setOpen] = useState(false);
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
  // On today's pages the person it waits on is a ghost control: words that fill with the
  // control-edge grey under the pointer, never the blue the design keeps for links, focus and
  // the unread dot (dispatch://INFRA-6758; the design's Part 5, 21.2 rules 3 and 7). Inside
  // `NoTooltips` each colour is one of the new issue page's: the line is its quiet words, and the
  // badge its label chip, or the quiet words on the same ground while `waitingOn` is empty (the
  // ask names no login), as the assignee's badge is drawn there.
  const badgeTone =
    page === null
      ? waitingOn === ""
        ? `${badgeLow.bg} ${badgeLow.text}`
        : `${textSecondaryOnSurface} ${surfaceMutedHoverBg}`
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
  const handedOn =
    handedOnBy === "" || handedOnAt === null ? null : (
      <span
        className={page === null ? undefined : "min-w-0 max-w-full [overflow-wrap:anywhere]"}
        {...marks?.pageChrome}
      >
        {`${ASK_HAND_ON_WORDS.handed_on_by} `}
        {authored(marks, handedOnBy)} <Timestamp at={handedOnAt} />
      </span>
    );
  const failure = <HandOnOutcome className="basis-full" marks={marks} write={write} />;
  /** The shared list under `trigger`'s look, whose children are the words the trigger shows. */
  const list = (trigger: string, shown: ReactNode) => (
    <MultiSelect
      ariaDisabled={held}
      chevron={false}
      disabledOption={NOBODY}
      emptyMessage={people.isPending ? "Loading people…" : "Nobody matches that."}
      error={people.isError ? "Could not load the people list." : null}
      label={ASK_HAND_ON_WORDS.hand_to}
      mode="single"
      onOpenChange={(next) => setOpen(next && !held)}
      onPick={(login) => {
        if (login !== waitingOn) write.submit(login);
      }}
      open={open}
      optionLabel={(login) =>
        login === assignee ? `${login} ${ASK_HAND_ON_WORDS.assignee}` : login
      }
      options={options}
      searchLabel="Search people"
      triggerClassName={trigger}
      // The server's own answer, `""` where it names nobody, which only a Dispatch older
      // than every project naming a default answers: the Nobody row holds that value, so it
      // is marked picked and no pick takes it, and the badge's words still name the trigger
      // after the list's name.
      value={waitingOn}
    >
      {shown}
    </MultiSelect>
  );

  if (framed) {
    const reader = waitingOn !== "" && waitingOn === viewer;
    const person = reader ? ASK_LINE_WORDS.you : waitingOn;
    // The words of the control, each in its own mark inside `NoTooltips` (R21): "Waiting on"
    // and "Asked of" are the page's own, and the person they name is a value - a login the
    // reader's installation stores, or the page's word for the reader.
    const control = write.pending ? (
      ownWords(marks, ASK_HAND_ON_WORDS.handing_on)
    ) : waitingOn === "" ? (
      ownWords(marks, ASK_HAND_ON_WORDS.asked_of_nobody)
    ) : (
      <>
        {ownWords(
          marks,
          `${waitingOnAgent === undefined ? ASK_LINE_WORDS.waiting_on : ASK_HAND_ON_WORDS.asked_of} `
        )}
        {reader ? ownWords(marks, person) : authored(marks, person)}
      </>
    );
    // The turn's words, where the control alone does not say them: the agent the ask waits on,
    // or a person, where it is asked of nobody.
    const turn =
      waitingOnAgent ??
      (waitingOn === "" && !write.pending ? (
        <span data-testid={`turn-${ask.id}`} {...marks?.pageChrome}>
          {ASK_HAND_ON_WORDS.waiting_on_a_person}
        </span>
      ) : null);
    return (
      <div
        className={`mt-3 flex flex-wrap items-center gap-x-2 gap-y-1 text-xs font-semibold ${page === null ? textSecondaryOnSurface : pageQuietText}`}
        data-ask-turn=""
      >
        {turn}
        <span
          className="inline-flex min-w-0 max-w-full"
          data-ask-hand-on={ask.id}
          {...badgeReachHandlers(() => setWanted(true))}
        >
          {/* Where no words stand before it, the control starts the line, so it is pulled left
              by its own padding and its words begin at the card's content edge (step 9's
              review, fix 18; the design's Part 5, 21.2 rule 1). */}
          {list(
            `${dsGhostTriggerValue} ${turn === null ? "-ml-2" : ""} ${reader && waitingOnAgent === undefined ? dsOrangeText : ""}`,
            // The control names a person, a value the reader's installation stores, so it breaks
            // inside the word and the box grows with it rather than the login running past the
            // card (the design's Part 5, 21.2 rule 4).
            <span
              className="min-w-0 max-w-full [overflow-wrap:anywhere]"
              data-testid={turn === null ? `turn-${ask.id}` : undefined}
            >
              {control}
            </span>
          )}
        </span>
        {handedOn === null ? null : <span className="font-normal">{handedOn}</span>}
        {failure}
      </div>
    );
  }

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
        className={page === null ? badgeSelectDesignWrapper : badgeSelectPageWrapper}
        data-ask-hand-on={ask.id}
        {...badgeReachHandlers(() => setWanted(true))}
      >
        {list(
          page === null ? badgeSelectDesignTrigger : badgeSelectPageTrigger,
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
        )}
      </span>
      {handedOn}
      {failure}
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
