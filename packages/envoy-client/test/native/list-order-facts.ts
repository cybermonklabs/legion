import type {
  SessionList,
  SessionListResult,
  SessionMailPageGap,
  SessionTopicRefusal,
} from "@legion/contracts/envoy-native";
import type { ListCall } from "../../src/native/follows";
import type { NewsEntry } from "../../src/native/session-news";

export type Owed = "no" | "may" | "yes";

export type Stored = Extract<SessionListResult, { readonly status: "stored" }>;

export interface Sent extends Carried {
  /** The words of the host that a whole list carries. Without them it carries the list that the host has saved. */
  readonly given?: ReadonlySet<string>;
  readonly call: ListCall;
  readonly at: number;
  readonly since: number;
}

export interface Carried {
  readonly wishes: ReadonlySet<string>;
  readonly newer: ReadonlySet<string>;
}

export interface OpenCall {
  readonly since: number;
  readonly adds: ReadonlySet<string>;
  readonly signInAt?: number;
}

export interface Adds {
  readonly topics: ReadonlySet<string>;
  readonly isAbandoned: boolean;
}

export interface Taking {
  readonly sent: Sent;
  readonly stored?: Stored;
  readonly gap?: SessionMailPageGap;
  readonly isAddBack?: boolean;
  readonly isUnknown?: boolean;
}

export interface Outside {
  readonly canSend: boolean;
  readonly saves: readonly NewsEntry[];
  readonly isHostAsked: boolean;
  readonly next?: ListCall;
  readonly last?: ListCall;
  readonly isOut: boolean;
  readonly givesLive: (log: string, list: bigint) => boolean;
}

export interface Wait {
  readonly from: number;
  readonly to: number;
}

export interface Place {
  readonly log: string;
  readonly seq: bigint;
}

export interface Held extends Place {
  readonly write: string;
  readonly cameBy?: bigint;
}

export const heldAs = ({ log_id, list_seq, write, came_by: cameBy }: SessionList): Held => ({
  log: log_id,
  seq: list_seq,
  write,
  ...(cameBy === undefined ? {} : { cameBy }),
});

export const isSameHeld = (one: Held | undefined, other: Held): boolean =>
  one?.log === other.log && one.seq === other.seq && one.write === other.write;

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
