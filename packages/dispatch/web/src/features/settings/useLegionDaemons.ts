// Every project's Legion daemon, read one project at a time, and each project whose daemon
// Dispatch reads with no typed address. No route lists every project's daemon: the Legion routes
// allow one cross-project read, `GET /api/v2/legion/admission-blocks`. So the project list is read
// and then each project's `GET /api/v1/projects/{key}/legion/daemon`, each its own cache entry
// (`legionDaemonQuery`), so a write to one project's daemon changes that entry alone. A project
// that names no address, or whose address its daemon's first good answer to Dispatch's snapshot
// request retired, answers `null` there; the cross-project read (`legionAdmissionBlocksQuery`)
// names every project Dispatch reads a daemon of, so each project it names whose entry is `null`
// is one Dispatch reads over the bus with no typed address, a row with no setting.
import { useQueries, useQuery } from "@tanstack/react-query";

import { legionAdmissionBlocksQuery, legionDaemonQuery, projectsQuery } from "../../api/queries";
import type { LegionSetting, Project } from "../../api/types";

/** One project whose daemon Dispatch reads: its typed address (`setting`), or `null` for one it
 *  reads over the bus with no typed address - recorded from its daemon's snapshot with none, or
 *  with an address its daemon's first good snapshot answer retired. */
export interface LegionDaemonRow {
  readonly project: string;
  readonly setting: LegionSetting | null;
}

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

export function useLegionDaemons(): LegionDaemons {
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
  // A row for each project that names a typed address, and one for each project the cross-project
  // read names whose entry answered `null`: one the project list holds, so its entry was read.
  const rows =
    projects.isSuccess && entries !== undefined && read.isSuccess
      ? [
          ...[...entries.values()].flatMap((setting) =>
            setting === null ? [] : [{ project: setting.project, setting }]
          ),
          ...read.data.projects.flatMap(({ project }) =>
            entries.get(project) === null ? [{ project, setting: null }] : []
          ),
        ].sort((a, b) => (a.project < b.project ? -1 : a.project > b.project ? 1 : 0))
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
