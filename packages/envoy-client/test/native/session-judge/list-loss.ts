import type { HeartbeatMail, SessionList } from "@legion/contracts/envoy-native";
import type { Facts } from "./facts";
import type { Seen } from "./judge";

export interface ListEvidence {
  readonly list: SessionList;
  readonly write_id: string;
  readonly count: bigint;
}

export interface ListStores {
  readonly log?: ListEvidence;
  readonly records?: ListEvidence;
  readonly row?: ListEvidence;
}

/** @internal `at` is the newest call when the loss was seen. `isJoined` says that the page of a later read has named a gap that the host
 * had saved before the loss: without a `gap_id` the two losses look like one, and the host is not told again. */
export interface ListLoss {
  readonly list: ListEvidence;
  readonly savedBefore: ReadonlySet<string>;
  readonly at: number;
  readonly isJoined: boolean;
}

const lossOf = (list: ListEvidence, savedBefore: ReadonlySet<string>, at: number): ListLoss => ({
  list,
  savedBefore,
  at,
  isJoined: false,
});

/** @internal The page of this call has named these gaps, which the host had saved before. */
export const joinedLosses = (
  losses: readonly ListLoss[],
  call: number,
  named: ReadonlySet<string>
): readonly ListLoss[] =>
  losses.map((loss) =>
    call > loss.at && [...named].some((name) => loss.savedBefore.has(name))
      ? { ...loss, isJoined: true }
      : loss
  );

const survives = ({ log, records }: ListStores, { count, write_id }: ListEvidence): boolean =>
  [log, records].some(
    (entry) => entry !== undefined && (entry.write_id === write_id || entry.count > count)
  );

/** @internal Store observations retain each loss of a list that a previous heartbeat confirmed. A later write cannot
 * erase a loss already seen; only a newly saved gap can account for it. */
export function listsIn(before: Facts, stores: ListStores, { host }: Seen): Facts {
  const { listStores } = before;
  const isChanged =
    listStores?.log?.write_id !== stores.log?.write_id ||
    listStores?.records?.write_id !== stores.records?.write_id;
  const facts: Facts = {
    ...before,
    listStores: stores,
    gapsAtChange: isChanged ? host.gaps : before.gapsAtChange,
  };
  const confirmed = facts.confirmedList;
  if (confirmed === undefined || survives(stores, confirmed)) return facts;
  return {
    ...facts,
    confirmedList: undefined,
    lostLists: [...facts.lostLists, lossOf(confirmed, host.gaps, facts.newest)],
  };
}

/** @internal A heartbeat can confirm a list that is lost by the time that its answer comes. */
export function confirmedBy(facts: Facts, mail: HeartbeatMail | undefined): Facts {
  const { gapsAtChange, listStores = {}, lostLists } = facts;
  const { row } = listStores;
  if (
    mail?.state !== "known" ||
    !mail.list_read ||
    row === undefined ||
    row.list.log_id !== mail.log_id ||
    row.list.list_seq !== mail.list_seq
  )
    return facts;
  return survives(listStores, row)
    ? { ...facts, confirmedList: row }
    : { ...facts, lostLists: [...lostLists, lossOf(row, gapsAtChange, facts.newest)] };
}

export function listLosses(facts: Facts, { host }: Seen): readonly string[] {
  return facts.lostLists.some(
    ({ isJoined, savedBefore }) =>
      !isJoined && ![...host.gaps].some((name) => !savedBefore.has(name))
  )
    ? ["follows: a heartbeat-confirmed list was lost, and the host saved no gap"]
    : [];
}
