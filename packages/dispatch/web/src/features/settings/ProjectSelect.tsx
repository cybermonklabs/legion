import { type ReactNode, useState } from "react";

import type { Project } from "../../api/types";
import { MultiSelect } from "../../components/MultiSelect";
import {
  settingsFieldLabel,
  settingsFormListTrigger,
  settingsListText,
} from "../../theme/settings-classes";
import { dangerText } from "../../theme/shell-classes";

export function ProjectSelect({
  disabled,
  label,
  onChange,
  projects,
  value,
}: {
  disabled?: boolean;
  label: string;
  onChange: (project: string) => void;
  projects: readonly Project[];
  value: string;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const labels = new Map(
    projects.map((candidate) => [candidate.key, `${candidate.key} · ${candidate.name}`])
  );
  return (
    <div className={settingsFieldLabel}>
      {}
      <span aria-hidden="true">{label}</span>
      <MultiSelect
        disabled={disabled}
        emptyMessage={projects.length > 0 ? "No project matches that." : "No projects yet"}
        label={label}
        mode="single"
        onOpenChange={setOpen}
        onPick={onChange}
        open={open}
        optionLabel={(key) => labels.get(key)}
        options={projects.map((candidate) => candidate.key)}
        searchLabel="Search projects"
        triggerClassName={settingsFormListTrigger}
        triggerTextClassName={settingsListText}
        value={value === "" ? undefined : value}
      >
        {value === "" ? "Choose a project" : undefined}
      </MultiSelect>
    </div>
  );
}

export function NoProjectPicked(): ReactNode {
  return (
    <p className={`mt-4 text-sm ${dangerText}`} role="alert">
      Choose a project.
    </p>
  );
}
