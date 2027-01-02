import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo, useRef, useState } from "react";
import { projectDefaultAssigneesQuery, projectsQuery } from "../../api/queries";
import { PLUS_GLYPH } from "../../components/bar-look";
import { barActionOrMoreIn, CONTROL, controlIn } from "../../components/control-names";
import { FactCell, ListTable, listTable, NameCell } from "../../components/ListTable";
import { PageTitle } from "../../components/PageHeader";
import { QueryError } from "../../components/QueryError";
import { useKeymapScope } from "../../hooks/keymap";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { useRetriedRead } from "../../hooks/useRetriedRead";
import { buildProjectPath } from "../refs/page-routes";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { NewProjectDialog } from "./NewProjectDialog";

const NEW_PROJECT = "New project";
const NONE = "None";

interface ProjectRow {
  readonly assignee: string;
  readonly key: string;
  readonly name: string;
  readonly repository: string;
}

const PROJECTS = listTable<ProjectRow>({
  address: { sorting: [{ desc: false, id: "name" }] },
  columns: [
    {
      by: (project) => project.key,
      cell: ({ row: { original: project } }) => <FactCell>{project.key}</FactCell>,
      header: "Key",
      id: "key",
      min: 84,
      pinned: true,
      size: 104,
      text: (project) => project.key,
    },
    {
      by: (project) => project.name.toLowerCase(),
      cell: ({ row: { original: project } }) => (
        <NameCell
          facts={[
            project.assignee === NONE ? "no default assignee" : project.assignee,
            ...(project.repository === NONE ? [] : [project.repository]),
          ]}
          name={project.name}
          to={buildProjectPath({ kind: "project", project: project.key })}
        />
      ),
      header: "Name",
      id: "name",
      min: 160,
      pinned: true,
      size: 320,
      text: (project) => project.name,
    },
    {
      by: (project) => project.assignee,
      cell: ({ row: { original: project } }) => <FactCell>{project.assignee}</FactCell>,
      group: (project) => project.assignee,
      header: "Default assignee",
      id: "assignee",
      min: 160,
      size: 280,
      values: (project) => [project.assignee],
    },
    {
      by: (project) => project.repository,
      cell: ({ row: { original: project } }) => <FactCell>{project.repository}</FactCell>,
      header: "Repository",
      id: "repository",
      min: 140,
      size: 280,
      values: (project) => [project.repository],
    },
  ],
  fills: "name",
  getRowId: (project) => project.key,
  id: "projects",
  many: "projects",
  matches: ({ assignee, key, name, repository }, search) =>
    [key, name, assignee, repository].join(" ").toLowerCase().includes(search.trim().toLowerCase()),
  one: "project",
});

export function ProjectsPage(): ReactNode {
  useDocumentTitle("Projects · Dispatch");
  useKeymapScope("project");
  const projects = useQuery(projectsQuery());
  const defaults = useQuery(projectDefaultAssigneesQuery());
  const { retry, retrying } = useRetriedRead(defaults);
  const [adding, setAdding] = useState(false);
  const section = useRef<HTMLElement>(null);
  const retryRef = useFocusHandOff(() =>
    section.current === null ? null : controlIn(section.current, CONTROL.dataTable)
  );
  const unnamed = defaults.isSuccess ? NONE : defaults.isError ? "Unavailable" : "Loading…";
  const rows = useMemo(() => {
    const assignees = new Map(defaults.data?.map((row) => [row.project, row.assignee]));
    return projects.data?.map((project) => ({
      assignee: assignees.get(project.key) ?? unnamed,
      key: project.key,
      name: project.name,
      repository: project.default_repo ?? NONE,
    }));
  }, [defaults.data, projects.data, unnamed]);
  return (
    <section ref={section}>
      <header className="flex items-center gap-2 md:min-h-12">
        <PageTitle>Projects</PageTitle>
      </header>
      <div className="mt-3">
        <ListTable
          actions={[{ icon: PLUS_GLYPH, label: NEW_PROJECT, onPress: () => setAdding(true) }]}
          empty={rows?.length === 0 ? "No projects yet." : "No projects match."}
          kind={PROJECTS}
          label="Projects"
          read={projects}
          rowLabel={(project) => `${project.key} ${project.name}`}
          rows={rows}
        >
          {defaults.isError || retrying ? (
            <QueryError
              error={defaults.error}
              failure={defaults.errorUpdateCount}
              message="Could not load the default assignees."
              onRetry={retry}
              retryName="Retry loading the default assignees"
              retryRef={retryRef}
              retrying={retrying}
            />
          ) : null}
        </ListTable>
      </div>
      {adding ? (
        <NewProjectDialog
          onClose={() => setAdding(false)}
          restoreFocusTo={() => barActionOrMoreIn(section.current, NEW_PROJECT) ?? undefined}
        />
      ) : null}
    </section>
  );
}
