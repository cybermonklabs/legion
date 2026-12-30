import type { SessionMailPage, SessionMailRequest } from "@legion/contracts/envoy-native";
import { DAY_MS } from "./clock";
import type { CanSee, Hindrances } from "./fanout";
import { pageCopy, SESSION } from "./messages";
import { type Copy, type Gap, noteGap, type Place, placeAt, type Stores } from "./stores";

export interface PageRules {
  readonly pageLimit: number;
  readonly keptForMs: number | undefined;
}

const BEHIND_WAIT_MS = 1_000;
const HELD_WAIT_MS = 3_000;

type Passed = "given" | "hidden" | "refused" | "ended" | "unreadable" | "gap";

function passedAs(
  copy: Copy,
  stores: Stores,
  hindrances: Hindrances,
  isSeen: (project: string) => boolean,
  isKept: (copy: Copy) => boolean
): Passed {
  const { message } = copy;
  if (message === undefined) return "gap";
  if (!isKept(copy)) return "ended";
  if (hindrances.unreadable.has(message.messageId)) return "unreadable";
  if (!isSeen(message.project)) return "hidden";
  return stores.records.refused.has(message.messageId) ? "refused" : "given";
}

function noteOnce(stores: Stores, key: string, gap: Omit<Gap, "kind" | "mailboxId">): void {
  const { records, mailboxes } = stores;
  const name = `${mailboxes.id} ${key}`;
  if (records.noted.has(name)) return;
  records.noted.add(name);
  noteGap(records, { kind: "lost", mailboxId: mailboxes.id, ...gap });
}

function noteWhatIsMissing(stores: Stores, passed: readonly [Copy, Passed][], now: number): void {
  const ended = passed.filter(([, as]) => as === "ended").at(-1)?.[0];
  if (ended !== undefined) {
    const since = now - 3 * DAY_MS;
    noteOnce(stores, `${ended.seq} ended`, { lastLost: ended.seq, since, isOpenStart: true });
  }
  for (const [copy, as] of passed) {
    if (as !== "unreadable" && as !== "gap") continue;
    const gap = { lastLost: copy.seq, since: copy.storedAt, isOpenStart: false };
    noteOnce(stores, `${copy.seq} ${as}`, gap);
  }
}

export function pageGap(gap: Gap) {
  return {
    kind: gap.kind,
    session: SESSION,
    mailbox_id: gap.mailboxId,
    ...(gap.lastLost === undefined ? {} : { last_lost: BigInt(gap.lastLost) }),
    since: gap.since,
    ...(gap.isOpenStart ? { open_start: true as const } : {}),
  };
}

export function placeText(place: Place) {
  return { seq: BigInt(place.seq), log_id: place.logId, log_seq: BigInt(place.logSeq) };
}

/** The next page of the session's own mailbox, as the caller's rights show it. */
export function pageOf(
  stores: Stores,
  hindrances: Hindrances,
  rules: PageRules,
  request: SessionMailRequest,
  canSee: CanSee,
  context: string,
  now: number
): SessionMailPage {
  const { mailboxes, records, log } = stores;
  const named = request.after.get(SESSION);
  const from = named === undefined ? records.place.seq : Number(named);
  const isKept = (copy: Copy) =>
    rules.keptForMs === undefined || now - copy.storedAt < rules.keptForMs;
  const isBehind = hindrances.lag !== undefined && now < hindrances.lag.until;
  const seen = isBehind
    ? mailboxes.copies.slice(0, -(hindrances.lag?.copies ?? 0))
    : mailboxes.copies;
  const held = hindrances.heldBefore;
  const passed: [Copy, Passed][] = [];
  const given: Copy[] = [];
  let through = from;
  let more = false;
  let wait: number | undefined;
  for (const copy of seen) {
    if (copy.seq <= from) continue;
    if (held !== undefined && now < held.until && copy.message?.messageId === held.messageId) {
      wait = HELD_WAIT_MS;
      break;
    }
    const as = passedAs(copy, stores, hindrances, (project) => canSee(context, project), isKept);
    if (as === "given" && given.length >= rules.pageLimit) {
      more = true;
      break;
    }
    passed.push([copy, as]);
    if (as === "given") given.push(copy);
    through = copy.seq;
  }
  noteWhatIsMissing(stores, passed, now);
  if (!more && wait === undefined && Number(request.reach ?? 0n) > through) wait = BEHIND_WAIT_MS;
  const place = through === records.place.seq ? records.place : placeAt(stores, through);
  return {
    mailbox_id: mailboxes.id,
    log_id: log.id,
    through: new Map([[SESSION, placeText(place)]]),
    more,
    ...(wait === undefined ? {} : { retry_after_ms: wait }),
    gaps: records.gaps.map(pageGap),
    given_again: [],
    ...(named === undefined && records.handled !== undefined
      ? {
          host_handled: {
            log_id: records.handled.logId,
            log_seq: BigInt(records.handled.logSeq),
            message_id: records.handled.messageId,
          },
        }
      : {}),
    copies: given.flatMap((copy) =>
      copy.message === undefined ? [] : [pageCopy(copy, copy.message)]
    ),
  };
}
