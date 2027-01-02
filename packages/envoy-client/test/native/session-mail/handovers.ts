import type { SessionList, SessionPlace, SessionReplaced } from "@legion/contracts/envoy-native";
import { type GapWords, hasRoom } from "./gaps";
import { GONE_MS, ledTo, wayOf } from "./handover-view";
import type { Ledger } from "./ledger";
import type { SessionRecord, StoredList } from "./types";
import type { Look } from "./view";

const MOST_NAMES = 1_000;
const MOST_ASKERS = 17;
const TAKEN = { status: "taken" };
const LATER = { status: "later" };
const UNKNOWN = { status: "unknown" };

type Reached = NonNullable<SessionRecord["former_handled"]>;

/** @internal A number of another log is no higher and no lower, so it counts as above. */
const isAbove = (one: Reached | undefined, last: Reached | undefined): one is Reached =>
  one !== undefined && !(one.log_id === last?.log_id && one.log_seq <= last.log_seq);

/** @internal Writes who gets the mail of a replaced session, and tells each session that had asked for it. */
export class Handovers {
  constructor(readonly ledger: Ledger) {}

  #endOf(session: string): string | undefined {
    return wayOf(this.ledger.state, session, this.ledger.clock.now()).end;
  }

  isLive(session: string): boolean {
    const now = this.ledger.clock.now();
    return [...(this.ledger.state.presences.get(session)?.values() ?? [])].some(
      ({ at }) => now - at < GONE_MS
    );
  }

  #areOnePerson(one: string, other: string): boolean {
    const [a, b] = [one, other].map((session) => this.ledger.current(session)?.scope.on_behalf_of);
    return a !== undefined && a === b;
  }

  /** @internal Adds the named sessions and those behind them. Of more than 1,000 the oldest are counted and not kept. */
  name(session: string, named: readonly string[]): void {
    const { names } = this.ledger.state.records;
    const own = names.get(session) ?? { sessions: [], left_out: 0 };
    const now = this.ledger.clock.now();
    const all = new Set(own.sessions.map((one) => one.session));
    const added = named
      .flatMap((one) => [one, ...(names.get(one)?.sessions ?? []).map((behind) => behind.session)])
      .filter((one) => one !== session && !all.has(one));
    const sessions = [
      ...[...new Set(added)].map((one) => ({ session: one, since: now })),
      ...own.sessions,
    ];
    const left = sessions.splice(MOST_NAMES);
    names.set(session, {
      ...own,
      sessions,
      ...(left.length === 0
        ? {}
        : {
            left_out: own.left_out + left.length,
            left_out_since: Math.max(own.left_out_since ?? 0, ...left.map(({ since }) => since)),
          }),
    });
  }

  /** @internal The answer for each name. One whose mail leads to another of the same names hears what that one hears. */
  replace(asker: string, named: readonly string[]): Map<string, SessionReplaced> {
    const answers = new Map<string, SessionReplaced>();
    const answer = (name: string): SessionReplaced => {
      const end = this.#endOf(name);
      const given =
        answers.get(name) ??
        this.ledger.state.replacedWords.get(name) ??
        (end !== undefined && named.includes(end) && this.#areOnePerson(name, asker)
          ? answer(end)
          : this.#judge(asker, name, end));
      answers.set(name, given);
      return given;
    };
    for (const name of named) answer(name);
    return answers;
  }

  #judge(asker: string, name: string, end: string | undefined): SessionReplaced {
    const { state, clock } = this.ledger;
    if (end === asker) return TAKEN;
    if (name === asker || state.back.has(name) || !this.#areOnePerson(name, asker)) return UNKNOWN;
    if (end !== undefined) return { status: "held", by: end };
    const { looks } = state.records;
    const look = looks.get(name) ?? { since: clock.now(), askers: [] };
    if (this.isLive(name) || look.askers.some((other) => other !== asker)) {
      const askers = [...new Set([...look.askers, asker])];
      if (askers.length > MOST_ASKERS) return UNKNOWN;
      looks.set(name, { ...look, askers });
      return LATER;
    }
    return this.#take(name, asker) ? TAKEN : { status: "try_again", retry_after_ms: 1_000 };
  }

  #take(session: string, reader: string): boolean {
    const { looks } = this.ledger.state.records;
    const look = looks.get(session);
    const now = this.ledger.clock.now();
    const words = (loser: string): GapWords =>
      look === undefined || this.#areOnePerson(loser, session)
        ? { kind: "went_to", session, to: reader, since: now }
        : { since: look.since };
    const losers = this.#waiting(session).filter((loser) => loser !== reader);
    if (!this.#haveRoom(losers, session) || !this.ledger.handOver(session, reader)) return false;
    for (const loser of losers) this.ledger.note(loser, words(loser));
    this.name(reader, [session]);
    looks.delete(session);
    return true;
  }

  /** @internal Who reads for each session in the open look. */
  #waiting(session: string): string[] {
    const { askers = [], former } = this.ledger.state.records.looks.get(session) ?? {};
    return [
      ...new Set(
        [...askers, ...(former === undefined ? [] : [former.reader])].map(
          (asker) => this.#endOf(asker) ?? asker
        )
      ),
    ];
  }

  #haveRoom(readers: readonly string[], session: string): boolean {
    const mailbox_id = this.ledger.state.mailboxes.id;
    return readers.every((reader) =>
      hasRoom(this.ledger.view(reader).record, { kind: "went_to", session, mailbox_id })
    );
  }

  /** @internal The session's mail is with another one, and its record has no room to say so once it wakes. */
  isWakeFull(session: string): boolean {
    return (
      this.ledger.current(session)?.handover !== undefined && !this.#haveRoom([session], session)
    );
  }

  /** @internal The pass over the open looks, which the stand-in makes at each call and not once a minute. */
  look(): void {
    const { state, clock } = this.ledger;
    for (const [session, look] of state.records.looks) {
      if (this.ledger.current(session) === undefined) {
        const waiting = this.#waiting(session);
        if (!this.#haveRoom(waiting, session)) continue;
        for (const reader of waiting) this.ledger.note(reader, { since: look.since });
        state.records.looks.delete(session);
      } else if (!this.isLive(session)) {
        const { former } = look;
        const isFormersTurn = clock.now() - (former?.leftAt ?? 0) >= GONE_MS;
        const reader = this.#waiting(session).find(
          (one) =>
            (isFormersTurn || look.askers.some((asker) => (this.#endOf(asker) ?? asker) === one)) &&
            this.isLive(one) &&
            !state.back.has(one) &&
            this.#areOnePerson(one, session)
        );
        if (reader !== undefined) this.#take(session, reader);
      }
    }
  }

  /** @internal The list of a session. Over a handover it takes the session's mail back: the session hears where its mail went, and
   * the former reader waits for its turn. */
  signIn(
    session: string,
    list: SessionList,
    prior: Parameters<Ledger["write"]>[2]
  ): StoredList | undefined {
    const handover = this.ledger.current(session)?.handover;
    if (handover === undefined) return this.ledger.write(session, list, prior);
    const to = this.#endOf(session) ?? handover.to;
    if (this.isWakeFull(session)) return undefined;
    const written = this.ledger.write(session, list, prior);
    if (written === undefined) return undefined;
    const { looks } = this.ledger.state.records;
    this.ledger.note(session, { kind: "went_to", to, since: handover.since });
    const record = this.ledger.record(session);
    record.woke = true;
    const former_handled = this.#handledBy(to);
    if (isAbove(former_handled, record.place) && isAbove(former_handled, record.former_handled))
      record.former_handled = former_handled;
    delete record.given_again;
    looks.set(session, {
      since: this.ledger.clock.now(),
      askers: looks.get(session)?.askers ?? [],
      former: { reader: to },
    });
    return written;
  }

  #handledBy(reader: string): SessionRecord["former_handled"] {
    const { handled, place } = this.ledger.record(reader);
    const { id } = this.ledger.state.log;
    return [handled, place]
      .flatMap((at) => (at?.log_id === id && at.log_seq > 0n ? [at] : []))
      .map(({ log_id, log_seq }) => ({ log_id, log_seq }))
      .sort((one, next) => Number(next.log_seq - one.log_seq))[0];
  }

  /** @internal The program of the session has ended its presence. */
  leave(session: string): void {
    const { looks } = this.ledger.state.records;
    const look = looks.get(session);
    if (look?.former !== undefined)
      looks.set(session, {
        ...look,
        former: { ...look.former, leftAt: this.ledger.clock.now() },
      });
  }

  /** @internal The newest move of the session leads back to the old path. Each one that reads its mail or waits for it hears so. */
  moveBack(session: string): void {
    const { state, clock } = this.ledger;
    const { names, looks } = state.records;
    const reader = this.#endOf(session);
    const now = clock.now();
    const own = reader === undefined ? undefined : names.get(reader);
    if (reader !== undefined && own !== undefined)
      names.set(reader, {
        ...own,
        sessions: own.sessions.map((name) =>
          name.session === session ||
          wayOf(state, name.session, now).handovers.some(({ handover }) => handover?.to === session)
            ? { ...name, isBack: true }
            : name
        ),
      });
    const readers = new Set([reader ?? session, ...this.#waiting(session)]);
    readers.delete(session);
    for (const one of readers) this.ledger.note(one, { kind: "went_back", session, since: now });
    looks.delete(session);
    state.back.add(session);
  }

  /** @internal Settles each mailbox that the session reads for others. False where one of them cannot be settled now. */
  settle(
    reader: string,
    {
      ended,
      places,
    }: Pick<Look, "ended"> & { readonly places?: ReadonlyMap<string, SessionPlace> } = {}
  ): boolean {
    const { state, clock } = this.ledger;
    this.#lookAgain(reader);
    return ledTo(state, reader, clock.now()).every((session) => {
      const others_place = places?.get(session);
      const isSettled = this.ledger.settle(session, {
        ended,
        ...(others_place === undefined ? {} : { confirmed: { others_place } }),
      });
      const record = this.ledger.record(session);
      record.gaps = record.gaps.filter(({ kind, to }) => kind !== "went_to" || to !== reader);
      return isSettled;
    });
  }

  /** @internal A name whose mail leads nowhere, and for which no look is open, shows a handover that all stores have lost, or one
   * that could not be judged when it was named. */
  #lookAgain(reader: string): void {
    const { state, clock } = this.ledger;
    const { names, looks } = state.records;
    const own = this.ledger.current(reader);
    if (own === undefined || own.handover !== undefined) return;
    for (const { session, isBack } of names.get(reader)?.sessions ?? [])
      if (
        isBack !== true &&
        !looks.has(session) &&
        !state.replacedWords.has(session) &&
        !state.back.has(session) &&
        this.#endOf(session) === undefined &&
        this.#areOnePerson(session, reader)
      )
        looks.set(session, { since: clock.now(), askers: [reader] });
  }
}
