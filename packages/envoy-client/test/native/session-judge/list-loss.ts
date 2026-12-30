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

export interface ListLoss {
  readonly list: ListEvidence;
  readonly savedBefore: ReadonlySet<string>;
}

/** @internal Store observations retain each loss of a list that a previous heartbeat confirmed. A later write cannot
 * erase a loss already seen; only a newly saved gap can account for it. */
export function listsIn(facts: Facts, stores: ListStores, { host }: Seen): Facts {
  const confirmed = facts.confirmedList;
  if (confirmed === undefined) return { ...facts, listStores: stores };
  const survives = [stores.log, stores.records].some(
    (entry) =>
      entry !== undefined &&
      (entry.write_id === confirmed.write_id || entry.count > confirmed.count)
  );
  if (survives) return { ...facts, listStores: stores };
  return {
    ...facts,
    listStores: stores,
    confirmedList: undefined,
    lostLists: [...facts.lostLists, { list: confirmed, savedBefore: host.gaps }],
  };
}

export function confirmedBy(facts: Facts, mail: HeartbeatMail | undefined): Facts {
  const row = facts.listStores?.row;
  if (
    mail?.state !== "known" ||
    !mail.list_read ||
    row === undefined ||
    row.list.log_id !== mail.log_id ||
    row.list.list_seq !== mail.list_seq
  )
    return facts;
  return { ...facts, confirmedList: row };
}

export function listLosses(facts: Facts, { host }: Seen): readonly string[] {
  return facts.lostLists.some((loss) => ![...host.gaps].some((name) => !loss.savedBefore.has(name)))
    ? ["follows: a heartbeat-confirmed list was lost, and the host saved no gap"]
    : [];
}
