import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";

import { api } from "../../api/client";
import { projectsQuery } from "../../api/queries";
import { listFieldLabel } from "../../components/list-field-look";
import { MultiSelect } from "../../components/MultiSelect";
import { ProjectSelect } from "../../components/ProjectSelect";
import type { ActivityScope, SetActivityScope } from "./activity-address";

export const EVERY_ISSUE = "Every issue of the project";

export function ActivityScopePicker({
  onChange,
  scope,
}: {
  readonly onChange: SetActivityScope;
  readonly scope: ActivityScope;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const projects = useQuery(projectsQuery());
  const issues = useQuery({
    enabled: open && scope.project !== "",
    queryFn: () => api.listIssues({ open: true, project: scope.project }),
    queryKey: ["activity", "scope-issues", scope.project],
  });
  const titles = new Map((issues.data ?? []).map((issue) => [issue.key, issue.title]));
  const chosen = scope.root !== "" && !titles.has(scope.root) ? [scope.root] : [];
  const options = open && issues.isPending ? [] : ["", ...chosen, ...titles.keys()];
  return (
    <div className="flex w-full min-w-0 flex-nowrap items-end gap-2 @min-[40rem]/activity:w-auto">
      <ProjectSelect
        error={projects.isError ? "Could not load the projects." : null}
        label="Project"
        loading={projects.isPending}
        onChange={(project) => onChange({ project, root: "" })}
        projects={projects.data ?? []}
        value={scope.project}
      />
      <div className={listFieldLabel}>
        {}
        <span aria-hidden="true">Issue tree</span>
        <MultiSelect
          disabled={scope.project === ""}
          emptyMessage={issues.isPending ? "Loading issues…" : "No issue matches that."}
          error={issues.isError ? "Could not load the issues." : null}
          label="Issue tree"
          mode="single"
          onOpenChange={setOpen}
          onPick={(root) => onChange({ root })}
          open={open}
          optionLabel={(key) =>
            key === "" ? EVERY_ISSUE : `${key} · ${titles.get(key) ?? "Title not read"}`
          }
          options={options}
          searchLabel="Search issues by title or key"
          triggerAriaLabel="Choose an issue tree"
          triggerSizing="fill"
          value={scope.root}
        >
          {scope.root === "" ? EVERY_ISSUE : scope.root}
        </MultiSelect>
      </div>
    </div>
  );
}
