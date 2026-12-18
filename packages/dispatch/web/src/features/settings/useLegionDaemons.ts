// Every project's Legion daemon, read one project at a time, and each project whose daemon
// Dispatch reads with no typed address. No route lists every project's daemon: the Legion routes
// allow one cross-project read, `GET /api/v2/legion/admission-blocks`. So the project list is read
// and then each project's `GET /api/v1/projects/{key}/legion/daemon`, each its own cache entry
// (`legionDaemonQuery`), so a write to one project's daemon changes that entry alone. A project
// that names no address, or whose address its daemon's first good answer to Dispatch's snapshot
// request retired, answers `null` there; the cross-project read (`legionAdmissionBlocksQuery`)
// names every project Dispatch reads a daemon of, so each project it names whose entry is `null`
// is one Dispatch reads over the bus with no typed address. A project a Remove on the page took
// off both reads keeps its row in its place, saying what became of the removal.
import { useQueries, useQuery } from "@tanstack/react-query";

import { legionAdmissionBlocksQuery, legionDaemonQuery, projectsQuery } from "../../api/queries";
import type { LegionSetting, Project } from "../../api/types";

/** A Remove pressed on the page: `out` until Dispatch answers it, `made` once it has. */
export type Removal = "out" | "made";

/** A project whose daemon Dispatch reads at the address a person typed (`setting`). */
interface AddressRow {
  readonly kind: "address";
  readonly project: string;
  readonly setting: LegionSetting;
}

/** A project whose daemon Dispatch reads over the bus with no typed address: recorded from its
 *  daemon's snapshot with none, or with an address its daemon's first good snapshot answer
 *  retired. */
interface BusRow {
  readonly kind: "bus";
  readonly project: string;
}

/** A project a Remove on the page took off the reads, in the place its row stood (`removal`). */
interface RemovedRow {
  readonly kind: "removed";
  readonly project: string;
  readonly removal: Removal;
}

/** A row of the daemons' table. */
export type LegionDaemonRow = AddressRow | BusRow | RemovedRow;

/** The daemons of every project, and the state of the reads behind them. `rows` and `projects`
 *  are set once every read has answered, `rows` by project key, as a list of settings was
 *  ordered. */
export interface LegionDaemons {
  readonly rows: readonly LegionDaemonRow[] | undefined;
  readonly projects: readonly Project[] | undefined;
  /** The project list, any one project's daemon or the projects Dispatch reads a daemon of is
   *  still being read for the first time. */
  readonly isPending: boolean;
  /** The project list, at least one project's daemon or the projects Dispatch reads a daemon of
   *  could not be read. */
  readonly isError: boolean;
  readonly isFetching: boolean;
  /** Reads again what failed: the project list, or each daemon whose read failed and the
   *  projects Dispatch reads a daemon of where that read failed. */
  readonly retry: () => void;
}

/** Every project's daemon, with a row in its place for each project in `removals` - each project
 *  a Remove on the page was pressed on - that the reads no longer list. A project they list again
 *  is drawn as they list it. */
export function useLegionDaemons(removals: ReadonlyMap<string, Removal>): LegionDaemons {
  const projects = useQuery(projectsQuery());
  const read = useQuery(legionAdmissionBlocksQuery());
  const keys = projects.data?.map((project) => project.key) ?? [];
  const reads = useQueries({
    queries: keys.map((key) => legionDaemonQuery(key)),
    combine: (results) => ({
      // Each project's entry by key, `null` for none, once every entry has answered.
      entries: results.every((result) => result.isSuccess)
        ? new Map(keys.map((key, at) => [key, results[at]?.data ?? null]))
        : undefined,
      isError: results.some((result) => result.isError),
      isFetching: results.some((result) => result.isFetching),
      isPending: results.some((result) => result.isPending),
      retryFailed: () => {
        for (const result of results) if (result.isError) void result.refetch();
      },
    }),
  });
  const entries = reads.entries;
  const rows =
    projects.isSuccess && entries !== undefined && read.isSuccess
      ? daemonRows(entries, read.data.projects, removals)
      : undefined;
  return {
    isError: projects.isError || reads.isError || read.isError,
    isFetching: projects.isFetching || reads.isFetching || read.isFetching,
    isPending: projects.isPending || reads.isPending || read.isPending,
    projects: rows === undefined ? undefined : projects.data,
    retry: () => {
      if (projects.isError) {
        void projects.refetch();
        return;
      }
      reads.retryFailed();
      if (read.isError) void read.refetch();
    },
    rows,
  };
}

/** The table's rows, by project key: one for each project whose entry (`entries`) names a typed
 *  address, one for each project the cross-project read names (`blocks`) whose entry answered
 *  `null` - one the project list holds, so its entry was read - and one in its place for each
 *  project in `removals` that neither lists. */
function daemonRows(
  entries: ReadonlyMap<string, LegionSetting | null>,
  blocks: readonly { readonly project: string }[],
  removals: ReadonlyMap<string, Removal>
): LegionDaemonRow[] {
  const listed: LegionDaemonRow[] = [
    ...[...entries.values()].flatMap((setting): LegionDaemonRow[] =>
      setting === null ? [] : [{ kind: "address", project: setting.project, setting }]
    ),
    ...blocks.flatMap(({ project }): LegionDaemonRow[] =>
      entries.get(project) === null ? [{ kind: "bus", project }] : []
    ),
  ];
  const shown = new Set(listed.map((row) => row.project));
  return [
    ...listed,
    ...[...removals].flatMap(([project, removal]): LegionDaemonRow[] =>
      shown.has(project) ? [] : [{ kind: "removed", project, removal }]
    ),
  ].sort((a, b) => (a.project < b.project ? -1 : a.project > b.project ? 1 : 0));
}
