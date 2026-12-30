import type { FaultAt } from "../data";
import type { Finding, Statement } from "../judging";
import type { Flaw } from "../right-client/flaws";
import { BROKEN_CONNECTION } from "./connection";
import { BROKEN_MAIL } from "./mail";
import { BROKEN_TOPICS } from "./topics";

/** A play, with the shortest pauses, in which the client with this flaw is found by the statement that it breaks. */
export interface BrokenClient {
  readonly statement: Statement;
  readonly half: Finding["half"];
  readonly flaw: Flaw;
  readonly script: string;
  readonly fault?: FaultAt;
  /** No other statement has a finding in this play. */
  readonly isAlone: boolean;
}

export const BROKEN_CLIENTS: readonly BrokenClient[] = [
  ...BROKEN_MAIL,
  ...BROKEN_TOPICS,
  ...BROKEN_CONNECTION,
];
