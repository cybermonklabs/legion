import type { MailStatus } from "./client";
import type { Times } from "./clock";
import type { RunWorld } from "./data";
import type { RunEvent } from "./events";
import type { HostRecord } from "./host";
import type { Service } from "./service";

/** The rows of the table of statements in the file of runs, by their names there. */
export type Statement =
  | "given"
  | "order"
  | "once"
  | "rights"
  | "live"
  | "as it is"
  | "put off"
  | "read"
  | "reach"
  | "after"
  | "first answer"
  | "place"
  | "handled"
  | "first page"
  | "refusal"
  | "gap"
  | "sign-in"
  | "wish"
  | "whole list"
  | "save"
  | "told"
  | "add back"
  | "the mark"
  | "list in the end"
  | "waits"
  | "one at a time"
  | "heartbeat"
  | "standstill"
  | "stop"
  | "end for good";

export interface Finding {
  readonly statement: Statement;
  readonly half: "must not" | "has to";
  readonly at: number;
  readonly text: string;
}

/** What a judge can look at beside the events: the model's own record of what is true. */
export interface Truth {
  readonly world: RunWorld;
  readonly times: Times;
  readonly service: Service;
  readonly host: HostRecord;
  readonly now: () => number;
  readonly after: (ms: number, run: () => void) => () => void;
  /** Undefined where no program runs. */
  readonly status: () => MailStatus | undefined;
}

export interface Judge {
  readonly findings: readonly Finding[];
  /** Before the library hears of what comes to it, and after it has said what comes from it. */
  readonly on: (event: RunEvent) => void;
  /** After the library has heard of `event`. */
  readonly settle: () => void;
}

export type MakeJudge = (truth: Truth) => Judge;
