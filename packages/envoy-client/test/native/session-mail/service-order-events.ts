import type { SessionList } from "@legion/contracts/envoy-native";
import { A, B, C, type Program, SESSION } from "./bench";
import type { Moment, StoredList } from "./types";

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
}
export interface ServiceOrderFinding {
  check: "write-floor" | "confirmed-loss" | "message-loss" | "execution";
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
  readonly confirmed?: bigint;
}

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
    if (mail?.state !== "known") return { gives: false, absent: false };
    const isOwn = saved?.log_id === mail.log_id && saved.list_seq === mail.list_seq;
    if (saved !== undefined && saved.log_id !== mail.log_id) {
      caller.nullBase = true;
      caller.start = true;
      caller.whole = false;
    }
    return {
      gives: mail.list_seq !== null,
      absent: mail.list_seq === null,
      ...(isOwn && mail.list_read ? { confirmed: saved.list_seq } : {}),
    };
  }
  if (event.kind === "mail") {
    const answer = await program.mail();
    return { gives: !("code" in answer), absent: "code" in answer && answer.code === "no_list" };
  }
  const whole = event.kind === "list" && caller.whole;
  const added = event.kind === "add-topic" ? [event.topic] : [];
  const answer = await program.list({
    start: caller.start || whole,
    base: caller.nullBase ? null : (saved ?? null),
    whole,
    new_session: caller.fresh,
    add: whole ? (saved?.topics ?? [A]) : added,
    remove: event.kind === "remove-topic" ? [event.topic] : [],
  });
  const absent = "status" in answer && answer.status === "no_list";
  if (absent) caller.whole = true;
  if (!("list" in answer)) return { gives: false, absent };
  caller.saved = answer.list;
  caller.whole = false;
  caller.nullBase = false;
  if (answer.status === "stored") {
    caller.start = false;
    caller.fresh = false;
  }
  return { gives: true, absent };
}

export function random(seed: number) {
  let state = seed >>> 0;
  return (length: number) => {
    state = (state + 0x6d2b79f5) >>> 0;
    let value = Math.imul(state ^ (state >>> 15), state | 1);
    value ^= value + Math.imul(value ^ (value >>> 7), value | 61);
    return ((value ^ (value >>> 14)) >>> 0) % length;
  };
}

export function choose(
  state: GeneratorState,
  pick: (length: number) => number,
  id: number
): ServiceOrderEvent {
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
  if (kind === "pass-time") return { kind, ms: [59_999, 60_000, 21_600_000][pick(3)] as number };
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

/** @internal A list that a heartbeat confirmed, with every entry that was written on it. */
export interface Watch {
  writes: Set<string>;
  renewed: boolean;
  pending?: { log_seq: bigint; copiedTo: bigint };
}
export const lists = ({ log, records }: Moment) =>
  [log.lists.get(SESSION), records.lists.get(SESSION)].filter((entry) => entry !== undefined);
export const survives = (moment: Moment, watch: Watch) =>
  lists(moment).some((entry) => watch.writes.has(entry.write_id));
export const gaps = ({ records }: Moment) =>
  new Set((records.sessions.get(SESSION)?.gaps ?? []).map((gap) => text(gap)));

export function newest({ log, records }: Moment): StoredList | undefined {
  const logged = log.lists.get(SESSION);
  const copy = records.lists.get(SESSION);
  if (logged === undefined || copy === undefined) return logged ?? copy;
  return copy.writtenRecords !== records.id || logged.count > copy.count ? logged : copy;
}

export function inherit(watches: readonly Watch[], before: Moment, after: Moment): void {
  for (const read of after.log.entries) {
    if (read.kind !== "list" || read.entry.log_seq <= before.log.last) continue;
    const { write_before, write_id } = read.entry;
    for (const { writes } of watches)
      if (write_before !== undefined && writes.has(write_before)) writes.add(write_id);
  }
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
