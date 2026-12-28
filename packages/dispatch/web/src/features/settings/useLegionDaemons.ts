import { useQueries, useQuery } from "@tanstack/react-query";

import { type PageRead, usePageReads } from "../../api/page-error";
import { legionDaemonQuery, projectsQuery } from "../../api/queries";
import type { LegionSetting, Project } from "../../api/types";

export interface LegionDaemons {
  readonly daemons: readonly LegionSetting[] | undefined;
  readonly projects: readonly Project[] | undefined;
  readonly isPending: boolean;
  readonly reads: readonly PageRead[];
  /** Whether the error of a read takes the list's place (`ReadState`). */
  readonly replaced: boolean;
}

export function useLegionDaemons(): LegionDaemons {
  const projects = useQuery(projectsQuery());
  const queries = projects.data?.map((project) => legionDaemonQuery(project.key)) ?? [];
  const settings = useQueries({ queries });
  const reads = usePageReads(
    [projectsQuery(), ...queries].map(({ queryKey }) => queryKey),
    [projects, ...settings]
  );
  const replaced = reads.some((read) => read.replaced);
  const isPending = !replaced && reads.some(({ kind }) => kind === "loading");
  const ready = !replaced && !isPending;
  return {
    daemons: ready
      ? settings
          .flatMap((setting) => (setting.data == null ? [] : [setting.data]))
          .sort((a, b) => (a.project < b.project ? -1 : a.project > b.project ? 1 : 0))
      : undefined,
    isPending,
    projects: ready ? projects.data : undefined,
    reads,
    replaced,
  };
}
