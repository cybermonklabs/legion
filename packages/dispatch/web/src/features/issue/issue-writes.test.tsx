import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: this file keeps fireEvent for blur, submit, focus, one edit inside a single act batch, and one pick repeated inside a single act batch
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router-dom";

import { realClock } from "../../__tests__/fake-clock";
import { ALICE_DETAILS_KEY, openIssueDetails } from "../../__tests__/issue-details";
import { pickIn } from "../../__tests__/issue-picks";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { panelOf, pickNamed, rows } from "../../__tests__/list-picks";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { projectIssuesQueryKey } from "../../api/queries";
import type { Issue, IssueDetails, IssueSummary } from "../../api/types";
import { narrowIssue, patchAnswer } from "../issue-page/issue-fixtures";
import { titleWrittenElsewhere } from "../issue-page/title-elsewhere-fixture";
import type { IssueStatus } from "../project/board-model";
import { useBoardMoves } from "../project/board-moves";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { stoppedWriteNote } from "../writes/keyed-write";
import { IssuePage } from "./IssuePage";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const issue: IssueDetails = {
  route_status: null,
  route_holder: null,
  route_status_reason: null,
  holder_state: null,
  last_seen: null,
  takeable_at: null,
  advances: [],
  advances_revision: 0,
  artifacts: [
    {
      created_at: "2026-09-09T00:00:00Z",
      created_by: { id: "alice", kind: "user" },
      id: "artifact-1",
      issue_key: "CORE-1",
      project: "CORE",
      kind: "doc",
      name: "spec.md",
      primary: true,
      ref_key: "CORE-1/spec",
      session_id: null,
      slug: "spec",
      versions: [],
    },
  ],
  children: [],
  closed_at: null,
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  design_gates: [],
  due_date: null,
  external_links: [],
  key: "CORE-1",
  labels: [],
  last_seq: 250,
  number: 1,
  open_asks: [],
  progress: { tasks: null, children: null },
  parent: null,
  blocked_by: [],
  needs: [],
  assignee: null,
  claim: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  plan_artifact_id: "",
  decisions_artifact_id: "",
  primary_artifact_id: "artifact-1",
  verification_artifact_id: "",
  project: "CORE",
  referenced_by_count: 0,
  route: null,
  repo: null,
  resolved_repo: null,
  status: "todo",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  rank: "U",
  title: "Review the spec",
  updated_at: "2026-09-09T00:00:00Z",
};
function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((completion) => {
    resolve = completion;
  });
  return { promise, resolve };
}

function renderIssuePage(path = "/issues/CORE-1") {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: Infinity } },
  });
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={queryClient}>
        <Routes>
          <Route path="/issues/:key/*" element={<IssuePage />} />
        </Routes>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { queryClient, unmount: view.unmount };
}

function stubIssueApi() {
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const getIssueEvents = spyOn(api, "getIssueEvents").mockResolvedValue([]);
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({
    "CORE-1": { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 },
  });
  const getIssueCoverage = spyOn(api, "getIssueCoverage").mockResolvedValue({
    gaps: [],
    has_plan: false,
    issue: "CORE-1",
    requirements: [],
    spec_artifact_id: "",
  });
  const listProjectArchitectureSources = spyOn(
    api,
    "listProjectArchitectureSources"
  ).mockResolvedValue([]);
  const patchIssue = answerIssuePatches().mockImplementation(async (_key, input) =>
    patchAnswer(issue, input)
  );

  return {
    getIssue,
    patchIssue,
    restore: () => {
      getIssue.mockRestore();
      getIssueEvents.mockRestore();
      getInbox.mockRestore();
      getIssueSubscribers.mockRestore();
      getMyState.mockRestore();
      getIssueCoverage.mockRestore();
      listProjectArchitectureSources.mockRestore();
      patchIssue.mockRestore();
    },
  };
}

async function openTitleEditor(): Promise<HTMLInputElement> {
  const existing = screen.queryByLabelText("Issue title");
  if (existing instanceof HTMLInputElement) {
    return existing;
  }
  const user = userEvent.setup();
  await user.click(await screen.findByRole("button", { name: "Edit title" }));
  return (await screen.findByLabelText("Issue title")) as HTMLInputElement;
}

afterEach(() => window.localStorage.removeItem(ALICE_DETAILS_KEY));

async function openRouteEditor(): Promise<HTMLInputElement> {
  const existing = screen.queryByLabelText("Message route");
  if (existing instanceof HTMLInputElement) {
    return existing;
  }
  const user = userEvent.setup();
  await openIssueDetails(user);
  await user.click(await screen.findByRole("button", { name: /Messages default to/ }));
  return (await screen.findByLabelText("Message route")) as HTMLInputElement;
}

test("IssuePage keeps an unsaved route draft when a stale refetch arrives", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const { unmount } = renderIssuePage();
  const firstSave = deferred<Issue>();
  patchIssue.mockImplementationOnce(() => firstSave.promise);

  try {
    await openIssueDetails(user);
    await user.click(await screen.findByRole("button", { name: "Messages default to no route" }));
    let route = await openRouteEditor();
    let saveRoute = screen.getByRole("button", { name: "Save route" });
    await user.click(route);
    await user.paste("role:a");
    await user.click(saveRoute);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { route: "role:a" }, keyedAttempt)
    );
    route = await openRouteEditor();
    saveRoute = screen.getByRole("button", { name: "Save route" });

    await user.clear(route);
    await waitFor(() => expect(route.value).toBe(""));
    await act(async () => {
      firstSave.resolve(narrowIssue({ ...issue, route: "role:a" }));
    });
    await waitFor(() => expect(route.value).toBe(""));

    await user.click(saveRoute);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { route: "" }, keyedAttempt)
    );
    expect(route.value).toBe("");
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage gives a route draft cancelled while its write is out the route that write lands with", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const { unmount } = renderIssuePage();
  const firstSave = deferred<Issue>();
  patchIssue.mockImplementationOnce(() => firstSave.promise);

  try {
    let route = await openRouteEditor();
    await user.click(route);
    await user.paste("role:a");
    await user.click(screen.getByRole("button", { name: "Save route" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { route: "role:a" }, keyedAttempt)
    );
    route = await openRouteEditor();
    expect(route.value).toBe("role:a");
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    await screen.findByRole("button", { name: "Messages default to role:a" });

    await act(async () => {
      firstSave.resolve(narrowIssue({ ...issue, route: "role:a" }));
    });
    await screen.findByRole("button", { name: "Messages default to role:a" });
    route = await openRouteEditor();
    expect(route.value).toBe("role:a");
    await user.click(screen.getByRole("button", { name: "Save route" }));
    expect(patchIssue.mock.calls).toEqual([["CORE-1", { route: "role:a" }, keyedAttempt]]);
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage keeps a route cleared while the previous save was still in flight", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const { unmount } = renderIssuePage();
  const firstSave = deferred<IssueDetails>();
  patchIssue.mockImplementationOnce(() => firstSave.promise);

  try {
    await openIssueDetails(user);
    await user.click(await screen.findByRole("button", { name: "Messages default to no route" }));
    let route = await openRouteEditor();
    let saveRoute = screen.getByRole("button", { name: "Save route" });
    await user.click(route);
    await user.paste("role:a");
    await user.click(saveRoute);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { route: "role:a" }, keyedAttempt)
    );
    route = await openRouteEditor();
    saveRoute = screen.getByRole("button", { name: "Save route" });

    await act(async () => {
      // this act proves; user-event's own flush between them would undo the race.
      fireEvent.change(route, { target: { value: "" } });
      firstSave.resolve({ ...issue, route: "role:a" });
      await firstSave.promise;
      await Promise.resolve();
    });

    expect(route.value).toBe("");
    await user.click(saveRoute);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { route: "" }, keyedAttempt)
    );
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage keeps the document and a route draft across a save response", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const { unmount } = renderIssuePage();

  try {
    await openIssueDetails(user);
    await user.click(await screen.findByRole("button", { name: "Messages default to no route" }));
    let route = await openRouteEditor();
    await user.click(route);
    await user.paste("role:a");
    await user.click(screen.getByRole("button", { name: "Save route" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { route: "role:a" }, keyedAttempt)
    );
    route = await openRouteEditor();
    await user.clear(route);

    await waitFor(() =>
      expect(
        (screen.getByRole("button", { name: "Save route" }) as HTMLButtonElement).disabled
      ).toBe(false)
    );
    expect(
      screen.queryByText("Could not load this issue's primary document.")
    ).not.toBeInTheDocument();
    expect(screen.getByLabelText("Message route")).toBe(route);
    expect(route.value).toBe("");
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage ignores a stale route refetch after a newer successful save", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const { queryClient, unmount } = renderIssuePage();
  const staleRefetch = deferred<IssueDetails>();

  try {
    await openIssueDetails(user);
    await user.click(await screen.findByRole("button", { name: "Messages default to no route" }));
    let route = await openRouteEditor();
    let saveRoute = screen.getByRole("button", { name: "Save route" });
    await user.click(route);
    await user.paste("role:a");
    await user.click(saveRoute);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { route: "role:a" }, keyedAttempt)
    );
    await waitFor(() =>
      expect(queryClient.getQueryData<IssueDetails>(["issue", "CORE-1"])?.route).toBe("role:a")
    );
    route = await openRouteEditor();
    saveRoute = screen.getByRole("button", { name: "Save route" });

    getIssue.mockImplementationOnce(() => staleRefetch.promise);
    act(() => {
      void queryClient.invalidateQueries({ queryKey: ["issue", "CORE-1"] });
    });
    await waitFor(() => expect(getIssue).toHaveBeenCalledTimes(2));

    await user.clear(route);
    await user.click(saveRoute);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { route: "" }, keyedAttempt)
    );
    await waitFor(() =>
      expect(queryClient.getQueryData<IssueDetails>(["issue", "CORE-1"])?.route).toBe("")
    );

    await act(async () => {
      staleRefetch.resolve({ ...issue, route: "role:a" });
    });
    await waitFor(() => expect(route.value).toBe(""));
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage keeps an unsaved title draft when a stale refetch arrives", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const { unmount } = renderIssuePage();
  const firstSave = deferred<IssueDetails>();
  patchIssue.mockImplementationOnce(() => firstSave.promise);

  try {
    await user.click(
      await screen.findByRole("button", { description: "Review the spec", name: "Edit title" })
    );
    let title = (await screen.findByLabelText("Issue title")) as HTMLInputElement;
    await user.clear(title);
    await user.click(title);
    await user.paste("A");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: "A" }, keyedAttempt)
    );

    await user.click(await screen.findByRole("button", { description: "A", name: "Edit title" }));
    title = (await screen.findByLabelText("Issue title")) as HTMLInputElement;
    await user.clear(title);
    await user.click(title);
    await user.paste("Edited locally");
    await act(async () => {
      firstSave.resolve({ ...issue, title: "A" });
    });
    await waitFor(() => expect(title.value).toBe("Edited locally"));

    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith(
        "CORE-1",
        { title: "Edited locally" },
        keyedAttempt
      )
    );
    expect(title.value).toBe("Edited locally");
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage ignores a same-task duplicate title save", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const { unmount } = renderIssuePage();

  try {
    const title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("Guarded title");
    // Blur has no user-event form, and the pair is the point: two saves in one task.
    fireEvent.blur(title);
    fireEvent.blur(title);

    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: "Guarded title" }, keyedAttempt);
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage ignores same-task duplicate route saves", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const { unmount } = renderIssuePage();

  try {
    const route = await openRouteEditor();
    const saveRoute = screen.getByRole("button", { name: "Save route" });
    const routeForm = saveRoute.closest("form");
    if (routeForm === null) {
      throw new Error("Save route must be inside a form.");
    }
    await user.click(route);
    await user.paste("role:guarded");
    // Submit has no user-event form, and the pair is the point: two saves in one task.
    fireEvent.submit(routeForm);
    fireEvent.submit(routeForm);

    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { route: "role:guarded" }, keyedAttempt);
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage ignores a same-task duplicate status save", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const { unmount } = renderIssuePage();

  try {
    const status = await screen.findByRole("button", { name: pickNamed("Status") });
    await user.click(status);
    const backlog = within(panelOf(status)).getByRole("option", { name: "Backlog" });
    // user-event press of the row closes the list before a second one can reach it.
    act(() => {
      fireEvent.click(backlog);
      fireEvent.click(backlog);
    });

    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { status: "backlog" }, keyedAttempt);
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage submits the selected priority through the issue mutation", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const { unmount } = renderIssuePage();

  try {
    const priority = await screen.findByRole("button", { name: pickNamed("Priority of CORE-1") });
    await user.click(priority);
    const list = within(panelOf(priority)).getByRole("listbox");
    expect(rows(list)).toEqual(["✓Unset", "P0", "P1", "P2", "P3"]);
    await user.click(within(list).getByRole("option", { name: "P0" }));

    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { priority: 0 }, keyedAttempt)
    );
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage keeps an optimistic priority selection while its save is pending", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const save = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => save.promise);
  const { unmount } = renderIssuePage();

  try {
    const priority = await screen.findByRole("button", { name: pickNamed("Priority of CORE-1") });
    await pickIn(user, () => priority, "P0");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { priority: 0 }, keyedAttempt)
    );

    expect(priority).toHaveAccessibleName("Priority of CORE-1 P0");

    await act(async () => {
      save.resolve({ ...issue, priority: 0 });
      await save.promise;
    });
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage restores the previous priority after a failed save", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const save = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => save.promise);
  const { unmount } = renderIssuePage();

  try {
    const priority = await screen.findByRole("button", { name: pickNamed("Priority of CORE-1") });
    await pickIn(user, () => priority, "P0");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { priority: 0 }, keyedAttempt)
    );
    expect(priority).toHaveAccessibleName("Priority of CORE-1 P0");

    act(() => {
      save.reject(new Error("offline"));
    });
    await screen.findByRole("alert");
    expect(priority).toHaveAccessibleName("Priority of CORE-1 Priority");
    expect(priority).not.toHaveAttribute("aria-disabled");
    expect((priority as HTMLButtonElement).disabled).toBe(false);
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage preserves an edit made after a failed title save and retries that draft", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const failedSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => failedSave.promise);
  const { unmount } = renderIssuePage();

  try {
    let title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("a");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: "a" }, keyedAttempt)
    );

    title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("ab");
    act(() => {
      failedSave.reject(new Error("offline"));
    });
    await screen.findByRole("alert");
    expect(title.value).toBe("ab");

    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: "ab" }, keyedAttempt)
    );
    expect(title.value).toBe("ab");
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage does not retry an invalid route draft after a failed save", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const failedSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => failedSave.promise);
  const { unmount } = renderIssuePage();

  try {
    let route = await openRouteEditor();
    let saveRoute = screen.getByRole("button", { name: "Save route" });
    let routeForm = saveRoute.closest("form");
    if (routeForm === null) {
      throw new Error("Save route must be inside a form.");
    }
    await user.click(route);
    await user.paste("role:a");
    // Submit has no user-event form; the route form saves on its own submit.
    fireEvent.submit(routeForm);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { route: "role:a" }, keyedAttempt)
    );

    act(() => {
      failedSave.reject(new Error("offline"));
    });
    await screen.findByRole("alert");
    route = await openRouteEditor();
    await user.clear(route);
    await user.click(route);
    await user.paste("not-a-route");
    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(patchIssue).toHaveBeenCalledTimes(1);

    saveRoute = screen.getByRole("button", { name: "Save route" });
    routeForm = saveRoute.closest("form");
    if (routeForm === null) {
      throw new Error("Save route must be inside a form.");
    }
    await user.clear(route);
    await user.click(route);
    await user.paste("role:b");
    // Submit has no user-event form; the route form saves on its own submit.
    fireEvent.submit(routeForm);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { route: "role:b" }, keyedAttempt)
    );
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage does not retry an empty title draft after a failed save", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const failedSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => failedSave.promise);
  const { unmount } = renderIssuePage();

  try {
    let title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("a");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: "a" }, keyedAttempt)
    );

    act(() => {
      failedSave.reject(new Error("offline"));
    });
    await screen.findByRole("alert");
    title = await openTitleEditor();
    await user.clear(title);
    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(patchIssue).toHaveBeenCalledTimes(1);

    title = await openTitleEditor();
    await user.click(title);
    await user.paste("b");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: "b" }, keyedAttempt)
    );
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage queues a title draft edited while a save is pending", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const firstSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => firstSave.promise);
  const { unmount } = renderIssuePage();

  try {
    let title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("a");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: "a" }, keyedAttempt)
    );

    title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("ab");
    await act(async () => {});
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    act(() => {
      firstSave.resolve({ ...issue, title: "a" });
    });

    await waitFor(() =>
      expect(patchIssue.mock.calls).toEqual([
        ["CORE-1", { title: "a" }, keyedAttempt],
        ["CORE-1", { title: "ab" }, keyedAttempt],
      ])
    );
    expect(title.value).toBe("ab");
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage queues a route draft edited while a save is pending", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const firstSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => firstSave.promise);
  const { unmount } = renderIssuePage();

  try {
    let route = await openRouteEditor();
    let saveRoute = screen.getByRole("button", { name: "Save route" });
    let routeForm = saveRoute.closest("form");
    if (routeForm === null) {
      throw new Error("Save route must be inside a form.");
    }
    await user.click(route);
    await user.paste("role:a");
    // Submit has no user-event form; the route form saves on its own submit.
    fireEvent.submit(routeForm);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { route: "role:a" }, keyedAttempt)
    );
    route = await openRouteEditor();
    saveRoute = screen.getByRole("button", { name: "Save route" });
    routeForm = saveRoute.closest("form");
    if (routeForm === null) {
      throw new Error("Save route must be inside a form.");
    }

    await user.clear(route);
    await user.click(route);
    await user.paste("role:b");
    await act(async () => {});
    // Submit has no user-event form; the route form saves on its own submit.
    fireEvent.submit(routeForm);
    act(() => {
      firstSave.resolve({ ...issue, route: "role:a" });
    });

    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { route: "role:b" }, keyedAttempt)
    );
    expect(route.value).toBe("role:b");
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage drains a title draft after a different issue write settles", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const firstSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => firstSave.promise);
  const { unmount } = renderIssuePage();

  try {
    const status = await screen.findByRole("button", { name: pickNamed("Status") });
    await pickIn(user, () => status, "Backlog");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { status: "backlog" }, keyedAttempt)
    );

    const title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("Queued title");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    act(() => {
      firstSave.resolve({ ...issue, status: "backlog" });
    });

    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: "Queued title" }, keyedAttempt)
    );
    expect(patchIssue).toHaveBeenCalledTimes(2);
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage does not submit a route that was typed but never saved", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const statusSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => statusSave.promise);
  const { unmount } = renderIssuePage();

  try {
    const status = await screen.findByRole("button", { name: pickNamed("Status") });
    const route = await openRouteEditor();
    await pickIn(user, () => status, "Backlog");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { status: "backlog" }, keyedAttempt)
    );

    await user.click(route);
    await user.paste("role:legion");
    act(() => {
      statusSave.resolve({ ...issue, status: "backlog" });
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(route.value).toBe("role:legion");
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage retries an unchanged failed title draft", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const failedSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => failedSave.promise);
  const { unmount } = renderIssuePage();

  try {
    await user.click(
      await screen.findByRole("button", { description: "Review the spec", name: "Edit title" })
    );
    const title = (await screen.findByLabelText("Issue title")) as HTMLInputElement;
    await user.clear(title);
    await user.click(title);
    await user.paste("a");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: "a" }, keyedAttempt)
    );

    act(() => {
      failedSave.reject(new Error("offline"));
    });
    await screen.findByRole("alert");
    expect(title.value).toBe("a");
    await user.click(screen.getByRole("button", { name: "Retry" }));

    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: "a" }, keyedAttempt)
    );
    expect(patchIssue).toHaveBeenCalledTimes(2);
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage renders the server's reason when a title save is refused, with no Retry", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const refusal = "title is 1 characters over the 1000-character limit (1001/1000)";
  patchIssue.mockImplementationOnce(() =>
    Promise.reject(new ApiError(400, { code: "CAP_EXCEEDED", error: refusal }))
  );
  const { unmount } = renderIssuePage();

  try {
    const title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("Renamed");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: "Renamed" }, keyedAttempt)
    );

    await screen.findByText(refusal);
    expect(screen.queryByText("Could not update this issue.")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage retries an unchanged failed route draft", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const failedSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => failedSave.promise);
  const { unmount } = renderIssuePage();

  try {
    const route = await openRouteEditor();
    const routeForm = screen.getByRole("button", { name: "Save route" }).closest("form");
    if (routeForm === null) {
      throw new Error("Save route must be inside a form.");
    }
    await user.click(route);
    await user.paste("role:a");
    // Submit has no user-event form; the route form saves on its own submit.
    fireEvent.submit(routeForm);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { route: "role:a" }, keyedAttempt)
    );

    act(() => {
      failedSave.reject(new Error("offline"));
    });
    await screen.findByRole("alert");
    expect(route.value).toBe("role:a");
    await user.click(screen.getByRole("button", { name: "Retry" }));

    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { route: "role:a" }, keyedAttempt)
    );
    expect(patchIssue).toHaveBeenCalledTimes(2);
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage retries a failed drained title before sending the queued route", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const statusSave = Promise.withResolvers<Issue>();
  const titleSave = Promise.withResolvers<Issue>();
  patchIssue
    .mockImplementationOnce(() => statusSave.promise)
    .mockImplementationOnce(() => titleSave.promise);
  const { unmount } = renderIssuePage();

  try {
    const status = await screen.findByRole("button", { name: pickNamed("Status") });
    await pickIn(user, () => status, "Backlog");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { status: "backlog" }, keyedAttempt)
    );

    const route = await openRouteEditor();
    const title = await openTitleEditor();
    const routeForm = screen.getByRole("button", { name: "Save route" }).closest("form");
    if (routeForm === null) {
      throw new Error("Save route must be inside a form.");
    }
    await user.clear(title);
    await user.click(title);
    await user.paste("Queued title");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await user.click(route);
    await user.paste("role:queued");
    // Submit has no user-event form; the route form saves on its own submit.
    fireEvent.submit(routeForm);

    act(() => {
      statusSave.resolve({ ...issue, status: "backlog" });
    });
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: "Queued title" }, keyedAttempt)
    );
    titleSave.reject(new Error("offline"));
    await screen.findByRole("alert");
    expect(patchIssue).toHaveBeenCalledTimes(2);

    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { route: "role:queued" }, keyedAttempt)
    );
    expect(patchIssue).toHaveBeenCalledTimes(4);
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage sends no second title after an Escape while a title's write is out and an edit left with nothing typed", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const firstSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => firstSave.promise);
  const { queryClient, unmount } = renderIssuePage();

  try {
    let title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("Review the plan");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith(
        "CORE-1",
        { title: "Review the plan" },
        keyedAttempt
      )
    );

    await openTitleEditor();
    await user.keyboard("{Escape}");
    title = await openTitleEditor();
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await act(async () => {
      firstSave.resolve(narrowIssue({ ...issue, title: "Review the plan" }));
    });
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));

    expect(patchIssue.mock.calls).toEqual([["CORE-1", { title: "Review the plan" }, keyedAttempt]]);
    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent(/^Review the plan$/);
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage sends the queued title as the write ahead lands while the saved title typed back stays in the editor, and the end of the edit sends it", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const firstSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => firstSave.promise);
  const { queryClient, unmount } = renderIssuePage();

  try {
    let title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("a");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: "a" }, keyedAttempt)
    );

    title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("ab");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    title = await openTitleEditor();
    await user.type(title, "{End}{Backspace}");
    expect(title.value).toBe("a");
    await act(async () => {
      firstSave.resolve(narrowIssue({ ...issue, title: "a" }));
    });
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));

    expect({ editor: title.value, writes: patchIssue.mock.calls }).toEqual({
      editor: "a",
      writes: [
        ["CORE-1", { title: "a" }, keyedAttempt],
        ["CORE-1", { title: "ab" }, keyedAttempt],
      ],
    });

    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    expect(patchIssue.mock.calls.slice(2)).toEqual([["CORE-1", { title: "a" }, keyedAttempt]]);
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage sends the queued title and not the title the reader is still typing when the write ahead of it lands", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const firstSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => firstSave.promise);
  const { queryClient, unmount } = renderIssuePage();

  try {
    let title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("a");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: "a" }, keyedAttempt)
    );

    title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("ab");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    title = await openTitleEditor();
    await user.type(title, "{End}c");
    expect(title.value).toBe("abc");
    await act(async () => {
      firstSave.resolve(narrowIssue({ ...issue, title: "a" }));
    });
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));

    expect({ editor: title.value, writes: patchIssue.mock.calls }).toEqual({
      editor: "abc",
      writes: [
        ["CORE-1", { title: "a" }, keyedAttempt],
        ["CORE-1", { title: "ab" }, keyedAttempt],
      ],
    });

    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    expect(patchIssue.mock.calls.slice(2)).toEqual([["CORE-1", { title: "abc" }, keyedAttempt]]);
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage lets another reader's title through after a refused save with the issue's title queued behind it, and a route save sends only the route", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const firstSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => firstSave.promise);
  const { queryClient, unmount } = renderIssuePage();

  try {
    let title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("a");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: "a" }, keyedAttempt)
    );

    title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste(issue.title);
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    act(() => {
      firstSave.reject(
        new ApiError(400, { code: "INVALID_ISSUE", error: "the write was refused" })
      );
    });
    await screen.findByText("Could not update this issue.");
    titleWrittenElsewhere(queryClient, "Plan the review");
    const heading = screen.getByRole("heading", { level: 1 }).textContent;

    const route = await openRouteEditor();
    await user.click(route);
    await user.paste("role:a");
    await user.click(screen.getByRole("button", { name: "Save route" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { route: "role:a" }, keyedAttempt)
    );
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));

    expect({ heading, writes: patchIssue.mock.calls }).toEqual({
      heading: "Plan the review",
      writes: [
        ["CORE-1", { title: "a" }, keyedAttempt],
        ["CORE-1", { route: "role:a" }, keyedAttempt],
      ],
    });
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage sends only the route after a refused save with the issue's title queued behind it", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const firstSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => firstSave.promise);
  const { queryClient, unmount } = renderIssuePage();

  try {
    let title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("a");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: "a" }, keyedAttempt)
    );

    title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste(issue.title);
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    act(() => {
      firstSave.reject(
        new ApiError(400, { code: "INVALID_ISSUE", error: "the write was refused" })
      );
    });
    await screen.findByText("Could not update this issue.");

    const route = await openRouteEditor();
    await user.click(route);
    await user.paste("role:a");
    await user.click(screen.getByRole("button", { name: "Save route" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { route: "role:a" }, keyedAttempt)
    );
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));

    expect(patchIssue.mock.calls).toEqual([
      ["CORE-1", { title: "a" }, keyedAttempt],
      ["CORE-1", { route: "role:a" }, keyedAttempt],
    ]);
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage sends no title queued behind the write out once the reader empties the title and ends the edit", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const firstSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => firstSave.promise);
  const { queryClient, unmount } = renderIssuePage();

  try {
    let title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("a");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: "a" }, keyedAttempt)
    );

    title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("b");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    title = await openTitleEditor();
    await user.clear(title);
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await screen.findByText("Title is required.");
    await act(async () => {
      firstSave.resolve(narrowIssue({ ...issue, title: "a" }));
    });
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));

    expect(patchIssue.mock.calls).toEqual([["CORE-1", { title: "a" }, keyedAttempt]]);
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage keeps a typed title through another reader setting the issue to it and then changing it, and sends it as the edit ends", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const { queryClient, unmount } = renderIssuePage();

  try {
    const title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("Review the plan");
    const editor = [title.value];
    titleWrittenElsewhere(queryClient, "Review the plan");
    editor.push(title.value);
    titleWrittenElsewhere(queryClient, "Plan the review");
    editor.push(title.value);
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));

    expect({ editor, writes: patchIssue.mock.calls }).toEqual({
      editor: ["Review the plan", "Review the plan", "Review the plan"],
      writes: [["CORE-1", { title: "Review the plan" }, keyedAttempt]],
    });
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage follows another reader's title after a character typed and taken back out, and sends nothing as the edit ends", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const { queryClient, unmount } = renderIssuePage();

  try {
    const title = await openTitleEditor();
    await user.type(title, "x{Backspace}");
    expect(title.value).toBe(issue.title);
    titleWrittenElsewhere(queryClient, "Plan the review");
    const editor = title.value;

    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    expect({
      editor,
      heading: screen.getByRole("heading", { level: 1 }).textContent,
      writes: patchIssue.mock.calls,
    }).toEqual({ editor: "Plan the review", heading: "Plan the review", writes: [] });
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage keeps a space typed after the title through another reader's rename, and sends the title trimmed as the edit ends", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const { queryClient, unmount } = renderIssuePage();

  try {
    const title = await openTitleEditor();
    await user.type(title, " ");
    expect(title.value).toBe(`${issue.title} `);
    titleWrittenElsewhere(queryClient, "Plan the review");
    expect(title.value).toBe(`${issue.title} `);

    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    expect(patchIssue.mock.calls).toEqual([["CORE-1", { title: issue.title }, keyedAttempt]]);
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage gives the issue a title the reader typed back to while its write was out as that write lands, so the editor follows another reader's title and the end of the edit sends nothing", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const firstSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => firstSave.promise);
  const { queryClient, unmount } = renderIssuePage();

  try {
    let title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("a");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: "a" }, keyedAttempt)
    );

    title = await openTitleEditor();
    expect(title.value).toBe("a");
    await user.type(title, "x{Backspace}");
    await act(async () => {
      firstSave.resolve(narrowIssue({ ...issue, title: "a" }));
    });
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    titleWrittenElsewhere(queryClient, "Plan the review");
    const editor = title.value;

    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    expect({ editor, writes: patchIssue.mock.calls }).toEqual({
      editor: "Plan the review",
      writes: [["CORE-1", { title: "a" }, keyedAttempt]],
    });
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage keeps a title the reader typed back to while its write was out once Dispatch refuses that write, and sends it again as the edit ends", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const firstSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => firstSave.promise);
  const { queryClient, unmount } = renderIssuePage();

  try {
    let title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("a");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: "a" }, keyedAttempt)
    );

    title = await openTitleEditor();
    expect(title.value).toBe("a");
    await user.type(title, "x{Backspace}");
    act(() => {
      firstSave.reject(
        new ApiError(400, { code: "INVALID_ISSUE", error: "the write was refused" })
      );
    });
    await screen.findByText("Could not update this issue.");
    titleWrittenElsewhere(queryClient, "Plan the review");
    const editor = title.value;

    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    expect({ editor, writes: patchIssue.mock.calls }).toEqual({
      editor: "a",
      writes: [
        ["CORE-1", { title: "a" }, keyedAttempt],
        ["CORE-1", { title: "a" }, keyedAttempt],
      ],
    });
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage keeps a space typed after a saved title while its write is out as that write lands", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const firstSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => firstSave.promise);
  const { queryClient, unmount } = renderIssuePage();

  try {
    let title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("a");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: "a" }, keyedAttempt)
    );

    title = await openTitleEditor();
    expect(title.value).toBe("a");
    await user.type(title, " ");
    expect(title.value).toBe("a ");
    await act(async () => {
      firstSave.resolve(narrowIssue({ ...issue, title: "a" }));
    });
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));

    expect({ editor: title.value, writes: patchIssue.mock.calls }).toEqual({
      editor: "a ",
      writes: [["CORE-1", { title: "a" }, keyedAttempt]],
    });
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage gives the issue a title ended with a space after it as its write lands, so the heading follows another reader's title and a later end sends nothing", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const { queryClient, unmount } = renderIssuePage();

  try {
    let title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("a ");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    titleWrittenElsewhere(queryClient, "Y");
    const heading = screen.getByRole("heading", { level: 1 }).textContent;

    title = await openTitleEditor();
    const editor = title.value;
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    expect({ heading, editor, writes: patchIssue.mock.calls }).toEqual({
      heading: "Y",
      editor: "Y",
      writes: [["CORE-1", { title: "a" }, keyedAttempt]],
    });
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage gives the issue a queued title typed on and back while the write ahead was out as that title lands, so the editor follows another reader's title and the end of the edit sends nothing", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const firstSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => firstSave.promise);
  const { queryClient, unmount } = renderIssuePage();

  try {
    let title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("a");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: "a" }, keyedAttempt)
    );

    title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("b");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    title = await openTitleEditor();
    await user.type(title, "x{Backspace}");
    expect(title.value).toBe("b");
    await act(async () => {
      firstSave.resolve(narrowIssue({ ...issue, title: "a" }));
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    titleWrittenElsewhere(queryClient, "C");
    const editor = title.value;

    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    expect({ editor, writes: patchIssue.mock.calls }).toEqual({
      editor: "C",
      writes: [
        ["CORE-1", { title: "a" }, keyedAttempt],
        ["CORE-1", { title: "b" }, keyedAttempt],
      ],
    });
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage sends a refused title no second time as a status pick lands after it, and keeps the title in the field", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const titleSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => titleSave.promise);
  const { queryClient, unmount } = renderIssuePage();

  try {
    const title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("B");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: "B" }, keyedAttempt)
    );
    act(() => {
      titleSave.reject(
        new ApiError(400, { code: "INVALID_ISSUE", error: "the write was refused" })
      );
    });
    await screen.findByText("Could not update this issue.");

    await pickIn(user, () => screen.getByRole("button", { name: pickNamed("Status") }), "Backlog");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { status: "backlog" }, keyedAttempt)
    );
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));

    expect({
      heading: screen.getByRole("heading", { level: 1 }).textContent,
      writes: patchIssue.mock.calls,
    }).toEqual({
      heading: "B",
      writes: [
        ["CORE-1", { title: "B" }, keyedAttempt],
        ["CORE-1", { status: "backlog" }, keyedAttempt],
      ],
    });
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage keeps a refused title through another reader setting the issue to it and then changing it, and Retry sends it again", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const titleSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => titleSave.promise);
  const { queryClient, unmount } = renderIssuePage();

  try {
    const title = await openTitleEditor();
    await user.clear(title);
    await user.click(title);
    await user.paste("B");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { title: "B" }, keyedAttempt)
    );
    act(() => {
      titleSave.reject(
        new ApiError(400, { code: "INVALID_ISSUE", error: "the write was refused" })
      );
    });
    await screen.findByText("Could not update this issue.");
    titleWrittenElsewhere(queryClient, "B");
    titleWrittenElsewhere(queryClient, "C");
    const heading = screen.getByRole("heading", { level: 1 }).textContent;

    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    expect({ heading, writes: patchIssue.mock.calls }).toEqual({
      heading: "B",
      writes: [
        ["CORE-1", { title: "B" }, keyedAttempt],
        ["CORE-1", { title: "B" }, keyedAttempt],
      ],
    });
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage sends a route that waited behind a failed status write ahead of a parent saved while the route's editor was cleared, and keeps the cleared text", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const statusSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => statusSave.promise);
  const { queryClient, unmount } = renderIssuePage();

  try {
    const status = await screen.findByRole("button", { name: pickNamed("Status") });
    await pickIn(user, () => status, "Backlog");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { status: "backlog" }, keyedAttempt)
    );

    let route = await openRouteEditor();
    const routeForm = screen.getByRole("button", { name: "Save route" }).closest("form");
    if (routeForm === null) {
      throw new Error("Save route must be inside a form.");
    }
    await user.click(route);
    await user.paste("role:b");
    // Submit has no user-event form; the route form saves on its own submit.
    fireEvent.submit(routeForm);
    expect(screen.queryByLabelText("Message route")).not.toBeInTheDocument();
    expect(patchIssue).toHaveBeenCalledTimes(1);
    act(() => {
      statusSave.reject(new Error("offline"));
    });
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));

    route = await openRouteEditor();
    expect(route.value).toBe("role:b");
    await user.clear(route);
    await openIssueDetails(user);
    await user.click(await screen.findByRole("button", { name: "None, set parent issue" }));
    const parent = (await screen.findByLabelText("Parent")) as HTMLInputElement;
    await user.click(parent);
    await user.paste("CORE-9");
    await user.click(screen.getByRole("button", { name: "Save parent" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { parent: "CORE-9" }, keyedAttempt)
    );
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));

    expect({ route: route.value, writes: patchIssue.mock.calls }).toEqual({
      route: "",
      writes: [
        ["CORE-1", { status: "backlog" }, keyedAttempt],
        ["CORE-1", { route: "role:b" }, keyedAttempt],
        ["CORE-1", { parent: "CORE-9" }, keyedAttempt],
      ],
    });
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage mounts the header without reading who has signed in until the assignee control is reached for", async () => {
  const { restore } = stubIssueApi();
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
  ]);
  const { unmount } = renderIssuePage();
  try {
    const control = await screen.findByRole("button", { name: pickNamed("Assignee of CORE-1") });
    await screen.findByRole("heading", { level: 1 });
    expect(listUsers).not.toHaveBeenCalled();
    // Focus has no user-event form; the control is reached for, never pressed.
    fireEvent.focus(control);
    await waitFor(() => expect(listUsers).toHaveBeenCalledTimes(1));
    await userEvent.setup().click(control);
    expect(
      await within(
        await screen.findByRole("listbox", { name: "Assignee of CORE-1 options" })
      ).findByRole("option", { name: "bob" })
    ).toBeTruthy();
  } finally {
    unmount();
    restore();
    listUsers.mockRestore();
  }
});

test("IssuePage gives a parent draft cancelled while its write is out the parent that write lands with", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const firstSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => firstSave.promise);
  const { unmount } = renderIssuePage();

  try {
    await openIssueDetails(user);
    await user.click(await screen.findByRole("button", { name: "None, set parent issue" }));
    let parent = (await screen.findByLabelText("Parent")) as HTMLInputElement;
    await user.click(parent);
    await user.paste("CORE-9");
    await user.click(screen.getByRole("button", { name: "Save parent" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { parent: "CORE-9" }, keyedAttempt)
    );
    await user.click(await screen.findByRole("button", { name: "None, set parent issue" }));
    parent = (await screen.findByLabelText("Parent")) as HTMLInputElement;
    expect(parent.value).toBe("CORE-9");
    await user.click(screen.getByRole("button", { name: "Cancel" }));

    await act(async () => {
      firstSave.resolve(narrowIssue({ ...issue, parent: "CORE-9" }));
    });
    const link = await screen.findByRole("link", { name: "CORE-9" });
    expect(link).toHaveAttribute("href", "/issues/CORE-9");
    await user.click(screen.getByRole("button", { name: "Edit parent issue" }));
    parent = (await screen.findByLabelText("Parent")) as HTMLInputElement;
    expect(parent.value).toBe("CORE-9");
    await user.click(screen.getByRole("button", { name: "Save parent" }));
    expect(patchIssue.mock.calls).toEqual([["CORE-1", { parent: "CORE-9" }, keyedAttempt]]);
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage keeps a parent draft cleared while its write is out as that write lands, and Save clears the parent", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const firstSave = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => firstSave.promise);
  const { queryClient, unmount } = renderIssuePage();

  try {
    await openIssueDetails(user);
    await user.click(await screen.findByRole("button", { name: "None, set parent issue" }));
    let parent = (await screen.findByLabelText("Parent")) as HTMLInputElement;
    await user.click(parent);
    await user.paste("CORE-9");
    await user.click(screen.getByRole("button", { name: "Save parent" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { parent: "CORE-9" }, keyedAttempt)
    );
    await user.click(await screen.findByRole("button", { name: "None, set parent issue" }));
    parent = (await screen.findByLabelText("Parent")) as HTMLInputElement;
    expect(parent.value).toBe("CORE-9");
    await user.clear(parent);

    await act(async () => {
      firstSave.resolve(narrowIssue({ ...issue, parent: "CORE-9" }));
    });
    await waitFor(() =>
      expect(queryClient.getQueryData<IssueDetails>(["issue", "CORE-1"])?.parent).toBe("CORE-9")
    );
    expect(parent.value).toBe("");
    await user.click(screen.getByRole("button", { name: "Save parent" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { parent: null }, keyedAttempt)
    );
    expect(patchIssue).toHaveBeenCalledTimes(2);
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage clears the parent with an empty editor save", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, parent: "CORE-9" });
  const { unmount } = renderIssuePage();

  try {
    await openIssueDetails(user);
    await user.click(await screen.findByRole("button", { name: "Edit parent issue" }));
    const parent = (await screen.findByLabelText("Parent")) as HTMLInputElement;
    expect(parent.value).toBe("CORE-9");
    await user.clear(parent);
    await user.click(screen.getByRole("button", { name: "Save parent" }));

    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { parent: null }, keyedAttempt)
    );
    await screen.findByRole("button", { name: "None, set parent issue" });
    expect(screen.queryByRole("link", { name: "CORE-9" })).not.toBeInTheDocument();
  } finally {
    unmount();
    restore();
  }
});

test("IssuePage renders the server's reason inline when a parent save is refused", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  patchIssue.mockImplementationOnce(() =>
    Promise.reject(
      new ApiError(409, {
        code: "PARENT_INPUT",
        error: "would create a cycle: CORE-1 → CORE-9 → CORE-1",
      })
    )
  );
  const { unmount } = renderIssuePage();

  try {
    await openIssueDetails(user);
    await user.click(await screen.findByRole("button", { name: "None, set parent issue" }));
    const parent = (await screen.findByLabelText("Parent")) as HTMLInputElement;
    await user.click(parent);
    await user.paste("CORE-9");
    await user.click(screen.getByRole("button", { name: "Save parent" }));

    await screen.findByText("would create a cycle: CORE-1 → CORE-9 → CORE-1");
    expect(screen.queryByText("Could not update this issue.")).not.toBeInTheDocument();
  } finally {
    unmount();
    restore();
  }
});

const unreachable = new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"));

const childrenTab = "/issues/CORE-1/children";

test("IssuePage says what Retry does after a title save the reader stopped", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { patchIssue, restore } = stubIssueApi();
  patchIssue.mockRejectedValue(unreachable);
  const { queryClient, unmount } = renderIssuePage(childrenTab);
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });

  try {
    await user.click(
      await screen.findByRole("button", { description: "Review the spec", name: "Edit title" })
    );
    const title = (await screen.findByLabelText("Issue title")) as HTMLInputElement;
    await user.clear(title);
    await user.click(title);
    await user.paste("Renamed");
    // Blur has no user-event form; it is what the title editor saves on.
    fireEvent.blur(title);
    await stopTheLateWrite(queryClient);

    expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("this change to the issue", "saved", {
        anew: "Retry sends what the field holds now as a new write.",
      })
    );
  } finally {
    unmount();
    restore();
    realClock();
  }
});

test("IssuePage says what saving the parent again does after a save the reader stopped", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { patchIssue, restore } = stubIssueApi();
  patchIssue.mockRejectedValue(unreachable);
  const { queryClient, unmount } = renderIssuePage(childrenTab);
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });

  try {
    await openIssueDetails(user);
    await user.click(await screen.findByRole("button", { name: "None, set parent issue" }));
    await user.click(await screen.findByLabelText("Parent"));
    await user.paste("CORE-9");
    await user.click(screen.getByRole("button", { name: "Save parent" }));
    await stopTheLateWrite(queryClient);

    expect(document.getElementById("issue-parent-error")?.textContent).toBe(
      stoppedWriteNote("the new parent", "saved", {
        anew: "Saving it again sends it as a new write.",
      })
    );
  } finally {
    unmount();
    restore();
    realClock();
  }
});

test("a board move then a header status change land in press order after an outage", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const { queryClient, unmount } = renderIssuePage();
  let up = false;
  const landed: string[] = [];
  const outstanding = Promise.withResolvers<void>();
  const moveAnswers = Promise.withResolvers<void>();
  patchIssue.mockImplementation(async (key, input, bounds) => {
    bounds.sent?.({ body: input, method: "PATCH", path: `/api/v1/issues/${key}` });
    if (!up) throw new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"));
    if (input.rank !== undefined) {
      outstanding.resolve();
      await moveAnswers.promise;
    }
    landed.push(input.rank !== undefined ? `board move to ${input.status}` : `${input.status}`);
    return narrowIssue({ ...issue, status: input.status ?? issue.status });
  });
  const { artifacts: _artifacts, children: _children, open_asks: _asks, ...fields } = issue;
  const summary: IssueSummary = { ...fields, open_asks: 0 };
  queryClient.setQueryData(projectIssuesQueryKey("CORE", []), [summary]);
  let moveCard: ((key: string, status: IssueStatus, index: number) => Promise<void>) | undefined;
  function Board(): null {
    moveCard = useBoardMoves("CORE").moveCard;
    return null;
  }
  const board = render(
    <QueryClientProvider client={queryClient}>
      <Board />
    </QueryClientProvider>
  );
  try {
    const status = await screen.findByRole("button", { name: pickNamed("Status") });
    let moved: Promise<void> | undefined;
    act(() => {
      moved = moveCard?.("CORE-1", "in_progress", 0);
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    await pickIn(user, () => status, "Backlog");
    up = true;
    act(() => {
      window.dispatchEvent(new Event("online"));
    });
    await act(async () => {
      await outstanding.promise;
    });
    moveAnswers.resolve();
    await act(async () => {
      await moved;
    });
    await waitFor(() => expect(landed).toHaveLength(2));
    expect(landed).toEqual(["board move to in_progress", "backlog"]);
  } finally {
    board.unmount();
    unmount();
    restore();
  }
});
