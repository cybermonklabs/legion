import { bench, Program, SESSION } from "./bench";
import {
  askService,
  checked,
  choose,
  gaps,
  inherit,
  lists,
  type Mode,
  newest,
  opening,
  random,
  reduceEvents,
  type ServiceAnswer,
  type ServiceCaller,
  type ServiceOrderEvent,
  type ServiceOrderFinding,
  type ServiceOrderOptions,
  type ServiceOrderResult,
  type ServiceRestore,
  survives,
  text,
  type Watch,
} from "./service-order-events";
import { OwedMail, type Place } from "./service-order-mail";
import type { Moment, StoredList } from "./types";

const NOTHING: ServiceAnswer = { gives: false, absent: false };

/**
 * One random order of calls, losses and waits against the service alone, judged by what was seen from outside. A list never goes in
 * at or below a number that fan-out has read, and no list that a heartbeat confirmed is lost without a gap or an answer that no list
 * is there. A loss that fan-out's row alone shows is owed before fan-out's first copy by the later list, and not sooner. A message
 * that was stored for the session has a copy, a gap covers it, or an answer said that no list is there.
 */
class Order {
  readonly bench = bench();
  readonly callers: ServiceCaller[] = [];
  readonly checkpoints = new Map<number, { moment: Moment; read: Place; row?: StoredList }>();
  moment = this.bench.service.moment();
  watches: Watch[] = [];
  readonly owed = new OwedMail();
  read: Place = { log_id: "log-1", log_seq: 0n };
  row?: StoredList;
  held = false;
  requests = 0;
  constructor(readonly mode: Mode) {
    if (mode !== "public" && mode !== "fanout-events")
      throw new RangeError("unknown service order mode");
    this.join(this.bench.program, true);
    this.checkpoints.set(0, { moment: this.moment, read: this.read });
  }
  get behind() {
    return this.read.log_id === this.moment.log.id ? this.read.log_seq - this.moment.log.last : 0n;
  }
  join(program: Program, fresh: boolean) {
    program.id = () => (++this.requests).toString(16).padStart(32, "0");
    this.callers.push({ program, whole: false, start: true, fresh, nullBase: false });
  }
  restore({ checkpoint, stores, fresh, id }: ServiceRestore) {
    const saved = this.checkpoints.get(checkpoint);
    if (
      saved === undefined ||
      stores.length === 0 ||
      stores.some((store) => !(store in saved.moment)) ||
      (stores.includes("mailboxes") && !fresh.includes("mailboxes"))
    )
      return false;
    const back = Object.fromEntries(stores.map((store) => [store, saved.moment[store]]));
    const ids = Object.fromEntries(
      stores.map((store) => [
        store,
        fresh.includes(store) ? `search-${store}-${id}` : this.moment[store].id,
      ])
    );
    this.bench.service.restore(back, ids, saved.moment.mailboxes.last);
    for (const watch of this.watches) {
      if (fresh.length > 0) watch.renewed = true;
      if (stores.includes("fanout")) watch.pending = undefined;
    }
    if (stores.includes("fanout")) {
      this.read = saved.read;
      this.row = saved.row;
    }
    return true;
  }
  async play(event: ServiceOrderEvent): Promise<ServiceAnswer | undefined> {
    const { service, clock, pass, store } = this.bench;
    if ("program" in event) {
      const caller = this.callers[event.program];
      return caller === undefined ? undefined : askService(caller, event);
    }
    switch (event.kind) {
      case "second-program":
        if (this.callers.length !== 1) return undefined;
        this.join(new Program(service, clock, "program-2"), false);
        break;
      case "checkpoint":
        this.checkpoints.set(event.id, { moment: this.moment, read: this.read, row: this.row });
        break;
      case "restore":
        return this.restore(event) ? NOTHING : undefined;
      case "grow-log":
        service.growLog(this.moment.log.last + BigInt(event.by));
        break;
      case "pass-time":
        await pass(event.ms);
        break;
      case "stored-message":
        store(event.id);
        break;
      case "deny-topic":
        service.topic(event.topic, { refused: "no_right" });
        break;
      case "allow-topic":
        service.topic(event.topic);
        break;
      default:
        if (this.mode !== "fanout-events") return undefined;
        this.held = event.kind === "fanout-held";
        service.holdFanout(this.held);
    }
    return NOTHING;
  }
  isShown(watch: Watch) {
    const { log, mailboxes } = this.moment;
    const current = newest(this.moment);
    const rowLost =
      this.row !== undefined &&
      watch.writes.has(this.row.write_id) &&
      this.row.list.log_id === log.id &&
      (current === undefined || this.row.log_seq > current.log_seq);
    const copied =
      watch.pending !== undefined &&
      (mailboxes.entries.get(SESSION) ?? []).some(
        (entry) =>
          entry.type === "copy" &&
          entry.seq > (watch.pending?.copiedTo ?? 0n) &&
          entry.log_seq > (watch.pending?.log_seq ?? 0n)
      );
    return watch.renewed || rowLost || copied;
  }
  isNamed(event: ServiceOrderEvent) {
    if (!("program" in event) || event.kind === "heartbeat" || event.kind === "mail") return false;
    const caller = this.callers[event.program];
    const base = caller?.nullBase ? undefined : caller?.saved;
    return (
      base?.log_id === this.moment.log.id &&
      lists(this.moment).every(
        ({ list }) => list.log_id !== base.log_id || list.list_seq < base.list_seq
      )
    );
  }
  readLog(copiedTo: bigint) {
    if (this.held) return;
    const { log } = this.moment;
    const from = this.read.log_id === log.id ? this.read.log_seq : -1n;
    const list = log.lists.get(SESSION);
    if (list !== undefined && list.log_seq > from) {
      for (const watch of this.watches) {
        if (watch.writes.has(list.write_id)) watch.pending = undefined;
        else if (this.row !== undefined && watch.writes.has(this.row.write_id))
          watch.pending = { log_seq: list.log_seq, copiedTo };
      }
      this.row = list;
    }
    this.read = { log_id: log.id, log_seq: from > log.last ? from : log.last };
  }
  async step(event: ServiceOrderEvent): Promise<ServiceOrderResult> {
    const before = this.moment;
    const floor = this.read.log_id === before.log.id ? this.read.log_seq : 0n;
    const shown = new Set(this.watches.filter((watch) => this.isShown(watch)));
    const named = this.isNamed(event);
    const findings: ServiceOrderFinding[] = [];
    let answer: ServiceAnswer | undefined = NOTHING;
    try {
      answer = await this.play(event);
    } catch (error) {
      findings.push({ check: "execution", detail: String(error) });
    }
    if (answer === undefined) return { findings: [], invalid: true };
    const after = this.bench.service.moment();
    this.moment = after;
    const prior = before.log.lists.get(SESSION);
    const list = after.log.lists.get(SESSION);
    if (
      event.kind !== "restore" &&
      list !== undefined &&
      (prior?.write_id !== list.write_id || prior?.log_seq !== list.log_seq)
    ) {
      if (list.log_seq <= floor || (after.log.last > before.log.last && before.log.last < floor))
        findings.push({
          check: "write-floor",
          detail: `list entry ${list.log_seq} went into ${after.log.id}, read through ${floor}`,
        });
      inherit(this.watches, before, after);
    }
    const known = gaps(before);
    const told = event.kind !== "restore" && [...gaps(after)].some((name) => !known.has(name));
    const lost = (watch: Watch) => !survives(after, watch);
    if (
      answer.gives &&
      !told &&
      this.watches.some((watch) => lost(watch) && (named || shown.has(watch)))
    )
      findings.push({
        check: "confirmed-loss",
        detail: "a confirmed list was lost without a gap or an absent-list answer",
      });
    this.watches = this.watches.filter(
      (watch) =>
        !((answer.absent || told) && (list === undefined || !watch.writes.has(list.write_id)))
    );
    if (told || answer.gives) for (const watch of this.watches) watch.renewed = false;
    if (answer.confirmed !== undefined && list?.list.list_seq === answer.confirmed) {
      this.watches = this.watches.filter(({ writes }) => !writes.has(list.write_id));
      this.watches.push({ writes: new Set([list.write_id]), renewed: false });
    }
    const copiedTo =
      event.kind === "restore" && event.stores.includes("mailboxes")
        ? this.checkpoints.get(event.checkpoint)?.moment.mailboxes.last
        : before.mailboxes.last;
    const now = this.bench.clock.now();
    if (event.kind === "stored-message") this.owed.stored(after, this, now);
    this.owed.settle(after, this, before, now);
    if (answer.absent) this.owed.absent();
    this.readLog(copiedTo ?? 0n);
    if (answer.gives && this.owed.lost !== undefined)
      findings.push({
        check: "message-loss",
        detail: `message ${this.owed.lost} has no copy, and no gap covers it`,
      });
    return { findings, invalid: false };
  }
  ending(id: number): ServiceOrderEvent[] {
    if (this.watches.every((watch) => survives(this.moment, watch))) return [];
    return [
      ...(this.held ? [{ kind: "fanout-reads" } as const] : []),
      ...(this.behind > 0n ? [{ kind: "grow-log", by: Number(this.behind) } as const] : []),
      { kind: "stored-message", id },
      { kind: "mail", program: 0 },
      { kind: "mail", program: 0 },
      ...this.callers.map((_, program) => ({ kind: "list", program }) as const),
    ];
  }
}

export async function replayServiceOrder(
  events: readonly ServiceOrderEvent[],
  mode: Mode = "public"
): Promise<ServiceOrderResult> {
  const order = new Order(mode);
  for (const event of events) {
    const result = await order.step(event);
    if (result.invalid || result.findings.length > 0) return result;
  }
  return { findings: [], invalid: false };
}
export async function reduceServiceOrder(
  events: readonly ServiceOrderEvent[],
  mode: Mode,
  check: ServiceOrderFinding["check"]
) {
  return reduceEvents(events, async (candidate) => {
    const result = await replayServiceOrder(candidate, mode);
    return !result.invalid && result.findings.some((finding) => finding.check === check);
  });
}
/** @internal Throws on the first order that breaks a statement, with its seed and its shortest form. */
export async function searchServiceOrders(options: ServiceOrderOptions): Promise<void> {
  const { seed, count, steps, mode } = checked(options);
  for (let offset = 0; offset < count; offset += 1) {
    const current = (seed + offset) >>> 0;
    const pick = random(current);
    const order = new Order(mode);
    const events: ServiceOrderEvent[] = [];
    let ending: ServiceOrderEvent[] = [];
    for (let index = 0; index < steps + ending.length; index += 1) {
      const state = {
        mode,
        programs: order.callers.length,
        behind: order.behind,
        checkpoints: [...order.checkpoints.keys()],
      };
      const event =
        index < steps ? (opening[index] ?? choose(state, pick, index + 2)) : ending[index - steps];
      if (event === undefined) break;
      events.push(event);
      const result = await order.step(event);
      if (result.invalid) throw new Error(`impossible event: ${text(event)}`);
      if (result.findings.length > 0) {
        const check =
          result.findings.find((finding) => finding.check !== "execution")?.check ?? "execution";
        const reduced = await reduceServiceOrder(events, mode, check);
        const failure = await replayServiceOrder(reduced, mode);
        throw new Error(
          `service order seed=${current} mode=${mode}\n${text(failure.findings)}\nevents=${text(events)}\nreduced=${text(reduced)}`
        );
      }
      if (index === steps - 1) ending = order.ending(steps + 2);
    }
  }
}
