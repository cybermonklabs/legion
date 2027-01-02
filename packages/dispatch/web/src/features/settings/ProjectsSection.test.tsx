import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import type { AuthenticatedUser, Project } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the submit site below is a form submitted with no control pressed, which user-event has no form for
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { realClock, tick } from "../../__tests__/fake-clock";
import { pressHeld } from "../../__tests__/held-press";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { lateEndings } from "../../__tests__/late-endings";
import { listOf, rows, textBoxes } from "../../__tests__/list-picks";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import type { DispatchUser } from "../../api/read-shapes";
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
  "$label, held while the create is out, keeps the focus, and a second press sends nothing",
  async ({ label, role }) => {
    const user = userEvent.setup();
    const listProjects = spyOn(api, "listProjects").mockResolvedValue([core]);
    const listDefaults = spyOn(api, "listProjectDefaultAssignees").mockResolvedValue([]);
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
      await pressHeld(user, screen.getByRole(role, { name: label }), {
        name: label,
        sent: () => createProject.mock.calls.length,
      });
      expect(screen.getByRole("button", { name: "New project" })).toHaveAttribute(
        "aria-busy",
        "true"
      );
    } finally {
      await act(async () => answer.reject(new ApiError(403, { code: "FORBIDDEN", error: "no" })));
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
  const stubs = {
    createProject: spyOn(api, "createProject").mockImplementation(async (input) => ({
      ...core,
      default_assignee: input.default_assignee ?? "alice",
      key: input.key,
      name: input.name,
    })),
    listDefaults: spyOn(api, "listProjectDefaultAssignees").mockResolvedValue([
      { assignee: "alice", project: "CORE" },
    ]),
    listProjects: spyOn(api, "listProjects").mockResolvedValue([core]),
    listUsers: spyOn(api, "listUsers").mockImplementation(readUsers),
    whoAmI: spyOn(api, "whoAmI").mockImplementation(whoAmI),
  };
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={queryClient}>
      <ProjectsSection />
    </QueryClientProvider>
  );
  return {
    ...stubs,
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
