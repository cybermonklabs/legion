import type { SessionListBase } from "@legion/contracts/envoy-native";
import type { Loss } from "./gaps";
import { endedThrough } from "./log";
import { unknownLoss } from "./recovery-view";
import type { ServiceState, StoredList } from "./types";

/** @internal How long the log has to say that nothing stands at the number of a `base` before its list counts as lost. */
const EMPTY_MS = 600_000;

export interface ListBase {
  /** @internal The `base` as a number of the present log, or null where it counts for none. */
  readonly base: SessionListBase | null;
  /** @internal Its number, where it counts and lies above the list in force: the log and the records have both lost its list. */
  readonly named?: bigint;
  readonly lost?: Loss;
  readonly unavailable: boolean;
  /** @internal What the log said of the number, where it was asked and gave an answer. */
  readonly look?: { readonly at: string; readonly isEmpty: boolean };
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
  const none = { base: null, unavailable: false, tooHigh: false };
  if (base === null) return none;
  if (base.log_id === log.id && base.list_seq > highest + 1_000_000n)
    return { ...none, tooHigh: true };
  const recovery = log.returns.at(-1);
  const isPrevious = recovery?.before === base.log_id;
  const counts =
    base.log_id === log.id || (isPrevious && base.list_seq <= recovery.through)
      ? { ...base, log_id: log.id }
      : null;
  const inForce =
    current !== undefined && [log.id, base.log_id].includes(current.list.log_id)
      ? current.list
      : undefined;
  const isHigher = inForce !== undefined && base.list_seq > inForce.list_seq;
  const named = { named: base.list_seq };
  const isAbove = counts !== null && (inForce === undefined || isHigher);
  const known = { ...none, base: counts, ...(isAbove ? named : {}) };
  const isInForce = counts !== null && base.list_seq === inForce?.list_seq;
  if (isInForce && base.write === inForce.write) return known;
  const lost = {
    ...known,
    lost: isPrevious && counts === null ? { since: recovery.at } : unknownLoss(now),
  };
  if (settings.unreadableLog?.includes(base.list_seq)) return { ...known, unavailable: true };
  if (base.list_seq <= endedThrough(log, now)) return isInForce ? lost : known;
  const at = `${log.id}/${base.list_seq}`;
  const look = { at, isEmpty: settings.holesInLog?.includes(base.list_seq) === true };
  if (look.isEmpty)
    return now - (state.emptyLooks.get(at) ?? now) < EMPTY_MS
      ? { ...known, unavailable: true, look }
      : { ...lost, look };
  const retained = log.entries.find(
    (entry) =>
      (entry.kind === "list" ? entry.entry.log_seq : entry.message.log_seq) === base.list_seq
  );
  if (retained?.kind === "list" && retained.session === session) {
    if (retained.entry.list.came_by !== state.cameBy.get(session)) return { ...none, look };
    if (retained.entry.list.write === base.write)
      return { ...none, look, base: { ...base, log_id: log.id }, ...(isHigher ? named : {}) };
  }
  return { ...lost, look };
}
