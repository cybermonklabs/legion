import type { LegionSetting, Project } from "@legion/contracts";
import { useQueries, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { type PageRead, usePageRead, usePageReads } from "../../api/page-error";
import { legionDaemonQuery, projectsQuery } from "../../api/queries";

export interface LegionDaemons {
  readonly daemonReads: readonly PageRead[];
  readonly daemons: readonly LegionSetting[];
  readonly loading: boolean;
  readonly projects: readonly Project[] | undefined;
  readonly projectsRead: PageRead;
}

export function useLegionDaemons(): LegionDaemons {
  const projects = useQuery(projectsQuery());
  const projectsRead = usePageRead(projectsQuery().queryKey, projects);
  const queries = (projects.data ?? []).map(({ key }) => legionDaemonQuery(key));
  const settings = useQueries({ queries });
  const daemonReads = usePageReads(
    queries.map(({ queryKey }) => queryKey),
    settings
  );
  const loading = daemonReads.some(({ kind }) => kind === "loading");
  const [opened, setOpened] = useState(false);
  if (!opened && projects.data !== undefined && !loading) setOpened(true);
  return {
    daemonReads,
    daemons: settings
      .flatMap(({ data }, at) => (data == null || daemonReads[at]?.replaced ? [] : [data]))
      .sort((a, b) => (a.project < b.project ? -1 : a.project > b.project ? 1 : 0)),
    loading,
    projects: opened && !projectsRead.replaced ? projects.data : undefined,
    projectsRead,
  };
}
