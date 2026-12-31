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
  readonly cameBy?: bigint;
  readonly gaps?: readonly string[];
}

/** @internal `at` is the newest call when the loss was seen. */
export interface ListLoss {
  readonly list: ListEvidence;
  readonly savedBefore: ReadonlySet<string>;
  readonly at: number;
}

const lossOf = (list: ListEvidence, savedBefore: ReadonlySet<string>, at: number): ListLoss => ({
  list,
  savedBefore,
  at,
});

const survives = ({ log, records }: ListStores, { count, write_id }: ListEvidence): boolean =>
  [log, records].some(
    (entry) => entry !== undefined && (entry.write_id === write_id || entry.count > count)
  );

function withoutPastStay(facts: Facts, { cameBy, gaps = [] }: ListStores): Facts {
  if (facts.listStores?.cameBy === cameBy) return facts;
  const isNoted = ({ savedBefore }: ListLoss) => gaps.some((name) => !savedBefore.has(name));
  return { ...facts, confirmedList: undefined, lostLists: facts.lostLists.filter(isNoted) };
}

/** @internal Store observations retain each loss of a list that a previous heartbeat confirmed. A later write cannot
 * erase a loss already seen; only a newly saved gap can account for it. */
export function listsIn(before: Facts, stores: ListStores, { host }: Seen): Facts {
  const { listStores } = before;
  const isChanged =
    listStores?.log?.write_id !== stores.log?.write_id ||
    listStores?.records?.write_id !== stores.records?.write_id;
  const facts: Facts = {
    ...withoutPastStay(before, stores),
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
    row.list.came_by !== listStores.cameBy ||
    row.list.log_id !== mail.log_id ||
    row.list.list_seq !== mail.list_seq ||
    row.list.write !== mail.list_write
  )
    return facts;
  return survives(listStores, row)
    ? { ...facts, confirmedList: row }
    : { ...facts, lostLists: [...lostLists, lossOf(row, gapsAtChange, facts.newest)] };
}

export function listLosses(facts: Facts, { host }: Seen): readonly string[] {
  return facts.lostLists.some(
    ({ savedBefore }) => ![...host.gaps].some((name) => !savedBefore.has(name))
  )
    ? ["follows: a heartbeat-confirmed list was lost, and the host saved no gap"]
    : [];
}
