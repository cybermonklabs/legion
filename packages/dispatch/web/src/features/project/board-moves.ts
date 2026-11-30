import { useMutation, useQueryClient } from "@tanstack/react-query";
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
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { writesOf } from "../writes/write-store";
import {
  boardMovesOf,
  type Drop,
  keepingLaterWrites,
  type MovePlan,
  moveBodies,
  watchDrop,
} from "./board-drop";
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
 * status as Dispatch changed it. A move that waits on its dry run or its question writes no field
 * of the card the reader set after the press from any surface - during the dry run, while the
 * question is open, or after it closed: each such field keeps what the reader set, the move's
 * other fields still go, and a PATCH of the move's own still writes its status
 * (`keepingLaterWrites`). Where the reader set the card to another status, the move writes
 * nothing more: its rank and its priority were placed for its column. Closing the question while
 * a chosen write is out ends the move (`writing`) before the card is placed, so later drops and
 * list reads do not wait on it. The write goes on: once it lands, the card is placed as a choice
 * that lands with the question open places it, from the list as it reads then and in turn with
 * the board's other moves, but with its caller not told, and only where no later move of that card
 * was made (`placeOnceChanged`); a refusal or stop is shown in `error`, read from the move's end
 * (`landing`), or by the shell's Pending changes once the board has gone. A move of a card the
 * board knew no parent or open child of that Dispatch refuses under the rule asks the same
 * question, at once: the read of the list its refusal starts goes on beside it (`commit`). A move
 * tells its caller each time it places the card (`OnPlaced`).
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
      // The PATCH is one of the board's moves, which no move's watch counts (`moveBodies`).
      moveBodies.add(moved.input);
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
   *  the card among neighbours that lack them. A place left with no field to write - one whose
   *  every field the reader set after the press, or whose card the reader set to another status
   *  (`keepingLaterWrites`) - sends nothing and places nothing. Its refusal leaves the status as
   *  Dispatch changed it. A `late` place (`placeOnceChanged`) goes through the board's scope
   *  (`patchMove`), and one inside the check through `placedMove`. No read here is awaited: inside
   *  the check the list waits for the check, and outside it nothing waits for this. */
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
        onPlaced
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
   *  left: the place goes once the change lands, and none where it was refused or stopped: the
   *  end's `landing` says why, which `error` shows (or Pending changes once the board has gone,
   *  `inline`). Made outside the check, that place goes through the board's scope (`patchMove`),
   *  in turn with the board's other moves, from the list as it reads at the landing, so a drop
   *  made meanwhile is kept. A later move of the same card waits on the issue's line behind the
   *  change and goes before this place, which would overwrite it, so where the card has been moved
   *  since - on this board, or on one opened after the reader left it (`boardMovesOf`) - nothing
   *  is placed. Nor is any field of the card the reader set after the drop, from any surface
   *  (`watchDrop`): a write of this page joined to the issue's line since carries it - waiting
   *  behind the change, out, or landed - or the issue stands otherwise than at the drop
   *  (`keepingLaterWrites`). How it stands is Dispatch's answer to a read of the issue made at the
   *  landing (`api.getIssue`, held to the silence deadline of every GET), so a write from
   *  elsewhere the page has not learned of yet counts; where that read fails or is refused, the
   *  list as it reads then stands for it. The place writes the drop's other fields, and nothing
   *  where the reader set every one, or set the card to another status than the change's: its
   *  rank and its priority were placed for the change's column. The drop is held, so it goes on
   *  noting the page's writes, until the place has planned its PATCH. A list that has left the
   *  cache - no board has drawn it for TanStack's `gcTime`, as once the reader has left the board
   *  - is read first; a read of it that fails places nothing, and the card keeps the place the
   *  change gave it. A move of the card made while those reads are out is newer, and the place
   *  yields to it.
   *  The late place is no move of the reader's: it tells no `onPlaced`, since the move's press
   *  ended as its question closed and a press that has ended moves no focus (`focus-place.ts`). */
  const placeOnceChanged = useCallback(
    async (end: StatusMoveEnd, key: string, plan: MovePlan, drop: Drop, onPlaced?: OnPlaced) => {
      if (end.kind === "changed") {
        const kept = keepingLaterWrites(plan, drop);
        await placeAfterChange(key, kept, end.answer, false, onPlaced);
      } else if (end.kind === "writing") {
        const release = drop.hold();
        void end.landing.then(async (landing) => {
          try {
            if (landing.kind === "refused") {
              setError(landing.reason);
              return;
            }
            if (!boardMovesOf(queryClient).isNewest(key, plan)) return;
            const read = api.getIssue(key).catch(() => undefined);
            if (queryClient.getQueryData(queryKey) === undefined) {
              try {
                await queryClient.ensureQueryData(projectIssuesQuery(project, labels));
              } catch {
                return;
              }
            }
            const fresh = await read;
            if (!boardMovesOf(queryClient).isNewest(key, plan)) return;
            // `place` reads the plan, and with it the drop, before its PATCH goes out: the drop
            // is let go then, whatever the PATCH takes.
            const late = keepingLaterWrites(plan, drop, fresh);
            const placing = placeAfterChange(key, late, landing.answer, true);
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
   *  as it reads then, and goes not at all where the reader set the card to another status
   *  meanwhile (`keepingLaterWrites`). */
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
   *  card placed after its question closed (`placeOnceChanged`). A call that leaves the card where
   *  it is moves nothing, and is no move of the card: a place still to come of an earlier move
   *  goes on. A call that moves it clears `error` and begins a move of the card (`boardMovesOf`):
   *  `plan` is its newest from then on, and the move is not done until the call ends. A move of
   *  the card's status, the one kind that waits on a dry run or a question, watches what the
   *  reader sets of the card from its press on (`watchDrop`), held for as long as a place of the
   *  move may still read it, and by a late place until that place has planned its PATCH: each
   *  place it makes after waiting leaves out each field the reader set since, and makes nothing
   *  where the reader set the card to another status (`keepingLaterWrites`). */
  const commit = useCallback(
    async (key: string, plan: MovePlan, onPlaced?: OnPlaced) => {
      const previous = queryClient.getQueryData<IssueSummary[]>(queryKey);
      const moved = previous === undefined ? undefined : plan(previous);
      if (moved === undefined) {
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
        const card = previous?.find((issue) => issue.key === key);
        // While an earlier move of the card is not done, the list does not hold what it writes.
        const drop = watchDrop(writesOf(queryClient), key, status, earlier ? undefined : card);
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
