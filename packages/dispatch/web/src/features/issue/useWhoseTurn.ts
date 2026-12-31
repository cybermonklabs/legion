import type { IssueDetails } from "../../api/types";
import { type WaitingOptions, useWaitingItems } from "../dashboard/useWaitingItems";
import { waitingOnHuman } from "../inbox/BlockedOnYou";

/** Whose turn the issue is, as both issue pages' headers say it (the design's 11.1 row 6). */
export interface WhoseTurn {
  /** How many of the issue's open asks wait on an agent, or 0 where an ask does not say whose
   *  turn it is: a response without `waiting_on` on every open ask cannot say it, so the
   *  indicator stays off rather than shown wrong. */
  readonly agentsTurn: number;
  /** Dashboard items for the signed-in reader. Null until the list has loaded. */
  readonly waitingOnYou: number | null;
}

export function useWhoseTurn(issue: IssueDetails, options?: WaitingOptions): WhoseTurn {
  const waiting = useWaitingItems(issue.key, options);
  const openAsks = (issue.open_asks ?? []).filter((ask) => ask.state === "open");
  const knowsWhoseTurn = openAsks.every((ask) => ask.waiting_on !== undefined);
  const waitingForHuman = knowsWhoseTurn ? waitingOnHuman(openAsks).length : null;
  return {
    agentsTurn: waitingForHuman === null ? 0 : openAsks.length - waitingForHuman,
    waitingOnYou: waiting.loaded ? waiting.items.length : null,
  };
}
