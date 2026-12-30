import type { SessionMailPage, SessionReceiptRequest } from "@legion/contracts/envoy-native";
import { type Facts } from "./facts";
import { gapName, type Host, withOne } from "./host";
import { SESSION } from "./context";
import { knownDone, movesTo } from "./mailbox";
import type { SessionRequest } from "./types";
import { receiptAnswered } from "./receipts";

/** @internal A page from the service's own place passes over what it no longer shows, but for what the host has open. */
function passesOver(facts: Facts, page: SessionMailPage, { open }: Host): Facts {
  const through = page.through.get(SESSION)?.seq ?? 0n;
  const shown = new Set(page.copies.map(({ seq }) => seq));
  const shownIds = new Set(page.copies.map(({ message_id }) => message_id));
  const isPassed = (id: string, store: string | undefined, seq: bigint) =>
    store === page.mailbox_id && seq <= through && !open.some(({ name }) => name === id);
  return {
    ...facts,
    copies: facts.copies.filter(
      ({ store, copy }) => shown.has(copy.seq) || !isPassed(copy.message_id, store, copy.seq)
    ),
    putOff: new Map(
      [...facts.putOff].filter(([id]) => {
        const heard = facts.heard.get(id);
        return shownIds.has(id) || !isPassed(id, heard?.store, heard?.seq ?? 0n);
      })
    ),
  };
}

export function pageFacts(
  facts: Facts,
  call: number,
  page: SessionMailPage,
  {
    now,
    host,
    read,
  }: {
    readonly now: number;
    readonly host: Host;
    readonly read: Extract<SessionRequest, { verb: "mail" }>["request"];
  }
): Facts {
  const isAnew = !read.after.has(SESSION);
  const { doubtedAt, movedAt } = facts;
  const isPassedOver =
    call <= movedAt || (call <= facts.invalidatedThrough && page.mailbox_id !== facts.store);
  const isOpen = doubtedAt === undefined ? facts.pageThrough === undefined : call > doubtedAt;
  const leads = isAnew && read.mailbox_id === undefined && isOpen && call > movedAt;
  if ((facts.left.has(page.mailbox_id) && !leads) || isPassedOver) return facts;
  const moved = movesTo(facts, page.mailbox_id, leads);
  const isOtherTry = isAnew && moved.pageThrough !== undefined && call <= moved.pagedAt;
  const current = isAnew && !isOtherTry ? passesOver(moved, page, host) : moved;
  const { link, rights } = current;
  const heard = new Map(current.heard);
  const taken = new Map(current.taken);
  let { completed } = current;
  const highestById = new Map(current.highestById);
  const store = page.mailbox_id;
  const behind = page.gaps.map(gapName);
  const copies = [...current.copies];
  for (const copy of page.copies) {
    const { message_id: id, seq } = copy;
    completed = knownDone({ completed, taken }, id, { store, seq, call });
    const highest = highestById.get(id);
    if (highest?.store !== store || highest.seq < seq) highestById.set(id, { store, seq });
    heard.set(id, { store, seq, link, rights, call, behind: taken.has(id) ? [] : behind });
    if (!copies.some((one) => one.store === store && one.copy.seq === seq))
      copies.push({ store, copy, call, link, signIn: current.signIn });
    const known = taken.get(id);
    if (known !== undefined && known.confirmed === undefined && known.store !== store)
      taken.set(id, { ...known, store, seq });
  }
  if (isOtherTry) return { ...moved, heard, highestById };
  const through = page.through.get(SESSION);
  const pageThrough =
    through === undefined
      ? current.pageThrough
      : current.pageThrough === undefined || through.seq > current.pageThrough.seq
        ? through
        : current.pageThrough;
  let next: Facts = {
    ...current,
    heard,
    taken,
    completed,
    copies,
    highestById,
    pageThrough,
    page: { call, page },
    pagedAt: call > current.invalidatedThrough ? current.newest : current.pagedAt,
    refusedReads: { tries: 0, at: 0 },
    reached: through !== undefined && through.seq > current.reached ? through.seq : current.reached,
    doubtedAt: call > (current.doubtedAt ?? 0) ? undefined : current.doubtedAt,
    isStoreOpen: current.isStoreOpen && !(isAnew && read.mailbox_id === undefined),
    waits:
      page.retry_after_ms === undefined
        ? new Map([...current.waits].filter(([key]) => key !== "page"))
        : new Map(current.waits).set("page", { call, at: now, ms: page.retry_after_ms }),
  };
  const { broughtGaps, gaps, had, slept } = current;
  next = { ...next, broughtGaps: new Set([...broughtGaps, ...behind]) };
  if (slept.from !== undefined && call > slept.from) {
    const isNews = (name: string) =>
      !gaps.has(name) || gaps.get(name)?.reads.includes(call) === false;
    const words = behind
      .filter(isNews)
      .map((name) => [name, broughtGaps.has(name) ? "may" : "has to"] as const);
    const isFirst = slept.after !== undefined && call > slept.after;
    next = {
      ...next,
      slept: {
        ...slept,
        after: isFirst ? undefined : slept.after,
        gaps: new Map([...words, ...slept.gaps]),
      },
    };
  }
  if (call <= current.invalidatedThrough || call < had.since || call < had.last) return next;
  return {
    ...next,
    had: {
      ...had,
      last: call,
      ...(had.store !== store || (through?.seq ?? 0n) > had.seq
        ? { store, seq: through?.seq ?? 0n }
        : {}),
    },
  };
}

export function confirmedFacts(
  facts: Facts,
  store: string,
  place: bigint,
  { gaps, handled, places }: Pick<SessionReceiptRequest, "gaps" | "handled" | "places">,
  reads: readonly number[],
  times: { readonly since: number; readonly at: number }
): Facts {
  const taken = new Map(facts.taken);
  for (const [id, known] of taken) {
    const highest = facts.highestById.get(id);
    if (
      known.confirmed !== undefined ||
      known.store !== store ||
      (highest?.store === store ? highest.seq : known.seq) > place
    )
      continue;
    taken.set(id, { ...known, confirmed: { reads } });
  }
  const saved = new Map(facts.gaps);
  for (const gap of gaps) if (saved.has(gapName(gap))) saved.set(gapName(gap), { reads });
  const confirmed = new Set(gaps.map(gapName));
  return {
    ...facts,
    taken,
    namedDone: handled === null ? facts.namedDone : withOne(facts.namedDone, handled.message_id),
    ...(store === facts.store
      ? {
          confirmedPlace: place,
          receipts: receiptAnswered(facts.receipts, places.get(SESSION)?.seq, place, times),
        }
      : {}),
    gaps: saved,
    broughtGaps: new Set([...facts.broughtGaps].filter((name) => !confirmed.has(name))),
    copies: facts.copies.filter(
      (one) =>
        one.store !== store ||
        one.copy.seq > place ||
        !(facts.completed.has(one.copy.message_id) || facts.settled.has(one.copy.message_id)) ||
        reads.some((call) => one.call !== undefined && call <= one.call)
    ),
  };
}
