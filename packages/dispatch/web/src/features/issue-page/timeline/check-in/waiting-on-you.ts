import type { InboxRow } from "@legion/contracts";

import { waitingOnYou as asksWaitingOnYou } from "../../../inbox/BlockedOnYou";
import { needsReader } from "../../../inbox/check-ins/check-in-report";
import { itemEnded, type LinkedAsks } from "./linked-asks";

/** An ask that a check-in's Waiting on you chip opens: its id, and its words for the chip's title. */
export interface WaitingAsk {
  readonly id: string;
  readonly title: string;
}

/**
 * Why a check-in's issue waits on the reader: the ask its Waiting on you chip opens, or none where
 * only the newest report's From you items say so (the pane's From you row lists them).
 */
export interface WaitingOnYou {
  readonly ask: WaitingAsk | undefined;
}

/**
 * The first open ask of an issue that the reader's Inbox holds as waiting on them, by the rule of
 * the Inbox's own Blocked on you (`waitingOnYou` of BlockedOnYou); none where it holds none. It
 * reads the Inbox's list as it is and asks the server nothing.
 */
export function inboxAskOfIssue(
  asks: readonly InboxRow[] | undefined,
  issueKey: string,
  reader: string | undefined
): WaitingAsk | undefined {
  const ask = asksWaitingOnYou(asks ?? [], reader).find(
    (held) => held.state === "open" && (held.issue_key ?? held.issue?.key) === issueKey
  );
  return ask === undefined ? undefined : { id: ask.id, title: ask.question };
}

/**
 * Whether a check-in's issue waits on the reader, and the ask its chip opens: a milestone's open
 * ask asked of the reader first, then an open ask of the issue the reader's Inbox holds for them;
 * else, with no ask, the newest report's From you, where an item needs the reader by the server's
 * rule (`needsReader`) and not every question it links has ended (`itemEnded`). None where none of
 * the three does.
 */
export function waitingOnYou(
  milestoneAsk: WaitingAsk | undefined,
  inboxAsk: WaitingAsk | undefined,
  fromYou: readonly string[] | undefined,
  asks?: LinkedAsks | undefined
): WaitingOnYou | undefined {
  const ask = milestoneAsk ?? inboxAsk;
  if (ask !== undefined) return { ask };
  return (fromYou ?? []).some((item) => needsReader(item) && itemEnded(item, asks) === undefined)
    ? { ask: undefined }
    : undefined;
}
