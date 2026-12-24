import { useQueries, useQuery } from "@tanstack/react-query";

import { legionDaemonQuery, projectsQuery } from "../../api/queries";
import type { LegionSetting, Project } from "../../api/types";

export interface LegionDaemons {
  readonly daemons: readonly LegionSetting[] | undefined;
  readonly projects: readonly Project[] | undefined;
  readonly isPending: boolean;
  readonly isError: boolean;
  readonly isFetching: boolean;
  readonly retry: () => void;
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
      isError: results.some((result) => result.isError),
      isFetching: results.some((result) => result.isFetching),
      isPending: results.some((result) => result.isPending),
      retryFailed: () => {
        for (const result of results) if (result.isError) void result.refetch();
      },
    }),
  });
  const ready = projects.isSuccess && reads.daemons !== undefined;
  return {
    daemons: ready ? reads.daemons : undefined,
    isError: projects.isError || reads.isError,
    isFetching: projects.isFetching || reads.isFetching,
    isPending: projects.isPending || reads.isPending,
    projects: ready ? projects.data : undefined,
    retry: () => {
      if (projects.isError) {
        void projects.refetch();
        return;
      }
      reads.retryFailed();
    },
  };
}
