import { SESSION } from "../session-judge/context";
import type { ListEvidence } from "../session-judge/list-loss";
import type { StoredList } from "../session-mail/types";
import type { World } from "./world";

function evidence(stored: StoredList | undefined): ListEvidence | undefined {
  return stored === undefined
    ? undefined
    : {
        list: stored.list,
        write_id: stored.write_id,
        count: stored.count,
      };
}

/** @internal Reads the three independent witnesses of the session's list without adopting any one of them. */
export function observesLists(world: World): void {
  const { log, records, fanout } = world.own.plain;
  world.judge.listsIn(
    {
      log: evidence(log.lists.get(SESSION)),
      records: evidence(records.lists.get(SESSION)),
      row: evidence(fanout.rows.get(SESSION)),
    },
    world
  );
}
