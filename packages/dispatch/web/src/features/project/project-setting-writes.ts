import type { Project } from "@legion/contracts";
import type { ProjectV2 } from "@legion/contracts/dispatch-api-v2";
import type { Mutation, QueryKey } from "@tanstack/react-query";
import { useQueryClient } from "@tanstack/react-query";
import { api, apiErrorMessage, type WriteBounds } from "../../api/client";
import { findMutations, useKeyedMutationState } from "../../api/pending-writes";
import { projectDefaultAssigneesQuery, projectsQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { ProjectDefaultAssignee } from "../../api/read-shapes";
import { stoppedNote } from "../writes/keyed-write";
import { type KeyedPress, useKeyedWrite } from "../writes/useKeyedWrite";

type SettingPick<TValue> = { value: TValue };

type SettingSuperseded = { superseded: true };

type SettingSave<TValue> = Mutation<
  ProjectV2 | SettingSuperseded | null,
  Error,
  KeyedPress<SettingPick<TValue>>
>;

export interface ProjectSettingWrite<TValue> {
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

export function useDefaultAssigneeWrite(project: string): ProjectSettingWrite<string> {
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

export function useDefaultRepositoryWrite(project: string): ProjectSettingWrite<string | null> {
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
