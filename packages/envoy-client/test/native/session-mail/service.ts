import {
  type CanonicalScope,
  isNativeSessionId,
  type SessionHandledElsewhere,
  type SessionMailPageGap,
  type SessionReplaced,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { Fanout } from "./fanout";
import type { GapWords } from "./gaps";
import { bringLate, type GivenAgainAnswer, giveAgain } from "./given-again";
import { Handovers } from "./handovers";
import { Ledger } from "./ledger";
import { growLog } from "./log";
import type { StoredMessage } from "./mailbox";
import { type Situation, situate } from "./predecessors";
import { restore, type StoreIds } from "./restore";
import { stateText } from "./state-text";
import { Transport } from "./transport";
import type {
  Clock,
  CopyEntry,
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
  readonly #handovers: Handovers;

  constructor(
    readonly clock: Clock,
    state?: ServiceState
  ) {
    this.#state =
      state === undefined
        ? {
            log: {
              id: "log-1",
              last: 0n,
              returns: [],
              writes: [],
              lists: new Map(),
              entries: [],
            },
            records: {
              id: "records-1",
              sessions: new Map(),
              lists: new Map(),
              names: new Map(),
              looks: new Map(),
            },
            mailboxes: { id: "mailbox-1", last: 0n, entries: new Map() },
            fanout: {
              id: "fanout-1",
              began: { log_id: "log-1", log_seq: 0n },
              place: { log_id: "log-1", log_seq: 0n },
              rows: new Map(),
              behind: new Map(),
            },
            settings: {
              isAway: false,
              canWritePresence: true,
              canNoteGaps: true,
              canReadMoves: true,
              isFanoutHeld: false,
              pageSize: 100,
            },
            connections: {},
            presences: new Map(),
            asked: [],
            output: [],
            pending: [],
            faults: {},
            liveFaults: {},
            notices: [],
            topicRules: new Map(),
            cameBy: new Map(),
            movedUnder: new Map(),
            oldTopics: new Map(),
            back: new Set(),
            replacedWords: new Map(),
            emptyLooks: new Map(),
            holds: {},
            serial: 0,
            connectionSerial: 0,
            noticeSerial: 0,
            order: 0,
            writeSerial: 0,
            gapSerial: 0,
          }
        : structuredClone(state);
    this.#ledger = new Ledger(this.#state, clock, () => this.#fanout.read());
    this.#transport = new Transport(this.#ledger);
    this.#handovers = new Handovers(this.#ledger);
    this.#fanout = new Fanout(this.#ledger, (session, entry) => {
      for (const frame of this.#fanout.frames(session, entry))
        this.#transport.queue({
          kind: "delivery",
          at: frame.at,
          frame,
          order: this.#state.order++,
        });
    });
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
    const { log, records, mailboxes, fanout } = this.#state;
    return structuredClone({ log, records, mailboxes, fanout });
  }

  restore(stores: Partial<Moment>, ids: StoreIds = {}, through = 0n): void {
    restore(this.#state, stores, ids, through, this.clock.now());
    this.#fanout.restored();
    this.#fanout.read();
  }

  growLog(through: bigint): void {
    if (through < this.#state.log.last) throw new Error("the log only grows without a restore");
    if (through > this.#state.log.last) growLog(this.#state, this.clock.now(), through);
    this.#fanout.read();
  }

  /** @internal A held fan-out reads no new log entry; release reads the queued entries in order. With a session it is behind for
   * that one alone. */
  holdFanout(isHeld: boolean, session?: string): void {
    if (session !== undefined) {
      this.#fanout.hold(session, isHeld);
      return;
    }
    this.settings.isFanoutHeld = isHeld;
    this.#fanout.read();
  }

  /** @internal What another session finds when it names this one in `replaces`. A replaced session that is `live` has woken. */
  predecessor(session: string, situation: Situation, rights: CanonicalScope): void {
    situate(this.#ledger, this.#handovers, { session, situation, rights });
  }

  /** @internal The word for this name in `replaced`, whatever the stores say. Without one they say it again. */
  sayReplaced(session: string, word?: SessionReplaced): void {
    if (word === undefined) this.#state.replacedWords.delete(session);
    else this.#state.replacedWords.set(session, word);
  }

  /** @internal The word with which each page brings this copy. */
  sayElsewhere(session: string, seq: bigint, word: SessionHandledElsewhere): void {
    this.#copy(session, seq).elsewhere = word;
  }

  /** @internal So many older names are no longer counted, which the next list says. */
  leaveOut(session: string, left_out: number, left_out_since: number): void {
    const { names } = this.#state.records;
    names.set(session, { sessions: names.get(session)?.sessions ?? [], left_out, left_out_since });
  }

  moveBack(session: string): void {
    this.#handovers.moveBack(session);
  }

  topic(topic: string, rule?: TopicRule): void {
    if (rule === undefined) this.#state.topicRules.delete(topic);
    else this.#state.topicRules.set(topic, structuredClone(rule));
  }

  /** @internal The end of the stay on this path. A loss that fan-out can tell by now is noted in the session's record. */
  endStay(session: string): void {
    this.#ledger.settle(session);
  }

  /** @internal The move's mailbox and handovers are outside the read-service model. */
  move(session: string, place: bigint, topics: readonly string[] = []): void {
    this.#state.back.delete(session);
    this.#state.cameBy.set(session, place);
    this.#state.movedUnder.set(session, this.#state.log.id);
    this.#state.oldTopics.set(session, [...topics]);
    const record = this.#ledger.record(session);
    record.place_set_for = place;
    record.first_list_open = true;
  }

  hold(seq: bigint, retry_after_ms?: number): void {
    const key = `${this.#state.mailboxes.id}/${seq}`;
    if (retry_after_ms === undefined) delete this.#state.holds[key];
    else this.#state.holds[key] = retry_after_ms;
  }

  store(session: string, message: StoredMessage) {
    return this.#fanout.store(session, message)?.seq;
  }

  copyAgain(session: string, id: string): bigint {
    const copy = this.#fanout.copyAgain(session, id);
    if (copy === undefined) throw new Error("no list to copy by");
    return copy.seq;
  }

  storeGap(
    session: string,
    options: { readonly last_lost_log_seq?: bigint; readonly reason?: string } = {}
  ): void {
    this.#fanout.gap(session, { reason: "list_lost", ...options });
  }

  #copy(session: string, seq: bigint): CopyEntry {
    const entry = this.#state.mailboxes.entries.get(session)?.find((entry) => entry.seq === seq);
    if (entry?.type !== "copy") throw new Error("no such copy");
    return entry;
  }

  loseCopy(session: string, seq: bigint): void {
    this.#copy(session, seq).lost = true;
  }

  findCopy(session: string, seq: bigint): void {
    this.#copy(session, seq).lost = false;
  }

  hide(session: string, seq: bigint, isHidden: boolean): void {
    this.#copy(session, seq).hidden = isHidden;
  }

  /** @internal An operator gives the handled copies of this mailbox again, of messages from `since` on. */
  giveAgain(session: string, since?: number): GivenAgainAnswer {
    return giveAgain(this.#ledger, session, since);
  }

  /** @internal A server brings a copy late, and the answer is its `given_at`. */
  bringLate(session: string, seq: bigint): number {
    return bringLate(this.#ledger, session, seq);
  }

  noteGap(session: string, words: GapWords = {}): SessionMailPageGap {
    return this.#ledger.note(session, words);
  }

  entries(session: string, from = 0): Entry[] {
    return structuredClone((this.#state.mailboxes.entries.get(session) ?? []).slice(from));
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
}
