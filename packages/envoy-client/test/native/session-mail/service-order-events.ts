import type { SessionList, SessionListBase } from "@legion/contracts/envoy-native";
import { scatteredBits } from "../random";
import { A, B, C, HOUR, type Program } from "./bench";

export type Mode = "public" | "fanout-events";
export type Store = "log" | "records" | "mailboxes" | "fanout";
export type ServiceOrderEvent =
  | { kind: "list" | "heartbeat" | "mail"; program: number }
  | { kind: "add-topic" | "remove-topic"; program: number; topic: string }
  | { kind: "deny-topic" | "allow-topic"; topic: string }
  | { kind: "second-program" | "fanout-held" | "fanout-reads" }
  | { kind: "checkpoint" | "stored-message"; id: number }
  | { kind: "grow-log"; by: number }
  | { kind: "pass-time"; ms: number }
  | { kind: "restore"; checkpoint: number; stores: Store[]; fresh: Store[]; id: number };
export type ServiceCall = Extract<ServiceOrderEvent, { program: number }>;
export type ServiceRestore = Extract<ServiceOrderEvent, { kind: "restore" }>;
export interface ServiceOrderOptions {
  seed: number;
  count: number;
  steps: number;
  mode: Mode;
  check?: ServiceOrderFinding["check"];
}
export interface ServiceOrderFinding {
  check:
    | "write-floor"
    | "pending-floor"
    | "confirmed-loss"
    | "message-loss"
    | "later-list"
    | "repeated-gap"
    | "pending-absent"
    | "write-before"
    | "last-write"
    | "closed-topic"
    | "execution";
  detail: string;
}
export interface ServiceOrderResult {
  findings: ServiceOrderFinding[];
  invalid: boolean;
}
export interface GeneratorState {
  mode: Mode;
  programs: number;
  behind: bigint;
  checkpoints: readonly number[];
  last?: ServiceOrderEvent;
}
export interface ServiceCaller {
  readonly program: Program;
  saved?: SessionList;
  whole: boolean;
  start: boolean;
  fresh: boolean;
  nullBase: boolean;
}
export interface ServiceAnswer {
  readonly gives: boolean;
  readonly absent: boolean;
  readonly waits: boolean;
  /** @internal The call waits for room in a full record. That says nothing of a list: a page with these gaps alone also stands in for
   * the answer that no list is there. */
  readonly isFull?: boolean;
  readonly isStored?: boolean;
  /** @internal Topics that this call has judged and that its answer says are followed. */
  readonly follows?: readonly string[];
  readonly confirmed?: SessionListBase;
}

export const isListCall = (event: ServiceOrderEvent): event is ServiceCall =>
  "program" in event && event.kind !== "heartbeat" && event.kind !== "mail";

export function checked(options: ServiceOrderOptions): ServiceOrderOptions {
  const { seed, count, steps } = options;
  if (
    ![seed, count, steps].every(Number.isSafeInteger) ||
    seed < 0 ||
    seed > 0xffff_ffff ||
    Math.min(count, steps) < 1
  )
    throw new RangeError("seed must be uint32; count and steps must be positive safe integers");
  return options;
}

/** @internal Each order begins with a list that a heartbeat has confirmed. */
export const opening: readonly ServiceOrderEvent[] = [
  { kind: "list", program: 0 },
  { kind: "list", program: 0 },
  { kind: "checkpoint", id: 1 },
  { kind: "add-topic", program: 0, topic: B },
  { kind: "heartbeat", program: 0 },
];
export const text = (value: unknown) =>
  JSON.stringify(value, (_, item) => (typeof item === "bigint" ? item.toString() : item), 2);

export async function askService(
  caller: ServiceCaller,
  event: ServiceCall
): Promise<ServiceAnswer> {
  const { program, saved } = caller;
  if (event.kind === "heartbeat") {
    const { mail } = await program.beat();
    if (mail?.state !== "known")
      return { gives: false, absent: false, waits: true, isFull: mail?.gaps_full === true };
    const isOwn =
      saved?.log_id === mail.log_id &&
      saved.list_seq === mail.list_seq &&
      saved.write === mail.list_write;
    if (saved !== undefined && saved.log_id !== mail.log_id) {
      caller.nullBase = true;
      caller.start = true;
      caller.whole = false;
    }
    return {
      gives: mail.list_seq !== null,
      absent: mail.list_seq === null,
      waits: false,
      ...(isOwn && mail.list_read && !mail.gaps ? { confirmed: saved } : {}),
    };
  }
  if (event.kind === "mail") {
    const answer = await program.mail();
    if (!("code" in answer)) {
      const isFull = answer.gaps_full === true;
      return { gives: !isFull, absent: false, waits: isFull, isFull };
    }
    const waits = answer.code === "unavailable";
    return {
      gives: false,
      absent: answer.code === "no_list",
      waits,
      isFull: waits && answer.gaps_full === true,
    };
  }
  const whole = event.kind === "list" && caller.whole;
  const added = event.kind === "add-topic" ? [event.topic] : [];
  const add = whole ? (saved?.topics ?? [A]) : added;
  const answer = await program.list({
    start: caller.start || whole,
    base: caller.nullBase ? null : (saved ?? null),
    whole,
    new_session: caller.fresh,
    add,
    remove: event.kind === "remove-topic" ? [event.topic] : [],
  });
  const absent = "status" in answer && answer.status === "no_list";
  if (absent) caller.whole = true;
  if (!("list" in answer))
    return { gives: false, absent, waits: "code" in answer && answer.code === "unavailable" };
  caller.saved = answer.list;
  caller.whole = false;
  caller.nullBase = false;
  if (answer.status === "stored") {
    caller.start = false;
    caller.fresh = false;
  }
  const isStored = answer.status === "stored";
  const { topics } = answer.list;
  return {
    gives: true,
    absent,
    waits: false,
    isStored,
    follows: isStored ? add.filter((topic) => topics.includes(topic)) : [],
  };
}

export function random(seed: number) {
  const bits = scatteredBits(seed);
  return (length: number) => bits() % length;
}

export function choose(
  state: GeneratorState,
  pick: (length: number) => number,
  id: number
): ServiceOrderEvent {
  const { last } = state;
  if ((last?.kind === "heartbeat" || last?.kind === "mail") && pick(4) === 0) return last;
  const kinds = [
    "list",
    "add-topic",
    "remove-topic",
    "heartbeat",
    "mail",
    "stored-message",
    "grow-log",
    "deny-topic",
    "allow-topic",
    "checkpoint",
    "restore",
    "pass-time",
  ];
  if (state.programs === 1) kinds.push("second-program");
  if (state.mode === "fanout-events") kinds.push("fanout-held", "fanout-reads");
  const kind = kinds[pick(kinds.length)];
  const program = pick(state.programs);
  const topic = [A, B, C][pick(3)] as string;
  if (kind === "list" || kind === "heartbeat" || kind === "mail") return { kind, program };
  if (kind === "add-topic" || kind === "remove-topic") return { kind, program, topic };
  if (kind === "deny-topic" || kind === "allow-topic") return { kind, topic };
  if (kind === "second-program" || kind === "fanout-held" || kind === "fanout-reads")
    return { kind };
  if (kind === "stored-message" || kind === "checkpoint") return { kind, id };
  if (kind === "pass-time")
    return { kind, ms: [59_999, 60_000, 6 * HOUR, 66 * HOUR][pick(4)] as number };
  if (kind === "grow-log")
    return {
      kind,
      by: [1, 2, 8, Number(state.behind > 0n ? state.behind : 1n)][pick(4)] as number,
    };
  const available: Store[] =
    state.mode === "public"
      ? ["log", "records", "mailboxes"]
      : ["log", "records", "mailboxes", "fanout"];
  const mask = pick((1 << available.length) - 1) + 1;
  const stores = available.filter((_, index) => (mask & (1 << index)) !== 0);
  const fresh = stores.filter((store) => store === "mailboxes" || pick(2) === 1);
  return {
    kind: "restore",
    checkpoint: state.checkpoints[pick(state.checkpoints.length)] as number,
    stores,
    fresh,
    id,
  };
}

/** @internal The order with every event left out that the failure does not need. */
export async function reduceEvents(
  events: readonly ServiceOrderEvent[],
  fails: (events: readonly ServiceOrderEvent[]) => Promise<boolean>
) {
  let reduced = [...events];
  let width = Math.max(1, Math.floor(reduced.length / 2));
  while (width >= 1) {
    let removed = false;
    for (let at = 0; at < reduced.length; at += width) {
      const candidate = [...reduced.slice(0, at), ...reduced.slice(at + width)];
      if (await fails(candidate)) {
        reduced = candidate;
        removed = true;
        break;
      }
    }
    if (!removed) width = Math.floor(width / 2);
  }
  return reduced;
}
