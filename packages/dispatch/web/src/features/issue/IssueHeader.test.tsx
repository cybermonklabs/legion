import { beforeAll, expect, type Mock, spyOn, test } from "bun:test";
import { hashKey, QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the presses that end a title edit go inside one act, so React commits what they change after them as a browser does; user-event commits inside each event; and a key that ends an IME composition is marked as the input method's, which user-event has no form for
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { COMPOSITION_MARKS } from "../../__tests__/composition-marks";
import { settle } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressAsInputMethod, pressInputMethodKey } from "../../__tests__/input-method-keys";
import { ALICE_DETAILS_KEY, openIssueDetails } from "../../__tests__/issue-details";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { api, type WriteBounds } from "../../api/client";
import { issueQuery, userStateQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type {
  Issue,
  IssueDetails,
  UpdateIssueInput,
  UserIssueState,
  UserState,
} from "../../api/types";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { patchAnswer } from "../issue-page/issue-fixtures";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { dueDateControlName } from "./DueDateControl";
import { idlePriorityWrite, mockHeaderReads } from "./header-fixture";
import { IssueHeader } from "./IssueHeader";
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
  referenced_by_count: 0,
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

function CachedHeader({ isClosed }: { isClosed: boolean }): ReactNode {
  const issue = useQuery({ ...issueQuery(base.key), staleTime: Infinity }).data;
  if (issue === undefined) return null;
  return (
    <IssueHeader
      documentArtifact={undefined}
      isClosed={isClosed}
      issue={issue}
      priorityWrite={idlePriorityWrite}
      state={stateForIssue(undefined, issue.key)}
    />
  );
}

function header(drawn: IssueDetails = details): {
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
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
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
            <CachedHeader isClosed={isClosed} />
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

const unpinnedState = stateForIssue(undefined, issue.key);

const unpinned: UserState = { [issue.key]: unpinnedState };

const pinnedState: UserIssueState = { ...unpinnedState, pinned: true, seq: 1 };

function Header({ state }: { state: UserIssueState }): ReactNode {
  return (
    <IssueHeader
      documentArtifact={undefined}
      isClosed={false}
      issue={issue}
      priorityWrite={idlePriorityWrite}
      state={state}
    />
  );
}

function PageHeader(): ReactNode {
  const userState = useQuery(userStateQuery());
  return <Header state={stateForIssue(userState.data, issue.key)} />;
}

function renderHeader(client: QueryClient, ui: ReactNode) {
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const restoreReads = mockHeaderReads();
  const projects = spyOn(api, "listProjects").mockResolvedValue([]);
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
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
    putIssueState,
    q: within(view.container),
    reads,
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
    const name = "Release the claim on CORE-1";
    try {
      const button = await screen.findByRole<HTMLButtonElement>("button", { name });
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
      }).toEqual({ ariaDisabled: "true", disabled: false, focus: `button ${name}` });

      await act(async () => released.resolve({ ...base, claim: null }));
      await waitFor(() => expect(screen.queryByRole("button", { name })).toBeNull());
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
