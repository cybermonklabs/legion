import {
  type CanonicalScope,
  isNativeSessionId,
  type SessionMailPageGap,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { Fanout } from "./fanout";
import { Ledger } from "./ledger";
import type { StoredMessage } from "./mailbox";
import { stateText } from "./state-text";
import { emptyState, restoreStores } from "./stores";
import { Transport } from "./transport";
import type {
  Clock,
  Delivery,
  Entry,
  Fault,
  Frame,
  LiveFault,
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
    this.#state = state === undefined ? emptyState() : structuredClone(state);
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
    restoreStores(this.#state, this.clock.now(), stores, ids, through ?? 0n);
  }

  /** @internal The session has moved, and `place` is the number of that move. The mail of the other side is not modelled. */
  move(session: string, place: bigint): void {
    this.#state.cameBy.set(session, place);
  }

  growLog(through: bigint): void {
    if (through < this.#state.log.last) throw new Error("the log only grows without a restore");
    if (through > this.#state.log.last) this.#ledger.append(through);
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
