import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import type {
  ArchitectureSource,
  Issue,
  IssueComponents,
  IssueDetails,
  UserIssueState,
  UserState,
} from "@legion/contracts";
import {
  hashKey,
  QueryClient,
  QueryClientProvider,
  type QueryKey,
  useQuery,
} from "@tanstack/react-query";
import { act, type RenderResult, renderHook, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createElement, type ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { realClock, settle } from "../../__tests__/fake-clock";
import { lateEndings } from "../../__tests__/late-endings";
import { pickNamed } from "../../__tests__/list-picks";
import { renderWithQueries } from "../../__tests__/query-provider";
import { answerArtifactReviews, answerIssuePatches } from "../../__tests__/send-answers";
import { ApiError, api, NetworkError } from "../../api/client";
import { landIssueWrite } from "../../api/issue-cache";
import { userStateQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { withoutEllipsis } from "../../components/tooltips";
import { ApprovalSteps } from "../issue/ApprovalSteps";
import { AssigneeControl, assigneeControlName } from "../issue/AssigneeControl";
import type { StepEntry } from "../issue/gated-steps";
import { componentsControlName, IssueComponentsLine } from "../issue/IssueComponentsLine";
import { IssueLabels, labelsControlName } from "../issue/IssueLabels";
import { stateForIssue } from "../issue/pins";
import { RepoControl, repoControlName } from "../issue/RepoControl";
import { issue as marginIssue } from "../margin/margin-fixture";
import { IssuePriorityLine } from "../priorities/IssuePriorityLine";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { stoppedWriteNote } from "../writes/keyed-write";
import { writesOf } from "../writes/useWrites";
import { narrowIssue } from "./issue-fixtures";
import { ANSWER_LINES, CONTROL_LABELS } from "./page-words";
import {
  architecture,
  doc,
  draw,
  SPEC_ID,
  type UncarriedApproval,
  undraw,
  VERIFICATION_ID,
} from "./shared-controls-fixture";
import { issueUpdateLabel, statusPickOnly, useIssueHeaderWrites } from "./useIssueHeaderWrites";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const issue: IssueDetails = { ...marginIssue, last_seq: 250, status: "todo" };

const state: UserIssueState = { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 };

function useBothCallers() {
  const first = useIssueHeaderWrites(issue, state);
  const second = useIssueHeaderWrites(issue, state);
  return { first, second };
}

function renderBothCallers() {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
  const titleSave = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(async (_key, input) =>
    typeof input.title === "string"
      ? titleSave.promise
      : narrowIssue({ ...issue, status: input.status ?? issue.status })
  );
  const statusWrites = () =>
    patchIssue.mock.calls.filter(([, input]) => input.status === "in_progress").length;
  const hook = renderHook(useBothCallers, { wrapper });
  const submitTitle = async () => {
    act(() => {
      hook.result.current.first.drafts.writeTitle("New title");
      hook.result.current.first.drafts.requestTitleSubmit();
    });
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
  };
  return { client, hook, patchIssue, statusWrites, submitTitle, titleSave };
}

test("a status picked behind a title write is the status both callers read, and it is sent once", async () => {
  const { hook, patchIssue, statusWrites, submitTitle, titleSave } = renderBothCallers();

  try {
    await submitTitle();

    act(() => hook.result.current.first.requestStatus("in_progress"));
    const { first, second } = hook.result.current;
    expect(first.pendingStatus).toBe("in_progress");
    expect(second.pendingStatus).toBe("in_progress");
    expect(first.statusSaving).toBe(true);
    expect(second.statusSaving).toBe(true);
    await act(settle);
    expect(statusWrites()).toBe(0);
    expect(hook.result.current.second.pendingStatus).toBe("in_progress");

    await act(async () => {
      titleSave.resolve(narrowIssue({ ...issue, title: "New title" }));
    });
    await waitFor(() => expect(statusWrites()).toBe(1));
    for (let turn = 0; turn < 3; turn += 1) await act(settle);
    expect(statusWrites()).toBe(1);
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
  }
});

test("a status picked behind a refused title write leaves the refusal shown and goes once the line is free", async () => {
  const { hook, patchIssue, statusWrites, submitTitle, titleSave } = renderBothCallers();

  try {
    await submitTitle();
    act(() => hook.result.current.first.requestStatus("in_progress"));
    await act(settle);
    expect(statusWrites()).toBe(0);

    await act(async () => {
      titleSave.reject(new ApiError(422, { code: "CAP_EXCEEDED", error: "Title too long" }));
    });
    await waitFor(() => expect(statusWrites()).toBe(1));
    await waitFor(() => expect(hook.result.current.first.statusSaving).toBe(false));
    for (let turn = 0; turn < 3; turn += 1) await act(settle);
    expect(hook.result.current.first.titleRefusal).toBe("Title too long");
    expect(patchIssue.mock.calls.filter(([, input]) => input.title !== undefined)).toHaveLength(1);
    expect(statusWrites()).toBe(1);
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
  }
});

test("a status pick is kept in the write store when the page that made it goes", async () => {
  const { client, hook, patchIssue, statusWrites, submitTitle, titleSave } = renderBothCallers();

  try {
    await submitTitle();
    act(() => hook.result.current.first.requestStatus("in_progress"));
    await act(settle);
    expect(
      writesOf(client)
        .rows()
        .map((write) => write.status)
    ).toEqual(["sending", "queued"]);
    hook.unmount();

    await act(async () => {
      titleSave.resolve(narrowIssue({ ...issue, title: "New title" }));
    });
    await waitFor(() => expect(statusWrites()).toBe(1));
    for (let turn = 0; turn < 3; turn += 1) await act(settle);
    expect(statusWrites()).toBe(1);
    expect(writesOf(client).rows()).toEqual([]);
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
  }
});

test.each(lateEndings)(
  "a parent save %s says it may have been saved, not that it failed",
  async (_ending, { end, stopped }) => {
    const client = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    const wrapper = ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children);
    const patchIssue = answerIssuePatches().mockRejectedValue(
      new NetworkError(`/api/v1/issues/${issue.key}`, new TypeError("Failed to fetch"))
    );
    jest.useFakeTimers();
    const hook = renderHook(() => useIssueHeaderWrites(issue, state), { wrapper });
    try {
      act(() => {
        hook.result.current.drafts.writeParent("CORE-9");
        hook.result.current.drafts.requestParentSubmit();
      });
      await end(client, patchIssue);
      expect(hook.result.current.parentSaveFailed).toBe(true);
      expect(hook.result.current.parentError).toBe(
        stoppedWriteNote("the new parent", "saved", {
          anew: "Saving it again sends it as a new write.",
          stopped,
        })
      );
    } finally {
      realClock();
      hook.unmount();
      patchIssue.mockRestore();
    }
  }
);

test("issueUpdateLabel names each field by the page's word", () => {
  expect(issueUpdateLabel("CORE-1", { parent: "CORE-9" })).toBe("Parent of CORE-1 saved");
  expect(issueUpdateLabel("CORE-1", { status: "in_progress" })).toBe("CORE-1 set to In progress");
  expect(issueUpdateLabel("CORE-1", { status: "todo" })).toBe("CORE-1 set to Todo");
  expect(issueUpdateLabel("CORE-1", { parent: "CORE-9", title: "New title" })).toBe(
    "Parent and Title of CORE-1 saved"
  );
  expect(issueUpdateLabel("CORE-1", {})).toBe("CORE-1 saved");
});

const architectureSource: ArchitectureSource = {
  branch: "main",
  components: 1,
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  enabled: true,
  last_commit: "3be61df5be90",
  last_error: null,
  last_sync_at: "2026-09-17T00:00:00Z",
  project: "CORE",
  repo: "legion/legion",
};

test("the four control names are those of today's pages", async () => {
  expect(assigneeControlName("CORE-1")).toBe("Assignee of CORE-1");
  expect(repoControlName("CORE-1")).toBe("Repository of CORE-1");
  expect(componentsControlName("CORE-1", null)).toBe("Edit components of CORE-1");

  const sources = spyOn(api, "listProjectArchitectureSources").mockResolvedValue([
    architectureSource,
  ]);
  const view = renderWithQueries(
    createElement(
      MemoryRouter,
      null,
      createElement(AssigneeControl, { assignee: null, issueKey: "CORE-1" }),
      createElement(RepoControl, {
        issueKey: "CORE-1",
        project: "CORE",
        repo: "acme/api",
        resolvedRepo: "acme/api",
      }),
      createElement(IssueComponentsLine, {
        issue: {
          components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
          key: "CORE-1",
          project: "CORE",
          status: "todo",
          title: "Ship",
        },
      }),
      createElement(IssuePriorityLine, {
        disabled: false,
        issue: { advances: [], advances_revision: 1, key: "CORE-1" },
      })
    )
  );
  try {
    const scope = within(view.container);
    expect(
      scope.getByRole("button", { name: pickNamed("Assignee of CORE-1") })
    ).toBeInTheDocument();
    expect(
      scope.getByRole("button", { name: pickNamed("Repository of CORE-1") })
    ).toBeInTheDocument();
    expect(
      await scope.findByRole("button", { name: "Edit components of CORE-1" })
    ).toBeInTheDocument();
    expect(scope.getByRole("button", { name: CONTROL_LABELS.edit_priorities })).toBeInTheDocument();
  } finally {
    view.unmount();
    sources.mockRestore();
  }
});

test("labelsControlName names the labels control as it is drawn", () => {
  const words = { ANSWER_LINES, CONTROL_LABELS };
  const addName = `${CONTROL_LABELS.add_label} ${CONTROL_LABELS.control_name_to} CORE-1`;
  const saving = withoutEllipsis(ANSWER_LINES.saving_labels);
  const savingName = `${saving} ${CONTROL_LABELS.control_name_of} CORE-1`;
  expect(labelsControlName("CORE-1", null)).toBe("Edit labels");
  expect(labelsControlName(undefined, null)).toBe("Edit labels");
  expect(labelsControlName("CORE-1", { labels: [], saving: false, words })).toBe(addName);
  expect(labelsControlName(undefined, { labels: [], saving: false, words })).toBe(
    CONTROL_LABELS.add_label
  );
  expect(labelsControlName("CORE-1", { labels: ["api"], saving: false, words })).toBe(
    "Edit labels"
  );
  expect(labelsControlName("CORE-1", { labels: [], saving: true, words })).toBe(savingName);
  expect(labelsControlName("CORE-1", { labels: ["api"], saving: true, words })).toBe(savingName);
  expect(labelsControlName(undefined, { labels: ["api"], saving: true, words })).toBe(saving);
  for (const labels of [[], ["api"]]) {
    for (const issueKey of ["CORE-1", undefined]) {
      const name = labelsControlName(issueKey, { labels, saving: false, words });
      expect({ issueKey, labels, saving: [saving, savingName].includes(name) }).toEqual({
        issueKey,
        labels,
        saving: false,
      });
    }
  }
  expect(
    labelsControlName("CORE-1", {
      labels: [],
      saving: true,
      words: {
        ANSWER_LINES: { ...ANSWER_LINES, saving_labels: "Writing labels..." },
        CONTROL_LABELS,
      },
    })
  ).toBe(`Writing labels ${CONTROL_LABELS.control_name_of} CORE-1`);

  const view = draw(
    createElement(IssueLabels, {
      disabled: false,
      externalLinks: [],
      issueKey: "CORE-1",
      labels: [],
      onSave: async () => undefined,
      project: "CORE",
      saving: false,
    }),
    "inside"
  );
  try {
    const control = within(view.container).getByRole("button", { name: addName });
    expect(control.textContent).toBe(CONTROL_LABELS.add_label);
  } finally {
    undraw(view);
  }
});

test("componentsControlName names the components picker as it is drawn", async () => {
  const notAttached: IssueComponents = {
    ids: [],
    inherited_from: null,
    mode: "inherit",
    reason: null,
    unknown: [],
  };
  const ownSet: IssueComponents = { ...notAttached, ids: ["dispatch-server"], mode: "explicit" };
  const words = { ANSWER_LINES, CONTROL_LABELS };
  const drawnName = (components: IssueComponents, saving = false) =>
    componentsControlName("CORE-1", { components, saving, words });
  const setName = `${CONTROL_LABELS.components_set} ${CONTROL_LABELS.control_name_of} CORE-1`;
  const savingName = `${withoutEllipsis(ANSWER_LINES.saving_components)} ${CONTROL_LABELS.control_name_of} CORE-1`;
  expect(componentsControlName("CORE-1", null)).toBe("Edit components of CORE-1");
  expect(drawnName(notAttached)).toBe(setName);
  expect(drawnName({ ...notAttached, mode: "none", reason: "A process change" })).toBe(setName);
  expect(drawnName({ ...ownSet, inherited_from: "CORE-9" })).toBe(setName);
  expect(drawnName(ownSet)).toBe("Edit components of CORE-1");
  expect(drawnName(notAttached, true)).toBe(savingName);
  expect(drawnName(ownSet, true)).toBe(savingName);
  expect(
    componentsControlName("CORE-1", {
      components: notAttached,
      saving: true,
      words: {
        ANSWER_LINES: { ...ANSWER_LINES, saving_components: "Writing components..." },
        CONTROL_LABELS,
      },
    })
  ).toBe(`Writing components ${CONTROL_LABELS.control_name_of} CORE-1`);

  const sources = spyOn(api, "listProjectArchitectureSources").mockResolvedValue([
    architectureSource,
  ]);
  const tree = spyOn(api, "getArchitecture").mockResolvedValue(architecture);
  const answers: ReturnType<typeof Promise.withResolvers<Issue>>[] = [];
  const patchIssue = answerIssuePatches().mockImplementation(() => {
    const answer = Promise.withResolvers<Issue>();
    answers.push(answer);
    return answer.promise;
  });
  const line = (components: IssueComponents, key: string) =>
    createElement(IssueComponentsLine, {
      issue: { components, key, project: "CORE", status: "todo", title: "Ship" },
    });
  const user = userEvent.setup();
  const save = async (trigger: HTMLElement) => {
    await user.click(trigger);
    const body = within(document.body);
    await user.click(
      await body.findByRole("option", { name: "dispatch-server · Dispatch server" })
    );
    body.getByRole("combobox", { name: "Search components" }).focus();
    await user.keyboard("{Escape}");
  };
  const views: RenderResult[] = [];
  try {
    const inside = draw(
      createElement("div", null, line(notAttached, "CORE-1"), line(ownSet, "CORE-2")),
      "inside"
    );
    views.push(inside);
    const scope = within(inside.container);
    const trigger = await scope.findByRole("button", { name: setName });
    expect(trigger.textContent).toBe(CONTROL_LABELS.components_set);
    const drawnWords = withoutEllipsis((trigger.textContent ?? "").trim());
    expect(trigger.getAttribute("aria-label")?.startsWith(drawnWords)).toBe(true);
    expect(scope.getByRole("button", { name: "Edit components of CORE-2" }).textContent).toBe("+");

    await save(trigger);
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    const saving = await scope.findByRole("button", { name: savingName });
    expect(saving.textContent).toBe(ANSWER_LINES.saving_components);
    const savingWords = withoutEllipsis((saving.textContent ?? "").trim());
    expect(saving.getAttribute("aria-label")?.startsWith(savingWords)).toBe(true);
    await act(async () => {
      answers[0]?.resolve({} as Issue);
    });
    await scope.findByRole("button", { name: setName });

    const outside = draw(line(notAttached, "CORE-1"), "outside");
    views.push(outside);
    const mains = await within(outside.container).findByRole("button", {
      name: "Edit components of CORE-1",
    });
    expect(mains.textContent).toBe("Set components");
    await save(mains);
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(mains.textContent).toBe("Saving…"));
    expect(mains.getAttribute("aria-label")).toBe("Edit components of CORE-1");
  } finally {
    for (const answer of answers) answer.resolve({} as Issue);
    await act(settle);
    for (const view of views) undraw(view);
    patchIssue.mockRestore();
    tree.mockRestore();
    sources.mockRestore();
  }
});

test("two callers of useIssueHeaderWrites read the status either one is saving", async () => {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
  const statusSave = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(async () => statusSave.promise);
  const hook = renderHook(useBothCallers, { wrapper });
  try {
    expect(hook.result.current.second.pendingStatus).toBeUndefined();
    expect(hook.result.current.second.statusSaving).toBe(false);

    act(() => hook.result.current.first.requestStatus("in_progress"));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(patchIssue.mock.calls[0]?.[1]).toEqual({ status: "in_progress" });
    await act(settle);
    const { first, second } = hook.result.current;
    expect(second.pendingStatus).toBe("in_progress");
    expect(second.statusSaving).toBe(true);
    expect(first.pendingStatus).toBe("in_progress");
    expect(first.statusSaving).toBe(true);

    await act(async () => {
      statusSave.resolve(narrowIssue({ ...issue, status: "in_progress" }));
    });
    await waitFor(() => expect(hook.result.current.second.statusSaving).toBe(false));
    expect(hook.result.current.first.statusSaving).toBe(false);
    expect(hook.result.current.first.pendingStatus).toBeUndefined();
    expect(hook.result.current.second.pendingStatus).toBeUndefined();
  } finally {
    hook.unmount();
    patchIssue.mockRestore();
  }
});

const unpinned: UserState = { [issue.key]: state };

const pinnedState: UserIssueState = { ...state, pinned: true, seq: 1 };

function holdStateReads() {
  const reads: ReturnType<typeof Promise.withResolvers<UserState>>[] = [];
  const getMyState = spyOn(api, "getMyState").mockImplementation(() => {
    const read = Promise.withResolvers<UserState>();
    reads.push(read);
    return read.promise;
  });
  return { getMyState, reads };
}

function readsAsked(client: DispatchQueryClient, queryKey: QueryKey) {
  const asked: string[] = [];
  const stop = client.onAttempt((queryHash) => {
    if (queryHash === hashKey(queryKey)) asked.push(queryHash);
  });
  return { asked, stop };
}

function signedInWrapper(client: QueryClient) {
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
}

test("a read of the state asked while the pin is out does not put back the unpinned state its answer replaced", async () => {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const wrapper = signedInWrapper(client);
  const { getMyState, reads } = holdStateReads();
  const pinSave = Promise.withResolvers<UserIssueState>();
  const putIssueState = spyOn(api, "putIssueState").mockReturnValue(pinSave.promise);
  const hook = renderHook(() => useIssueHeaderWrites(issue, state), { wrapper });
  try {
    const first = client.fetchQuery(userStateQuery());
    await act(async () => {
      reads[0]?.resolve(unpinned);
      await first;
    });
    act(() => {
      const { pin, pinGuard } = hook.result.current;
      pinGuard.guard(() => pin.mutate({ issueKey: issue.key, pinned: true }));
    });
    await waitFor(() => expect(putIssueState).toHaveBeenCalledTimes(1));
    act(() => {
      void client.refetchQueries({ queryKey: userStateQuery().queryKey });
    });
    await waitFor(() => expect(getMyState).toHaveBeenCalledTimes(2));

    await act(async () => {
      pinSave.resolve(pinnedState);
    });
    await waitFor(() => expect(hook.result.current.pin.isSuccess).toBe(true));
    await act(async () => {
      reads[1]?.resolve(unpinned);
      await settle();
    });
    expect(client.getQueryData<UserState>(userStateQuery().queryKey)?.[issue.key]).toEqual(
      pinnedState
    );
  } finally {
    hook.unmount();
    getMyState.mockRestore();
    putIssueState.mockRestore();
  }
});

function usePagePin() {
  const userState = useQuery(userStateQuery());
  const shown = stateForIssue(userState.data, issue.key);
  return { shown, writes: useIssueHeaderWrites(issue, shown) };
}

test("a read of the state asked while the pin is out waits for its answer, and the page shows what it reads then", async () => {
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const wrapper = signedInWrapper(client);
  const { getMyState, reads } = holdStateReads();
  const pinSave = Promise.withResolvers<UserIssueState>();
  const putIssueState = spyOn(api, "putIssueState").mockReturnValue(pinSave.promise);
  const { asked, stop } = readsAsked(client, userStateQuery().queryKey);
  const hook = renderHook(usePagePin, { wrapper });
  const after: UserIssueState = { ...pinnedState, last_read_seq: 7 };
  try {
    await waitFor(() => expect(getMyState).toHaveBeenCalledTimes(1));
    await act(async () => {
      reads[0]?.resolve(unpinned);
    });
    await waitFor(() =>
      expect(client.getQueryData<UserState>(userStateQuery().queryKey)).toEqual(unpinned)
    );

    act(() => {
      const { pin, pinGuard } = hook.result.current.writes;
      pinGuard.guard(() => pin.mutate({ issueKey: issue.key, pinned: true }));
    });
    await waitFor(() => expect(putIssueState).toHaveBeenCalledTimes(1));
    expect(hook.result.current.shown.pinned).toBe(true);

    await act(async () => {
      void client.invalidateQueries({ queryKey: userStateQuery().queryKey });
    });
    await waitFor(() => expect(asked).toHaveLength(2));
    expect(getMyState).toHaveBeenCalledTimes(1);
    expect(hook.result.current.shown.pinned).toBe(true);

    await act(async () => {
      pinSave.resolve(pinnedState);
    });
    await waitFor(() => expect(getMyState).toHaveBeenCalledTimes(2));
    getMyState.mockResolvedValue({ [issue.key]: after });
    await act(async () => {
      reads[1]?.resolve({ [issue.key]: after });
    });
    await waitFor(() => expect(hook.result.current.shown).toEqual(after));
    await waitFor(() => expect(hook.result.current.writes.pin.isSuccess).toBe(true));
  } finally {
    hook.unmount();
    stop();
    getMyState.mockRestore();
    putIssueState.mockRestore();
  }
});

function usePageIssue(read: () => Promise<IssueDetails>) {
  const shown = useQuery({ initialData: issue, queryFn: read, queryKey: ["issue", issue.key] });
  return { shown: shown.data, writes: useIssueHeaderWrites(shown.data, state) };
}

test.each([
  {
    name: "status",
    change: { status: "done" } as const,
    press: ({ requestStatus }: ReturnType<typeof useIssueHeaderWrites>) => requestStatus("done"),
  },
  {
    name: "labels",
    change: { labels: ["kept"] },
    press: ({ labels }: ReturnType<typeof useIssueHeaderWrites>) =>
      labels.mutate({ issueKey: issue.key, labels: ["kept"] }),
  },
  {
    name: "title",
    change: { title: "New title" },
    press: ({ drafts }: ReturnType<typeof useIssueHeaderWrites>) => {
      drafts.writeTitle("New title");
      drafts.requestTitleSubmit();
    },
  },
])(
  "a read of the issue from before its $name was saved does not put the old one back",
  async ({ change, press }) => {
    const client = new DispatchQueryClient({
      defaultOptions: {
        mutations: { retry: false },
        queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
      },
    });
    const wrapper = signedInWrapper(client);
    const older = Promise.withResolvers<IssueDetails>();
    const later = Promise.withResolvers<IssueDetails>();
    const read = jest.fn(() => (read.mock.calls.length === 1 ? older.promise : later.promise));
    const patchIssue = answerIssuePatches().mockImplementation(async () =>
      narrowIssue({ ...issue, ...change })
    );
    const hook = renderHook(() => usePageIssue(read), { wrapper });
    try {
      act(() => void client.invalidateQueries({ queryKey: ["issue", issue.key] }));
      await waitFor(() => expect(read).toHaveBeenCalledTimes(1));
      act(() => press(hook.result.current.writes));
      await waitFor(() => expect(hook.result.current.shown).toMatchObject(change));
      await act(async () => {
        older.resolve(issue);
        await settle();
      });
      expect(hook.result.current.shown, "after the older read").toMatchObject(change);
      await waitFor(() => expect(read).toHaveBeenCalledTimes(2));
      await act(async () => later.resolve({ ...issue, ...change, last_seq: 300 }));
      await waitFor(() => expect(hook.result.current.shown.last_seq).toBe(300));
      expect(hook.result.current.shown).toMatchObject(change);
    } finally {
      hook.unmount();
      patchIssue.mockRestore();
    }
  }
);

test("landIssueWrite merges an answer and reads the issue again when none came", () => {
  const land = (next: Issue | null) => {
    const client = new QueryClient();
    client.setQueryData(["issue", issue.key], issue);
    client.setQueryData(["issues", "pinned"], []);
    landIssueWrite(client, issue.key, next);
    const landed = {
      details: client.getQueryData<IssueDetails>(["issue", issue.key]),
      issueReadAgain: client.getQueryState(["issue", issue.key])?.isInvalidated,
      listsReadAgain: client.getQueryState(["issues", "pinned"])?.isInvalidated,
    };
    client.clear();
    return landed;
  };

  const answered = land(narrowIssue({ ...issue, title: "New title" }));
  expect(answered.details?.title).toBe("New title");
  expect(answered.details?.artifacts).toEqual(issue.artifacts);
  expect(answered.issueReadAgain).toBe(false);
  expect(answered.listsReadAgain).toBe(true);

  const unanswered = land(null);
  expect(unanswered.details?.title).toBe(issue.title);
  expect(unanswered.issueReadAgain).toBe(true);
  expect(unanswered.listsReadAgain).toBe(true);
});

test("statusPickOnly is true for a status alone", () => {
  expect(statusPickOnly({ status: "done" })).toBe(true);
  expect(statusPickOnly({ status: "done", title: "New title" })).toBe(false);
  expect(statusPickOnly({ title: "New title" })).toBe(false);
  expect(statusPickOnly({})).toBe(false);
  expect(statusPickOnly(undefined)).toBe(false);
});

function entryOf(view: RenderResult, step: string): HTMLElement {
  const item = view.container.querySelector<HTMLElement>(`[data-approval-step="${step}"]`);
  if (item === null) throw new Error(`no entry for ${step}`);
  return item;
}

function answerReviews(artifactId: string) {
  return answerArtifactReviews().mockResolvedValue({
    actor: { id: "alice", kind: "user" },
    artifact_id: artifactId,
    ask_id: null,
    carries_version: null,
    content_sha256: null,
    content_sha256_source: null,
    created_at: "2026-09-11T00:00:00Z",
    id: "review-1",
    kind: "person",
    reason: null,
    state: "approved",
    version: 1,
  });
}

test("ApprovalSteps draws Approve and Request changes on each entry of actionsOn and on no other", async () => {
  const entries: StepEntry[] = [
    {
      document: doc(SPEC_ID, "spec.md", {
        by: { id: "bob", kind: "user" },
        latest_version: 1,
        reason: "The second requirement names no owner.",
        state: "changes_requested",
        version: 1,
      }),
      label: "Spec",
      step: "spec",
    },
    {
      document: doc(VERIFICATION_ID, "verification.md", {
        latest_version: 1,
        state: "awaiting",
        waiting_on: "human",
      }),
      label: "Verification",
      step: "criteria",
    },
  ];
  const createArtifactReview = answerReviews(VERIFICATION_ID);
  const user = userEvent.setup();
  const drawSteps = (actionsOn: readonly string[] | undefined) =>
    renderWithQueries(
      createElement(
        MemoryRouter,
        null,
        createElement(ApprovalSteps, { actionsOn, entries, primaryArtifactId: SPEC_ID })
      )
    );
  const buttonsOf = (view: RenderResult, step: string) =>
    within(entryOf(view, step))
      .queryAllByRole("button")
      .map((button) => button.textContent);

  try {
    const waitingOnReader = drawSteps([VERIFICATION_ID]);
    try {
      expect(buttonsOf(waitingOnReader, "criteria")).toEqual([
        "Awaiting approval",
        "Approve",
        "Request changes",
      ]);
      expect(buttonsOf(waitingOnReader, "spec")).toEqual(["Changes requested"]);

      await user.click(
        within(entryOf(waitingOnReader, "criteria")).getByRole("button", { name: "Approve" })
      );
      await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
      expect(createArtifactReview.mock.calls[0]?.[0]).toBe(VERIFICATION_ID);
      expect(createArtifactReview.mock.calls[0]?.[1]).toEqual({ state: "approved" });
    } finally {
      waitingOnReader.unmount();
    }

    const primaryAlone = drawSteps(undefined);
    try {
      expect(buttonsOf(primaryAlone, "spec")).toEqual([
        "Changes requested",
        "Approve",
        "Request changes",
      ]);
      expect(buttonsOf(primaryAlone, "criteria")).toEqual(["Awaiting approval"]);
    } finally {
      primaryAlone.unmount();
    }
  } finally {
    createArtifactReview.mockRestore();
  }
});

test("ApprovalSteps names each document's actions when actionsOn holds two documents", async () => {
  const awaiting: UncarriedApproval = { latest_version: 1, state: "awaiting", waiting_on: "human" };
  const stepsWith = (specApproval: UncarriedApproval): StepEntry[] => [
    { document: doc(SPEC_ID, "spec.md", specApproval), label: "Spec", step: "spec" },
    {
      document: doc(VERIFICATION_ID, "verification.md", awaiting),
      label: "Verification",
      step: "criteria",
    },
  ];
  const drawSteps = (entries: StepEntry[], actionsOn: readonly string[]) =>
    draw(
      createElement(ApprovalSteps, { actionsOn, entries, primaryArtifactId: SPEC_ID }),
      "inside"
    );
  const actionsOf = (view: RenderResult, named: readonly (readonly [string, string])[]) =>
    named.map(([step, name]) => {
      const word = within(entryOf(view, step)).getByRole("button", { name }).textContent ?? "";
      return { begins: name === word || name.startsWith(`${word} `), name, step, word };
    });
  const createArtifactReview = answerReviews(VERIFICATION_ID);
  const user = userEvent.setup();

  try {
    const both = drawSteps(stepsWith(awaiting), [SPEC_ID, VERIFICATION_ID]);
    try {
      expect(
        actionsOf(both, [
          ["spec", "Approve the spec"],
          ["spec", "Request changes to the spec"],
          ["criteria", "Approve the verification"],
          ["criteria", "Request changes to the verification"],
        ])
      ).toEqual([
        { begins: true, name: "Approve the spec", step: "spec", word: "Approve" },
        {
          begins: true,
          name: "Request changes to the spec",
          step: "spec",
          word: "Request changes",
        },
        { begins: true, name: "Approve the verification", step: "criteria", word: "Approve" },
        {
          begins: true,
          name: "Request changes to the verification",
          step: "criteria",
          word: "Request changes",
        },
      ]);

      await user.click(
        within(both.container).getByRole("button", { name: "Approve the verification" })
      );
      await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
      expect(createArtifactReview.mock.calls[0]?.[0]).toBe(VERIFICATION_ID);
      expect(createArtifactReview.mock.calls[0]?.[1]).toEqual({ state: "approved" });
    } finally {
      undraw(both);
    }

    const stale = drawSteps(stepsWith({ latest_version: 5, state: "stale", version: 3 }), [
      SPEC_ID,
      VERIFICATION_ID,
    ]);
    try {
      expect(actionsOf(stale, [["spec", "Approve v5 of the spec"]])).toEqual([
        { begins: true, name: "Approve v5 of the spec", step: "spec", word: "Approve v5" },
      ]);
    } finally {
      undraw(stale);
    }

    const one = drawSteps(stepsWith(awaiting), [VERIFICATION_ID]);
    try {
      expect(
        actionsOf(one, [
          ["criteria", "Approve"],
          ["criteria", "Request changes"],
        ])
      ).toEqual([
        { begins: true, name: "Approve", step: "criteria", word: "Approve" },
        { begins: true, name: "Request changes", step: "criteria", word: "Request changes" },
      ]);
      expect(one.container.querySelectorAll("button[aria-label]")).toHaveLength(0);
    } finally {
      undraw(one);
    }
  } finally {
    createArtifactReview.mockRestore();
  }
});
