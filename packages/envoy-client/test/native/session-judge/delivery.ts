import { isToldByList } from "./answer-gaps";
import { SESSION, sees } from "./context";
import { type Facts, PUT_OFF_MS, type Taken } from "./facts";
import { type Host, nameOf } from "./host";
import type { Copy, Seen } from "./judge";
import type { SessionItem } from "./types";

export const isUnfit = ({ mode }: Copy, { modes }: Host): boolean =>
  mode !== undefined && !modes.includes(mode);

/** @internal No page has brought this message, so no record of the host can have it. */
export function isOnlyLive({ heard }: Pick<Facts, "heard">, id: string): boolean {
  const hearing = heard.get(id);
  return hearing?.call === undefined && hearing?.isPaged !== true;
}

/** @internal A message for a mode that the host does not take is refused without a call where it has only come live. One that a page
 * has brought is for the host, whose record may have it. */
export function turnsAwayFacts(
  facts: Facts,
  id: string,
  { copies, host }: Pick<Seen, "copies" | "host">
): { readonly facts: Facts; readonly faults: readonly string[] } {
  const isRight =
    copies.some((copy) => copy.id === id && isUnfit(copy, host)) &&
    facts.heard.get(id)?.call === undefined;
  return {
    facts: { ...facts, putOff: new Map([...facts.putOff].filter(([name]) => name !== id)) },
    faults: isRight ? [] : ["8: the library refuses by itself what is for the host to answer"],
  };
}

export function deliveryFacts(
  facts: Facts,
  item: SessionItem,
  { now, level, host, copies }: Seen,
  hostCalls: number
): { readonly facts: Facts; readonly faults: readonly string[] } {
  const name = nameOf(item);
  const faults: string[] = [];
  if (host.open.length >= hostCalls)
    faults.push(`limits: more than ${hostCalls} calls are open at the host`);
  if (host.open.some((open) => open.name === name))
    faults.push("3: what the host has open is given to it once more");
  if (isOnlyLive(facts, name) && copies.some((copy) => copy.id === name && isUnfit(copy, host)))
    faults.push("8: the host gets a message for a mode that it does not take");
  const putOff = facts.putOff.get(name);
  if (putOff !== undefined && now - putOff < PUT_OFF_MS)
    faults.push("2: what the host put off comes again before 5 seconds are over");
  let next = { ...facts, putOff: new Map([...facts.putOff].filter(([other]) => other !== name)) };
  if (item.kind === "gap") {
    const { slept } = facts;
    const saysSlept = item.followsSlept === true;
    if (saysSlept && !slept.gaps.has(name))
      faults.push(
        "follows: a gap says that they slept, and no page of the recovery has brought it"
      );
    const isTold = slept.early.has(name) || [...slept.gaps.values()].includes("told");
    if (saysSlept && !host.isAsked && !isTold)
      faults.push("follows: a gap says that they slept, and the host was not asked for its list");
    const word = slept.gaps.get(name);
    if (!saysSlept && (word === "has to" || word === "if given"))
      faults.push(
        "follows: a gap that a page of the recovery has brought does not say that they slept"
      );
    if (saysSlept)
      next = {
        ...next,
        slept: {
          ...slept,
          gaps: new Map(slept.gaps).set(name, "told"),
        },
      };
    if (facts.gaps.has(name)) faults.push("3: a gap that the host has saved is told again");
    if (isToldByList(facts, name))
      faults.push("3: a gap is given that the save of a list tells the host");
    return { facts: next, faults };
  }
  const hearing = facts.heard.get(name);
  if (hearing === undefined)
    return { facts: next, faults: [...faults, "7: the host gets a copy that never came"] };
  if (hearing.rights !== facts.rights)
    faults.push("7: the host gets a copy that came under other rights than the present ones");
  else if (hearing.link !== facts.link)
    faults.push("7: the host gets a copy that came on an earlier connection");
  const known = facts.taken.get(name);
  if (known !== undefined && host.refused.has(name))
    faults.push("3: a refused copy is given again");
  if (known !== undefined && host.handled.has(name) && facts.completed.has(name)) {
    if (known.confirmed === undefined)
      faults.push("3: a handled copy above the place is given again");
    else if (known.confirmed === "known")
      faults.push("3: a confirmed copy is given again, and the library has to know it still");
  }
  const at = item.kind === "message" ? item.mail.seq : hearing.seq;
  if (
    hearing.call === undefined &&
    (putOff === undefined || known?.store !== hearing.store) &&
    at === hearing.seq &&
    hearing.after >= next.had.since &&
    (next.had.store !== hearing.store || at > next.had.seq)
  )
    next = { ...next, had: { ...next.had, store: hearing.store, seq: at } };
  const { had, page } = next;
  const through = page?.page.through.get(SESSION)?.seq ?? 0n;
  if (page?.call === hearing.call && (had.store !== hearing.store || through > had.seq))
    next = { ...next, had: { ...had, store: hearing.store, seq: through } };
  if (known === undefined || !host.handled.has(name)) {
    const taken: Taken = {
      store: hearing.store,
      seq: at,
      link: facts.link,
    };
    next = { ...next, taken: new Map(facts.taken).set(name, taken) };
  }
  const isDone = (id: string) =>
    host.handled.has(id) || host.refused.has(id) || facts.passed.has(id);
  const first = copies.reduce(
    (last, { id, store, seq }) =>
      id === name && store === hearing.store && seq < last ? seq : last,
    at
  );
  const isLeft = ({ id, store, seq, project }: Copy) =>
    id !== name && store === hearing.store && seq < first && sees(level, project) && !isDone(id);
  if (copies.some((copy) => isLeft(copy) && !host.open.some((open) => open.name === copy.id)))
    faults.push("2: the host gets a copy before an older one that it has not handled");
  if (
    hearing.behind.some(
      (gap) =>
        !facts.gaps.has(gap) &&
        !isToldByList(facts, gap) &&
        !host.open.some((open) => open.name === gap)
    )
  )
    faults.push("2: the host gets a copy before the gap of its page");
  return { facts: next, faults };
}

/** @internal The messages absent after a restore until the host has saved its loss. */
export function losses(facts: Facts, { level, host, copies, store }: Seen): readonly Copy[] {
  if (host.gapStores.has(store)) return [];
  const stands = new Set(copies.filter((copy) => copy.store === store).map(({ id }) => id));
  return copies.filter(
    ({ id, project }) =>
      !stands.has(id) &&
      sees(level, project) &&
      !host.handled.has(id) &&
      !host.refused.has(id) &&
      !facts.passed.has(id)
  );
}

export function mailMissing(facts: Facts, seen: Seen, gaps: number): readonly string[] {
  const { level, host, copies, store, last } = seen;
  const missing: string[] = [];
  if (
    copies.some(
      ({ id, project, store: own }) =>
        own === store &&
        sees(level, project) &&
        !host.handled.has(id) &&
        !host.refused.has(id) &&
        !facts.passed.has(id)
    )
  )
    missing.push("1: a message that the session may see never comes to its end");
  if (losses(facts, seen).length > 0)
    missing.push("1: a message is gone, and the host has saved no gap that says so");
  if (gaps > 0) missing.push("1: a gap is never confirmed");
  if ([...facts.slept.gaps].some(([name, word]) => word === "has to" && host.gaps.has(name)))
    missing.push(
      "follows: the host saves the gap after a lost list, and never hears that they slept"
    );
  if (facts.place.seq !== last) missing.push("way out: the place does not reach the end");
  if (facts.isSilent) missing.push("silence: the host never hears that its mail moves again");
  if (facts.isReceiptSilent)
    missing.push("silence: the host never hears that its receipts have an answer again");
  return missing;
}
