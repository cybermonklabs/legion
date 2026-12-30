import type { SessionMailCopy } from "@legion/contracts/envoy-native";

/** What must not happen, and what has to happen by when, in pairs. */
export const STATEMENTS = {
  twice: "1a: what the host has, or is done with, is not given again under any number",
  given: "1b: a copy that a page shows and that is not known goes to the host with that page",
  gated: "2a: no live copy is taken that does not follow the number, or while a gate stands",
  live: "2b: a live copy that follows the number is taken at once, and a known one moves it",
  early: "3a: no read goes that nothing asks for, before a wait ends, or behind a full row",
  read: "3b: a read goes, and its page counts, as soon as a reason stands and nothing holds it",
  owed: "3e: after a lost list one read goes at once, though nothing is unread, until its page comes",
  number: "3c: a number never falls within a reading, and an older reading ends no newer one",
  reach: "3d: each read names the highest number heard of, and none of another mailbox",
  passed: "4a: no receipt passes an unfinished copy or the reading, or names an invented place",
  told: "4b: each receipt names the end of what is finished, wherever the service stands",
  handled: "4c: `handled` names a message that this host handled, and the newest one is told",
  first: "5a: no receipt goes before the first page of a connection",
  fresh: "5b: a place above the answered one that was never sent goes at once, in a pause too",
  again: "5c: a place that was sent and is answered lower goes again once its pause is over",
  pause: "5d: it does not go again before that pause is over, and the pauses grow",
  idle: "5e: a place that the service has already answered asks for no receipt",
  gap: "9: a saved gap is not given again, and the next receipt names the saved ones alone",
  rest: "1 to 5: the library comes to rest with all mail given, finished and told",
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

/** What stands when a read could go: a gap that waits for one, and the end of the host's pause. */
export interface ReadGate extends Gate {
  readonly gaps: boolean;
  readonly until: number;
}

/** What the library knew when a read went out. `isFirst` begins a reading, and does not check the mailbox's name too. */
export interface Question {
  readonly isNumbered: boolean;
  readonly isFirst: boolean;
  readonly reading: number;
  readonly recovery: number;
  readonly turn: number;
  readonly heard: number;
}

/** What the library made of a page. */
export interface Taken {
  readonly copies: readonly SessionMailCopy[];
  readonly gaps: readonly string[];
}
