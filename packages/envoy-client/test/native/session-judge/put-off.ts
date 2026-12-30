import { type Facts, PUT_OFF_MS } from "./facts";
import { gapName } from "./host";
import type { Seen } from "./judge";

/** @internal The copies of the present mailbox that the library has in memory and the host has not finished, in their order. A
 * reading that began anew has dropped what came before. */
function inMemory(
  { copies, droppedThrough, heard, link, passed, rights, settled, store }: Facts,
  { host }: Seen
): readonly string[] {
  const first = new Map<string, bigint>();
  for (const { copy, store: own } of copies) {
    const { message_id: id, seq } = copy;
    const last = heard.get(id);
    if (
      own !== store ||
      copy.kind === "project_removed" ||
      last?.store !== store ||
      last.link !== link ||
      last.rights !== rights ||
      (last.call ?? 0) < droppedThrough ||
      [host.handled, host.refused, passed, settled].some((done) => done.has(id))
    )
      continue;
    const other = first.get(id);
    if (other === undefined || seq < other) first.set(id, seq);
  }
  return [...first].sort(([, a], [, b]) => (a < b ? -1 : 1)).map(([id]) => id);
}

const isGap = (name: string): boolean => name.startsWith("gap/");

/** @internal The 5 seconds of a "not now" belong to what it was said of. What stands before that goes to the host at once, and it
 * comes again once they are over and nothing behind it is open. A gap that a page names stands before each copy that the host
 * has not open, so one that is open can stand on either side of a copy that was put off since. The gaps have
 * no order among themselves. Where the reading begins anew, nothing comes again before its page. */
export function putOffDemands(facts: Facts, seen: Seen, hostCalls: number): readonly string[] {
  const { droppedThrough, ending, gaps, page, pageThrough, putOff } = facts;
  const { host, now } = seen;
  if (
    ending !== undefined ||
    pageThrough === undefined ||
    putOff.size === 0 ||
    host.open.length >= hostCalls
  )
    return [];
  const unsaved = page?.page.gaps.map(gapName).filter((name) => !gaps.has(name)) ?? [];
  if ([...putOff.keys()].some((name) => isGap(name) && !unsaved.includes(name))) return [];
  const row = [...unsaved, ...inMemory(facts, seen)];
  const at = row.findIndex((name) => putOff.has(name));
  const before = row.slice(0, at === -1 ? unsaved.length : isGap(row[at] ?? "") ? 0 : at);
  const open = host.open.map(({ name }) => name);
  if (before.some((name) => !open.includes(name)))
    return ["2: what stands before a put-off copy waits with it"];
  const since = putOff.get(row[at] ?? "");
  return since !== undefined &&
    (page?.call ?? 0) >= droppedThrough &&
    now - since >= PUT_OFF_MS &&
    open.every((name) => before.includes(name) && !isGap(name))
    ? ["2: what the host put off does not come again when its 5 seconds are over"]
    : [];
}
