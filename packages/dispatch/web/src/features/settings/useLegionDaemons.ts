import type { LegionSetting } from "@legion/contracts";
import type { ProjectV2 } from "@legion/contracts/dispatch-api-v2";
import { useQueries, useQuery } from "@tanstack/react-query";
import { errorWorthRetry } from "../../api/client";
import { legionDaemonQuery, projectsQuery } from "../../api/queries";

export interface LegionDaemons {
  readonly daemons: readonly LegionSetting[] | undefined;
  readonly projects: readonly ProjectV2[] | undefined;
  readonly error: unknown;
  readonly isPending: boolean;
  readonly isError: boolean;
  readonly isFetching: boolean;
  readonly retry: () => Promise<unknown>;
}

export function useLegionDaemons(): LegionDaemons {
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
      error: errorWorthRetry(
        results.filter((result) => result.isError).map((result) => result.error)
      ),
      isError: results.some((result) => result.isError),
      isFetching: results.some((result) => result.isFetching),
      isPending: results.some((result) => result.isPending),
      retryFailed: () =>
        Promise.all(results.filter((result) => result.isError).map((result) => result.refetch())),
    }),
  });
  const ready = projects.isSuccess && reads.daemons !== undefined;
  return {
    daemons: ready ? reads.daemons : undefined,
    error: projects.error ?? reads.error,
    isError: projects.isError || reads.isError,
    isFetching: projects.isFetching || reads.isFetching,
    isPending: projects.isPending || reads.isPending,
    projects: ready ? projects.data : undefined,
    retry: () => (projects.isError ? projects.refetch() : reads.retryFailed()),
  };
}
