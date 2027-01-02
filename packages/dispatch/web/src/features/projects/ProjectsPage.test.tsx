import { afterEach, expect, spyOn, test } from "bun:test";
import type { Project } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { ApiError, api } from "../../api/client";
import type { ProjectDefaultAssignee } from "../../api/read-shapes";
import { KeymapProvider } from "../../components/KeymapProvider";
import { ProjectsPage } from "./ProjectsPage";

const core: Project = {
  created_at: "2026-09-01T00:00:00Z",
  default_repo: "acme/core",
  gated_steps: [],
  key: "CORE",
  name: "Core platform",
  open_asks: 0,
  proven_sessions: false,
};
const { default_repo: _repository, ...bare } = core;
const ops: Project = { ...bare, key: "OPS", name: "operations" };
const zeta: Project = { ...bare, key: "ZETA", name: "Accounting" };

const ASSIGNEES: ProjectDefaultAssignee[] = [
  { assignee: "alice", project: "CORE" },
  { assignee: "bob", project: "OPS" },
];

const restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores.splice(0).reverse()) restore();
  localStorage.clear();
});

function draw({ projects = [core, ops, zeta], width = 1000 } = {}) {
  const sizes = (["clientHeight", "offsetHeight"] as const).map((name) => {
    const own = Object.getOwnPropertyDescriptor(HTMLElement.prototype, name);
    Object.defineProperty(HTMLElement.prototype, name, {
      configurable: true,
      get() {
        return this.dataset.testid === "projects-table-scroll" ? 6000 : 40;
      },
    });
    return () => {
      if (own) Object.defineProperty(HTMLElement.prototype, name, own);
      else Reflect.deleteProperty(HTMLElement.prototype, name);
    };
  });
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const box = this.getAttribute("data-testid") === "projects-table-scroll";
    return new DOMRect(0, 0, box ? width : 0, 40);
  });
  const listProjects = spyOn(api, "listProjects").mockResolvedValue(projects);
  const listDefaults = spyOn(api, "listProjectDefaultAssignees").mockResolvedValue(ASSIGNEES);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const show = () => {
    const view = render(
      <MemoryRouter initialEntries={["/projects"]}>
        <QueryClientProvider client={queryClient}>
          <KeymapProvider>
            <ProjectsPage />
          </KeymapProvider>
        </QueryClientProvider>
      </MemoryRouter>
    );
    restores.push(() => view.unmount());
  };
  restores.push(() => {
    queryClient.clear();
    for (const spy of [listDefaults, listProjects, rect]) spy.mockRestore();
    for (const restore of sizes) restore();
  });
  return { listDefaults, listProjects, show };
}

const cells = async (name: string) =>
  within(await screen.findByRole("row", { name }))
    .getAllByRole("cell")
    .map((cell) => cell.textContent);

test("each project stands with its key, name, default assignee and repository, in the order of the names", async () => {
  draw().show();
  expect(await cells("CORE Core platform")).toEqual([
    "CORE",
    "Core platform",
    "alice",
    "acme/core",
  ]);
  await waitFor(async () =>
    expect(await cells("OPS operations")).toEqual(["OPS", "operations", "bob", "None"])
  );
  expect(await cells("ZETA Accounting")).toEqual(["ZETA", "Accounting", "None", "None"]);
  expect(screen.getAllByRole("link").map((link) => link.getAttribute("href"))).toEqual([
    "/projects/ZETA",
    "/projects/CORE",
    "/projects/OPS",
  ]);
});

test("on a phone the default assignee and the repository stand under the name, and no word for a repository that is not set", async () => {
  draw({ width: 340 }).show();
  await waitFor(async () =>
    expect(await cells("CORE Core platform")).toEqual(["CORE", "Core platformalice · acme/core"])
  );
  expect(await cells("OPS operations")).toEqual(["OPS", "operationsbob"]);
  expect(await cells("ZETA Accounting")).toEqual(["ZETA", "Accountingno default assignee"]);
});

test("default assignees that cannot be read leave the projects, say so above them, and Retry reads them again", async () => {
  const user = userEvent.setup();
  const { listDefaults, listProjects, show } = draw();
  listDefaults.mockRejectedValue(new ApiError(500, { error: "away" }));
  show();
  const line = await screen.findByText("Could not load the default assignees.");
  expect(await cells("CORE Core platform")).toEqual([
    "CORE",
    "Core platform",
    "Unavailable",
    "acme/core",
  ]);
  const answer = Promise.withResolvers<ProjectDefaultAssignee[]>();
  listDefaults.mockReturnValue(answer.promise);
  await user.click(screen.getByRole("button", { name: "Retry loading the default assignees" }));
  expect(line).toBeVisible();
  answer.resolve(ASSIGNEES);
  await waitFor(() => expect(line).not.toBeInTheDocument());
  expect(await cells("CORE Core platform")).toEqual([
    "CORE",
    "Core platform",
    "alice",
    "acme/core",
  ]);
  expect(screen.getByTestId("projects-table-scroll")).toHaveFocus();
  expect(listProjects).toHaveBeenCalledTimes(1);
});

test("while the default assignees are out, their cells say that they load", async () => {
  const { listDefaults, show } = draw();
  listDefaults.mockReturnValue(new Promise(() => {}));
  show();
  expect(await cells("ZETA Accounting")).toEqual(["ZETA", "Accounting", "Loading…", "None"]);
});

test("a deployment with no project says so, and a search that finds none says that", async () => {
  const user = userEvent.setup();
  const first = draw({ projects: [] });
  first.show();
  expect(await screen.findByText("No projects yet.")).toBeVisible();
  for (const restore of restores.splice(0).reverse()) restore();

  draw().show();
  await screen.findByRole("row", { name: "CORE Core platform" });
  await user.type(screen.getByRole("searchbox", { name: "Search projects" }), "acme/core");
  await waitFor(() => expect(screen.getAllByRole("link")).toHaveLength(1));
  await user.keyboard("x");
  expect(await screen.findByText("No projects match.")).toBeVisible();
});

test("New project opens the dialog, and Cancel gives the focus back to it", async () => {
  const user = userEvent.setup();
  draw().show();
  const open = await screen.findByRole("button", { name: "New project" });
  await user.click(open);
  await user.click(
    within(screen.getByRole("dialog", { name: "New project" })).getByRole("button", {
      name: "Cancel",
    })
  );
  expect(screen.queryByRole("dialog")).toBeNull();
  await waitFor(() => expect(open).toHaveFocus());
});
