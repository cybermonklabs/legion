import { SESSION_MAIL_PAGE_MAX_GAPS } from "@legion/contracts/envoy-native";
import { bench, Program } from "./bench";
import {
  askService,
  isListCall,
  type Mode,
  type ServiceAnswer,
  type ServiceCaller,
  type ServiceOrderEvent,
  type ServiceOrderFinding,
  type ServiceOrderResult,
  type ServiceRestore,
} from "./service-order-events";
import { GapCauses, type GapCredits } from "./service-order-gaps";
import { badPredecessor, ConfirmedLists, type ToldLosses } from "./service-order-lists";
import { OwedMail } from "./service-order-mail";
import { type PendingNumbers, PendingWrites } from "./service-order-pending";
import {
  counted,
  gapsIn,
  isBaseLost,
  lastWrite,
  type Reader,
  readAnew,
  readOn,
  wentIn,
} from "./service-order-reader";
import type { Moment } from "./types";

const NOTHING: ServiceAnswer = { gives: false, absent: false, waits: false };

interface Checkpoint {
  readonly moment: Moment;
  readonly reader: Reader;
  readonly told: ToldLosses;
  readonly pending: PendingNumbers;
  readonly used: GapCredits;
}

/** @internal One order as it is played: the service, its callers, and what each statement remembers. */
export class Order {
  readonly bench = bench();
  readonly callers: ServiceCaller[] = [];
  readonly checkpoints = new Map<number, Checkpoint>();
  readonly lists = new ConfirmedLists();
  readonly mail = new OwedMail();
  readonly pending = new PendingWrites();
  readonly gaps = new GapCauses();
  moment = this.bench.service.moment();
  reader: Reader = { read: { log_id: "log-1", log_seq: 0n } };
  held = false;
  readonly denied = new Set<string>();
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
      moment,
      reader,
      told: this.lists.told,
      pending: this.pending.numbers,
      used: this.gaps.used,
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
    this.pending.restored(event, saved.pending);
    this.gaps.restored(event, saved.used, this.moment, this.bench.service.moment());
    this.reader = readAnew(
      stores.includes("fanout") ? saved.reader : this.reader,
      this.bench.service.moment(),
      fresh.includes("fanout"),
      this.bench.clock.now()
    );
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
        this.denied.add(event.topic);
        break;
      case "allow-topic":
        service.topic(event.topic);
        this.denied.delete(event.topic);
        break;
      default:
        if (this.mode !== "fanout-events") return undefined;
        this.held = event.kind === "fanout-held";
        service.holdFanout(this.held);
    }
    return NOTHING;
  }

  /** @internal The `base` that this event's request carries. Only a `list` has one. */
  baseOf(event: ServiceOrderEvent) {
    if (!isListCall(event)) return undefined;
    const caller = this.callers[event.program];
    return caller?.nullBase ? undefined : caller?.saved;
  }

  async step(event: ServiceOrderEvent): Promise<ServiceOrderResult> {
    const { moment: before } = this;
    const { read } = this.reader;
    const floor = read.log_id === before.log.id ? read.log_seq : 0n;
    const caller = "program" in event ? this.callers[event.program] : undefined;
    const base = this.baseOf(event);
    const isWhole = event.kind === "list" && caller?.whole === true;
    const given = caller?.program.lastNone.last_write;
    const isStarting = caller?.fresh === true;
    const at = this.bench.clock.now();
    const shown = this.lists.shown(before, this.reader, at);
    const lostBase = isBaseLost(before, base, at) ? base : undefined;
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
    const list = event.kind === "restore" ? undefined : wentIn(before, after);
    if (list !== undefined && (list.log_seq <= floor || before.log.last < floor))
      find("write-floor", `list ${list.log_seq} went into ${after.log.id}, read through ${floor}`);
    if (isWhole && answer.isStored && given !== lastWrite(before, now))
      find("last-write", `a whole list went in that names ${given} as the session's last entry`);
    const isBeat = event.kind === "heartbeat";
    const follows = isBeat ? counted(after, now)?.list.topics : answer.follows;
    const closed = follows?.filter((topic) => this.denied.has(topic)) ?? [];
    if (closed.length > 0 && answer.gives)
      find("closed-topic", `${closed.join(", ")} is said to be followed`);
    const isTakingOff = isBeat && closed.length > 0;
    const known = gapsIn(before, now);
    const isFull = answer.isFull === true || (isBeat && known.size === SESSION_MAIL_PAGE_MAX_GAPS);
    const isWaitingForList = answer.waits && !isFull && !isTakingOff;
    const told =
      event.kind === "restore" ? [] : [...gapsIn(after, now)].filter(([n]) => !known.has(n));
    if (
      event.kind !== "restore" &&
      this.lists.answered(before, after, answer, shown, lostBase, now)
    )
      find("confirmed-loss", "a confirmed list was lost, and no gap and no answer says so");
    if (event.kind !== "restore") {
      const { reader } = this;
      const look = { before, after, reader, now, base, isWhole, isStarting };
      const gapFault = this.gaps.observe(look);
      if (gapFault !== undefined) find("repeated-gap", gapFault);
      if (answer.isStored) this.gaps.listStored();
      const pending = this.pending.observe({
        event,
        before,
        after,
        reader,
        now,
        answer,
        isWaitingForList,
        lostBase,
      });
      if (pending !== undefined) find("pending-floor", pending);
      if (answer.gives) this.gaps.listGiven(look);
      const predecessor = badPredecessor(before, after);
      if (predecessor !== undefined) find("write-before", predecessor);
    }
    if (this.pending.denies(event, answer, isWaitingForList, list !== undefined))
      find("pending-absent", "no list is said to be there while one goes back into the log");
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
      this.lists.read(after, this.reader, copiedTo, now);
      this.reader = readOn(this.reader, after);
    }
    if (answer.confirmed !== undefined) this.lists.confirm(answer.confirmed);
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
