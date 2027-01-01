import { beforeAll, expect, spyOn, test } from "bun:test";
import type { Project } from "@legion/contracts";
import {
  GITHUB_REPOSITORY_NAMES,
  parseGitHubRepository,
} from "@legion/contracts/github-repository-names";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createElement } from "react";
import { keyedAttempt } from "../__tests__/keyed-attempt";
import { boxTakes, rowsAsTyped, serverTakes } from "../__tests__/repository-rows";
import { api } from "../api/client";
import { repoParams, storedRepoParams } from "../api/paths";
import { warmMarkdownRenderer } from "../features/refs/markdown-engine";
import { ArchitectureSourcesSection } from "../features/settings/ArchitectureSourcesSection";
import { NOT_OWNER_NAME } from "../features/settings/classes";
import { ProjectsSection } from "../features/settings/ProjectsSection";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const notOwnerRepo = "repository must be formatted as owner/repo";

function pathReadOf(
  params: (repo: string) => { owner: string; repo: string },
  value: string
): string | null {
  try {
    const { owner, repo } = params(value);
    const read = parseGitHubRepository(`${owner}/${repo}`);
    return read === undefined ? null : `${read.owner}/${read.name}`;
  } catch (error) {
    return error instanceof Error ? error.message : String(error);
  }
}

test("the path repoParams builds for each accepted row reads back as its repository, and each refused row throws", () => {
  expect(
    Object.fromEntries(
      GITHUB_REPOSITORY_NAMES.map(({ value }) => [value, pathReadOf(repoParams, value)])
    )
  ).toEqual(
    Object.fromEntries(
      GITHUB_REPOSITORY_NAMES.map(({ repository, value }) => [
        value,
        repository === null ? notOwnerRepo : `${repository.owner}/${repository.name}`,
      ])
    )
  );
});

test("the path storedRepoParams builds for each accepted row's stored name reads back as that name, and a value that is no stored name throws", () => {
  const stored = GITHUB_REPOSITORY_NAMES.flatMap(({ repository }) =>
    repository === null ? [] : [`${repository.owner}/${repository.name}`]
  );
  expect(
    Object.fromEntries(stored.map((name) => [name, pathReadOf(storedRepoParams, name)]))
  ).toEqual(Object.fromEntries(stored.map((name) => [name, name])));
  const notStored = ["owner/X", "Owner/x", "a/b/c", "owner", "", "owner/.git"];
  expect(
    Object.fromEntries(notStored.map((value) => [value, pathReadOf(storedRepoParams, value)]))
  ).toEqual(Object.fromEntries(notStored.map((value) => [value, notOwnerRepo])));
});

test("the default-repository cell sends each row the server takes, and refuses each it refuses", async () => {
  const user = userEvent.setup();
  let projects: Project[] = rowsAsTyped.map((_, index) => ({
    created_at: "2026-09-01T00:00:00Z",
    gated_steps: [],
    key: `R${index}`,
    name: `Row ${index}`,
    open_asks: 0,
    proven_sessions: false,
  }));
  const listProjects = spyOn(api, "listProjects").mockImplementation(async () => [...projects]);
  const listDefaults = spyOn(api, "listProjectDefaultAssignees").mockResolvedValue([]);
  const patch = spyOn(api, "patchProject").mockImplementation(async (project, input) => {
    const stored = input.default_repository?.toLowerCase();
    projects = projects.map((row) =>
      row.key === project && stored !== undefined ? { ...row, default_repo: stored } : row
    );
    const { default_repo: repo, ...saved } = projects.find(({ key }) => key === project) as Project;
    return repo === undefined ? saved : { ...saved, default_repository: repo };
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });

  try {
    render(
      createElement(QueryClientProvider, { client: queryClient }, createElement(ProjectsSection))
    );
    const pressed: { cell: HTMLElement; project: string; value: string }[] = [];
    for (const [index, { value }] of rowsAsTyped.entries()) {
      const project = `R${index}`;
      const box = await screen.findByRole<HTMLInputElement>("textbox", {
        name: `Default repository of ${project}`,
      });
      await user.click(box);
      if (value !== "") await user.paste(value);
      const cell = box.closest("td") as HTMLElement;
      await user.click(
        within(cell).getByRole("button", { name: `Save the default repository of ${project}` })
      );
      pressed.push({ cell, project, value });
    }
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));

    expect(
      pressed.map(({ cell, project, value }) => ({
        value,
        refusal: within(cell).queryByRole("alert")?.textContent ?? null,
        sent: patch.mock.calls.filter((call) => call[0] === project).map((call) => call[1]),
      }))
    ).toEqual(
      rowsAsTyped.map(({ repository, typed, value }) => ({
        value,
        refusal: repository === null ? NOT_OWNER_NAME : null,
        sent: repository === null || repository === "clear" ? [] : [{ default_repository: typed }],
      }))
    );
    for (const call of patch.mock.calls) expect(call[2]).toEqual(keyedAttempt);
  } finally {
    cleanup();
    queryClient.clear();
    listProjects.mockRestore();
    listDefaults.mockRestore();
    patch.mockRestore();
  }
});

test("the architecture source form's repository box takes exactly the rows the server takes", async () => {
  const user = userEvent.setup();
  const listSources = spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]);
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([
    {
      created_at: "2026-09-01T00:00:00Z",
      gated_steps: [],
      key: "CORE",
      name: "Core",
      open_asks: 0,
      proven_sessions: false,
    },
  ]);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  try {
    render(
      createElement(
        QueryClientProvider,
        { client: queryClient },
        createElement(ArchitectureSourcesSection)
      )
    );
    const box = await screen.findByLabelText<HTMLInputElement>("Source repository");
    expect(await boxTakes(user, box)).toEqual(serverTakes);
  } finally {
    cleanup();
    queryClient.clear();
    listSources.mockRestore();
    listProjects.mockRestore();
  }
});
