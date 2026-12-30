import type {
  SessionHandled,
  SessionLiveCopy,
  SessionMailGap,
  SessionMailPage,
  SessionMailPageGap,
  SessionMailRequest,
  SessionMessageCopy,
  SessionPlace,
} from "@legion/contracts/envoy-native";

export const SESSION = "s";

const PAGE_MAX = 2;
const WAIT_MS = 3_000;
const WAIT_LONG_MS = 30 * 24 * 60 * 60_000;

interface Stored {
  readonly spot: SessionPlace;
  readonly copy?: SessionMessageCopy;
  isHidden: boolean;
}

/** What a receipt says, and the mailbox in which its numbers count. */
export interface Receipt {
  readonly store: string;
  readonly spot?: SessionPlace;
  readonly handled: SessionHandled | null;
  readonly gaps: readonly SessionMailGap[];
}

/** All fields of a gap's name, without `open_start`. */
export function gapName(gap: SessionMailGap): string {
  const { kind, session, mailbox_id, last_lost, since, to } = gap;
  return JSON.stringify([kind, session, mailbox_id, `${last_lost}`, since, to]);
}

/** Whether `next` replaces `old` as the last copy that the host handled, for a service or a library with `log`. */
export function isNewer(next: SessionHandled, old: SessionHandled | null, log: string): boolean {
  if (old === null) return true;
  return next.log_id === old.log_id ? next.log_seq > old.log_seq : next.log_id === log;
}

/**
 * The mailbox of one session with its record, and the log and the list from which fan-out copies. A copy made again
 * keeps the message's old place in the log.
 */
export class MailService {
  store = "m1";
  log = "l1";
  list = 1n;
  last = 0n;
  place = 0n;
  handled: SessionHandled | null = null;
  gaps: SessionMailPageGap[] = [];
  late?: SessionLiveCopy;
  #stored: Stored[] = [];
  readonly #logPlaces = new Map<string, bigint>();
  #lost: string[] = [];
  #ids = 0;
  #logSeq = 0n;
  #losses = 0;
  #isFallUntold = false;

  get visible(): readonly SessionMessageCopy[] {
    return this.#stored.flatMap(({ copy, isHidden }) =>
      copy === undefined || isHidden ? [] : [copy]
    );
  }

  stores(id = `x${++this.#ids}`, list_seq = this.list): SessionLiveCopy {
    const spot = this.#next(this.#logPlaces.get(id));
    this.#logPlaces.set(id, spot.log_seq);
    const copy: SessionMessageCopy = {
      ...spot,
      session: SESSION,
      message_id: id,
      before: spot.seq - 1n,
      list_seq,
      kind: "message",
      first_at: 0,
      publication_digest: "",
      publisher: "",
      mention_dedupe_keys: new Map(),
      origin_subject: "",
      origin_project: "",
      body: "",
    };
    this.#stored.push({ spot, copy, isHidden: false });
    return { mailbox_id: this.store, copy };
  }

  storesAgain(which: "first" | "last"): SessionLiveCopy | undefined {
    const ids = this.visible
      .map(({ message_id: id }) => id)
      .filter((id) => this.#logPlaces.has(id));
    const id = ids.at(which === "first" ? 0 : -1);
    return id === undefined ? undefined : this.stores(id);
  }

  storesLost(): SessionLiveCopy | undefined {
    const id = this.#lost.shift();
    return id === undefined || !this.#logPlaces.has(id) ? undefined : this.stores(id);
  }

  storesGap(): SessionLiveCopy {
    const spot = this.#next();
    this.#stored.push({ spot, isHidden: false });
    this.notesGap();
    return { mailbox_id: this.store, copy: { kind: "gap", seq: spot.seq } };
  }

  notesGap(): void {
    this.#losses += 1;
    const since = this.#losses;
    this.gaps.push({ kind: "lost", session: SESSION, mailbox_id: this.store, since });
  }

  hides(isHidden: boolean): boolean {
    const one = this.#stored.find(
      (other) => other.copy !== undefined && other.isHidden !== isHidden
    );
    if (one !== undefined) one.isHidden = isHidden;
    return one !== undefined;
  }

  page(
    request: Omit<SessionMailRequest, "request_id">,
    how: "whole" | "waits before a copy" | "waits long before a copy" | "behind"
  ): SessionMailPage | undefined {
    if (request.mailbox_id !== undefined && request.mailbox_id !== this.store) return undefined;
    const from = request.after.get(SESSION) ?? this.place;
    const known = how === "behind" && this.last > from ? this.last - 1n : this.last;
    const all = this.visible.filter(({ seq }) => seq > from && seq <= known);
    const isLong = how === "waits long before a copy";
    const unjudged = isLong || how === "waits before a copy" ? all.pop() : undefined;
    const copies = all.slice(0, PAGE_MAX);
    const more = all.length > copies.length;
    const end = more ? copies.at(-1)?.seq : unjudged?.before;
    const through = this.spotAt(end ?? known);
    const waits = !more && (unjudged !== undefined || through.seq < (request.reach ?? 0n));
    return {
      mailbox_id: this.store,
      log_id: this.log,
      through: new Map([[SESSION, through]]),
      copies,
      gaps: [...this.gaps],
      given_again: [],
      more,
      ...(waits ? { retry_after_ms: isLong ? WAIT_LONG_MS : WAIT_MS } : {}),
      ...(request.after.size === 0 && this.handled !== null ? { host_handled: this.handled } : {}),
    };
  }

  receives(receipt: Receipt, isHeldBack: boolean): SessionPlace | undefined {
    if (receipt.store !== this.store) return undefined;
    if (!isHeldBack && receipt.spot !== undefined && receipt.spot.seq > this.place)
      this.place = receipt.spot.seq;
    if (receipt.handled !== null && isNewer(receipt.handled, this.handled, this.log))
      this.handled = receipt.handled;
    const named = new Set(receipt.gaps.map(gapName));
    this.gaps = this.gaps.filter((gap) => !named.has(gapName(gap)));
    return this.spotAt(this.place);
  }

  confirmsElsewhere(which: "one" | "all"): boolean {
    if (this.place === this.last) return false;
    this.place = which === "one" ? this.place + 1n : this.last;
    return true;
  }

  confirmsGapsElsewhere(): boolean {
    const isGap = this.gaps.length > 0;
    this.gaps = [];
    this.#isFallUntold ||= isGap;
    return isGap;
  }

  /**
   * Whether a library can know that the place fell. Once another program took the gap that tells it, only a page from the
   * place does, and only by a copy that is visible behind it.
   */
  showsFall(isFromPlace: boolean): boolean {
    const isShown = isFromPlace && this.visible.some(({ seq }) => seq > this.place);
    return isShown || !this.#isFallUntold;
  }

  restoresRecords(): boolean {
    if (this.place === 0n) return false;
    this.place -= 1n;
    this.notesGap();
    return true;
  }

  restoresMailboxes(): boolean {
    const copy = this.visible.at(-1);
    if (copy !== undefined) this.late = { mailbox_id: this.store, copy };
    this.store = `m${Number(this.store.slice(1)) + 1}`;
    const lost = this.#stored.splice(-2);
    this.#lost = lost.flatMap(({ copy }) => (copy === undefined ? [] : [copy.message_id]));
    this.last = this.#stored.at(-1)?.spot.seq ?? 0n;
    this.place = 0n;
    this.notesGap();
    return true;
  }

  restoresLog(): boolean {
    this.log = `l${Number(this.log.slice(1)) + 1}`;
    this.#logSeq /= 2n;
    for (const [id, place] of this.#logPlaces) if (place > this.#logSeq) this.#logPlaces.delete(id);
    this.list = 1n;
    this.notesGap();
    return true;
  }

  spotAt(seq: bigint): SessionPlace {
    const none = { seq: 0n, log_seq: 0n, log_id: this.log };
    return this.#stored.find(({ spot }) => spot.seq === seq)?.spot ?? none;
  }

  #next(place?: bigint): SessionPlace {
    this.last += 1n;
    if (place === undefined) this.#logSeq += 5n;
    return { seq: this.last, log_seq: place ?? this.#logSeq, log_id: this.log };
  }
}
