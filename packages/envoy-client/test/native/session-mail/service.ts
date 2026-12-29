import {
  type CanonicalScope,
  isNativeSessionId,
  type SessionMailGap,
  type SessionMailPageGap,
  sessionServiceReplyPrefix,
  sessionServiceSubject,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { Callers } from "./callers";
import { Calls } from "./calls";
import { Fanout } from "./fanout";
import { Heard } from "./heard";
import { Ledger, RETAIN_MS } from "./ledger";
import type { StoredMessage } from "./mailbox";
import type {
  Call,
  Clock,
  Delivery,
  Fault,
  Frame,
  HostState,
  LiveFault,
  MailboxStore,
  Moment,
  Pending,
  ServiceState,
  TopicRule,
  Verb,
} from "./types";
import { requestIdOf } from "./wire";

const bytes = new TextEncoder();
const VERBS: readonly Verb[] = ["list", "mail", "receipt", "refuse", "heartbeat"];

export class SessionService {
  readonly #state: ServiceState;
  readonly #ledger: Ledger;
  readonly #calls: Calls;
  readonly #callers: Callers;
  readonly #listeners = new Map<string, (frame: Delivery) => void>();
  readonly #fanout: Fanout;
  readonly #heard: Heard;

  constructor(
    readonly clock: Clock,
    state?: ServiceState
  ) {
    this.#state =
      state === undefined
        ? {
            log: { id: "log-1", last: 0n, lists: new Map(), messages: new Map() },
            records: { id: "records-1", sessions: new Map(), lists: new Map() },
            mailboxes: { id: "mailbox-1", last: 0n, entries: new Map() },
            settings: { isAway: false, canWritePresence: true, canNoteGaps: true, pageSize: 100 },
            connections: {},
            programs: new Map(),
            presences: new Map(),
            hosts: new Map(),
            asked: [],
            broken: [],
            output: [],
            pending: [],
            faults: {},
            liveFaults: {},
            notices: [],
            topicRules: new Map(),
            holds: {},
            serial: 0,
            connectionSerial: 0,
            noticeSerial: 0,
            order: 0,
            writeSerial: 0,
          }
        : structuredClone(state);
    this.#ledger = new Ledger(this.#state, clock);
    this.#callers = new Callers(this.#ledger);
    this.#calls = new Calls(this.#ledger);
    for (const pending of this.#state.pending) this.#arm(pending);
    this.#fanout = new Fanout(this.#ledger);
    this.#heard = new Heard(this.#ledger, this.#callers);
  }

  get settings() {
    return this.#state.settings;
  }
  get asked() {
    return this.#state.asked;
  }
  get broken() {
    return this.#state.broken;
  }
  get notices() {
    return this.#state.notices;
  }

  connect(
    caller: { readonly session: string; readonly program: string; readonly rights: CanonicalScope },
    hear?: (frame: Delivery) => void
  ): string {
    if (!isNativeSessionId(caller.session)) throw new Error("invalid session id");
    const context = tokenAnswerContextId(caller.rights, caller.session);
    const name = `connection-${++this.#state.connectionSerial}`;
    this.#state.connections[name] = {
      ...structuredClone(caller),
      context,
      up: true,
      firstPage: false,
      openAtSignIn: [],
      reading: 0n,
      owed: 0n,
      overtaken: [],
      pageRest: false,
      outstanding: {},
      liveAt: 0,
    };
    if (hear !== undefined) this.#listeners.set(name, hear);
    return name;
  }

  disconnect(name: string): void {
    const connection = this.#state.connections[name];
    if (connection === undefined) throw new Error("unknown connection");
    connection.up = false;
    this.#listeners.delete(name);
  }

  send(connection: string, request: Frame): void {
    const caller = this.#state.connections[connection];
    if (caller === undefined) throw new Error("unknown connection");
    if (!caller.up) return;
    const verb = VERBS.find(
      (verb) => request.subject === sessionServiceSubject(verb, caller.session, caller.context)
    );
    if (verb === undefined) {
      this.#callers.break("subject", { connection, verb: "mail" });
      return;
    }
    if (request.reply !== undefined) this.#callers.break("reply_address", { connection, verb });
    const call: Call = {
      at: this.clock.now(),
      connection,
      verb,
      request: structuredClone(request),
      arrivals: [],
      answers: [],
    };
    this.#callers.asked(call);
    const index = this.#state.asked.push(call) - 1;
    const fault = this.#state.faults[verb]?.shift() ?? {};
    if (fault.request === "lost") return;
    const delay =
      typeof fault.request === "object" && "lateBy" in fault.request ? fault.request.lateBy : 0;
    this.#queue({
      kind: "request",
      call: index,
      fault,
      at: this.clock.now() + delay,
      order: this.#state.order++,
    });
    if (typeof fault.request === "object" && "twiceBy" in fault.request) {
      this.#queue({
        kind: "request",
        call: index,
        fault,
        at: this.clock.now() + fault.request.twiceBy,
        order: this.#state.order++,
      });
    }
  }

  plan(verb: Verb, ...faults: readonly Fault[]): void {
    this.#state.faults[verb] = [...(this.#state.faults[verb] ?? []), ...structuredClone(faults)];
  }

  planLive(connection: string, ...faults: readonly LiveFault[]): void {
    this.#state.liveFaults[connection] = [
      ...(this.#state.liveFaults[connection] ?? []),
      ...structuredClone(faults),
    ];
  }

  drain(): Delivery[] {
    return this.#state.output.splice(0);
  }

  moment(): Moment {
    const { log, records, mailboxes } = this.#state;
    return structuredClone({ log, records, mailboxes });
  }

  restore(
    stores: Partial<Moment>,
    ids: { readonly log?: string; readonly records?: string; readonly mailboxes?: string } = {},
    through?: bigint
  ): void {
    if (
      stores.mailboxes !== undefined &&
      (ids.mailboxes === undefined || ids.mailboxes === this.#state.mailboxes.id)
    )
      throw new Error("a mailbox restore needs a new id");
    if (stores.log !== undefined) {
      const before = this.#state.log.id;
      const nextId = ids.log ?? stores.log.id;
      this.#state.log = structuredClone(stores.log);
      this.#state.log.id = nextId;
      if (nextId !== before) {
        const at =
          this.#state.log.last === 0n
            ? this.clock.now() - RETAIN_MS
            : (this.#state.log.lastAt ?? this.clock.now() - RETAIN_MS);
        this.#state.log.recovery = { before, at };
      }
      if (this.#state.log.id !== stores.log.id) {
        for (const entry of this.#state.log.lists.values())
          entry.list = { ...entry.list, log_id: this.#state.log.id };
        for (const [id, message] of this.#state.log.messages)
          this.#state.log.messages.set(id, { ...message, log_id: this.#state.log.id });
      }
    }
    if (stores.records !== undefined) {
      this.#state.records = structuredClone(stores.records);
      this.#state.records.id = ids.records ?? stores.records.id;
    }
    if (stores.mailboxes !== undefined) {
      const before = this.#state.mailboxes.id;
      this.#state.mailboxes = structuredClone(stores.mailboxes);
      this.#state.mailboxes.id = ids.mailboxes ?? stores.mailboxes.id;
      const cap = through ?? 0n;
      this.#state.mailboxes.recovery = {
        before,
        through: cap,
        at: this.#mailboxTime(this.#state.mailboxes, cap),
      };
    }
  }

  growLog(through: bigint): void {
    if (through < this.#state.log.last) throw new Error("the log only grows without a restore");
    if (through > this.#state.log.last) this.#state.log.lastAt = this.clock.now();
    this.#state.log.last = through;
  }

  topic(topic: string, rule?: TopicRule): void {
    if (rule === undefined) this.#state.topicRules.delete(topic);
    else this.#state.topicRules.set(topic, structuredClone(rule));
  }

  hold(seq: bigint, retry_after_ms?: number): void {
    const key = `${this.#state.mailboxes.id}/${seq}`;
    if (retry_after_ms === undefined) delete this.#state.holds[key];
    else this.#state.holds[key] = retry_after_ms;
  }

  store(session: string, message: StoredMessage) {
    const entry = this.#fanout.store(session, message);
    if (entry === undefined) return undefined;
    for (const frame of this.#fanout.frames(session, entry))
      this.#queue({ kind: "delivery", at: frame.at, frame, order: this.#state.order++ });
    return entry.seq;
  }

  copyAgain(session: string, id: string): void {
    const message = this.#state.log.messages.get(id);
    if (message === undefined) throw new Error("no message in the log");
    const entry = this.#fanout.copy(session, message);
    if (entry === undefined) throw new Error("no list to copy by");
    for (const frame of this.#fanout.frames(session, entry))
      this.#queue({ kind: "delivery", at: frame.at, frame, order: this.#state.order++ });
  }

  storeGap(session: string, options: { readonly last_lost_log_seq?: bigint } = {}): void {
    const entry = this.#fanout.gap(session, options.last_lost_log_seq);
    for (const frame of this.#fanout.frames(session, entry))
      this.#queue({ kind: "delivery", at: frame.at, frame, order: this.#state.order++ });
  }

  loseCopy(session: string, seq: bigint): void {
    const entry = this.#state.mailboxes.entries.get(session)?.find((entry) => entry.seq === seq);
    if (entry?.type !== "copy") throw new Error("no copy to lose");
    entry.lost = true;
  }

  findCopy(session: string, seq: bigint): void {
    const entry = this.#state.mailboxes.entries.get(session)?.find((entry) => entry.seq === seq);
    if (entry?.type !== "copy") throw new Error("no copy to find");
    entry.lost = false;
  }

  noteGap(
    session: string,
    options: {
      readonly last_lost?: bigint;
      readonly since?: number;
      readonly kind?: string;
      readonly open_start?: true;
    } = {}
  ): SessionMailPageGap {
    return this.#ledger.note(session, options);
  }

  #mailboxTime(mailboxes: MailboxStore, through: bigint): number {
    let best = 0n;
    let at: number | undefined;
    for (const entries of mailboxes.entries.values()) {
      for (const entry of entries) {
        if (entry.seq <= through && entry.seq > best) {
          best = entry.seq;
          at = entry.type === "copy" ? entry.storedAt : entry.first_at;
        }
      }
    }
    return at ?? this.clock.now() - RETAIN_MS;
  }

  hostHas(session: string, id: string): void {
    const host = this.#host(session);
    if (!host.open.includes(id)) host.open.push(id);
  }

  hostPutOff(session: string, id: string): void {
    const host = this.#host(session);
    host.open = host.open.filter((open) => open !== id);
  }

  hostHandled(session: string, id: string): void {
    const host = this.#host(session);
    host.open = host.open.filter((open) => open !== id);
    if (!host.handled.includes(id)) host.handled.push(id);
  }

  hostSaved(session: string, gap: SessionMailGap): void {
    const host = this.#host(session);
    host.gaps.push(structuredClone(gap));
  }

  list(session: string) {
    const entry = this.#ledger.current(session);
    return entry === undefined || entry.ended ? undefined : structuredClone(entry.list);
  }

  place(session: string) {
    return structuredClone(this.#ledger.place(session));
  }
  handled(session: string) {
    return structuredClone(this.#state.records.sessions.get(session)?.handled);
  }
  gaps(session: string) {
    return structuredClone(this.#state.records.sessions.get(session)?.gaps ?? []);
  }
  presences(session: string) {
    return structuredClone(Object.fromEntries(this.#state.presences.get(session) ?? []));
  }

  left(session: string): bigint[] {
    const record = this.#state.records.sessions.get(session);
    return (this.#state.mailboxes.entries.get(session) ?? [])
      .filter(
        (entry) =>
          entry.type === "copy" &&
          !entry.lost &&
          !this.#ledger.expired(entry) &&
          entry.seq > (record?.place.seq ?? 0n) &&
          !record?.refused.some(({ seq }) => seq === entry.seq)
      )
      .map(({ seq }) => seq);
  }

  snapshot(): ServiceState {
    return structuredClone(this.#state);
  }
  clone(clock: Clock = this.clock): SessionService {
    return new SessionService(clock, this.#state);
  }

  text(): string {
    const {
      asked: _,
      broken: _b,
      notices: _n,
      output: _o,
      order: _i,
      pending,
      ...rest
    } = this.#state;
    const comparable = {
      now: this.clock.now(),
      ...rest,
      pending: pending.map((item) =>
        item.kind === "request"
          ? {
              connection: this.#state.asked[item.call]?.connection,
              kind: item.kind,
              at: item.at,
              request: this.#state.asked[item.call]?.request,
              refusal: this.#state.asked[item.call]?.refusal,
              fault: item.fault,
            }
          : {
              kind: item.kind,
              at: item.at,
              frame: item.frame,
              call:
                item.call === undefined
                  ? undefined
                  : {
                      index: item.call,
                      connection: this.#state.asked[item.call]?.connection,
                      request: this.#state.asked[item.call]?.request,
                      refusal: this.#state.asked[item.call]?.refusal,
                    },
            }
      ),
    };
    const canonical = (value: unknown): unknown => {
      if (typeof value === "bigint") return { bigint: value.toString() };
      if (value instanceof Uint8Array) return Array.from(value);
      if (value instanceof Map)
        return [...value]
          .map(([key, item]) => [key, canonical(item)])
          .sort((a, b) => (String(a[0]) < String(b[0]) ? -1 : String(a[0]) > String(b[0]) ? 1 : 0));
      if (Array.isArray(value)) return value.map(canonical);
      if (value !== null && typeof value === "object")
        return Object.fromEntries(
          Object.entries(value)
            .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))
            .map(([key, item]) => [key, canonical(item)])
        );
      return value;
    };
    return JSON.stringify(canonical(comparable));
  }

  #host(session: string): HostState {
    let host = this.#state.hosts.get(session);
    if (host === undefined) {
      host = { open: [], handled: [], gaps: [] };
      this.#state.hosts.set(session, host);
    }
    return host;
  }

  #queue(item: Pending): void {
    this.#state.pending.push(item);
    this.#arm(item);
  }

  #arm(item: Pending): void {
    this.clock.setTimer(Math.max(0, item.at - this.clock.now()), () => {
      const index = this.#state.pending.findIndex(({ order }) => order === item.order);
      if (index === -1) return;
      this.#state.pending.splice(index, 1);
      if (item.kind === "request") this.#arrive(item.call, item.fault);
      else {
        const connection = this.#state.connections[item.frame.connection];
        if (!connection?.up) return;
        const call = item.call === undefined ? undefined : this.#state.asked[item.call];
        call?.answers.push(item.frame);
        this.#heard.hear(item.frame, call);
        const listener = this.#listeners.get(item.frame.connection);
        if (listener === undefined) this.#state.output.push(item.frame);
        else listener(item.frame);
      }
    });
  }

  #arrive(index: number, fault: Fault): void {
    const call = this.#state.asked[index];
    if (call === undefined) throw new Error("unknown call");
    if (this.settings.isAway) return;
    call.arrivals.push(this.clock.now());
    const request_id = requestIdOf(call.request.body);
    if (request_id === undefined) return;
    const answerFault = typeof fault.answer === "object" ? fault.answer : undefined;
    let body: string;
    if (answerFault !== undefined && "tryAgain" in answerFault)
      body = this.#calls.refusal(call.verb, request_id, {
        code: "unavailable",
        retry_after_ms: answerFault.tryAgain,
      });
    else if (fault.answer === "bad_request")
      body = this.#calls.refusal(call.verb, request_id, { code: "bad_request" });
    else if (answerFault !== undefined && "unknownCode" in answerFault)
      body = JSON.stringify({ request_id, refusal: { code: answerFault.unknownCode } });
    else {
      body = this.#calls.serve(
        call,
        request_id,
        answerFault !== undefined && "mailUnknown" in answerFault
          ? answerFault.mailUnknown
          : undefined
      );
      if (answerFault !== undefined && "raw" in answerFault)
        body = answerFault.raw.replaceAll("$request_id", request_id);
    }
    if (fault.answer === "lost") return;
    const caller = this.#state.connections[call.connection];
    if (caller === undefined) throw new Error("unknown connection");
    const at =
      this.clock.now() +
      (answerFault !== undefined && "lateBy" in answerFault ? answerFault.lateBy : 0);
    const frame: Delivery = {
      kind: "answer",
      connection: call.connection,
      at,
      subject: `${sessionServiceReplyPrefix(caller.session, caller.context)}.${request_id}`,
      headers: [],
      body: bytes.encode(body),
    };
    this.#queue({ kind: "delivery", at, frame, call: index, order: this.#state.order++ });
  }
}
