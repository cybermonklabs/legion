import { expect, spyOn, test } from "bun:test";
import { GITHUB_REPOSITORY_NAMES } from "@legion/contracts/github-repository-names";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: this file keeps fireEvent for the focus that arms the lazy read of the project list, which user-event has no form for
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import {
  type Commits,
  type HeldNotifications,
  holdNotifications,
  recordCommits,
} from "../../__tests__/commits";
import { pressAsInputMethod } from "../../__tests__/input-method-keys";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { listOf, openList, pick, pickNamed, rows, textBoxes } from "../../__tests__/list-picks";
import { rowsAsTyped, serverTakes } from "../../__tests__/repository-rows";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import type { Issue, IssueDetails, IssueSummary, Project } from "../../api/types";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { NoTooltips } from "../issue-page/NoTooltips";
import { PAGE_CHROME_ATTRIBUTE } from "../issue-page/page-structure";
import { CONTROL_LABELS, STATE_LINES } from "../issue-page/page-words";
import { draw, settleReads, undraw } from "../issue-page/shared-controls-fixture";
import { NOT_OWNER_NAME } from "../settings/classes";
import { RepoControl } from "./RepoControl";

const issue: Issue = {
  advances: [],
  advances_revision: 0,
  assignee: null,
  claim: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  closed_at: null,
  created_at: "2026-10-01T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  due_date: null,
  external_links: [],
  key: "CORE-1",
  labels: [],
  last_seq: 1,
  number: 1,
  parent: null,
  blocked_by: [],
  needs: [],
  plan_artifact_id: "",
  decisions_artifact_id: "",
  primary_artifact_id: "artifact-1",
  verification_artifact_id: "",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  project: "CORE",
  rank: "U",
  repo: null,
  resolved_repo: "acme/widgets",
  route: null,
  status: "todo",
  title: "Repository work",
  updated_at: "2026-10-01T00:00:00Z",
};
const summary: IssueSummary = {
  advances: [],
  advances_revision: 0,
  assignee: null,
  blocked_by: [],
  needs: [],
  claim: null,
  components: issue.components,
  key: issue.key,
  labels: [],
  last_seq: 1,
  open_asks: 0,
  parent: null,
  primary_artifact_id: "artifact-1",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  progress: { tasks: null, children: null },
  rank: "U",
  repo: null,
  resolved_repo: "acme/widgets",
  due_date: null,
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
  status: "todo",
  title: issue.title,
  updated_at: issue.updated_at,
  closed_at: issue.closed_at,
  created_by: issue.created_by,
  created_at: issue.created_at,
};

const projects: Project[] = [
  {
    created_at: "2026-10-01T00:00:00Z",
    default_repo: "acme/widgets",
    gated_steps: [],
    key: "CORE",
    name: "Core",
    open_asks: 0,
    proven_sessions: false,
  },
  {
    created_at: "2026-10-01T00:00:00Z",
    default_repo: "other/thing",
    gated_steps: [],
    key: "OTHER",
    name: "Other",
    open_asks: 0,
    proven_sessions: false,
  },
];

const noCoreDefault: Project[] = projects.map(({ default_repo, ...project }) =>
  project.key === "CORE" ? project : { ...project, default_repo }
);

const detailKey = ["issue", issue.key] as const;
const listKey = ["issues", "project", issue.project] as const;

function CachedControl({ commits }: { commits: Commits<string | null> }): ReactNode {
  const cached = useQuery<IssueDetails>({
    queryKey: detailKey,
    queryFn: () => Promise.reject(new Error("the test seeds this query")),
    staleTime: Number.POSITIVE_INFINITY,
  });
  if (cached.data === undefined) {
    return null;
  }
  return (
    <commits.Recorded host={cached.data.repo}>
      <RepoControl
        issueKey={cached.data.key}
        project={cached.data.project}
        repo={cached.data.repo}
        resolvedRepo={cached.data.resolved_repo}
      />
    </commits.Recorded>
  );
}

function renderControl(
  own: { repo: string | null; resolvedRepo: string | null },
  listed: Project[] = projects,
  { failFirstRead = false }: { failFirstRead?: boolean } = {}
) {
  const listProjects = spyOn(api, "listProjects").mockResolvedValue(listed);
  if (failFirstRead) {
    listProjects.mockRejectedValueOnce(new Error("the network dropped the read"));
  }
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  queryClient.setQueryData<IssueDetails>(detailKey, {
    ...issue,
    repo: own.repo,
    resolved_repo: own.resolvedRepo,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    holder_state: null,
    last_seen: null,
    takeable_at: null,
    artifacts: [],
    children: [],
    design_gates: [],
    open_asks: [],
    progress: { tasks: null, children: null },
    referenced_by_count: null,
  });
  queryClient.setQueryData(listKey, [
    { ...summary, repo: own.repo, resolved_repo: own.resolvedRepo },
  ]);
  const user = userEvent.setup();
  const commits = recordCommits<string | null>(() => {
    const drawn = trigger();
    const title = drawn.querySelector(".truncate")?.getAttribute("title");
    const spoken = document.getElementById(
      drawn.getAttribute("aria-describedby") ?? ""
    )?.textContent;
    return `${title} | ${drawn.querySelector(badge)?.textContent} | ${spoken}`;
  });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <CachedControl commits={commits} />
    </QueryClientProvider>
  );
  return {
    commits,
    user,
    listProjects,
    queryClient,
    unmount: () => {
      view.unmount();
      listProjects.mockRestore();
    },
  };
}

const REPOSITORY = "Repository of CORE-1";

function trigger(): HTMLButtonElement {
  return screen.getByRole("button", { name: pickNamed(REPOSITORY) }) as HTMLButtonElement;
}

const badge = "span.font-mono";

function searchBox(): HTMLInputElement {
  return screen.getByRole("combobox", { name: "Search repositories" }) as HTMLInputElement;
}

async function chooseTyped(user: UserEvent, repo: string): Promise<void> {
  await user.clear(searchBox());
  await user.click(searchBox());
  await user.paste(repo);
  await user.click(screen.getByRole("option", { name: `Use "${repo}"` }));
}

async function giveTyped(user: UserEvent, repo: string): Promise<void> {
  await openList(user, REPOSITORY);
  await chooseTyped(user, repo);
}

test("RepoControl lists the project's default repository, shows the resolved one, and patches repo", async () => {
  const network = spyOn(globalThis, "fetch").mockRejectedValue(
    new Error("RepoControl sent a request")
  );
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issue,
    repo: "acme/widgets",
    resolved_repo: "acme/widgets",
    last_seq: 2,
  });
  const { listProjects, queryClient, unmount, user } = renderControl({
    repo: null,
    resolvedRepo: "acme/widgets",
  });
  try {
    expect(screen.getByText("acme/widgets", { selector: badge })).toBeTruthy();
    expect(trigger()).toHaveAccessibleDescription(
      "acme/widgets, inherited or the project's default"
    );
    expect(listProjects).not.toHaveBeenCalled();
    // A focus with no press before it: user-event has no form for a bare focus.
    fireEvent.focus(trigger());
    await waitFor(() => expect(listProjects).toHaveBeenCalled());
    const list = await openList(user, REPOSITORY);
    await waitFor(() => expect(rows(list)).toEqual(["✓Inherit", "acme/widgets"]));
    expect(listProjects).toHaveBeenCalledTimes(1);
    await user.click(within(list).getByRole("option", { name: "acme/widgets" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: "acme/widgets" }, keyedAttempt)
    );
    await waitFor(() =>
      expect(queryClient.getQueryData<IssueDetails>(detailKey)?.last_seq).toBe(2)
    );
    expect(trigger()).toHaveAccessibleName(`${REPOSITORY} acme/widgets`);
    expect(screen.getByText("acme/widgets", { selector: badge })).toBeTruthy();
    expect(queryClient.getQueryData<IssueSummary[]>(listKey)?.[0]?.repo).toBe("acme/widgets");
    expect(network).not.toHaveBeenCalled();
  } finally {
    unmount();
    patchIssue.mockRestore();
    network.mockRestore();
  }
});

test("RepoControl writes an owner/name that is not the project's default", async () => {
  const patchIssue = answerIssuePatches()
    .mockResolvedValueOnce({ ...issue, repo: "other/thing", resolved_repo: "other/thing" })
    .mockResolvedValueOnce({ ...issue, repo: "zed/elsewhere", resolved_repo: "zed/elsewhere" });
  const { queryClient, unmount, user } = renderControl({
    repo: null,
    resolvedRepo: "acme/widgets",
  });
  try {
    const list = await openList(user, REPOSITORY);
    await waitFor(() => expect(rows(list)).toEqual(["✓Inherit", "acme/widgets"]));
    await chooseTyped(user, "other/thing");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: "other/thing" }, keyedAttempt)
    );
    await waitFor(() => expect(trigger()).toHaveAccessibleName(`${REPOSITORY} other/thing`));
    await giveTyped(user, "zed/elsewhere");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: "zed/elsewhere" }, keyedAttempt)
    );
    await waitFor(() =>
      expect(queryClient.getQueryData<IssueDetails>(detailKey)?.repo).toBe("zed/elsewhere")
    );
    expect(screen.getByText("zed/elsewhere", { selector: badge })).toBeTruthy();
    expect(rows(await openList(user, REPOSITORY))).toEqual([
      "Inherit",
      "acme/widgets",
      "✓zed/elsewhere",
    ]);
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("RepoControl sends null for Inherit", async () => {
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issue,
    repo: null,
    resolved_repo: "acme/widgets",
  });
  const { unmount, user } = renderControl({ repo: "acme/gadgets", resolvedRepo: "acme/gadgets" });
  try {
    expect(trigger()).toHaveAccessibleName(`${REPOSITORY} acme/gadgets`);
    await pick(user, REPOSITORY, "Inherit");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: null }, keyedAttempt)
    );
    await waitFor(() => expect(screen.getByText("acme/widgets", { selector: badge })).toBeTruthy());
    expect(trigger()).toHaveAccessibleName(`${REPOSITORY} acme/widgets`);
    expect(trigger()).toHaveAccessibleDescription(
      "acme/widgets, inherited or the project's default"
    );
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("Clear × hands the focus on at its press", async () => {
  const answer = Promise.withResolvers<Issue>();
  const patch = answerIssuePatches().mockReturnValue(answer.promise);
  const user = userEvent.setup();
  const listProjects = spyOn(api, "listProjects").mockResolvedValue(projects);
  const view = draw(
    <RepoControl
      issueKey="CORE-1"
      project="CORE"
      repo="acme/gadgets"
      resolvedRepo="acme/gadgets"
    />,
    "inside"
  );
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const clear = screen.getByRole("button", { name: "Clear the repository of CORE-1" });
    act(() => clear.focus());
    await user.keyboard("{Enter}");
    expect(clear).not.toBeInTheDocument();
    expect(document.activeElement).toBe(screen.getByLabelText(REPOSITORY));
    await waitFor(() => expect(patch).toHaveBeenCalledWith("CORE-1", { repo: null }, keyedAttempt));
  } finally {
    await act(async () => answer.resolve(issue));
    stopFixup();
    undraw(view);
    listProjects.mockRestore();
    patch.mockRestore();
  }
});

test("RepoControl sends the clear alone when a repository was typed first", async () => {
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issue,
    repo: null,
    resolved_repo: "acme/widgets",
  });
  const { unmount, user } = renderControl({ repo: "acme/gadgets", resolvedRepo: "acme/gadgets" });
  try {
    const list = await openList(user, REPOSITORY);
    await user.click(searchBox());
    await user.paste("zed/other");
    expect(within(list).getByRole("option", { name: 'Use "zed/other"' })).toBeTruthy();
    await user.clear(searchBox());
    expect(within(list).queryByRole("option", { name: /^Use / })).not.toBeInTheDocument();
    await user.click(within(list).getByRole("option", { name: "Inherit" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: null }, keyedAttempt)
    );
    await waitFor(() => expect(screen.getByText("acme/widgets", { selector: badge })).toBeTruthy());
    expect(trigger()).toHaveAccessibleDescription(
      "acme/widgets, inherited or the project's default"
    );
    expect(patchIssue.mock.calls.map(([, patch]) => patch)).toEqual([{ repo: null }]);
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("RepoControl's pattern, as a browser compiles it, takes exactly the rows the server takes", () => {
  const listProjects = spyOn(api, "listProjects").mockResolvedValue(projects);
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <NoTooltips>
        <RepoControl issueKey="CORE-1" project="CORE" repo={null} resolvedRepo="acme/widgets" />
      </NoTooltips>
    </QueryClientProvider>
  );
  try {
    const box = screen.getByLabelText(REPOSITORY);
    const compiled = new RegExp(`^(?:${box.getAttribute("pattern") ?? ""})$`, "v");
    expect(
      GITHUB_REPOSITORY_NAMES.map(({ value }) => ({ value, takes: compiled.test(value) }))
    ).toEqual(serverTakes);
  } finally {
    view.unmount();
    listProjects.mockRestore();
  }
});

test.each(rowsAsTyped)(
  "inside NoTooltips the repository box reads $value by the server's rule",
  async (row) => {
    const taken = row.repository === null || row.repository === "clear" ? null : row.repository;
    const stored = taken === null ? null : `${taken.owner}/${taken.name}`;
    const patchIssue = answerIssuePatches().mockResolvedValue({
      ...issue,
      repo: stored,
      resolved_repo: stored ?? "acme/widgets",
    });
    const listProjects = spyOn(api, "listProjects").mockResolvedValue(projects);
    const queryClient = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    const user = userEvent.setup();
    const own = row.repository === "clear" ? "acme/gadgets" : null;
    const view = render(
      <QueryClientProvider client={queryClient}>
        <NoTooltips>
          <RepoControl
            issueKey="CORE-1"
            project="CORE"
            repo={own}
            resolvedRepo={own ?? "acme/widgets"}
          />
        </NoTooltips>
      </QueryClientProvider>
    );
    try {
      const box = screen.getByLabelText(REPOSITORY) as HTMLInputElement;
      if (row.repository === "clear") {
        await user.clear(box);
        await user.keyboard("{Enter}");
        await waitFor(() =>
          expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: null }, keyedAttempt)
        );
        expect(screen.queryByRole("alert")).toBeNull();
        expect(screen.queryByText(NOT_OWNER_NAME)).not.toBeInTheDocument();
        return;
      }
      await user.click(box);
      await user.paste(row.value);
      await user.keyboard("{Enter}");
      if (row.repository === null) {
        expect(await screen.findByRole("alert")).toHaveTextContent(NOT_OWNER_NAME);
        expect(box.value).toBe(row.value);
        expect(box).toHaveAttribute("aria-invalid", "true");
        expect(patchIssue).not.toHaveBeenCalled();
        return;
      }
      await waitFor(() =>
        expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: row.typed }, keyedAttempt)
      );
      expect(screen.queryByText(NOT_OWNER_NAME)).not.toBeInTheDocument();
    } finally {
      view.unmount();
      listProjects.mockRestore();
      patchIssue.mockRestore();
    }
  }
);

test("RepoControl refuses a value that is not owner/name without writing it", async () => {
  const patchIssue = answerIssuePatches();
  const { unmount, user } = renderControl({ repo: null, resolvedRepo: "acme/widgets" });
  try {
    const list = await openList(user, REPOSITORY);
    const panel = list.parentElement as HTMLElement;
    await chooseTyped(user, "acme gadgets");
    expect(await within(panel).findByRole("alert")).toHaveTextContent(NOT_OWNER_NAME);
    expect(patchIssue).not.toHaveBeenCalled();
    expect(searchBox().value).toBe("acme gadgets");
    expect(searchBox()).toHaveAttribute("aria-invalid", "true");
    expect(searchBox()).toHaveFocus();
    await user.clear(searchBox());
    expect(within(panel).queryByText(NOT_OWNER_NAME)).not.toBeInTheDocument();
    expect(searchBox()).not.toHaveAttribute("aria-invalid");
    patchIssue.mockResolvedValue({ ...issue, repo: "zed/gadgets", resolved_repo: "zed/gadgets" });
    await chooseTyped(user, "zed/gadgets");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: "zed/gadgets" }, keyedAttempt)
    );
    expect(screen.queryByRole("listbox", { name: `${REPOSITORY} options` })).toBeNull();
    expect(screen.queryByText(NOT_OWNER_NAME)).not.toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("RepoControl's line wraps, and the server's refusal is an item of its own beside a badge that narrows to the line", async () => {
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new ApiError(400, { code: "INVALID_ISSUE", error: "repo refused by the server" })
  );
  const { unmount, user } = renderControl({ repo: null, resolvedRepo: "acme/widgets" });
  try {
    await giveTyped(user, "acme/gadgets");
    const refusal = await screen.findByText("repo refused by the server");
    const place = trigger().parentElement;
    const line = place?.parentElement;
    if (place == null || line == null) throw new Error("expected the trigger in a line");
    expect(line.contains(refusal)).toBe(true);
    expect(line.classList.contains("flex-wrap")).toBe(true);
    expect(line.classList.contains("w-full")).toBe(true);
    expect(place.contains(refusal)).toBe(false);
    expect(place.classList.contains("max-w-full")).toBe(true);
    expect(place.classList.contains("min-w-0")).toBe(true);
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test.each(rowsAsTyped)("RepoControl reads $value by the server's rule", async (row) => {
  const taken = row.repository === null || row.repository === "clear" ? null : row.repository;
  const stored = taken === null ? null : `${taken.owner}/${taken.name}`;
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issue,
    repo: stored,
    resolved_repo: stored ?? "acme/widgets",
  });
  const { queryClient, unmount, user } = renderControl({
    repo: null,
    resolvedRepo: "acme/widgets",
  });
  try {
    const list = await openList(user, REPOSITORY);
    const panel = list.parentElement as HTMLElement;
    if (row.repository === "clear") {
      expect(searchBox().value).toBe("");
      expect(screen.queryByRole("option", { name: /^Use / })).toBeNull();
      expect(screen.queryByRole("alert")).toBeNull();
      expect(patchIssue).not.toHaveBeenCalled();
      return;
    }
    await user.clear(searchBox());
    await user.click(searchBox());
    await user.paste(row.value);
    await user.click(screen.getByRole("option", { name: `Use "${row.typed}"` }));
    if (stored === null) {
      expect(await within(panel).findByRole("alert")).toHaveTextContent(NOT_OWNER_NAME);
      expect(patchIssue).not.toHaveBeenCalled();
      expect(searchBox().value).toBe(row.value);
      expect(searchBox()).toHaveAttribute("aria-invalid", "true");
      return;
    }
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: row.typed }, keyedAttempt)
    );
    await waitFor(() =>
      expect(queryClient.getQueryData<IssueDetails>(detailKey)?.repo).toBe(stored)
    );
    expect(screen.queryByText(NOT_OWNER_NAME)).not.toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("RepoControl writes nothing when the list is left by Escape or Tab with a repository typed", async () => {
  const patchIssue = answerIssuePatches();
  const { unmount, user } = renderControl({ repo: "acme/gadgets", resolvedRepo: "acme/gadgets" });
  try {
    for (const leave of [() => user.keyboard("{Escape}"), () => user.tab()]) {
      await openList(user, REPOSITORY);
      await user.click(searchBox());
      await user.paste("acme/gadgets-typo");
      await leave();
      expect(screen.queryByRole("listbox", { name: `${REPOSITORY} options` })).toBeNull();
      expect(trigger()).toHaveFocus();
      expect(trigger()).toHaveAccessibleName(`${REPOSITORY} acme/gadgets`);
    }
    await openList(user, REPOSITORY);
    expect(searchBox().value).toBe("");
    await act(async () => {});
    expect(patchIssue).not.toHaveBeenCalled();
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("RepoControl's list keeps what was typed on an input method's Escape, and leaves on a plain Escape", async () => {
  const patchIssue = answerIssuePatches();
  const { unmount, user } = renderControl({ repo: "acme/gadgets", resolvedRepo: "acme/gadgets" });
  const list = () => screen.queryByRole("listbox", { name: `${REPOSITORY} options` });
  try {
    await openList(user, REPOSITORY);
    await user.click(searchBox());
    await user.paste("acme/gadgets-typo");
    const typed = searchBox();
    pressAsInputMethod(typed, "Escape", {
      beforePlain: () => {
        expect(list()).not.toBeNull();
        expect(typed.value).toBe("acme/gadgets-typo");
      },
    });
    await waitFor(() => expect(list()).toBeNull());
    expect(trigger()).toHaveAccessibleName(`${REPOSITORY} acme/gadgets`);
    expect(patchIssue).not.toHaveBeenCalled();
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("inside NoTooltips an input method's Escape leaves the repository box open, and a plain Escape closes it", async () => {
  const user = userEvent.setup();
  const listProjects = spyOn(api, "listProjects").mockResolvedValue(projects);
  const view = draw(
    <RepoControl inRow issueKey="CORE-1" project="CORE" repo={null} resolvedRepo={null} />,
    "inside"
  );
  const scope = within(view.container);
  const field = () => scope.queryByRole("combobox", { name: "Repository of CORE-1" });
  try {
    await user.click(
      scope.getByRole("button", { name: `${CONTROL_LABELS.none}, Repository of CORE-1` })
    );
    const typed = field();
    if (!(typed instanceof HTMLInputElement)) throw new Error("the none control opened no box");
    await settleReads();
    await user.keyboard("acme/web");
    expect(
      pressAsInputMethod(typed, "Escape", {
        beforePlain: () => {
          expect(field()).toBe(typed);
          expect(typed.value).toBe("acme/web");
        },
      })
    ).toEqual({ composing: true, plain: false, safari: true });
    expect(field()).toBeNull();
  } finally {
    undraw(view);
    listProjects.mockRestore();
  }
});

test.each([
  ["no repository", null, CONTROL_LABELS.none, STATE_LINES.closed],
  ["a repository", "acme/api", "acme/api", `acme/api ${STATE_LINES.closed}`],
] as const)(
  "inside NoTooltips a closed issue's row with %s keeps its focus, says that the issue is closed and opens no box",
  async (_, repo, shown, description) => {
    const user = userEvent.setup();
    const listProjects = spyOn(api, "listProjects").mockResolvedValue(projects);
    const view = draw(
      <RepoControl
        disabled
        inRow
        issueKey="CORE-1"
        project="CORE"
        repo={repo}
        resolvedRepo={repo}
      />,
      "inside"
    );
    try {
      await settleReads();
      const scope = within(view.container);
      const text = scope.getByRole("button", { name: `${shown}, ${REPOSITORY}` });
      expect(text).toHaveAttribute("aria-disabled", "true");
      expect(text).toHaveAccessibleDescription(description);
      expect(text).not.toHaveAttribute("title");
      expect(scope.getByText(STATE_LINES.closed)).toHaveAttribute(PAGE_CHROME_ATTRIBUTE);
      await user.tab();
      expect(text).toHaveFocus();
      await user.keyboard("{Enter}");
      await user.click(text);
      expect(text).toHaveFocus();
      expect(scope.queryByRole("combobox")).toBeNull();
    } finally {
      undraw(view);
      listProjects.mockRestore();
    }
  }
);

test("RepoControl writes nothing for a typed repository the issue already holds", async () => {
  const patchIssue = answerIssuePatches();
  const { unmount, user } = renderControl({ repo: "zed/own", resolvedRepo: "zed/own" });
  try {
    const list = await openList(user, REPOSITORY);
    await user.click(searchBox());
    await user.paste("zed/own");
    expect(rows(list)).toEqual(["✓zed/own"]);
    await user.keyboard("{Enter}");
    expect(screen.queryByRole("listbox", { name: `${REPOSITORY} options` })).toBeNull();
    await act(async () => {});
    expect(patchIssue).not.toHaveBeenCalled();
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test.each([
  [
    "inherited",
    { repo: null, resolvedRepo: "acme/widgets" },
    "acme/widgets, inherited or the project's default",
  ],
  ["own", { repo: "acme/gadgets", resolvedRepo: "acme/gadgets" }, "acme/gadgets"],
  ["unresolved", { repo: null, resolvedRepo: null }, "No repository"],
] as const)("RepoControl describes the %s repository", async (_state, own, want) => {
  const { unmount } = renderControl(own);
  try {
    await act(async () => {});
    expect(trigger()).toHaveAccessibleDescription(want);
    expect(trigger()).toHaveAccessibleName(`${REPOSITORY} ${own.resolvedRepo ?? "No repository"}`);
  } finally {
    unmount();
  }
});

test("RepoControl says No repository when nothing resolves", async () => {
  const { listProjects, unmount, user } = renderControl(
    { repo: null, resolvedRepo: null },
    noCoreDefault
  );
  try {
    expect(await screen.findByText("No repository", { selector: badge })).toBeTruthy();
    expect(screen.queryByText("Repository:")).toBeNull();
    expect(trigger()).toHaveAccessibleName(`${REPOSITORY} No repository`);
    await waitFor(() => expect(listProjects).toHaveBeenCalledTimes(1));
    await openList(user, REPOSITORY);
    expect(searchBox()).toHaveAttribute("placeholder", "owner/name");
  } finally {
    unmount();
  }
});

test("RepoControl shows the item for an issue whose project has no default repository", async () => {
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issue,
    repo: "zed/elsewhere",
    resolved_repo: "zed/elsewhere",
  });
  const { queryClient, unmount, user } = renderControl(
    { repo: null, resolvedRepo: null },
    noCoreDefault
  );
  try {
    await waitFor(() =>
      expect(queryClient.getQueryData<Project[]>(["projects"])).toEqual(noCoreDefault)
    );
    await act(async () => {});
    expect(screen.queryByText("Repository:")).toBeNull();
    expect(screen.getByText("No repository", { selector: badge })).toBeTruthy();
    expect(rows(await openList(user, REPOSITORY))).toEqual(["✓Inherit"]);
    await chooseTyped(user, "zed/elsewhere");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: "zed/elsewhere" }, keyedAttempt)
    );
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("RepoControl shows a failed project list read with a retry instead of hiding the item", async () => {
  const { listProjects, queryClient, unmount, user } = renderControl(
    { repo: null, resolvedRepo: null },
    projects,
    { failFirstRead: true }
  );
  try {
    expect(await screen.findByText("Could not load projects.")).toBeTruthy();
    expect(screen.getByText("No repository", { selector: badge })).toBeTruthy();
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(listProjects).toHaveBeenCalledTimes(2));
    await waitFor(() =>
      expect(screen.queryByText("Could not load projects.")).not.toBeInTheDocument()
    );
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(rows(await openList(user, REPOSITORY))).toEqual(["✓Inherit", "acme/widgets"]);
    expect(screen.getByText("No repository", { selector: badge })).toBeTruthy();
  } finally {
    unmount();
  }
});

test("RepoControl shows a failed project list read beside a resolved repository", async () => {
  const { unmount } = renderControl({ repo: null, resolvedRepo: "acme/widgets" }, projects, {
    failFirstRead: true,
  });
  try {
    // A focus with no press before it: user-event has no form for a bare focus.
    fireEvent.focus(trigger());
    expect(await screen.findByText("Could not load projects.")).toBeTruthy();
    expect(screen.getByText("acme/widgets", { selector: badge })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
  } finally {
    unmount();
  }
});

test("RepoControl rolls back and shows the server's refusal", async () => {
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new ApiError(400, {
      code: "INVALID_ISSUE",
      error: 'repo must be "owner/name" (got "zed/gadgets.git/extra")',
    })
  );
  const { unmount, user } = renderControl({ repo: null, resolvedRepo: "acme/widgets" });
  try {
    await giveTyped(user, "zed/gadgets");
    expect(
      await screen.findByText('repo must be "owner/name" (got "zed/gadgets.git/extra")')
    ).toBeTruthy();
    expect(trigger()).toHaveAccessibleDescription(
      "acme/widgets, inherited or the project's default"
    );
    expect(trigger()).toHaveAccessibleName(`${REPOSITORY} acme/widgets`);
    expect(screen.getByText("acme/widgets", { selector: badge })).toBeTruthy();
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("the issue header's Repository list holds a text box that narrows the repositories, and a pick writes the issue's own", async () => {
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issue,
    repo: "acme/widgets",
    resolved_repo: "acme/widgets",
  });
  const { unmount, user } = renderControl({ repo: "acme/gadgets", resolvedRepo: "acme/gadgets" });
  try {
    const before = new Set(textBoxes());
    await user.click(screen.getByRole("button", { name: pickNamed("Repository of CORE-1") }));
    await waitFor(() =>
      expect(screen.queryAllByRole("option", { name: "acme/widgets" }).length).toBeGreaterThan(0)
    );
    const own = textBoxes().filter((box) => !before.has(box));
    expect(own, "the Repository list holds no text box of its own").toHaveLength(1);
    const list = listOf(own[0] as HTMLElement);
    expect(within(list).getByRole("option", { name: "acme/gadgets" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    await user.type(own[0] as HTMLElement, "widg");
    await waitFor(() =>
      expect(
        within(list).queryAllByRole("option", { name: "acme/gadgets" }),
        `"widg" leaves acme/gadgets in the Repository list`
      ).toHaveLength(0)
    );
    expect(
      within(list).queryAllByRole("option", { name: "Inherit" }),
      `"widg" leaves Inherit in the Repository list`
    ).toHaveLength(0);
    await user.click(within(list).getByRole("option", { name: "acme/widgets" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: "acme/widgets" }, keyedAttempt)
    );
    expect(screen.queryByRole("listbox", { name: "Repository of CORE-1 options" })).toBeNull();
    expect(trigger()).toHaveFocus();
    await waitFor(() => expect(trigger()).toHaveAccessibleName(`${REPOSITORY} acme/widgets`));

    await user.keyboard("{Enter}");
    await screen.findByRole("listbox", { name: "Repository of CORE-1 options" });
    await user.keyboard("{Enter}");
    expect(screen.queryByRole("listbox", { name: "Repository of CORE-1 options" })).toBeNull();
    await act(async () => {});
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("the issue header's Repository list says the repositories are loading where a typed word matches none", async () => {
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issue,
    repo: "zed/elsewhere",
    resolved_repo: "zed/elsewhere",
  });
  const { listProjects, unmount, user } = renderControl({
    repo: null,
    resolvedRepo: "acme/widgets",
  });
  listProjects.mockReturnValue(new Promise(() => {}));
  try {
    const list = await openList(user, REPOSITORY);
    await user.click(searchBox());
    await user.paste("zed/elsewhere");
    expect(within(list).getByText("Loading repositories…")).toBeTruthy();
    await user.click(within(list).getByRole("option", { name: 'Use "zed/elsewhere"' }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: "zed/elsewhere" }, keyedAttempt)
    );
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("the issue header's Repository list says the repositories could not be loaded when their read fails", async () => {
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issue,
    repo: "zed/elsewhere",
    resolved_repo: "zed/elsewhere",
  });
  const { unmount, user } = renderControl({ repo: null, resolvedRepo: "acme/widgets" }, projects, {
    failFirstRead: true,
  });
  try {
    const failure = "Could not load projects.";
    const list = await openList(user, REPOSITORY);
    const panel = list.parentElement as HTMLElement;
    expect(await within(panel).findByText(failure)).toBeTruthy();
    expect(rows(list)).toEqual(["✓Inherit"]);
    await chooseTyped(user, "zed elsewhere");
    expect(within(panel).getByText(NOT_OWNER_NAME)).toBeTruthy();
    expect(within(panel).queryByText(failure)).not.toBeInTheDocument();
    await user.clear(searchBox());
    expect(within(panel).getByText(failure)).toBeTruthy();
    await chooseTyped(user, "zed/elsewhere");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: "zed/elsewhere" }, keyedAttempt)
    );
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("the issue header's Repository badge's tooltip says what the badge means, never the Inherit row's text", async () => {
  for (const [own, want, name] of [
    [
      { repo: null, resolvedRepo: "acme/widgets" },
      "Inherited or the project's default",
      "acme/widgets, inherited or the project's default",
    ],
    [{ repo: "acme/gadgets", resolvedRepo: "acme/gadgets" }, "acme/gadgets", "acme/gadgets"],
    [{ repo: null, resolvedRepo: null }, "", null],
  ] as const) {
    const { unmount } = renderControl({ ...own });
    try {
      const shown = await screen.findByRole("button", { name: pickNamed(REPOSITORY) });
      const which = own.repo ?? (own.resolvedRepo === null ? "no repository" : "inherited");
      expect(shown.querySelector(".truncate"), `${which}: the trigger's text`).toHaveAttribute(
        "title",
        want
      );
      const named = shown.querySelector(badge);
      expect(named?.textContent, `${which}: the badge's name`).toBe(
        own.resolvedRepo ?? "No repository"
      );
      expect(named?.getAttribute("title") ?? null, `${which}: the badge's name's title`).toBe(name);
    } finally {
      unmount();
    }
  }
});

test("RepoControl draws the pick, and the repository it resolves to, in every commit from Enter on, while its host still passes the inherited repository it replaces", async () => {
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { commits, queryClient, unmount, user } = renderControl({
    repo: null,
    resolvedRepo: "acme/widgets",
  });
  let notifications: HeldNotifications | undefined;
  try {
    await openList(user, REPOSITORY);
    await user.click(searchBox());
    await user.paste("acme/gadgets");
    const fromPress = commits.markAt(searchBox(), "keydown");
    notifications = holdNotifications();
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: "acme/gadgets" }, keyedAttempt)
    );
    expect(queryClient.getQueryData<IssueDetails>(detailKey)?.repo).toBe("acme/gadgets");
    expect(new Set(fromPress().map(({ host }) => host))).toEqual(new Set([null]));
    notifications.tell();
    expect(fromPress().at(-1)?.host).toBe("acme/gadgets");
    await act(async () => {
      save.resolve({ ...issue, repo: "acme/gadgets", resolved_repo: "acme/gadgets", last_seq: 2 });
      await save.promise;
    });
    await waitFor(() =>
      expect(queryClient.getQueryData<IssueDetails>(detailKey)?.last_seq).toBe(2)
    );
    expect(fromPress().map(({ drawn }) => drawn)).toEqual(
      fromPress().map(() => "acme/gadgets | acme/gadgets | acme/gadgets")
    );
  } finally {
    notifications?.tell();
    unmount();
    patchIssue.mockRestore();
  }
});

test("RepoControl writes nothing on the Enter that confirms an input method's word, and writes on a plain Enter", async () => {
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issue,
    repo: "acme/gadgets",
    resolved_repo: "acme/gadgets",
    last_seq: 2,
  });
  const { unmount, user } = renderControl({ repo: null, resolvedRepo: "acme/widgets" });
  try {
    await openList(user, REPOSITORY);
    await user.click(searchBox());
    await user.paste("acme/gadgets");
    expect(pressAsInputMethod(searchBox(), "Enter")).toEqual({
      composing: true,
      plain: false,
      safari: true,
    });
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: "acme/gadgets" }, keyedAttempt)
    );
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("RepoControl draws what Dispatch stored once its host is told, when the pick landed first as the repository its host passed at the press", async () => {
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issue,
    repo: "acme/widgets",
    resolved_repo: "acme/widgets",
    last_seq: 2,
  });
  const { queryClient, unmount, user } = renderControl({
    repo: "acme/widgets",
    resolvedRepo: "acme/widgets",
  });
  let notifications: HeldNotifications | undefined;
  try {
    await openList(user, REPOSITORY);
    await user.clear(searchBox());
    await user.click(searchBox());
    await user.paste("acme/widgets.git");
    notifications = holdNotifications();
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(queryClient.getQueryData<IssueDetails>(detailKey)?.last_seq).toBe(2)
    );
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: "acme/widgets.git" }, keyedAttempt);
    expect(notifications.held()).toBeGreaterThan(0);
    notifications.tell();
    expect(trigger()).toHaveAccessibleName(`${REPOSITORY} acme/widgets`);
  } finally {
    notifications?.tell();
    unmount();
    patchIssue.mockRestore();
  }
});
