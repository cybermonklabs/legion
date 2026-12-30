import type {
  SessionList,
  SessionListResult,
  SessionTopicRefusal,
} from "@legion/contracts/envoy-native";
import type { ListCall } from "../../src/native/follows";
import type { NewsEntry } from "../../src/native/session-news";

/** Where the rules leave it open what the library does, "may" takes either. */
export type Owed = "no" | "may" | "yes";

export type Stored = Extract<SessionListResult, { readonly status: "stored" }>;

/** One try of a `list` call: when it went, and when the first try of its call went. Its answer counts for the wishes
 * that it carries, and can count for a newer one where it repeats the word of the try before. */
export interface Sent extends Carried {
  readonly given: ReadonlySet<string>;
  readonly call: ListCall;
  readonly at: number;
  readonly since: number;
}

export interface Carried {
  readonly wishes: ReadonlySet<string>;
  readonly newer: ReadonlySet<string>;
}

/** The call that is out: when its first try went, and its first try that signs in. */
export interface OpenCall {
  readonly since: number;
  readonly adds: ReadonlySet<string>;
  readonly signInAt?: number;
}

/** The topics that the call adds that is out, and whether a sign-in is owed since that takes its place. */
export interface Adds {
  readonly topics: ReadonlySet<string>;
  readonly isAbandoned: boolean;
}

export interface Taking {
  readonly sent: Sent;
  readonly stored?: Stored;
  readonly isAddBack?: boolean;
  readonly isUnknown?: boolean;
}

/** What the judge sees of the library from outside after each event. */
export interface Outside {
  readonly canSend: boolean;
  readonly saves: readonly NewsEntry[];
  readonly isHostAsked: boolean;
  readonly next?: ListCall;
  /** The newest try that is still out. */
  readonly last?: ListCall;
  readonly isOut: boolean;
  readonly givesLive: (log: string, list: bigint) => boolean;
}

/** The time that a service names for topics that it cannot judge now, as rule 11 takes it. */
export interface Wait {
  readonly from: number;
  readonly to: number;
}

export interface Place {
  readonly log: string;
  readonly seq: bigint;
}

export interface Due {
  list?: SessionList;
  readonly answered: Set<string>;
  readonly ended: Set<string>;
  readonly mayAnswer: Set<string>;
  readonly restored: Set<string>;
  readonly mayRestore: Set<string>;
  readonly added: Set<string>;
  readonly mayAdd: Set<string>;
  readonly left: Set<string>;
  readonly mayLeave: Set<string>;
  readonly removed: Set<string>;
  readonly mayRemove: Set<string>;
  readonly moved: Set<string>;
  readonly mayMove: Set<string>;
  readonly refused: Set<string>;
  readonly refusals: Map<string, SessionTopicRefusal>;
  readonly created: Set<string>;
  readonly older: Set<string>;
  readonly mayBeOlder: Set<string>;
  readonly addedIfSaved: Set<string>;
  readonly named: Map<string, Place>;
}

export const nothingDue = (): Due => ({
  answered: new Set(),
  ended: new Set(),
  mayAnswer: new Set(),
  restored: new Set(),
  mayRestore: new Set(),
  added: new Set(),
  mayAdd: new Set(),
  left: new Set(),
  mayLeave: new Set(),
  removed: new Set(),
  mayRemove: new Set(),
  moved: new Set(),
  mayMove: new Set(),
  refused: new Set(),
  refusals: new Map(),
  created: new Set(),
  older: new Set(),
  mayBeOlder: new Set(),
  addedIfSaved: new Set(),
  named: new Map(),
});

export type Fault = (what: string) => void;

export function mustTell(
  fault: Fault,
  what: string,
  told: readonly string[],
  due: ReadonlySet<string>
): void {
  if ([...due].some((one) => !told.includes(one))) fault(`${what} not told`);
}

export function mayTell(
  fault: Fault,
  what: string,
  told: readonly string[],
  due: Iterable<string>
): void {
  const allowed = new Set(due);
  if (told.some((one) => !allowed.has(one))) fault(`${what} without a cause`);
  if (new Set(told).size < told.length) fault(`${what} twice`);
}
