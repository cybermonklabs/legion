import { PROJECT_NAME_MAX } from "@legion/contracts/dispatch-api-constants";
import { parseGitHubRepository } from "@legion/contracts/github-repository-names";
import type { Mutation, QueryKey, QueryStatus } from "@tanstack/react-query";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useState } from "react";

import { api, apiErrorMessage, type WriteBounds } from "../../api/client";
import { useErrorReplaces } from "../../api/page-error";
import { findMutations, useKeyedMutationState } from "../../api/pending-writes";
import {
  projectDefaultAssigneesQuery,
  projectsQuery,
  usersQuery,
  whoAmIQuery,
} from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import { holdReadThrough } from "../../api/read-bound";
import type {
  CreateProjectInput,
  Project,
  ProjectDefaultAssignee,
  ProjectDefaultRepository,
} from "../../api/types";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { heldField, heldOrDisabled, heldPress } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { MultiSelect } from "../../components/MultiSelect";
import { QueryError, retryOver } from "../../components/QueryError";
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
import { dangerHoverText, textMutedOnCanvas, textPrimaryOnSurface } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  inputClasses,
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";
import { type KeyedPress, stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import {
  NOT_OWNER_NAME,
  settingsFieldLabel,
  settingsListText,
  settingsListTrigger,
  settingsMonoInput,
  settingsSubmitButton,
} from "./classes";

export function ProjectsSection(): ReactNode {
  const queryClient = useQueryClient();
  const [projectKey, setProjectKey] = useState("");
  const [projectName, setProjectName] = useState("");
  const [projectAssignee, setProjectAssignee] = useState<string | null>(null);
  const projectSubmitGuard = useSubmitGuard();
  const projects = useQuery(projectsQuery());
  const projectsReplaced = useErrorReplaces(projectsQuery().queryKey)(projects);
  const createProject = useKeyedWrite({
    inline: true,
    label: (input: CreateProjectInput) => `New project ${input.key}`,
    method: "POST",
    write: (input, bounds) => api.createProject(input, bounds),
    onSettled: () => projectSubmitGuard.release(),
    onSuccess: () => {
      const read = queryClient.invalidateQueries({ queryKey: projectsQuery().queryKey });
      void queryClient.invalidateQueries({ queryKey: projectDefaultAssigneesQuery().queryKey });
      setProjectKey("");
      setProjectName("");
      setProjectAssignee(null);
      return read;
    },
  });
  const defaults = useQuery(projectDefaultAssigneesQuery());
  const [wantUsers, setWantUsers] = useState(false);
  const users = useQuery({ ...usersQuery(), enabled: wantUsers });
  const defaultAssignees = new Map((defaults.data ?? []).map((row) => [row.project, row.assignee]));
  const logins = (users.data ?? []).map((user) => user.login);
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

  return (
    <section aria-labelledby="projects-heading">
      <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`} id="projects-heading">
        Projects
      </h2>
      <p className={`mt-1 text-sm ${textSecondaryOnCanvas}`}>
        Native issues are grouped under a project key, such as CORE-1.
      </p>

      {projects.isPending ? <p className={`mt-6 ${textMutedOnCanvas}`}>Loading projects…</p> : null}
      {projectsReplaced ? (
        <div className="mt-6">
          <QueryError
            message="Couldn't load projects."
            onRetry={() => void projects.refetch()}
            {...retryOver([projects])}
          />
        </div>
      ) : null}
      {projectsReplaced || projects.data === undefined ? null : (
        <>
          <RefreshFailed className="mt-6" reads={[projects]} what="the projects" />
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
                    <TableCell mono tone="primary">
                      {candidate.key}
                    </TableCell>
                    <TableCell tone="secondary">{candidate.name}</TableCell>
                    <TableCell>
                      <DefaultAssigneeCell
                        logins={logins}
                        onReach={() => setWantUsers(true)}
                        people={users.status}
                        project={candidate.key}
                        readFailed={defaults.isError}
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
          {defaults.isError ? (
            <div className="mt-4">
              <QueryError
                message="Couldn't load the default assignees."
                onRetry={() => void defaults.refetch()}
                retrying={defaults.isFetching}
              />
            </div>
          ) : null}

          {}
          <form
            className={`mt-6 grid gap-4 rounded-xl border p-4 sm:grid-cols-[1fr_2fr_1fr_auto] sm:items-end ${borderDefault}`}
            onSubmit={submitProject}
          >
            <label className={settingsFieldLabel} htmlFor="project-key">
              Key
              <input
                {...heldField(createProject.isPending)}
                className={settingsMonoInput}
                id="project-key"
                onChange={(event) => {
                  createProject.forgetUnanswered();
                  setProjectKey(event.target.value.trim().toUpperCase());
                }}
                placeholder="CORE"
                required
                title={projectKey === "" ? undefined : projectKey}
                value={projectKey}
              />
            </label>
            <label className={settingsFieldLabel} htmlFor="project-name">
              Name
              <input
                {...heldField(createProject.isPending)}
                className={`rounded-md px-3 py-2 text-ellipsis ${inputClasses(false)} ${textPrimaryOnSurface}`}
                id="project-name"
                maxLength={PROJECT_NAME_MAX}
                onChange={(event) => setProjectName(event.target.value)}
                placeholder="Core"
                required
                title={projectName === "" ? undefined : projectName}
                value={projectName}
              />
            </label>
            <div className={settingsFieldLabel}>
              {}
              <span aria-hidden="true">Default assignee</span>
              {}
              <PersonSelect
                className={`w-full min-w-0 ${settingsListTrigger}`}
                disabled={createProject.isPending || newProjectAssignee === ""}
                label="Default assignee"
                onPick={setProjectAssignee}
                onReach={() => setWantUsers(true)}
                options={assigneeOptions(
                  newProjectAssignee === "" ? undefined : newProjectAssignee,
                  logins
                )}
                people={users.status}
                value={newProjectAssignee === "" ? undefined : newProjectAssignee}
              />
            </div>
            <button
              {...heldOrDisabled(createProject.isPending, false)}
              className={settingsSubmitButton}
              type="submit"
            >
              New project
            </button>
          </form>
          {createProject.unanswered === undefined ? null : (
            <div className="mt-4">
              <LandedWithoutAnswer what={`Project ${createProject.unanswered.variables.key}`} />
            </div>
          )}
          {createProject.isError ? (
            <div className="mt-4">
              <QueryError
                message={
                  stoppedNote(createProject, "the new project", "made") ??
                  apiErrorMessage(createProject.error, "Couldn't create the project.")
                }
                onRetry={() => projectSubmitGuard.retryLast(createProject)}
                retrying={createProject.isPending}
              />
            </div>
          ) : null}
        </>
      )}
    </section>
  );
}

function assigneeOptions(
  selected: string | undefined,
  logins: readonly string[]
): readonly string[] {
  return selected === undefined || logins.includes(selected) ? logins : [selected, ...logins];
}

function DefaultAssigneeCell({
  logins,
  onReach,
  people,
  project,
  readFailed,
  stored,
}: {
  logins: readonly string[];
  onReach: () => void;
  people: QueryStatus;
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
        logins={logins}
        onPick={write.submit}
        onReach={onReach}
        people={people}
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

type SettingSave<TAnswer, TValue> = Mutation<
  TAnswer | SettingSuperseded | null,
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

function useProjectSettingWrite<TAnswer extends object, TValue, TRows>({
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
  save: (value: TValue, bounds: WriteBounds) => Promise<TAnswer>;
  setting: string;
  store: (rows: TRows | undefined, saved: TAnswer) => TRows | undefined;
  what: string;
}): ProjectSettingWrite<TValue> {
  const method = "PUT";
  const queryClient = useQueryClient();
  const mutationKey = [`project-${setting}`, project];
  const mutation = useKeyedWrite<TAnswer | SettingSuperseded, SettingPick<TValue>, WritePress>({
    mutationKey,
    scope: { id: `project-${setting}:${project}` },
    gcTime: Number.POSITIVE_INFINITY,
    inline: true,
    label: (pick) => label(pick.value),
    method,
    write: async (pick, bounds): Promise<TAnswer | SettingSuperseded> => {
      const waiting = findMutations(queryClient, { exact: true, mutationKey, status: "pending" });
      const last = waiting.at(-1) as SettingSave<TAnswer, TValue> | undefined;
      if (last?.state.variables?.variables !== pick) {
        return { superseded: true };
      }
      return save(pick.value, bounds);
    },
    onMutate: async () => {
      const press = pressOfWrite();
      await queryClient.cancelQueries({ queryKey });
      return press;
    },
    onSuccess: (saved) => {
      if (saved === null || "superseded" in saved) {
        return;
      }
      replaceQueryData<TRows>(queryClient, queryKey, (rows) => store(rows, saved));
    },
    onSettled: (saved, error, _pick, press) => {
      const cache = queryClient.getMutationCache();
      for (const older of findMutations(queryClient, { exact: true, mutationKey })) {
        if (older.state.status !== "pending") {
          cache.remove(older);
        }
      }
      if (saved == null || !("superseded" in saved)) {
        const read = queryClient.invalidateQueries({ queryKey });
        if (error === null) void holdReadThrough(queryClient, queryKey, read, press ?? null);
      }
    },
  });
  const saves = useKeyedMutationState({
    filters: { exact: true, mutationKey },
    select: (save) => {
      const { state } = save as SettingSave<TAnswer, TValue>;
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
        : error instanceof SendStoppedError
          ? stoppedWriteNote(what, "saved", { method, stopped: error })
          : apiErrorMessage(error, `Couldn't update ${what}.`),
    retry: () => {
      const newestSave = findMutations(queryClient, { exact: true, mutationKey }).at(-1) as
        | SettingSave<TAnswer, TValue>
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
  return useProjectSettingWrite<ProjectDefaultAssignee, string, ProjectDefaultAssignee[]>({
    label: (assignee) => `${project}'s default assignee ${assignee}`,
    project,
    queryKey: projectDefaultAssigneesQuery().queryKey,
    save: (assignee, bounds) => api.putProjectDefaultAssignee(project, { assignee }, bounds),
    setting: "default-assignee",
    store: (rows, saved) => {
      if (rows === undefined) {
        return rows;
      }
      const others = rows.filter((row) => row.project !== saved.project);
      return [...others, saved];
    },
    what: "the default assignee",
  });
}

function DefaultAssigneeSelect({
  assignee,
  logins,
  onPick,
  onReach,
  people,
  project,
  unread,
}: {
  assignee: string | undefined;
  logins: readonly string[];
  onPick: (assignee: string) => void;
  onReach: () => void;
  people: QueryStatus;
  project: string;
  unread: string | null;
}): ReactNode {
  return (
    <PersonSelect
      className={settingsListTrigger}
      disabled={unread !== null}
      label={`Default assignee of ${project}`}
      onPick={onPick}
      onReach={onReach}
      options={unread === null ? assigneeOptions(assignee, logins) : [unread]}
      people={people}
      value={unread ?? assignee}
    />
  );
}

function PersonSelect({
  className,
  disabled,
  label,
  onPick,
  onReach,
  options,
  people,
  value,
}: {
  className: string;
  disabled: boolean;
  label: string;
  onPick: (login: string) => void;
  onReach: () => void;
  options: readonly string[];
  people: QueryStatus;
  value: string | undefined;
}): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the handlers only start the people list's read when a reader reaches for the list's trigger, which is the button inside, so the wrapper needs no role of its own.
    <span onFocus={onReach} onPointerEnter={onReach} onTouchStart={onReach}>
      <MultiSelect
        disabled={disabled}
        emptyMessage={people === "pending" ? "Loading people…" : "Nobody matches that."}
        error={people === "error" ? "Could not load the people list." : null}
        label={label}
        mode="single"
        onOpenChange={setOpen}
        onPick={(picked) => {
          if (picked !== value) onPick(picked);
        }}
        open={open}
        options={options}
        searchLabel="Search people"
        triggerClassName={className}
        triggerTextClassName={settingsListText}
        value={value}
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
  const submit = (value: string | null) => {
    setDraft(null);
    setRefused(false);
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
    submit(typed === "" ? null : typed);
  };
  return (
    <>
      <form className="flex flex-wrap items-center gap-x-3 gap-y-2" onSubmit={save}>
        <input
          aria-invalid={refused || undefined}
          aria-label={`Default repository of ${project}`}
          autoComplete="off"
          className={`w-48 min-w-0 ${settingsMonoInput}`}
          {...heldField(false)}
          onChange={(event) => {
            setDraft(event.target.value);
            setRefused(false);
          }}
          placeholder="None"
          spellCheck={false}
          title={(draft ?? repo ?? "") === "" ? undefined : (draft ?? repo ?? "")}
          value={draft ?? repo ?? ""}
        />
        <button
          aria-label={`Save the default repository of ${project}`}
          className={`font-medium ${linkText} ${linkHoverText}`}
          {...heldOrDisabled(false, false)}
          type="submit"
        >
          Save
        </button>
        {repo === null ? null : (
          <button
            aria-label={`Clear the default repository of ${project}`}
            className={`font-medium ${dangerText} ${dangerHoverText}`}
            {...heldPress(write.pending, () => submit(null))}
            type="button"
          >
            Clear
          </button>
        )}
      </form>
      {refused ? (
        <p className={`mt-2 text-sm ${dangerText}`} role="alert">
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
  return useProjectSettingWrite<ProjectDefaultRepository, string | null, Project[]>({
    label: (repo) =>
      repo === null
        ? `${project}'s default repository cleared`
        : `${project}'s default repository ${repo}`,
    project,
    queryKey: projectsQuery().queryKey,
    save: (repo, bounds) => api.putProjectDefaultRepository(project, { repo }, bounds),
    setting: "default-repository",
    store: (rows, saved) =>
      rows?.map((row) => (row.key === saved.project ? withDefaultRepo(row, saved.repo) : row)),
    what: "the default repository",
  });
}

function withDefaultRepo(project: Project, repo: string | null): Project {
  const { default_repo: _previous, ...rest } = project;
  return repo === null ? rest : { ...rest, default_repo: repo };
}
