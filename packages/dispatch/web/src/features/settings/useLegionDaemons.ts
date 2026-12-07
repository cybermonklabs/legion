// Every project's Legion daemon, read one project at a time. No route lists them: R26 of
// dispatch://INFRA-979's spec allows one cross-project read, and that one is not this. So the
// project list is read and then each project's `GET /api/v1/projects/{key}/legion/daemon`, each
// its own cache entry (`legionDaemonQuery`), so a write to one project's daemon changes that entry
// alone. A project with no daemon answers `null` and is simply not among the daemons.
import { useQueries, useQuery } from "@tanstack/react-query";

import { legionDaemonQuery, projectsQuery } from "../../api/queries";
import { useReadRetries } from "../../api/read-retry";
import type { LegionSetting, Project } from "../../api/types";
import { standsFailed } from "../refs/reference-target";

/** The daemons of every project, and the state of the reads behind them. `daemons` and
 *  `projects` are set once every read has answered, `daemons` by project key, as a list of
 *  settings was ordered. */
export interface LegionDaemons {
  readonly daemons: readonly LegionSetting[] | undefined;
  readonly projects: readonly Project[] | undefined;
  /** The project list or any one project's daemon is still being read for the first time. */
  readonly isPending: boolean;
  /** The project list or at least one project's daemon could not be read. A read that failed
   *  holding no answer goes on counting while it is read again (`standsFailed`). */
  readonly isError: boolean;
  /** Whether the reader waits on a read of every one of those that failed (`useReadRetries`). */
  readonly retrying: boolean;
  /** Reads again what failed, as the reader's reads: the project list, or each daemon whose read
   *  failed. Each joins a read of it out and promotes it (`useReadRetries`). */
  readonly retry: () => void;
}

export function useLegionDaemons(): LegionDaemons {
  const retries = useReadRetries();
  const projects = useQuery(projectsQuery());
  const keys = projects.data?.map((project) => project.key) ?? [];
  const reads = useQueries({
    queries: keys.map((key) => legionDaemonQuery(key)),
    combine: (results) => ({
      daemons: results.every((result) => result.isSuccess)
        ? results
            .flatMap((result) => (result.data == null ? [] : [result.data]))
            .sort((a, b) => (a.project < b.project ? -1 : a.project > b.project ? 1 : 0))
        : undefined,
      // Each daemon whose read failed, by its project, with its own `refetch`, which is one
      // function for as long as the read is observed.
      failing: results.flatMap((result, index) =>
        result.isError || standsFailed(result)
          ? [{ isFetching: result.isFetching, key: keys[index] ?? "", refetch: result.refetch }]
          : []
      ),
      isPending: results.some((result) => result.isPending && !standsFailed(result)),
    }),
  });
  const projectsFailed = projects.isError || standsFailed(projects);
  const daemonsWaited =
    reads.failing.length > 0 &&
    reads.failing.every(({ isFetching, key }) =>
      retries.retrying(legionDaemonQuery(key).queryKey, isFetching)
    );
  const ready = projects.isSuccess && reads.daemons !== undefined;
  return {
    daemons: ready ? reads.daemons : undefined,
    isError: projectsFailed || reads.failing.length > 0,
    isPending: (projects.isPending && !projectsFailed) || reads.isPending,
    projects: ready ? projects.data : undefined,
    retry: () => {
      if (projectsFailed) {
        void retries.retry(projectsQuery().queryKey, projects.refetch);
        return;
      }
      for (const { key, refetch } of reads.failing) {
        void retries.retry(legionDaemonQuery(key).queryKey, refetch);
      }
    },
    retrying: projectsFailed
      ? retries.retrying(projectsQuery().queryKey, projects.isFetching)
      : daemonsWaited,
  };
}
