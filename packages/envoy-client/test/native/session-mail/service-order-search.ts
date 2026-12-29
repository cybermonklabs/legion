import { bench, Program, SESSION } from "./bench";
import {
  askService,
  checked,
  choose,
  type Mode,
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
  text,
} from "./service-order-events";
import {
  ConfirmedLists,
  gapsIn,
  type Reader,
  readOn,
  type ToldLosses,
} from "./service-order-lists";
import { OwedMail } from "./service-order-mail";
import { badPredecessor, GapCauses, type GapCredits } from "./service-order-gaps";
import { PendingWrites, type PendingFloor } from "./service-order-pending";
import type { Moment } from "./types";

const NOTHING: ServiceAnswer = { gives: false, absent: false, waits: false };
const KEEPS_WRITE_BACK = ["second-program", "checkpoint", "deny-topic", "allow-topic"];


class Order {
  readonly bench = bench();
  readonly callers: ServiceCaller[] = [];
  readonly checkpoints = new Map<
    number,
    { readonly moment: Moment; readonly reader: Reader; readonly told: ToldLosses;
      readonly pending?: PendingFloor; readonly used: GapCredits }
  >();
  readonly lists = new ConfirmedLists();
  readonly mail = new OwedMail();
  readonly pending = new PendingWrites();
  readonly gaps = new GapCauses();
  moment = this.bench.service.moment();
  reader: Reader = { read: { log_id: "log-1", log_seq: 0n } };
  held = false;
  isWritingBack = false;
  requests = 0;

  constructor(readonly mode: Mode) {
    if (mode !== "public" && mode !== "fanout-events")
      throw new RangeError("unknown service order mode");
    this.join(this.bench.program, true);
    this.save(0);
  }

  get behind() {
    const { read } = this.reader;
    return read.log_id === this.moment.log.id ? read.log_seq - this.moment.log.last : 0n;
  }

  join(program: Program, fresh: boolean) {
    program.id = () => (++this.requests).toString(16).padStart(32, "0");
    this.callers.push({ program, whole: false, start: true, fresh, nullBase: false });
  }

  save(id: number) {
    const { moment, reader } = this;
    this.checkpoints.set(id, {
      moment, reader, told: this.lists.told, pending: this.pending.floor, used: this.gaps.used,
    });
  }

  restore(event: ServiceRestore) {
    const { checkpoint, stores, fresh, id } = event;
    const saved = this.checkpoints.get(checkpoint);
    if (
      saved === undefined ||
      stores.length === 0 ||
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
    this.lists.restored(event, saved.told);
    this.pending.restore(event, saved.pending);
    this.gaps.restored(event, saved.used);
    if (stores.includes("fanout")) this.reader = saved.reader;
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
        this.save(event.id);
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

  /** @internal The call's `base` lies above every list that the service still has. */
  isNamed(event: ServiceOrderEvent) {
    if (!("program" in event) || event.kind === "heartbeat" || event.kind === "mail") return false;
    const caller = this.callers[event.program];
    const base = caller?.nullBase ? undefined : caller?.saved;
    const { log, records } = this.moment;
    return (
      base?.log_id === log.id &&
      [log, records].every(({ lists }) => {
        const list = lists.get(SESSION)?.list;
        return list?.log_id !== base.log_id || list.list_seq < base.list_seq;
      })
    );
  }

  async step(event: ServiceOrderEvent): Promise<ServiceOrderResult> {
    const { moment: before } = this;
    const { read } = this.reader;
    const floor = read.log_id === before.log.id ? read.log_seq : 0n;
    const caller = "program" in event ? this.callers[event.program] : undefined;
    const base = caller?.nullBase ? undefined : caller?.saved;
    const isWhole = event.kind === "list" && caller?.whole === true;
    const shown = this.lists.shown(before, this.reader);
    const isNamed = this.isNamed(event);
    const findings: ServiceOrderFinding[] = [];
    const find = (check: ServiceOrderFinding["check"], detail: string) =>
      findings.push({ check, detail });
    let answer: ServiceAnswer | undefined = NOTHING;
    try {
      answer = await this.play(event);
    } catch (error) {
      find("execution", String(error));
    }
    if (answer === undefined) return { findings: [], invalid: true };
    const after = this.bench.service.moment();
    const now = this.bench.clock.now();
    this.moment = after;
    const [prior, list] = [before, after].map(({ log }) => log.lists.get(SESSION));
    const isWritten =
      event.kind !== "restore" &&
      list !== undefined &&
      (prior?.write_id !== list.write_id || prior.log_seq !== list.log_seq);
    if (isWritten && (list.log_seq <= floor || before.log.last < floor))
      find("write-floor", `list ${list.log_seq} went into ${after.log.id}, read through ${floor}`);
    const known = gapsIn(before);
    const told = event.kind === "restore" ? [] : [...gapsIn(after)].filter(([n]) => !known.has(n));
    if (event.kind !== "restore" && this.lists.answered(before, after, answer, shown, isNamed, now))
      find("confirmed-loss", "a confirmed list was lost, and no gap and no answer says so");
    const gapFault = this.gaps.observe(event, before, after, this.reader, now, base, isWhole);
    if (gapFault !== undefined) find("repeated-gap", gapFault);
    if (event.kind !== "restore") {
      const pending = this.pending.observe(before, after, this.reader, answer, base);
      if (pending !== undefined) find("pending-floor", pending);
      const predecessor = badPredecessor(before, after);
      if (predecessor !== undefined) find("write-before", predecessor);
    }
    if (this.isWritingBack && answer.absent && event.kind !== "heartbeat")
      find("pending-absent", "no list is said to be there while one goes back into the log");
    if (isWritten || answer.gives || !("program" in event || KEEPS_WRITE_BACK.includes(event.kind)))
      this.isWritingBack = false;
    else if (answer.waits) this.isWritingBack = true;
    const copiedTo =
      event.kind === "restore" && event.stores.includes("mailboxes")
        ? (this.checkpoints.get(event.checkpoint)?.moment.mailboxes.last ?? 0n)
        : before.mailboxes.last;
    if (event.kind === "stored-message") this.mail.stored(after, this.reader, now);
    this.mail.settle(
      after,
      this.reader,
      this.held,
      told.map(([, gap]) => gap),
      now
    );
    if (answer.absent) this.mail.absent();
    const late = this.mail.copiedLate(after, copiedTo, this.reader);
    if (late !== undefined) find("later-list", late);
    if (answer.gives && this.mail.lost !== undefined)
      find("message-loss", `message ${this.mail.lost} has no copy, and no gap covers it`);
    if (!this.held) {
      this.lists.read(after, this.reader, copiedTo);
      this.reader = readOn(this.reader, after);
    }
    if (answer.confirmed !== undefined) this.lists.confirm(answer.confirmed, after, this.reader);
    return { findings, invalid: false };
  }

  /** @internal The events after which each open loss is told, or nothing in any store proves it. */
  ending(id: number): ServiceOrderEvent[] {
    if (!this.lists.isOpen(this.moment) && !this.mail.isOpen) return [];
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
  mode: Mode = "public",
  check?: ServiceOrderFinding["check"]
): Promise<ServiceOrderResult & { readonly undecided: boolean }> {
  const order = new Order(mode);
  for (const event of events) {
    const result = await order.step(event);
    const findings = check === undefined ? result.findings :
      result.findings.filter((finding) => finding.check === check);
    if (result.invalid || findings.length > 0) return { ...result, findings, undecided: false };
  }
  return { findings: [], invalid: false, undecided: order.lists.isOpen(order.moment) };
}

export async function reduceServiceOrder(
  events: readonly ServiceOrderEvent[],
  mode: Mode,
  check: ServiceOrderFinding["check"]
) {
  return reduceEvents(events, async (candidate) => {
    const result = await replayServiceOrder(candidate, mode, check);
    return !result.invalid && result.findings.some((finding) => finding.check === check);
  });
}

/** @internal Throws on the first order that breaks a statement, with its seed. An order is undecided where the log, the records and
 * fan-out's store have all lost a confirmed list under their own identities: nobody can tell that. */
export async function searchServiceOrders(
  options: ServiceOrderOptions
): Promise<{ readonly played: number; readonly undecided: number }> {
  const { seed, count, steps, mode } = checked(options);
  let undecided = 0;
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
        last: events.at(-1),
      };
      const event =
        index < steps ? (opening[index] ?? choose(state, pick, index + 2)) : ending[index - steps];
      if (event === undefined) break;
      events.push(event);
      const { invalid, findings } = await order.step(event);
      if (invalid) throw new Error(`impossible event: ${text(event)}`);
      const eligible = options.check === undefined ? findings :
        findings.filter(({ check }) => check === options.check);
      const first = eligible.find(({ check }) => check !== "execution") ?? eligible[0];
      if (first !== undefined) {
        const reduced = await reduceServiceOrder(events, mode, first.check);
        const failure = await replayServiceOrder(reduced, mode, first.check);
        throw new Error(
          `service order seed=${current} mode=${mode}\n${text(failure.findings)}\nevents=${text(events)}\nreduced=${text(reduced)}`
        );
      }
      if (index === steps - 1) ending = order.ending(steps + 2);
    }
    if (order.lists.isOpen(order.moment)) undecided += 1;
  }
  return { played: count, undecided };
}
