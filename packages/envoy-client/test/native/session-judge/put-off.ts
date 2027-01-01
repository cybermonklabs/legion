import { isToldByList } from "./answer-gaps";
import { isOnlyLive, isUnfit } from "./delivery";
import { type Facts, PUT_OFF_MS } from "./facts";
import { gapName } from "./host";
import type { Seen } from "./judge";

function inMemory(facts: Facts, { copies: stored, host }: Seen): readonly string[] {
  const { copies, forgottenThrough, heard, link, passed, putOff, rights, settled, store } = facts;
  const first = new Map<string, bigint>();
  for (const { copy, isPast, link: cameOn, store: own } of copies) {
    const { message_id: id, seq } = copy;
    const last = heard.get(id);
    if (
      isPast ||
      own !== store ||
      copy.kind === "project_removed" ||
      last?.store !== store ||
      cameOn !== link ||
      last.rights !== rights ||
      (last.call ?? 0) < forgottenThrough ||
      (host.handled.has(id) && !putOff.has(id)) ||
      (isOnlyLive(facts, id) && stored.some((one) => one.id === id && isUnfit(one, host))) ||
      [host.refused, passed, settled].some((done) => done.has(id))
    )
      continue;
    const other = first.get(id);
    if (other === undefined || seq < other) first.set(id, seq);
  }
  return [...first].sort(([, a], [, b]) => (a < b ? -1 : 1)).map(([id]) => id);
}

/** @internal What a page of this connection has brought belongs to the host, also where the mailbox loses it after that. A page that
 * does not count brings nothing, and what the library has forgotten since comes only with a new page. */
export function neverGiven(facts: Facts, { host }: Seen): readonly string[] {
  const { completed, forgottenThrough, heard, invalidatedThrough, link, rights, store } = facts;
  const isLost = [...heard].some(
    ([id, { call = 0, ...one }]) =>
      one.link === link &&
      one.rights === rights &&
      one.store === store &&
      call > invalidatedThrough &&
      call >= forgottenThrough &&
      !completed.has(id) &&
      !host.open.some(({ name }) => name === id) &&
      ![facts.taken, facts.passed, facts.settled, host.handled, host.refused].some((done) =>
        done.has(id)
      )
  );
  return isLost ? ["1: a page has brought a message, and the host never gets it"] : [];
}

export const isGap = (name: string): boolean => name.startsWith("gap/");

/** @internal The 5 seconds of a "not now" belong to what it was said of. What stands before that goes to the host at once, and it
 * comes again once they are over and nothing behind it is open. A gap that a page names stands before each copy that the host
 * has not open, so one that is open can stand on either side of a copy that was put off since. It need not stand before a copy of an
 * earlier page, and it may wait with a later gap until the 5 seconds of that one are over. Where the reading begins anew, no copy
 * comes again before its page, and a gap may wait for that page too. The library does not know what another program of the host has handled, so such a copy that was put
 * off here holds what stands behind it too. A message that has only come live is refused once the host takes its mode no
 * more, so it does not come again. */
export function putOffDemands(facts: Facts, seen: Seen, hostCalls: number): readonly string[] {
  const { droppedThrough, ending, gaps, heard, page, pageThrough, putOff } = facts;
  const { host, now } = seen;
  if (
    ending !== undefined ||
    pageThrough === undefined ||
    putOff.size === 0 ||
    host.open.length >= hostCalls
  )
    return [];
  const unsaved = (page?.page.gaps ?? [])
    .map(gapName)
    .filter((name) => !gaps.has(name) && !isToldByList(facts, name));
  if ([...putOff.keys()].some((name) => isGap(name) && !unsaved.includes(name))) return [];
  const row = [...unsaved, ...inMemory(facts, seen)];
  const at = row.findIndex((name) => putOff.has(name));
  const first = row[at] ?? "";
  const since = putOff.get(first);
  const isOver = since !== undefined && now - since >= PUT_OFF_MS;
  const isOwnPage = isGap(first) ? isOver : heard.get(first)?.call === page?.call;
  const before = row
    .slice(0, at === -1 ? unsaved.length : at)
    .filter((name) => at === -1 || isOwnPage || !isGap(name));
  const open = host.open.map(({ name }) => name);
  if (before.some((name) => !open.includes(name)))
    return ["2: what stands before a put-off copy waits with it"];
  return isOver &&
    (page?.call ?? 0) >= droppedThrough &&
    open.every((name) => before.includes(name) && !isGap(name))
    ? ["2: what the host put off does not come again when its 5 seconds are over"]
    : [];
}
