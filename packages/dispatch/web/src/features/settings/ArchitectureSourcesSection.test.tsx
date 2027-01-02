import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import type { ArchitectureSource, Project } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { realClock } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { expectWords, focusedName, heldNotDisabled, pressHeld } from "../../__tests__/held-press";
import { expectKept, expectReplaced, noAnswer, refusal } from "../../__tests__/kept-page";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { listOf, panelOf, pickFromLabelled, textBoxes } from "../../__tests__/list-picks";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { TABLE_SHELL } from "../../__tests__/table-shell";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { projectArchitectureSourcesQuery, projectsQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { ArchitectureSourcesSection } from "./ArchitectureSourcesSection";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const architectureSource: ArchitectureSource = {
  branch: "main",
  components: 0,
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  enabled: true,
  last_commit: null,
  last_error: null,
  last_sync_at: null,
  project: "CORE",
  repo: "legion/arch",
};

const core: Project = {
  created_at: "2026-09-01T00:00:00Z",
  gated_steps: [],
  key: "CORE",
  name: "Core",
  open_asks: 0,
  proven_sessions: false,
};

function sourceServer(initial: ArchitectureSource[]) {
  let rows = initial.map((row) => ({ ...row }));
  const same = (row: ArchitectureSource, project: string, repo: string) =>
    row.project === project && row.repo === repo;
  return {
    list: async (project: string): Promise<ArchitectureSource[]> =>
      rows.filter((row) => row.project === project).map((row) => ({ ...row })),
    put: async (
      project: string,
      repo: string,
      input: { branch: string }
    ): Promise<ArchitectureSource> => {
      const saved: ArchitectureSource = {
        ...architectureSource,
        branch: input.branch,
        components: rows.find((row) => same(row, project, repo))?.components ?? 0,
        project,
        repo,
      };
      rows = rows.some((row) => same(row, project, repo))
        ? rows.map((row) => (same(row, project, repo) ? saved : row))
        : [...rows, saved];
      return { ...saved };
    },
    remove: async (project: string, repo: string): Promise<void> => {
      rows = rows.filter((row) => !same(row, project, repo));
    },
    syncs:
      (synced: Partial<ArchitectureSource> = {}): typeof api.syncArchitectureSource =>
      async (project, repo) => {
        rows = rows.map((row) => (same(row, project, repo) ? { ...row, ...synced } : row));
        const items = rows.filter((row) => same(row, project, repo));
        if (items.length === 0) throw new ApiError(404, { code: "SOURCE_NOT_FOUND" });
        return { items, limit: 1, offset: 0, total: 1 };
      },
  };
}

test("a human adds an architecture source and the verified row appears", async () => {
  const user = userEvent.setup();
  const listProjectArchitectureSources = spyOn(api, "listProjectArchitectureSources")
    .mockResolvedValueOnce([])
    .mockResolvedValue([architectureSource]);
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([
    {
      created_at: "2026-09-01T00:00:00Z",
      key: "CORE",
      name: "Core",
      open_asks: 0,
      gated_steps: [],
      proven_sessions: false,
    },
  ]);
  const putArchitectureSource = spyOn(api, "putArchitectureSource").mockResolvedValue(
    architectureSource
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  try {
    render(
      <QueryClientProvider client={queryClient}>
        <ArchitectureSourcesSection />
      </QueryClientProvider>
    );

    const section = within(await screen.findByRole("region", { name: "Architecture sources" }));
    expect(await section.findByText("No architecture sources yet.")).toBeDefined();

    await pickFromLabelled(user, "Source project", "CORE · Core");
    await user.click(section.getByLabelText("Source repository"));
    await user.paste("legion/arch");
    await user.click(section.getByRole("button", { name: "Add source" }));
    await waitFor(() =>
      expect(putArchitectureSource).toHaveBeenLastCalledWith(
        "CORE",
        "legion/arch",
        { branch: "main" },
        keyedAttempt
      )
    );
    await waitFor(() => expect(section.getByRole("cell", { name: "legion/arch" })).toBeDefined());
    expect(section.getByRole("cell", { name: "Access verified" })).toBeDefined();
  } finally {
    cleanup();
    queryClient.clear();
    listProjectArchitectureSources.mockRestore();
    listProjects.mockRestore();
    putArchitectureSource.mockRestore();
  }
});

test("a failed architecture source access check shows the server's reason inline", async () => {
  const user = userEvent.setup();
  const listProjectArchitectureSources = spyOn(
    api,
    "listProjectArchitectureSources"
  ).mockResolvedValue([]);
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([
    {
      created_at: "2026-09-01T00:00:00Z",
      key: "CORE",
      name: "Core",
      open_asks: 0,
      gated_steps: [],
      proven_sessions: false,
    },
  ]);
  const putArchitectureSource = spyOn(api, "putArchitectureSource").mockRejectedValue(
    new ApiError(409, {
      code: "SOURCE_ACCESS",
      error: "the GitHub App is not installed on legion/arch",
    })
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  try {
    render(
      <QueryClientProvider client={queryClient}>
        <ArchitectureSourcesSection />
      </QueryClientProvider>
    );

    const section = within(await screen.findByRole("region", { name: "Architecture sources" }));
    await pickFromLabelled(user, "Source project", "CORE · Core");
    await user.click(section.getByLabelText("Source repository"));
    await user.paste("legion/arch");
    await user.click(section.getByRole("button", { name: "Add source" }));

    await waitFor(() =>
      expect(section.getByRole("alert")).toHaveTextContent(
        "the GitHub App is not installed on legion/arch"
      )
    );
  } finally {
    cleanup();
    queryClient.clear();
    listProjectArchitectureSources.mockRestore();
    listProjects.mockRestore();
    putArchitectureSource.mockRestore();
  }
});

test("each architecture source of a project is its own row, refreshed and deleted on its own", async () => {
  const user = userEvent.setup();
  const server = sourceServer([
    {
      ...architectureSource,
      components: 36,
      last_commit: "3be61df5aa001122334455667788990011223344",
      last_sync_at: "2026-09-10T00:00:00Z",
    },
    {
      ...architectureSource,
      components: 1,
      last_commit: "9f1e2d3c4b5a69788796a5b4c3d2e1f0a9b8c7d6",
      last_error: 'component id "dispatch" is already a component of CORE from legion/arch',
      last_sync_at: "2026-09-10T00:00:00Z",
      repo: "acme/infra",
    },
  ]);
  const listProjectArchitectureSources = spyOn(
    api,
    "listProjectArchitectureSources"
  ).mockImplementation(server.list);
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([
    {
      created_at: "2026-09-01T00:00:00Z",
      key: "CORE",
      name: "Core",
      open_asks: 0,
      gated_steps: [],
      proven_sessions: false,
    },
  ]);
  const putArchitectureSource = spyOn(api, "putArchitectureSource").mockImplementation(server.put);
  const syncArchitectureSource = spyOn(api, "syncArchitectureSource").mockImplementation(
    server.syncs()
  );
  const deleteArchitectureSource = spyOn(api, "deleteArchitectureSource").mockImplementation(
    server.remove
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    render(
      <QueryClientProvider client={queryClient}>
        <ArchitectureSourcesSection />
      </QueryClientProvider>
    );

    const section = within(await screen.findByRole("region", { name: "Architecture sources" }));
    await section.findByRole("cell", { name: "legion/arch" });
    const rowOf = (repo: string) => section.getByRole("cell", { name: repo }).closest("tr");
    expect(section.getAllByRole("cell", { name: "CORE" })).toHaveLength(2);
    expect(rowOf("legion/arch")?.textContent).toContain("Synced 3be61df5aa00 · 36 components");
    const failed = rowOf("acme/infra")?.textContent;
    expect(failed).toContain('component id "dispatch" is already a component of CORE');
    expect(failed).toContain("Previous model stays up at 9f1e2d3c4b5a · 1 component");
    expect(failed).not.toContain("1 components");

    await user.click(
      section.getByRole("button", { name: "Refresh architecture source acme/infra for CORE" })
    );
    await waitFor(() =>
      expect(syncArchitectureSource).toHaveBeenCalledWith("CORE", "acme/infra", keyedAttempt)
    );
    expect(syncArchitectureSource).toHaveBeenCalledTimes(1);
    await waitFor(() =>
      expect(
        section.getByRole("button", { name: "Delete architecture source legion/arch for CORE" })
      ).not.toHaveAttribute("aria-disabled")
    );

    await user.click(
      section.getByRole("button", { name: "Delete architecture source legion/arch for CORE" })
    );
    await waitFor(() =>
      expect(section.queryByRole("cell", { name: "legion/arch" })).not.toBeInTheDocument()
    );
    expect(deleteArchitectureSource).toHaveBeenCalledTimes(1);
    expect(deleteArchitectureSource).toHaveBeenCalledWith("CORE", "legion/arch", keyedAttempt);
    expect(section.getByRole("cell", { name: "acme/infra" })).toBeDefined();

    await pickFromLabelled(user, "Source project", "CORE · Core");
    await user.click(section.getByLabelText("Source repository"));
    await user.paste("acme/infra");
    await user.clear(section.getByLabelText("Branch"));
    await user.click(section.getByLabelText("Branch"));
    await user.paste("release");
    await user.click(section.getByRole("button", { name: "Add source" }));
    await waitFor(() => expect(section.getByRole("cell", { name: "release" })).toBeDefined());
    expect(putArchitectureSource).toHaveBeenCalledWith(
      "CORE",
      "acme/infra",
      { branch: "release" },
      keyedAttempt
    );
    expect(section.getAllByRole("cell", { name: "acme/infra" })).toHaveLength(1);
    expect(section.queryByRole("cell", { name: "main" })).not.toBeInTheDocument();
  } finally {
    cleanup();
    queryClient.clear();
    listProjectArchitectureSources.mockRestore();
    listProjects.mockRestore();
    putArchitectureSource.mockRestore();
    syncArchitectureSource.mockRestore();
    deleteArchitectureSource.mockRestore();
  }
});

const sourceButtons = [
  ...["legion/arch", "legion/other"].flatMap((repo) =>
    ["Refresh", "Delete"].map((words) => ({
      name: `${words} architecture source ${repo} for CORE`,
      words,
    }))
  ),
  { name: "Add source", words: "Add source" },
];

test.each([
  {
    busy: { name: "Refreshing architecture source legion/arch for CORE", words: "Refreshing…" },
    label: "Refresh architecture source legion/arch for CORE",
    role: "button",
  },
  {
    busy: { name: "Deleting architecture source legion/arch for CORE", words: "Deleting…" },
    label: "Delete architecture source legion/arch for CORE",
    role: "button",
  },
  { busy: { words: "Adding source…" }, label: "Add source", role: "button" },
  { busy: { words: "Adding source…" }, label: "Source repository", role: "textbox" },
  { busy: { words: "Adding source…" }, label: "Branch", role: "textbox" },
] as const)(
  "$label, held while its write is out, keeps the focus, a second press sends nothing, and only the button of the write says so until the refusal",
  async ({ busy, label, role }) => {
    const user = userEvent.setup();
    const listProjectArchitectureSources = spyOn(
      api,
      "listProjectArchitectureSources"
    ).mockResolvedValue([architectureSource, { ...architectureSource, repo: "legion/other" }]);
    const listProjects = spyOn(api, "listProjects").mockResolvedValue([core]);
    const refused = new ApiError(403, { code: "FORBIDDEN", error: "no" });
    const answer = Promise.withResolvers<never>();
    const writes = [
      spyOn(api, "syncArchitectureSource").mockReturnValue(answer.promise),
      spyOn(api, "deleteArchitectureSource").mockReturnValue(answer.promise),
      spyOn(api, "putArchitectureSource").mockReturnValue(answer.promise),
    ];
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    try {
      render(
        <QueryClientProvider client={queryClient}>
          <ArchitectureSourcesSection />
        </QueryClientProvider>
      );
      const section = within(await screen.findByRole("region", { name: "Architecture sources" }));
      await section.findByRole("cell", { name: "legion/arch" });
      await pickFromLabelled(user, "Source project", "CORE · Core");
      await user.click(section.getByLabelText("Source repository"));
      await user.paste("acme/infra");
      const named = (name: string) => section.getByRole("button", { name });
      const writer = role === "button" ? label : "Add source";
      const button = named(writer);
      await pressHeld(user, section.getByRole(role, { name: label }), {
        name: label,
        sent: () => writes.reduce((count, write) => count + write.mock.calls.length, 0),
      });
      expect(button).toHaveAttribute("aria-busy", "true");
      expectWords(button, busy);
      for (const other of sourceButtons) {
        if (other.name !== writer) expectWords(named(other.name), other);
      }

      await act(async () => answer.reject(refused));
      await waitFor(() => expect(button).not.toHaveAttribute("aria-disabled"));
      for (const each of sourceButtons) expectWords(named(each.name), each);
    } finally {
      await act(async () => answer.reject(refused));
      cleanup();
      queryClient.clear();
      listProjectArchitectureSources.mockRestore();
      listProjects.mockRestore();
      for (const write of writes) write.mockRestore();
    }
  }
);

test("Add source, held while a delete is out, asks for the missing repository and sends nothing", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<never>();
  const stubs = [
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([architectureSource]),
    spyOn(api, "listProjects").mockResolvedValue([core]),
    spyOn(api, "deleteArchitectureSource").mockReturnValue(answer.promise),
  ];
  const put = spyOn(api, "putArchitectureSource");
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    render(
      <QueryClientProvider client={queryClient}>
        <ArchitectureSourcesSection />
      </QueryClientProvider>
    );
    const section = within(await screen.findByRole("region", { name: "Architecture sources" }));
    await user.click(
      await section.findByRole("button", {
        name: "Delete architecture source legion/arch for CORE",
      })
    );
    const add = section.getByRole("button", { name: "Add source" });
    expect(add).toHaveAttribute("aria-busy", "true");
    const asked = jest.fn();
    section.getByLabelText("Source repository").addEventListener("invalid", asked);
    await user.click(add);
    expect(asked).toHaveBeenCalledTimes(1);
    expect(put).not.toHaveBeenCalled();
  } finally {
    await act(async () => answer.reject(new ApiError(403, { code: "FORBIDDEN", error: "no" })));
    cleanup();
    queryClient.clear();
    put.mockRestore();
    for (const stub of stubs) stub.mockRestore();
  }
});

function renderSourceForm() {
  const server = sourceServer([]);
  const stubs = {
    listProjectArchitectureSources: spyOn(api, "listProjectArchitectureSources").mockImplementation(
      server.list
    ),
    listProjects: spyOn(api, "listProjects").mockResolvedValue([
      core,
      { ...core, key: "OPS", name: "Operations" },
    ]),
    putArchitectureSource: spyOn(api, "putArchitectureSource").mockImplementation(server.put),
  };
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={queryClient}>
      <ArchitectureSourcesSection />
    </QueryClientProvider>
  );
  return {
    putArchitectureSource: stubs.putArchitectureSource,
    done: () => {
      cleanup();
      queryClient.clear();
      for (const stub of Object.values(stubs)) stub.mockRestore();
    },
  };
}

test("the Source project list holds a text box that narrows the projects, and a pick saves the source there", async () => {
  const user = userEvent.setup();
  const view = renderSourceForm();
  try {
    const section = within(await screen.findByRole("region", { name: "Architecture sources" }));
    const trigger = await section.findByLabelText("Source project");
    const before = new Set(textBoxes());
    await user.click(trigger);
    const own = textBoxes().filter((box) => !before.has(box));
    expect(own, "the Source project list holds no text box of its own").toHaveLength(1);
    const list = listOf(own[0] as HTMLElement);
    expect(within(list).getAllByRole("option")).toHaveLength(2);
    await user.type(own[0] as HTMLElement, "oper");
    await waitFor(() =>
      expect(
        within(list).queryAllByRole("option", { name: /^CORE\b/ }),
        `"oper" leaves CORE in the Source project list`
      ).toHaveLength(0)
    );
    expect(within(list).getByRole("option", { name: "OPS · Operations" })).toBeDefined();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("listbox", { name: "Source project options" })).toBeNull();
    expect(trigger).toHaveFocus();
    expect(trigger).toHaveTextContent("Choose a project");

    await user.click(trigger);
    await user.type(within(panelOf(trigger)).getByRole("combobox"), "oper");
    await user.keyboard("{Enter}");
    expect(trigger).toHaveFocus();
    expect(trigger).toHaveTextContent("OPS · Operations");

    await user.click(section.getByLabelText("Source repository"));
    await user.paste("legion/arch");
    await user.click(section.getByRole("button", { name: "Add source" }));
    await waitFor(() =>
      expect(view.putArchitectureSource).toHaveBeenCalledWith(
        "OPS",
        "legion/arch",
        { branch: "main" },
        keyedAttempt
      )
    );
  } finally {
    view.done();
  }
});

test("Add source keeps the focus, and its form, through its own refresh that gets no answer, its live event's read, and a refusal that takes the project's sources away", async () => {
  const user = userEvent.setup();
  const read = Promise.withResolvers<ArchitectureSource[]>();
  const eventRead = Promise.withResolvers<ArchitectureSource[]>();
  const list = spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]);
  const projects = spyOn(api, "listProjects").mockResolvedValue([core]);
  const put = spyOn(api, "putArchitectureSource").mockResolvedValue(architectureSource);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const stopFixup = emulateChromiumFocusFixup();
  render(
    <QueryClientProvider client={client}>
      <main>
        <ArchitectureSourcesSection />
        <button type="button">Next section</button>
      </main>
    </QueryClientProvider>
  );
  try {
    const add = await screen.findByRole("button", { name: "Add source" });
    await pickFromLabelled(user, "Source project", "CORE · Core");
    await user.type(screen.getByLabelText("Source repository"), "legion/arch");
    list.mockReturnValueOnce(read.promise).mockReturnValueOnce(eventRead.promise);
    act(() => add.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(list).toHaveBeenCalledTimes(2));
    await afterFrameAndTasks();
    expect(add).toHaveFocus();

    refreshQueries(client, [{ queryKey: projectArchitectureSourcesQuery("CORE").queryKey }]);
    await act(async () => read.reject(noAnswer()));
    await waitFor(() => expect(list).toHaveBeenCalledTimes(3));
    await afterFrameAndTasks();
    expectKept("the architecture sources", add, "Add source");

    await act(async () => eventRead.resolve([architectureSource]));
    await screen.findByText("legion/arch");
    await afterFrameAndTasks();
    expect(screen.queryByText(/Could not refresh the architecture sources/)).toBeNull();
    expect(focusedName(add, "Add source")).toBe("Add source");

    await pickFromLabelled(user, "Source project", "CORE · Core");
    await user.type(screen.getByLabelText("Source repository"), "legion/arch");
    const refused = Promise.withResolvers<ArchitectureSource[]>();
    list.mockReturnValue(refused.promise);
    act(() => add.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(list).toHaveBeenCalledTimes(4));
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    await act(async () => refused.reject(new ApiError(403, { error: "no" })));
    await screen.findByText("Couldn't load architecture sources.");
    await afterFrameAndTasks();
    expect(screen.queryByText("legion/arch")).toBeNull();
    expect(focusedName(add, "Add source")).toBe("Add source");
  } finally {
    read.resolve([]);
    eventRead.resolve([]);
    cleanup();
    client.clear();
    stopFixup();
    for (const stub of [list, projects, put]) stub.mockRestore();
  }
});

test("Refresh of a source keeps the focus, and the list, when its own refresh of the list gets no answer, and hands it to the error's place when Dispatch refuses the next one", async () => {
  const user = userEvent.setup();
  const read = Promise.withResolvers<ArchitectureSource[]>();
  const list = spyOn(api, "listProjectArchitectureSources").mockResolvedValue([architectureSource]);
  const projects = spyOn(api, "listProjects").mockResolvedValue([core]);
  const sync = spyOn(api, "syncArchitectureSource").mockResolvedValue({
    items: [architectureSource],
    limit: 1,
    offset: 0,
    total: 1,
  });
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const stopFixup = emulateChromiumFocusFixup();
  render(
    <QueryClientProvider client={client}>
      <main>
        <ArchitectureSourcesSection />
      </main>
    </QueryClientProvider>
  );
  try {
    const refresh = await screen.findByRole("button", {
      name: "Refresh architecture source legion/arch for CORE",
    });
    list.mockReturnValue(read.promise);
    act(() => refresh.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(list).toHaveBeenCalledTimes(2));
    await afterFrameAndTasks();
    expect(refresh).toHaveFocus();

    await act(async () => read.reject(noAnswer()));
    await afterFrameAndTasks();
    expectKept("the architecture sources", refresh, "Refresh");

    list.mockRejectedValue(new ApiError(403, { error: "no" }));
    await act(() =>
      client.refetchQueries({ queryKey: projectArchitectureSourcesQuery("CORE").queryKey })
    );
    await waitFor(() => expect(refresh).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expectReplaced("Couldn't load architecture sources.");
  } finally {
    read.resolve([]);
    cleanup();
    client.clear();
    stopFixup();
    for (const stub of [list, projects, sync]) stub.mockRestore();
  }
});

test("with no project picked, Add source files nothing and says to choose a project", async () => {
  const user = userEvent.setup();
  const view = renderSourceForm();
  try {
    const section = within(await screen.findByRole("region", { name: "Architecture sources" }));
    const trigger = await section.findByLabelText("Source project");
    expect(trigger).toHaveTextContent("Choose a project");
    await user.click(section.getByLabelText("Source repository"));
    await user.paste("legion/arch");
    await user.click(section.getByRole("button", { name: "Add source" }));
    await act(async () => {});
    expect(view.putArchitectureSource, "a source was saved for no project").not.toHaveBeenCalled();
    expect(section.getByRole("alert")).toHaveTextContent("Choose a project.");

    await pickFromLabelled(user, "Source project", "CORE · Core");
    expect(section.queryByRole("alert")).toBeNull();
    await user.click(section.getByRole("button", { name: "Add source" }));
    await waitFor(() =>
      expect(view.putArchitectureSource).toHaveBeenCalledWith(
        "CORE",
        "legion/arch",
        { branch: "main" },
        keyedAttempt
      )
    );
    expect(view.putArchitectureSource).toHaveBeenCalledTimes(1);
  } finally {
    view.done();
  }
});

function heldRead(server: ReturnType<typeof sourceServer>, held: string) {
  const asked = Promise.withResolvers<void>();
  const read = Promise.withResolvers<void>();
  return {
    asked: asked.promise,
    list: async (project: string) => {
      if (project === held) {
        asked.resolve();
        await read.promise;
      }
      return server.list(project);
    },
    read,
  };
}

async function sourcesOf(
  list: typeof api.listProjectArchitectureSources,
  put: typeof api.putArchitectureSource,
  remove: typeof api.deleteArchitectureSource,
  projects: Project[] = [core]
) {
  const listProjects = spyOn(api, "listProjects").mockResolvedValue(projects);
  const mocks = [
    listProjects,
    spyOn(api, "listProjectArchitectureSources").mockImplementation(list),
    spyOn(api, "putArchitectureSource").mockImplementation(put),
    spyOn(api, "deleteArchitectureSource").mockImplementation(remove),
  ];
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={queryClient}>
      {}
      <main>
        <ArchitectureSourcesSection />
      </main>
    </QueryClientProvider>
  );
  const section = within(await screen.findByRole("region", { name: "Architecture sources" }));
  return {
    listProjects,
    queryClient,
    restore: () => {
      cleanup();
      queryClient.clear();
      for (const mock of mocks) mock.mockRestore();
    },
    section,
  };
}

test("Delete legion/arch hands the focus on once its write lands", async () => {
  const user = userEvent.setup();
  const staying = { ...architectureSource, repo: "legion/other" };
  const write = Promise.withResolvers<void>();
  const read = Promise.withResolvers<ArchitectureSource[]>();
  let listed = Promise.resolve([staying, architectureSource]);
  const page = await sourcesOf(
    () => listed,
    sourceServer([]).put,
    () => write.promise
  );
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const pressed = await page.section.findByRole("button", {
      name: "Delete architecture source legion/arch for CORE",
    });
    act(() => pressed.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(page.queryClient.isMutating()).toBe(1));
    listed = read.promise;
    await act(async () => write.resolve());
    await waitFor(() => expect(page.queryClient.isFetching()).toBe(1));
    await afterFrameAndTasks();
    await act(async () => read.resolve([staying]));
    await waitFor(() => expect(pressed).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(
      page.section.getByRole("button", { name: "Delete architecture source legion/other for CORE" })
    );
  } finally {
    stopFixup();
    page.restore();
  }
});

const dropped = () =>
  Promise.reject(new NetworkError("/api/v1/projects/CORE", new TypeError("Failed to fetch")));

test("a source save the reader stopped says Retry sends it again, not that it failed", async () => {
  const server = sourceServer([]);
  const page = await sourcesOf(server.list, dropped, server.remove);
  try {
    await pickFromLabelled(userEvent.setup(), "Source project", "CORE · Core");
    jest.useFakeTimers();
    const user = userOnFakeClock();
    await user.click(page.section.getByLabelText("Source repository"));
    await user.paste("legion/arch");
    await user.click(page.section.getByRole("button", { name: "Add source" }));
    await stopTheLateWrite(page.queryClient);
    expect(page.section.getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("the architecture source", "saved", {
        method: "PUT",
        stopped: new SendStoppedError(),
      })
    );
  } finally {
    realClock();
    page.restore();
  }
});

test("Retry of a stopped source save goes under its key, and a save of another branch under a key of its own", async () => {
  const saves: { branch: string; key: string }[] = [];
  const server = sourceServer([]);
  const page = await sourcesOf(
    server.list,
    (project, repo, { branch }, bounds) => {
      const path = `/api/v2/projects/${project}/architecture-sources/${repo}`;
      bounds.sent?.({ body: { branch }, method: "PUT", path });
      saves.push({ branch, key: bounds.key });
      return dropped();
    },
    server.remove
  );
  const add = () => page.section.getByRole("button", { name: "Add source" });
  const keysOf = (from: number) => [...new Set(saves.slice(from).map(({ key }) => key))];
  try {
    await pickFromLabelled(userEvent.setup(), "Source project", "CORE · Core");
    jest.useFakeTimers();
    const user = userOnFakeClock();
    await user.click(page.section.getByLabelText("Source repository"));
    await user.paste("legion/arch");
    await user.click(add());
    await stopTheLateWrite(page.queryClient);
    const first = saves[0]?.key ?? "";
    expect(page.section.getByRole("alert").querySelector("p")?.textContent).toBe(
      "Dispatch has not confirmed the architecture source: it may have been saved. Retry sends " +
        "it again. If you retry within 24 hours of the first try, Dispatch makes this change " +
        "only once. After 24 hours, a Retry is a new write, so check first that nobody has made " +
        "a newer change."
    );

    const retried = saves.length;
    await user.click(page.section.getByRole("button", { name: "Retry" }));
    await stopTheLateWrite(page.queryClient);
    expect(keysOf(retried)).toEqual([first]);

    const changed = saves.length;
    await user.clear(page.section.getByLabelText("Branch"));
    await user.type(page.section.getByLabelText("Branch"), "next");
    await user.click(add());
    await stopTheLateWrite(page.queryClient);
    expect(new Set(saves.slice(changed).map(({ branch }) => branch))).toEqual(new Set(["next"]));
    expect(keysOf(changed)).toHaveLength(1);
    expect(keysOf(changed)).not.toEqual([first]);
  } finally {
    realClock();
    page.restore();
  }
});

test("a source removal the reader stopped says Retry sends it again, not that it failed", async () => {
  const server = sourceServer([architectureSource]);
  const page = await sourcesOf(server.list, server.put, dropped);
  try {
    const remove = await page.section.findByRole("button", {
      name: "Delete architecture source legion/arch for CORE",
    });
    jest.useFakeTimers();
    await userOnFakeClock().click(remove);
    await stopTheLateWrite(page.queryClient);
    expect(page.section.getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("the removal of the architecture source legion/arch for CORE", "made", {
        method: "DELETE",
        stopped: new SendStoppedError(),
      })
    );
  } finally {
    realClock();
    page.restore();
  }
});

test("the sources' box takes tabindex -1 while a source is listed, and none while there is none", async () => {
  const listed = sourceServer([architectureSource]);
  let page = await sourcesOf(listed.list, listed.put, listed.remove);
  try {
    await page.section.findByRole("button", {
      name: "Delete architecture source legion/arch for CORE",
    });
    const listedBox = page.section
      .getByRole("table", { name: "Architecture sources" })
      .closest(TABLE_SHELL);
    expect(listedBox?.getAttribute("tabindex")).toBe("-1");
    page.restore();
    const none = sourceServer([]);
    page = await sourcesOf(none.list, none.put, none.remove);
    await page.section.findByText("No architecture sources yet.");
    const emptyBox = page.section
      .getByRole("table", { name: "Architecture sources" })
      .closest(TABLE_SHELL);
    expect(emptyBox?.hasAttribute("tabindex")).toBe(false);
  } finally {
    page.restore();
  }
});

test("while one source refreshes only its Refresh is busy, and Refresh of every other source is held and says why", async () => {
  const user = userEvent.setup();
  const server = sourceServer([architectureSource, { ...architectureSource, repo: "acme/infra" }]);
  const answer = Promise.withResolvers<never>();
  const sync = spyOn(api, "syncArchitectureSource").mockReturnValue(answer.promise);
  const page = await sourcesOf(server.list, server.put, server.remove);
  const refresh = (repo: string) =>
    page.section.getByRole<HTMLButtonElement>("button", {
      name: `Refresh architecture source ${repo} for CORE`,
    });
  try {
    await page.section.findByRole("cell", { name: "acme/infra" });
    const refreshing = refresh("acme/infra");
    await user.click(refreshing);
    await waitFor(() => expect(sync).toHaveBeenCalledTimes(1));
    expect(refreshing).toHaveAttribute("aria-busy", "true");
    expect(refreshing).toHaveTextContent("Refreshing…");
    expect(refreshing).not.toHaveAccessibleDescription();

    const other = refresh("legion/arch");
    expect(heldNotDisabled(other, "Refresh legion/arch")).toBe(true);
    expect(other).not.toHaveAttribute("aria-busy");
    expect(other).toHaveAccessibleDescription("Another source is refreshing.");
    act(() => other.focus());
    await user.keyboard("{Enter}");
    await user.click(other);
    expect(sync).toHaveBeenCalledTimes(1);
    expect(other).toHaveFocus();

    await act(async () => answer.reject(new ApiError(409, { error: "Refresh refused" })));
    await waitFor(() => expect(other).not.toHaveAttribute("aria-disabled"));
    expect(other).not.toHaveAccessibleDescription();
  } finally {
    await act(async () => answer.reject(new ApiError(409, { error: "Refresh refused" })));
    page.restore();
    sync.mockRestore();
  }
});

test("a source refresh the reader stopped says Retry asks again under its key", async () => {
  const server = sourceServer([architectureSource]);
  const sync = spyOn(api, "syncArchitectureSource").mockImplementation(dropped);
  const page = await sourcesOf(server.list, server.put, server.remove);
  try {
    const refresh = await page.section.findByRole("button", {
      name: "Refresh architecture source legion/arch for CORE",
    });
    jest.useFakeTimers();
    await userOnFakeClock().click(refresh);
    await stopTheLateWrite(page.queryClient);
    expect(page.section.getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("the refresh of the architecture source legion/arch for CORE", "made", {
        method: "POST",
        stopped: new SendStoppedError(),
      })
    );
  } finally {
    realClock();
    page.restore();
    sync.mockRestore();
  }
});

test("a source removal answered SOURCE_NOT_FOUND is the removal done, not a refusal", async () => {
  const server = sourceServer([architectureSource]);
  const page = await sourcesOf(server.list, server.put, async (project, repo) => {
    await server.remove(project, repo);
    throw new ApiError(404, { code: "SOURCE_NOT_FOUND", error: "no architecture source" });
  });
  try {
    await userEvent.setup().click(
      await page.section.findByRole("button", {
        name: "Delete architecture source legion/arch for CORE",
      })
    );
    await waitFor(() =>
      expect(page.section.queryByRole("cell", { name: "legion/arch" })).not.toBeInTheDocument()
    );
    expect(page.section.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    page.restore();
  }
});

test("a refused removal or refresh names its source, and goes once that source leaves", async () => {
  const server = sourceServer([architectureSource, { ...architectureSource, repo: "acme/infra" }]);
  const sync = spyOn(api, "syncArchitectureSource").mockRejectedValue(
    new ApiError(403, { code: "FORBIDDEN", error: "not yours to refresh" })
  );
  const page = await sourcesOf(server.list, server.put, async () => {
    throw new ApiError(403, { code: "FORBIDDEN", error: "not yours to remove" });
  });
  try {
    const user = userEvent.setup();
    await user.click(
      await page.section.findByRole("button", {
        name: "Refresh architecture source acme/infra for CORE",
      })
    );
    const refreshRefusal =
      "Couldn't refresh the architecture source acme/infra for CORE — not yours to refresh";
    expect(await page.section.findByText(refreshRefusal)).toBeDefined();
    await user.click(
      page.section.getByRole("button", { name: "Delete architecture source legion/arch for CORE" })
    );
    const deleteRefusal = "Couldn't delete the architecture source legion/arch for CORE.";
    expect(await page.section.findByText(deleteRefusal)).toBeDefined();

    await server.remove("CORE", "acme/infra");
    await act(() => page.queryClient.invalidateQueries());
    await waitFor(() =>
      expect(page.section.queryByRole("cell", { name: "acme/infra" })).not.toBeInTheDocument()
    );
    expect(page.section.queryByText(refreshRefusal)).not.toBeInTheDocument();
    expect(page.section.getByText(deleteRefusal)).toBeDefined();

    await server.remove("CORE", "legion/arch");
    await act(() => page.queryClient.invalidateQueries());
    expect(await page.section.findByText("No architecture sources yet.")).toBeDefined();
    expect(page.section.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    page.restore();
    sync.mockRestore();
  }
});

const ops: Project = { ...core, key: "OPS", name: "Operations" };
const opsSource: ArchitectureSource = {
  ...architectureSource,
  project: "OPS",
  repo: "acme/runbooks",
};

test("the sources of every project are in one table, in the order of the projects", async () => {
  const server = sourceServer([opsSource, architectureSource]);
  const page = await sourcesOf(server.list, server.put, server.remove, [core, ops]);
  try {
    await page.section.findByRole("cell", { name: "acme/runbooks" });
    const [, ...listed] = page.section.getAllByRole("row");
    expect(
      listed.map((row) =>
        within(row)
          .getAllByRole("cell")
          .slice(0, 2)
          .map((cell) => cell.textContent)
      )
    ).toEqual([
      ["CORE", "legion/arch"],
      ["OPS", "acme/runbooks"],
    ]);
  } finally {
    page.restore();
  }
});

test("the first table shows once every project's sources are read, not one project at a time", async () => {
  const server = sourceServer([architectureSource, opsSource]);
  const coreRead = Promise.withResolvers<void>();
  const page = await sourcesOf(
    async (project) => {
      if (project === "CORE") await coreRead.promise;
      return server.list(project);
    },
    server.put,
    server.remove,
    [core, ops]
  );
  try {
    await waitFor(() => expect(page.queryClient.isFetching()).toBe(1));
    await afterFrameAndTasks();
    expect(page.section.getByText("Loading architecture sources…")).toBeInTheDocument();
    expect(page.section.queryByRole("table")).not.toBeInTheDocument();

    coreRead.resolve();
    expect(await page.section.findByRole("cell", { name: "acme/runbooks" })).toBeInTheDocument();
    expect(page.section.getByRole("cell", { name: "legion/arch" })).toBeInTheDocument();
    expect(page.section.queryByText("Loading architecture sources…")).not.toBeInTheDocument();
  } finally {
    page.restore();
  }
});

test("one project's failed read keeps the other sources and the form, and Retry reads that project alone", async () => {
  const user = userEvent.setup();
  const server = sourceServer([architectureSource, opsSource]);
  const asked: string[] = [];
  let failing = true;
  let coreOut: Promise<void> | undefined;
  const page = await sourcesOf(
    async (project) => {
      asked.push(project);
      if (failing && project === "OPS")
        throw new ApiError(500, { code: "INTERNAL", error: "boom" });
      if (project === "CORE") await coreOut;
      return server.list(project);
    },
    server.put,
    server.remove,
    [core, ops]
  );
  try {
    expect(await page.section.findByRole("alert")).toHaveTextContent(
      "Couldn't load architecture sources."
    );
    expect(page.section.getByRole("cell", { name: "legion/arch" })).toBeInTheDocument();
    expect(page.section.getByRole("textbox", { name: "Source repository" })).toBeInTheDocument();
    expect(asked).toEqual(["CORE", "OPS"]);

    failing = false;
    const coreRead = Promise.withResolvers<void>();
    coreOut = coreRead.promise;
    const { queryKey } = projectArchitectureSourcesQuery("CORE");
    act(() => void page.queryClient.refetchQueries({ queryKey }));
    await waitFor(() => expect(asked).toEqual(["CORE", "OPS", "CORE"]));
    await user.click(page.section.getByRole("button", { name: "Retry" }));
    expect(await page.section.findByRole("cell", { name: "acme/runbooks" })).toBeDefined();
    expect(page.section.getByRole("cell", { name: "legion/arch" })).toBeDefined();
    expect(asked).toEqual(["CORE", "OPS", "CORE", "OPS"]);
    await act(async () => coreRead.resolve());
  } finally {
    page.restore();
  }
});

test("once read, one project's sources stay through a read with no answer and go at a refusal, while the other project's row keeps the focus in both", async () => {
  const server = sourceServer([architectureSource, opsSource]);
  let failure: Error | undefined;
  const page = await sourcesOf(
    async (project) => {
      if (failure !== undefined && project === "OPS") throw failure;
      return server.list(project);
    },
    server.put,
    server.remove,
    [core, ops]
  );
  const readAgain = (error: Error) => {
    failure = error;
    return act(() =>
      page.queryClient.refetchQueries({ queryKey: projectArchitectureSourcesQuery("OPS").queryKey })
    );
  };
  const cell = (name: string) => page.section.queryByRole("cell", { name });
  try {
    const refresh = await page.section.findByRole("button", {
      name: "Refresh architecture source legion/arch for CORE",
    });
    act(() => refresh.focus());

    await readAgain(noAnswer());
    await afterFrameAndTasks();
    expectKept("the architecture sources", refresh, "Refresh");
    expect(cell("acme/runbooks")).toBeInTheDocument();

    await readAgain(refusal());
    await afterFrameAndTasks();
    expect(cell("acme/runbooks")).toBeNull();
    expect(page.section.getByRole("alert")).toHaveTextContent(
      "Couldn't load architecture sources."
    );
    expect(focusedName(refresh, "Refresh")).toBe("Refresh");
  } finally {
    page.restore();
  }
});

test.each([
  ["is read", undefined],
  ["cannot be read", new ApiError(500, { code: "INTERNAL", error: "boom" })],
])(
  "a new project whose sources are out, then %s, puts nothing above the table and keeps the box in use",
  async (_end, failure) => {
    const server = sourceServer([architectureSource, opsSource]);
    const held = heldRead(server, "OPS");
    const page = await sourcesOf(held.list, server.put, server.remove);
    try {
      const box = await page.section.findByRole("textbox", { name: "Source repository" });
      await userEvent.setup().type(box, "acme/wid");
      page.listProjects.mockResolvedValue([core, ops]);
      await act(() => page.queryClient.invalidateQueries({ queryKey: projectsQuery().queryKey }));
      await act(() => held.asked);
      expect(page.section.queryByText("Loading architecture sources…")).not.toBeInTheDocument();
      expect(page.section.getByRole("cell", { name: "legion/arch" })).toBeInTheDocument();
      expect(box).toHaveFocus();

      if (failure === undefined) {
        held.read.resolve();
        expect(
          await page.section.findByRole("cell", { name: "acme/runbooks" })
        ).toBeInTheDocument();
      } else {
        held.read.reject(failure);
        const alert = await page.section.findByRole("alert");
        expect(alert).toHaveTextContent("Couldn't load architecture sources.");
        const table = page.section.getByRole("table", { name: "Architecture sources" });
        expect(
          table.compareDocumentPosition(alert) & Node.DOCUMENT_POSITION_FOLLOWING,
          "the notice stands below the table"
        ).toBeTruthy();
      }
      expect(page.section.getByRole("cell", { name: "legion/arch" })).toBeInTheDocument();
      expect(box).toHaveFocus();
      expect(box).toHaveValue("acme/wid");
    } finally {
      page.restore();
    }
  }
);

test("the sources show although the project list, once read, could not be read again before them", async () => {
  const server = sourceServer([architectureSource]);
  const held = heldRead(server, "CORE");
  const page = await sourcesOf(held.list, server.put, server.remove);
  try {
    await act(() => held.asked);
    page.listProjects.mockRejectedValue(new ApiError(500, { code: "INTERNAL", error: "boom" }));
    await act(() => page.queryClient.invalidateQueries({ queryKey: projectsQuery().queryKey }));
    expect(page.queryClient.getQueryState(projectsQuery().queryKey)?.status).toBe("error");

    held.read.resolve();
    expect(await page.section.findByRole("cell", { name: "legion/arch" })).toBeInTheDocument();
    expect(page.section.getByRole("textbox", { name: "Source repository" })).toBeInTheDocument();
  } finally {
    page.restore();
  }
});

test("Retry of a failed first read stays until the answer, and says at no moment that there are no sources", async () => {
  const user = userEvent.setup();
  const server = sourceServer([]);
  const retried = Promise.withResolvers<void>();
  let failing = true;
  const page = await sourcesOf(
    async (project) => {
      if (failing) throw new ApiError(500, { code: "INTERNAL", error: "boom" });
      await retried.promise;
      return server.list(project);
    },
    server.put,
    server.remove
  );
  try {
    await page.section.findByRole("alert");
    failing = false;
    await user.click(page.section.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(page.queryClient.isFetching()).toBe(1));
    expect(await page.section.findByRole("button", { name: "Retrying…" })).toHaveFocus();
    expect(page.section.queryByText("No architecture sources yet.")).not.toBeInTheDocument();

    retried.resolve();
    expect(await page.section.findByText("No architecture sources yet.")).toBeInTheDocument();
    expect(page.section.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    page.restore();
  }
});

test("a new project whose first read is out says the sources are loading where no project has one", async () => {
  const server = sourceServer([]);
  const held = heldRead(server, "OPS");
  const page = await sourcesOf(held.list, server.put, server.remove);
  try {
    await page.section.findByText("No architecture sources yet.");
    page.listProjects.mockResolvedValue([core, ops]);
    await act(() => page.queryClient.invalidateQueries({ queryKey: projectsQuery().queryKey }));
    await act(() => held.asked);
    expect(page.section.getByText("Loading architecture sources…")).toBeInTheDocument();
    expect(page.section.queryByText("No architecture sources yet.")).not.toBeInTheDocument();

    held.read.resolve();
    expect(await page.section.findByText("No architecture sources yet.")).toBeInTheDocument();
  } finally {
    page.restore();
  }
});

test("a refresh that Dispatch could not make shows the reason on the source's row", async () => {
  const server = sourceServer([architectureSource]);
  const reason = "the Dispatch GitHub App cannot read legion/arch";
  const sync = spyOn(api, "syncArchitectureSource").mockImplementation(
    server.syncs({ last_error: reason })
  );
  const page = await sourcesOf(server.list, server.put, server.remove);
  try {
    await page.section.findByRole("cell", { name: "Access verified" });
    await userEvent.setup().click(
      page.section.getByRole("button", {
        name: "Refresh architecture source legion/arch for CORE",
      })
    );
    expect(await page.section.findByRole("cell", { name: reason })).toBeDefined();
  } finally {
    page.restore();
    sync.mockRestore();
  }
});
