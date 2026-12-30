import type {
  SessionCallRefusal,
  SessionList,
  SessionListBase,
  SessionMailPageGap,
  SessionPlace,
} from "@legion/contracts/envoy-native";
import { asOne, type Loss, noteGap, noteRefusal, TRY_AGAIN } from "./gaps";
import { expired, freshRecord, gone, RETAIN_MS, unknownLoss } from "./recovery-view";
import type { Clock, Entry, Presence, ServiceState, SessionRecord, StoredList } from "./types";
import { type Look, listInForce, serviceView } from "./view";

export interface Settled {
  readonly base: SessionListBase | null;
  readonly isFar: boolean;
  readonly isRepaired: boolean;
  /** @internal The gap for the list of the base, as the record holds it now. */
  readonly gap?: SessionMailPageGap;
}

export class Ledger {
  constructor(
    readonly state: ServiceState,
    readonly clock: Clock
  ) {}

  view(session: string) {
    return serviceView(this.state, session, this.clock.now());
  }

  fresh(session: string): SessionRecord {
    return freshRecord(this.state, session, this.clock.now(), this.current(session));
  }

  record(session: string): SessionRecord {
    let record = this.state.records.sessions.get(session);
    if (record === undefined) {
      record = this.fresh(session);
      this.state.records.sessions.set(session, record);
    }
    return record;
  }

  presences(session: string): Map<string, Presence> {
    let own = this.state.presences.get(session);
    if (own === undefined) {
      own = new Map();
      this.state.presences.set(session, own);
    }
    return own;
  }

  entries(session: string): Entry[] {
    let own = this.state.mailboxes.entries.get(session);
    if (own === undefined) {
      own = [];
      this.state.mailboxes.entries.set(session, own);
    }
    return own;
  }

  newest(session: string): Entry | undefined {
    const ceiling = this.state.settings.seesUpTo;
    const entries = this.state.mailboxes.entries.get(session) ?? [];
    for (let i = entries.length - 1; i >= 0; i -= 1) {
      const entry = entries[i];
      if (entry !== undefined && (ceiling === undefined || entry.seq <= ceiling)) return entry;
    }
    return undefined;
  }

  expired(entry: Entry): boolean {
    return expired(entry, this.clock.now());
  }

  gone(entry: Entry): boolean {
    return gone(entry, this.clock.now());
  }

  refused(session: string, seq: bigint): boolean {
    return (
      this.state.records.sessions.get(session)?.refused.some((copy) => copy.seq === seq) ?? false
    );
  }

  current(session: string): StoredList | undefined {
    return listInForce(this.state, session, this.clock.now()).current;
  }

  append(through = this.state.log.last + 1n, write?: string): bigint {
    const { log } = this.state;
    log.last = through;
    log.entries.push({
      seq: through,
      at: this.clock.now(),
      ...(write === undefined ? {} : { write }),
    });
    return through;
  }

  note(
    session: string,
    { kind = "lost", ...loss }: Partial<Loss> & { readonly kind?: string } = {},
    ofList = false
  ): SessionMailPageGap {
    const known =
      loss.open_start === true ? unknownLoss(this.clock.now()) : { since: this.clock.now() };
    const gap = { kind, session, mailbox_id: this.state.mailboxes.id, ...known, ...loss };
    return noteGap(this.state, this.record(session), gap, ofList);
  }

  /** @internal What one call finds at once for one mailbox is one gap. */
  noteFound(
    session: string,
    [first, ...others]: readonly Loss[],
    ofList = false
  ): SessionMailPageGap | undefined {
    return first === undefined ? undefined : this.note(session, asOne(first, ...others), ofList);
  }

  /** @internal The log takes a write only once it has reached every number known for the session, and only while it holds
   * the list in force. Where it lacks that list, the list goes back in with its gap, and the writer has to try again. */
  write(
    session: string,
    list: Pick<SessionList, "list_id" | "topics" | "taken_off">,
    prior: Pick<StoredList, "context" | "scope" | "waiting" | "came_back">,
    ended = false
  ): StoredList | SessionCallRefusal {
    const { records, log, cameBy } = this.state;
    const { current, isOutOfPlace, isLogShort, toldList } = this.view(session);
    if (isLogShort) return TRY_AGAIN;
    if (current !== undefined && isOutOfPlace) {
      if (toldList === undefined) {
        const refusal = noteRefusal(this.state, this.record(session).gaps);
        if (refusal !== undefined) return refusal;
        this.note(session, unknownLoss(this.clock.now()), true);
      }
      this.#putBack(session, current);
      return TRY_AGAIN;
    }
    const { came_back, context, scope, waiting } = prior;
    const { list_id, topics, taken_off } = list;
    const write = (++this.state.writeSerial).toString(16).padStart(32, "0");
    const came_by = cameBy.get(session);
    const entry: StoredList = {
      context,
      scope,
      waiting,
      ...(came_back === undefined ? {} : { came_back }),
      list: {
        log_id: log.id,
        list_seq: this.append(undefined, write),
        write,
        list_id,
        topics,
        leaves_out: topics.flatMap((topic) => {
          const rule = this.state.topicRules.get(topic);
          return rule !== undefined && "leaves_out" in rule
            ? [{ topic, what: rule.leaves_out }]
            : [];
        }),
        taken_off,
        ...(came_by === undefined ? {} : { came_by }),
      },
      count: (current?.count ?? 0n) + 1n,
      writtenLog: log.id,
      writtenRecords: records.id,
      ended,
      writtenAt: this.clock.now(),
    };
    log.lists.set(session, structuredClone(entry));
    records.lists.set(session, structuredClone(entry));
    return entry;
  }

  #expire(session: string): void {
    const { log, records } = this.state;
    for (const store of [log.lists, records.lists, records.sessions]) {
      const value = store.get(session);
      if (value !== undefined && this.clock.now() - value.writtenAt >= RETAIN_MS)
        store.delete(session);
    }
  }

  /** @internal Writes what the view found, in the session's record at once and in the log where it can take it. The base is
   * judged once the list in force stands, and before that only where its number holds the log's next writes above it. */
  settle(session: string, { base = null, ended }: Look = {}): Settled | SessionCallRefusal {
    this.#expire(session);
    const isOfLog = base?.log_id === this.state.log.id;
    const first = this.#settleOnce(session, { base: isOfLog ? base : null, ended });
    if ("code" in first || base === null || first.isFar) return first;
    return isOfLog && !first.isRepaired ? first : this.#settleOnce(session, { base });
  }

  #settleOnce(session: string, look: Look): Settled | SessionCallRefusal {
    const now = this.clock.now();
    const { log, records, mailboxes } = this.state;
    const view = serviceView(this.state, session, now, look);
    if (view.refusal !== undefined) return view.refusal;
    const { record, current, isOutOfPlace, losses, listLosses, untold, base, isFar } = view;
    records.sessions.set(session, record);
    const found = this.noteFound(session, [...listLosses, ...losses], listLosses.length > 0);
    record.whole_wanted = view.wanted;
    record.told_list = view.toldList;
    record.mailbox_id = mailboxes.id;
    record.log_id = log.id;
    record.records_id = records.id;
    record.writtenAt = now;
    record.told.push(...untold.map(({ seq }) => seq));
    const settled = {
      base,
      isFar,
      isRepaired: false,
      ...(view.baseLoss === undefined || found === undefined ? {} : { gap: found }),
    };
    if (current === undefined) return settled;
    record.context = current.context;
    if (view.isRepairDue) {
      this.#putBack(session, current);
      return { ...settled, isRepaired: true };
    }
    if (isOutOfPlace) {
      const saved = records.lists.get(session);
      if (saved !== undefined) saved.writtenAt = now;
      return settled;
    }
    const entry = {
      ...current,
      writtenLog: log.id,
      writtenRecords: records.id,
      writtenAt: now,
    };
    log.lists.set(session, structuredClone(entry));
    records.lists.set(session, structuredClone(entry));
    return settled;
  }

  #putBack(session: string, current: StoredList): void {
    const { log, records } = this.state;
    delete this.record(session).told_list;
    const list_seq = this.append(undefined, current.list.write);
    const entry: StoredList = {
      ...current,
      list: { ...current.list, log_id: log.id, list_seq },
      writtenLog: log.id,
      writtenRecords: records.id,
      writtenAt: this.clock.now(),
    };
    log.lists.set(session, structuredClone(entry));
    records.lists.set(session, structuredClone(entry));
  }

  place(session: string): SessionPlace {
    return (
      this.state.records.sessions.get(session)?.place ?? {
        seq: 0n,
        log_seq: 0n,
        log_id: this.state.log.id,
      }
    );
  }
}
