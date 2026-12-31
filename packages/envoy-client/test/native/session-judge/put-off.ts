import { isToldByList } from "./answer-gaps";
import { type Facts, PUT_OFF_MS } from "./facts";
import { gapName } from "./host";
import type { Seen } from "./judge";

/** @internal The copies of the present mailbox that the library has in memory and the host has not finished, in their order. A
 * reading that began anew has dropped what came before, and so has another mailbox. A live copy that was dropped brings none back
 * from an earlier connection. */
function inMemory(
  { copies, forgottenThrough, heard, link, passed, rights, settled, store }: Facts,
  { host }: Seen
): readonly string[] {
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
      [host.handled, host.refused, passed, settled].some((done) => done.has(id))
    )
      continue;
    const other = first.get(id);
    if (other === undefined || seq < other) first.set(id, seq);
  }
  return [...first].sort(([, a], [, b]) => (a < b ? -1 : 1)).map(([id]) => id);
}

export const isGap = (name: string): boolean => name.startsWith("gap/");

/** @internal The 5 seconds of a "not now" belong to what it was said of. What stands before that goes to the host at once, and it
 * comes again once they are over and nothing behind it is open. A gap that a page names stands before each copy that the host
 * has not open, so one that is open can stand on either side of a copy that was put off since. It need not stand before a copy of an
 * earlier page, and it may wait with a later gap until the 5 seconds of that one are over. Where the reading begins anew, no copy
 * comes again before its page. */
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
    (isGap(first) || (page?.call ?? 0) >= droppedThrough) &&
    open.every((name) => before.includes(name) && !isGap(name))
    ? ["2: what the host put off does not come again when its 5 seconds are over"]
    : [];
}
