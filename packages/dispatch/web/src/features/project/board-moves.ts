import { hashKey, useMutation, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useRef, useState } from "react";

import { ApiError, issuePatchRequest } from "../../api/client";
import { boardMoveMutationKey, projectIssuesQueryKey } from "../../api/queries";
import type { Issue, IssueSummary, StatusChangeAnswer, UpdateIssueInput } from "../../api/types";
import { useMountedRef } from "../../hooks/useMountedRef";
import {
  type ChosenLanding,
  cardHasParentOrOpenChild,
  isParentStatusConflict,
  type OnGivenUp,
  type ParentStatusQuestion,
  useParentStatusMove,
} from "../issue/parent-status/useParentStatusMove";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { signedInLogin } from "../writes/write-store";
import { type IssueStatus, moveIssue, moveIssueToLane, type PriorityLane } from "./board-model";
import { markGivenUpPlace, movedOnTheBoard, PlaceNotKept } from "./board-place";

export const staleBoardMessage =
  "The board changed while you were moving this card - refreshed, try again.";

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

/** A move's PATCH as the board's writes hold it until its turn (`patch`, `placed`): the move,
 *  and the login of the person who pressed it, read at that press (`commit`). */
interface ScopedMoveVariables extends BoardMoveVariables {
  readonly login: string | undefined;
}

/** The refusal of a move's PATCH whose turn came while another person than the one who pressed
 *  the move is signed in (`patch`, `placed`): nothing of the move went out, and nothing of it is
 *  said or drawn under the other person's login (`place`). */
class PressedByAnother extends Error {
  constructor() {
    super("The person who made this move is no longer the one signed in.");
    this.name = "PressedByAnother";
  }
}

/** A move as the board makes it of the list it reads: the list with the card placed, and the
 *  change the PATCH sends; undefined when the card is unknown or would not move. */
type MovePlan = (
  issues: readonly IssueSummary[]
) => { issues: IssueSummary[]; input: UpdateIssueInput } | undefined;

/** One PATCH of a move, made by a keyed write of the board's. */
type MoveWrite = (variables: BoardMoveVariables) => Promise<Issue | null>;

/** Told once a move's card stands where the move puts it in the list the board reads: in the
 *  call itself, before its PATCH goes out, for a card the board knows no parent or open child of
 *  (`cardHasParentOrOpenChild`), and at once for a move that leaves the card where it is; once
 *  the rule's dry run answered that it asks nothing; once a choice of the rule's question landed,
 *  with each other issue that choice moved already in its cell; and, for a move whose question
 *  closed while its chosen change was out, once the card is drawn at the move's status, or out of
 *  the list, whichever comes first: the first read after that close that writes it so, or the
 *  change's landing where a read drew it so before (`givePlaceUp`, `tellOnceDrawn`). A move that
 *  ends with its card not placed - kept, cancelled, refused before it was placed, or its chosen
 *  change refused after its question closed - does not tell it, and nor does one whose board has
 *  gone by then. A keyboard move says then where the card landed. */
type OnPlaced = () => void;

/** The wait of a move whose question closed while its chosen change was out for its card to be
 *  drawn where the move puts it (`tellOnceDrawn`), which that change's landing settles
 *  (`givePlaceUp`). */
interface DrawnWait {
  /** Ends the wait, and tells nothing. */
  readonly stop: () => void;
  /** Tells the move, and ends the wait, where the list the board reads holds the card at the
   *  move's status, or without it, already; else leaves it waiting. Called at the change's
   *  landing, once that landing found the person who pressed the move still signed in. */
  readonly tellIfDrawn: () => void;
}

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

/** Whether `issues`, a read of the list the board draws, holds the card `key` at `status`, or
 *  holds no such card: where a move of the card to `status` leaves it. False where `issues` is
 *  unread. */
function drawnAt(
  issues: readonly IssueSummary[] | undefined,
  key: string,
  status: string
): boolean {
  if (issues === undefined) return false;
  const card = issues.find((issue) => issue.key === key);
  return card === undefined || card.status === status;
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
 * question closed - and the landing of the move pressed leaves that refusal on the line. Every
 * write of a move, and every turn of it in the board's scope, goes only while the person who
 * pressed it is the one signed in (`commit`): nothing of it goes out or shows under another
 * person's login.
 *
 * A move of a card's status that Dispatch's rule could refuse - the card has a parent or an open
 * child (`cardHasParentOrOpenChild`) - asks first (`useParentStatusMove`). It takes its turn in
 * the same scope, so a later drop waits behind it, and the card stays where it is until the
 * person confirms. Where the dry run answers that the rule asks nothing, the move goes as above.
 * Where the rule would refuse it, the board asks the question (`question`), and a choice confirmed
 * sends the status change with that option, then a PATCH of the card's place (`rank`, and
 * `priority` for a lane move), and only then is the card placed. That PATCH's refusal leaves the
 * status as Dispatch changed it. Closing the question while a chosen write is out ends the move
 * (`writing`) before the card is placed, so later drops and list reads do not wait on it. The
 * write goes on, and the drop's place is given up (`givePlaceUp`): once the change lands, the
 * lists are read again, so the card is drawn where Dispatch holds it, and no place is written.
 * What says so is the place's mark, a write of its own made as the question closes - the page's
 * own unload included - on the card's line behind the change (`markGivenUp`): at its turn it says
 * the place was not kept, in the landed words where it knows the change landed, in words that do
 * not say it landed wherever what the change comes to is unknown or still open, and nothing only
 * where it knows the change ended unmade with no Retry left (`sayPlace`, board-place.ts). It says
 * so on the board while it is drawn, so the reader can move the card again, or in the shell's
 * Pending changes once the board has gone, with Discard and no Retry, there too after a reload.
 * The change is a plain write, which a reload makes again in any build of the page, and a build
 * that does not know the mark lets the mark alone go. A change that did not land is said in
 * `error`, read from the move's end (`landing`), or by the shell's Pending changes once the board
 * has gone. A move of a card the board knew no parent or open child of that Dispatch refuses
 * under the rule asks the same question, at once: the read of the list its refusal starts goes on
 * beside it (`commit`). A move tells its caller once its card stands where the move puts it
 * (`OnPlaced`): one whose question closed while its chosen change was out, once the card is drawn
 * in its new cell, whichever comes first: the read that writes it there, or the change's landing
 * where a read drew it there first, and only while the board is drawn (`tellOnceDrawn`).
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
  /** Each wait still open for the card of a move whose question closed while its chosen change was
   *  out to be drawn (`tellOnceDrawn`), by what ends it: each ends as the board goes, so nothing
   *  of the board listens to the cache, or is told, once it has gone. */
  const waits = useRef(new Set<() => void>());
  useEffect(() => {
    const open = waits.current;
    return () => {
      for (const stop of open) stop();
    };
  }, []);
  // While the board is drawn it says why a move was refused, over the card it rolled back, so its
  // writes are inline then: the shell's indicator carries one only while it is out. One refused
  // once the board has gone - a move still out as the reader left, or the mark of a place a drop
  // gave up once its question closed (`markGivenUp`) - is the shell's Pending changes' to show. A
  // move is one write to its issue, so it goes in press order with every other write to that
  // issue (`issue:<KEY>`) - the header's status, its fields, a components save. Its request is
  // built only at its turn, and is refused, with nothing sent and nothing kept, where the person
  // who pressed the move is no longer the one signed in, as every turn of the board's scope is
  // (`check`).
  const write = {
    inline: () => mounted.current,
    label: ({ key }: BoardMoveVariables) => movedOnTheBoard(key),
    // Its method, so a render that names the method of a stopped press builds no request.
    method: "PATCH" as const,
    target: ({ key }: BoardMoveVariables) => `issue:${key}`,
    request: ({ input, key, login }: ScopedMoveVariables) => {
      if (signedInLogin(queryClient) !== login) throw new PressedByAnother();
      return issuePatchRequest(key, input);
    },
    mutationKey: boardMoveMutationKey(project),
  };
  const patch = useKeyedWrite({ ...write, scope: { id: `board:${project}` } });
  // The same write, for a move made inside a check that holds the board's scope already: one of
  // its own in that scope would wait for the check that waits for it.
  const placed = useKeyedWrite(write);
  // A move the rule could refuse, made as one turn of the board's scope: its dry run, its
  // question and the writes that follow. It carries the board's move key, so a read of the list
  // that starts meanwhile waits for it, as it waits for a PATCH. A turn runs only while the
  // person who pressed its move is the one signed in, as a move's PATCH goes (`patch`, `placed`):
  // where that person's session lapsed and someone else signed in in this tab before the turn
  // came, it runs nothing. Every write of the person who pressed it was dropped at that sign-in
  // (`Writes`), so the move is not kept, and nothing of it - no dry run, no status, no place, no
  // word of it - goes out or shows under the other person's login.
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
  /** A move's PATCH made inside the board's scope (`placed`) for the person who pressed it
   *  (`login`, read at the press, `commit`). */
  const placedBy = useCallback(
    (login: string | undefined): MoveWrite =>
      (variables) =>
        placedMove({ ...variables, login }),
    [placedMove]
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
        // A move whose turn came under another person's login sent nothing (`patch`, `placed`):
        // the list it would put back is the one the person who pressed it read, so it is left to
        // the read that follows, and nothing of the move is said.
        if (cause instanceof PressedByAnother) return { landed: false };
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
   *  the card among neighbours that lack them. Its refusal leaves the status as Dispatch changed
   *  it. No read here is awaited: the list waits for the check this runs in. */
  const placeAfterChange = useCallback(
    async (
      key: string,
      plan: MovePlan,
      answer: StatusChangeAnswer | null,
      login: string | undefined,
      onPlaced?: OnPlaced
    ) => {
      const { landed } = await place(
        key,
        (issues) => {
          const moved = plan(withStatusChange(issues, key, answer));
          if (moved === undefined) return undefined;
          const { status: _status, ...input } = moved.input;
          return { ...moved, input };
        },
        placedBy(login),
        onPlaced
      );
      void refetch(landed);
    },
    [place, placedBy, refetch]
  );
  /** Waits for the card `key` of a move whose question closed while its chosen change was out
   *  (`givePlaceUp`) to be drawn where the move puts it, at the move's status (`status`), and
   *  tells `onPlaced` then. The first read of the list the board draws that writes the card at
   *  `status`, or without it, tells it: the page's live read, which Dispatch can start before the
   *  change's answer reaches the page, or the read that answer's landing starts. A read that writes
   *  the card at another status leaves it waiting: one that answers without that change yet,
   *  another writer's move of the card to a third column, or the optimistic write of the reader's
   *  newer move of the card. Answers the wait, which the change's landing settles (`DrawnWait`):
   *  where a read drew the card so before the wait began, as the question closed, that landing
   *  tells it. The list leaving the cache ends the wait, and so does the board going (`waits`);
   *  nothing is told where another person than the one who pressed the move (`login`) is signed
   *  in by the read, and nothing is told twice. The cache tells its listeners in the same call as
   *  a read's write, and the board's observers only later, as the batch of that write flushes
   *  (`notifyManager`), so `onPlaced` reads the focus while the card's old element still holds
   *  it, and the list with the card in its new cell, as `place` does in one tick. Told at the
   *  landing, it reads them after the draw that took that element away, and the focus on it with
   *  it: a keyboard move's `onPlaced` then gives the card the focus itself, where the question
   *  gave the focus back to that element or to a control inside it (`IssueBoard`'s `placed`). A
   *  reader who moved the focus off the card by then gets no focus, and a render of the board
   *  before that read - another card's drag, a change of the filter - uses nothing up: no plan of
   *  the focus is made before it. */
  const tellOnceDrawn = useCallback(
    (key: string, status: string, login: string | undefined, onPlaced: OnPlaced): DrawnWait => {
      const hash = hashKey(queryKey);
      let waiting = true;
      const stop = () => {
        waiting = false;
        unsubscribe();
        waits.current.delete(stop);
      };
      const unsubscribe = queryClient.getQueryCache().subscribe((event) => {
        if (event.query.queryHash !== hash) return;
        if (event.type === "removed") {
          stop();
          return;
        }
        if (event.type !== "updated" || event.action.type !== "success") return;
        if (!drawnAt(event.query.state.data, key, status)) return;
        stop();
        if (signedInLogin(queryClient) === login) onPlaced();
      });
      waits.current.add(stop);
      return {
        stop,
        tellIfDrawn: () => {
          if (!waiting) return;
          if (!drawnAt(queryClient.getQueryData<IssueSummary[]>(queryKey), key, status)) return;
          stop();
          onPlaced();
        },
      };
    },
    [queryClient, queryKey]
  );
  /** What a move is told as its question closes while the drop's chosen change is out
   *  (`OnGivenUp`), in that close's own task - Close, Escape, the backdrop, the board going away,
   *  the page's own unload: the mark of the place the drop gives up (`markGivenUpPlace`), kept
   *  before the page can go, and handed what the change comes to (`landing`). It waits behind the
   *  change on the card's line, and at its turn says the place was not kept: in the landed words
   *  where it knows the change (`change`, the key it was pressed under) landed; in words that do
   *  not say it landed wherever the change's fate is unknown or still open, as where the reader
   *  stopped it; and nothing only where it knows the change ended unmade with no Retry left
   *  (`sayPlace`, board-place.ts). It says so on the board while it is drawn, on its line - after
   *  the stop note there where the reader stopped the change (`givePlaceUp`), so the note stays
   *  beside the mark's words - else in the shell's Pending changes, with Discard and no Retry.
   *  Nothing of it is made, and nothing said, where another person than the one who pressed the
   *  move (`login`) is signed in. */
  const markGivenUp = useCallback(
    (key: string, login: string | undefined): OnGivenUp =>
      (change, landing) => {
        if (signedInLogin(queryClient) !== login) return;
        void markGivenUpPlace(queryClient, { change, key }, landing, () => mounted.current).catch(
          (cause: unknown) => {
            if (cause instanceof PlaceNotKept && signedInLogin(queryClient) === login) {
              // The mark's turn comes first, and its refusal is made once the landing has settled:
              // `markGivenUpPlace` waits on it (`landing.then`). The note of a stop, which
              // `givePlaceUp` put on the line then, stays there before the mark's words.
              void landing.then((end) =>
                setError(end.kind === "stopped" ? `${end.reason} ${cause.message}` : cause.message)
              );
            }
          }
        );
      },
    [mounted, queryClient]
  );
  /** Where the question of a move closed while its chosen change was out (`writing`): the change
   *  goes on, and the drop's place is given up, which its mark says (`markGivenUp`). Once the
   *  change lands (`landing`), whose landing starts the lists' read again (`landStatusChange`),
   *  the card is drawn where Dispatch holds it, and no place is written. The wait for that draw
   *  starts here, as the question closes, for the card at the move's status (`status`): the first
   *  read that draws the card there - the page's live read, which Dispatch can start before the
   *  change's answer comes, or the one the landing starts - tells `onPlaced` just before the board
   *  draws it, and the landing tells it where a read drew the card there before (`tellOnceDrawn`),
   *  so the focus follows the card, and a keyboard move says where it now stands, as after a
   *  landing with the question open. No wait starts once the board has gone, and the board's
   *  going ends one still open (`waits`). The landing settles the wait here alone: a change that
   *  did not land ends it and tells nothing, and is said in its own words - its refusal, or the
   *  stop note where the reader stopped it - and nothing at all is told or said where another
   *  person than the one who pressed the move (`login`) is signed in by then. Nothing of the drop
   *  is drawn before that landing: the card stands where Dispatch holds it. Not awaited: the move
   *  ended as its question closed. */
  const givePlaceUp = useCallback(
    (
      key: string,
      status: string,
      landing: Promise<ChosenLanding>,
      login: string | undefined,
      onPlaced?: OnPlaced
    ) => {
      const wait =
        onPlaced === undefined || !mounted.current
          ? undefined
          : tellOnceDrawn(key, status, login, onPlaced);
      void landing.then((landed) => {
        // Whether the person who pressed the move is still the one signed in, read once.
        const samePerson = signedInLogin(queryClient) === login;
        if (landed.kind === "landed" && samePerson) {
          wait?.tellIfDrawn();
          return;
        }
        wait?.stop();
        if (landed.kind !== "landed" && samePerson) setError(landed.reason);
      });
    },
    [mounted, queryClient, tellOnceDrawn]
  );
  /** The question for a move Dispatch refused under the rule, and the card's place once a
   *  choice landed, or the place given up where the question closed while that choice was out
   *  (`markGivenUp`, `givePlaceUp`). */
  const asked = useCallback(
    async (
      key: string,
      status: string,
      plan: MovePlan,
      login: string | undefined,
      conflict: ApiError,
      onPlaced?: OnPlaced
    ) => {
      const end = await ask({ key, status }, conflict, markGivenUp(key, login));
      if (end.kind === "changed") await placeAfterChange(key, plan, end.answer, login, onPlaced);
      if (end.kind === "writing") givePlaceUp(key, status, end.landing, login, onPlaced);
    },
    [ask, givePlaceUp, markGivenUp, placeAfterChange]
  );
  /** A move of the status of a card with a parent or an open child, inside the board's scope. */
  const checked = useCallback(
    async (
      key: string,
      status: string,
      plan: MovePlan,
      login: string | undefined,
      onPlaced?: OnPlaced
    ) => {
      const end = await move({
        key,
        onGivenUp: markGivenUp(key, login),
        patch: async () => {
          // The dry run answered after another person signed in: nothing of the move is drawn
          // or written under their login, as its PATCH would refuse too (`PressedByAnother`).
          if (signedInLogin(queryClient) !== login) return;
          const { landed, refusal } = await place(key, plan, placedBy(login), onPlaced);
          void refetch(landed);
          if (isParentStatusConflict(refusal)) {
            await asked(key, status, plan, login, refusal, onPlaced);
          }
        },
        related: true,
        status,
      });
      if (end.kind === "refused") setError(moveFailure(end.refusal, key));
      if (end.kind === "changed") await placeAfterChange(key, plan, end.answer, login, onPlaced);
      if (end.kind === "writing") givePlaceUp(key, status, end.landing, login, onPlaced);
    },
    [asked, givePlaceUp, markGivenUp, move, place, placeAfterChange, placedBy, queryClient, refetch]
  );
  /** Commits a move `plan` makes of the list: through the question where the rule could refuse
   *  it, else optimistic write, PATCH, rollback-and-refetch on failure, refetch on success - the
   *  one tail `moveCard` and `moveCardToLane` share - and the question at once where the rule
   *  refused the PATCH all the same. Each path tells `onPlaced` once the card stands where the
   *  move puts it (`OnPlaced`). A call that moves the card clears `error`, and reads who pressed
   *  it: each write of the move, and each turn of it in the board's scope, goes only while that
   *  person is the one signed in. */
  const commit = useCallback(
    async (key: string, plan: MovePlan, onPlaced?: OnPlaced) => {
      const previous = queryClient.getQueryData<IssueSummary[]>(queryKey);
      const moved = previous === undefined ? undefined : plan(previous);
      if (moved === undefined) {
        onPlaced?.();
        return;
      }
      // Who pressed the move (`check`, `patch`, `placed`).
      const login = signedInLogin(queryClient);
      setError(undefined);
      // The status the move writes, where it moves the card to another column.
      const status = moved.input.status ?? undefined;
      const card = previous?.find((issue) => issue.key === key);
      if (status !== undefined && card !== undefined && cardHasParentOrOpenChild(card)) {
        await inScope({ login, run: () => checked(key, status, plan, login, onPlaced) });
        return;
      }
      const sendPatch: MoveWrite = (variables) => patchMove({ ...variables, login });
      const { landed, refusal } = await place(key, () => moved, sendPatch, onPlaced);
      if (status === undefined || !isParentStatusConflict(refusal)) {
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
      await inScope({ login, run: () => asked(key, status, plan, login, refusal, onPlaced) });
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
