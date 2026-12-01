import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useCallback, useState } from "react";

import { ApiError, api, issuePatchRequest, type WriteBounds } from "../../api/client";
import { boardMoveMutationKey, projectIssuesQuery } from "../../api/queries";
import type { Issue, IssueSummary, StatusChangeAnswer, UpdateIssueInput } from "../../api/types";
import { useMountedRef } from "../../hooks/useMountedRef";
import {
  cardHasParentOrOpenChild,
  isParentStatusConflict,
  type ParentStatusQuestion,
  type StatusMoveEnd,
  useParentStatusMove,
} from "../issue/parent-status/useParentStatusMove";
import { SendStoppedError, stoppedWriteNote, WriteRefusedHere } from "../writes/keyed-write";
import { type Shape, shape } from "../writes/tab-storage";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { defineWriteKind } from "../writes/write-store";
import { boardMovesOf, type MovePlan } from "./board-drop";
import { type IssueStatus, moveIssue, moveIssueToLane, type PriorityLane } from "./board-model";
import { projectIssuesQueryKey } from "./issue-filters";

export const staleBoardMessage =
  "The board changed while you were moving this card - refreshed, try again.";

/** Why a place a move made wrote nothing: the card stands otherwise than the press of that move
 *  read it, or Dispatch did not answer the read of it. */
export type PlaceNotKeptWhy = "changed" | "unread";

/** What the board says of the place of `key` a move made and did not write. A place is written
 *  whole or not at all, so nothing of it went out and the card keeps the place Dispatch holds
 *  it at. */
export function placeNotKeptMessage(key: string, why: PlaceNotKeptWhy): string {
  return why === "unread"
    ? `${key} could not be read, so the place you moved it to was not kept.`
    : `${key} changed since you moved it, so the place you moved it to was not kept.`;
}

/** A place the page refused itself, before any PATCH of it went out. Its message is what the
 *  board says of it, and what the shell's Pending changes says once the board has gone. */
class PlaceNotKept extends WriteRefusedHere {
  constructor(key: string, why: PlaceNotKeptWhy) {
    super(placeNotKeptMessage(key, why));
    this.name = "PlaceNotKept";
  }
}

/** The card as the press of a move read it in the board's list: the standing every place of that
 *  move holds the card to before it writes (`stillStands`). */
interface PressedCard {
  readonly priority: number | null;
  readonly rank: string;
  readonly status: string;
}

/** Whether the card `now` - as the board's list reads it, or as Dispatch answers a read of it -
 *  still stands as `at`. A place writes its priority and its rank whole only then: both were
 *  chosen for the cell the card was moved to, and a card at another status, priority or rank has
 *  been written since the press, by this page or by anyone else. */
function stillStands(now: PressedCard, at: PressedCard): boolean {
  return now.priority === at.priority && now.rank === at.rank && now.status === at.status;
}

/** One place of the board as the write store keeps it: the card, the standing it must still be
 *  at, and what the PATCH writes - the card's rank, its priority for a move into another lane,
 *  and its status where the move's own PATCH carries it. */
interface BoardPlace {
  readonly at: PressedCard;
  readonly input: Pick<UpdateIssueInput, "priority" | "rank" | "status">;
  readonly key: string;
}

const keptPlace = shape.record({
  at: shape.record({
    priority: shape.nullable(shape.number),
    rank: shape.string,
    status: shape.string,
  }),
  input: shape.record({
    priority: shape.optional(shape.nullable(shape.number)),
    rank: shape.optional(
      shape.nullable(
        shape.record({
          after: shape.optional(shape.nullable(shape.string)),
          before: shape.optional(shape.nullable(shape.string)),
        })
      )
    ),
    status: shape.optional(shape.nullable(shape.string)),
  }),
  key: shape.string,
}) satisfies Shape<BoardPlace>;

/** One attempt of a place: Dispatch's answer to a read of the card, which must still stand as
 *  the press read it, and then the PATCH of the place. Nothing goes out where the card stands
 *  otherwise, nor where that read failed or was refused - the card could not be read, so the
 *  place is not kept - and the write is refused in the page's own words (`PlaceNotKept`). */
async function placeAttempt({ at, input, key }: BoardPlace, bounds: WriteBounds): Promise<Issue> {
  const card = await api.getIssue(key).catch(() => undefined);
  if (card === undefined) {
    throw new PlaceNotKept(key, "unread");
  }
  if (!stillStands(card, at)) {
    throw new PlaceNotKept(key, "changed");
  }
  return api.send(issuePatchRequest(key, input), bounds);
}

/** Every place a move of a card's status makes once it has waited - on its dry run, on its
 *  question, or on a chosen change that lands after that question closed: one write on the
 *  issue's line (`issue:<KEY>`), whose attempt reads the card at its turn there, so what it
 *  reads holds every write of that issue pressed before it. A reload, and the Retry the shell's
 *  Pending changes offers, make that same attempt again, which reads and compares afresh and so
 *  writes only a place the card still allows (`resume`). */
const boardPlaceWrite = defineWriteKind<BoardPlace>({
  kept: keptPlace,
  name: "board-place",
  resume: (place) => (bounds) => placeAttempt(place, bounds),
});

const everyIssue = () => true;

/** What one board move sends: the issue (`key`) and its change (`input`). */
export interface BoardMoveVariables {
  readonly input: UpdateIssueInput;
  readonly key: string;
}

/** One PATCH of a move, made by a keyed write of the board's. */
type MoveWrite = (variables: BoardMoveVariables) => Promise<Issue | null>;

/** Told each time a move places its card: in the call itself, before its PATCH goes out, for a
 *  card the board knows no parent or open child of (`cardHasParentOrOpenChild`), and at once for
 *  a move that leaves the card where it is; once the rule's dry run answered that it asks nothing;
 *  and once a choice of the rule's question landed, with each other issue that choice moved
 *  already in its cell. A keyboard move says then where the card landed. A move that ends with
 *  its card not placed - kept, cancelled, or refused before it was placed - does not tell it, and
 *  nor does the card's place once a choice lands after its question closed (`placeOnceChanged`):
 *  the move, and with it its press, ended as the question closed, and a press that has ended
 *  moves no focus (`components/focus-place.ts`). */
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

/** `issues` with each issue a status change moved but the card `key` at the status and under the
 *  parent Dispatch answered for it, each where it stands in the list, so the list keeps its rank
 *  order. The card is left to its move's plan, which places it among them. An answer of null, or
 *  one that moved no other issue, leaves the list as it is. */
function withStatusChange(
  issues: readonly IssueSummary[],
  key: string,
  answer: StatusChangeAnswer | null
): readonly IssueSummary[] {
  const moved = new Map(
    (answer?.changed ?? []).filter((entry) => entry.key !== key).map((entry) => [entry.key, entry])
  );
  if (moved.size === 0) return issues;
  return issues.map((issue) => {
    const entry = moved.get(issue.key);
    return entry === undefined ? issue : { ...issue, parent: entry.parent, status: entry.status };
  });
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
 * all: it goes only while the card still stands as the press of the move read it (`PressedCard`,
 * `stillStands`), since its rank and its priority were chosen for the cell it was moved to. Where
 * the card stands otherwise, nothing is written and the board says the place was not kept
 * (`placeNotKeptMessage`). Closing the question while a chosen write is out ends the move
 * (`writing`) before the card is placed, so later drops and list reads do not wait on it. The
 * write goes on: once it lands, the card is placed as a choice that lands with the question open
 * places it, from the list as it reads then and in turn with the board's other moves, but with
 * its caller not told, and only where no later move of that card was made (`placeOnceChanged`); a
 * refusal or stop is shown in `error`, read from the move's end (`landing`), or by the shell's
 * Pending changes once the board has gone. A move of a card the board knew no parent or open
 * child of that Dispatch refuses under the rule asks the same question, at once: the read of the
 * list its refusal starts goes on beside it (`commit`). A move tells its caller each time it
 * places the card (`OnPlaced`).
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
    label: ({ key }: BoardMoveVariables) => `${key} moved on the board`,
    target: ({ key }: BoardMoveVariables) => `issue:${key}`,
    request: ({ input, key }: BoardMoveVariables) => issuePatchRequest(key, input),
    mutationKey: boardMoveMutationKey(project),
  };
  const patch = useKeyedWrite({ ...write, scope: { id: `board:${project}` } });
  // The same write, for a move made inside a check that holds the board's scope already: one of
  // its own in that scope would wait for the check that waits for it.
  const placed = useKeyedWrite(write);
  // Every place a move makes once it has waited (`placeAttempt`): one write of the board's on
  // the issue's line, which reads the card at its turn there and writes its place only while
  // the card still stands as the press read it. The place a chosen change that landed after its
  // question closed makes takes the board's scope, as that move's own PATCH would.
  const placeWrite = {
    detail: (place: BoardPlace) => place,
    inline: () => mounted.current,
    kind: boardPlaceWrite,
    label: ({ key }: BoardPlace) => `${key} moved on the board`,
    method: "PATCH" as const,
    mutationKey: boardMoveMutationKey(project),
    target: ({ key }: BoardPlace) => `issue:${key}`,
    write: placeAttempt,
  };
  const late = useKeyedWrite<Issue, BoardPlace, unknown, BoardPlace>({
    ...placeWrite,
    scope: { id: `board:${project}` },
  });
  // The same place, made inside the check, so in no scope of its own. A write joins the issue's
  // line as its attempt runs, not at its press, so this one takes its turn behind every write of
  // that issue already there - the issue page's status while the dry run was out - and those
  // wait on no scope of the board's, so none of them waits on the check that waits for this.
  const placing = useKeyedWrite<Issue, BoardPlace, unknown, BoardPlace>(placeWrite);
  // A move the rule could refuse, made as one turn of the board's scope: its dry run, its
  // question and the writes that follow. It carries the board's move key, so a read of the list
  // that starts meanwhile waits for it, as it waits for a PATCH.
  const check = useMutation({
    mutationKey: boardMoveMutationKey(project),
    mutationFn: (turn: () => Promise<void>) => turn(),
    networkMode: "always",
    scope: { id: `board:${project}` },
  });
  const { mutateAsync: patchMove } = patch;
  const { mutateAsync: placedMove } = placed;
  const { mutateAsync: latePlace } = late;
  const { mutateAsync: placeInCheck } = placing;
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
  /** The place of a card as `place` sends it: one keyed write carrying the standing the card
   *  must still be at, which its attempt reads the card against before any PATCH goes. The one
   *  made once a question has closed takes the board's scope (`late`); the one made inside the
   *  check takes none (`placing`). */
  const sendLatePlace = useCallback(
    (at: PressedCard): MoveWrite =>
      ({ input, key }) =>
        latePlace({ at, input, key }),
    [latePlace]
  );
  const sendPlaceInCheck = useCallback(
    (at: PressedCard): MoveWrite =>
      ({ input, key }) =>
        placeInCheck({ at, input, key }),
    [placeInCheck]
  );
  /** Places the move `plan` makes of the list as it reads now, tells `onPlaced`, and sends its
   *  change through `send`; on a refusal puts the list back and says why - but for the rule's
   *  refusal, which the question that follows says. Its landing leaves `error` as it stands: the
   *  press of the move cleared it (`commit`), so what it says now came after that press, and
   *  stays. Answers whether it landed, and the refusal. */
  const place = useCallback(
    async (
      key: string,
      plan: MovePlan,
      send: MoveWrite,
      onPlaced?: OnPlaced
    ): Promise<{ landed: boolean; refusal?: unknown }> => {
      const previous = queryClient.getQueryData<IssueSummary[]>(queryKey);
      const moved = previous === undefined ? undefined : plan(previous);
      if (previous === undefined || moved === undefined) {
        return { landed: false };
      }
      // Not awaited: the cancel takes effect synchronously, and the write must land in this
      // tick so a second move computes from it. The refetch after it restores what it drops.
      void queryClient.cancelQueries({ queryKey, exact: true });
      queryClient.setQueryData(queryKey, moved.issues);
      onPlaced?.();
      try {
        await send({ input: moved.input, key });
        return { landed: true };
      } catch (cause) {
        queryClient.setQueryData(queryKey, previous);
        if (!isParentStatusConflict(cause)) setError(moveFailure(cause, key));
        return { landed: false, refusal: cause };
      }
    },
    [queryClient, queryKey]
  );
  /** Once a chosen status change landed: the card's place - its `rank`, and its `priority` for a
   *  lane move - as a PATCH of its own, with the status taken out. The card is placed among each
   *  other issue the change moved (`answer`), put in its new cell first: the PATCH then names the
   *  card's neighbours as Dispatch now holds the cell, so the read that follows leaves the card
   *  where it is drawn, and `onPlaced` reads the cell with every issue the change moved. Waiting
   *  for that read instead would leave those issues in their old cells until it lands, and place
   *  the card among neighbours that lack them. A place left with no field to write sends nothing
   *  and places nothing. Its refusal leaves the status as Dispatch changed it. The place made
   *  once a question has closed goes through the write that reads the card first
   *  (`sendLatePlace`), and one inside the check through `sendPlaceInCheck`, which reads it
   *  too. The read of the lists is
   *  not awaited: inside the check the list waits for the check, and outside it nothing waits
   *  for this. */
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
          const moved = plan(withStatusChange(issues, key, answer));
          if (moved === undefined) return undefined;
          const { status: _status, ...input } = moved.input;
          return Object.keys(input).length === 0 ? undefined : { ...moved, input };
        },
        send,
        onPlaced
      );
      void refetch(landed);
    },
    [place, refetch]
  );
  /** The card's place once the question of its move ended with the chosen status change landed.
   *  Either way the place goes whole or not at all: its rank and its priority were chosen for the
   *  cell the card was moved to, so where the card no longer stands as the press read it
   *  (`PressedCard`) neither is written, the board says the place was not kept
   *  (`placeNotKeptMessage`), and the list is read again. A press that read no standing to hold
   *  its places to (`commit`) places the card as a move with no question places it.
   *
   *  Where the change landed with the question open (`changed`), the place goes inside the
   *  check, which holds the board's scope already, so its write takes none of its own
   *  (`placing`); its attempt reads the card at its turn on the issue's line, and the status
   *  that read must hold is the one the chosen change set.
   *
   *  Where the question closed while the change was out (`writing`), the check ended without it,
   *  so later drops and list reads do not wait on a write the reader left: the place goes once the
   *  change lands, and none where it was refused or stopped - the end's `landing` says why, which
   *  `error` shows (or Pending changes once the board has gone, `inline`). Made outside the check,
   *  that place is one write of the board's on the issue's line (`sendLatePlace`), in turn with
   *  the board's other moves and with every other write of that issue, from the list as it reads
   *  at the landing, so a drop made meanwhile is kept. A later move of the same card waits on that
   *  line behind the change and goes before this place, which would overwrite it, so where the
   *  card has been moved since - on this board, or on one opened after the reader left it
   *  (`boardMovesOf`) - nothing is placed. What the card stands at there is Dispatch's answer to
   *  a read of the issue the write makes at its own turn on the line, so a write of this page
   *  that went before it has landed by then, and one from elsewhere the page has not learned of
   *  counts too; the status that answer holds must be the one the chosen change set. A list that
   *  has left the cache - no board has drawn it for TanStack's `gcTime`, as once the reader has
   *  left the board - is read first, so the place can be planned; a read of it that fails places
   *  nothing, and the card keeps the place the change gave it. A move of the card made while that
   *  read is out is newer, and the place yields to it.
   *
   *  The late place is no move of the reader's: it tells no `onPlaced`, since the move's press
   *  ended as its question closed and a press that has ended moves no focus (`focus-place.ts`). */
  const placeOnceChanged = useCallback(
    async (
      end: StatusMoveEnd,
      key: string,
      status: string,
      plan: MovePlan,
      at: PressedCard | undefined,
      onPlaced?: OnPlaced
    ) => {
      if (end.kind === "changed") {
        const send = at === undefined ? placedMove : sendPlaceInCheck({ ...at, status });
        await placeAfterChange(key, plan, end.answer, send, onPlaced);
      } else if (end.kind === "writing") {
        void end.landing.then(async (landing) => {
          if (landing.kind === "refused") {
            setError(landing.reason);
            return;
          }
          if (!boardMovesOf(queryClient).isNewest(key, plan)) return;
          if (queryClient.getQueryData(queryKey) === undefined) {
            try {
              await queryClient.ensureQueryData(projectIssuesQuery(project, labels));
            } catch {
              return;
            }
          }
          if (!boardMovesOf(queryClient).isNewest(key, plan)) return;
          // The card stands at the status the chosen change set once it has landed.
          const send = at === undefined ? patchMove : sendLatePlace({ ...at, status });
          await placeAfterChange(key, plan, landing.answer, send);
        });
      }
    },
    [
      labels,
      patchMove,
      placeAfterChange,
      placedMove,
      project,
      queryClient,
      queryKey,
      sendLatePlace,
      sendPlaceInCheck,
    ]
  );
  /** The question for a move Dispatch refused under the rule, and the card's place once a
   *  choice landed. */
  const asked = useCallback(
    async (
      key: string,
      status: string,
      plan: MovePlan,
      at: PressedCard | undefined,
      conflict: ApiError,
      onPlaced?: OnPlaced
    ) => {
      const end = await ask({ key, status }, conflict);
      await placeOnceChanged(end, key, status, plan, at, onPlaced);
    },
    [ask, placeOnceChanged]
  );
  /** A move of the status of a card with a parent or an open child, inside the board's scope.
   *  Where the dry run answers that the rule asks nothing, the move's PATCH goes with its
   *  status, its rank and its priority, whole or not at all: its write reads the card at its
   *  turn on the issue's line, and nothing goes where the card stands otherwise than the press
   *  read it - it was written meanwhile, and the place is not kept. */
  const checked = useCallback(
    async (
      key: string,
      status: string,
      plan: MovePlan,
      at: PressedCard | undefined,
      onPlaced?: OnPlaced
    ) => {
      const end = await move({
        key,
        patch: async () => {
          const send = at === undefined ? placedMove : sendPlaceInCheck(at);
          const { landed, refusal } = await place(key, plan, send, onPlaced);
          void refetch(landed);
          if (isParentStatusConflict(refusal)) {
            await asked(key, status, plan, at, refusal, onPlaced);
          }
        },
        related: true,
        status,
      });
      if (end.kind === "refused") setError(moveFailure(end.refusal, key));
      await placeOnceChanged(end, key, status, plan, at, onPlaced);
    },
    [asked, move, place, placeOnceChanged, placedMove, refetch, sendPlaceInCheck]
  );
  /** Commits a move `plan` makes of the list: through the question where the rule could refuse
   *  it, else optimistic write, PATCH, rollback-and-refetch on failure, refetch on success - the
   *  one tail `moveCard` and `moveCardToLane` share - and the question at once where the rule
   *  refused the PATCH all the same. Each path tells `onPlaced` once the card is placed, but for a
   *  card placed after its question closed (`placeOnceChanged`). A call that leaves the card where
   *  it is moves nothing, and is no move of the card: a place still to come of an earlier move
   *  goes on. A call that moves it clears `error` and begins a move of the card (`boardMovesOf`):
   *  `plan` is its newest from then on, and the move is not done until the call ends. A move of
   *  the card's status, the one kind that waits on a dry run or a question, records the card as
   *  the list reads it at the press (`PressedCard`): each place it makes after waiting goes whole
   *  while the card still stands so, and not at all where it stands otherwise. While an earlier
   *  move of the card is not done, the list holds neither what that move writes nor what Dispatch
   *  will hold once it lands, so the press records no standing and its places go whole. */
  const commit = useCallback(
    async (key: string, plan: MovePlan, onPlaced?: OnPlaced) => {
      const previous = queryClient.getQueryData<IssueSummary[]>(queryKey);
      // A plan places no card the list has none of, so a move that is made has one.
      const card = previous?.find((issue) => issue.key === key);
      const moved = previous === undefined || card === undefined ? undefined : plan(previous);
      if (moved === undefined || card === undefined) {
        onPlaced?.();
        return;
      }
      setError(undefined);
      const { earlier, end } = boardMovesOf(queryClient).begin(key, plan);
      try {
        // The status the move writes, where it moves the card to another column.
        const status = moved.input.status ?? undefined;
        if (status === undefined) {
          const { landed } = await place(key, () => moved, patchMove, onPlaced);
          await refetch(landed);
          return;
        }
        const at: PressedCard | undefined = earlier
          ? undefined
          : { priority: card.priority, rank: card.rank, status: card.status };
        if (cardHasParentOrOpenChild(card)) {
          await inScope(() => checked(key, status, plan, at, onPlaced));
          return;
        }
        const { landed, refusal } = await place(key, () => moved, patchMove, onPlaced);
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
        await inScope(() => asked(key, status, plan, at, refusal, onPlaced));
      } finally {
        end();
      }
    },
    [asked, checked, inScope, patchMove, place, queryClient, queryKey, refetch]
  );
  const moveCard = useCallback(
    (key: string, targetStatus: IssueStatus, insertionIndex: number, onPlaced?: OnPlaced) =>
      commit(
        key,
        (issues) => moveIssue(issues, key, targetStatus, insertionIndex, isVisible),
        onPlaced
      ),
    [commit, isVisible]
  );
  const moveCardToLane = useCallback(
    (
      key: string,
      targetStatus: IssueStatus,
      targetLane: PriorityLane,
      insertionIndex: number,
      onPlaced?: OnPlaced
    ) =>
      commit(
        key,
        (issues) =>
          moveIssueToLane(issues, key, targetStatus, targetLane, insertionIndex, isVisible),
        onPlaced
      ),
    [commit, isVisible]
  );
  return { error, moveCard, moveCardToLane, question: parentStatus.question };
}
