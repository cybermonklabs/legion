import type { IssueDetails } from "../../api/types";
import { useWaitingItems } from "../dashboard/useWaitingItems";
import { waitingOnHuman } from "../inbox/BlockedOnYou";

/** Whose turn the issue is, as both issue pages' headers say it (the design's 11.1 row 6). */
export interface WhoseTurn {
  /** How many of the issue's open asks wait on an agent, or 0 where an ask does not say whose
   *  turn it is: a response without `waiting_on` on every open ask cannot say it, so the
   *  indicator stays off rather than shown wrong. */
  readonly agentsTurn: number;
  /** What waits on the reader: Dashboard's items, from the one rule and the reads Dashboard reads
   *  (`dashboard/useWaitingItems.ts`), so the count is the number of Dashboard's items on every
   *  view (dispatch://INFRA-5702/spec#b-r-header-count), one item for each approval request
   *  however many documents it covers (root R13). */
  readonly waitingOnYou: number;
}

/** Whose turn `issue` is: what waits on the reader, and how many open asks wait on agents. */
export function useWhoseTurn(issue: IssueDetails): WhoseTurn {
  const waitingOnYou = useWaitingItems(issue.key).items.length;
  const openAsks = (issue.open_asks ?? []).filter((ask) => ask.state === "open");
  const knowsWhoseTurn = openAsks.every((ask) => ask.waiting_on !== undefined);
  return {
    agentsTurn: knowsWhoseTurn ? openAsks.length - waitingOnHuman(openAsks).length : 0,
    waitingOnYou,
  };
}
