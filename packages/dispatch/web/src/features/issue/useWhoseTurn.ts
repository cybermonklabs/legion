import type { IssueDetails } from "../../api/types";
import { useWaitingItems } from "../dashboard/useWaitingItems";
import { waitingOnHuman } from "../inbox/BlockedOnYou";

/** Whose turn the issue is, as both issue pages' headers say it (the design's 11.1 row 6). */
export interface WhoseTurn {
  /** How many of the issue's open asks wait on an agent, or 0 where an ask does not say whose
   *  turn it is: a response without `waiting_on` on every open ask cannot say it, so the
   *  indicator stays off rather than shown wrong. */
  readonly agentsTurn: number;
  /** Dashboard's exact item count when available, else the issue's open asks that wait on a
   *  person. Null when the fallback cannot tell whose turn it is. */
  readonly waitingOnYou: number | null;
}

/** Whose turn `issue` is: what waits on the reader, and how many open asks wait on agents. */
export function useWhoseTurn(issue: IssueDetails, fetch = true, trees = false): WhoseTurn {
  const { items, loaded } = useWaitingItems(issue.key, { fetch, fullIssue: trees, trees });
  const openAsks = (issue.open_asks ?? []).filter((ask) => ask.state === "open");
  const knowsWhoseTurn = openAsks.every((ask) => ask.waiting_on !== undefined);
  const waitingForHuman = knowsWhoseTurn ? waitingOnHuman(openAsks).length : null;
  return {
    agentsTurn: waitingForHuman === null ? 0 : openAsks.length - waitingForHuman,
    waitingOnYou: fetch || loaded ? items.length : waitingForHuman,
  };
}
