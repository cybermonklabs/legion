import { beforeAll, expect, jest, type Mock, spyOn, test } from "bun:test";
import type { AuthenticatedUser, Project } from "@legion/contracts";
import type { ProjectV2 } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the submit site below is a form submitted with no control pressed, which user-event has no form for
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { realClock, settle, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks, frameAndTasks } from "../../__tests__/frames";
import { expectWords, focusedName, pressHeld } from "../../__tests__/held-press";
import { expectKept, expectReplaced, noAnswer, refusal } from "../../__tests__/kept-page";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { lateEndings } from "../../__tests__/late-endings";
import { listOf, panelOf, pick, rows, textBoxes } from "../../__tests__/list-picks";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { TABLE_SHELL } from "../../__tests__/table-shell";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { projectDefaultAssigneesQuery, projectsQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import type { DispatchUser, ProjectDefaultAssignee } from "../../api/read-shapes";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { stoppedWriteNote } from "../writes/keyed-write";
import { ProjectsSection } from "./ProjectsSection";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const core: Project = {
  created_at: "2026-09-01T00:00:00Z",
  key: "CORE",
  name: "Core",
  open_asks: 0,
  gated_steps: [],
  proven_sessions: false,
};

type ProjectPatch = Parameters<typeof api.patchProject>[1];

function savedProject({ default_repo: repo, ...row }: Project, patch: ProjectPatch): ProjectV2 {
  return {
    ...row,
    ...(repo === undefined ? {} : { default_repository: repo }),
    ...(patch.default_assignee == null ? {} : { default_assignee: patch.default_assignee }),
  };
}

test("a create answered KEY_COMMITTED clears the form, says the project was made, and a second press sends nothing", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([core]);
  const listDefaults = spyOn(api, "listProjectDefaultAssignees").mockResolvedValue([]);
  const lostCreate = Promise.withResolvers<never>();
  const createProject = spyOn(api, "createProject").mockReturnValue(lostCreate.promise);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });

  try {
    render(
      <QueryClientProvider client={queryClient}>
        <ProjectsSection />
      </QueryClientProvider>
    );
    await screen.findByRole("cell", { name: "CORE" });
    const key = screen.getByLabelText<HTMLInputElement>("Key");
    await user.click(key);
    await user.paste("qa");
    await user.click(screen.getByLabelText("Name"));
    await user.paste("Quality");
    await user.click(screen.getByRole("button", { name: "New project" }));
    await act(async () => {
      lostCreate.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "already made" }));
    });

    const made = await screen.findByTestId("landed-without-answer");
    expect(made.textContent).toBe(
      "Project QA was made, but Dispatch lost its answer, so it may take a moment to appear."
    );
    expect(key.value).toBe("");
    expect(screen.getByLabelText<HTMLInputElement>("Name").value).toBe("");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    await waitFor(() => expect(listProjects.mock.calls.length).toBeGreaterThan(1));
    await waitFor(() => expect(listDefaults.mock.calls.length).toBeGreaterThan(1));

    // The form submitted with no control pressed: user-event has no form for submit.
    fireEvent.submit(key.closest("form") as HTMLFormElement);
    await tick(20);
    expect(createProject).toHaveBeenCalledTimes(1);
  } finally {
    realClock();
    cleanup();
    queryClient.clear();
    listProjects.mockRestore();
    listDefaults.mockRestore();
    createProject.mockRestore();
  }
});

test.each([
  { label: "Key", role: "textbox" },
  { label: "Name", role: "textbox" },
  { label: "New project", role: "button" },
] as const)(
  "$label, held while the create is out, keeps the focus, a second press sends nothing, and New project says Creating project… until the refusal",
  async ({ label, role }) => {
    const user = userEvent.setup();
    const listProjects = spyOn(api, "listProjects").mockResolvedValue([core]);
    const listDefaults = spyOn(api, "listProjectDefaultAssignees").mockResolvedValue([]);
    const refused = new ApiError(403, { code: "FORBIDDEN", error: "no" });
    const answer = Promise.withResolvers<never>();
    const createProject = spyOn(api, "createProject").mockReturnValue(answer.promise);
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });

    try {
      render(
        <QueryClientProvider client={queryClient}>
          <ProjectsSection />
        </QueryClientProvider>
      );
      await screen.findByRole("cell", { name: "CORE" });
      await user.click(screen.getByLabelText("Key"));
      await user.paste("qa");
      await user.click(screen.getByLabelText("Name"));
      await user.paste("Quality");
      const create = screen.getByRole("button", { name: "New project" });
      await pressHeld(user, screen.getByRole(role, { name: label }), {
        name: label,
        sent: () => createProject.mock.calls.length,
      });
      expect(create).toHaveAttribute("aria-busy", "true");
      expectWords(create, { words: "Creating project…" });

      await act(async () => answer.reject(refused));
      await waitFor(() => expect(create).not.toHaveAttribute("aria-disabled"));
      expectWords(create, { words: "New project" });
    } finally {
      await act(async () => answer.reject(refused));
      cleanup();
      queryClient.clear();
      listProjects.mockRestore();
      listDefaults.mockRestore();
      createProject.mockRestore();
    }
  }
);

function renderSection({
  readUsers = () => Promise.resolve([{ login: "alice" }, { login: "bob" }, { login: "carol" }]),
  whoAmI = () => Promise.resolve({ event_head: "0", kind: "user", login: "alice" }),
}: {
  readUsers?: () => Promise<DispatchUser[]>;
  whoAmI?: () => Promise<AuthenticatedUser>;
} = {}) {
  let defaults = [{ assignee: "alice", project: "CORE" }];
  const stubs = {
    createProject: spyOn(api, "createProject").mockImplementation(async (input) => ({
      ...core,
      default_assignee: input.default_assignee ?? "alice",
      key: input.key,
      name: input.name,
    })),
    listDefaults: spyOn(api, "listProjectDefaultAssignees").mockImplementation(
      async () => defaults
    ),
    listProjects: spyOn(api, "listProjects").mockResolvedValue([core]),
    listUsers: spyOn(api, "listUsers").mockImplementation(readUsers),
    patchProject: spyOn(api, "patchProject").mockImplementation(async (project, patch) => {
      const assignee = patch.default_assignee ?? "";
      defaults = [...defaults.filter((row) => row.project !== project), { assignee, project }];
      return savedProject({ ...core, key: project }, patch);
    }),
    whoAmI: spyOn(api, "whoAmI").mockImplementation(whoAmI),
  };
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={queryClient}>
      <main>
        <ProjectsSection />
        <button type="button">Next section</button>
      </main>
    </QueryClientProvider>
  );
  return {
    ...stubs,
    queryClient,
    done: () => {
      cleanup();
      queryClient.clear();
      for (const stub of Object.values(stubs)) stub.mockRestore();
    },
  };
}

test("the New project form's Default assignee list holds a text box that narrows the people, and a pick is who the project names", async () => {
  const user = userEvent.setup();
  const people = Promise.withResolvers<DispatchUser[]>();
  const view = renderSection({ readUsers: () => people.promise });
  try {
    await screen.findByRole("cell", { name: "CORE" });
    const trigger = screen.getByLabelText("Default assignee");
    await waitFor(() => expect(trigger).toHaveTextContent("alice"));
    const before = new Set(textBoxes());
    await user.click(trigger);
    const own = textBoxes().filter((box) => !before.has(box));
    expect(
      own,
      "the New project form's Default assignee list holds no text box of its own"
    ).toHaveLength(1);
    const list = listOf(own[0] as HTMLElement);
    await user.type(own[0] as HTMLElement, "car");
    expect(list).toHaveTextContent("Loading people…");

    await act(async () => {
      people.resolve([{ login: "alice" }, { login: "bob" }, { login: "carol" }]);
      await people.promise;
    });
    await waitFor(() => expect(rows(list)).toEqual(["carol"]));
    await user.keyboard("{Enter}");
    expect(trigger).toHaveFocus();
    expect(trigger).toHaveTextContent("carol");

    await user.click(screen.getByLabelText("Key"));
    await user.paste("qa");
    await user.click(screen.getByLabelText("Name"));
    await user.paste("Quality");
    await user.click(screen.getByRole("button", { name: "New project" }));
    await waitFor(() =>
      expect(view.createProject).toHaveBeenCalledWith(
        { default_assignee: "carol", key: "QA", name: "Quality" },
        keyedAttempt
      )
    );
  } finally {
    view.done();
  }
});

test("a project's Default assignee list holds a text box that narrows the people, and a pick saves the default", async () => {
  const user = userEvent.setup();
  const view = renderSection();
  try {
    const trigger = await screen.findByLabelText("Default assignee of CORE");
    await waitFor(() => expect(trigger).toHaveTextContent("alice"));
    const before = new Set(textBoxes());
    await user.click(trigger);
    const own = textBoxes().filter((box) => !before.has(box));
    expect(own, "the Default assignee of CORE list holds no text box of its own").toHaveLength(1);
    const list = listOf(own[0] as HTMLElement);
    await within(list).findByRole("option", { name: "carol" });
    await user.type(own[0] as HTMLElement, "bo");
    expect(rows(list)).toEqual(["bob"]);
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("listbox", { name: "Default assignee of CORE options" })).toBeNull();
    expect(trigger).toHaveFocus();
    expect(trigger).toHaveTextContent("alice");

    await user.click(trigger);
    await user.type(within(panelOf(trigger)).getByRole("combobox"), "bo");
    await user.keyboard("{Enter}");
    expect(trigger).toHaveFocus();
    await waitFor(() => expect(trigger).toHaveTextContent("bob"));
    await waitFor(() =>
      expect(view.patchProject).toHaveBeenCalledWith(
        "CORE",
        { default_assignee: "bob" },
        keyedAttempt
      )
    );
    expect(view.patchProject).toHaveBeenCalledTimes(1);
  } finally {
    view.done();
  }
});

test("a project's Default assignee list says the people could not be loaded, and a pick of the person it names saves nothing", async () => {
  const user = userEvent.setup();
  const view = renderSection({ readUsers: () => Promise.reject(new Error("people unreachable")) });
  try {
    const trigger = await screen.findByLabelText("Default assignee of CORE");
    await waitFor(() => expect(trigger).toHaveTextContent("alice"));
    await user.click(trigger);
    const panel = panelOf(trigger);
    expect(await within(panel).findByText("Could not load the people list.")).toBeTruthy();
    expect(within(panel).queryByText("Loading people…")).toBeNull();
    await user.click(within(panel).getByRole("option", { name: "alice" }));
    expect(trigger).toHaveFocus();
    await act(async () => {});
    expect(view.patchProject).not.toHaveBeenCalled();
  } finally {
    view.done();
  }
});

test("a later read of the default assignees that gets no answer keeps them and says so once, and Retry takes the line away", async () => {
  const user = userEvent.setup();
  const view = renderSection();
  const line = "Could not refresh the projects. Showing what was last loaded.";
  try {
    const assignee = await screen.findByLabelText("Default assignee of CORE");
    await waitFor(() => expect(assignee).toHaveTextContent("alice"));
    view.listDefaults.mockRejectedValueOnce(noAnswer());
    await act(async () => {
      await view.queryClient.invalidateQueries({
        queryKey: projectDefaultAssigneesQuery().queryKey,
      });
    });

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(line);
    expect(assignee).toHaveTextContent("alice");

    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.queryByText(line)).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(assignee).toHaveTextContent("alice");
    expect(document.body).not.toHaveFocus();
  } finally {
    view.done();
  }
});

test("New project keeps the focus, and its form, through its own refresh that gets no answer and its live event's read", async () => {
  const user = userEvent.setup();
  const read = Promise.withResolvers<Project[]>();
  const view = renderSection();
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const create = await screen.findByRole("button", { name: "New project" });
    await user.type(screen.getByLabelText("Key"), "WEB");
    await user.type(screen.getByLabelText("Name"), "Web");
    view.listProjects.mockReturnValueOnce(read.promise);
    act(() => create.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(view.listProjects).toHaveBeenCalledTimes(2));
    refreshQueries(view.queryClient, [{ queryKey: projectsQuery().queryKey }]);
    const eventRead = Promise.withResolvers<Project[]>();
    view.listProjects.mockReturnValueOnce(eventRead.promise);
    await act(async () => read.reject(noAnswer()));
    await waitFor(() => expect(view.listProjects).toHaveBeenCalledTimes(3));
    await afterFrameAndTasks();
    expectKept("the projects", create, "New project");

    await act(async () => eventRead.resolve([core, { ...core, key: "WEB", name: "Web" }]));
    await screen.findByText("WEB");
    await afterFrameAndTasks();
    expect(screen.queryByText(/Could not refresh the projects/)).toBeNull();
    expect(focusedName(create, "New project")).toBe("New project");
  } finally {
    read.resolve([core]);
    stopFixup();
    view.done();
  }
});

test("New project hands the focus on when Dispatch refuses the refresh after it", async () => {
  const user = userEvent.setup();
  const view = renderSection();
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const create = await screen.findByRole("button", { name: "New project" });
    await user.type(screen.getByLabelText("Key"), "WEB");
    await user.type(screen.getByLabelText("Name"), "Web");
    const read = Promise.withResolvers<Project[]>();
    view.listProjects.mockReturnValue(read.promise);
    act(() => create.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(view.listProjects).toHaveBeenCalledTimes(2));
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    await act(async () => read.reject(new ApiError(403, { error: "no" })));
    await screen.findByText("Couldn't load projects.");
    await afterFrameAndTasks();
    expect(create).not.toBeInTheDocument();
    expect(document.body).not.toHaveFocus();
  } finally {
    stopFixup();
    view.done();
  }
});

test("with no default assignee picked, New project files nothing", async () => {
  const user = userEvent.setup();
  const view = renderSection({ whoAmI: () => new Promise(() => {}) });
  try {
    await screen.findByRole("cell", { name: "CORE" });
    expect(screen.getByLabelText("Default assignee")).toBeDisabled();
    await user.click(screen.getByLabelText("Key"));
    await user.paste("qa");
    await user.click(screen.getByLabelText("Name"));
    await user.paste("Quality");
    await user.click(screen.getByRole("button", { name: "New project" }));
    await act(async () => {});
    expect(view.createProject, "a project was created naming nobody").not.toHaveBeenCalled();
  } finally {
    view.done();
  }
});

interface ProjectServer {
  list: () => Promise<Project[]>;
  patch: (project: string, input: ProjectPatch) => Promise<ProjectV2>;
}

function projectServer(initial: Project[]): ProjectServer {
  let rows = initial.map((row) => ({ ...row }));
  return {
    list: async () => rows.map((row) => ({ ...row })),
    patch: async (project, input) => {
      const { default_repo: _previous, ...rest } = rows.find(({ key }) => key === project) ?? core;
      const stored = input.default_repository?.toLowerCase();
      const row = stored === undefined ? rest : { ...rest, default_repo: stored };
      rows = rows.map((candidate) => (candidate.key === project ? row : candidate));
      return savedProject(row, input);
    },
  };
}

function renderOverServer(server: ProjectServer, defaults: ProjectDefaultAssignee[] = []) {
  const listProjects = spyOn(api, "listProjects").mockImplementation(server.list);
  const listDefaults = spyOn(api, "listProjectDefaultAssignees").mockResolvedValue(defaults);
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  render(
    <QueryClientProvider client={queryClient}>
      {}
      <main>
        <ProjectsSection />
      </main>
    </QueryClientProvider>
  );
  return {
    done: () => {
      cleanup();
      queryClient.clear();
      listProjects.mockRestore();
      listDefaults.mockRestore();
    },
    listProjects,
  };
}

const withDefault: Project[] = [
  { ...core, default_repo: "acme/widgets" },
  { ...core, key: "OPS", name: "Operations" },
];

const repositoryBox = (project: string): Promise<HTMLInputElement> =>
  screen.findByRole<HTMLInputElement>("textbox", { name: `Default repository of ${project}` });

test("the default repository cell reads the project's default, and None for a project with none", async () => {
  const { done } = renderOverServer(projectServer(withDefault));
  try {
    expect(await screen.findByRole("columnheader", { name: "Default repository" })).toBeDefined();
    const coreBox = await repositoryBox("CORE");
    expect(coreBox.value).toBe("acme/widgets");
    expect(
      screen.getByRole("button", { name: "Clear the default repository of CORE" })
    ).toBeDefined();
    const opsBox = await repositoryBox("OPS");
    expect(opsBox.value).toBe("");
    expect(opsBox.placeholder).toBe("None");
    expect(
      screen.queryByRole("button", { name: "Clear the default repository of OPS" })
    ).not.toBeInTheDocument();
  } finally {
    done();
  }
});

test("the projects' box takes tabindex -1 while a project is listed, and none while there is none", async () => {
  const listed = renderOverServer(projectServer(withDefault));
  try {
    const coreBox = await repositoryBox("CORE");
    expect(coreBox.closest(TABLE_SHELL)?.getAttribute("tabindex")).toBe("-1");
  } finally {
    listed.done();
  }
  const none = renderOverServer(projectServer([]));
  try {
    const empty = await screen.findByText("No projects yet.");
    expect(empty.closest(TABLE_SHELL)?.hasAttribute("tabindex")).toBe(false);
  } finally {
    none.done();
  }
});

test("Save sends the typed owner/name to the project's default repository, and the cell reads what the server stored", async () => {
  const user = userEvent.setup();
  const server = projectServer(withDefault);
  const patch = spyOn(api, "patchProject").mockImplementation(server.patch);
  const { done, listProjects } = renderOverServer(server);
  try {
    const opsBox = await repositoryBox("OPS");
    await user.click(opsBox);
    await user.paste("Acme/Gadgets");
    const reads = listProjects.mock.calls.length;
    await user.click(screen.getByRole("button", { name: "Save the default repository of OPS" }));
    await waitFor(() =>
      expect(patch).toHaveBeenCalledWith(
        "OPS",
        { default_repository: "Acme/Gadgets" },
        keyedAttempt
      )
    );
    await waitFor(() => expect(opsBox.value).toBe("acme/gadgets"));
    await waitFor(() => expect(listProjects.mock.calls.length).toBeGreaterThan(reads));
    expect(
      await screen.findByRole("button", { name: "Clear the default repository of OPS" })
    ).toBeDefined();
    expect(patch).toHaveBeenCalledTimes(1);
  } finally {
    done();
    patch.mockRestore();
  }
});

test("Clear sends null, and the cell reads None", async () => {
  const user = userEvent.setup();
  const server = projectServer(withDefault);
  const patch = spyOn(api, "patchProject").mockImplementation(server.patch);
  const { done, listProjects } = renderOverServer(server);
  try {
    const coreBox = await repositoryBox("CORE");
    await waitFor(() => expect(coreBox.value).toBe("acme/widgets"));
    const reads = listProjects.mock.calls.length;
    await user.click(screen.getByRole("button", { name: "Clear the default repository of CORE" }));
    await waitFor(() =>
      expect(patch).toHaveBeenCalledWith("CORE", { default_repository: null }, keyedAttempt)
    );
    await waitFor(() => expect(coreBox.value).toBe(""));
    expect(coreBox.placeholder).toBe("None");
    await waitFor(() => expect(listProjects.mock.calls.length).toBeGreaterThan(reads));
    expect(
      screen.queryByRole("button", { name: "Clear the default repository of CORE" })
    ).not.toBeInTheDocument();
  } finally {
    done();
    patch.mockRestore();
  }
});

test("Clear the default repository of CORE hands the focus on at its press, and Save beside it is held with its own words", async () => {
  const user = userEvent.setup();
  const server = projectServer(withDefault);
  const write = Promise.withResolvers<void>();
  const patch = spyOn(api, "patchProject").mockImplementation(async (project, input) => {
    await write.promise;
    return server.patch(project, input);
  });
  const stopFixup = emulateChromiumFocusFixup();
  const { done } = renderOverServer(server);
  try {
    const pressed = await screen.findByRole("button", {
      name: "Clear the default repository of CORE",
    });
    const save = screen.getByRole("button", { name: "Save the default repository of CORE" });
    act(() => pressed.focus());
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(patch).toHaveBeenCalledWith("CORE", { default_repository: null }, keyedAttempt)
    );
    await waitFor(() => expect(pressed).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(save);
    expect(save).toHaveAttribute("aria-disabled", "true");
    expectWords(save, { name: "Save the default repository of CORE", words: "Save" });
  } finally {
    await act(async () => write.resolve());
    done();
    stopFixup();
    patch.mockRestore();
  }
});

test.each([
  ["Save", () => screen.getByRole("button", { name: "Save the default repository of CORE" })],
  ["Enter in the box", () => screen.getByLabelText("Default repository of CORE")],
] as const)(
  "%s keeps the focus, and the form, when the refresh after a default repository's save gets no answer, and hands it on when Dispatch refuses the next one",
  async (press, control) => {
    const user = userEvent.setup();
    const read = Promise.withResolvers<Project[]>();
    const server = projectServer(withDefault);
    const patch = spyOn(api, "patchProject").mockImplementation(server.patch);
    const stopFixup = emulateChromiumFocusFixup();
    const { done, listProjects } = renderOverServer(server);
    try {
      const box = await repositoryBox("CORE");
      await user.clear(box);
      await user.type(box, "acme/gadgets");
      const pressed = control();
      act(() => pressed.focus());
      listProjects.mockReturnValue(read.promise);
      await user.keyboard("{Enter}");
      await waitFor(() => expect(listProjects).toHaveBeenCalledTimes(2));
      await afterFrameAndTasks();
      expect(pressed).toHaveFocus();

      await act(async () => read.reject(noAnswer()));
      await afterFrameAndTasks();
      expectKept("the projects", pressed, press);

      const refused = Promise.withResolvers<Project[]>();
      listProjects.mockReturnValue(refused.promise);
      await user.clear(box);
      await user.type(box, "acme/widgets");
      act(() => pressed.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(listProjects).toHaveBeenCalledTimes(3));
      await afterFrameAndTasks();
      await afterFrameAndTasks();
      await act(async () => refused.reject(refusal()));
      await waitFor(() => expect(pressed).not.toBeInTheDocument());
      await afterFrameAndTasks();
      expectReplaced("Couldn't load projects.");
    } finally {
      read.resolve(withDefault);
      done();
      stopFixup();
      patch.mockRestore();
    }
  }
);

type ReachPress = (
  user: UserEvent,
  writes: {
    readonly create: Mock<typeof api.createProject>;
    readonly patch: Mock<typeof api.patchProject>;
  }
) => Promise<HTMLElement>;

async function heldAnswer<T>(answer: () => T | Promise<T>): Promise<T> {
  await frameAndTasks();
  await frameAndTasks();
  return answer();
}

const savedBefore = () =>
  heldAnswer<never>(() => {
    throw new ApiError(409, { code: "KEY_COMMITTED", error: "already made" });
  });

async function fillNewProject(user: UserEvent): Promise<HTMLElement> {
  await user.type(screen.getByLabelText("Key"), "WEB");
  await user.type(screen.getByLabelText("Name"), "Web");
  return screen.getByRole("button", { name: "New project" });
}

async function fillRepository(user: UserEvent): Promise<HTMLElement> {
  const field = await repositoryBox("CORE");
  await user.clear(field);
  await user.type(field, "acme/gadgets");
  return field;
}

async function typeAssignee(user: UserEvent): Promise<HTMLElement> {
  const trigger = screen.getByLabelText("Default assignee of CORE");
  await waitFor(() => expect(trigger).toHaveTextContent("alice"));
  act(() => trigger.focus());
  await user.keyboard("{Enter}");
  const panel = within(panelOf(trigger));
  await panel.findByRole("option", { name: "bob" });
  await user.keyboard("bo");
  return panel.getByRole("combobox");
}

const PRESSES_READ_AFTER: readonly (readonly [string, number, ReachPress])[] = [
  ["New project", 403, fillNewProject],
  [
    "Save of a default repository",
    404,
    async (user) => {
      await fillRepository(user);
      return screen.getByRole("button", { name: "Save the default repository of CORE" });
    },
  ],
  ["Enter in a default repository's box", 403, fillRepository],
  [
    "New project, saved before,",
    404,
    (user, { create }) => {
      create.mockImplementation(savedBefore);
      return fillNewProject(user);
    },
  ],
  [
    "Enter in the new project's Key",
    403,
    async (user) => {
      await fillNewProject(user);
      return screen.getByLabelText("Key");
    },
  ],
  [
    "Enter in the new project's Name",
    404,
    async (user) => {
      await fillNewProject(user);
      return screen.getByLabelText("Name");
    },
  ],
  [
    "Clear of a default repository",
    403,
    async () => screen.getByRole("button", { name: "Clear the default repository of CORE" }),
  ],
  [
    "Retry of a refused new project",
    404,
    async (user, { create }) => {
      create.mockRejectedValueOnce(refusal());
      await user.click(await fillNewProject(user));
      return screen.findByRole("button", { name: "Retry" });
    },
  ],
  [
    "Retry of a refused default repository",
    403,
    async (user, { patch }) => {
      patch.mockRejectedValueOnce(refusal());
      await user.click(
        screen.getByRole("button", { name: "Clear the default repository of CORE" })
      );
      return screen.findByRole("button", { name: "Retry" });
    },
  ],
  [
    "a picked default assignee, saved before,",
    404,
    (user, { patch }) => {
      patch.mockImplementation(savedBefore);
      return typeAssignee(user);
    },
  ],
  [
    "Retry of a refused default assignee, saved before,",
    403,
    async (user, { patch }) => {
      patch.mockRejectedValueOnce(refusal()).mockImplementation(savedBefore);
      await typeAssignee(user);
      await user.keyboard("{Enter}");
      return screen.findByRole("button", { name: "Retry" });
    },
  ],
];

test.each(PRESSES_READ_AFTER)(
  "%s hands the focus to the error's place when Dispatch answers the read after it with %i",
  async (_press, status, reach) => {
    const user = userEvent.setup();
    const read = Promise.withResolvers<Project[]>();
    const server = projectServer(withDefault);
    const writes = {
      create: spyOn(api, "createProject").mockImplementation(({ key, name }) =>
        heldAnswer(() => ({ ...core, default_assignee: "alice", key, name }))
      ),
      patch: spyOn(api, "patchProject").mockImplementation((project, input) =>
        heldAnswer(() => server.patch(project, input))
      ),
    };
    const people = spyOn(api, "listUsers").mockResolvedValue([
      { login: "alice" },
      { login: "bob" },
    ]);
    const stopFixup = emulateChromiumFocusFixup();
    const { done, listProjects } = renderOverServer(server, [
      { assignee: "alice", project: "CORE" },
    ]);
    try {
      await repositoryBox("CORE");
      const pressed = await reach(user, writes);
      await afterFrameAndTasks();
      const reads = listProjects.mock.calls.length;
      listProjects.mockReturnValue(read.promise);
      act(() => pressed.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(listProjects.mock.calls.length).toBeGreaterThan(reads));
      await afterFrameAndTasks();
      await afterFrameAndTasks();
      await act(async () => read.reject(new ApiError(status, { error: "not yours" })));
      await screen.findByText("Couldn't load projects.");
      await afterFrameAndTasks();
      expectReplaced("Couldn't load projects.");
    } finally {
      done();
      stopFixup();
      for (const stub of [...Object.values(writes), people]) stub.mockRestore();
    }
  }
);

test("Clear the default repository of CORE, held while a save is out, keeps the focus, and a press sends nothing", async () => {
  const server = projectServer(withDefault);
  const write = Promise.withResolvers<void>();
  const patch = spyOn(api, "patchProject").mockImplementation(async (project, input) => {
    await write.promise;
    return server.patch(project, input);
  });
  const { done } = renderOverServer(server);
  const user = userEvent.setup();
  try {
    const box = await repositoryBox("CORE");
    await user.clear(box);
    await user.type(box, "acme/gadgets");
    const name = "Clear the default repository of CORE";
    const clear = screen.getByRole("button", { name });
    await pressHeld(user, clear, { name, sent: () => patch.mock.calls.length, start: box });
    expect(clear).toHaveAttribute("aria-busy", "true");
    expect(box.value).toBe("acme/gadgets");
  } finally {
    await act(async () => write.resolve());
    done();
    patch.mockRestore();
  }
});

test("a newer default repository typed while a save is out makes Save usable again, and it is sent after the first", async () => {
  const server = projectServer(withDefault);
  const write = Promise.withResolvers<void>();
  const patch = spyOn(api, "patchProject").mockImplementation(async (project, input) => {
    await write.promise;
    return server.patch(project, input);
  });
  const { done } = renderOverServer(server);
  const user = userEvent.setup();
  const busy = { name: "Saving the default repository of CORE", words: "Saving…" };
  const idle = { name: "Save the default repository of CORE", words: "Save" };
  try {
    const box = await repositoryBox("CORE");
    const save = screen.getByRole("button", { name: idle.name });
    await user.clear(box);
    await user.type(box, "acme/gadgets{Enter}");
    await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
    expectWords(save, busy);

    await user.type(box, "-two");
    expect(save).not.toHaveAttribute("aria-disabled");
    expectWords(save, idle);
    await user.click(save);
    expectWords(save, busy);
    expect(patch).toHaveBeenCalledTimes(1);

    await act(async () => write.resolve());
    await waitFor(() => expect(save).not.toHaveAttribute("aria-disabled"));
    expectWords(save, idle);
    expect(box.value).toBe("acme/gadgets-two");
    expect(patch.mock.calls.map(([, input]) => input)).toEqual([
      { default_repository: "acme/gadgets" },
      { default_repository: "acme/gadgets-two" },
    ]);
  } finally {
    await act(async () => write.resolve());
    done();
    patch.mockRestore();
  }
});

test("a default repository that is not owner/name is refused at the box and sends nothing", async () => {
  const user = userEvent.setup();
  const patch = spyOn(api, "patchProject");
  const { done } = renderOverServer(projectServer(withDefault));
  try {
    const opsBox = await repositoryBox("OPS");
    for (const typed of ["acme gadgets", "acme", "acme/gadgets/extra"]) {
      await user.clear(opsBox);
      await user.click(opsBox);
      await user.paste(typed);
      await user.click(screen.getByRole("button", { name: "Save the default repository of OPS" }));
      expect(await screen.findByRole("alert")).toHaveTextContent(
        "Write the repository as owner/name."
      );
      expect(opsBox.value).toBe(typed);
      expect(opsBox).toHaveAttribute("aria-invalid", "true");
      expect(opsBox).toHaveAccessibleDescription("Write the repository as owner/name.");
    }
    expect(patch).not.toHaveBeenCalled();
    await user.type(opsBox, "x");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(opsBox).not.toHaveAttribute("aria-invalid");
    expect(opsBox).not.toHaveAttribute("aria-describedby");
  } finally {
    done();
    patch.mockRestore();
  }
});

test("Save of a default repository says so while it is out, and a refusal gives its words back and shows the server's reason under the cell", async () => {
  const user = userEvent.setup();
  const server = projectServer(withDefault);
  const refusal =
    "this request's credential names project CORE, and a project's default_repository belongs to the deployment rather than to a project";
  const answer = Promise.withResolvers<never>();
  const patch = spyOn(api, "patchProject")
    .mockReturnValueOnce(answer.promise)
    .mockImplementation(server.patch);
  const { done } = renderOverServer(server);
  try {
    const coreBox = await repositoryBox("CORE");
    await waitFor(() => expect(coreBox.value).toBe("acme/widgets"));
    const cell = within(coreBox.closest("td") as HTMLElement);
    await user.clear(coreBox);
    await user.click(coreBox);
    await user.paste("acme/gadgets");
    const name = "Save the default repository of CORE";
    const save = cell.getByRole("button", { name });
    await pressHeld(user, save, {
      busy: { name: "Saving the default repository of CORE", words: "Saving…" },
      name,
      sent: () => patch.mock.calls.length,
    });
    const ofOps = "Save the default repository of OPS";
    expectWords(screen.getByRole("button", { name: ofOps }), { name: ofOps, words: "Save" });
    await act(async () =>
      answer.reject(new ApiError(403, { code: "PROJECT_SCOPE_DEPLOYMENT", error: refusal }))
    );
    await waitFor(() => expect(cell.getByRole("alert")).toHaveTextContent(refusal));
    await waitFor(() => expect(coreBox.value).toBe("acme/widgets"));
    expectWords(save, { name, words: "Save" });

    await user.click(cell.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(cell.queryByRole("alert")).not.toBeInTheDocument());
    await waitFor(() => expect(coreBox.value).toBe("acme/gadgets"));
    expect(patch.mock.calls).toEqual([
      ["CORE", { default_repository: "acme/gadgets" }, keyedAttempt],
      ["CORE", { default_repository: "acme/gadgets" }, keyedAttempt],
    ]);
  } finally {
    done();
    patch.mockRestore();
  }
});

test("a defaults read asked while a pick saved does not put back the assignee the pick replaced", async () => {
  const user = userEvent.setup();
  const alice: ProjectDefaultAssignee[] = [{ assignee: "alice", project: "CORE" }];
  const bob: ProjectDefaultAssignee[] = [{ assignee: "bob", project: "CORE" }];
  const staleRead = Promise.withResolvers<ProjectDefaultAssignee[]>();
  const freshRead = Promise.withResolvers<ProjectDefaultAssignee[]>();
  const saved = Promise.withResolvers<ProjectV2>();
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([core]);
  const listDefaults = spyOn(api, "listProjectDefaultAssignees")
    .mockResolvedValueOnce(alice)
    .mockReturnValueOnce(staleRead.promise)
    .mockReturnValueOnce(freshRead.promise)
    .mockResolvedValueOnce(bob);
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
  ]);
  const patchProject = spyOn(api, "patchProject").mockReturnValue(saved.promise);
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });

  try {
    render(
      <QueryClientProvider client={queryClient}>
        <ProjectsSection />
      </QueryClientProvider>
    );
    const control = await screen.findByLabelText("Default assignee of CORE");
    await waitFor(() => expect(control).toHaveTextContent("alice"));
    await user.click(control);
    await waitFor(() =>
      expect(within(panelOf(control)).getByRole("option", { name: "bob" })).toBeDefined()
    );
    await user.click(within(panelOf(control)).getByRole("option", { name: "bob" }));
    await waitFor(() =>
      expect(patchProject).toHaveBeenCalledWith("CORE", { default_assignee: "bob" }, keyedAttempt)
    );

    await act(async () => {
      void queryClient.invalidateQueries({ queryKey: projectDefaultAssigneesQuery().queryKey });
    });
    expect(listDefaults).toHaveBeenCalledTimes(2);
    await act(async () => {
      saved.resolve(savedProject(core, { default_assignee: "bob" }));
    });
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    expect(control).toHaveTextContent("bob");

    await act(async () => {
      staleRead.resolve(alice);
      await settle();
    });
    expect(control).toHaveTextContent("bob");
    expect(listDefaults).toHaveBeenCalledTimes(3);

    await act(async () => {
      freshRead.resolve(bob);
    });
    await waitFor(() => expect(listDefaults).toHaveBeenCalledTimes(4));
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(control).toHaveTextContent("bob");
    expect(
      queryClient.getQueryData<ProjectDefaultAssignee[]>(projectDefaultAssigneesQuery().queryKey)
    ).toEqual(bob);
  } finally {
    cleanup();
    queryClient.clear();
    listProjects.mockRestore();
    listDefaults.mockRestore();
    listUsers.mockRestore();
    patchProject.mockRestore();
    whoAmI.mockRestore();
  }
});

test("Retry after two stopped saves of the same default assignee makes the newer save again", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([core]);
  const listDefaults = spyOn(api, "listProjectDefaultAssignees").mockResolvedValue([
    { assignee: "bob@example.com", project: "CORE" },
  ]);
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([{ login: "alice@example.com" }]);
  const patchProject = spyOn(api, "patchProject").mockRejectedValue(
    new NetworkError("/api/v2/projects/CORE", new TypeError("Failed to fetch"))
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });

  try {
    render(
      <QueryClientProvider client={queryClient}>
        <ProjectsSection />
      </QueryClientProvider>
    );
    const control = await screen.findByLabelText("Default assignee of CORE");
    await waitFor(() => expect(control).not.toBeDisabled());

    await pick(user, "Default assignee of CORE", "alice@example.com");
    await stopTheLateWrite(queryClient);
    const firstPress = patchProject.mock.calls[0]?.[2]?.key;

    await pick(user, "Default assignee of CORE", "alice@example.com");
    await tick(0);
    const secondPress = patchProject.mock.calls.at(-1)?.[2]?.key;
    expect(secondPress).not.toBe(firstPress);
    await stopTheLateWrite(queryClient);

    const sentBeforeRetry = patchProject.mock.calls.length;
    patchProject.mockResolvedValueOnce(
      savedProject(core, { default_assignee: "alice@example.com" })
    );
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await tick(0);
    expect(patchProject).toHaveBeenCalledTimes(sentBeforeRetry + 1);
    expect(patchProject.mock.calls.at(-1)?.[2]?.key).toBe(secondPress);
  } finally {
    realClock();
    cleanup();
    queryClient.clear();
    listProjects.mockRestore();
    listDefaults.mockRestore();
    listUsers.mockRestore();
    patchProject.mockRestore();
  }
});

test.each(lateEndings)(
  "a new project %s says Retry makes it again, not that it failed",
  async (_ending, { end, stopped }) => {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const listProjects = spyOn(api, "listProjects").mockResolvedValue([core]);
    const listDefaults = spyOn(api, "listProjectDefaultAssignees").mockResolvedValue([]);
    const createProject = spyOn(api, "createProject").mockRejectedValue(
      new NetworkError("/api/v1/projects", new TypeError("Failed to fetch"))
    );
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });

    try {
      render(
        <QueryClientProvider client={queryClient}>
          <ProjectsSection />
        </QueryClientProvider>
      );
      await screen.findByRole("cell", { name: "CORE" });
      await user.click(screen.getByLabelText("Key"));
      await user.paste("qa");
      await user.click(screen.getByLabelText("Name"));
      await user.paste("Quality");
      await user.click(screen.getByRole("button", { name: "New project" }));
      await end(queryClient, createProject);

      expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
        stoppedWriteNote("the new project", "made", {
          method: "POST",
          stopped,
        })
      );
    } finally {
      realClock();
      cleanup();
      queryClient.clear();
      listProjects.mockRestore();
      listDefaults.mockRestore();
      createProject.mockRestore();
    }
  }
);

test.each(lateEndings)(
  "a default assignee save %s says Retry makes it again, not that it failed",
  async (_ending, { end, stopped }) => {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const listProjects = spyOn(api, "listProjects").mockResolvedValue([core]);
    const listDefaults = spyOn(api, "listProjectDefaultAssignees").mockResolvedValue([
      { assignee: "bob@example.com", project: "CORE" },
    ]);
    const listUsers = spyOn(api, "listUsers").mockResolvedValue([{ login: "alice@example.com" }]);
    const patchProject = spyOn(api, "patchProject").mockRejectedValue(
      new NetworkError("/api/v2/projects/CORE", new TypeError("Failed to fetch"))
    );
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });

    try {
      render(
        <QueryClientProvider client={queryClient}>
          <ProjectsSection />
        </QueryClientProvider>
      );
      const control = await screen.findByLabelText("Default assignee of CORE");
      await waitFor(() => expect(control).not.toBeDisabled());
      await pick(user, "Default assignee of CORE", "alice@example.com");
      await end(queryClient, patchProject);

      expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
        stoppedWriteNote("the default assignee", "saved", {
          method: "PATCH",
          stopped,
        })
      );
    } finally {
      realClock();
      cleanup();
      queryClient.clear();
      listProjects.mockRestore();
      listDefaults.mockRestore();
      listUsers.mockRestore();
      patchProject.mockRestore();
    }
  }
);
