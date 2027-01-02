import type { CreateProjectInput } from "@legion/contracts";
import { PROJECT_NAME_MAX } from "@legion/contracts/dispatch-api-constants";
import { Button, Field, Input } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useState } from "react";
import { api, apiErrorMessage } from "../../api/client";
import { projectDefaultAssigneesQuery, projectsQuery, whoAmIQuery } from "../../api/queries";
import { heldField } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { listFieldLabel } from "../../components/list-field-look";
import { PeoplePicker, peopleWith } from "../../components/PeoplePicker";
import { QueryError } from "../../components/QueryError";
import {
  TableBody,
  TableCell,
  TableEmpty,
  TableHead,
  TableHeadCell,
  TableRow,
  TableShell,
} from "../../components/TableShell";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { writeFailure } from "../writes/keyed-write";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";
import { useKeyedWrite } from "../writes/useKeyedWrite";

export function ProjectsSection(): ReactNode {
  const queryClient = useQueryClient();
  const [projectKey, setProjectKey] = useState("");
  const [projectName, setProjectName] = useState("");
  const [projectAssignee, setProjectAssignee] = useState<string | null>(null);
  const [assigneesOpen, setAssigneesOpen] = useState(false);
  const projectSubmitGuard = useSubmitGuard();
  const projects = useQuery(projectsQuery());
  const createProject = useKeyedWrite({
    inline: true,
    label: (input: CreateProjectInput) => `New project ${input.key}`,
    method: "POST",
    write: (input, bounds) => api.createProject(input, bounds),
    onSettled: () => projectSubmitGuard.release(),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: projectsQuery().queryKey });
      void queryClient.invalidateQueries({ queryKey: projectDefaultAssigneesQuery().queryKey });
      setProjectKey("");
      setProjectName("");
      setProjectAssignee(null);
    },
  });
  const defaults = useQuery(projectDefaultAssigneesQuery());
  const defaultAssignees = new Map((defaults.data ?? []).map((row) => [row.project, row.assignee]));
  const viewer = useQuery(whoAmIQuery()).data?.login;
  const newProjectAssignee = projectAssignee ?? viewer ?? "";
  const submitProject = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (projectKey === "" || projectName.trim() === "" || newProjectAssignee === "") return;
    projectSubmitGuard.guard(() =>
      createProject.mutate({
        default_assignee: newProjectAssignee,
        key: projectKey,
        name: projectName,
      })
    );
  };
  const createFailure = writeFailure(
    createProject,
    "the new project",
    "made",
    apiErrorMessage(createProject.error, "Couldn't create the project.")
  );

  return (
    <section aria-labelledby="projects-heading">
      <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`} id="projects-heading">
        Projects
      </h2>
      <p className={`mt-1 text-sm ${textSecondaryOnCanvas}`}>
        Native issues are grouped under a project key, such as CORE-1.
      </p>

      {projects.isPending ? <p className={`mt-6 ${textMutedOnCanvas}`}>Loading projects…</p> : null}
      {projects.isError ? (
        <div className="mt-6">
          <QueryError
            error={projects.error}
            message="Couldn't load projects."
            onRetry={() => projects.refetch()}
            retrying={projects.isFetching}
          />
        </div>
      ) : null}
      {projects.isSuccess ? (
        <>
          <TableShell className="mt-6" label="Projects">
            <TableHead>
              <TableHeadCell>Key</TableHeadCell>
              <TableHeadCell>Name</TableHeadCell>
              <TableHeadCell>Default assignee</TableHeadCell>
              <TableHeadCell>Created</TableHeadCell>
            </TableHead>
            <TableBody>
              {projects.data.length === 0 ? (
                <TableEmpty colSpan={4}>No projects yet.</TableEmpty>
              ) : (
                projects.data.map((candidate) => (
                  <TableRow key={candidate.key}>
                    <TableCell tone="primary">
                      <code className="font-mono">{candidate.key}</code>
                    </TableCell>
                    <TableCell tone="secondary">{candidate.name}</TableCell>
                    <TableCell tone="secondary">
                      {defaultAssignees.get(candidate.key) ??
                        (defaults.isError ? "Unavailable" : "Loading…")}
                    </TableCell>
                    <TableCell tone="muted">
                      <Timestamp at={candidate.created_at} />
                    </TableCell>
                  </TableRow>
                ))
              )}
            </TableBody>
          </TableShell>
          <p className={`mt-2 text-sm ${textSecondaryOnCanvas}`}>
            Every project names a default assignee, and it cannot be cleared. An issue created
            without an assignee or an explicit unassigned choice falls back to that person when no
            creator or parent takes it. A question without an explicit recipient also reaches that
            person when its issue is unassigned or it is on a project document. A project&apos;s tab
            Settings changes its default assignee and its default repository.
          </p>
          {defaults.isError ? (
            <div className="mt-4">
              <QueryError
                error={defaults.error}
                message="Couldn't load the default assignees."
                onRetry={() => defaults.refetch()}
                retrying={defaults.isFetching}
              />
            </div>
          ) : null}

          {}
          <form
            className={`mt-6 grid gap-4 rounded-lg border p-4 sm:grid-cols-[1fr_2fr_1fr_auto] sm:items-end ${borderDefault}`}
            onSubmit={submitProject}
          >
            <Field label="Key">
              <Input
                {...heldField(createProject.isPending)}
                mono
                onChange={(event) => {
                  createProject.forgetUnanswered();
                  setProjectKey(event.target.value.trim().toUpperCase());
                }}
                placeholder="CORE"
                required
                title={projectKey === "" ? undefined : projectKey}
                value={projectKey}
              />
            </Field>
            <Field label="Name">
              <Input
                {...heldField(createProject.isPending)}
                maxLength={PROJECT_NAME_MAX}
                onChange={(event) => setProjectName(event.target.value)}
                placeholder="Core"
                required
                title={projectName === "" ? undefined : projectName}
                value={projectName}
              />
            </Field>
            <div className={listFieldLabel}>
              {}
              <span aria-hidden="true">Default assignee</span>
              {}
              <PeoplePicker
                disabled={createProject.isPending || newProjectAssignee === ""}
                label="Default assignee"
                mode="single"
                onOpenChange={setAssigneesOpen}
                onPick={setProjectAssignee}
                open={assigneesOpen}
                rows={(logins) => peopleWith(newProjectAssignee, logins)}
                triggerSizing="fill"
                value={newProjectAssignee === "" ? undefined : newProjectAssignee}
              />
            </div>
            <Button pending={createProject.isPending} type="submit" variant="primary">
              New project
            </Button>
          </form>
          {createProject.unanswered === undefined ? null : (
            <div className="mt-4">
              <LandedWithoutAnswer what={`Project ${createProject.unanswered.variables.key}`} />
            </div>
          )}
          {createProject.isError ? (
            <div className="mt-4">
              <QueryError
                message={createFailure.message}
                onRetry={
                  createFailure.retryable
                    ? () => projectSubmitGuard.retryLast(createProject)
                    : undefined
                }
                retrying={createProject.isPending}
              />
            </div>
          ) : null}
        </>
      ) : null}
    </section>
  );
}
