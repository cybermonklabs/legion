import type { QueryClient } from "@tanstack/react-query";

import type { IssueSummary, UpdateIssueInput } from "../../api/types";
import type { UnplannedWhy } from "./board-place";

/** What a move's plan answers of the list it reads, which is one of four kinds and no other:
 *  - `write`: the list with the card placed, and the change the PATCH sends;
 *  - `placed`: the card stands already where the move puts it, as Dispatch holds it, or a lane
 *    move cannot place it (`moveIssueToLane`), so nothing is written;
 *  - `yielded`: the reader moved the card again since, and that newer move places it
 *    (`isNewest`), so this one writes nothing and says nothing;
 *  - `notKept`: no place the reader chose can be written, for `why`, which the board says
 *    (`placeUnplanned`).
 *  Every outcome that is not one of the first three is not kept. */
export type PlanOutcome =
  | { readonly kind: "write"; readonly issues: IssueSummary[]; readonly input: UpdateIssueInput }
  | { readonly kind: "placed" }
  | { readonly kind: "yielded" }
  | { readonly kind: "notKept"; readonly why: UnplannedWhy };

/** A move as the board makes it of the list it reads (`PlanOutcome`). */
export type MovePlan = (issues: readonly IssueSummary[]) => PlanOutcome;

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
  /** Whether a move of the card `key` is not done yet: its PATCH or its place still out, a late
   *  place's included, or its dry run or its question still open. Once it draws the move, the
   *  board draws such a card where the move put it, at a rank its list entry does not hold until
   *  the move's answer comes (`withAnsweredRank`). */
  readonly moving: (key: string) => boolean;
}

const cardMoves = new WeakMap<QueryClient, CardMoves>();

/**
 * The board's moves of each card that live with `client`: one record per app, as there is one
 * client, so a board left and opened again reads the moves the board before it made. Each call of
 * `moveCard` and `moveCardToLane` that moves the card begins one (`commit`); a call that leaves
 * the card where it is begins none, so it neither stops a place still to come nor counts as a
 * move out. A late place begins one more for its own turn, and only while its plan is still the
 * card's newest, so it changes no newest plan (`placeOnceChanged`). Two things are kept of each
 * card:
 * - The plan of its newest move. A chosen change that lands after its question closed places the
 *   card only while its move is still the newest (`placeOnceChanged`): a later move of the card
 *   waits on the issue's line behind the change and goes before that place, which would overwrite
 *   it.
 * - How many of its moves are not done yet. A move's PATCH waits its turn in the board's scope,
 *   and a checked move's waits on its dry run, so the list read at a later press of the card
 *   holds neither what those moves write nor what Dispatch will hold once they land, and that
 *   press has nothing to hold its own places to (`commit`).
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
    moving: (key) => out.has(key),
  };
  cardMoves.set(client, moves);
  return moves;
}
