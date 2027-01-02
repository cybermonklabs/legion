import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";

import { ApiError } from "../../api/client";
import { projectsQuery } from "../../api/queries";
import { listFieldLabel } from "../../components/list-field-look";
import { MultiSelect } from "../../components/MultiSelect";
import { ProjectSelect } from "../../components/ProjectSelect";
import { experimentListQuery } from "../activity-experiment/experiment-read";
import type { ActivityScope, SetActivityScope } from "./activity-address";
import { scopeIssuesQuery } from "./scope-issues";

export const EVERY_ISSUE = "Every issue of the project";
export const NO_EXPERIMENT = "No experiment: open issues";
export const EXPERIMENTS_OFF = "Experiments are off on this server.";

const NO_EXPERIMENT_FIELDS = { change: "", exp: "", vs: "" } as const;

export function ActivityScopePicker({
  finishedSince,
  onChange,
  scope,
}: {
  readonly finishedSince?: string | undefined;
  readonly onChange: SetActivityScope;
  readonly scope: ActivityScope;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const [experimentOpen, setExperimentOpen] = useState(false);
  const experiments = useQuery(
    experimentListQuery(scope, experimentOpen || scope.experiment.id !== "")
  );
  const experimentsOff = experiments.error instanceof ApiError && experiments.error.status === 404;
  const experimentIds = (experiments.data ?? []).map((row) => row.id);
  const shownExperiment =
    scope.experiment.id !== "" && !experimentIds.includes(scope.experiment.id)
      ? [scope.experiment.id]
      : [];
  const experimentOptions =
    experimentOpen && experiments.isPending ? [] : ["", ...shownExperiment, ...experimentIds];
  const projects = useQuery(projectsQuery());
  const issues = useQuery({
    ...scopeIssuesQuery(scope.project, scope.window, finishedSince),
    enabled: open && scope.project !== "",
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
        onChange={(project) => onChange({ ...NO_EXPERIMENT_FIELDS, project, root: "" })}
        projects={projects.data ?? []}
        value={scope.project}
      />
      <div className={listFieldLabel}>
        <span aria-hidden="true">Issue tree</span>
        <MultiSelect
          disabled={scope.project === ""}
          emptyMessage={issues.isPending ? "Loading issues…" : "No issue matches that."}
          error={issues.isError ? "Could not load the issues." : null}
          label="Issue tree"
          mode="single"
          onOpenChange={setOpen}
          onPick={(root) => onChange({ ...NO_EXPERIMENT_FIELDS, root })}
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
      <div className={listFieldLabel}>
        <span aria-hidden="true">Experiment</span>
        <MultiSelect
          disabled={scope.project === ""}
          emptyMessage={
            experiments.isPending ? "Loading experiments…" : "No experiment label in this window."
          }
          error={
            experimentsOff
              ? EXPERIMENTS_OFF
              : experiments.isError
                ? "Could not load the experiments."
                : null
          }
          label="Experiment"
          mode="single"
          onOpenChange={setExperimentOpen}
          onPick={(exp) =>
            onChange(exp === "" ? NO_EXPERIMENT_FIELDS : { change: "", exp, root: "", vs: "" })
          }
          open={experimentOpen}
          optionLabel={(id) => (id === "" ? NO_EXPERIMENT : id)}
          options={experimentOptions}
          searchLabel="Search experiments by ID"
          triggerAriaLabel="Choose an experiment"
          triggerSizing="fill"
          value={scope.experiment.id}
        >
          {scope.experiment.id === "" ? NO_EXPERIMENT : scope.experiment.id}
        </MultiSelect>
      </div>
    </div>
  );
}
