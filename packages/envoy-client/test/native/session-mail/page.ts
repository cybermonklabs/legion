import { AGENT_TOPIC_PREFIX, ROLE_TOPIC_PREFIX } from "@legion/contracts";
import {
  type CanonicalScope,
  DISPATCH_AGENT_PREFIX,
  GITHUB_MERGE_STATE_PREFIX,
  type SessionGivenCopy,
  type SessionHandledElsewhere,
  type SessionMailCopy,
  type SessionMailPage,
  type SessionMailPageGap,
  type SessionMailRequest,
  type SessionPlace,
} from "@legion/contracts/envoy-native";
import { maySee } from "./copies";
import { givenOf } from "./given-again";
import { inheritedBy } from "./handover-view";
import type { Ledger } from "./ledger";
import type { CopyEntry, Entry, SessionRecord } from "./types";

const bytes = new TextEncoder();
const YOUNG_MS = 3_000;
const MOST_COPIES = 100;
const MOST_GAPS = 32;
const MOST_GIVEN_AGAIN = 16;
const MOST_BYTES = 1_048_576;
const MOST_INHERITED = 64;

/** @internal How long a page asks its reader to wait, but for a copy so young that fan-out's row can be behind it. */
export const PAGE_WAIT_MS = 5_000;

/** @internal Why the reading of a mailbox stopped: at its end, where the page is full, or before a copy that nobody can judge yet. */
const OPEN_LANE = "notifications.envoy.github_rate.";
const LANES_OF_ONE = [
  AGENT_TOPIC_PREFIX,
  ROLE_TOPIC_PREFIX,
  DISPATCH_AGENT_PREFIX,
  GITHUB_MERGE_STATE_PREFIX,
  "notifications.legion.",
  "notifications.envoy.",
];

type Stop = "end" | "full" | { readonly retry: number };

function sizeOf({ body, origin_subject, publisher }: CopyEntry["message"]): number {
  return (
    bytes.encode(JSON.stringify(body) + JSON.stringify(origin_subject) + JSON.stringify(publisher))
      .length + 1_500
  );
}

const cameByTopic = ({ copy, message }: CopyEntry): boolean =>
  !message.mentions.includes(copy.session) &&
  (message.origin_subject.startsWith(OPEN_LANE) ||
    !LANES_OF_ONE.some((lane) => message.origin_subject.startsWith(lane)));

function elsewhere(
  { woke, others_place, maybe_up_to = 0n, former_handled }: SessionRecord,
  entry: CopyEntry,
  isOwn: boolean
): SessionHandledElsewhere {
  const { seq, message } = entry;
  if (message.isInstruction || (isOwn && woke !== true)) return "no";
  if (seq <= maybe_up_to) return "maybe";
  if (!isOwn) return "no";
  if (seq <= (others_place?.seq ?? 0n)) return "yes";
  const isMaybe =
    former_handled?.log_id === message.log_id &&
    message.log_seq <= former_handled.log_seq &&
    cameByTopic(entry);
  return isMaybe ? "maybe" : "no";
}

/** @internal One page over the mailboxes of the replaced sessions and then the own one, which share its room. */
export class Page {
  readonly #copies: SessionMailCopy[] = [];
  readonly #gaps: SessionMailPageGap[] = [];
  readonly #through = new Map<string, SessionPlace>();
  #hasRisen = false;
  #size = 32_000;

  constructor(
    readonly ledger: Ledger,
    readonly session: string,
    readonly scope: CanonicalScope
  ) {}

  answer({ after, reach }: Pick<SessionMailRequest, "after" | "reach">): SessionMailPage {
    const { state, clock } = this.ledger;
    const record = this.ledger.record(this.session);
    const now = clock.now();
    const all = inheritedBy(state, this.session, now);
    const inherited = all.slice(0, MOST_INHERITED);
    for (const { session, from } of inherited) this.#begin(session, from, after.get(session));
    let stop: Stop = "end";
    for (const { session } of inherited) if (stop === "end") stop = this.#read(session);
    const isOwnHeld = all.some(
      ({ isPassed, awaitedUntil }, i) => now < awaitedUntil && !(isPassed && i < MOST_INHERITED)
    );
    if (stop === "end" && isOwnHeld) stop = { retry: PAGE_WAIT_MS };
    if (stop === "end") {
      this.#begin(this.session, record.place, after.get(this.session));
      stop = this.#read(this.session);
      if (stop === "end") stop = this.#reaches(reach);
    }
    const more = stop === "full" && this.#hasRisen;
    const retry = typeof stop === "object" ? stop.retry : PAGE_WAIT_MS;
    return {
      mailbox_id: state.mailboxes.id,
      log_id: state.log.id,
      through: this.#through,
      more,
      ...(more || stop === "end" ? {} : { retry_after_ms: retry }),
      ...(all.length > MOST_INHERITED
        ? { more_mailboxes: BigInt(all.length - MOST_INHERITED) }
        : {}),
      gaps: this.#gaps,
      given_again: this.#givenAgain([...inherited.map(({ session }) => session), this.session]),
      copies: this.#copies,
      ...(after.size === 0 && record.handled !== undefined ? { host_handled: record.handled } : {}),
    };
  }

  #begin(session: string, place: SessionPlace, after = place.seq): void {
    const at =
      this.ledger.entries(session).find(({ seq }) => seq === after) ??
      (after === place.seq ? place : { seq: after, log_id: this.ledger.state.log.id, log_seq: 0n });
    this.#pass(session, at);
  }

  #pass(session: string, { seq, log_id, log_seq }: SessionPlace): void {
    this.#through.set(session, { seq, log_id, log_seq });
  }

  #read(session: string): Stop {
    const { state } = this.ledger;
    const record = this.ledger.record(session);
    for (const gap of record.gaps) {
      if (this.#gaps.length === MOST_GAPS) return "full";
      this.#gaps.push(gap);
    }
    const start = this.#through.get(session)?.seq ?? 0n;
    for (const entry of this.ledger.entries(session)) {
      if (entry.seq <= start) continue;
      if (state.settings.seesUpTo !== undefined && entry.seq > state.settings.seesUpTo) break;
      const held = state.holds[`${state.mailboxes.id}/${entry.seq}`];
      if (held !== undefined) return { retry: held };
      if (this.#isShown(session, entry)) {
        const size = sizeOf(entry.message);
        if (
          this.#copies.length >= Math.min(state.settings.pageSize, MOST_COPIES) ||
          this.#size + size > MOST_BYTES
        )
          return "full";
        this.#size += size;
        this.#copies.push(this.#copyOf(record, entry, session === this.session));
      }
      this.#pass(session, entry);
      this.#hasRisen = true;
    }
    return "end";
  }

  /** @internal They take the room that the ordinary copies leave, and end before the first one that does not fit. */
  #givenAgain(sessions: readonly string[]): SessionGivenCopy[] {
    const all = sessions.flatMap((session) => givenOf(this.ledger, session, this.scope));
    const end = all.findIndex(({ entry }) => {
      this.#size += sizeOf(entry.message);
      return this.#size > MOST_BYTES;
    });
    return all
      .slice(0, Math.min(end === -1 ? all.length : end, MOST_GIVEN_AGAIN))
      .map(({ given }) => given);
  }

  #isShown(session: string, entry: Entry): entry is CopyEntry {
    return (
      entry.type === "copy" &&
      entry.hidden !== true &&
      !this.ledger.gone(entry) &&
      maySee(entry.copy, this.scope) &&
      !this.ledger.refused(session, entry.seq) &&
      (session === this.session ||
        !(entry.message.isInstruction || entry.message.kind === "project_removed"))
    );
  }

  #copyOf(record: SessionRecord, entry: CopyEntry, isOwn: boolean): SessionMailCopy {
    const { copy } = entry;
    return "handled_elsewhere" in copy
      ? { ...copy, handled_elsewhere: elsewhere(record, entry, isOwn) }
      : copy;
  }

  /** @internal A page that ends below a number that its reader has heard of names a wait. */
  #reaches(reach = 0n): Stop {
    const through = this.#through.get(this.session)?.seq ?? 0n;
    if (reach <= through) return "end";
    const missing = this.ledger.entries(this.session).find(({ seq }) => seq > through);
    const storedAt = missing?.type === "gap" ? missing.first_at : missing?.storedAt;
    const isYoung = storedAt !== undefined && this.ledger.clock.now() - storedAt < YOUNG_MS;
    return { retry: isYoung ? 1_000 : PAGE_WAIT_MS };
  }
}
