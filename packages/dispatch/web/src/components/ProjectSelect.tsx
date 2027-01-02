import type { Project } from "@legion/contracts";
import { type ReactNode, useState } from "react";
import { dangerText } from "../theme/shell-classes";
import { listFieldLabel } from "./list-field-look";
import { MultiSelect } from "./MultiSelect";

const LOADING = "Loading projects…";

export function ProjectSelect({
  disabled,
  error = null,
  held = false,
  label,
  loading = false,
  onChange,
  projects,
  value,
}: {
  disabled?: boolean;
  error?: string | null;
  held?: boolean;
  label: string;
  loading?: boolean;
  onChange: (project: string) => void;
  projects: readonly Project[];
  value: string;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const labels = new Map(
    projects.map((candidate) => [candidate.key, `${candidate.key} · ${candidate.name}`])
  );
  return (
    <div className={listFieldLabel}>
      {}
      <span aria-hidden="true">{label}</span>
      <MultiSelect
        ariaDisabled={held}
        disabled={disabled}
        emptyMessage={
          loading
            ? LOADING
            : error !== null || projects.length > 0
              ? "No project matches that."
              : "No projects yet"
        }
        error={error}
        label={label}
        mode="single"
        onOpenChange={(next) => setOpen(next && !held)}
        onPick={(picked) => {
          if (!held) onChange(picked);
        }}
        open={open}
        optionLabel={(key) => labels.get(key)}
        options={projects.map((candidate) => candidate.key)}
        searchLabel="Search projects"
        triggerSizing="fill"
        value={value === "" ? undefined : value}
      >
        {value !== "" ? undefined : loading ? LOADING : "Choose a project"}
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
