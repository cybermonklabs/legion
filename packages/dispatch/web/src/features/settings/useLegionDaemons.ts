import { useQueries, useQuery, useQueryClient } from "@tanstack/react-query";

import { errorReplaces, useErrorReplaces } from "../../api/page-error";
import { legionDaemonQuery, projectsQuery } from "../../api/queries";
import type { LegionSetting, Project } from "../../api/types";
import type { PageRead } from "../../components/RefreshFailed";

export interface LegionDaemons {
  readonly daemons: readonly LegionSetting[] | undefined;
  readonly projects: readonly Project[] | undefined;
  readonly isPending: boolean;
  readonly isFetching: boolean;
  readonly reads: readonly PageRead[];
  /** Whether the error of a read takes the list's place (`useErrorReplaces`). */
  readonly replaced: boolean;
  readonly retry: () => void;
}

export function useLegionDaemons(): LegionDaemons {
  const client = useQueryClient();
  const projects = useQuery(projectsQuery());
  const projectsReplaced = useErrorReplaces(projectsQuery().queryKey)(projects);
  const keys = projects.data?.map((project) => project.key) ?? [];
  const settings = useQueries({ queries: keys.map((key) => legionDaemonQuery(key)) });
  const replaced =
    projectsReplaced ||
    settings.some((setting, at) =>
      errorReplaces(client, legionDaemonQuery(keys[at] ?? "").queryKey, setting)
    );
  const isPending = projects.isPending || settings.some((setting) => setting.isPending);
  const ready = !replaced && !isPending;
  const reads = [projects, ...settings];
  return {
    daemons: ready
      ? settings
          .flatMap((setting) => (setting.data == null ? [] : [setting.data]))
          .sort((a, b) => (a.project < b.project ? -1 : a.project > b.project ? 1 : 0))
      : undefined,
    isFetching: reads.some((read) => read.isFetching),
    isPending,
    projects: ready ? projects.data : undefined,
    reads,
    replaced,
    retry: () => {
      for (const read of reads) if (read.isError) void read.refetch();
    },
  };
}
