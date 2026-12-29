import type {
  SessionList,
  SessionMailGap,
  SessionMailPageGap,
  SessionPlace,
} from "@legion/contracts/envoy-native";
import { asOne, type Loss, noteGap, noteLostList } from "./gaps";
import { growLog, readLog } from "./log";
import { expired, freshRecord, gone, RETAIN_MS, unknownLoss } from "./recovery-view";
import type {
  Clock,
  Entry,
  Message,
  Presence,
  ServiceState,
  SessionRecord,
  StoredList,
} from "./types";
import { type Look, listInForce, serviceView } from "./view";

export class Ledger {
  constructor(
    readonly state: ServiceState,
    readonly clock: Clock,
    readonly onMessage: (session: string, message: Message) => void
  ) {}

  readLog(): void {
    readLog(this.state, this.onMessage);
  }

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

  base(session: string, base: { readonly log_id: string; readonly list_seq: bigint } | null) {
    const { log } = this.state;
    if (base === null || base.log_id !== log.id) return null;
    const { floor } = this.view(session);
    return base.list_seq > (floor > log.last ? floor : log.last) + 1_000_000n ? null : base;
  }

  note(
    session: string,
    { kind = "lost", ...loss }: Partial<Loss> & { readonly kind?: string } = {}
  ): SessionMailPageGap {
    return noteGap(this.record(session), this.#named(session, loss, kind));
  }

  /** @internal What one call finds at once for one mailbox is one gap. */
  noteFound(
    session: string,
    [first, ...others]: readonly Loss[],
    ended?: readonly SessionMailGap[]
  ): void {
    if (first !== undefined)
      noteGap(this.record(session), this.#named(session, asOne(first, ...others)), ended);
  }

  noteLostList(
    session: string,
    found: readonly Loss[] = [],
    ended?: readonly SessionMailGap[]
  ): void {
    noteLostList(
      this.record(session),
      this.#named(session, asOne(unknownLoss(this.clock.now()), ...found)),
      ended
    );
  }

  #named(session: string, loss: Partial<Loss>, kind = "lost"): SessionMailPageGap {
    const known =
      loss.open_start === true ? unknownLoss(this.clock.now()) : { since: this.clock.now() };
    return { kind, session, mailbox_id: this.state.mailboxes.id, ...known, ...loss };
  }

  /** @internal The log takes a write only once it has reached every number known for the session, and only while it holds
   * the list in force. Where it lacks that list, the list goes back in with its gap, and the writer has to try again. */
  write(
    session: string,
    list: SessionList,
    prior: Pick<StoredList, "context" | "scope" | "waiting">,
    ended = false
  ): StoredList | undefined {
    const { log, records } = this.state;
    const { current, isOutOfPlace, isLogShort, toldList, canNote } = this.view(session);
    if (isLogShort) return undefined;
    if (current !== undefined && isOutOfPlace) {
      if (toldList === undefined) {
        if (!canNote) return undefined;
        this.noteLostList(session);
      }
      this.#putBack(session, current);
      return undefined;
    }
    const entry: StoredList = {
      ...prior,
      list: {
        ...list,
        log_id: log.id,
        list_seq: growLog(this.state, this.clock.now()),
        leaves_out: list.topics.flatMap((topic) => {
          const rule = this.state.topicRules.get(topic);
          return rule !== undefined && "leaves_out" in rule
            ? [{ topic, what: rule.leaves_out }]
            : [];
        }),
      },
      ...this.#newEntry(current),
      writtenLog: log.id,
      writtenRecords: records.id,
      ended,
      writtenAt: this.clock.now(),
    };
    log.lists.set(session, structuredClone(entry));
    records.lists.set(session, structuredClone(entry));
    log.entries.push({ kind: "list", session, entry: structuredClone(entry) });
    this.readLog();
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

  /** @internal Writes what the view found, in the session's record at once and in the log where it can take it. False where a
   * gap cannot be noted. */
  settle(session: string, look: Look = {}): boolean {
    this.#expire(session);
    const now = this.clock.now();
    const { log, records, mailboxes, fanout } = this.state;
    const view = serviceView(this.state, session, now, look);
    if (!view.canSettle) return false;
    const { record, current, isOutOfPlace, losses, untold } = view;
    records.sessions.set(session, record);
    if (view.isListLost) this.noteLostList(session, losses, look.ended);
    else this.noteFound(session, losses, look.ended);
    record.whole_wanted = view.wanted;
    record.told_list = view.toldList;
    record.mailbox_id = mailboxes.id;
    record.log_id = log.id;
    record.records_id = records.id;
    record.fanout_id = fanout.id;
    record.writtenAt = now;
    record.told.push(...untold.map(({ seq }) => seq));
    if (current === undefined) return true;
    record.context = current.context;
    if (view.isRepairDue) {
      this.#putBack(session, isOutOfPlace ? current : { ...current, ...this.#newEntry(current) });
      return true;
    }
    const saved = records.lists.get(session);
    if (saved !== undefined) saved.writtenAt = now;
    if (isOutOfPlace) return true;
    const entry = {
      ...current,
      writtenLog: log.id,
      writtenRecords: records.id,
      writtenAt: now,
    };
    log.lists.set(session, structuredClone(entry));
    if (saved === undefined || !view.isLogShort) records.lists.set(session, structuredClone(entry));
    this.readLog();
    return true;
  }

  #newEntry(on?: StoredList): Pick<StoredList, "count" | "write_id"> {
    return {
      count: (on?.count ?? 0n) + 1n,
      write_id: (++this.state.writeSerial).toString(16).padStart(32, "0"),
    };
  }

  #putBack(session: string, current: StoredList): void {
    const { log, records } = this.state;
    delete this.record(session).told_list;
    const entry: StoredList = {
      ...current,
      list: { ...current.list, log_id: log.id, list_seq: growLog(this.state, this.clock.now()) },
      writtenLog: log.id,
      writtenRecords: records.id,
      writtenAt: this.clock.now(),
    };
    log.lists.set(session, structuredClone(entry));
    records.lists.set(session, structuredClone(entry));
    log.entries.push({ kind: "list", session, entry: structuredClone(entry) });
    this.readLog();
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
