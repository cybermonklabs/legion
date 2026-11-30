import { type QueryClient, useMutation, useQueryClient } from "@tanstack/react-query";
import { useCallback, useState } from "react";

import { ApiError, api, issuePatchRequest } from "../../api/client";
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
import { refusedByDispatch, SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import {
  type IssueWritePhase,
  type Write,
  type WriteOutcome,
  type Writes,
  writesOf,
} from "../writes/write-store";
import { type IssueStatus, moveIssue, moveIssueToLane, type PriorityLane } from "./board-model";
import { projectIssuesQueryKey } from "./issue-filters";

export const staleBoardMessage =
  "The board changed while you were moving this card - refreshed, try again.";

const everyIssue = () => true;

/** What one board move sends: the issue (`key`) and its change (`input`). */
export interface BoardMoveVariables {
  readonly input: UpdateIssueInput;
  readonly key: string;
}

/** A move as the board makes it of the list it reads: the list with the card placed, and the
 *  change the PATCH sends; undefined when the card is unknown or would not move. */
type MovePlan = (
  issues: readonly IssueSummary[]
) => { issues: IssueSummary[]; input: UpdateIssueInput } | undefined;

/** One PATCH of a move, made by a keyed write of the board's. */
type MoveWrite = (variables: BoardMoveVariables) => Promise<Issue | null>;

const newestPlans = new WeakMap<QueryClient, Map<string, MovePlan>>();

/** The plan of each card's newest move, by its issue key, that lives with `client`: one record
 *  per app, as there is one client, so a board left and opened again reads the moves the board
 *  before it made (`placeOnceChanged`). Each call of `moveCard` and `moveCardToLane` makes a plan
 *  of its own, and `commit` records it. */
function newestPlansOf(client: QueryClient): Map<string, MovePlan> {
  let plans = newestPlans.get(client);
  if (plans === undefined) {
    plans = new Map();
    newestPlans.set(client, plans);
  }
  return plans;
}

const movesOut = new WeakMap<QueryClient, Map<string, number>>();

/** How many moves of each card are not done yet (`commit`), by its issue key, that live with
 *  `client`: a move's PATCH waits its turn in the board's scope, and a checked move's waits on its
 *  dry run, so the list read at a later press of the card does not hold what those moves write,
 *  and Dispatch holds it once they land (`watchDrop`). */
function movesOutOf(client: QueryClient): Map<string, number> {
  let moves = movesOut.get(client);
  if (moves === undefined) {
    moves = new Map();
    movesOut.set(client, moves);
  }
  return moves;
}

/** The bodies of the PATCHes the board's moves send (`place`), which the store keeps by identity
 *  as each one's request (`issuePatchRequest`): a write whose request carries one is a move of its
 *  card, which the board's scope and `newestPlansOf` already order, and no later write of the
 *  reader's (`watchDrop`). */
const moveBodies = new WeakSet<object>();

/** The fields of its card a place made once a move has waited on its dry run or its question can
 *  write (`keepingLaterWrites`): its `priority`, for a move to another lane, and its `rank`. Its
 *  status is never left out: the move's own PATCH writes it, and a place after a choice leaves it
 *  to the chosen change (`placeAfterChange`). */
const PLACED_FIELDS = ["priority", "rank"] as const;
type PlacedField = (typeof PLACED_FIELDS)[number];

/** The fields of the card `key` that `write`'s request carries, where it goes on the issue's line
 *  (`issue:<KEY>`), as every write of an issue's fields does: the board's moves, the card's and the
 *  issue page's pickers, the issue page's header, the List's actions. */
function fieldsOf(writes: Writes, write: Write, key: string): PlacedField[] {
  if (write.target !== `issue:${key}`) return [];
  const body = writes.requestOf(write.id)?.body;
  if (typeof body !== "object" || body === null) return [];
  return PLACED_FIELDS.filter((field) => Object.hasOwn(body, field));
}

/** Whether `write` ended with Dispatch's verdict that it made nothing (`refusedByDispatch`), so it
 *  set none of what its request carries. */
function madeNothing(write: Write): boolean {
  return write.status === "refused" && refusedByDispatch(write.refusal);
}

/** The card's fields that a place made after the press compares with the press, and draws a kept
 *  priority from: as Dispatch answers a read of the issue made at a late landing
 *  (`placeOnceChanged`, `api.getIssue`), else as the list reads them then. */
type Standing = Pick<IssueSummary, "priority" | "priority_from" | "rank" | "resolved_priority">;

/** What a place made once a move has waited on its dry run or its question reads of the press
 *  that made the move (`watchDrop`). */
interface Drop {
  /** The issue the moved card is. */
  readonly key: string;
  /** Whether the reader set `field` of the card after the press, `now` being the card as it
   *  stands when the place is made (`Standing`). */
  readonly setSince: (now: Standing, field: PlacedField) => boolean;
  /** Keeps the drop watching the page's writes until the hold given back is the last one. */
  readonly hold: () => () => void;
}

/**
 * Watches, from the press of a move of the card `key` (`card`, as the list reads it then), what
 * the reader sets of the fields a place of the move can write (`PlacedField`), from any surface,
 * while the move waits on its dry run, on its question, or on a chosen change that lands after
 * the question closed. Two sources say a field was set after the press:
 * - A write of this page joined to the issue's line since, whose request carries the field, but
 *   for a board move of the card (`moveBodies`): the card's moves are ordered by the board's
 *   scope and `newestPlansOf`, and one pressed before this one can join the line after its press,
 *   at its turn. The store tells the issue's listeners each write that joins its line - a press,
 *   a Retry, a kept write the store takes up again - as it goes out (`onIssueWrite`, every write
 *   of an issue's fields naming its issue in its request's path), and a write held at the press
 *   was told before it. Such a write is noted then, so one that waits behind the chosen change,
 *   is out, or has landed and gone from the store still counts, and is let go where it ends with
 *   Dispatch's verdict that it made nothing (`madeNothing`) or the reader discards it. A refused
 *   write that stays in the store for Pending changes is not told again; its Retry joins anew,
 *   and is.
 * - The issue standing otherwise when the place is made than the list read it at the press, as a
 *   write from elsewhere - another tab, a person, an agent - leaves it. For a late place, that is
 *   Dispatch's answer to a read of the issue made at the landing, whether or not the page has
 *   learned of that write; where that read fails, and for a place made inside the board's scope,
 *   which makes no read, it is the list once a read or a live update has brought it (`Standing`).
 *   A field that a write of this page held at the press may still set is not compared, nor any
 *   while an earlier move of the card is not done (`card` undefined, `movesOutOf`): the issue can
 *   stand otherwise for that write's or that move's sake alone - an earlier move's rank, which
 *   Dispatch holds once that move lands - so only a write joined since says the reader set it.
 */
function watchDrop(writes: Writes, key: string, card: IssueSummary | undefined): Drop {
  const held = writes.rows();
  const atPress = new Map<PlacedField, IssueSummary[PlacedField]>();
  for (const field of PLACED_FIELDS) {
    const heldSets = held.some(
      (write) => !madeNothing(write) && fieldsOf(writes, write, key).includes(field)
    );
    if (card !== undefined && !heldSets) atPress.set(field, card[field]);
  }
  const noted = new Map<number, readonly PlacedField[]>();
  const note = (phase: IssueWritePhase, write: Write) => {
    if (phase !== "out") return;
    const body = writes.requestOf(write.id)?.body;
    if (typeof body === "object" && body !== null && moveBodies.has(body)) return;
    const fields = fieldsOf(writes, write, key);
    if (fields.length > 0) noted.set(write.id, fields);
  };
  const forget = (outcome: WriteOutcome) => {
    if (outcome.kind === "discarded" || madeNothing(outcome.write)) noted.delete(outcome.write.id);
  };
  let holds = 0;
  let stop = () => {};
  return {
    key,
    setSince: (now, field) =>
      [...noted.values()].some((fields) => fields.includes(field)) ||
      (atPress.has(field) && now[field] !== atPress.get(field)),
    hold: () => {
      if (holds === 0) {
        const unsubscribe = writes.onIssueWrite(key, note);
        const unlisten = writes.onOutcome(forget);
        stop = () => {
          unsubscribe();
          unlisten();
        };
      }
      holds += 1;
      let given = false;
      return () => {
        if (given) return;
        given = true;
        holds -= 1;
        if (holds === 0) stop();
      };
    },
  };
}

/** `plan` as a place of the move pressed at `drop` makes it, once the move has waited on its dry
 *  run or its question, of the list as it reads then: the drop's place, but for each field of the
 *  card the reader set after the press (`Drop.setSince`), which the PATCH leaves out, so the card
 *  keeps what they set. A kept priority is drawn on the card too, until the read that follows; a
 *  kept rank is only left out of the PATCH, and the card is drawn at the drop's place until then.
 *  The status is left as the plan has it. `fresh` is the issue as Dispatch answered a read of it
 *  made at a late landing; where none is given - that read failed, or none is made - the card in
 *  the list stands for it. */
function keepingLaterWrites(plan: MovePlan, drop: Drop, fresh?: Standing): MovePlan {
  const { key } = drop;
  return (issues) => {
    const moved = plan(issues);
    const card = issues.find((issue) => issue.key === key);
    if (moved === undefined || card === undefined) return moved;
    const now: Standing = fresh ?? card;
    const { priority, rank, ...input } = moved.input;
    const keepsPriority = priority !== undefined && drop.setSince(now, "priority");
    const keepsRank = rank !== undefined && drop.setSince(now, "rank");
    return {
      input: {
        ...input,
        ...(priority === undefined || keepsPriority ? {} : { priority }),
        ...(rank === undefined || keepsRank ? {} : { rank }),
      },
      issues: keepsPriority
        ? moved.issues.map((issue) =>
            issue.key === key
              ? {
                  ...issue,
                  priority: now.priority,
                  priority_from: now.priority_from,
                  resolved_priority: now.resolved_priority,
                }
              : issue
          )
        : moved.issues,
    };
  };
}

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
 *  where Dispatch holds it. */
function moveFailure(cause: unknown, key: string): string {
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
 * has gone is said by the shell's Pending changes instead, with Retry and Discard.
 *
 * A move of a card's status that Dispatch's rule could refuse - the card has a parent or an open
 * child (`cardHasParentOrOpenChild`) - asks first (`useParentStatusMove`). It takes its turn in
 * the same scope, so a later drop waits behind it, and the card stays where it is until the
 * person confirms. Where the dry run answers that the rule asks nothing, the move goes as above.
 * Where the rule would refuse it, the board asks the question (`question`), and a choice confirmed
 * sends the status change with that option, then a PATCH of the card's place (`rank`, and
 * `priority` for a lane move), and only then is the card placed. That PATCH's refusal leaves the
 * status as Dispatch changed it. A move that waits on its dry run or its question writes no field
 * of the card the reader set after the press from any surface - during the dry run, while the
 * question is open, or after it closed: each such field keeps what the reader set, the move's
 * other fields still go, and a PATCH of the move's own still writes its status
 * (`keepingLaterWrites`). Closing the question while a chosen write is out ends the move
 * (`writing`) before the card is placed, so later drops and list reads do not wait on it. The
 * write goes on: once it lands, the card is placed as a choice that lands with the question open
 * places it, from the list as it reads then and in turn with the board's other moves, but with
 * its caller not told and `error` left as the board's other moves left it, and only where no
 * later move of that card was made (`placeOnceChanged`); a refusal or stop is shown in `error`
 * until the next move, or by the shell's Pending changes once the board has gone. A move of a
 * card the board knew no parent or open child of that Dispatch refuses under the rule asks the
 * same question, at once: the read of the list its refusal starts goes on beside it (`commit`). A
 * move tells its caller each time it places the card (`OnPlaced`).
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
  const parentStatus = useParentStatusMove({
    onClosedWriteRefusal: setError,
  });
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
  /** Places the move `plan` makes of the list as it reads now, tells `onPlaced`, and sends its
   *  change through `send`; on a refusal puts the list back and says why - but for the rule's
   *  refusal, which the question that follows says. Its landing clears `error`, but for a `late`
   *  place (`placeOnceChanged`), which is no move of the reader's: that leaves what `error` says
   *  of another move. Answers whether it landed, and the refusal. */
  const place = useCallback(
    async (
      key: string,
      plan: MovePlan,
      send: MoveWrite,
      onPlaced?: OnPlaced,
      late = false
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
      // The PATCH is one of the board's moves, which no move's watch counts (`moveBodies`).
      moveBodies.add(moved.input);
      try {
        await send({ input: moved.input, key });
        if (!late) setError(undefined);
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
   *  the card among neighbours that lack them. A place left with no field to write - one whose
   *  every field the reader set after the press (`keepingLaterWrites`) - sends nothing and places
   *  nothing. Its refusal leaves the status as Dispatch changed it. A `late` place
   *  (`placeOnceChanged`) goes through the board's scope (`patchMove`), and one inside the check
   *  through `placedMove`. No read here is awaited: inside the check the list waits for the
   *  check, and outside it nothing waits for this. */
  const placeAfterChange = useCallback(
    async (
      key: string,
      plan: MovePlan,
      answer: StatusChangeAnswer | null,
      late: boolean,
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
        late ? patchMove : placedMove,
        onPlaced,
        late
      );
      void refetch(landed);
    },
    [patchMove, place, placedMove, refetch]
  );
  /** The card's place once the question of its move ended with the chosen status change landed.
   *  Where it landed with the question open (`changed`), the place goes inside the check, which
   *  holds the board's scope already (`placedMove`), with no field of the card the reader set
   *  after the press - during the dry run or while the question was open - from the list as it
   *  reads then (`keepingLaterWrites`): a read of the issue there would hold every later move of
   *  the board for its round trip. Where the question closed while it was out (`writing`), the
   *  check ended without it, so later drops and list reads do not wait on a write the reader
   *  left: the place goes once the change lands, and none where it was refused
   *  or stopped (`error` says why, or Pending changes once the board has gone). Made outside the
   *  check, that place goes through the board's scope (`patchMove`), in turn with the board's
   *  other moves, from the list as it reads at the landing, so a drop made meanwhile is kept. A
   *  later move of the same card waits on the issue's line behind the change and goes before this
   *  place, which would overwrite it, so where the card has been moved since - on this board, or
   *  on one opened after the reader left it (`newestPlansOf`) - nothing is placed. Nor is any field
   *  of the card the reader set after the drop, from any surface (`watchDrop`): a write of this
   *  page joined to the issue's line since carries it - waiting behind the change, out, or landed
   *  - or the issue stands otherwise than at the drop (`keepingLaterWrites`). How it stands is
   *  Dispatch's answer to a read of the issue made at the landing (`api.getIssue`, held to the
   *  silence deadline of every GET), so a write from elsewhere the page has not learned of yet
   *  counts; where that read fails or is refused, the list as it reads then stands for it. The
   *  place writes the drop's other fields, and nothing where the reader set every one. The drop is
   *  held, so it goes on noting the page's writes, until the place has planned its PATCH. A list
   *  that has left the cache - no board has drawn it for TanStack's `gcTime`, as once the reader
   *  has left the board - is read first; a read of it that fails places nothing, and the card
   *  keeps the place the change gave it. A move of the card made while those reads are out is
   *  newer, and the place yields to it.
   *  The late place is no move of the reader's: it tells no `onPlaced`, since the move's press
   *  ended as its question closed and a press that has ended moves no focus (`focus-place.ts`),
   *  and its landing leaves `error` as it stands (`place`). */
  const placeOnceChanged = useCallback(
    async (end: StatusMoveEnd, key: string, plan: MovePlan, drop: Drop, onPlaced?: OnPlaced) => {
      if (end.kind === "changed") {
        const kept = keepingLaterWrites(plan, drop);
        await placeAfterChange(key, kept, end.answer, false, onPlaced);
      } else if (end.kind === "writing") {
        const release = drop.hold();
        void end.landing.then(async (answer) => {
          try {
            if (answer === undefined || newestPlansOf(queryClient).get(key) !== plan) return;
            const read = api.getIssue(key).catch(() => undefined);
            if (queryClient.getQueryData(queryKey) === undefined) {
              try {
                await queryClient.ensureQueryData(projectIssuesQuery(project, labels));
              } catch {
                return;
              }
            }
            const fresh = await read;
            if (newestPlansOf(queryClient).get(key) !== plan) return;
            // `place` reads the plan, and with it the drop, before its PATCH goes out: the drop
            // is let go then, whatever the PATCH takes.
            const late = keepingLaterWrites(plan, drop, fresh);
            const placing = placeAfterChange(key, late, answer, true);
            release();
            await placing;
          } finally {
            release();
          }
        });
      }
    },
    [labels, placeAfterChange, project, queryClient, queryKey]
  );
  /** The question for a move Dispatch refused under the rule, and the card's place once a
   *  choice landed. */
  const asked = useCallback(
    async (
      key: string,
      status: string,
      plan: MovePlan,
      drop: Drop,
      conflict: ApiError,
      onPlaced?: OnPlaced
    ) => {
      const end = await ask({ key, status }, conflict);
      await placeOnceChanged(end, key, plan, drop, onPlaced);
    },
    [ask, placeOnceChanged]
  );
  /** A move of the status of a card with a parent or an open child, inside the board's scope.
   *  Where the dry run answers that the rule asks nothing, the move's PATCH goes with its status
   *  and with no other field of the card the reader set while the dry run was out, from the list
   *  as it reads then (`keepingLaterWrites`). */
  const checked = useCallback(
    async (key: string, status: string, plan: MovePlan, drop: Drop, onPlaced?: OnPlaced) => {
      const end = await move({
        key,
        patch: async () => {
          const kept = keepingLaterWrites(plan, drop);
          const { landed, refusal } = await place(key, kept, placedMove, onPlaced);
          void refetch(landed);
          if (isParentStatusConflict(refusal)) {
            await asked(key, status, plan, drop, refusal, onPlaced);
          }
        },
        related: true,
        status,
      });
      if (end.kind === "refused") setError(moveFailure(end.refusal, key));
      await placeOnceChanged(end, key, plan, drop, onPlaced);
    },
    [asked, move, place, placeOnceChanged, placedMove, refetch]
  );
  /** Commits a move `plan` makes of the list: through the question where the rule could refuse
   *  it, else optimistic write, PATCH, rollback-and-refetch on failure, refetch on success - the
   *  one tail `moveCard` and `moveCardToLane` share - and the question at once where the rule
   *  refused the PATCH all the same. Each path tells `onPlaced` once the card is placed, but for a
   *  card placed after its question closed (`placeOnceChanged`). `plan` is the card's newest move
   *  from the call on (`newestPlansOf`), and the move counts as not done until the call ends
   *  (`movesOutOf`). A move of the card's status, the one kind that waits on a dry run or a
   *  question, watches what the reader sets of the card from its press on (`watchDrop`), held for
   *  as long as a place of the move may still read it, and by a late place until that place has
   *  planned its PATCH: each place it makes after waiting leaves out each field the reader set
   *  since (`keepingLaterWrites`). */
  const commit = useCallback(
    async (key: string, plan: MovePlan, onPlaced?: OnPlaced) => {
      newestPlansOf(queryClient).set(key, plan);
      const previous = queryClient.getQueryData<IssueSummary[]>(queryKey);
      const moved = previous === undefined ? undefined : plan(previous);
      if (moved === undefined) {
        onPlaced?.();
        return;
      }
      setError(undefined);
      const out = movesOutOf(queryClient);
      const earlier = out.has(key);
      out.set(key, (out.get(key) ?? 0) + 1);
      try {
        // The status the move writes, where it moves the card to another column.
        const status = moved.input.status ?? undefined;
        if (status === undefined) {
          const { landed } = await place(key, () => moved, patchMove, onPlaced);
          await refetch(landed);
          return;
        }
        const card = previous?.find((issue) => issue.key === key);
        // While an earlier move of the card is not done, the list does not hold what it writes.
        const drop = watchDrop(writesOf(queryClient), key, earlier ? undefined : card);
        const release = drop.hold();
        try {
          if (card !== undefined && cardHasParentOrOpenChild(card)) {
            await inScope(() => checked(key, status, plan, drop, onPlaced));
            return;
          }
          const { landed, refusal } = await place(key, () => moved, patchMove, onPlaced);
          if (!isParentStatusConflict(refusal)) {
            // Nothing reads the drop again: the read of the list waits for every other move.
            release();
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
          await inScope(() => asked(key, status, plan, drop, refusal, onPlaced));
        } finally {
          release();
        }
      } finally {
        const left = (out.get(key) ?? 1) - 1;
        if (left === 0) out.delete(key);
        else out.set(key, left);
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
