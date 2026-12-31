import { SESSION } from "../session-judge/context";
import { gapName } from "../session-judge/host";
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
  const { cameBy, log, records, fanout } = world.own.plain;
  const gaps = records.sessions.get(SESSION)?.gaps ?? [];
  world.judge.listsIn(
    {
      log: evidence(log.lists.get(SESSION)),
      records: evidence(records.lists.get(SESSION)),
      row: evidence(fanout.rows.get(SESSION)),
      cameBy: cameBy.get(SESSION),
      gaps: gaps.flatMap((gap) => (gap.kind === "lost" ? [gapName(gap)] : [])),
    },
    world
  );
}
