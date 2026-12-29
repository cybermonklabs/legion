import {
  type CanonicalScope,
  isNativeSessionId,
  type SessionMailPageGap,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { Fanout } from "./fanout";
import { Ledger } from "./ledger";
import { growLog } from "./log";
import type { StoredMessage } from "./mailbox";
import { RETAIN_MS } from "./recovery-view";
import { stateText } from "./state-text";
import { Transport } from "./transport";
import type {
  Clock,
  Delivery,
  Entry,
  Fault,
  Frame,
  LiveFault,
  MailboxStore,
  Moment,
  ServiceState,
  TopicRule,
  Verb,
} from "./types";

export class SessionService {
  readonly #state: ServiceState;
  readonly #ledger: Ledger;
  readonly #transport: Transport;
  readonly #fanout: Fanout;

  constructor(
    readonly clock: Clock,
    state?: ServiceState
  ) {
    this.#state =
      state === undefined
        ? {
            fanoutPlace: { log_id: "log-1", log_seq: 0n },
            log: { id: "log-1", last: 0n, lists: new Map(), messages: new Map() },
            records: { id: "records-1", sessions: new Map(), lists: new Map() },
            mailboxes: { id: "mailbox-1", last: 0n, entries: new Map() },
            settings: { isAway: false, canWritePresence: true, canNoteGaps: true, pageSize: 100 },
            connections: {},
            presences: new Map(),
            asked: [],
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
    this.#transport = new Transport(this.#ledger);
    this.#fanout = new Fanout(this.#ledger);
  }

  get settings() {
    return this.#state.settings;
  }
  get asked() {
    return this.#state.asked;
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
      liveAt: 0,
    };
    if (hear !== undefined) this.#transport.listeners.set(name, hear);
    return name;
  }

  disconnect(name: string): void {
    const connection = this.#state.connections[name];
    if (connection === undefined) throw new Error("unknown connection");
    connection.up = false;
    this.#transport.listeners.delete(name);
  }

  send(connection: string, request: Frame): void {
    this.#transport.send(connection, request);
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
    if (through > this.#state.log.last) growLog(this.#state, this.clock.now(), through);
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
    this.#sendLive(session, entry);
    return entry.seq;
  }

  copyAgain(session: string, id: string): void {
    const message = this.#state.log.messages.get(id);
    if (message === undefined) throw new Error("no message in the log");
    const entry = this.#fanout.copy(session, message);
    if (entry === undefined) throw new Error("no list to copy by");
    this.#sendLive(session, entry);
  }

  storeGap(session: string, options: { readonly last_lost_log_seq?: bigint } = {}): void {
    this.#sendLive(session, this.#fanout.gap(session, options.last_lost_log_seq));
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
    return stateText(this.#state, this.clock.now());
  }

  #sendLive(session: string, entry: Entry): void {
    for (const frame of this.#fanout.frames(session, entry))
      this.#transport.queue({
        kind: "delivery",
        at: frame.at,
        frame,
        order: this.#state.order++,
      });
  }
}
