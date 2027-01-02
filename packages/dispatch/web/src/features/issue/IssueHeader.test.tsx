import { beforeAll, expect, jest, type Mock, spyOn, test } from "bun:test";
import {
  hashKey,
  QueryClient,
  QueryClientProvider,
  skipToken,
  useQuery,
} from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the presses that end a title edit go inside one act, so React commits what they change after them as a browser does; user-event commits inside each event; and a key that ends an IME composition is marked as the input method's, which user-event has no form for
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ComponentProps, type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { type HeldNotifications, holdNotifications } from "../../__tests__/commits";
import { COMPOSITION_MARKS } from "../../__tests__/composition-marks";
import { realClock, settle, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { graphNode, referencedByPageAt } from "../../__tests__/graph-fixture";
import { expectWords, focusedName, pressHeld, tabComesBackTo } from "../../__tests__/held-press";
import { pressAsInputMethod, pressInputMethodKey } from "../../__tests__/input-method-keys";
import { ALICE_DETAILS_KEY, openIssueDetails } from "../../__tests__/issue-details";
import { pickIn } from "../../__tests__/issue-picks";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { pickNamed } from "../../__tests__/list-picks";
import { pauseRead, resumeReads } from "../../__tests__/paused-read";
import { signedInClient } from "../../__tests__/reloaded-write";
import { pressRetryBesideSavingBox, SECOND_SAVES } from "../../__tests__/retry-beside-saving-box";
import { answerIssuePatches, answerRoute } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import {
  ApiError,
  api,
  NetworkError,
  type SubscriberList,
  type WriteBounds,
} from "../../api/client";
import { issueQuery, userStateQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type {
  GraphEdge,
  Issue,
  IssueDetails,
  StatusChangeAnswer,
  Subscriber,
  UpdateIssueInput,
  UserIssueState,
  UserState,
} from "../../api/types";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { patchAnswer, sessionClaim } from "../issue-page/issue-fixtures";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import type { ReferencedByPage } from "../refs/referenced-by-pages";
import { FIRST_BACKOFF_MS, SEND_DEADLINE_MS } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/useWrites";
import { ApprovalSteps } from "./ApprovalSteps";
import { dueDateControlName } from "./DueDateControl";
import type { StepEntry } from "./gated-steps";
import { idlePriorityWrite, mockHeaderReads } from "./header-fixture";
import { IssueHeader } from "./IssueHeader";
import {
  answerStatusChanges,
  fixtureAnswer,
  fixtureRefusal,
} from "./parent-status/status-change-fixtures";
import { stateForIssue } from "./pins";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const base: Issue = {
  advances: [],
  advances_revision: 0,
  assignee: null,
  blocked_by: [],
  needs: [],
  claim: null,
  closed_at: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  created_at: "2026-09-24T05:00:00Z",
  created_by: { id: "alice", kind: "user" },
  decisions_artifact_id: "",
  due_date: null,
  external_links: [],
  key: "CORE-1",
  labels: [],
  last_seq: 1,
  number: 1,
  parent: null,
  plan_artifact_id: "",
  primary_artifact_id: "artifact-1",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  project: "CORE",
  rank: "U",
  repo: null,
  resolved_repo: null,
  route: null,
  status: "in_progress",
  title: "Review the spec",
  updated_at: "2026-09-24T06:00:00Z",
  verification_artifact_id: "",
};

const details: IssueDetails = {
  ...base,
  artifacts: [],
  children: [],
  design_gates: [],
  holder_state: null,
  last_seen: null,
  open_asks: [],
  progress: { tasks: null, children: null },
  referenced_by_count: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
  takeable_at: null,
};

const PAGE_TEXT = "The issue's description";

const closedDetails: IssueDetails = {
  ...details,
  closed_at: "2026-09-24T07:00:00Z",
  status: "done",
};

type Patches = Mock<(key: string, input: UpdateIssueInput, bounds: WriteBounds) => Promise<Issue>>;

function CachedHeader({
  isClosed,
  ...menus
}: { isClosed: boolean } & Pick<
  ComponentProps<typeof IssueHeader>,
  "priorityMenu" | "statusMenu"
>): ReactNode {
  const issue = useQuery({ ...issueQuery(base.key), staleTime: Infinity }).data;
  if (issue === undefined) return null;
  return (
    <IssueHeader
      {...menus}
      documentArtifact={undefined}
      documentPageVersion={undefined}
      isClosed={isClosed}
      issue={issue}
      priorityWrite={idlePriorityWrite}
      state={stateForIssue(undefined, issue.key)}
    />
  );
}

function header(
  drawn: IssueDetails = details,
  page: (isClosed: boolean) => ReactNode = (isClosed) => <CachedHeader isClosed={isClosed} />
): {
  patches: Patches;
  unmount: () => void;
  user: UserEvent;
} {
  const isClosed = drawn.closed_at !== null;
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(issueQuery(base.key).queryKey, drawn);
  const restoreReads = mockHeaderReads();
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const patches = answerIssuePatches().mockImplementation(async (_key, input) => ({
    ...base,
    title: input.title ?? base.title,
    updated_at: "2026-09-24T07:00:00Z",
  }));
  const user = userEvent.setup();
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <MarginProvider>
          <main>
            {page(isClosed)}
            <p>{PAGE_TEXT}</p>
          </main>
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    patches,
    unmount: () => {
      view.unmount();
      restoreReads();
      subscribers.mockRestore();
    },
    user,
  };
}

test.each([
  [409, "ISSUE_CHECKS_NOT_PASSING", "The deployment check did not pass."],
  [409, "ISSUE_CLOSE_BASIS_CHANGED", "The issue's close basis changed. Try again."],
  [503, "ISSUE_CHECKS_UNREADABLE", "Dispatch could not read the deployment check."],
] as const)(
  "a close refused with %i %s shows the server's message in Not saved and leaves the issue open",
  async (status, code, message) => {
    const client = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    client.setQueryData(issueQuery(base.key).queryKey, details);
    const restoreReads = mockHeaderReads();
    const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
    const fetch = globalThis.fetch;
    const patches: { body: unknown; key: string | null }[] = [];
    const fetched = spyOn(globalThis, "fetch").mockImplementation((async (input, init) => {
      if (String(input) === "/api/v1/issues/CORE-1" && init?.method === "PATCH") {
        patches.push({
          body: typeof init.body === "string" ? JSON.parse(init.body) : init.body,
          key: new Headers(init.headers).get("Idempotency-Key"),
        });
        return Response.json({ code, error: message }, { status });
      }
      return fetch(input, init);
    }) as typeof globalThis.fetch);
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <MarginProvider>
            <main>
              <CachedHeader isClosed={false} />
            </main>
          </MarginProvider>
          <PendingWritesIndicator />
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      const trigger = within(screen.getByTestId("issue-state-actions")).getByRole("button", {
        name: "Status In progress",
      });
      const pressedAt = Date.now();
      await user.click(screen.getByRole("button", { name: "Close issue" }));
      await waitFor(
        () => {
          const pending = screen.getByRole("region", { name: "Pending changes" });
          expect(
            within(pending).getByText(`Not saved: CORE-1 set to done — ${message}`)
          ).toBeInTheDocument();
          expect(trigger).not.toHaveAttribute("aria-disabled");
          expect(trigger).toHaveAccessibleName("Status In progress");
        },
        { timeout: FIRST_BACKOFF_MS / 2 }
      );
      expect(Date.now() - pressedAt).toBeLessThan(FIRST_BACKOFF_MS);
      expect(patches).toEqual([{ body: { status: "done" }, key: expect.any(String) }]);
      expect(client.getQueryData<IssueDetails>(issueQuery(base.key).queryKey)?.status).toBe(
        "in_progress"
      );
    } finally {
      view.unmount();
      realClock();
      fetched.mockRestore();
      subscribers.mockRestore();
      restoreReads();
    }
  }
);

async function pressAsBrowser(press: () => void): Promise<void> {
  await act(async () => {
    press();
  });
}

function editTitleButton(): Promise<HTMLElement> {
  return screen.findByRole("button", { description: base.title, name: "Edit title" });
}

async function editTitle(user: UserEvent, title: string): Promise<HTMLElement> {
  await user.click(await editTitleButton());
  const editor = await screen.findByRole("textbox", { name: "Issue title" });
  await user.clear(editor);
  await user.keyboard(title);
  return editor;
}

async function expectNextKeyEditsNoTitle(
  user: UserEvent,
  patches: Patches,
  title: string
): Promise<void> {
  await waitFor(() => expect(patches).toHaveBeenCalledWith("CORE-1", { title }, keyedAttempt));
  expect(screen.queryByRole("textbox", { name: "Issue title" })).not.toBeInTheDocument();
  expect(screen.getByRole("heading", { level: 1, name: title })).toBeInTheDocument();
  expect(
    screen.getByRole("button", { description: title, name: "Edit title" })
  ).toBeInTheDocument();
  await user.keyboard("t");
  await afterFrameAndTasks();
  expect(screen.queryByRole("textbox", { name: "Issue title" })).not.toBeInTheDocument();
  expect(screen.getByRole("heading", { level: 1, name: title })).toBeInTheDocument();
  expect(patches).toHaveBeenCalledTimes(1);
}

// they type goes into no title.
test("Enter in the title's editor saves it and closes it, and the next key edits no title", async () => {
  const { patches, unmount, user } = header();
  try {
    const editor = await editTitle(user, "Renamed");
    await pressAsBrowser(() => fireEvent.keyDown(editor, { key: "Enter" }));
    await afterFrameAndTasks();
    await expectNextKeyEditsNoTitle(user, patches, "Renamed");
  } finally {
    unmount();
  }
});

test("a click on the page's text saves the title and closes its editor, and the next key edits no title", async () => {
  const { patches, unmount, user } = header();
  try {
    const editor = await editTitle(user, "Renamed");
    const text = screen.getByText(PAGE_TEXT);
    await pressAsBrowser(() => {
      // all (`pressAsBrowser`): user-event's click commits inside each event it sends.
      fireEvent.pointerDown(text);
      fireEvent.mouseDown(text);
      // The engine's answer to a press on no control, which happy-dom leaves to the page.
      editor.blur();
      fireEvent.pointerUp(text);
      fireEvent.mouseUp(text);
      fireEvent.click(text);
    });
    await afterFrameAndTasks();
    await expectNextKeyEditsNoTitle(user, patches, "Renamed");
  } finally {
    unmount();
  }
});

test("Enter and Escape that end an IME composition in the title's editor save nothing and keep it open", async () => {
  const { patches, unmount, user } = header();
  try {
    const editor = await editTitle(user, "Renamed");
    for (const key of ["Enter", "Escape"]) {
      // user-event has no form for this: it cannot mark a key as an IME composition.
      await pressAsBrowser(() => fireEvent.keyDown(editor, { isComposing: true, key }));
      await afterFrameAndTasks();
      expect(screen.getByRole("textbox", { name: "Issue title" }), `${key} composing`).toBe(editor);
      expect(editor, `${key} composing`).toHaveFocus();
      expect(editor, `${key} composing`).toHaveValue("Renamed");
    }
    expect(patches).not.toHaveBeenCalled();

    // (`pressAsBrowser`): user-event commits inside each event it sends.
    await pressAsBrowser(() => fireEvent.keyDown(editor, { key: "Enter" }));
    await afterFrameAndTasks();
    await expectNextKeyEditsNoTitle(user, patches, "Renamed");
  } finally {
    unmount();
  }
});

test("an Escape that ends an IME composition in Safari, at keyCode 229, keeps the route's and the parent's editors open on their drafts", async () => {
  const { unmount, user } = header();
  try {
    await openIssueDetails(user);
    for (const [opener, box, draft] of [
      ["Messages default to no route", "Message route", "role:reviewer"],
      ["None, set parent issue", "Parent", "CORE-2"],
    ] as const) {
      await user.click(await screen.findByRole("button", { name: opener }));
      const editor = screen.getByRole("textbox", { name: box });
      await user.type(editor, draft);
      // user-event has no form for this: it cannot mark a key as an IME composition.
      fireEvent.keyDown(editor, { isComposing: false, key: "Escape", keyCode: 229 });
      expect(screen.queryByRole("textbox", { name: box }), `${box} at keyCode 229`).toBe(editor);
      expect(editor, `${box} at keyCode 229`).toHaveValue(draft);

      await user.keyboard("{Escape}");
      expect(screen.queryByRole("textbox", { name: box }), box).not.toBeInTheDocument();
    }
  } finally {
    unmount();
  }
});

test("Enter and Escape that end an IME composition in Safari, at keyCode 229, save nothing and keep the title's editor open on its draft", async () => {
  const { patches, unmount, user } = header();
  try {
    const editor = await editTitle(user, "Renamed");
    for (const key of ["Enter", "Escape"]) {
      // user-event has no form for this: it cannot mark a key as an IME composition.
      await pressAsBrowser(() =>
        fireEvent.keyDown(editor, { isComposing: false, key, keyCode: 229 })
      );
      await afterFrameAndTasks();
      expect(screen.getByRole("textbox", { name: "Issue title" }), `${key} at keyCode 229`).toBe(
        editor
      );
      expect(editor, `${key} at keyCode 229`).toHaveFocus();
      expect(editor, `${key} at keyCode 229`).toHaveValue("Renamed");
    }
    expect(patches).not.toHaveBeenCalled();

    // The plain Enter goes out as a browser's (`pressAsBrowser`).
    await pressAsBrowser(() => fireEvent.keyDown(editor, { key: "Enter" }));
    await afterFrameAndTasks();
    await expectNextKeyEditsNoTitle(user, patches, "Renamed");
  } finally {
    unmount();
  }
});

test.each(COMPOSITION_MARKS)(
  "an Escape that ends a composition in the title's editor, marked by %s, leaves the editor open with its draft and writes nothing, and a plain one ends the edit",
  async (_mark, marked) => {
    const client = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    const patchIssue = answerIssuePatches().mockImplementation(async (_key, input) =>
      patchAnswer(issue, input)
    );
    const view = renderHeader(client, <Header state={unpinnedState} />);
    try {
      await view.user.click(view.q.getByRole("button", { name: "Edit title" }));
      const title = view.q.getByRole("textbox", { name: "Issue title" });
      await view.user.clear(title);
      await view.user.paste("Pin it from the header");
      pressInputMethodKey(title, "Escape", marked);
      expect(title).toBeInTheDocument();
      expect(title).toHaveValue("Pin it from the header");
      expect(title).toHaveFocus();
      expect(patchIssue).not.toHaveBeenCalled();

      await view.user.keyboard("{Escape}");
      expect(view.q.queryByRole("textbox", { name: "Issue title" })).toBeNull();
      expect(view.q.getByRole("heading", { level: 1, name: issue.title })).toBeInTheDocument();
      expect(patchIssue).not.toHaveBeenCalled();
    } finally {
      view.unmount();
      patchIssue.mockRestore();
    }
  }
);

test("Edit title is a button named Edit title and described by the title", async () => {
  const { unmount } = header();
  try {
    const edit = await editTitleButton();
    expect(edit).toHaveAccessibleName("Edit title");
    expect(edit).toHaveAccessibleDescription(base.title);
    expect(edit).toHaveAttribute("type", "button");
    expect(screen.getByRole("heading", { level: 1 })).toHaveAccessibleName(base.title);
  } finally {
    unmount();
  }
});

test("a title pasted on two lines at the end of the old one is saved as one line", async () => {
  const { patches, unmount, user } = header();
  try {
    await user.click(await editTitleButton());
    const editor = await screen.findByRole("textbox", { name: "Issue title" });
    await user.paste(", part one\nand part two");
    const whole = `${base.title}, part one and part two`;
    expect(editor).toHaveValue(whole);
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(patches).toHaveBeenCalledWith("CORE-1", { title: whole }, keyedAttempt)
    );
  } finally {
    unmount();
  }
});

test("a title pasted on two lines into the middle of the old one leaves the caret after it", async () => {
  const { unmount, user } = header();
  try {
    await user.click(await editTitleButton());
    const editor = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Issue title" });
    const [start, rest] = [base.title.slice(0, 3), base.title.slice(3)];
    editor.setSelectionRange(3, 3);
    await user.paste("A\n  B");
    expect(editor).toHaveValue(`${start}A   B${rest}`);
    await user.keyboard("X");
    expect(editor).toHaveValue(`${start}A   BX${rest}`);
  } finally {
    unmount();
  }
});

test("the title's heading takes no Tab stop and opens no editor when pressed", async () => {
  const { unmount, user } = header();
  try {
    const heading = await screen.findByRole("heading", { level: 1, name: base.title });
    expect(heading).not.toHaveAttribute("tabindex");
    await user.click(heading);
    await afterFrameAndTasks();
    expect(screen.queryByRole("textbox", { name: "Issue title" })).not.toBeInTheDocument();
  } finally {
    unmount();
  }
});

test("a click on Edit title, Enter on it and Space on it each open the title's editor", async () => {
  const { unmount, user } = header();
  try {
    const activations: Record<string, (edit: HTMLElement) => Promise<void>> = {
      click: (edit) => user.click(edit),
      Enter: async (edit) => {
        act(() => edit.focus());
        await user.keyboard("{Enter}");
      },
      Space: async (edit) => {
        act(() => edit.focus());
        await user.keyboard(" ");
      },
    };
    for (const [by, activate] of Object.entries(activations)) {
      await activate(await editTitleButton());
      expect(await screen.findByRole("textbox", { name: "Issue title" }), by).toHaveFocus();
      await user.keyboard("{Escape}");
      await afterFrameAndTasks();
      expect(screen.queryByRole("textbox", { name: "Issue title" }), by).not.toBeInTheDocument();
      expect(screen.getByRole("heading", { level: 1, name: base.title }), by).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Edit title" }), by).toBeInTheDocument();
    }
  } finally {
    unmount();
  }
});

function PageWithMenu({
  isClosed,
  menu,
}: {
  isClosed: boolean;
  menu: "priorityMenu" | "statusMenu";
}): ReactNode {
  const [open, setOpen] = useState(false);
  const [card, setCard] = useState<HTMLElement | null>(null);
  return (
    <>
      <button onClick={() => setOpen(true)} ref={setCard} type="button">
        Page's key
      </button>
      <output>{open ? "open" : "closed"}</output>
      <CachedHeader
        isClosed={isClosed}
        {...{ [menu]: { onOpenChange: setOpen, open, restoreFocusTo: () => card } }}
      />
    </>
  );
}

test.each([
  ["statusMenu", "Status options"],
  ["priorityMenu", "Priority of CORE-1 options"],
] as const)(
  "%s opens and closes its list with the page's own state, gives the focus back to the page's element, and opens nothing on a closed issue",
  async (menu, list) => {
    for (const drawn of [details, closedDetails]) {
      const { patches, unmount, user } = header(drawn, (isClosed) => (
        <PageWithMenu isClosed={isClosed} menu={menu} />
      ));
      try {
        const opener = await screen.findByRole("button", { name: "Page's key" });
        await user.click(opener);
        if (drawn === details) {
          expect(await screen.findByRole("listbox", { name: list })).toBeInTheDocument();
          expect(opener.nextElementSibling).toHaveTextContent("open");
          await user.keyboard("{Escape}");
        }
        expect(screen.queryByRole("listbox", { name: list })).not.toBeInTheDocument();
        expect(opener.nextElementSibling).toHaveTextContent("closed");
        expect(opener).toHaveFocus();
        expect(patches).not.toHaveBeenCalled();
      } finally {
        unmount();
      }
    }
  }
);

test("focusing Edit title does not open the title's editor", async () => {
  const { unmount } = header();
  try {
    const edit = await editTitleButton();
    act(() => edit.focus());
    await afterFrameAndTasks();
    expect(edit).toHaveFocus();
    expect(screen.queryByRole("textbox", { name: "Issue title" })).not.toBeInTheDocument();
  } finally {
    unmount();
  }
});

test("a closed issue's title is its heading alone, with no Edit title button", async () => {
  const { unmount, user } = header(closedDetails);
  try {
    const heading = await screen.findByRole("heading", { level: 1, name: base.title });
    expect(heading).not.toHaveAttribute("tabindex");
    expect(screen.queryByRole("button", { name: "Edit title" })).not.toBeInTheDocument();
    await user.click(heading);
    await afterFrameAndTasks();
    expect(screen.queryByRole("textbox", { name: "Issue title" })).not.toBeInTheDocument();
  } finally {
    unmount();
  }
});

const issue: IssueDetails = {
  ...details,
  assignee: "alice",
  primary_artifact_id: "",
  title: "Pin the issue from its header",
};

const closedIssue: IssueDetails = { ...issue, closed_at: issue.updated_at, status: "done" };

const unpinnedState = stateForIssue(undefined, issue.key);

const unpinned: UserState = { [issue.key]: unpinnedState };

const pinnedState: UserIssueState = { ...unpinnedState, pinned: true, seq: 1 };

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
      documentPageVersion={undefined}
      isClosed={shown.closed_at !== null}
      issue={shown}
      priorityWrite={idlePriorityWrite}
      state={state}
    />
  );
}

function PageHeader(): ReactNode {
  const userState = useQuery(userStateQuery());
  return <Header state={stateForIssue(userState.data, issue.key)} />;
}

function renderHeader(client: QueryClient, ui: ReactNode, initialSubscribers: Subscriber[] = []) {
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const restoreReads = mockHeaderReads();
  const projects = spyOn(api, "listProjects").mockResolvedValue([]);
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({
    rows: initialSubscribers,
  });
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
    rerender: view.rerender,
    unmount: () => {
      view.unmount();
      getMyState.mockRestore();
      projects.mockRestore();
      putIssueState.mockRestore();
      restoreReads();
      subscribers.mockRestore();
    },
    user: userEvent.setup(),
  };
}

const refusedWrite = () => new ApiError(400, { code: "INVALID_INPUT", error: "refused" });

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
    refuse: async () => {
      await act(async () => save.reject(refusedWrite()));
      await waitFor(() => expect(client.isMutating()).toBe(0));
    },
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
    "Reopen says that it reopens the issue and keeps the focus while the status write runs, and says Reopen again once it is refused",
    { name: "Reopen issue", words: "Reopen" },
    { name: "Reopening issue…", words: "Reopening…" },
    "backlog",
    { ...issue, closed_at: issue.updated_at, status: "done" },
  ],
  [
    "Close issue says that it closes the issue and keeps the focus while the status write runs, and says Close issue again once it is refused",
    { name: "Close issue", words: "Close issue" },
    { name: "Closing issue…", words: "Closing…" },
    "done",
    issue,
  ],
] as const)("%s", async (_title, idle, busy, status, shown) => {
  const view = renderHeldPatch(shown);
  try {
    const { name } = idle;
    const button = view.q.getByRole("button", { name });
    await pressHeld(view.user, button, { busy, name, sent: () => view.patch.mock.calls.length });
    expect(view.patch).toHaveBeenCalledWith(issue.key, { status }, keyedAttempt);
    await view.refuse();
    expectWords(button, idle);
  } finally {
    await view.finish();
  }
});

const askOfYou: NonNullable<IssueDetails["open_asks"]>[number] = {
  anchor: null,
  answer: null,
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: { id: "session-1", kind: "session" },
  block_id: null,
  created_at: "2026-09-10T00:00:00Z",
  edited_at: null,
  id: "ask-open",
  issue_key: issue.key,
  kind: "question",
  last_reply: null,
  multiple: false,
  opened_event_id: 1,
  options: [],
  question: "Should this ship?",
  state: "open",
  urgency: "med",
  waiting_on: "human",
};

test("the whose-turn pill that goes keeps its room as an invisible pill that is not read, until another issue is drawn; an issue drawn without it keeps none", async () => {
  const asked = { ...issue, open_asks: [askOfYou] };
  const view = renderHeldPatch(asked);
  const kept = () => view.q.getByTestId("issue-attention").querySelector("[data-kept]");
  try {
    const shown = view.q.getByTestId("issue-whose-turn");
    const shape = [
      "inline-flex",
      "rounded-full",
      "border",
      "px-3",
      "py-1",
      "text-xs",
      "font-semibold",
    ];
    expect(shown.textContent).toBe("Waiting on you (1)");
    expect([...shown.classList]).toEqual(expect.arrayContaining(shape));
    expect(kept()).toBeNull();
    view.rerender(<Header shown={{ ...asked, open_asks: [] }} state={unpinnedState} />);
    expect(view.q.queryByTestId("issue-whose-turn")).toBeNull();
    expect(view.q.getByTestId("issue-header").textContent).not.toContain("Waiting on");
    expect(kept()).toHaveAttribute("aria-hidden", "true");
    expect(kept()).toHaveAttribute("data-kept", "Waiting on you (1)");
    expect([...(kept()?.classList ?? [])]).toEqual(expect.arrayContaining([...shape, "invisible"]));
    expect(kept()?.querySelectorAll("*")).toHaveLength(0);

    view.rerender(
      <Header shown={{ ...asked, key: "CORE-2", open_asks: [] }} state={unpinnedState} />
    );
    expect(kept()).toBeNull();
  } finally {
    await view.finish();
  }
  const fresh = renderHeldPatch(issue);
  try {
    expect(fresh.q.getByTestId("issue-attention").querySelector("[data-kept]")).toBeNull();
  } finally {
    await fresh.finish();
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
  const read = Promise.withResolvers<SubscriberList>();
  const unsubscribe = spyOn(api, "unsubscribeIssueSession").mockReturnValue(saved.promise);
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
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
    const dialog = within(await screen.findByRole("dialog", { name: "Unsubscribe" }));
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
    await act(async () => read.resolve({ rows: [] }));
    notifications.tell();
    await afterFrameAndTasks();
    expect(opener).not.toBeInTheDocument();
    expect(document.activeElement).toBe(view.q.getByRole("link", { name: "Add one in Settings" }));
  } finally {
    notifications?.tell();
    await act(async () => {
      saved.resolve();
      read.resolve({ rows: [] });
    });
    stopFixup();
    view.unmount();
    client.clear();
    unsubscribe.mockRestore();
    agents.mockRestore();
  }
});

const planner: Subscriber = {
  last_seen: 1,
  live: false,
  removable: true,
  session_id: "0123456789abcdef",
  title: "Planner",
  topics: [],
};

async function openSubscribers(user: UserEvent): Promise<HTMLElement> {
  const details = screen.getByRole("button", { name: "Details" });
  if (details.getAttribute("aria-expanded") === "false") await user.click(details);
  await user.click(await screen.findByRole("button", { name: "Subscribers: 1" }));
  return screen.getByRole("button", { name: "Unsubscribe" });
}

test("Unsubscribe hands the focus on when an earlier read of the subscribers was paused at its landing", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const unsubscribe = spyOn(api, "unsubscribeIssueSession").mockResolvedValue(undefined);
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const view = renderHeader(
    client,
    <main>
      <Header state={unpinnedState} />
    </main>,
    [planner]
  );
  const key = ["subscribers", "CORE-1"];
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const opener = await openSubscribers(view.user);
    act(() => opener.focus());
    await view.user.keyboard("{Enter}");
    act(() =>
      within(screen.getByRole("dialog", { name: "Unsubscribe" }))
        .getByRole("button", { name: "Confirm" })
        .focus()
    );
    view.subscribers.mockResolvedValue({ rows: [] });
    await pauseRead(client, key);
    await view.user.keyboard("{Enter}");
    await waitFor(() => expect(unsubscribe).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(opener).toHaveFocus();

    resumeReads();
    await waitFor(() => expect(opener).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(
      view.q.queryByRole("link", { name: "Add one in Settings" })
    );
  } finally {
    resumeReads();
    stopFixup();
    view.unmount();
    client.clear();
    unsubscribe.mockRestore();
    agents.mockRestore();
  }
});

test("an Unsubscribe the reader stopped is read again, and the read that draws the agent gone hands the focus on", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const unsubscribe = spyOn(api, "unsubscribeIssueSession").mockRejectedValue(
    new NetworkError("/api/v1/issues/CORE-1/subscribers", new TypeError("Failed to fetch"))
  );
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const view = renderHeader(
    client,
    <main>
      <Header state={unpinnedState} />
    </main>,
    [planner]
  );
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const opener = await openSubscribers(view.user);
    jest.useFakeTimers();
    const user = userOnFakeClock();
    act(() => opener.focus());
    await user.keyboard("{Enter}");
    act(() =>
      within(screen.getByRole("dialog", { name: "Unsubscribe" }))
        .getByRole("button", { name: "Confirm" })
        .focus()
    );
    await user.keyboard("{Enter}");
    expect(unsubscribe).toHaveBeenCalled();
    expect(document.activeElement).toBe(opener);
    await tick(SEND_DEADLINE_MS + 1_000);
    view.subscribers.mockResolvedValue({ rows: [] });
    const [late] = writesOf(client).rows();
    expect(late?.status).toBe("late");
    act(() => {
      writesOf(client).stop(late?.id ?? 0);
    });
    await tick(2_000);
    expect(
      document.activeElement === view.q.queryByRole("link", { name: "Add one in Settings" }),
      `Focus was ${document.activeElement?.tagName}`
    ).toBe(true);
    expect(opener).not.toBeInTheDocument();
  } finally {
    realClock();
    stopFixup();
    view.unmount();
    client.clear();
    unsubscribe.mockRestore();
    agents.mockRestore();
  }
});

test("the unsubscribe's Retry, walked back onto Unsubscribe, hands the focus on when its landing's read takes Unsubscribe away", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const saved = Promise.withResolvers<void>();
  const read = Promise.withResolvers<SubscriberList>();
  const unsubscribe = spyOn(api, "unsubscribeIssueSession")
    .mockRejectedValueOnce(new ApiError(403, { code: "FORBIDDEN", error: "not yours" }))
    .mockReturnValueOnce(saved.promise);
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const view = renderHeader(
    client,
    <main>
      <Header state={unpinnedState} />
    </main>,
    [planner]
  );
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const opener = await openSubscribers(view.user);
    act(() => opener.focus());
    await view.user.keyboard("{Enter}");
    const dialog = within(await screen.findByRole("dialog", { name: "Unsubscribe" }));
    act(() => dialog.getByRole("button", { name: "Confirm" }).focus());
    await view.user.keyboard("{Enter}");
    const retry = await view.q.findByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await view.user.keyboard("{Enter}");
    await waitFor(() => expect(unsubscribe).toHaveBeenCalledTimes(2));
    await afterFrameAndTasks();
    expect(retry).not.toBeInTheDocument();
    expect(document.activeElement).toBe(opener);
    view.subscribers.mockReturnValue(read.promise);
    await act(async () => saved.resolve());
    await afterFrameAndTasks();
    await act(async () => read.resolve({ rows: [] }));
    await afterFrameAndTasks();
    expect(opener).not.toBeInTheDocument();
    expect(
      document.activeElement === view.q.queryByRole("link", { name: "Add one in Settings" }),
      `Focus was ${document.activeElement?.tagName}`
    ).toBe(true);
  } finally {
    await act(async () => {
      saved.resolve();
      read.resolve({ rows: [] });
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
        blockers: [],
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
    const dialog = within(await screen.findByRole("dialog", { name: "Move CORE-1 to Done?" }));
    const choice = dialog.getByRole("button", { name: "Move them with it" });
    await waitFor(() => expect(choice).not.toHaveAttribute("aria-disabled"));
    act(() => choice.focus());
    await view.user.keyboard("{Enter}");
    await waitFor(() => expect(choice).toHaveTextContent("Saving…"));
    await afterFrameAndTasks();
    notifications = holdNotifications();
    await act(async () => saved.resolve(answer));
    notifications.tell();
    await afterFrameAndTasks();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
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

test("a choice of the parent-status question that lands with no answer hands the focus on once the read after it draws the issue done", async () => {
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
        blockers: [],
        external_links: [],
        relation: undefined,
        subtree_done: child.status === "done" ? 1 : 0,
        subtree_total: 1,
      })) ?? [],
  };
  let drawn = shown;
  const reread = Promise.withResolvers<void>();
  const saved = Promise.withResolvers<StatusChangeAnswer>();
  const requests = answerStatusChanges().mockImplementation(async (_key, input) => {
    if (!input.dry_run) return saved.promise;
    if (!input.include_children && !input.unlink_children) throw conflict;
    return fixtureAnswer("dry-run");
  });
  function Page() {
    const { data } = useQuery({
      initialData: shown,
      queryFn: async () => {
        if (drawn !== shown) await reread.promise;
        return drawn;
      },
      queryKey: ["issue", issue.key],
    });
    return (
      <main>
        <Header shown={data} state={unpinnedState} />
      </main>
    );
  }
  const view = renderHeader(client, <Page />);
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const opener = view.q.getByRole("button", { name: "Close issue" });
    act(() => opener.focus());
    await view.user.keyboard("{Enter}");
    const dialog = within(await screen.findByRole("dialog", { name: "Move CORE-1 to Done?" }));
    const choice = dialog.getByRole("button", { name: "Move them with it" });
    await waitFor(() => expect(choice).not.toHaveAttribute("aria-disabled"));
    act(() => choice.focus());
    await view.user.keyboard("{Enter}");
    await waitFor(() => expect(choice).toHaveTextContent("Saving…"));
    await afterFrameAndTasks();
    drawn = { ...shown, closed_at: issue.updated_at, last_seq: 2, status: "done" };
    await act(async () =>
      saved.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "already made" }))
    );
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    await act(async () => reread.resolve());
    await afterFrameAndTasks();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(opener).not.toBeInTheDocument();
    expect(
      document.activeElement === view.q.getByRole("button", { name: "Details" }),
      `Focus was ${document.activeElement?.tagName}`
    ).toBe(true);
  } finally {
    await act(async () => {
      saved.resolve(fixtureAnswer("dry-run"));
      reread.resolve();
    });
    view.unmount();
    stopFixup();
    requests.mockRestore();
  }
});

function specStep(state: "approved" | "awaiting"): StepEntry {
  return {
    document: {
      created_at: "2026-09-09T00:00:00Z",
      created_by: { id: "alice", kind: "user" },
      id: "artifact-spec",
      issue_key: issue.key,
      kind: "doc",
      name: "spec.md",
      primary: true,
      project: "CORE",
      ref_key: `${issue.key}/spec.md`,
      session_id: null,
      slug: "spec-md",
      versions: [],
      approval: { carries_version: null, latest_version: 1, state },
    },
    label: "Spec",
    step: "spec",
  };
}

test("Approve in the header's steps, landed past the write deadline, hands the focus on when its read takes Approve away", async () => {
  jest.useFakeTimers();
  const client = signedInClient();
  let state: "approved" | "awaiting" = "awaiting";
  const reread = Promise.withResolvers<void>();
  const review = Promise.withResolvers<unknown>();
  const reviews = answerRoute("POST", "/api/v1/artifacts/*/versions/*/reviews").mockImplementation(
    () => review.promise
  );
  function Steps() {
    const { data } = useQuery({
      queryFn: async () => {
        if (state === "approved") await reread.promise;
        return [specStep(state)];
      },
      queryKey: ["issue", issue.key],
    });
    return (
      <main>
        <button type="button">Back</button>
        {data === undefined ? null : (
          <ApprovalSteps
            read={["issue", issue.key]}
            entries={data}
            primaryArtifactId="artifact-spec"
          />
        )}
      </main>
    );
  }
  const view = render(<Steps />, {
    wrapper: ({ children }: { children: ReactNode }) => (
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <MarginProvider>{children}</MarginProvider>
        </QueryClientProvider>
      </MemoryRouter>
    ),
  });
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const user = userOnFakeClock();
    await tick(100);
    const approve = screen.getByRole("button", { name: "Approve" });
    act(() => approve.focus());
    await user.keyboard("{Enter}");
    expect(reviews).toHaveBeenCalled();
    expect(approve).toHaveAttribute("aria-disabled", "true");
    await tick(SEND_DEADLINE_MS + 10_000, 5_000);
    state = "approved";
    await act(async () => review.resolve({ id: "review-1", state: "approved" }));
    await tick(2_000);
    await act(async () => reread.resolve());
    await tick(100);
    expect(approve).not.toBeInTheDocument();
    expect(
      document.activeElement === screen.queryByRole("button", { name: "Request changes" }),
      `Focus was ${document.activeElement?.textContent || document.activeElement?.tagName}`
    ).toBe(true);
  } finally {
    await act(async () => {
      review.resolve({});
      reread.resolve();
    });
    realClock();
    stopFixup();
    view.unmount();
    client.clear();
    reviews.mockRestore();
  }
});

test("the Status select keeps the focus while the status write runs, and Close issue, held by it, keeps its words", async () => {
  const view = renderHeldPatch();
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    const status = () => view.q.getByRole("button", { name: pickNamed("Status") });
    const trigger = status();
    await pickIn(view.user, status, "Todo");
    await waitFor(() =>
      expect(view.patch).toHaveBeenCalledWith(issue.key, { status: "todo" }, keyedAttempt)
    );
    expect(focusedName(trigger, "Status")).toBe("Status");
    expect(trigger).toHaveAttribute("aria-disabled", "true");
    const close = view.q.getByRole("button", { name: "Close issue" });
    expect(close).toHaveAttribute("aria-disabled", "true");
    expectWords(close, { words: "Close issue" });

    await view.user.click(trigger);
    expect(screen.queryByRole("listbox", { name: "Status options" })).toBeNull();
    expect(view.patch).toHaveBeenCalledTimes(1);
    expect(trigger).toHaveAttribute("data-issue-status", "todo");
    expect(document.activeElement).toBe(trigger);
  } finally {
    stopFocusFixup();
    await view.finish();
  }
});

test("Release says that it releases the claim and keeps the focus while the claim is released, and says Release again once it is refused", async () => {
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
    const button = view.q.getByRole("button", { name });
    await pressHeld(view.user, button, {
      busy: { name: `Releasing the claim on ${issue.key}`, words: "Releasing…" },
      name,
      sent: () => release.mock.calls.length,
    });
    expect(release).toHaveBeenCalledWith(issue.key, keyedAttempt);
    await act(async () => save.reject(refusedWrite()));
    await waitFor(() => expect(client.isMutating()).toBe(0));
    expectWords(button, { name, words: "Release" });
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
      busy: { name: "Pinning issue…", words: "" },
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

const routeRule = "A message route must be role:[a-z0-9-]+ or session:[0-9a-f-]{16,}.";
const closedReason = {
  parent: "This issue is closed. Reopen it to change the parent.",
  route: "This issue is closed. Reopen it to change the message route.",
};

function expectRefused(button: HTMLElement, reason: string): void {
  expect(button).toHaveAttribute("aria-disabled", "true");
  expect(button).toHaveAccessibleDescription(reason);
  expect(button).toHaveAttribute("title", reason);
}

test("Save route is held while the rule refuses the route, says why, and saves it by no press and no Enter in the box", async () => {
  const view = renderHeldPatch();
  try {
    await openIssueDetails(view.user);
    await view.user.click(view.q.getByRole("button", { name: "Messages default to no route" }));
    const box = view.q.getByRole("textbox", { name: "Message route" });
    const save = view.q.getByRole("button", { name: "Save route" });
    expect(save).not.toHaveAttribute("aria-disabled");
    await view.user.type(box, "nobody{Enter}");
    expectRefused(save, routeRule);
    await view.user.tab();
    expect(view.q.getByRole("button", { name: "Cancel" })).toHaveFocus();
    await view.user.click(save);
    expect(document.activeElement === save).toBe(true);
    await view.user.keyboard("{Enter}");
    expect(box).toBeInTheDocument();
    expect(view.patch).not.toHaveBeenCalled();

    await view.user.clear(box);
    await view.user.type(box, "role:a");
    expect(save).not.toHaveAttribute("aria-disabled");
    expect(save).not.toHaveAttribute("title");
    await view.user.tab();
    expect(save).toHaveFocus();
  } finally {
    await view.finish();
  }
});

test.each([
  ["Save route", "Messages default to no route", "Message route", "role:a", closedReason.route],
  ["Save parent", "None, set parent issue", "Parent", "CORE-2", closedReason.parent],
])(
  "%s is held once the issue closes under its editor, and says why",
  async (name, opener, field, value, reason) => {
    const view = renderHeldPatch();
    try {
      await openIssueDetails(view.user);
      await view.user.click(view.q.getByRole("button", { name: opener }));
      await view.user.type(view.q.getByRole("textbox", { name: field }), value);
      const save = view.q.getByRole("button", { name });
      expect(save).not.toHaveAttribute("aria-disabled");
      view.rerender(<Header shown={closedIssue} state={unpinnedState} />);
      expectRefused(save, reason);
      expect(await tabComesBackTo(view.user, save)).toBe(false);
      await view.user.click(save);
      expect(save).toBeInTheDocument();
      expect(view.patch).not.toHaveBeenCalled();
    } finally {
      await view.finish();
    }
  }
);

test.each([
  ["Message route", "Messages default to no route", "role:a"],
  ["Parent", "None, set parent issue", "CORE-2"],
])(
  "%s, open while the issue closes, is held read-only and keeps the focus",
  async (field, opener, value) => {
    const view = renderHeldPatch();
    const stopFocusFixup = emulateChromiumFocusFixup();
    try {
      await openIssueDetails(view.user);
      await view.user.click(view.q.getByRole("button", { name: opener }));
      const box = view.q.getByRole("textbox", { name: field });
      await view.user.type(box, value);
      view.rerender(<Header shown={closedIssue} state={unpinnedState} />);
      await afterFrameAndTasks();
      expect(box).toHaveFocus();
      expect(box).toHaveAttribute("aria-disabled", "true");
      expect(box).toHaveAttribute("tabindex", "-1");
      await view.user.keyboard("9{Enter}");
      expect(box).toHaveValue(value);
      expect(view.patch).not.toHaveBeenCalled();
      await view.user.keyboard("{Escape}");
      expect(box).not.toBeInTheDocument();
    } finally {
      stopFocusFixup();
      await view.finish();
    }
  }
);

test.each([
  ["Message route", "Messages default to no route", "role:a", "Save route"],
  ["Parent", "None, set parent issue", "CORE-2", "Save parent"],
])(
  "Tab passes %s, open while the issue is closed, and stops at it while the issue is open",
  async (field, opener, value, saveName) => {
    const view = renderHeldPatch();
    try {
      await openIssueDetails(view.user);
      await view.user.click(view.q.getByRole("button", { name: opener }));
      const box = view.q.getByRole("textbox", { name: field });
      await view.user.type(box, value);
      const save = view.q.getByRole("button", { name: saveName });
      await view.user.tab();
      expect(save).toHaveFocus();
      await view.user.tab({ shift: true });
      expect(box).toHaveFocus();

      await view.user.tab();
      view.rerender(<Header shown={closedIssue} state={unpinnedState} />);
      expect(save).toHaveFocus();
      await view.user.tab({ shift: true });
      const passedTo = document.activeElement;
      expect(passedTo === box).toBe(false);
      expect(
        box.compareDocumentPosition(passedTo as Node) & Node.DOCUMENT_POSITION_PRECEDING
      ).toBeGreaterThan(0);
      await view.user.tab();
      expect(view.q.getByRole("button", { name: "Cancel" })).toHaveFocus();
    } finally {
      await view.finish();
    }
  }
);

test.each([
  [
    "Save route",
    "Messages default to no route",
    "Message route",
    "role:a",
    /^Messages default to/,
    "Saving route…",
    { opener: "None, set parent issue", save: "Save parent" },
  ],
  [
    "Save parent",
    "None, set parent issue",
    "Parent",
    "CORE-2",
    /parent issue$/,
    "Saving parent…",
    { opener: "Messages default to no route", save: "Save route" },
  ],
])(
  "%s, in an editor opened again while its write runs, is held and alone in the header says that it saves, and has its own words back once the write is refused",
  async (name, opener, field, value, again, busy, other) => {
    const agents = spyOn(api, "listAgents").mockResolvedValue([]);
    const view = renderHeldPatch({ ...issue, claim: sessionClaim });
    try {
      await openIssueDetails(view.user);
      await view.user.click(view.q.getByRole("button", { name: opener }));
      await view.user.type(view.q.getByRole("textbox", { name: field }), `${value}{Enter}`);
      await waitFor(() => expect(view.patch).toHaveBeenCalledTimes(1));
      await view.user.click(
        within(view.q.getByTestId("issue-details")).getByRole("button", { name: again })
      );
      const save = view.q.getByRole("button", { name: busy });
      expect(save).toHaveAttribute("aria-disabled", "true");
      expect(save).toHaveAttribute("aria-busy", "true");
      expectWords(save, { words: busy });
      await view.user.click(view.q.getByRole("button", { name: other.opener }));
      const held = [other.save, "Close issue"].map((words) => ({
        button: view.q.getByRole("button", { name: words }),
        words,
      }));
      for (const { button, words } of held) {
        expect(button).toHaveAttribute("aria-disabled", "true");
        expectWords(button, { words });
      }
      const release = `Release the claim on ${issue.key}`;
      expectWords(view.q.getByRole("button", { name: release }), {
        name: release,
        words: "Release",
      });
      expect(await tabComesBackTo(view.user, save)).toBe(true);
      await view.user.click(save);
      expect(save).toBeInTheDocument();
      await view.user.type(view.q.getByRole("textbox", { name: field }), "1{Enter}");
      expect(save).toBeInTheDocument();
      expect(view.patch).toHaveBeenCalledTimes(1);
      await view.refuse();
      expectWords(save, { words: name });
    } finally {
      await view.finish();
      agents.mockRestore();
    }
  }
);

test.each([
  ["None, set parent issue", null],
  ["Edit parent issue", "CORE-7"],
])(
  "%s on a closed issue takes the focus, says why it is held and opens no editor",
  async (name, parent) => {
    const view = renderHeldPatch({ ...closedIssue, parent });
    try {
      await openIssueDetails(view.user);
      const opener = view.q.getByRole("button", { name });
      expectRefused(opener, closedReason.parent);
      act(() => opener.focus());
      expect(document.activeElement === opener).toBe(true);
      await view.user.keyboard("{Enter}");
      await view.user.click(opener);
      expect(view.q.queryByRole("textbox", { name: "Parent" })).toBeNull();
      expect(await tabComesBackTo(view.user, opener)).toBe(false);
      view.rerender(<Header shown={{ ...issue, parent }} state={unpinnedState} />);
      expect(await tabComesBackTo(view.user, opener)).toBe(true);
    } finally {
      await view.finish();
    }
  }
);

test.each([
  [639, "Close"],
  [640, "Close issue"],
])("at %d px wide, Close issue draws the words %s", async (width, words) => {
  const { happyDOM } = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
  };
  const was = window.innerWidth;
  happyDOM.setViewport({ width });
  const view = renderHeldPatch();
  try {
    expect(view.q.getByRole("button", { name: "Close issue" }).textContent).toBe(words);
  } finally {
    await view.finish();
    happyDOM.setViewport({ width: was });
  }
});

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

test("a read of the state asked while the header's pin is out waits for its answer, and the header shows what it reads then", async () => {
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const asked: string[] = [];
  const stopListening = client.onAttempt((queryHash) => {
    if (queryHash === hashKey(userStateQuery().queryKey)) asked.push(queryHash);
  });
  const view = renderHeader(client, <PageHeader />);
  const after: UserIssueState = { ...pinnedState, last_read_seq: 7 };
  try {
    await waitFor(() => expect(view.getMyState).toHaveBeenCalledTimes(1));
    await act(async () => {
      view.reads[0]?.resolve(unpinned);
    });
    const pin = await view.q.findByRole("button", { name: "Pin issue" });

    await view.user.click(pin);
    await waitFor(() => expect(view.putIssueState).toHaveBeenCalledTimes(1));
    expect(view.q.getByRole("button", { name: "Pinning issue…" })).toBeInTheDocument();

    await act(async () => {
      void client.invalidateQueries({ queryKey: userStateQuery().queryKey });
    });
    await waitFor(() => expect(asked).toHaveLength(2));
    expect(view.getMyState).toHaveBeenCalledTimes(1);
    expect(view.q.getByRole("button", { name: "Pinning issue…" })).toBeInTheDocument();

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
    act(() => view.q.getByRole("button", { name: "Edit title" }).focus());
    await view.user.keyboard("{Enter}");
    const title = view.q.getByRole("textbox", { name: "Issue title" });
    await view.user.keyboard(" revised{Enter}");
    expect(title).not.toBeInTheDocument();
    expect(document.activeElement).toBe(
      view.q.getByRole("button", { description: /revised/, name: "Edit title" })
    );
    await waitFor(() => expect(view.patch).toHaveBeenCalledTimes(1));
  } finally {
    stopFixup();
    await view.finish();
  }
});

function focusedControl(): string {
  const active = document.activeElement;
  if (active === null || active === document.body) return "the body";
  const name = active.getAttribute("aria-label") ?? active.textContent?.trim();
  return `${active.tagName.toLowerCase()} ${name}`;
}

const claimedDetails: IssueDetails = {
  ...details,
  claim: { actor: { id: "alice", kind: "user" }, at: "2026-09-24T06:00:00Z" },
};

test.each(["click", "Enter"] as const)(
  "Release pressed by %s keeps the focus while its release is out, and hands it to Edit labels once the claim has gone",
  async (press) => {
    const released = Promise.withResolvers<Issue>();
    const release = spyOn(api, "releaseIssueClaim").mockReturnValue(released.promise);
    const { unmount, user } = header(claimedDetails);
    const stopFocusFixup = emulateChromiumFocusFixup();
    try {
      const button = await screen.findByRole<HTMLButtonElement>("button", {
        name: "Release the claim on CORE-1",
      });
      if (press === "click") await user.click(button);
      else {
        act(() => button.focus());
        await user.keyboard("{Enter}");
      }
      await waitFor(() => expect(release).toHaveBeenCalledTimes(1));
      await waitFor(() => expect(button.textContent).toBe("Releasing…"));
      expect({
        ariaDisabled: button.getAttribute("aria-disabled"),
        disabled: button.disabled,
        focus: focusedControl(),
      }).toEqual({
        ariaDisabled: "true",
        disabled: false,
        focus: "button Releasing the claim on CORE-1",
      });

      await act(async () => released.resolve({ ...base, claim: null }));
      await waitFor(() => expect(button).not.toBeInTheDocument());
      await afterFrameAndTasks();
      expect(focusedControl()).toBe("button Edit labels");
    } finally {
      stopFocusFixup();
      unmount();
      release.mockRestore();
    }
  }
);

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

test.each([
  ["route", "click"],
  ["route", "Enter"],
  ["parent", "click"],
  ["parent", "Enter"],
] as const)(
  "Save %s, pressed by %s, gives the focus to the control that opens its editor, drawn again as the editor closes",
  async (field, press) => {
    const editor =
      field === "route"
        ? {
            answer: { ...base, route: "role:reviewer" },
            box: "Message route",
            draft: "role:reviewer",
            drawn: details,
            opener: "Messages default to no route",
            openerAgain: "Messages default to role:reviewer",
          }
        : {
            answer: { ...base, parent: "CORE-2" },
            box: "Parent",
            draft: "CORE-2",
            drawn: { ...details, parent: "CORE-3" },
            opener: "Edit parent issue",
            openerAgain: "Edit parent issue",
          };
    const { patches, unmount, user } = header(editor.drawn);
    const save = Promise.withResolvers<Issue>();
    patches.mockImplementation(() => save.promise);
    try {
      await openIssueDetails(user);
      await user.click(await screen.findByRole("button", { name: editor.opener }));
      const box = screen.getByRole("textbox", { name: editor.box });
      await user.clear(box);
      await user.type(box, editor.draft);
      if (press === "click")
        await user.click(screen.getByRole("button", { name: `Save ${field}` }));
      else await user.keyboard("{Enter}");
      await waitFor(() => expect(patches).toHaveBeenCalledTimes(1));
      expect(screen.queryByRole("textbox", { name: editor.box })).toBeNull();
      expect(focusedControl()).toBe(`button ${editor.openerAgain}`);

      await act(async () => save.resolve(editor.answer));
      await afterFrameAndTasks();
      expect(focusedControl()).toBe(`button ${editor.openerAgain}`);
    } finally {
      unmount();
    }
  }
);

function citation(number: number): GraphEdge {
  const id = `33333333-3333-4333-8333-${`${number}`.padStart(12, "0")}`;
  return {
    created_at: "2026-11-16T10:00:00Z",
    direction: "in",
    excerpt: { text: `Citing comment ${number}.` },
    kind: "mentions",
    node: graphNode({
      id,
      issue_key: "CORE-2",
      kind: "comment",
      project: "CORE",
      ref: `dispatch://CORE-2/comment/${id}`,
    }),
    source_seq: number,
  };
}

test.each([
  ["the rows of a list longer than the new page draws at once", 21],
  ["none for a list with nothing in it", 0],
] as const)(
  "Referenced by names no number until its list is read, and then counts %s",
  async (_name, count) => {
    const node = graphNode({ id: base.key, issue_key: base.key, kind: "issue" });
    const edges = Array.from({ length: count }, (_, index) => citation(index + 1));
    const first = Promise.withResolvers<ReferencedByPage>();
    const counted = Promise.withResolvers<{ count: number }>();
    const getReferencedByPage = spyOn(api, "getReferencedByPage").mockImplementation((query) =>
      (query.offset ?? 0) === 0
        ? first.promise
        : Promise.resolve(referencedByPageAt(node, edges, query.offset))
    );
    const getReferencedByCount = spyOn(api, "getReferencedByCount").mockReturnValue(
      counted.promise
    );
    const { unmount, user } = header();
    try {
      const row = within(await openIssueDetails(user)).getByTestId("issue-details-referenced-by");
      const control = within(row).getByRole("button", { name: "Referenced by" });
      expect(control.textContent).toBe("Referenced by");
      expect(control).toHaveAttribute("aria-expanded", "false");
      expect(getReferencedByPage, "the closed list was read").not.toHaveBeenCalled();
      expect(getReferencedByCount, "the closed list was counted").not.toHaveBeenCalled();

      await user.click(control);
      const list = await screen.findByRole("region", { name: "Referenced by" });
      expect(control).toHaveAttribute("aria-expanded", "true");
      expect(control, "the list still loads").toHaveAccessibleName("Referenced by");
      expect(control.textContent).toBe("Referenced by");

      await act(async () => first.resolve(referencedByPageAt(node, edges, 0)));
      await waitFor(() => expect(getReferencedByCount).toHaveBeenCalledTimes(1));
      expect(getReferencedByCount.mock.calls[0]?.[0].surface).toBe("header");
      if (count > 20) {
        await user.click(await within(list).findByRole("button", { name: "Show more" }));
      }
      await waitFor(() =>
        expect(within(list).queryAllByText(/^Citing comment \d+\.$/)).toHaveLength(count)
      );
      expect(control, "the count read is out").toHaveAccessibleName("Referenced by");

      await act(async () => counted.resolve({ count }));
      await waitFor(() => expect(control).toHaveAccessibleName(`Referenced by (${count})`));
      expect(control.textContent).toBe(`Referenced by (${count})`);
    } finally {
      unmount();
      getReferencedByPage.mockRestore();
      getReferencedByCount.mockRestore();
    }
  }
);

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
        documentPageVersion={undefined}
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
        expect(clear, "a closed issue's due date can be cleared").toHaveAttribute(
          "aria-disabled",
          "true"
        );
      } else {
        expect(box).toBeEnabled();
        expect(clear).toBeEnabled();
        expect(clear).not.toHaveAttribute("aria-disabled");
      }
    } finally {
      view.unmount();
    }
  }
});

test.each([
  { name: "Assignee", role: /Assignee/u },
  { name: "Repository", role: /Repository/u },
  { name: "Status", role: /Status/u },
  { name: "Priority", role: /Priority/u },
])("$name keeps the focus when the press on it saves the title", async ({ role }) => {
  const people = spyOn(api, "listUsers").mockResolvedValue([{ login: "alice@example.com" }]);
  const view = renderHeldPatch();
  await openIssueDetails(view.user);
  const stopFixup = emulateChromiumFocusFixup();
  try {
    act(() => view.q.getByRole("button", { name: "Edit title" }).focus());
    await view.user.keyboard("{Enter}");
    await view.user.keyboard(" revised");
    const control = view.q.getByRole<HTMLButtonElement>("button", { name: role });
    await view.user.click(control);
    await waitFor(() => expect(view.patch).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    expect({
      ariaDisabled: control.getAttribute("aria-disabled"),
      disabled: control.disabled,
      focused: document.activeElement === control,
    }).toEqual({ ariaDisabled: "true", disabled: false, focused: true });
  } finally {
    stopFixup();
    await view.finish();
    people.mockRestore();
  }
});

const SAVING_BOXES = [
  {
    field: "title",
    type: async (user: UserEvent, value: string) => {
      await user.click(screen.getByRole("button", { name: "Edit title" }));
      const title = screen.getByRole("textbox", { name: "Issue title" });
      await user.clear(title);
      await user.paste(value);
    },
    values: ["The first title", "The second title"],
  },
  {
    field: "due_date",
    type: async (user: UserEvent, value: string) => {
      const day = within(await openIssueDetails(user)).getByLabelText(
        dueDateControlName(issue.key)
      );
      await user.click(day);
      await user.clear(day);
      await user.paste(value);
    },
    values: ["2026-12-10", "2026-12-11"],
  },
] as const;

for (const { field, ...box } of SAVING_BOXES) {
  test.each([
    ...SECOND_SAVES.map((second) => ["pressed", second] as const),
    ["pressed", "is refused for good"] as const,
    ["reached by Tab", "lands"] as const,
    ["reached by Tab", "meets an issue closed since"] as const,
    ...(field === "title"
      ? [
          ["held with the mouse", "lands"] as const,
          ["reached by Tab", "is refused for good"] as const,
        ]
      : []),
  ])(
    `Retry of a refused ${field}, %s with another value in the box, keeps the focus while the box's save is out, and that save %s`,
    async (reached, second) => {
      const client = new QueryClient({
        defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
      });
      const patch = answerIssuePatches();
      const people = spyOn(api, "listUsers").mockResolvedValue([]);
      const page = (shown: IssueDetails) => (
        <main>
          <PendingWritesIndicator />
          <Header shown={shown} state={unpinnedState} />
        </main>
      );
      const view = renderHeader(client, page(issue));
      const stopFixup = emulateChromiumFocusFixup();
      try {
        await pressRetryBesideSavingBox(
          {
            ...box,
            answer: (input) => patchAnswer(issue, input),
            client,
            close: () => view.rerender(page({ ...issue, closed_at: "2026-12-10T00:00:00Z" })),
            field,
            line: () => view.q.getByRole("alert"),
            patch,
          },
          second,
          {
            "held with the mouse": (user: UserEvent, retry: HTMLElement) =>
              user.pointer({ keys: "[MouseLeft>]", target: retry }),
            pressed: undefined,
            "reached by Tab": async (user: UserEvent, retry: HTMLElement) => {
              do await user.tab();
              while (document.activeElement !== retry && document.activeElement !== document.body);
            },
          }[reached]
        );
      } finally {
        stopFixup();
        view.unmount();
        patch.mockRestore();
        people.mockRestore();
      }
    }
  );
}
