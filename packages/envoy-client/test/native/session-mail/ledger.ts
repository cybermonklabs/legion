import type {
  SessionCallRefusal,
  SessionList,
  SessionMailPageGap,
  SessionPlace,
} from "@legion/contracts/envoy-native";
import { asOne, hasRoom, type Loss, noteGap, noteLostList } from "./gaps";
import { growLog } from "./log";
import { expired, freshRecord, gone, newestSeen, RETAIN_MS, unknownLoss } from "./recovery-view";
import type { Clock, Entry, Presence, ServiceState, SessionRecord, StoredList } from "./types";
import { isSameEntry, type Look, listInForce, type ServiceView, serviceView } from "./view";

export class Ledger {
  constructor(
    readonly state: ServiceState,
    readonly clock: Clock,
    /** @internal Fan-out reads on once something was written. */
    readonly onWrite: () => void
  ) {}

  view(session: string, look?: Look): ServiceView {
    return serviceView(this.state, session, this.clock.now(), look);
  }

  /** @internal Fan-out has its place in the present log. No `list` is answered before that. */
  isPlaced(): boolean {
    return this.state.fanout.place.log_id === this.state.log.id;
  }
  gapsFull(session: string): boolean {
    return !hasRoom(this.view(session).record, this.state.mailboxes.id);
  }

  unavailable(session: string): SessionCallRefusal {
    return {
      code: "unavailable",
      retry_after_ms: 1_000,
      ...(this.gapsFull(session) ? { gaps_full: true } : {}),
    };
  }

  record(session: string): SessionRecord {
    let record = this.state.records.sessions.get(session);
    if (record === undefined) {
      record = freshRecord(this.state, session, this.clock.now(), this.current(session));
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
    const { mailboxes, settings } = this.state;
    return newestSeen(mailboxes.entries.get(session) ?? [], settings.seesUpTo);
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

  note(
    session: string,
    { kind = "lost", ...loss }: Partial<Loss> & { readonly kind?: string } = {}
  ): SessionMailPageGap {
    return noteGap(this.record(session), this.#named(session, loss, kind), () => this.gapId());
  }

  /** @internal What one call finds at once for one mailbox is one gap. */
  noteFound(session: string, [first, ...others]: readonly Loss[]): SessionMailPageGap | undefined {
    if (first !== undefined)
      return noteGap(this.record(session), this.#named(session, asOne(first, ...others)), () =>
        this.gapId()
      );
    return undefined;
  }

  noteLostList(
    session: string,
    [first = unknownLoss(this.clock.now()), ...others]: readonly Loss[] = []
  ): SessionMailPageGap {
    return noteLostList(this.record(session), this.#named(session, asOne(first, ...others)), () =>
      this.gapId()
    );
  }

  gapId(): string {
    return (++this.state.gapSerial).toString(16).padStart(32, "0");
  }

  #named(session: string, loss: Partial<Loss>, kind = "lost"): SessionMailPageGap {
    const known =
      loss.open_start === true ? unknownLoss(this.clock.now()) : { since: this.clock.now() };
    return {
      gap_id: this.gapId(),
      kind,
      session,
      mailbox_id: this.state.mailboxes.id,
      ...known,
      ...loss,
    };
  }

  /** @internal The log takes a write only once it has reached every number known for the session, and only while it holds
   * the list in force. A refused write shows that it lacks that list: it goes back in with its gap, and the writer has to try
   * again. */
  write(
    session: string,
    list: SessionList,
    prior: Pick<StoredList, "context" | "scope" | "waiting" | "came_back">,
    ended = false
  ): StoredList | undefined {
    const { log } = this.state;
    const { current, isOutOfPlace, isLogClosed, canNote } = this.view(session);
    if (isLogClosed) return undefined;
    if (current !== undefined && isOutOfPlace) {
      if (!canNote) return undefined;
      this.noteLostList(session);
      this.#putBack(session, current);
      return undefined;
    }
    const log_seq = growLog(this.state, this.clock.now());
    const writing = this.#newEntry(current ?? log.lists.get(session));
    const entry: StoredList = {
      ...prior,
      log_seq,
      list: {
        ...list,
        ...(this.state.cameBy.has(session) ? { came_by: this.state.cameBy.get(session) } : {}),
        log_id: log.id,
        list_seq: log_seq,
        write: writing.write_id,
        leaves_out: list.topics.flatMap((topic) => {
          const rule = this.state.topicRules.get(topic);
          return rule !== undefined && "leaves_out" in rule
            ? [{ topic, what: rule.leaves_out }]
            : [];
        }),
      },
      ...writing,
      ...this.#writtenNow(),
      since: this.state.writeSerial,
      ended,
    };
    this.#append(session, entry);
    return entry;
  }

  #append(session: string, entry: StoredList): void {
    const { log, records } = this.state;
    log.lists.set(session, structuredClone(entry));
    records.lists.set(session, structuredClone(entry));
    log.entries.push({
      kind: "list",
      session,
      entry: structuredClone(entry),
      storedAt: this.clock.now(),
    });
    this.onWrite();
  }

  #expire(session: string): void {
    const { log, records } = this.state;
    for (const store of [log.lists, records.lists, records.sessions]) {
      const value = store.get(session);
      if (value !== undefined && this.clock.now() - value.writtenAt >= RETAIN_MS)
        store.delete(session);
    }
  }

  /** @internal Writes what the view found, in the session's record at once and in the log where it can take it, and renews what
   * stands. False where a gap cannot be noted. */
  settle(session: string, look?: Look): boolean {
    if (this.discover(session, look) === false) return false;
    this.refresh(session);
    return true;
  }

  /** @internal `settle` for a call that may still be refused: it renews nothing unless a loss was noted, and writes nothing at all
   * where the call is not admitted. */
  discover(
    session: string,
    look: Look = {},
    admits = (_view: ServiceView) => true
  ): false | { readonly gap?: SessionMailPageGap } {
    this.#expire(session);
    const { log, records, mailboxes, fanout } = this.state;
    const view = this.view(session, look);
    if (!view.canSettle || !admits(view)) return false;
    const { record, current, losses, untold } = view;
    records.sessions.set(session, record);
    const gap = view.isListLost
      ? this.noteLostList(session, losses)
      : this.noteFound(session, losses);
    record.whole_wanted = view.wanted;
    record.write_back = view.writeBack;
    record.mailbox_id = mailboxes.id;
    record.log_id = log.id;
    record.records_id = records.id;
    record.fanout_id = fanout.id;
    record.told.push(...untold.map(({ seq }) => seq));
    if (view.isListLost || losses.length > 0) this.refresh(session);
    if (current === undefined) return { gap };
    record.context = current.context;
    if (view.isLacking && !view.isLogClosed) this.#putBack(session, current);
    else if (view.isRenewalDue) this.#renew(session, current);
    return { gap };
  }

  /** @internal The renewal for its age, which leaves every number as it is: the session's record, and the list where it stands. */
  refresh(session: string): void {
    const now = this.clock.now();
    const { log, records } = this.state;
    this.record(session).writtenAt = now;
    const { current, isOutOfPlace, isLacking, isLogClosed } = this.view(session);
    if (current === undefined || isOutOfPlace || isLacking) return;
    for (const read of log.entries)
      if (read.kind === "list" && read.session === session && isSameEntry(read.entry, current))
        read.entry.writtenAt = now;
    const entry = { ...current, ...this.#writtenNow() };
    log.lists.set(session, structuredClone(entry));
    const saved = records.lists.get(session);
    if (saved === undefined || saved.log_seq <= entry.log_seq || !isLogClosed)
      records.lists.set(session, structuredClone(entry));
    else saved.writtenAt = now;
    this.onWrite();
  }

  #newEntry(on?: StoredList): Pick<StoredList, "count" | "write_id" | "write_before"> {
    return {
      write_before: on?.write_id,
      count: (on?.count ?? 0n) + 1n,
      write_id: (++this.state.writeSerial).toString(16).padStart(32, "0"),
    };
  }

  /** @internal The same entry once more: it keeps its write id and its count, and its number is new. */
  #putBack(session: string, current: StoredList): void {
    delete this.record(session).write_back;
    const log_seq = growLog(this.state, this.clock.now());
    this.#append(session, {
      ...current,
      ...this.#writtenNow(),
      write_before: this.state.log.lists.get(session)?.write_id,
      log_seq,
      list: { ...current.list, log_id: this.state.log.id, list_seq: log_seq },
    });
  }

  /** @internal A new entry with the list as it stands, `list_seq` included. */
  #renew(session: string, current: StoredList): void {
    this.#append(session, {
      ...current,
      ...this.#newEntry(current),
      ...this.#writtenNow(),
      log_seq: growLog(this.state, this.clock.now()),
    });
  }

  #writtenNow(): Pick<StoredList, "writtenLog" | "writtenRecords" | "writtenAt"> {
    const { log, records } = this.state;
    return { writtenLog: log.id, writtenRecords: records.id, writtenAt: this.clock.now() };
  }

  place(session: string): SessionPlace {
    const none = { seq: 0n, log_seq: 0n, log_id: this.state.log.id };
    return this.state.records.sessions.get(session)?.place ?? none;
  }
}
