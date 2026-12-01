import type { QueryClient } from "@tanstack/react-query";

import type { IssueSummary, UpdateIssueInput } from "../../api/types";
import { issueWriteBody } from "../issue/issue-field-writes";
import { refusedByDispatch } from "../writes/keyed-write";
import type { IssueWritePhase, Write, WriteOutcome, Writes } from "../writes/write-store";

/** A move as the board makes it of the list it reads: the list with the card placed, and the
 *  change the PATCH sends; undefined when the card is unknown or would not move. */
export type MovePlan = (
  issues: readonly IssueSummary[]
) => { issues: IssueSummary[]; input: UpdateIssueInput } | undefined;

/** The board's moves of each card, by its issue key, as one client keeps them (`boardMovesOf`). */
export interface CardMoves {
  /** Begins a move of the card `key` that moves it, made by `plan`: `plan` is the card's newest
   *  move from now on (`isNewest`), and the move is not done until `end` is called. Answers
   *  whether an earlier move of the card was not done yet (`earlier`), and that `end`, which
   *  counts once however often it is called. */
  readonly begin: (
    key: string,
    plan: MovePlan
  ) => { readonly earlier: boolean; readonly end: () => void };
  /** Whether `plan` is the newest move of the card `key` still: no move of it began since. */
  readonly isNewest: (key: string, plan: MovePlan) => boolean;
}

const cardMoves = new WeakMap<QueryClient, CardMoves>();

/**
 * The board's moves of each card that live with `client`: one record per app, as there is one
 * client, so a board left and opened again reads the moves the board before it made. Each call of
 * `moveCard` and `moveCardToLane` that moves the card begins one (`commit`); a call that leaves
 * the card where it is begins none, so it neither stops a place still to come nor counts as a
 * move out. Two things are kept of each card:
 * - The plan of its newest move. A chosen change that lands after its question closed places the
 *   card only while its move is still the newest (`placeOnceChanged`): a later move of the card
 *   waits on the issue's line behind the change and goes before that place, which would overwrite
 *   it.
 * - How many of its moves are not done yet. A move's PATCH waits its turn in the board's scope,
 *   and a checked move's waits on its dry run, so the list read at a later press of the card does
 *   not hold what those moves write, and Dispatch holds it once they land (`watchDrop`).
 */
export function boardMovesOf(client: QueryClient): CardMoves {
  const kept = cardMoves.get(client);
  if (kept !== undefined) return kept;
  const newest = new Map<string, MovePlan>();
  const out = new Map<string, number>();
  const moves: CardMoves = {
    begin: (key, plan) => {
      newest.set(key, plan);
      const earlier = out.has(key);
      out.set(key, (out.get(key) ?? 0) + 1);
      let ended = false;
      return {
        earlier,
        end: () => {
          if (ended) return;
          ended = true;
          const left = (out.get(key) ?? 1) - 1;
          if (left === 0) out.delete(key);
          else out.set(key, left);
        },
      };
    },
    isNewest: (key, plan) => newest.get(key) === plan,
  };
  cardMoves.set(client, moves);
  return moves;
}

/** The bodies of the PATCHes the board's moves send (`place`), which the store keeps by identity
 *  as each one's request (`issuePatchRequest`): a write whose request carries one is a move of its
 *  card, which the board's scope and `boardMovesOf` already order, and no later write of the
 *  reader's (`watchDrop`). */
export const moveBodies = new WeakSet<object>();

/** The fields of its card a place made once a move has waited on its dry run or its question can
 *  write (`keepingLaterWrites`): its `priority`, for a move to another lane, and its `rank`. Its
 *  status is no field a place leaves out: the move's own PATCH writes it, and a place after a
 *  choice leaves it to the chosen change (`placeAfterChange`). A status the reader set after the
 *  press instead leaves the place nothing to write (`Drop.standsElsewhere`). */
const PLACED_FIELDS = ["priority", "rank"] as const;
type PlacedField = (typeof PLACED_FIELDS)[number];

/** The fields of its card the drop watch reads: the placed ones, and the status. */
const WATCHED_FIELDS = [...PLACED_FIELDS, "status"] as const;
type WatchedField = (typeof WATCHED_FIELDS)[number];

/** Whether `write` ended with Dispatch's verdict that it made nothing (`refusedByDispatch`), so it
 *  set none of what its request carries. */
function madeNothing(write: Write): boolean {
  return write.status === "refused" && refusedByDispatch(write.refusal);
}

/** The card's fields that a place made after the press compares with the press, and draws a kept
 *  priority from: as Dispatch answers a read of the issue made at a late landing
 *  (`placeOnceChanged`, `api.getIssue`), else as the list reads them then. */
export type Standing = Pick<
  IssueSummary,
  "priority" | "priority_from" | "rank" | "resolved_priority" | "status"
>;

/** What a place made once a move has waited on its dry run or its question reads of the press
 *  that made the move (`watchDrop`). */
export interface Drop {
  /** The issue the moved card is. */
  readonly key: string;
  /** Whether the reader set `field` of the card after the press, `now` being the card as it
   *  stands when the place is made (`Standing`). */
  readonly setSince: (now: Standing, field: PlacedField) => boolean;
  /** Whether the card is to stand at another status than the move's, set after the press: `now`
   *  is the card as it stands when the place is made, and `landed` says it is Dispatch's answer
   *  to a read made once the move's change landed. */
  readonly standsElsewhere: (now: Standing, landed: boolean) => boolean;
  /** Keeps the drop watching the page's writes until the hold given back is the last one. */
  readonly hold: () => () => void;
}

/**
 * Watches, from the press of a move of the card `key` to `status` (`card`, as the list reads it
 * then), what the reader sets of the fields a place of the move can write (`PlacedField`) and of
 * the card's status, from any surface, while the move waits on its dry run, on its question, or on
 * a chosen change that lands after the question closed. Two sources say a field was set after the
 * press:
 * - A write of this page joined to the issue's line since, whose request carries the field, but
 *   for a board move of the card (`moveBodies`): the card's moves are ordered by the board's
 *   scope and `boardMovesOf`, and one pressed before this one can join the line after its press,
 *   at its turn. The store tells the issue's listeners each write that joins its line - a press,
 *   a Retry, a kept write the store takes up again - as it goes out (`onIssueWrite`, every write
 *   of an issue's fields naming its issue in its request's path), and a write held at the press
 *   was told before it. Such a write is noted then, so one that waits behind the chosen change,
 *   is out, or has landed and gone from the store still counts, and is let go where it ends with
 *   Dispatch's verdict that it made nothing (`madeNothing`) or the reader discards it. A refused
 *   write that stays in the store for Pending changes is not told again; its Retry joins anew, at
 *   the back of the line, and is noted there. One target's writes go in the order they joined, so
 *   the status the card is to stand at is the one the last of them sets: a chosen change of the
 *   move's sets the move's status, and a status the reader set before choosing it stands only
 *   until it lands.
 * - The issue standing otherwise when the place is made than the list read it at the press, as a
 *   write from elsewhere - another tab, a person, an agent - leaves it. For a late place, that is
 *   Dispatch's answer to a read of the issue made at the landing, whether or not the page has
 *   learned of that write; where that read fails, and for a place made inside the board's scope,
 *   which makes no read, it is the list once a read or a live update has brought it (`Standing`).
 *   The status is held to the move's: a read made once the move's change landed answers that
 *   status unless something set another since, while the list may still read the press's.
 *   A field that a write of this page held at the press may still set is not compared, nor any
 *   while an earlier move of the card is not done (`card` undefined, `boardMovesOf`): the issue
 *   can stand otherwise for that write's or that move's sake alone - an earlier move's rank, which
 *   Dispatch holds once that move lands - so only a write joined since says the reader set it.
 */
export function watchDrop(
  writes: Writes,
  key: string,
  status: string,
  card: IssueSummary | undefined
): Drop {
  const atPress = new Map<WatchedField, Standing[WatchedField]>();
  if (card !== undefined) {
    /** The request body of each write held at the press, read once for all the fields below. */
    const held = writes
      .rows()
      .filter((write) => !madeNothing(write))
      .map((write) => issueWriteBody(writes, write, key));
    for (const field of WATCHED_FIELDS) {
      const heldSets = held.some((body) => body !== undefined && Object.hasOwn(body, field));
      if (!heldSets) atPress.set(field, card[field]);
    }
  }
  /** The request body of each write noted since the press, by its id, in the order they joined. */
  const noted = new Map<number, object>();
  const note = (phase: IssueWritePhase, write: Write) => {
    if (phase !== "out") return;
    const body = issueWriteBody(writes, write, key);
    if (body === undefined || moveBodies.has(body)) return;
    if (WATCHED_FIELDS.some((field) => Object.hasOwn(body, field))) {
      // A Retry takes the write to the back of the line, so it is noted at the back: `set` on a
      // key the map holds would keep the place the write first joined at.
      noted.delete(write.id);
      noted.set(write.id, body);
    }
  };
  const forget = (outcome: WriteOutcome) => {
    if (outcome.kind === "discarded" || madeNothing(outcome.write)) noted.delete(outcome.write.id);
  };
  let holds = 0;
  let stop = () => {};
  return {
    key,
    setSince: (now, field) =>
      [...noted.values()].some((body) => Object.hasOwn(body, field)) ||
      (atPress.has(field) && now[field] !== atPress.get(field)),
    standsElsewhere: (now, landed) => {
      let since: unknown;
      for (const body of noted.values()) {
        if (Object.hasOwn(body, "status")) since = Reflect.get(body, "status");
      }
      if (since !== undefined && since !== status) return true;
      if (now.status === status) return false;
      return landed || (atPress.has("status") && now.status !== atPress.get("status"));
    },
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
 *  The status is left as the plan has it. Where the card is to stand at another status than the
 *  move's (`Drop.standsElsewhere`), the place makes nothing: its rank and its priority were placed
 *  for the move's column, so it writes neither, and the card stays where the list draws it. `fresh`
 *  is the issue as Dispatch answered a read of it made at a late landing; where none is given -
 *  that read failed, or none is made - the card in the list stands for it. */
export function keepingLaterWrites(plan: MovePlan, drop: Drop, fresh?: Standing): MovePlan {
  const { key } = drop;
  return (issues) => {
    const moved = plan(issues);
    const card = issues.find((issue) => issue.key === key);
    if (moved === undefined || card === undefined) return moved;
    const now: Standing = fresh ?? card;
    if (drop.standsElsewhere(now, fresh !== undefined)) return undefined;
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
