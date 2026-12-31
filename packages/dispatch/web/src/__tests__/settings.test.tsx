import { beforeAll, expect, type Mock, spyOn, test } from "bun:test";
import { PROJECT_NAME_MAX } from "@legion/contracts/dispatch-api-constants";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the focus site below reaches the picker's people list without a press, which user-event has no form for
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { ApiError, api } from "../api/client";
import { projectDefaultAssigneesQuery } from "../api/queries";
import type { CreatedProject, Project, ProjectDefaultAssignee, ProjectV2 } from "../api/types";
import { App } from "../app";
import "../features/settings/SettingsPage";
import { warmMarkdownRenderer } from "../features/refs/markdown-engine";
import { noAnswer, refusal } from "./kept-page";
import { keyedAttempt } from "./keyed-attempt";
import { panelOf } from "./list-picks";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

// If this test fails because it is brittle, delete it.
test("a human creates a project from Settings and it appears in the project pickers", async () => {
  const user = userEvent.setup();
  const core: Project = {
    created_at: "2026-09-01T00:00:00Z",
    key: "CORE",
    name: "Core",
    open_asks: 0,
    gated_steps: [],
    proven_sessions: false,
  };
  const listed: Project = {
    created_at: "2026-09-10T00:00:00Z",
    key: "QA",
    name: "Quality",
    open_asks: 0,
    gated_steps: [],
    proven_sessions: false,
  };
  const created: CreatedProject = { ...listed, default_assignee: "alice" };
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([]);
  const getPushPublicKey = spyOn(api, "getPushPublicKey").mockResolvedValue({ public_key: null });
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue([]);
  const getCredentialPending = spyOn(api, "getCredentialPending").mockResolvedValue(null);
  const getCredentialCapabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
    dispatch_sign_in: false,
    machine_code_page: false,
  });
  const listProjectArchitectureSources = spyOn(
    api,
    "listProjectArchitectureSources"
  ).mockResolvedValue([]);
  const getLegionDaemon = spyOn(api, "getLegionDaemon").mockResolvedValue(null);
  const listDefaults = spyOn(api, "listProjectDefaultAssignees")
    .mockResolvedValueOnce([{ assignee: "alice", project: "CORE" }])
    .mockResolvedValue([
      { assignee: "alice", project: "CORE" },
      { assignee: "alice", project: "QA" },
    ]);
  const getDeliverySettings = spyOn(api, "getDeliverySettings").mockResolvedValue(null);
  const listProjects = spyOn(api, "listProjects")
    .mockResolvedValueOnce([core])
    .mockResolvedValueOnce([core, listed]);
  const createProject = spyOn(api, "createProject").mockResolvedValue(created);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  try {
    render(
      <MemoryRouter initialEntries={["/settings"]}>
        <QueryClientProvider client={queryClient}>
          <App />
        </QueryClientProvider>
      </MemoryRouter>
    );

    expect(await screen.findByRole("cell", { name: "CORE" })).toBeDefined();
    await user.click(screen.getByLabelText("Key"));
    await user.paste("qa");
    await user.click(screen.getByLabelText("Name"));
    await user.paste("Quality");
    expect(screen.getByLabelText("Name")).toHaveProperty("maxLength", PROJECT_NAME_MAX);
    expect(screen.getByLabelText("Default assignee").textContent).toBe("alice");
    await user.click(screen.getByRole("button", { name: "New project" }));

    await waitFor(() =>
      expect(createProject).toHaveBeenLastCalledWith(
        { default_assignee: "alice", key: "QA", name: "Quality" },
        keyedAttempt
      )
    );
    await waitFor(() => expect(listProjects).toHaveBeenCalledTimes(2));
    expect(await screen.findByRole("cell", { name: "QA" })).toBeDefined();
    const qa = await screen.findByLabelText("Default assignee of QA");
    await waitFor(() => expect(qa.textContent).toBe("alice"));
    expect(listDefaults).toHaveBeenCalledTimes(2);
    const project = screen.getByLabelText("Source project");
    await user.click(project);
    expect(
      within(panelOf(project)).getByRole("option", {
        name: "QA · Quality",
      })
    ).toBeDefined();
    expect(screen.getByLabelText("Key")).toHaveProperty("value", "");
  } finally {
    cleanup();
    queryClient.clear();
    whoAmI.mockRestore();
    listIssues.mockRestore();
    getPushPublicKey.mockRestore();
    getInbox.mockRestore();
    getMyState.mockRestore();
    listAgentTokens.mockRestore();
    getCredentialPending.mockRestore();
    getCredentialCapabilities.mockRestore();
    listProjectArchitectureSources.mockRestore();
    getLegionDaemon.mockRestore();
    listDefaults.mockRestore();
    getDeliverySettings.mockRestore();
    listProjects.mockRestore();
    createProject.mockRestore();
  }
});

// If this test fails because it is brittle, delete it.
test("creating a project with a taken key shows the server's error inline", async () => {
  const user = userEvent.setup();
  const core: Project = {
    created_at: "2026-09-01T00:00:00Z",
    key: "CORE",
    name: "Core",
    open_asks: 0,
    gated_steps: [],
    proven_sessions: false,
  };
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([]);
  const getPushPublicKey = spyOn(api, "getPushPublicKey").mockResolvedValue({ public_key: null });
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const listAgentTokens = spyOn(api, "listAgentTokens").mockResolvedValue([]);
  const getCredentialPending = spyOn(api, "getCredentialPending").mockResolvedValue(null);
  const getCredentialCapabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
    dispatch_sign_in: false,
    machine_code_page: false,
  });
  const listProjectArchitectureSources = spyOn(
    api,
    "listProjectArchitectureSources"
  ).mockResolvedValue([]);
  const getLegionDaemon = spyOn(api, "getLegionDaemon").mockResolvedValue(null);
  const listDefaults = spyOn(api, "listProjectDefaultAssignees").mockResolvedValue([]);
  const getDeliverySettings = spyOn(api, "getDeliverySettings").mockResolvedValue(null);
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([core]);
  const createProject = spyOn(api, "createProject").mockRejectedValue(
    new ApiError(409, { code: "PROJECT_EXISTS", error: "a project with this key already exists" })
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  try {
    render(
      <MemoryRouter initialEntries={["/settings"]}>
        <QueryClientProvider client={queryClient}>
          <App />
        </QueryClientProvider>
      </MemoryRouter>
    );

    expect(await screen.findByRole("cell", { name: "CORE" })).toBeDefined();
    await user.click(screen.getByLabelText("Key"));
    await user.paste("CORE");
    await user.click(screen.getByLabelText("Name"));
    await user.paste("Core Again");
    await user.click(screen.getByRole("button", { name: "New project" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "a project with this key already exists"
    );
  } finally {
    cleanup();
    queryClient.clear();
    whoAmI.mockRestore();
    listIssues.mockRestore();
    getPushPublicKey.mockRestore();
    getInbox.mockRestore();
    getMyState.mockRestore();
    listAgentTokens.mockRestore();
    getCredentialPending.mockRestore();
    getCredentialCapabilities.mockRestore();
    listProjectArchitectureSources.mockRestore();
    getLegionDaemon.mockRestore();
    listDefaults.mockRestore();
    getDeliverySettings.mockRestore();
    listProjects.mockRestore();
    createProject.mockRestore();
  }
});

function defaultAssigneeServer(initial: ProjectDefaultAssignee[]) {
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
    patch: async (
      project: string,
      { default_assignee: assignee }: { default_assignee?: string | null }
    ): Promise<ProjectV2> => {
      if (assignee == null) throw new Error("the patch names no default assignee");
      sent.push(assignee);
      await gate;
      rows = rows.filter((row) => row.project !== project);
      rows.push({ assignee, project });
      return {
        created_at: "2026-09-01T00:00:00Z",
        default_assignee: assignee,
        gated_steps: [],
        key: project,
        name: project,
        open_asks: 0,
        proven_sessions: false,
      };
    },
    rows: () => rows,
    sent,
  };
}

function renderSettings(projects: string[]): {
  done: () => void;
  leave: () => void;
  queryClient: QueryClient;
  reopen: () => void;
} {
  const stubs = [
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "getPushPublicKey").mockResolvedValue({ public_key: null }),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "listAgentTokens").mockResolvedValue([]),
    spyOn(api, "getCredentialPending").mockResolvedValue(null),
    spyOn(api, "getCredentialCapabilities").mockResolvedValue({
      dispatch_sign_in: false,
      machine_code_page: false,
    }),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
    spyOn(api, "getLegionDaemon").mockResolvedValue(null),
    spyOn(api, "getDeliverySettings").mockResolvedValue(null),
    spyOn(api, "listProjects").mockResolvedValue(
      projects.map((key) => ({
        created_at: "2026-09-01T00:00:00Z",
        key,
        name: key,
        open_asks: 0,
        gated_steps: [],
        proven_sessions: false,
      }))
    ),
  ];
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const page = (
    <MemoryRouter initialEntries={["/settings"]}>
      <QueryClientProvider client={queryClient}>
        <App />
      </QueryClientProvider>
    </MemoryRouter>
  );
  render(page);
  return {
    done: () => {
      cleanup();
      queryClient.clear();
      for (const stub of stubs) {
        stub.mockRestore();
      }
    },
    leave: cleanup,
    queryClient,
    reopen: () => {
      render(page);
    },
  };
}

const defaultAssigneeControl = (project: string): Promise<HTMLButtonElement> =>
  screen.findByLabelText<HTMLButtonElement>(`Default assignee of ${project}`);

async function listOffering(
  user: UserEvent,
  control: HTMLElement,
  login: string
): Promise<HTMLElement> {
  if (control.getAttribute("aria-expanded") !== "true") await user.click(control);
  const list = within(panelOf(control)).getByRole("listbox");
  await within(list).findByRole("option", { name: login });
  return list;
}

async function pickPerson(user: UserEvent, control: HTMLElement, login: string): Promise<void> {
  const list = await listOffering(user, control, login);
  await user.click(within(list).getByRole("option", { name: login }));
}

function offered(list: HTMLElement): string[] {
  return within(list)
    .getAllByRole("option")
    .map((option) =>
      [...option.children]
        .filter((part) => part.getAttribute("aria-hidden") !== "true")
        .map((part) => part.textContent)
        .join("")
    );
}

test("default assignee picks made while one is saving show, and only the newest follows the held save", async () => {
  const user = userEvent.setup();
  const server = defaultAssigneeServer([{ assignee: "alice@example.com", project: "CORE" }]);
  const listDefaults = spyOn(api, "listProjectDefaultAssignees").mockImplementation(server.list);
  const patchProject = spyOn(api, "patchProject").mockImplementation(server.patch);
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice@example.com" },
    { login: "bob@example.com" },
    { login: "carol@example.com" },
  ]);
  const { done } = renderSettings(["CORE"]);

  try {
    const control = await defaultAssigneeControl("CORE");
    await waitFor(() => expect(control.textContent).toBe("alice@example.com"));
    expect(control.disabled).toBe(false);
    expect(listUsers).not.toHaveBeenCalled();

    // focus alone starts the people read, before any press.
    fireEvent.focus(control);
    await waitFor(() => expect(listUsers).toHaveBeenCalledTimes(1));
    const list = await listOffering(user, control, "carol@example.com");
    expect(offered(list)).toEqual(["alice@example.com", "bob@example.com", "carol@example.com"]);

    const release = server.hold();
    await pickPerson(user, control, "bob@example.com");
    await waitFor(() => expect(control.textContent).toBe("bob@example.com"));
    await waitFor(() => expect(server.sent).toEqual(["bob@example.com"]));

    await pickPerson(user, control, "alice@example.com");
    await waitFor(() => expect(control.textContent).toBe("alice@example.com"));
    await pickPerson(user, control, "carol@example.com");
    await waitFor(() => expect(control.textContent).toBe("carol@example.com"));
    await act(async () => {});
    expect(patchProject).toHaveBeenCalledTimes(1);

    await act(async () => release());
    await waitFor(() => expect(server.sent).toEqual(["bob@example.com", "carol@example.com"]));
    await waitFor(() =>
      expect(server.rows()).toEqual([{ assignee: "carol@example.com", project: "CORE" }])
    );
    expect(patchProject).toHaveBeenCalledTimes(2);
    await waitFor(() => expect(control.textContent).toBe("carol@example.com"));

    expect(offered(await listOffering(user, control, "carol@example.com"))).toEqual([
      "alice@example.com",
      "bob@example.com",
      "carol@example.com",
    ]);
    expect(patchProject.mock.calls.map(([, input]) => input)).toEqual([
      { default_assignee: "bob@example.com" },
      { default_assignee: "carol@example.com" },
    ]);
  } finally {
    done();
    listDefaults.mockRestore();
    patchProject.mockRestore();
    listUsers.mockRestore();
  }
});

test("a default assignee picked after Settings is remounted supersedes the pick queued before, and follows the held save", async () => {
  const user = userEvent.setup();
  const server = defaultAssigneeServer([{ assignee: "alice@example.com", project: "CORE" }]);
  const listDefaults = spyOn(api, "listProjectDefaultAssignees").mockImplementation(server.list);
  const patchProject = spyOn(api, "patchProject").mockImplementation(server.patch);
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "bob@example.com" },
    { login: "carol@example.com" },
    { login: "dave@example.com" },
  ]);
  const { done, leave, reopen } = renderSettings(["CORE"]);

  try {
    let control = await defaultAssigneeControl("CORE");
    await waitFor(() => expect(control.disabled).toBe(false));
    await listOffering(user, control, "dave@example.com");

    const release = server.hold();
    await pickPerson(user, control, "bob@example.com");
    await waitFor(() => expect(server.sent).toEqual(["bob@example.com"]));
    await pickPerson(user, control, "carol@example.com");
    await waitFor(() => expect(control.textContent).toBe("carol@example.com"));

    leave();
    reopen();
    control = await defaultAssigneeControl("CORE");
    await waitFor(() => expect(control.textContent).toBe("carol@example.com"));

    await pickPerson(user, control, "dave@example.com");
    await waitFor(() => expect(control.textContent).toBe("dave@example.com"));
    await act(async () => {});
    expect(server.sent).toEqual(["bob@example.com"]);

    await act(async () => release());
    await waitFor(() => expect(server.sent).toEqual(["bob@example.com", "dave@example.com"]));
    await waitFor(() =>
      expect(server.rows()).toEqual([{ assignee: "dave@example.com", project: "CORE" }])
    );
    expect(patchProject).toHaveBeenCalledTimes(2);
    await waitFor(() => expect(control.textContent).toBe("dave@example.com"));
  } finally {
    done();
    listDefaults.mockRestore();
    patchProject.mockRestore();
    listUsers.mockRestore();
  }
});

test("a default assignee save refused while Settings is unmounted shows its reason when Settings is reopened", async () => {
  const user = userEvent.setup();
  const server = defaultAssigneeServer([{ assignee: "alice@example.com", project: "CORE" }]);
  const listDefaults = spyOn(api, "listProjectDefaultAssignees").mockImplementation(server.list);
  const refusal = Promise.withResolvers<ProjectV2>();
  const patchProject = spyOn(api, "patchProject")
    .mockReturnValueOnce(refusal.promise)
    .mockImplementation(server.patch);
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice@example.com" },
    { login: "bob@example.com" },
  ]);
  const { done, leave, reopen } = renderSettings(["CORE"]);

  try {
    let core = await defaultAssigneeControl("CORE");
    await waitFor(() => expect(core.textContent).toBe("alice@example.com"));
    await pickPerson(user, core, "bob@example.com");
    await waitFor(() => expect(patchProject).toHaveBeenCalledTimes(1));

    leave();
    await act(async () =>
      refusal.reject(
        new ApiError(400, {
          code: "ASSIGNEE_NOT_ALLOWED",
          error: "the default assignee save was refused",
        })
      )
    );
    reopen();

    core = await defaultAssigneeControl("CORE");
    const coreCell = within(core.closest("td") as HTMLElement);
    await waitFor(() =>
      expect(coreCell.getByRole("alert")).toHaveTextContent("the default assignee save was refused")
    );
    expect(core.textContent).toBe("alice@example.com");

    await user.click(coreCell.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(coreCell.queryByRole("alert")).not.toBeInTheDocument());
    await waitFor(() =>
      expect(server.rows()).toEqual([{ assignee: "bob@example.com", project: "CORE" }])
    );
    expect(patchProject.mock.calls).toEqual([
      ["CORE", { default_assignee: "bob@example.com" }, keyedAttempt],
      ["CORE", { default_assignee: "bob@example.com" }, keyedAttempt],
    ]);
    await waitFor(() => expect(core.textContent).toBe("bob@example.com"));
  } finally {
    done();
    listDefaults.mockRestore();
    patchProject.mockRestore();
    listUsers.mockRestore();
  }
});

test("a refused default assignee puts the row back, shows the server's reason in that row, and Retry resends it", async () => {
  const user = userEvent.setup();
  const server = defaultAssigneeServer([
    { assignee: "alice@example.com", project: "CORE" },
    { assignee: "alice@example.com", project: "OPS" },
  ]);
  const listDefaults = spyOn(api, "listProjectDefaultAssignees").mockImplementation(server.list);
  const patchProject = spyOn(api, "patchProject")
    .mockRejectedValueOnce(
      new ApiError(400, {
        code: "ASSIGNEE_NOT_ALLOWED",
        error: "bob@example.com has never signed in",
      })
    )
    .mockImplementation(server.patch);
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice@example.com" },
    { login: "bob@example.com" },
  ]);
  const { done } = renderSettings(["CORE", "OPS"]);

  try {
    const core = await defaultAssigneeControl("CORE");
    const ops = await defaultAssigneeControl("OPS");
    const coreCell = within(core.closest("td") as HTMLElement);
    const opsCell = within(ops.closest("td") as HTMLElement);
    await waitFor(() => expect(core.disabled).toBe(false));

    await pickPerson(user, core, "bob@example.com");
    await waitFor(() =>
      expect(coreCell.getByRole("alert")).toHaveTextContent("bob@example.com has never signed in")
    );
    expect(core.textContent).toBe("alice@example.com");

    await pickPerson(user, ops, "bob@example.com");
    await waitFor(() =>
      expect(server.rows()).toEqual([
        { assignee: "alice@example.com", project: "CORE" },
        { assignee: "bob@example.com", project: "OPS" },
      ])
    );
    expect(ops.textContent).toBe("bob@example.com");
    expect(opsCell.queryByRole("alert")).not.toBeInTheDocument();
    expect(coreCell.getByRole("alert")).toHaveTextContent("bob@example.com has never signed in");

    await user.click(coreCell.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(coreCell.queryByRole("alert")).not.toBeInTheDocument());
    expect(patchProject.mock.calls).toEqual([
      ["CORE", { default_assignee: "bob@example.com" }, keyedAttempt],
      ["OPS", { default_assignee: "bob@example.com" }, keyedAttempt],
      ["CORE", { default_assignee: "bob@example.com" }, keyedAttempt],
    ]);
    await waitFor(() => expect(core.textContent).toBe("bob@example.com"));
    expect(server.rows()).toContainEqual({ assignee: "bob@example.com", project: "CORE" });
  } finally {
    done();
    listDefaults.mockRestore();
    patchProject.mockRestore();
    listUsers.mockRestore();
  }
});

test("the Projects section says that the default assignees could not be loaded once Dispatch refuses them, not when a later read gets no answer", async () => {
  const listDefaults = spyOn(api, "listProjectDefaultAssignees").mockResolvedValue([
    { assignee: "alice@example.com", project: "CORE" },
  ]);
  const { done, queryClient } = renderSettings(["CORE"]);
  const unread = "Couldn't load the default assignees.";
  const readAgain = (error: Error) => {
    listDefaults.mockRejectedValue(error);
    return act(() =>
      queryClient.invalidateQueries({ queryKey: projectDefaultAssigneesQuery().queryKey })
    );
  };
  try {
    const control = await defaultAssigneeControl("CORE");
    await waitFor(() => expect(control.textContent).toBe("alice@example.com"));
    await readAgain(noAnswer());
    expect(control.textContent).toBe("alice@example.com");
    expect(screen.queryByText(unread)).toBeNull();

    await readAgain(refusal());
    expect(screen.getByText(unread)).toBeVisible();
  } finally {
    done();
    listDefaults.mockRestore();
  }
});

test("a project made while the default assignees cannot be read again says that its default is unavailable, with a Retry that brings it", async () => {
  const user = userEvent.setup();
  const listDefaults = spyOn(api, "listProjectDefaultAssignees").mockResolvedValue([
    { assignee: "alice@example.com", project: "CORE" },
  ]);
  const people = spyOn(api, "listUsers").mockResolvedValue([{ login: "alice@example.com" }]);
  const { done, queryClient } = renderSettings(["CORE"]);
  try {
    const core = await defaultAssigneeControl("CORE");
    await waitFor(() => expect(core.textContent).toBe("alice@example.com"));
    const [listed] = await api.listProjects();
    if (listed === undefined) throw new Error("no project is listed");
    (api.listProjects as Mock<typeof api.listProjects>).mockResolvedValue([
      listed,
      { ...listed, key: "OPS", name: "OPS" },
    ]);
    listDefaults.mockRejectedValue(noAnswer());
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["projects"] });
      await queryClient.invalidateQueries({ queryKey: projectDefaultAssigneesQuery().queryKey });
    });
    const made = await defaultAssigneeControl("OPS");
    const section = within(screen.getByRole("region", { name: "Projects" }));
    expect({
      core: core.textContent,
      fetching: queryClient.isFetching(),
      made: made.textContent,
    }).toEqual({
      core: "alice@example.com",
      fetching: 0,
      made: "Unavailable",
    });
    listDefaults.mockResolvedValue([
      { assignee: "alice@example.com", project: "CORE" },
      { assignee: "bob@example.com", project: "OPS" },
    ]);
    await user.click(section.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(made.textContent).toBe("bob@example.com"));
  } finally {
    done();
    people.mockRestore();
    listDefaults.mockRestore();
  }
});

test("a default assignee the page has not read is disabled and names nobody", async () => {
  const user = userEvent.setup();
  const read = Promise.withResolvers<ProjectDefaultAssignee[]>();
  const listDefaults = spyOn(api, "listProjectDefaultAssignees").mockReturnValueOnce(read.promise);
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([{ login: "alice@example.com" }]);
  const { done } = renderSettings(["CORE"]);

  try {
    const section = within(await screen.findByRole("region", { name: "Projects" }));
    const control = await defaultAssigneeControl("CORE");
    expect(control.disabled).toBe(true);
    expect(control.textContent).toBe("Loading…");

    await act(async () => read.reject(new ApiError(500, { code: "INTERNAL", error: "boom" })));
    await waitFor(() =>
      expect(section.getByRole("alert")).toHaveTextContent("Couldn't load the default assignees.")
    );
    expect(control.disabled).toBe(true);
    expect(control.textContent).toBe("Unavailable");

    listDefaults.mockResolvedValue([{ assignee: "alice@example.com", project: "CORE" }]);
    await user.click(section.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(control.disabled).toBe(false));
    expect(control.textContent).toBe("alice@example.com");
    expect(section.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    done();
    listDefaults.mockRestore();
    listUsers.mockRestore();
  }
});
