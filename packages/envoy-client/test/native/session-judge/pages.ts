import type { SessionMailPage, SessionReceiptRequest } from "@legion/contracts/envoy-native";
import { type Facts, movesTo } from "./facts";
import { gapName } from "./host";
import { SESSION } from "./context";
import { receiptAnswered } from "./receipts";

export function pageFacts(facts: Facts, call: number, page: SessionMailPage, now: number): Facts {
  const isPassedOver = call <= facts.invalidatedThrough && page.mailbox_id !== facts.store;
  if (facts.left.has(page.mailbox_id) || isPassedOver) return facts;
  const current = movesTo(facts, page.mailbox_id);
  const { link, rights } = current;
  const heard = new Map(current.heard);
  const taken = new Map(current.taken);
  const highestById = new Map(current.highestById);
  const store = page.mailbox_id;
  const behind = page.gaps.map(gapName);
  const copies = [...current.copies];
  for (const copy of page.copies) {
    const { message_id: id, seq } = copy;
    const highest = highestById.get(id);
    if (highest?.store !== store || highest.seq < seq) highestById.set(id, { store, seq });
    heard.set(id, { store, seq, link, rights, call, behind: taken.has(id) ? [] : behind });
    if (!copies.some((one) => one.store === store && one.copy.seq === seq))
      copies.push({ store, copy, call, link, signIn: current.signIn });
    const known = taken.get(id);
    if (known !== undefined && known.confirmed === undefined && known.store !== store)
      taken.set(id, { ...known, store, seq });
  }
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
    copies,
    highestById,
    pageThrough,
    page: { call, page },
    isDoubted: false,
    waits:
      page.retry_after_ms === undefined
        ? new Map([...current.waits].filter(([key]) => key !== "page"))
        : new Map(current.waits).set("page", { call, at: now, ms: page.retry_after_ms }),
  };
  const { broughtGaps, gaps, had, slept } = current;
  next = { ...next, broughtGaps: new Set([...broughtGaps, ...behind]) };
  if (slept.after !== undefined && call > slept.after && call >= had.last) {
    const isNews = (name: string) =>
      !gaps.has(name) || gaps.get(name)?.reads.includes(call) === false;
    const words = behind
      .filter(isNews)
      .map((name) => [name, broughtGaps.has(name) ? "may" : "has to"] as const);
    next = { ...next, slept: { ...slept, after: undefined, gaps: new Map(words) } };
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
  { gaps, places }: Pick<SessionReceiptRequest, "gaps" | "places">,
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
        reads.some((call) => one.call !== undefined && call <= one.call)
    ),
  };
}
