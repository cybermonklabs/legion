import { PROJECT_NAME_MAX } from "@legion/contracts/dispatch-api-constants";
import { parseGitHubRepository } from "@legion/contracts/github-repository-names";
import { Button, Field, Input } from "@legion/design/ui";
import type { Mutation, QueryKey } from "@tanstack/react-query";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useId, useState } from "react";

import { api, apiErrorMessage, type WriteBounds } from "../../api/client";
import { usePageRead } from "../../api/page-error";
import { findMutations, useKeyedMutationState } from "../../api/pending-writes";
import { projectDefaultAssigneesQuery, projectsQuery, whoAmIQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type {
  CreateProjectInput,
  Project,
  ProjectDefaultAssignee,
  ProjectV2,
} from "../../api/types";
import { armHeldClick, heldField, heldPress } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { PageError } from "../../components/PageError";
import { PeoplePicker, peopleWith } from "../../components/PeoplePicker";
import { QueryError } from "../../components/QueryError";
import { RefreshFailed } from "../../components/RefreshFailed";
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
  dangerText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { stoppedNote, writeFailure } from "../writes/keyed-write";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";
import { type KeyedPress, useKeyedWrite } from "../writes/useKeyedWrite";
import {
  NOT_OWNER_NAME,
  settingsFieldLabel,
  settingsFormListTrigger,
  settingsListText,
  settingsListTrigger,
} from "./classes";

export function ProjectsSection(): ReactNode {
  const queryClient = useQueryClient();
  const [projectKey, setProjectKey] = useState("");
  const [projectName, setProjectName] = useState("");
  const [projectAssignee, setProjectAssignee] = useState<string | null>(null);
  const projectSubmitGuard = useSubmitGuard();
  const projects = useQuery(projectsQuery());
  const projectsRead = usePageRead(projectsQuery().queryKey, projects);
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
  const defaultsRead = usePageRead(projectDefaultAssigneesQuery().queryKey, defaults);
  const defaultAssignees = new Map((defaults.data ?? []).map((row) => [row.project, row.assignee]));
  const defaultsUnread =
    defaultsRead.replaced ||
    (defaultsRead.error !== undefined &&
      projects.data?.some(({ key }) => !defaultAssignees.has(key)) === true);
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

      {projectsRead.kind === "loading" ? (
        <p className={`mt-6 ${textMutedOnCanvas}`}>Loading projects…</p>
      ) : null}
      {projectsRead.replaced ? (
        <div className="mt-6">
          <PageError message="Couldn't load projects." reads={[projectsRead]} />
        </div>
      ) : null}
      {projectsRead.replaced || projects.data === undefined ? null : (
        <>
          <RefreshFailed
            className="mt-6"
            reads={defaultsUnread ? [projectsRead] : [projectsRead, defaultsRead]}
            what="the projects"
          />
          <TableShell className="mt-6" holdsControls={projects.data.length > 0} label="Projects">
            <TableHead>
              <TableHeadCell>Key</TableHeadCell>
              <TableHeadCell>Name</TableHeadCell>
              <TableHeadCell>Default assignee</TableHeadCell>
              <TableHeadCell>Default repository</TableHeadCell>
              <TableHeadCell>Created</TableHeadCell>
            </TableHead>
            <TableBody>
              {projects.data.length === 0 ? (
                <TableEmpty colSpan={5}>No projects yet.</TableEmpty>
              ) : (
                projects.data.map((candidate) => (
                  <TableRow key={candidate.key}>
                    <TableCell tone="primary">
                      <code className="font-mono">{candidate.key}</code>
                    </TableCell>
                    <TableCell tone="secondary">{candidate.name}</TableCell>
                    <TableCell>
                      <DefaultAssigneeCell
                        project={candidate.key}
                        readFailed={defaultsUnread}
                        stored={defaultAssignees.get(candidate.key)}
                      />
                    </TableCell>
                    <TableCell>
                      <DefaultRepositoryCell
                        project={candidate.key}
                        stored={candidate.default_repo ?? null}
                      />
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
            person when its issue is unassigned or it is on a project document. A project's default
            repository is optional. An issue takes it when it and its parent issues name no
            repository.
          </p>
          {defaultsUnread ? (
            <div className="mt-4">
              <QueryError
                error={defaults.error}
                message="Couldn't load the default assignees."
                onRetry={() => void defaults.refetch()}
                reads={[defaultsRead]}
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
            <div className={settingsFieldLabel}>
              {}
              <span aria-hidden="true">Default assignee</span>
              {}
              <PersonSelect
                className={`w-full min-w-0 ${settingsFormListTrigger}`}
                disabled={createProject.isPending || newProjectAssignee === ""}
                label="Default assignee"
                onPick={setProjectAssignee}
                value={newProjectAssignee === "" ? undefined : newProjectAssignee}
              />
            </div>
            <Button
              onClick={armHeldClick}
              pending={createProject.isPending}
              type="submit"
              variant="primary"
            >
              {createProject.isPending ? "Creating project…" : "New project"}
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
      )}
    </section>
  );
}

function DefaultAssigneeCell({
  project,
  readFailed,
  stored,
}: {
  project: string;
  readFailed: boolean;
  stored: string | undefined;
}): ReactNode {
  const write = useDefaultAssigneeWrite(project);
  const unread = stored === undefined ? (readFailed ? "Unavailable" : "Loading…") : null;
  return (
    <>
      <DefaultAssigneeSelect
        assignee={write.shown?.value ?? stored}
        onPick={write.submit}
        project={project}
        unread={unread}
      />
      {write.refusal === null ? null : (
        <div className="mt-2">
          <QueryError message={write.refusal} onRetry={write.retry} retrying={write.pending} />
        </div>
      )}
    </>
  );
}

type SettingPick<TValue> = { value: TValue };

type SettingSuperseded = { superseded: true };

type SettingSave<TValue> = Mutation<
  ProjectV2 | SettingSuperseded | null,
  Error,
  KeyedPress<SettingPick<TValue>>
>;

interface ProjectSettingWrite<TValue> {
  pending: boolean;
  refusal: string | null;
  retry: () => void;
  shown: SettingPick<TValue> | undefined;
  submit: (value: TValue) => void;
}

function useProjectSettingWrite<TValue, TRows>({
  label,
  project,
  queryKey,
  save,
  setting,
  store,
  what,
}: {
  label: (value: TValue) => string;
  project: string;
  queryKey: QueryKey;
  save: (value: TValue, bounds: WriteBounds) => Promise<ProjectV2>;
  setting: string;
  store: (rows: TRows | undefined, saved: ProjectV2) => TRows | undefined;
  what: string;
}): ProjectSettingWrite<TValue> {
  const method = "PATCH";
  const queryClient = useQueryClient();
  const mutationKey = [`project-${setting}`, project];
  const mutation = useKeyedWrite<ProjectV2 | SettingSuperseded, SettingPick<TValue>>({
    mutationKey,
    scope: { id: `project-${setting}:${project}` },
    gcTime: Number.POSITIVE_INFINITY,
    inline: true,
    label: (pick) => label(pick.value),
    method,
    write: async (pick, bounds): Promise<ProjectV2 | SettingSuperseded> => {
      const waiting = findMutations(queryClient, { exact: true, mutationKey, status: "pending" });
      const last = waiting.at(-1) as SettingSave<TValue> | undefined;
      if (last?.state.variables?.variables !== pick) {
        return { superseded: true };
      }
      return save(pick.value, bounds);
    },
    onMutate: () => queryClient.cancelQueries({ queryKey }),
    onSuccess: (saved) => {
      if (saved === null || "superseded" in saved) {
        return;
      }
      replaceQueryData<TRows>(queryClient, queryKey, (rows) => store(rows, saved));
    },
    onSettled: (saved) => {
      const cache = queryClient.getMutationCache();
      for (const older of findMutations(queryClient, { exact: true, mutationKey })) {
        if (older.state.status !== "pending") {
          cache.remove(older);
        }
      }
      if (saved == null || !("superseded" in saved)) {
        void queryClient.invalidateQueries({ queryKey });
      }
    },
  });
  const saves = useKeyedMutationState({
    filters: { exact: true, mutationKey },
    select: (save) => {
      const { state } = save as SettingSave<TValue>;
      return { error: state.error, pick: state.variables?.variables, status: state.status };
    },
  });
  const pendingPicks = saves.filter((save) => save.status === "pending");
  const newest = saves.at(-1);
  const refused = newest?.status === "error" ? newest : undefined;
  const error = refused?.error ?? null;
  return {
    pending: pendingPicks.length > 0,
    refusal:
      error === null
        ? null
        : (stoppedNote({ error, method }, what, "saved") ??
          apiErrorMessage(error, `Couldn't update ${what}.`)),
    retry: () => {
      const newestSave = findMutations(queryClient, { exact: true, mutationKey }).at(-1) as
        | SettingSave<TValue>
        | undefined;
      const press = newestSave?.state.status === "error" ? newestSave.state.variables : undefined;
      if (press === undefined) {
        return;
      }
      if (!mutation.again(press)) {
        mutation.mutate({ value: press.variables.value });
      }
    },
    shown: pendingPicks.at(-1)?.pick,
    submit: (value) => mutation.mutate({ value }),
  };
}

function useDefaultAssigneeWrite(project: string): ProjectSettingWrite<string> {
  return useProjectSettingWrite<string, ProjectDefaultAssignee[]>({
    label: (assignee) => `${project}'s default assignee ${assignee}`,
    project,
    queryKey: projectDefaultAssigneesQuery().queryKey,
    save: (assignee, bounds) => api.patchProject(project, { default_assignee: assignee }, bounds),
    setting: "default-assignee",
    store: (rows, saved) => {
      const { default_assignee: assignee, key } = saved;
      if (rows === undefined || assignee === undefined) {
        return rows;
      }
      const others = rows.filter((row) => row.project !== key);
      return [...others, { assignee, project: key }];
    },
    what: "the default assignee",
  });
}

function DefaultAssigneeSelect({
  assignee,
  onPick,
  project,
  unread,
}: {
  assignee: string | undefined;
  onPick: (assignee: string) => void;
  project: string;
  unread: string | null;
}): ReactNode {
  return (
    <PersonSelect
      className={settingsListTrigger}
      disabled={unread !== null}
      label={`Default assignee of ${project}`}
      onPick={onPick}
      value={unread ?? assignee}
    />
  );
}

function PersonSelect({
  className,
  disabled,
  label,
  onPick,
  value,
}: {
  className: string;
  disabled: boolean;
  label: string;
  onPick: (login: string) => void;
  value: string | undefined;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const [wanted, setWanted] = useState(false);
  const onReach = () => setWanted(true);
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the handlers only start the people list's read when a reader reaches for the list's trigger, which is the button inside, so the wrapper needs no role of its own.
    <span onFocus={onReach} onPointerEnter={onReach} onTouchStart={onReach}>
      <PeoplePicker
        disabled={disabled}
        label={label}
        mode="single"
        onOpenChange={setOpen}
        onPick={(picked) => {
          if (picked !== value) onPick(picked);
        }}
        open={open}
        rows={(logins) => peopleWith(value, logins)}
        triggerClassName={className}
        triggerTextClassName={settingsListText}
        value={value}
        wanted={wanted}
      />
    </span>
  );
}

function DefaultRepositoryCell({
  project,
  stored,
}: {
  project: string;
  stored: string | null;
}): ReactNode {
  const write = useDefaultRepositoryWrite(project);
  const repo = write.shown === undefined ? stored : write.shown.value;
  const [draft, setDraft] = useState<string | null>(null);
  const [refused, setRefused] = useState(false);
  const [savedHere, setSavedHere] = useState(false);
  const refusalId = useId();
  const saveHeld = write.pending && draft === null;
  const submit = (value: string | null, saved: boolean) => {
    setDraft(null);
    setRefused(false);
    setSavedHere(saved);
    if (value !== repo) {
      write.submit(value);
    }
  };
  const save = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (draft === null) {
      return;
    }
    const typed = draft.trim();
    if (typed !== "" && parseGitHubRepository(typed) === undefined) {
      setRefused(true);
      return;
    }
    submit(typed === "" ? null : typed, true);
  };
  return (
    <>
      <form
        className="flex flex-wrap items-center gap-3 any-pointer-coarse:gap-y-4 md:any-pointer-coarse:gap-y-6"
        onSubmit={save}
      >
        <div className="w-48 min-w-0">
          <Field
            describedBy={refused ? refusalId : undefined}
            invalid={refused}
            label={`Default repository of ${project}`}
            labelHidden
          >
            <Input
              {...heldField(false)}
              autoComplete="off"
              mono
              onChange={(event) => {
                setDraft(event.target.value);
                setRefused(false);
              }}
              placeholder="None"
              spellCheck={false}
              title={(draft ?? repo ?? "") === "" ? undefined : (draft ?? repo ?? "")}
              value={draft ?? repo ?? ""}
            />
          </Field>
        </div>
        <Button
          aria-label={`${saveHeld && savedHere ? "Saving" : "Save"} the default repository of ${project}`}
          onClick={armHeldClick}
          pending={saveHeld}
          type="submit"
          variant="link"
        >
          {saveHeld && savedHere ? "Saving…" : "Save"}
        </Button>
        {repo === null ? null : (
          <Button
            aria-label={`Clear the default repository of ${project}`}
            onClick={heldPress(write.pending, () => submit(null, false)).onClick}
            pending={write.pending}
            variant="link-danger"
          >
            Clear
          </Button>
        )}
      </form>
      {refused ? (
        <p className={`mt-2 text-sm ${dangerText}`} id={refusalId} role="alert">
          {NOT_OWNER_NAME}
        </p>
      ) : null}
      {write.refusal === null ? null : (
        <div className="mt-2">
          <QueryError message={write.refusal} onRetry={write.retry} retrying={write.pending} />
        </div>
      )}
    </>
  );
}

function useDefaultRepositoryWrite(project: string): ProjectSettingWrite<string | null> {
  return useProjectSettingWrite<string | null, Project[]>({
    label: (repo) =>
      repo === null
        ? `${project}'s default repository cleared`
        : `${project}'s default repository ${repo}`,
    project,
    queryKey: projectsQuery().queryKey,
    save: (repo, bounds) => api.patchProject(project, { default_repository: repo }, bounds),
    setting: "default-repository",
    store: (rows, saved) =>
      rows?.map((row) =>
        row.key === saved.key ? withDefaultRepo(row, saved.default_repository) : row
      ),
    what: "the default repository",
  });
}

function withDefaultRepo(project: Project, repo: string | undefined): Project {
  const { default_repo: _previous, ...rest } = project;
  return repo === undefined ? rest : { ...rest, default_repo: repo };
}
