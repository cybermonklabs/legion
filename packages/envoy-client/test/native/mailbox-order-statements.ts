import type { SessionMailCopy, SessionMailRequest } from "@legion/contracts/envoy-native";

export const STATEMENTS = {
  twice: "1a: rule 1 and sentences 2, 8: an open or retained completed message is given once",
  given: "1b: rule 1: an unknown visible copy reaches the host",
  gated: "2a: rule 2: every live gate must hold before a copy is taken",
  live: "2b: rule 2: an eligible live copy is taken at once",
  back: "2c: rule 2 and LV12: no live copy and no older answer brings back a mailbox that was left",
  early: "3a: rule 3 and sentence 1: ordinary read gates hold except for the owed recovery read",
  read: "3b: rules 2 and 3: a page that counts is taken, and an owed read is offered",
  owed: "3e: rule 3 and sentence 1: a recovery read waits for no put-off copy and no full row",
  held: "3f: rules 3 and 13: a copy that the host put off waits out its five seconds",
  unseen:
    "3g: rule 4: a message heard of and not got owes a read, from the start once it is passed",
  number: "3c: section 2 and sentence 4: only the first page of the present read is taken",
  reach: "3d: rule 3 and sentence 2: a read names the highest outstanding number of this mailbox",
  passed: "4a: rule 4 and RC6: a place ends immediately before the first unfinished copy",
  over: "4d: rule 4: no place reaches a message that was heard of and that the host has not got",
  told: "4b: rule 5: a receipt proposal names the complete local finished prefix",
  handled: "4c: rules 4 and 5: only what the host handled is named, and the log's newest is owed",
  first: "5a: rule 5: no receipt goes before the first page of a connection or mailbox",
  fresh: "5b: rule 5: a place above the answered place remains owed until an answer counts",
  again: "5c: rule 5 and sentences 2, 3: a regressed or unknown answered place owes a repair",
  idle: "5e: rule 5: an answered place owes none; the lower counts, so no later page shows less",
  gap: "9a: rule 9: a saved gap is never told again, and none is confirmed before its save",
  gapAgain: "9b: rule 9 and sentence 9: a saved gap that a page names again is confirmed once more",
  gapOpen: "9c: rule 9: a page gives no gap again that the host has open or is saving",
  gapNew: "9d: rule 9: a gap with a new id reaches the host, however like another one it is",
  gapName: "9e: rule 9: a receipt names a gap by its session and its id alone",
  wait: "11a: rule 11 and sentences 2, 7: every page wait holds for its named mailbox",
  unread: "11b: rule 11 and RD3: a page that says more without a higher number counts for nothing",
  rest: "1 to 5: section 5 statements 1, 4, 6: healing finishes all that was heard, without spin",
} as const;

export type Statement = keyof typeof STATEMENTS;
export type Fail = (statement: Statement, detail: string) => void;
export type Duty = "must" | "may" | "must not";

export interface Gate {
  readonly now: number;
  readonly isFree: boolean;
  readonly hasWaiting: boolean;
}

export interface LiveGate extends Gate {
  readonly isOfList: boolean;
}

export interface ReadGate extends Gate {
  readonly gaps: boolean;
  readonly until: number;
  readonly listDue: boolean;
}

export type ReadDemand = Omit<SessionMailRequest, "request_id">;

export interface Question {
  readonly id: number;
  readonly call: number;
  readonly sentAt: number;
  readonly store?: string;
  readonly after?: bigint;
  readonly reach: bigint;
  readonly heard: number;
}

export interface Taken {
  readonly copies: readonly SessionMailCopy[];
  readonly gaps: readonly string[];
}
