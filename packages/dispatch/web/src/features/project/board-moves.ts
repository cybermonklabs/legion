import {
  type QueryClient,
  QueryObserver,
  useMutation,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useState } from "react";

import { ApiError, issuePatchRequest } from "../../api/client";
import { boardMoveMutationKey, projectIssuesQuery, projectIssuesQueryKey } from "../../api/queries";
import type { Issue, IssueSummary, StatusChangeAnswer, UpdateIssueInput } from "../../api/types";
import { useMountedRef } from "../../hooks/useMountedRef";
import {
  cardHasParentOrOpenChild,
  isParentStatusConflict,
  type ParentStatusQuestion,
  type StatusMoveEnd,
  useParentStatusMove,
} from "../issue/parent-status/useParentStatusMove";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { isLive, signedInLogin, type Write, writesOf } from "../writes/write-store";
import {
  dropSpotAt,
  groupIssuesByStatus,
  type IssueStatus,
  insertionIndexAt,
  isIssueStatus,
  moveIssue,
  moveIssueToLane,
  type PriorityLane,
} from "./board-model";
import {
  type BoardPlace,
  boardPlaceWrite,
  PlaceNotKept,
  type PressedCard,
  placeAttempt,
  type UnplannedWhy,
} from "./board-place";
import { boardMovesOf, type MovePlan } from "./card-moves";
import { compareRankOrder } from "./issues-table-model";

export const staleBoardMessage =
  "The board changed while you were moving this card - refreshed, try again.";

/** What the shell's Pending changes names a move of the card `key`, and the place that move
 *  makes: both halves of one move of the reader's, which the line names once. */
function movedOnTheBoard(key: string): string {
  return `${key} moved on the board`;
}

/** The line every write of the issue `key` takes its turn on, in press order: the header's
 *  status, its fields, a components save, and both halves of a board move. */
function issuesLine(key: string): string {
  return `issue:${key}`;
}

/** Whether a write the page holds is the issue `key`'s and may still reach Dispatch: one out,
 *  or waiting its turn on that line. */
function liveOnTheLine(key: string): (write: Write) => boolean {
  const line = issuesLine(key);
  return (write) => write.target === line && isLive(write);
}

/** Which issues the list draws where a move of this board still not done put them: those with a
 *  board move out (`boardMovesOf`'s `moving`) - its PATCH or its place, its chosen change after
 *  its question closed, or its dry run or its question - whose list entry keeps the rank the
 *  issue stood at until that move's answer comes (`withAnsweredRank`). Sorting one by that rank
 *  would draw the reader's drop undone, so `inRankOrder` leaves it where it is drawn. Any other
 *  write of an issue - a priority pick, a field, a status written on the issue page - draws it
 *  nowhere it does not stand, so the issue is drawn in Dispatch's order. */
function heldByMoves(queryClient: QueryClient): (issue: IssueSummary) => boolean {
  const moves = boardMovesOf(queryClient);
  return (issue) => moves.moving(issue.key);
}

const everyIssue = () => true;

/** One turn of the board's scope (`inScope`): what it runs, and the login of the person who
 *  pressed the move it is for, read at that press (`commit`). */
interface ScopeTurn {
  readonly login: string | undefined;
  readonly run: () => Promise<void>;
}

/** What one board move sends: the issue (`key`) and its change (`input`). */
export interface BoardMoveVariables {
  readonly input: UpdateIssueInput;
  readonly key: string;
}

/** A plain move's PATCH as the board's scope holds it until its turn (`patch`): the move, and the
 *  login of the person who pressed it, read at that press (`commit`). */
interface ScopedMoveVariables extends BoardMoveVariables {
  readonly login: string | undefined;
}

/** The refusal of a turn of the board's scope that came while another person than the one who
 *  pressed its move is signed in (`patch`): nothing of the move went out, and nothing of it is
 *  said or drawn under the other person's login (`place`). */
class PressedByAnother extends Error {
  constructor() {
    super("The person who made this move is no longer the one signed in.");
    this.name = "PressedByAnother";
  }
}

/** One PATCH of a move, made by a keyed write of the board's. */
type MoveWrite = (variables: BoardMoveVariables) => Promise<Issue | null>;

/** Told each time a move places its card: in the call itself, before its PATCH goes out, for a
 *  card the board knows no parent or open child of (`cardHasParentOrOpenChild`), and at once for
 *  a move that leaves the card where it is; once the rule's dry run answered that it asks nothing;
 *  once a choice of the rule's question landed, with each other issue that choice moved already
 *  in its cell; and once a choice that landed after its question closed placed the card
 *  (`placeOnceChanged`). A keyboard move says then where the card landed. A move that ends with
 *  its card not placed - kept, cancelled, or refused before it was placed - does not tell it.
 *  Telling it moves no focus the reader moved elsewhere: the board has focus follow the card
 *  only while the focus still stands in the card the press moved, or has fallen to the body
 *  with that card gone (`IssueBoard.tsx`'s `placed`, `components/focus-place.ts`). */
type OnPlaced = () => void;

/** What the board says of the move of `key` that did not land. One the reader stopped may have
 *  been made: the card goes back to where the page last read it, and the read that follows shows
 *  where Dispatch holds it. A place the page refused itself says so in its own words
 *  (`PlaceNotKept`). */
function moveFailure(cause: unknown, key: string): string {
  if (cause instanceof PlaceNotKept) {
    return cause.message;
  }
  if (cause instanceof SendStoppedError) {
    return stoppedWriteNote(`the move of ${key}`, "made", {
      anew: "The board is read again from Dispatch, and moving the card again sends a new move.",
    });
  }
  if (cause instanceof ApiError) {
    return cause.code === "RANK_INPUT" ? staleBoardMessage : cause.message;
  }
  return "Could not move the card.";
}

/** `issues` grouped by status in Dispatch's order of statuses (`groupIssuesByStatus`), the order
 *  it lists them in, with the issues of each status in `statuses` in Dispatch's order - by rank
 *  (`compareRankOrder`, the order Dispatch lists the issues of one status in) - but for those
 *  `held` leaves where they are drawn. The board keeps the list's order inside each cell, so each
 *  is drawn where Dispatch holds it, and no place of a move's own is computed for one; and a plan
 *  finds no move only where its own grouped list matches the list it planned from
 *  (`placeInColumn`), so the list stays grouped. */
function inRankOrder(
  issues: readonly IssueSummary[],
  statuses: ReadonlySet<string>,
  held: (issue: IssueSummary) => boolean
): IssueSummary[] {
  return [
    ...groupIssuesByStatus(issues).flatMap(({ issues: column, status }) => {
      if (!statuses.has(status)) return column;
      const sorted = column
        .filter((issue) => !held(issue))
        .sort(compareRankOrder)
        .values();
      return column.map((issue) => (held(issue) ? issue : (sorted.next().value ?? issue)));
    }),
    ...issues.filter((issue) => !isIssueStatus(issue.status)),
  ];
}

/** `issues` as the status change Dispatch answered leaves them: each issue it moved but the card
 *  `key` at the status and under the parent Dispatch answered for it, and the issues of each status
 *  it set - the card's own included - in Dispatch's order (`inRankOrder`), but for an issue it did
 *  not move that `held` keeps where a board move not done drew it (`heldByMoves`). The card is left
 *  to its move's plan, which places it among them, so the plan finds no move only where Dispatch
 *  already holds the card where the move puts it. An answer of null leaves the list as it is. */
function withStatusChange(
  issues: readonly IssueSummary[],
  key: string,
  answer: StatusChangeAnswer | null,
  held: (issue: IssueSummary) => boolean
): readonly IssueSummary[] {
  if (answer === null) return issues;
  const changed = answer.changed ?? [];
  const moved = new Map(
    changed.filter((entry) => entry.key !== key).map((entry) => [entry.key, entry])
  );
  return inRankOrder(
    issues.map((issue) => {
      const entry = moved.get(issue.key);
      return entry === undefined ? issue : { ...issue, parent: entry.parent, status: entry.status };
    }),
    new Set([answer.issue.status, ...changed.map((entry) => entry.status)]),
    (issue) => issue.key !== key && !moved.has(issue.key) && held(issue)
  );
}

/** `issues` with the card `key` at `rank`, the rank Dispatch answered a place of it with. The
 *  list is left as it is where it holds no such card or holds it at that rank already. */
function withAnsweredRank(issues: IssueSummary[], key: string, rank: string): IssueSummary[] {
  const card = issues.find((issue) => issue.key === key);
  if (card === undefined || card.rank === rank) return issues;
  return issues.map((issue) => (issue === card ? { ...issue, rank } : issue));
}

/** `issues` with the card `key` at `status`, a status Dispatch holds it at while its place is not
 *  written: the one that went out alone where the press of a move recorded no standing
 *  (`sendPlace`), or the one a chosen change landed while the late place waits for its turn
 *  (`placeOnceChanged`), and the issues of that status in Dispatch's order (`inRankOrder`), but for
 *  another issue that `held` keeps where a board move not done drew it (`heldByMoves`). The list is
 *  left as it is where it holds no such card or holds it at that status already. */
function withCardStatus(
  issues: IssueSummary[],
  key: string,
  status: string,
  held: (issue: IssueSummary) => boolean
): IssueSummary[] {
  const card = issues.find((issue) => issue.key === key);
  if (card === undefined || card.status === status) return issues;
  return inRankOrder(
    issues.map((issue) => (issue === card ? { ...card, status } : issue)),
    new Set([status]),
    (issue) => issue.key !== key && held(issue)
  );
}

/**
 * The one path every board move takes - pointer, touch and keyboard drops alike. `moveCard`
 * places the card optimistically, sends the PATCH naming the visible neighbours, and refetches
 * the project list once the server has answered. Moves on one board are serialised through a
 * single mutation scope, so a second drop computes its neighbours from the first drop's
 * optimistic state and never overtakes it on the wire. A list the server answered before the
 * move never lands over the optimistic placement: a fetch already on the wire is cancelled at the
 * optimistic write, and one that starts while a move is unanswered waits for the answer
 * (`projectIssuesQuery`, keyed on `boardMoveMutationKey`). Any failure rolls the board back,
 * refetches it, and says so: a stale rank (`RANK_INPUT`, the neighbours moved under the drag)
 * gets `staleBoardMessage`; anything else the server's message. A move refused once the board
 * has gone is said by the shell's Pending changes instead, with Retry and Discard. What `error`
 * says stands until the reader's next move is pressed (`commit`), and only a press clears it: a
 * refusal can come after a press - of a move pressed before it, or of a chosen change whose
 * question closed - and the landing of the move pressed leaves that refusal on the line.
 *
 * A move of a card's status that Dispatch's rule could refuse - the card has a parent or an open
 * child (`cardHasParentOrOpenChild`) - asks first (`useParentStatusMove`). It takes its turn in
 * the same scope, so a later drop waits behind it, and the card stays where it is until the
 * person confirms. Where the dry run answers that the rule asks nothing, the move goes as above.
 * Where the rule would refuse it, the board asks the question (`question`), and a choice confirmed
 * sends the status change with that option, then a PATCH of the card's place (`rank`, and
 * `priority` for a lane move), and only then is the card placed. That PATCH's refusal leaves the
 * status as Dispatch changed it. Every write a move makes after waiting - on its dry run, on its
 * question, or on a chosen change that lands once the question has closed - goes whole or not at
 * all: its place goes only while the card still stands as the press of the move read it
 * (`PressedCard`, `stillStands`), since its rank and its priority were chosen for the cell it
 * was moved to, and only where that press could read a standing at all (`commit`). Where the
 * card stands otherwise, or the press read no standing, no place is written and the board says
 * it was not kept (`placeNotKeptMessage`); the status the reader chose goes all the same.
 * Closing the question while a chosen write is out ends the move (`writing`) before the card is
 * placed, so later drops and list reads do not wait on it. The write goes on: once it lands,
 * the card is placed as a choice that lands with the question open places it, from the list as
 * it reads then and in turn with the board's other moves, and only where no later move of that
 * card was made - up to its own turn in the board's scope (`placeOnceChanged`); a refusal or
 * stop is shown in `error`, read from the move's end (`landing`), or by the shell's Pending
 * changes once the board has gone. A move of a card the board knew no parent or open child of
 * that Dispatch refuses under the rule asks the same question, at once: the read of the list
 * its refusal starts goes on beside it (`commit`). A move tells its caller each time it places
 * the card (`OnPlaced`), the place a chosen change makes once its question closed included.
 *
 * With filters active, `labels` names the query the board actually renders (the same key the
 * List shares), so the optimistic write, rollback and refetch hit the list on screen; a
 * successful move also refetches the unfiltered list, whose rank changed too. `isVisible` is the
 * board's filter predicate: insertion indices count visible cards, the PATCH names visible
 * neighbours, and hidden issues keep their cache positions.
 */
export function useBoardMoves(
  project: string,
  labels: readonly string[] = [],
  isVisible: (issue: IssueSummary) => boolean = everyIssue
): {
  error: string | undefined;
  moveCard: (
    key: string,
    targetStatus: IssueStatus,
    insertionIndex: number,
    onPlaced?: OnPlaced
  ) => Promise<void>;
  /** The lane-aware twin of `moveCard`, for a board grouped into swimlanes: moving a card into
   *  another lane reassigns its priority along with its status and rank. */
  moveCardToLane: (
    key: string,
    targetStatus: IssueStatus,
    targetLane: PriorityLane,
    insertionIndex: number,
    onPlaced?: OnPlaced
  ) => Promise<void>;
  /** The question a move of a card's status asks while the rule would refuse it. */
  question: ParentStatusQuestion | undefined;
} {
  const queryClient = useQueryClient();
  const [error, setError] = useState<string>();
  const parentStatus = useParentStatusMove();
  const { ask, move } = parentStatus;
  /** Whether the board is still drawn, as a move's refusal reads it: the reader may leave the
   *  board while a move is out, and the move goes on past that. */
  const mounted = useMountedRef();
  // While the board is drawn it says why a move was refused, over the card it rolled back, so its
  // writes are inline then: the shell's indicator carries one only while it is out. One refused
  // once the board has gone - a move still out as the reader left, or the place of a chosen change
  // that lands after its question closed (`placeOnceChanged`) - is the shell's Pending changes' to
  // show, with Retry and Discard. A move is one write to its issue, so it goes in press order with
  // every other write to that issue (`issue:<KEY>`) - the header's status, its fields, a
  // components save.
  const write = {
    inline: () => mounted.current,
    label: ({ key }: BoardMoveVariables) => movedOnTheBoard(key),
    target: ({ key }: BoardMoveVariables) => issuesLine(key),
    request: ({ input, key }: BoardMoveVariables) => issuePatchRequest(key, input),
    mutationKey: boardMoveMutationKey(project),
  };
  // A plain move's PATCH waits in the board's scope for its turn, and its request is built only
  // then: it is refused, with nothing sent and nothing kept, where the person who pressed the
  // move is no longer the one signed in, as every turn of that scope is (`check`).
  const patch = useKeyedWrite({
    ...write,
    request: ({ input, key, login }: ScopedMoveVariables) => {
      if (signedInLogin(queryClient) !== login) throw new PressedByAnother();
      return issuePatchRequest(key, input);
    },
    scope: { id: `board:${project}` },
  });
  // The same write, for a move made inside a check that holds the board's scope already: one of
  // its own in that scope would wait for the check that waits for it. It carries the status a
  // move writes where its press read no standing to hold a place to, which goes alone
  // (`sendPlace`).
  const placed = useKeyedWrite(write);
  // Every place a move makes once it has waited (`placeAttempt`): one write of the board's on
  // the issue's line, which reads the card at its turn there and writes its place only while
  // the card still stands as the press read it. It is made inside a turn of the board's scope
  // (the move's check, or the late place's own turn, `placeOnceChanged`), so it takes no scope
  // of its own. A write joins the issue's line as its attempt runs, not at its press, so this
  // one takes its turn behind every write of that issue already there - the issue page's status
  // while the dry run was out - and those wait on no scope of the board's, so none of them waits
  // on the turn that waits for this.
  const placing = useKeyedWrite<Issue | null, BoardPlace, unknown, BoardPlace>({
    detail: (place: BoardPlace) => place,
    inline: () => mounted.current,
    kind: boardPlaceWrite,
    label: ({ key }: BoardPlace) => movedOnTheBoard(key),
    method: "PATCH" as const,
    mutationKey: boardMoveMutationKey(project),
    target: ({ key }: BoardPlace) => issuesLine(key),
    write: placeAttempt,
  });
  // A move the rule could refuse, made as one turn of the board's scope: its dry run, its
  // question and the writes that follow, or a chosen change's late place (`placeOnceChanged`).
  // It carries the board's move key, so a read of the list that starts meanwhile waits for it,
  // as it waits for a PATCH. A turn runs only while the person who pressed its move is the one
  // signed in, as a plain move's PATCH does (`patch`): where that person's session lapsed and
  // someone else signed in in this tab before the turn came, it runs nothing. Every write of the person who pressed it was dropped at that
  // sign-in (`Writes`), so the move is not kept, and nothing of it - no dry run, no status, no
  // place, no word of it - goes out or shows under the other person's login.
  const check = useMutation({
    mutationKey: boardMoveMutationKey(project),
    mutationFn: async ({ login, run }: ScopeTurn) => {
      if (signedInLogin(queryClient) === login) await run();
    },
    networkMode: "always",
    scope: { id: `board:${project}` },
  });
  const { mutateAsync: patchMove } = patch;
  const { mutateAsync: placedMove } = placed;
  const { mutateAsync: placeInTurn } = placing;
  const { mutateAsync: inScope } = check;
  const queryKey = projectIssuesQueryKey(project, labels);
  /** Reads the lists again once a move is answered: the unfiltered list too after a labelled
   *  move landed, whose rank changed as well. */
  const refetch = useCallback(
    async (landed: boolean) => {
      if (landed && labels.length > 0) {
        await queryClient.invalidateQueries({ queryKey: projectIssuesQueryKey(project, []) });
      }
      await queryClient.invalidateQueries({ queryKey });
    },
    [labels, project, queryClient, queryKey]
  );
  /** The place of a card as `place` sends it: one keyed write (`placeInTurn`, made inside a turn
   *  of the board's scope), carrying the standing `at` the card must still be at, which its
   *  attempt reads the card against before any PATCH of it goes.
   *
   *  Where the press of the move could record no standing (`at` is `null`, `commit`), the place
   *  is not written: the status the reader chose goes alone, as the move's own PATCH
   *  (`placedMove`, which takes no scope of the board's, since a place made inside the check
   *  runs in a turn that holds it), and the place that follows it writes nothing and is refused
   *  in the board's words (`placeAttempt`), which the board says and the shell's Pending changes
   *  says once the board has gone. That status landed, so the list the board puts back holds the
   *  card at it (`place`). A place left after a chosen change carries no status of its own, so
   *  that change is the status write and nothing else goes. */
  const sendPlace = useCallback(
    (at: PressedCard | null): MoveWrite =>
      async ({ input, key }) => {
        if (at === null) {
          const { priority: _priority, rank: _rank, ...status } = input;
          if (Object.keys(status).length > 0) await placedMove({ input: status, key });
        }
        return placeInTurn({ at, input, key });
      },
    [placeInTurn, placedMove]
  );
  /** The ending of a place that could plan nothing (`why`): the card was no longer in the board's
   *  list (`gone`, `planDrop`), the board's list was gone, taken out by the end of the person's
   *  session while the place waited its turn (`app.tsx`'s `removeQueries`) or not read at a late
   *  place's landing (`unlisted`), or both cards its drop fell between had left the cell
   *  (`unanchored`, `insertionIndexAt`). It still goes, as a place
   *  of its own that is refused before anything goes out (`unplanned`, `placeAttempt`), so the
   *  board says it was not kept while it is drawn and the shell's Pending changes says it once the
   *  board has gone, with Discard and no Retry, since it records no standing (`at` is `null`,
   *  `boardPlaceWrite`'s `retries`). No place ends with nothing said. */
  const placeUnplanned = useCallback(
    async (key: string, why: UnplannedWhy) => {
      try {
        await placeInTurn({ at: null, input: {}, key, unplanned: why });
      } catch (cause) {
        setError(moveFailure(cause, key));
      }
    },
    [placeInTurn]
  );
  /** Places the move `plan` makes of the list as it reads now, tells `onPlaced`, and sends its
   *  change through `send`; on a refusal puts the list back and says why - but for the rule's
   *  refusal, which the question that follows says. The list put back keeps what the move
   *  landed: where its press recorded no standing, the status went out alone and landed before
   *  the place was refused (`sendPlace`), so the card stands at that status - in the column the
   *  reader dropped it in, at the rank and the priority it stood at, since the place is those
   *  two and nothing of it went. Its landing leaves `error` as it stands: the press of the move
   *  cleared it (`commit`), so what it says now came after that press, and stays. Answers
   *  whether anything of the move landed - that status counts, so the lists are read again for
   *  it (`refetch`) - and the refusal. A list gone by the time the place is planned ends it as
   *  not kept, and so does every plan that answers not kept (`PlanOutcome`), each with its reason
   *  (`placeUnplanned`); a plan that finds the card already placed, or given way to a newer move
   *  of it, writes nothing and says nothing. */
  const place = useCallback(
    async (
      key: string,
      plan: MovePlan,
      send: MoveWrite,
      onPlaced?: OnPlaced
    ): Promise<{ landed: boolean; refusal?: unknown }> => {
      const previous = queryClient.getQueryData<IssueSummary[]>(queryKey);
      if (previous === undefined) {
        await placeUnplanned(key, "unlisted");
        return { landed: false };
      }
      const moved = plan(previous);
      switch (moved.kind) {
        case "write":
          break;
        case "placed":
        case "yielded":
          return { landed: false };
        case "notKept":
          await placeUnplanned(key, moved.why);
          return { landed: false };
        default:
          return moved satisfies never;
      }
      // Not awaited: the cancel takes effect synchronously, and the write must land in this
      // tick so a second move computes from it. The refetch after it restores what it drops.
      void queryClient.cancelQueries({ queryKey, exact: true });
      queryClient.setQueryData(queryKey, moved.issues);
      onPlaced?.();
      try {
        const answer = await send({ input: moved.input, key });
        // The rank Dispatch answered with, into the list's entry for the card: the list holds
        // the rank the card stood at before the move until it is read again, and that read is
        // not awaited, so a press of the card made meanwhile would hold its own place to a rank
        // Dispatch no longer holds, and that place would not be kept (`PressedCard`).
        if (answer !== null) {
          queryClient.setQueryData<IssueSummary[]>(queryKey, (issues) =>
            issues === undefined ? issues : withAnsweredRank(issues, key, answer.rank)
          );
        }
        return { landed: true };
      } catch (cause) {
        // A move whose turn came under another person's login sent nothing (`patch`): the list
        // it would put back is the one the person who pressed it read, so it is left to the read
        // that follows, and nothing of the move is said.
        if (cause instanceof PressedByAnother) return { landed: false };
        const landedStatus =
          cause instanceof PlaceNotKept && cause.why === "outstanding"
            ? (moved.input.status ?? undefined)
            : undefined;
        queryClient.setQueryData(
          queryKey,
          landedStatus === undefined
            ? previous
            : withCardStatus(previous, key, landedStatus, heldByMoves(queryClient))
        );
        if (!isParentStatusConflict(cause)) setError(moveFailure(cause, key));
        return { landed: landedStatus !== undefined, refusal: cause };
      }
    },
    [placeUnplanned, queryClient, queryKey]
  );
  /** Once a chosen status change landed: the card's place - its `rank`, and its `priority` for a
   *  lane move - as a PATCH of its own, with the status taken out. The card is placed among each
   *  other issue the change moved (`answer`), put in its new cell first: the PATCH then names the
   *  card's neighbours as Dispatch now holds the cell, so the read that follows leaves the card
   *  where it is drawn, and `onPlaced` reads the cell with every issue the change moved. Waiting
   *  for that read instead would leave those issues in their old cells until it lands, and place
   *  the card among neighbours that lack them. A place whose card the list already holds where
   *  the plan puts it, or one left with no field to write, sends nothing and places nothing.
   *  Its refusal leaves the status as Dispatch changed it. Every place goes
   *  through the write that reads the card first (`placeInTurn`, sent through `sendPlace`),
   *  inside a turn of the board's scope. The read of the lists is not awaited: inside that turn
   *  the list waits for it, and nothing else waits for this. */
  const placeAfterChange = useCallback(
    async (
      key: string,
      plan: MovePlan,
      answer: StatusChangeAnswer | null,
      send: MoveWrite,
      onPlaced?: OnPlaced
    ) => {
      const { landed } = await place(
        key,
        (issues) => {
          // The reader's newer move of the card places it, so this place gives way to it.
          if (!boardMovesOf(queryClient).isNewest(key, plan)) return { kind: "yielded" };
          const outcome = plan(withStatusChange(issues, key, answer, heldByMoves(queryClient)));
          if (outcome.kind !== "write") return outcome;
          const { status: _status, ...input } = outcome.input;
          return Object.keys(input).length === 0 ? { kind: "placed" } : { ...outcome, input };
        },
        send,
        onPlaced
      );
      void refetch(landed);
    },
    [place, queryClient, refetch]
  );
  /** The card's place once the question of its move ended with the chosen status change landed.
   *  Either way the place goes whole or not at all: its rank and its priority were chosen for the
   *  cell the card was moved to, so where the card no longer stands as the press read it
   *  (`PressedCard`), or that press could read no standing at all (`commit`), neither is
   *  written, the board says the place was not kept (`placeNotKeptMessage`), and the list is
   *  read again. The chosen change is the status write the reader asked for, so nothing else
   *  goes for the status (`sendPlace`).
   *
   *  Where the change landed with the question open (`changed`), the place goes inside the
   *  check, which holds the board's scope already, so its write takes none of its own
   *  (`placeInTurn`); its attempt reads the card at its turn on the issue's line, and the status
   *  that read must hold is the one the chosen change set.
   *
   *  Where the question closed while the change was out (`writing`), the check ended without it, so
   *  later drops and list reads do not wait on a write the reader left: the place goes once the
   *  change lands, and none where it was refused or stopped - the end's `landing` says why, which
   *  `error` shows (or Pending changes once the board has gone, `inline`). The change landed, so
   *  the list draws what it changed at once - the card at the status it set, and every other issue
   *  it moved, each status the change set in Dispatch's order (`withStatusChange`,
   *  `withCardStatus`), but for another card a board move not done drew where it is
   *  (`heldByMoves`): that is what Dispatch holds. The place itself is one turn of the board's
   *  scope of its own (`inScope`), in turn with the board's other moves, and its write goes on the
   *  issue's line in turn with every other write of that issue (`placeInTurn`). Nothing of the
   *  place - its rank, its lane's priority - is drawn or sent before that turn, and at the turn it
   *  asks whether its move is still the card's newest (`boardMovesOf`), and places nothing where
   *  the card has been moved since - on this board, or on one opened after the reader left it. A
   *  move of the card pressed while the place waits for its turn so reads the card as Dispatch
   *  holds it, on a board with lanes too, and that move places the card itself; a later move waits
   *  on the issue's line behind the change and would go before this place, which would overwrite
   *  it. At its turn the place is planned from the list as it reads then, each status the change
   *  set in Dispatch's order again, since a place that landed meanwhile keeps its card where it is
   *  drawn (`withAnsweredRank`): so a drop made meanwhile is kept, the plan finds no move only
   *  where Dispatch already holds the card at the drop's spot, and what the card must stand at is
   *  Dispatch's answer to a read of the issue the write makes at its own turn on the line, so a
   *  write of this page that went before it has landed by then, and one from elsewhere the page has
   *  not learned of counts too; the status that answer holds must be the one the chosen change set.
   *  The place holds the list in the cache from the question's close until it has ended, with an
   *  observer that reads nothing: once the board has gone nothing else observes the list, and
   *  TanStack drops a list no one observes once its `gcTime` has run, which would leave the place
   *  nothing to plan from and nothing to say while the change is out or the place waits for its
   *  turn. Only the end of the person's session takes it out all the same (`app.tsx`'s
   *  `removeQueries`, at a sign-out or a lapse); a list taken out so is read again at the landing,
   *  before the turn, since a read of the list waits for every turn of the board's scope. Where
   *  that read fails, or the list is gone again by the place's turn, the place ends as not kept,
   *  which the board says while it is drawn and Pending changes once it is gone (`placeUnplanned`):
   *  no place ends with nothing written and nothing said, but one that gives way to the reader's
   *  own newer move of the card, which places the card itself.
   *
   *  The late place is the same move of the reader's, so it tells `onPlaced` as a place made
   *  with the question open does, at each draw that moves the card - the landing's, and the
   *  place's own at its turn: the board has focus follow the card only while the focus still
   *  stands in the card the press moved, or in that card drawn again (`IssueBoard.tsx`'s
   *  `placed`). */
  const placeOnceChanged = useCallback(
    async (
      end: StatusMoveEnd,
      key: string,
      status: string,
      plan: MovePlan,
      at: PressedCard | null,
      login: string | undefined,
      onPlaced?: OnPlaced
    ) => {
      // The card stands at the status the chosen change set once it has landed.
      const send = sendPlace(at === null ? null : { ...at, status });
      if (end.kind === "changed") {
        await placeAfterChange(key, plan, end.answer, send, onPlaced);
      } else if (end.kind === "writing") {
        // The list stays in the cache until this place has ended (above).
        const listQuery = projectIssuesQuery(project, labels);
        const held = new QueryObserver(queryClient, { ...listQuery, enabled: false }).subscribe(
          () => {}
        );
        // The move is not done while its chosen change is out, after the question closed: the
        // card is drawn where the reader dropped it, which its list entry does not hold, so
        // another card's landing leaves it there (`heldByMoves`). At the landing it is done until
        // the place's own turn: that draw puts the card where Dispatch holds it.
        const moves = boardMovesOf(queryClient);
        const waiting = moves.isNewest(key, plan) ? moves.begin(key, plan).end : () => {};
        void end.landing
          .then(async (landing) => {
            waiting();
            if (landing.kind === "refused") {
              setError(landing.reason);
              return;
            }
            const newest = () => boardMovesOf(queryClient).isNewest(key, plan);
            if (!newest()) return;
            if (queryClient.getQueryData(queryKey) === undefined) {
              try {
                await queryClient.ensureQueryData(listQuery);
              } catch {
                if (newest()) await placeUnplanned(key, "unlisted");
                return;
              }
            }
            if (!newest()) return;
            // What the change landed, which Dispatch holds; a read of the list still out would
            // draw the card as it stood before, so it is given up, and the lists are read again
            // once a move of the card is placed - this one at its turn, or a newer one.
            void queryClient.cancelQueries({ queryKey, exact: true });
            const moving = heldByMoves(queryClient);
            queryClient.setQueryData<IssueSummary[]>(queryKey, (issues) =>
              issues === undefined
                ? issues
                : withCardStatus(
                    [...withStatusChange(issues, key, landing.answer, moving)],
                    key,
                    status,
                    moving
                  )
            );
            // That draw moves the card to the column of its new status, which remounts it, so
            // the move's caller is told now, as at the place's own draw (`onPlaced`), and the
            // focus follows the card while the place waits for its turn.
            onPlaced?.();
            // The place's own turn of the board's scope: nothing of the place is drawn before it,
            // and nothing of it runs under another login than the one that pressed the move.
            await inScope({
              login,
              run: async () => {
                if (!newest()) return;
                // Its place is out until it is answered, drawn where the reader dropped the card.
                const turn = boardMovesOf(queryClient).begin(key, plan);
                try {
                  await placeAfterChange(key, plan, landing.answer, send, onPlaced);
                } finally {
                  turn.end();
                }
              },
            });
          })
          .finally(() => {
            waiting();
            held();
          });
      }
    },
    [inScope, labels, placeAfterChange, placeUnplanned, project, queryClient, queryKey, sendPlace]
  );
  /** The question for a move Dispatch refused under the rule, and the card's place once a
   *  choice landed. */
  const asked = useCallback(
    async (
      key: string,
      status: string,
      plan: MovePlan,
      at: PressedCard | null,
      login: string | undefined,
      conflict: ApiError,
      onPlaced?: OnPlaced
    ) => {
      const end = await ask({ key, status }, conflict);
      await placeOnceChanged(end, key, status, plan, at, login, onPlaced);
    },
    [ask, placeOnceChanged]
  );
  /** A move of the status of a card with a parent or an open child, inside the board's scope.
   *  Where the dry run answers that the rule asks nothing, the move's PATCH goes with its
   *  status, its rank and its priority, whole or not at all: its write reads the card at its
   *  turn on the issue's line, and nothing goes where the card stands otherwise than the press
   *  read it - it was written meanwhile, and the place is not kept. Where that press could read
   *  no standing (`commit`), the PATCH carries the status alone and the place is not kept
   *  either (`sendPlace`). */
  const checked = useCallback(
    async (
      key: string,
      status: string,
      plan: MovePlan,
      at: PressedCard | null,
      login: string | undefined,
      onPlaced?: OnPlaced
    ) => {
      const end = await move({
        key,
        patch: async () => {
          const send = sendPlace(at);
          const { landed, refusal } = await place(key, plan, send, onPlaced);
          void refetch(landed);
          if (isParentStatusConflict(refusal)) {
            await asked(key, status, plan, at, login, refusal, onPlaced);
          }
        },
        related: true,
        status,
      });
      if (end.kind === "refused") setError(moveFailure(end.refusal, key));
      await placeOnceChanged(end, key, status, plan, at, login, onPlaced);
    },
    [asked, move, place, placeOnceChanged, refetch, sendPlace]
  );
  /** Commits a move `plan` makes of the list: through the question where the rule could refuse
   *  it, else optimistic write, PATCH, rollback-and-refetch on failure, refetch on success - the
   *  one tail `moveCard` and `moveCardToLane` share - and the question at once where the rule
   *  refused the PATCH all the same. Each path tells `onPlaced` once the card is placed, the
   *  place a chosen change makes once its question closed included (`placeOnceChanged`). A call
   *  that leaves the card where it is moves nothing, and is no move of the card: a place still
   *  to come of an earlier move goes on. A call that moves it clears `error` and begins a move
   *  of the card (`boardMovesOf`): `plan` is its newest from then on, and the move is not done
   *  until the call ends. A move of the card's status, the one kind that waits on a dry run or a
   *  question, records the card as the list reads it at the press (`PressedCard`): each place it
   *  makes after waiting goes whole while the card still stands so, and not at all where it
   *  stands otherwise. The press records no standing, and no place of the move is written at
   *  all, while the list may hold neither what a write still out will write nor what Dispatch
   *  will hold once it lands: while an earlier move of the card is not done (`earlier`), and
   *  while a write of this page is live on the issue's line - a status written on the issue
   *  page, which writes no project list - since that write goes before this move's places on
   *  the line, and they read the card behind it. The status the reader chose still goes
   *  (`sendPlace`), and the board says the place was not kept. */
  const commit = useCallback(
    async (key: string, plan: MovePlan, onPlaced?: OnPlaced) => {
      const previous = queryClient.getQueryData<IssueSummary[]>(queryKey);
      // A plan places no card the list has none of, so a move that is made has one; and a plan
      // made at the press finds the cards its drop fell between in this very list.
      const card = previous?.find((issue) => issue.key === key);
      // Who pressed the move: each turn of it in the board's scope runs only while they are the
      // one signed in (`check`, `patch`).
      const login = signedInLogin(queryClient);
      const moved = previous === undefined || card === undefined ? undefined : plan(previous);
      if (moved?.kind !== "write" || card === undefined) {
        onPlaced?.();
        return;
      }
      const sendPatch: MoveWrite = (variables) => patchMove({ ...variables, login });
      setError(undefined);
      const { earlier, end } = boardMovesOf(queryClient).begin(key, plan);
      try {
        // The status the move writes, where it moves the card to another column.
        const status = moved.input.status ?? undefined;
        if (status === undefined) {
          const { landed } = await place(key, () => moved, sendPatch, onPlaced);
          await refetch(landed);
          return;
        }
        const at: PressedCard | null =
          earlier || writesOf(queryClient).rows().some(liveOnTheLine(key))
            ? null
            : { priority: card.priority, rank: card.rank, status: card.status };
        if (cardHasParentOrOpenChild(card)) {
          await inScope({ login, run: () => checked(key, status, plan, at, login, onPlaced) });
          return;
        }
        const { landed, refusal } = await place(key, () => moved, sendPatch, onPlaced);
        if (!isParentStatusConflict(refusal)) {
          await refetch(landed);
          return;
        }
        // The rule refused the PATCH: the question opens at once, while the read of the list
        // goes on, as it does after the PATCH of a checked move (`checked`). Nothing the
        // question does reads that list - it names the issues the refusal names, and each
        // choice's dry run asks Dispatch - and a choice that lands places the card over the
        // list as it reads then, giving up a read still out and reading again after (`place`,
        // `placeAfterChange`). Started before the question's turn, the read answers while the
        // question is open; one the browser cannot send waits for the network, and then for
        // that turn where it has not ended (`boardMovesSettled`), so waiting for it here would
        // keep the question shut for as long as the browser is offline.
        void refetch(landed);
        await inScope({ login, run: () => asked(key, status, plan, at, login, refusal, onPlaced) });
      } finally {
        end();
      }
    },
    [asked, checked, inScope, patchMove, place, queryClient, queryKey, refetch]
  );
  /** A drop's plan places the card between the cards it fell between, by their keys
   *  (`dropSpotAt`, read from the list at the press), not at its index: a plan made after
   *  waiting - the place a chosen change makes, with its question open or once it closed - reads
   *  the list as it is then, and the issues the change moved into the cell take indexes the
   *  reader never dropped at. A plan that finds no card - it has left the board's list, as when
   *  its label is taken off a labelled board - is not kept (`gone`), and so is one whose drop has
   *  both its cards gone from the cell (`unanchored`). A card that stands already where the drop
   *  puts it is placed, and writes nothing, and so is a lane move that cannot place it
   *  (`moveIssueToLane`). A board with lanes names the drop's `lane`; one without names none. */
  const planDrop = useCallback(
    (
      key: string,
      targetStatus: IssueStatus,
      lane: PriorityLane | undefined,
      insertionIndex: number
    ): MovePlan => {
      const spot = dropSpotAt(
        queryClient.getQueryData<IssueSummary[]>(queryKey) ?? [],
        key,
        targetStatus,
        lane,
        insertionIndex,
        isVisible
      );
      return (issues) => {
        if (!issues.some((issue) => issue.key === key)) return { kind: "notKept", why: "gone" };
        const index = insertionIndexAt(issues, key, targetStatus, lane, spot, isVisible);
        if (index === undefined) return { kind: "notKept", why: "unanchored" };
        const placed =
          lane === undefined
            ? moveIssue(issues, key, targetStatus, index, isVisible)
            : moveIssueToLane(issues, key, targetStatus, lane, index, isVisible);
        return placed === undefined ? { kind: "placed" } : { kind: "write", ...placed };
      };
    },
    [isVisible, queryClient, queryKey]
  );
  const moveCard = useCallback(
    (key: string, targetStatus: IssueStatus, insertionIndex: number, onPlaced?: OnPlaced) =>
      commit(key, planDrop(key, targetStatus, undefined, insertionIndex), onPlaced),
    [commit, planDrop]
  );
  const moveCardToLane = useCallback(
    (
      key: string,
      targetStatus: IssueStatus,
      targetLane: PriorityLane,
      insertionIndex: number,
      onPlaced?: OnPlaced
    ) => commit(key, planDrop(key, targetStatus, targetLane, insertionIndex), onPlaced),
    [commit, planDrop]
  );
  return { error, moveCard, moveCardToLane, question: parentStatus.question };
}
