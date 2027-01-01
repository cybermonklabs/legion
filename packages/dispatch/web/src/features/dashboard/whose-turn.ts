import type { IssueDetails } from "../../api/types";
import { waitingOnHuman } from "../inbox/BlockedOnYou";
import type { WaitingItem } from "./useWaitingItems";

export type WhoseTurn =
  | { readonly kind: "you"; readonly count: number }
  | { readonly kind: "agents"; readonly count: number };

export function whoseTurn(
  issue: Pick<IssueDetails, "open_asks">,
  yours: readonly WaitingItem[]
): WhoseTurn | null {
  if (yours.length > 0) return { count: yours.length, kind: "you" };
  const openAsks = (issue.open_asks ?? []).filter((ask) => ask.state === "open");
  if (openAsks.some((ask) => ask.waiting_on === undefined)) return null;
  const agents = openAsks.length - waitingOnHuman(openAsks).length;
  return agents === 0 ? null : { count: agents, kind: "agents" };
}
