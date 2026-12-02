import { beforeAll, expect, spyOn, test } from "bun:test";
import {
  hashKey,
  QueryClient,
  QueryClientProvider,
  skipToken,
  useQuery,
} from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { type HeldNotifications, holdNotifications } from "../../__tests__/commits";
import { settle } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { focusedName, pressHeld } from "../../__tests__/held-press";
import {
  COMPOSING,
  KEY_CODE_229,
  pressAsInputMethod,
  pressInputMethodKey,
} from "../../__tests__/input-method-keys";
import { ALICE_DETAILS_KEY, openIssueDetails } from "../../__tests__/issue-details";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { userStateQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type {
  Issue,
  IssueDetails,
  StatusChangeAnswer,
  Subscriber,
  UserIssueState,
  UserState,
} from "../../api/types";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { patchAnswer, sessionClaim } from "../issue-page/issue-fixtures";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { dueDateControlName } from "./DueDateControl";
import { IssueHeader } from "./IssueHeader";
import { issuePriority } from "./issue-priority";
import {
  answerStatusChanges,
  fixtureAnswer,
  fixtureRefusal,
} from "./parent-status/status-change-fixtures";
import { stateForIssue } from "./pins";
import type { IssuePriorityWrite } from "./useIssuePriority";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The issue the header draws: unclaimed, at the root of its project, with no document. */
const issue: IssueDetails = {
  advances: [],
  advances_revision: 0,
  artifacts: [],
  assignee: "alice",
  blocked_by: [],
  children: [],
  claim: null,
  closed_at: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  created_at: "2026-09-24T05:00:00Z",
  created_by: { id: "alice", kind: "user" },
  decisions_artifact_id: "",
  design_gates: [],
  due_date: null,
  external_links: [],
  holder_state: null,
  key: "CORE-1",
  labels: [],
  last_seen: null,
  last_seq: 1,
  number: 1,
  open_asks: [],
  parent: null,
  plan_artifact_id: "",
  primary_artifact_id: "",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  progress: { tasks: null, children: null },
  project: "CORE",
  rank: "U",
  referenced_by_count: 0,
  repo: null,
  resolved_repo: null,
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
  status: "in_progress",
  takeable_at: null,
  title: "Pin the issue from its header",
  updated_at: "2026-09-24T06:00:00Z",
  verification_artifact_id: "",
};

/** The header's priority write never runs, and the test issue has none. */
const idlePriorityWrite: IssuePriorityWrite = {
  failed: false,
  pending: false,
  retry: () => undefined,
  shown: issuePriority({ priority: null }),
  stopped: undefined,
  submit: () => undefined,
};

/** The viewer's state of `issue` before the pin: unpinned. */
const unpinnedState = stateForIssue(undefined, issue.key);

/** The viewer's state as Dispatch holds it before the pin. */
const unpinned: UserState = { [issue.key]: unpinnedState };

/** The pin's PUT's answer: Dispatch's state of the issue once it took the pin. */
const pinnedState: UserIssueState = { ...unpinnedState, pinned: true, seq: 1 };

/** The header given the issue and the viewer's state of it. */
function Header({
  state,
  shown = issue,
}: {
  state: UserIssueState;
  shown?: IssueDetails;
}): ReactNode {
  return (
    <IssueHeader
      documentArtifact={undefined}
      isClosed={shown.closed_at !== null}
      issue={shown}
      priorityWrite={idlePriorityWrite}
      state={state}
    />
  );
}

/** The header as the issue page draws it: given the viewer's state of the issue from the page's
 *  one read of that state (`useIssueDetail`). */
function PageHeader(): ReactNode {
  const userState = useQuery(userStateQuery());
  return <Header state={stateForIssue(userState.data, issue.key)} />;
}

/** `ui` on `client`, signed in as alice, with every read of the viewer's state (`getMyState`) and
 *  the pin's PUT (`pinSave`) held until the test answers it. The header's other reads find no
 *  project default repository or architecture source. */
function renderHeader(client: QueryClient, ui: ReactNode, initialSubscribers: Subscriber[] = []) {
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const projects = spyOn(api, "listProjects").mockResolvedValue([]);
  const architectureSources = spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]);
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue(initialSubscribers);
  const reads: ReturnType<typeof Promise.withResolvers<UserState>>[] = [];
  const getMyState = spyOn(api, "getMyState").mockImplementation(() => {
    const read = Promise.withResolvers<UserState>();
    reads.push(read);
    return read.promise;
  });
  const pinSave = Promise.withResolvers<UserIssueState>();
  const putIssueState = spyOn(api, "putIssueState").mockReturnValue(pinSave.promise);
  const view = render(ui, {
    wrapper: ({ children }: { children: ReactNode }) => (
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <MarginProvider>{children}</MarginProvider>
        </QueryClientProvider>
      </MemoryRouter>
    ),
  });
  return {
    getMyState,
    pinSave,
    subscribers,
    putIssueState,
    q: within(view.container),
    reads,
    unmount: () => {
      view.unmount();
      architectureSources.mockRestore();
      getMyState.mockRestore();
      projects.mockRestore();
      putIssueState.mockRestore();
      subscribers.mockRestore();
    },
    user: userEvent.setup(),
  };
}

/** Draws a header with a held issue PATCH that the test answers on cleanup. */
function renderHeldPatch(shown = issue) {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const save = Promise.withResolvers<Issue>();
  const patch = answerIssuePatches().mockReturnValue(save.promise);
  const view = renderHeader(client, <Header shown={shown} state={unpinnedState} />);
  return {
    ...view,
    patch,
    finish: async () => {
      try {
        await act(async () => {
          const input = patch.mock.calls[0]?.[1];
          save.resolve(input === undefined ? shown : patchAnswer(shown, input));
        });
        await waitFor(() => expect(client.isMutating()).toBe(0));
      } finally {
        view.unmount();
        patch.mockRestore();
      }
    },
  };
}

test.each([
  [
    "Reopen keeps the focus while the status write runs",
    "Reopen issue",
    "backlog",
    { ...issue, closed_at: issue.updated_at, status: "done" },
  ],
  ["Close issue keeps the focus while the status write runs", "Close issue", "done", issue],
] as const)("%s", async (_title, name, status, shown) => {
  const view = renderHeldPatch(shown);
  try {
    const button = view.q.getByRole("button", { name });
    await pressHeld(view.user, button, { name, sent: () => view.patch.mock.calls.length });
    expect(view.patch).toHaveBeenCalledWith(issue.key, { status }, keyedAttempt);
  } finally {
    await view.finish();
  }
});

test.each([
  ["Close issue", issue, { closed_at: issue.updated_at, status: "done" }],
  [
    "Reopen issue",
    { ...issue, closed_at: issue.updated_at, status: "done" },
    {
      closed_at: null,
      status: "backlog",
    },
  ],
  ["Release", { ...issue, claim: sessionClaim }, { claim: null }],
] as const)("%s hands the focus on once its write lands", async (name, shown, change) => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const saved = Promise.withResolvers<IssueDetails>();
  const read = Promise.withResolvers<IssueDetails>();
  const landed = { ...shown, ...change, last_seq: 2 };
  const getIssue = spyOn(api, "getIssue").mockReturnValue(read.promise);
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const write =
    name === "Release"
      ? spyOn(api, "releaseIssueClaim").mockReturnValue(saved.promise)
      : answerIssuePatches().mockReturnValue(saved.promise);
  function Page() {
    const { data } = useQuery({
      initialData: shown,
      queryFn: () => api.getIssue(issue.key),
      queryKey: ["issue", issue.key],
      staleTime: Number.POSITIVE_INFINITY,
    });
    // The shell draws the issue inside main.
    return (
      <main>
        <Header shown={data} state={unpinnedState} />
      </main>
    );
  }
  const view = renderHeader(client, <Page />);
  const stopFixup = emulateChromiumFocusFixup();
  let notifications: HeldNotifications | undefined;
  try {
    const control = view.q.getByRole("button", {
      name: name === "Release" ? `Release the claim on ${issue.key}` : name,
    });
    act(() => control.focus());
    await view.user.keyboard("{Enter}");
    await waitFor(() => expect(write).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    await act(async () =>
      saved.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "already made" }))
    );
    // The write answered before the read. Let an unheld press expire before the read answers.
    await afterFrameAndTasks();
    expect(getIssue).toHaveBeenCalled();
    expect(document.activeElement).toBe(control);
    notifications = holdNotifications();
    await act(async () => read.resolve(landed));
    notifications.tell();
    await afterFrameAndTasks();
    expect(control).not.toBeInTheDocument();
    expect(document.activeElement).toBe(
      name === "Reopen issue"
        ? view.q.getByRole("button", { name: /^Copy issue key CORE-1/ })
        : view.q.getByRole("button", { name: name === "Release" ? "Edit labels" : "Details" })
    );
  } finally {
    notifications?.tell();
    await act(async () => {
      saved.resolve(landed);
      read.resolve(landed);
    });
    stopFixup();
    view.unmount();
    client.clear();
    write.mockRestore();
    agents.mockRestore();
    getIssue.mockRestore();
  }
});

test("Unsubscribe hands the focus on once its write lands", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const subscriber: Subscriber = {
    last_seen: 1,
    live: false,
    removable: true,
    session_id: "0123456789abcdef",
    title: "Planner",
    topics: [],
  };
  const saved = Promise.withResolvers<void>();
  const read = Promise.withResolvers<Subscriber[]>();
  const unsubscribe = spyOn(api, "unsubscribeIssueSession").mockReturnValue(saved.promise);
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  // The shell draws the issue inside main.
  const view = renderHeader(
    client,
    <main>
      <Header state={unpinnedState} />
    </main>,
    [subscriber]
  );
  const stopFixup = emulateChromiumFocusFixup();
  let notifications: HeldNotifications | undefined;
  try {
    const details = view.q.getByRole("button", { name: "Details" });
    if (details.getAttribute("aria-expanded") === "false") await view.user.click(details);
    await view.user.click(await view.q.findByRole("button", { name: "Subscribers: 1" }));
    const opener = view.q.getByRole("button", { name: "Unsubscribe" });
    act(() => opener.focus());
    await view.user.keyboard("{Enter}");
    const dialog = within(await view.q.findByRole("dialog", { name: "Unsubscribe" }));
    act(() => dialog.getByRole("button", { name: "Confirm" }).focus());
    await view.user.keyboard("{Enter}");
    await waitFor(() => expect(unsubscribe).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(opener);
    const readsBefore = view.subscribers.mock.calls.length;
    view.subscribers.mockReturnValue(read.promise);
    await act(async () => saved.resolve());
    await waitFor(() => expect(view.subscribers).toHaveBeenCalledTimes(readsBefore + 1));
    await afterFrameAndTasks();
    notifications = holdNotifications();
    await act(async () => read.resolve([]));
    notifications.tell();
    await afterFrameAndTasks();
    expect(opener).not.toBeInTheDocument();
    expect(document.activeElement).toBe(view.q.getByRole("link", { name: "Add one in Settings" }));
  } finally {
    notifications?.tell();
    await act(async () => {
      saved.resolve();
      read.resolve([]);
    });
    stopFixup();
    view.unmount();
    client.clear();
    unsubscribe.mockRestore();
    agents.mockRestore();
  }
});

test("a choice of the parent-status question hands the focus on once its write lands", async () => {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const conflict = fixtureRefusal("conflict");
  const shown: IssueDetails = {
    ...issue,
    children:
      conflict.issues?.map((child) => ({
        ...child,
        active_at: issue.updated_at,
        external_links: [],
        relation: undefined,
        subtree_done: child.status === "done" ? 1 : 0,
        subtree_total: 1,
      })) ?? [],
  };
  const key = ["issue", issue.key];
  const saved = Promise.withResolvers<StatusChangeAnswer>();
  const requests = answerStatusChanges().mockImplementation(async (_key, input) => {
    if (!input.dry_run) return saved.promise;
    if (!input.include_children && !input.unlink_children) throw conflict;
    return fixtureAnswer("dry-run");
  });
  function Page() {
    const { data } = useQuery({ initialData: shown, queryFn: skipToken, queryKey: key });
    return (
      <main>
        <Header shown={data} state={unpinnedState} />
      </main>
    );
  }
  const view = renderHeader(client, <Page />);
  const stopFixup = emulateChromiumFocusFixup();
  let notifications: HeldNotifications | undefined;
  const answer = {
    ...fixtureAnswer("dry-run"),
    issue: { ...issue, closed_at: issue.updated_at, last_seq: 2, status: "done" },
  };
  try {
    const opener = view.q.getByRole("button", { name: "Close issue" });
    act(() => opener.focus());
    await view.user.keyboard("{Enter}");
    const dialog = within(await view.q.findByRole("dialog", { name: "Move CORE-1 to Done?" }));
    const choice = dialog.getByRole("button", { name: "Move them with it" });
    await waitFor(() => expect(choice).toBeEnabled());
    act(() => choice.focus());
    await view.user.keyboard("{Enter}");
    await waitFor(() => expect(choice).toHaveTextContent("Saving…"));
    await afterFrameAndTasks();
    notifications = holdNotifications();
    await act(async () => saved.resolve(answer));
    notifications.tell();
    await afterFrameAndTasks();
    expect(view.q.queryByRole("dialog")).not.toBeInTheDocument();
    expect(opener).not.toBeInTheDocument();
    expect(document.activeElement).toBe(view.q.getByRole("button", { name: "Details" }));
  } finally {
    notifications?.tell();
    await act(async () => saved.resolve(answer));
    view.unmount();
    stopFixup();
    requests.mockRestore();
  }
});

test("the Status select keeps the focus while the status write runs", async () => {
  const view = renderHeldPatch();
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    const select = view.q.getByRole<HTMLSelectElement>("combobox", { name: "Status" });
    act(() => select.focus());
    await view.user.selectOptions(select, "todo");
    await waitFor(() =>
      expect(view.patch).toHaveBeenCalledWith(issue.key, { status: "todo" }, keyedAttempt)
    );
    expect(focusedName(select, "Status")).toBe("Status");
    expect(select).toHaveAttribute("aria-disabled", "true");

    await view.user.selectOptions(select, "backlog");
    expect(view.patch).toHaveBeenCalledTimes(1);
    expect(select).toHaveValue("todo");
    expect(document.activeElement).toBe(select);
  } finally {
    stopFocusFixup();
    await view.finish();
  }
});

test("Release keeps the focus while the claim is released", async () => {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const save = Promise.withResolvers<IssueDetails>();
  const release = spyOn(api, "releaseIssueClaim").mockReturnValue(save.promise);
  const view = renderHeader(
    client,
    <Header shown={{ ...issue, claim: sessionClaim }} state={unpinnedState} />
  );
  try {
    const name = `Release the claim on ${issue.key}`;
    await pressHeld(view.user, view.q.getByRole("button", { name }), {
      name,
      sent: () => release.mock.calls.length,
    });
    expect(release).toHaveBeenCalledWith(issue.key, keyedAttempt);
  } finally {
    try {
      await act(async () => {
        save.resolve(issue);
      });
      await waitFor(() => expect(client.isMutating()).toBe(0));
    } finally {
      view.unmount();
      release.mockRestore();
      agents.mockRestore();
    }
  }
});

test("Pin issue keeps the focus while the pin write runs", async () => {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = renderHeader(client, <Header state={unpinnedState} />);
  try {
    const name = "Pin issue";
    await pressHeld(view.user, view.q.getByRole("button", { name }), {
      name,
      sent: () => view.putIssueState.mock.calls.length,
    });
    expect(view.putIssueState).toHaveBeenCalledWith(issue.key, { pinned: true }, keyedAttempt);
  } finally {
    try {
      await act(async () => {
        view.pinSave.resolve(pinnedState);
      });
      await waitFor(() => expect(client.isMutating()).toBe(0));
    } finally {
      view.unmount();
    }
  }
});

test.each([
  {
    title: "Save route gives the focus to the route button once the editor closes",
    opener: "Messages default to no route",
    field: "Message route",
    save: "Save route",
    value: "role:legion-controller-core",
    input: { route: "role:legion-controller-core" },
    reopened: "Messages default to role:legion-controller-core",
  },
  {
    title: "Save parent gives the focus to the parent button once the editor closes",
    opener: "None, set parent issue",
    field: "Parent",
    save: "Save parent",
    value: "CORE-2",
    input: { parent: "CORE-2" },
    reopened: "None, set parent issue",
  },
])("$title", async ({ opener, field, save, value, input, reopened }) => {
  const view = renderHeldPatch();
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    const details = view.q.getByRole("button", { name: "Details" });
    if (details.getAttribute("aria-expanded") !== "true") await view.user.click(details);
    const button = view.q.getByRole("button", { name: opener });
    act(() => button.focus());
    await view.user.keyboard("{Enter}");
    expect(view.q.getByRole("textbox", { name: field })).toHaveFocus();
    await view.user.paste(value);
    await view.user.tab();
    const saveButton = view.q.getByRole("button", { name: save });
    expect(saveButton).toHaveFocus();
    await view.user.keyboard("{Enter}");

    await waitFor(() => expect(view.patch).toHaveBeenCalledWith(issue.key, input, keyedAttempt));
    expect(saveButton).not.toBeInTheDocument();
    const next = view.q.getByRole("button", { name: reopened });
    expect(focusedName(next, reopened)).toBe(reopened);
  } finally {
    stopFocusFixup();
    await view.finish();
  }
});

// The same close as Save's, by the reader's Escape or Cancel: the editor goes, and the focus goes
// back to the button that opened it rather than to the page body (WAI-ARIA Authoring Practices,
// the dialog pattern's "Keyboard Interaction").
test.each([
  {
    title: "Escape in the route editor gives the focus to the route button once the editor closes",
    opener: "Messages default to no route",
    field: "Message route",
    cancel: false,
  },
  {
    title: "Cancel of the route editor gives the focus to the route button once the editor closes",
    opener: "Messages default to no route",
    field: "Message route",
    cancel: true,
  },
  {
    title:
      "Escape in the parent editor gives the focus to the parent button once the editor closes",
    opener: "None, set parent issue",
    field: "Parent",
    cancel: false,
  },
  {
    title:
      "Cancel of the parent editor gives the focus to the parent button once the editor closes",
    opener: "None, set parent issue",
    field: "Parent",
    cancel: true,
  },
])("$title", async ({ opener, field, cancel }) => {
  const view = renderHeldPatch();
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    const details = view.q.getByRole("button", { name: "Details" });
    if (details.getAttribute("aria-expanded") !== "true") await view.user.click(details);
    act(() => view.q.getByRole("button", { name: opener }).focus());
    await view.user.keyboard("{Enter}");
    const box = view.q.getByRole("textbox", { name: field });
    expect(box).toHaveFocus();
    if (cancel) act(() => view.q.getByRole("button", { name: "Cancel" }).focus());
    await view.user.keyboard(cancel ? "{Enter}" : "{Escape}");

    expect(box).not.toBeInTheDocument();
    const next = view.q.getByRole("button", { name: opener });
    expect(focusedName(next, opener)).toBe(opener);
    expect(view.patch).not.toHaveBeenCalled();
  } finally {
    stopFocusFixup();
    await view.finish();
  }
});

// The pin's answer went into the cache under a read of the viewer's state asked while the PUT was
// out, and that read's answer, of the state from before Dispatch took the pin, landed over it: the
// issue read as unpinned again wherever the state was next drawn. Nothing reads the state here,
// as when the reader has left the page, so the pin's settling does not read it again over that.
test("a read of the state asked while the header's pin is out does not put back the unpinned state its answer replaced", async () => {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = renderHeader(client, <Header state={unpinnedState} />);
  try {
    const first = client.fetchQuery(userStateQuery());
    await act(async () => {
      view.reads[0]?.resolve(unpinned);
      await first;
    });
    await view.user.click(view.q.getByRole("button", { name: "Pin issue" }));
    await waitFor(() => expect(view.putIssueState).toHaveBeenCalledTimes(1));
    // While the PUT is out the state is read again; Dispatch has not taken the pin yet.
    act(() => {
      void client.refetchQueries({ queryKey: userStateQuery().queryKey });
    });
    await waitFor(() => expect(view.getMyState).toHaveBeenCalledTimes(2));

    await act(async () => {
      view.pinSave.resolve(pinnedState);
    });
    await waitFor(() => expect(client.isMutating()).toBe(0));
    await act(async () => {
      view.reads[1]?.resolve(unpinned);
      await settle();
    });
    expect(client.getQueryData<UserState>(userStateQuery().queryKey)?.[issue.key]).toEqual(
      pinnedState
    );
  } finally {
    view.unmount();
  }
});

// A refresh of the viewer's state asked while the header's pin was out could reach Dispatch
// before the pin did, and its answer turned the pin back off under the reader's press. The read
// waits for the pin's answer and is asked once it is in, so the header shows what Dispatch holds
// after the pin.
test("a read of the state asked while the header's pin is out waits for its answer, and the header shows what it reads then", async () => {
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  // Each read of the state, listed as it calls its function: a read the pin holds is listed
  // before it waits, and one that is not held has asked by then.
  const asked: string[] = [];
  const stopListening = client.onAttempt((queryHash) => {
    if (queryHash === hashKey(userStateQuery().queryKey)) asked.push(queryHash);
  });
  const view = renderHeader(client, <PageHeader />);
  // Dispatch's state once it took the pin, with a read the reader made elsewhere since.
  const after: UserIssueState = { ...pinnedState, last_read_seq: 7 };
  try {
    await waitFor(() => expect(view.getMyState).toHaveBeenCalledTimes(1));
    await act(async () => {
      view.reads[0]?.resolve(unpinned);
    });
    const pin = await view.q.findByRole("button", { name: "Pin issue" });
    expect(pin).toHaveAttribute("aria-pressed", "false");

    await view.user.click(pin);
    await waitFor(() => expect(view.putIssueState).toHaveBeenCalledTimes(1));
    expect(view.q.getByRole("button", { name: "Unpin issue" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );

    await act(async () => {
      void client.invalidateQueries({ queryKey: userStateQuery().queryKey });
    });
    // The refresh is asked, and waits: the state is read once, before the pin.
    await waitFor(() => expect(asked).toHaveLength(2));
    expect(view.getMyState).toHaveBeenCalledTimes(1);
    expect(view.q.getByRole("button", { name: "Unpin issue" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );

    await act(async () => {
      view.pinSave.resolve(pinnedState);
    });
    await waitFor(() => expect(view.getMyState).toHaveBeenCalledTimes(2));
    view.getMyState.mockResolvedValue({ [issue.key]: after });
    await act(async () => {
      view.reads[1]?.resolve({ [issue.key]: after });
    });
    await waitFor(() =>
      expect(client.getQueryData<UserState>(userStateQuery().queryKey)?.[issue.key]).toEqual(after)
    );
    await waitFor(() => expect(client.isMutating()).toBe(0));
    const shown = view.q.getByRole("button", { name: "Unpin issue" });
    expect(shown).toHaveAttribute("aria-pressed", "true");
    expect(shown).toBeEnabled();
  } finally {
    view.unmount();
    stopListening();
  }
});

test("Issue title hands the focus on at its press", async () => {
  const view = renderHeldPatch();
  const stopFixup = emulateChromiumFocusFixup();
  try {
    act(() => view.q.getByRole("heading", { level: 1, name: issue.title }).focus());
    const title = view.q.getByRole("textbox", { name: "Issue title" });
    await view.user.keyboard(" revised{Enter}");
    expect(title).not.toBeInTheDocument();
    expect(document.activeElement).toBe(view.q.getByRole("heading", { level: 1, name: /revised/ }));
    await waitFor(() => expect(view.patch).toHaveBeenCalledTimes(1));
  } finally {
    stopFixup();
    await view.finish();
  }
});

// A reader typing Chinese, Japanese or Korean drops a candidate with Escape: that Escape is the
// input method's, marked `isComposing`, or sent unmarked with keyCode 229 after the composition's
// end, as Safari sends it (WebKit bug 165004). In the route's and the parent's boxes, which
// Details holds (`HeaderDetails`), it drops nothing and closes nothing; a plain Escape after it
// drops the draft and closes the box. The title's box takes the same keys in the rows below.
test("an input method's Escape in the route's or the parent's box keeps the edit, and a plain Escape ends it", async () => {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = renderHeader(client, <Header state={unpinnedState} />);
  try {
    await openIssueDetails(view.user);
    for (const [opener, name] of [
      [
        () => view.q.getAllByRole("button", { name: "Messages default to no route" })[0],
        "Message route",
      ],
      [() => view.q.getByRole("button", { name: "None, set parent issue" }), "Parent"],
    ] as const) {
      const control = opener();
      if (control === undefined) throw new Error(`the header draws no control that opens ${name}`);
      await view.user.click(control);
      const box = view.q.getByRole("textbox", { name }) as HTMLInputElement;
      await view.user.type(box, "x");
      const draft = box.value;
      pressAsInputMethod(box, "Escape", {
        beforePlain: () => {
          expect(view.q.queryByRole("textbox", { name }), `${name} closed`).toBe(box);
          expect(box.value, `${name} dropped its draft`).toBe(draft);
        },
      });
      expect(view.q.queryByRole("textbox", { name }), `${name} stayed open`).toBeNull();
    }
  } finally {
    view.unmount();
    window.localStorage.removeItem(ALICE_DETAILS_KEY);
  }
});

// The Enter that ends an input method's composition - of Japanese, Chinese or Korean - takes the
// word being composed, and the Escape that cancels one drops it: each is the input method's key
// and no key of the reader's, so the title's editor stays open with its draft and writes nothing.
// Chromium and Firefox mark such a key `isComposing`; Safari sends it after the composition's end,
// unmarked, with keyCode 229 (`inputMethodKey`). A plain key after it still ends the edit: Escape
// puts the issue's title back and writes nothing, and Enter writes the title, once.
test.each([
  ["Enter", "isComposing"],
  ["Enter", "keyCode 229"],
  ["Escape", "isComposing"],
  ["Escape", "keyCode 229"],
] as const)(
  "an %s that ends a composition in the title's editor, marked by %s, leaves the editor open with its draft and writes nothing, and a plain one ends the edit",
  async (key, mark) => {
    const client = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    const patchIssue = answerIssuePatches().mockImplementation(async (_key, input) =>
      patchAnswer(issue, input)
    );
    const view = renderHeader(client, <Header state={unpinnedState} />);
    try {
      await view.user.click(view.q.getByRole("heading", { level: 1, name: issue.title }));
      const title = view.q.getByRole("textbox", { name: "Issue title" });
      await view.user.clear(title);
      await view.user.paste("Pin it from the header");
      pressInputMethodKey(title, key, mark === "isComposing" ? COMPOSING : KEY_CODE_229);
      expect(title).toBeInTheDocument();
      expect(title).toHaveValue("Pin it from the header");
      expect(title).toHaveFocus();
      expect(patchIssue).not.toHaveBeenCalled();

      await view.user.keyboard(`{${key}}`);
      expect(view.q.queryByRole("textbox", { name: "Issue title" })).toBeNull();
      if (key === "Escape") {
        expect(view.q.getByRole("heading", { level: 1, name: issue.title })).toBeInTheDocument();
        expect(patchIssue).not.toHaveBeenCalled();
      } else {
        await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
        expect(patchIssue).toHaveBeenCalledWith(
          "CORE-1",
          { title: "Pin it from the header" },
          keyedAttempt
        );
      }
    } finally {
      view.unmount();
      patchIssue.mockRestore();
    }
  }
);

// Details holds the issue's due date beside its repository, its box holding the day the issue is
// due. Dispatch refuses the due date of a closed issue as it refuses its repository
// (`ISSUE_CLOSED`), so a closed issue's box and clear control are disabled.
test("Details holds Due date directly after Repository, and a closed issue's is disabled", async () => {
  for (const isClosed of [false, true]) {
    const client = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    const dated: IssueDetails = {
      ...issue,
      due_date: "2026-12-03",
      ...(isClosed ? { closed_at: "2026-11-30T00:00:00Z", status: "done" as const } : {}),
    };
    const view = renderHeader(
      client,
      <IssueHeader
        documentArtifact={undefined}
        isClosed={isClosed}
        issue={dated}
        priorityWrite={idlePriorityWrite}
        state={unpinnedState}
      />
    );
    try {
      const rows = [
        ...view.q.getByTestId("issue-details").querySelectorAll("dl > [data-testid]"),
      ].map((row) => row.getAttribute("data-testid"));
      expect(rows).toContain("issue-details-repository");
      expect(rows.indexOf("issue-details-due-date")).toBe(
        rows.indexOf("issue-details-repository") + 1
      );
      const row = view.q.getByTestId("issue-details-due-date");
      expect(row.querySelector("dt")?.textContent).toBe("Due date");
      const box = within(row).getByLabelText(dueDateControlName(issue.key));
      expect(box).toHaveValue("2026-12-03");
      const clear = within(row).getByRole("button", {
        hidden: true,
        name: `Clear the due date of ${issue.key}`,
      });
      if (isClosed) {
        expect(box, "a closed issue's due date box takes a day").toBeDisabled();
        expect(clear, "a closed issue's due date can be cleared").toBeDisabled();
      } else {
        expect(box).toBeEnabled();
        expect(clear).toBeEnabled();
      }
    } finally {
      view.unmount();
    }
  }
});
