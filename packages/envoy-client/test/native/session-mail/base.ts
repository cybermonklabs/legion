import type { SessionListBase } from "@legion/contracts/envoy-native";
import type { Loss } from "./gaps";
import { RETAIN_MS, unknownLoss } from "./recovery-view";
import type { ServiceState, StoredList } from "./types";

export interface ListBase {
  readonly base: SessionListBase | null;
  readonly lost?: Loss;
  readonly unavailable: boolean;
  readonly tooHigh: boolean;
}

export function listBase(
  state: ServiceState,
  session: string,
  base: SessionListBase | null,
  current: StoredList | undefined,
  highest: bigint,
  now: number
): ListBase {
  const { log, settings } = state;
  const unchanged = { base, unavailable: false, tooHigh: false };
  if (base === null) return unchanged;
  const sameLog = base.log_id === log.id;
  if (sameLog && base.list_seq > highest + 1_000_000n)
    return { base: null, tooHigh: true, unavailable: false };
  const isOwn = base.list_seq === current?.list.list_seq && base.write === current.list.write;
  if (sameLog && isOwn) return unchanged;
  const recovery = log.returns.at(-1);
  const previous = recovery?.before === base.log_id;
  if (!sameLog && previous && base.list_seq <= (recovery?.through ?? 0n))
    return { ...unchanged, base: { ...base, log_id: log.id } };
  if (settings.unreadableLog?.includes(base.list_seq)) return { ...unchanged, unavailable: true };
  let first = 1n;
  for (const writing of log.writes) if (now - writing.at >= RETAIN_MS) first = writing.through + 1n;
  if (base.list_seq < first) return { ...unchanged, base: sameLog ? base : null };
  const retained = log.entries.find(
    (entry) =>
      (entry.kind === "list" ? entry.entry.log_seq : entry.message.log_seq) === base.list_seq
  );
  if (
    retained?.kind === "list" &&
    retained.session === session &&
    retained.entry.list.came_by !== state.cameBy.get(session)
  )
    return { ...unchanged, base: null };
  const stands =
    retained?.kind === "list" &&
    retained.session === session &&
    retained.entry.list.write === base.write;
  if (stands) return { ...unchanged, base: { ...base, log_id: log.id } };
  const lost =
    !sameLog && previous && recovery !== undefined ? { since: recovery.at } : unknownLoss(now);
  return { ...unchanged, base: sameLog ? base : null, lost };
}
