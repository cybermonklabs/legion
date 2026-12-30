import type { SessionListBase } from "@legion/contracts/envoy-native";
import type { Loss } from "./gaps";
import { RETAIN_MS, unknownLoss } from "./recovery-view";
import type { LogStore, StoredList } from "./types";

const FAR = 1_000_000n;

export interface BaseView {
  /** @internal The base under the log's present identity, or null where it counts as none. */
  readonly base: SessionListBase | null;
  /** @internal The base is so far above every known number that no loss explains it. */
  readonly isFar: boolean;
  readonly baseLoss?: Loss;
}

function firstOf({ entries }: LogStore, now: number): bigint {
  return (entries.filter(({ at }) => now - at >= RETAIN_MS).at(-1)?.seq ?? 0n) + 1n;
}

/** @internal How the base of a call stands: to the log first, and only then to the list in force. */
export function baseView(
  log: LogStore,
  now: number,
  named: SessionListBase | null,
  { current, known }: { readonly current?: StoredList; readonly known: bigint }
): BaseView {
  if (named === null) return { base: null, isFar: false };
  const { list_seq, write } = named;
  const isOfLog = named.log_id === log.id;
  if (isOfLog && list_seq > known + FAR) return { base: null, isFar: true };
  const isInLog = list_seq >= firstOf(log, now);
  const stands = isInLog && log.entries.find(({ seq }) => seq === list_seq)?.write === write;
  const recovery = log.recovery?.before === named.log_id ? log.recovery : undefined;
  if (!isOfLog && !stands && (recovery === undefined || list_seq > recovery.through))
    return {
      base: null,
      isFar: false,
      ...(isInLog
        ? { baseLoss: recovery === undefined ? unknownLoss(now) : { since: recovery.at } }
        : {}),
    };
  const inForce = current?.list.log_id === log.id ? current.list : undefined;
  const number = inForce?.list_seq ?? 0n;
  let isLost = isInLog && !stands;
  if (list_seq === number) isLost = write !== inForce?.write;
  else if (list_seq > number) isLost = current !== undefined || !stands;
  return {
    base: { log_id: log.id, list_seq, write },
    isFar: false,
    ...(isLost ? { baseLoss: unknownLoss(now) } : {}),
  };
}
