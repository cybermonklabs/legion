import { spyOn } from "bun:test";
import type {
  ArchitectureSource,
  AuthenticatedUser,
  LegionSetting,
  Project,
} from "@legion/contracts";
import type { ProjectAccess, ProjectV2 } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { installTableBox } from "../../__tests__/table-box";
import { ApiError, api } from "../../api/client";
import type { ProjectDefaultAssignee } from "../../api/read-shapes";
import { KeymapProvider } from "../../components/KeymapProvider";
import { ProjectSettings } from "./ProjectSettings";

export const core: Project = {
  created_at: "2026-09-01T00:00:00Z",
  gated_steps: [],
  key: "CORE",
  name: "Core",
  open_asks: 0,
  proven_sessions: false,
};

export const coreDaemon: LegionSetting = {
  created_by: { id: "alice", kind: "user" },
  project: "CORE",
  state_url: "http://127.0.0.1:9731",
  updated_at: "2026-11-03T05:04:00Z",
};

export const coreRepository: ArchitectureSource = {
  branch: "main",
  components: 0,
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  enabled: true,
  last_commit: null,
  last_error: null,
  last_sync_at: null,
  project: "CORE",
  repo: "acme/core",
};

const publicCore: ProjectAccess = {
  groups: [],
  not_signed_in: [],
  owner: "alice",
  people: [],
  project: "CORE",
  slack_channels: [],
  slack_channels_changed_at: null,
  visibility: "public",
};

export type ProjectPatch = Parameters<typeof api.patchProject>[1];

export function patched({ default_repo: repo, ...row }: Project, patch: ProjectPatch): ProjectV2 {
  return {
    ...row,
    ...(repo === undefined ? {} : { default_repository: repo }),
    ...(patch.default_assignee == null ? {} : { default_assignee: patch.default_assignee }),
  };
}

export function projectServer(first: Project) {
  let row = { ...first };
  return {
    list: async (): Promise<Project[]> => [{ ...row }],
    patch: async (_project: string, input: ProjectPatch): Promise<ProjectV2> => {
      const { default_repo: _previous, ...rest } = row;
      const stored = input.default_repository?.toLowerCase();
      row = stored === undefined ? rest : { ...rest, default_repo: stored };
      return patched(row, input);
    },
  };
}

export function assigneeServer(initial: readonly ProjectDefaultAssignee[]) {
  let rows = initial.map((row) => ({ ...row }));
  const sent: string[] = [];
  let gate: Promise<void> | undefined;
  return {
    hold: (): (() => void) => {
      const { promise, resolve } = Promise.withResolvers<void>();
      gate = promise;
      return () => {
        gate = undefined;
        resolve();
      };
    },
    list: async (): Promise<ProjectDefaultAssignee[]> => rows.map((row) => ({ ...row })),
    patch: async (project: string, input: ProjectPatch): Promise<ProjectV2> => {
      const assignee = input.default_assignee;
      if (assignee == null) throw new Error("the patch names no default assignee");
      sent.push(assignee);
      await gate;
      rows = [...rows.filter((row) => row.project !== project), { assignee, project }];
      return patched({ ...core, key: project, name: project }, input);
    },
    rows: () => rows,
    sent,
  };
}

export function daemonServer(first: LegionSetting | null) {
  let row = first;
  return {
    get: async (): Promise<LegionSetting | null> => (row === null ? null : { ...row }),
    put: async (project: string, address: string): Promise<LegionSetting> => {
      row = { ...coreDaemon, project, state_url: address, updated_at: "2026-11-04T06:00:00Z" };
      return { ...row };
    },
    remove: async (): Promise<void> => {
      row = null;
    },
  };
}

export function repositoryServer(first: readonly ArchitectureSource[]) {
  let rows = first.map((row) => ({ ...row }));
  return {
    list: async (): Promise<ArchitectureSource[]> => rows.map((row) => ({ ...row })),
    put: async (
      project: string,
      repo: string,
      { branch }: { branch: string }
    ): Promise<ArchitectureSource> => {
      const saved = { ...coreRepository, branch, project, repo };
      rows = [...rows.filter((row) => row.repo !== repo), saved];
      return { ...saved };
    },
    remove: async (_project: string, repo: string): Promise<void> => {
      rows = rows.filter((row) => row.repo !== repo);
    },
    syncs:
      (synced: Partial<ArchitectureSource> = {}): typeof api.syncArchitectureSource =>
      async (_project, repo) => {
        rows = rows.map((row) => (row.repo === repo ? { ...row, ...synced } : row));
        const items = rows.filter((row) => row.repo === repo);
        if (items.length === 0) throw new ApiError(404, { code: "SOURCE_NOT_FOUND" });
        return { items, limit: 1, offset: 0, total: 1 };
      },
  };
}

export function drawSettings({
  access = async () => publicCore,
  assignees = async () => [{ assignee: "alice", project: "CORE" }],
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
  daemon = async () => null,
  human = true,
  limited = false,
  projects = async () => [core],
  repositories = async () => [],
  users = async () => [{ login: "alice" }, { login: "bob" }, { login: "carol" }],
}: {
  readonly access?: typeof api.getProjectAccess;
  readonly assignees?: typeof api.listProjectDefaultAssignees;
  readonly client?: QueryClient;
  readonly daemon?: typeof api.getLegionDaemon;
  readonly human?: boolean;
  readonly limited?: boolean;
  readonly projects?: typeof api.listProjects;
  readonly repositories?: typeof api.listProjectArchitectureSources;
  readonly users?: typeof api.listUsers;
} = {}) {
  const reads = {
    access: spyOn(api, "getProjectAccess").mockImplementation(access),
    assignees: spyOn(api, "listProjectDefaultAssignees").mockImplementation(assignees),
    daemon: spyOn(api, "getLegionDaemon").mockImplementation(daemon),
    me: spyOn(api, "getMe").mockResolvedValue({
      admin: false,
      cut: null,
      kind: "user",
      member_kind: limited ? "restricted" : "full",
      person: "alice",
      project: null,
      project_scope: null,
      scopes: [],
      service: null,
      session: null,
      sign_in_required: false,
    }),
    projects: spyOn(api, "listProjects").mockImplementation(projects),
    repositories: spyOn(api, "listProjectArchitectureSources").mockImplementation(repositories),
    users: spyOn(api, "listUsers").mockImplementation(users),
    whoAmI: spyOn(api, "whoAmI").mockResolvedValue(
      human
        ? { event_head: "0", kind: "user", login: "alice" }
        : ({ event_head: "0", kind: "agent", login: "alice" } as unknown as AuthenticatedUser)
    ),
  };
  const restoreBox = installTableBox();
  const open = (project = "CORE"): void => {
    render(
      <MemoryRouter initialEntries={[`/projects/${project}/settings`]}>
        <QueryClientProvider client={client}>
          <KeymapProvider>
            <main>
              <ProjectSettings project={project} />
            </main>
          </KeymapProvider>
        </QueryClientProvider>
      </MemoryRouter>
    );
  };
  open();
  return {
    client,
    leave: cleanup,
    open,
    reads,
    restore: () => {
      cleanup();
      client.clear();
      restoreBox();
      for (const read of Object.values(reads)) read.mockRestore();
    },
  };
}

export function setting(label: string): HTMLElement {
  const row = screen.getByText(label, { selector: "dt" }).parentElement;
  const value = row?.querySelector("dd");
  if (value == null) throw new Error(`the setting ${label} has no value`);
  return value;
}

export const inSetting = (label: string) => within(setting(label));
