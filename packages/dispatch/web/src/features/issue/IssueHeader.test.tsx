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
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { type HeldNotifications, holdNotifications } from "../../__tests__/commits";
import { COMPOSITION_MARKS } from "../../__tests__/composition-marks";
import { realClock, settle, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { focusedName, pressHeld } from "../../__tests__/held-press";
import { pressAsInputMethod, pressInputMethodKey } from "../../__tests__/input-method-keys";
import { ALICE_DETAILS_KEY, openIssueDetails } from "../../__tests__/issue-details";
import { pickIn } from "../../__tests__/issue-picks";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { pickNamed } from "../../__tests__/list-picks";
import { signedInClient } from "../../__tests__/reloaded-write";
import { answerIssuePatches, answerRoute } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError, type WriteBounds } from "../../api/client";
import { issueQuery, userStateQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type {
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
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import { writesOf } from "../writes/write-store";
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

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

// The issue's header, read with the real `IssueHeader`: its title's editor in the shell's main
// content, as the app shell draws it, and its pin under the reads of the viewer's state asked
// while the pin's write is out.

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

/** The text of the page outside the header, which a reader can click on. */
const PAGE_TEXT = "The issue's description";

/** `details` closed: Done, with the time it closed. */
const closedDetails: IssueDetails = {
  ...details,
  closed_at: "2026-09-24T07:00:00Z",
  status: "done",
};

type Patches = Mock<(key: string, input: UpdateIssueInput, bounds: WriteBounds) => Promise<Issue>>;

/** The header of the issue the cache holds, drawn again from each answer a write of it merges
 *  there, as `IssuePage` draws it. */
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

/** The header of `drawn`, `details` unless a row about another state of the issue hands it, in
 *  the main content, with the page's text after it, and the title writes it makes answered as
 *  Dispatch answers them. The issue is closed where `drawn` has closed (`closed_at`). */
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
  // The header reads the project list, the project's architecture sources and the issue's
  // subscribers at once; none of them is what these rows are about.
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

/**
 * Sends `press` as a browser has React commit it. A browser commits the update an event makes in
 * a microtask after that event, once every listener of the event has run; user-event commits
 * inside each event it sends, which no browser does. So these presses go out with fireEvent
 * inside one act, which commits what they changed once they have run.
 */
async function pressAsBrowser(press: () => void): Promise<void> {
  await act(async () => {
    press();
  });
}

/** The header's Edit title button, which the title's heading is the description of. */
function editTitleButton(): Promise<HTMLElement> {
  return screen.findByRole("button", { description: base.title, name: "Edit title" });
}

/** Opens the title's editor with a click on Edit title and writes `title` into it. */
async function editTitle(user: UserEvent, title: string): Promise<HTMLElement> {
  await user.click(await editTitleButton());
  const editor = await screen.findByRole("textbox", { name: "Issue title" });
  await user.clear(editor);
  await user.keyboard(title);
  return editor;
}

/** The editor closed on the saved `title`, and the reader's next key, `t`, edits no title: no
 *  text box takes it, the heading still reads `title` with Edit title drawn again over it, and
 *  the one write is the save's. */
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

// The reader's Enter saves the title and closes its editor: the editor's own `blur()` is the
// reader leaving it, so nothing reopens it once Edit title is drawn in its place, and the next key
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

// So does the reader's click on the page's text outside the editor: the press lands on no
// control, the engine moves the focus to the page, and the blur saves and closes the editor.
test("a click on the page's text saves the title and closes its editor, and the next key edits no title", async () => {
  const { patches, unmount, user } = header();
  try {
    const editor = await editTitle(user, "Renamed");
    const text = screen.getByText(PAGE_TEXT);
    await pressAsBrowser(() => {
      // The press goes out as a browser's, its events in one act that React commits after them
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

// An Enter that ends or moves an input method's composition commits the composed text into the
// editor and is not the reader's save, nor is an Escape that cancels the composition their
// discard: the editor stays open on what they wrote, with nothing saved, and the plain Enter after
// them saves it. user-event has no form for a composing key, so each is fired with `isComposing`.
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

    // The plain Enter goes out as a browser's, in one act that React commits after it
    // (`pressAsBrowser`): user-event commits inside each event it sends.
    await pressAsBrowser(() => fireEvent.keyDown(editor, { key: "Enter" }));
    await afterFrameAndTasks();
    await expectNextKeyEditsNoTitle(user, patches, "Renamed");
  } finally {
    unmount();
  }
});

// Safari sends the Escape that ends an input method's composition after the composition's end,
// unmarked - `isComposing` false - with keyCode 229 (WebKit bug 165004): that Escape cancels what
// the reader was composing and is the composition's, so it discards neither the message route nor
// the parent being typed, and each editor stays open on its draft. A plain Escape after it
// discards the draft and closes the editor.
test("an Escape that ends an IME composition in Safari, at keyCode 229, keeps the route's and the parent's editors open on their drafts", async () => {
  const { unmount, user } = header();
  try {
    // The route and the parent are rows of the header's Details, which the reader opens.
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

// Safari sends the Enter and the Escape that end an input method's composition in the title's
// editor the same way, unmarked with keyCode 229: that Enter saves nothing and that Escape
// discards nothing, and the editor stays open on what the reader wrote. The plain Enter after
// them saves it.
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

// The Enter that ends an input method's composition - of Japanese, Chinese or Korean - takes the
// word being composed, and the Escape that cancels one drops it: each is the input method's key
// and no key of the reader's, so the title's editor stays open with its draft and writes nothing.
// Chromium and Firefox mark such a key `isComposing`; Safari sends it after the composition's end,
// unmarked, with keyCode 229 (`inputMethodKey`). A plain key after it still ends the edit: Escape
// puts the issue's title back and writes nothing, and Enter writes the title, once.
test.each(
  (["Enter", "Escape"] as const).flatMap((key) =>
    COMPOSITION_MARKS.map(([mark, marked]) => [key, mark, marked] as const)
  )
)(
  "an %s that ends a composition in the title's editor, marked by %s, leaves the editor open with its draft and writes nothing, and a plain one ends the edit",
  async (key, _mark, marked) => {
    const client = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    const patchIssue = answerIssuePatches().mockImplementation(async (_key, input) =>
      patchAnswer(issue, input)
    );
    const view = renderHeader(client, <Header state={unpinnedState} />);
    try {
      // The title's editor opens from its Edit title button (`IssueHeader`'s title control).
      await view.user.click(view.q.getByRole("button", { name: "Edit title" }));
      const title = view.q.getByRole("textbox", { name: "Issue title" });
      await view.user.clear(title);
      await view.user.paste("Pin it from the header");
      pressInputMethodKey(title, key, marked);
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

// The title's control is a button named for what it does, with the title it edits as its
// description, so a screen reader reads "Edit title, button" and then the title. The heading
// keeps the title as its name.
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

// The heading is the title and no control: it takes no Tab stop, and it holds no handler of its
// own, so a press made on it, and not on the button laid over it, opens nothing.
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

// Edit title opens the editor on the button's own activation: a click, Enter or Space. The editor
// takes the focus, and Escape closes it and draws the heading and Edit title again.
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

// Edit title opens the editor when the reader activates it, not when it takes the focus: an
// editor opening on focus changes the page on focus (WCAG 2.2, 3.2.1 On Focus), and a focus can
// come to the button with no act of the reader's.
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

// A closed issue's title edits nothing: it is the heading alone, with no Edit title button, no
// Tab stop and nothing that a press on it opens.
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

/** The issue the pin's header draws: unclaimed, at the root of its project, with no document. */
const issue: IssueDetails = {
  ...details,
  assignee: "alice",
  primary_artifact_id: "",
  title: "Pin the issue from its header",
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
  const restoreReads = mockHeaderReads();
  const projects = spyOn(api, "listProjects").mockResolvedValue([]);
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
      getMyState.mockRestore();
      projects.mockRestore();
      putIssueState.mockRestore();
      restoreReads();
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

/** The planner, the one agent subscribed to the issue in the rows below. */
const planner: Subscriber = {
  last_seen: 1,
  live: false,
  removable: true,
  session_id: "0123456789abcdef",
  title: "Planner",
  topics: [],
};

/** Opens the header's Subscribers in Details with `user`'s pointer, and answers its Unsubscribe. */
async function openSubscribers(user: UserEvent): Promise<HTMLElement> {
  const details = screen.getByRole("button", { name: "Details" });
  if (details.getAttribute("aria-expanded") === "false") await user.click(details);
  await user.click(await screen.findByRole("button", { name: "Subscribers: 1" }));
  return screen.getByRole("button", { name: "Unsubscribe" });
}

// An Unsubscribe the reader stopped may have been made, so the header reads the agents again at
// that ending as it does at a landing, and the press stays the reader's through that read: the
// read that draws the planner gone takes Unsubscribe away, and the focus goes on, as after a
// landing, with no later read of anyone else's needed.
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
      within(view.q.getByRole("dialog", { name: "Unsubscribe" }))
        .getByRole("button", { name: "Confirm" })
        .focus()
    );
    await user.keyboard("{Enter}");
    expect(unsubscribe).toHaveBeenCalled();
    expect(document.activeElement).toBe(opener);
    await tick(SEND_DEADLINE_MS + 1_000);
    view.subscribers.mockResolvedValue([]);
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

// The unsubscribe's Retry goes at its press, and the shared hand-off walks the focus back onto
// Unsubscribe, held while the write it sent again is out. The read its landing starts draws the
// planner gone and takes Unsubscribe away too: the press follows its walk-back landing and hands
// the focus on again from there, not to the page's body.
test("the unsubscribe's Retry, walked back onto Unsubscribe, hands the focus on when its landing's read takes Unsubscribe away", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const saved = Promise.withResolvers<void>();
  const read = Promise.withResolvers<Subscriber[]>();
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
    const dialog = within(await view.q.findByRole("dialog", { name: "Unsubscribe" }));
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
    await act(async () => read.resolve([]));
    await afterFrameAndTasks();
    expect(opener).not.toBeInTheDocument();
    expect(
      document.activeElement === view.q.queryByRole("link", { name: "Add one in Settings" }),
      `Focus was ${document.activeElement?.tagName}`
    ).toBe(true);
  } finally {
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

// The choice's status change lands with no answer to give (Dispatch answers its key
// `KEY_COMMITTED`), so nothing names the issue it changed: the issue is read again, and that read,
// which draws the issue done, takes Close issue away. The press stays the reader's through that
// read, so the focus goes on as after a landing with an answer, not to the page's body.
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
    const dialog = within(await view.q.findByRole("dialog", { name: "Move CORE-1 to Done?" }));
    const choice = dialog.getByRole("button", { name: "Move them with it" });
    await waitFor(() => expect(choice).toBeEnabled());
    act(() => choice.focus());
    await view.user.keyboard("{Enter}");
    await waitFor(() => expect(choice).toHaveTextContent("Saving…"));
    await afterFrameAndTasks();
    drawn = { ...shown, closed_at: issue.updated_at, last_seq: 2, status: "done" };
    await act(async () =>
      saved.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "already made" }))
    );
    // The read the landing starts answers a moment later, past a frame and a task.
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    await act(async () => reread.resolve());
    await afterFrameAndTasks();
    expect(view.q.queryByRole("dialog")).not.toBeInTheDocument();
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

/** The issue's spec, awaiting approval, or approved, as the header's steps draw it. */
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

// Approve in the header's steps (`ApprovalSteps`, as `IssueHeader` draws them), its review landed
// past the write deadline: the read the landing starts, which draws the spec approved and takes
// Approve away, is part of the write, so the press stays the reader's through it, however late,
// and the focus goes on rather than to the page's body.
test("Approve in the header's steps, landed past the write deadline, hands the focus on when its read takes Approve away", async () => {
  jest.useFakeTimers();
  const client = signedInClient();
  let state: "approved" | "awaiting" = "awaiting";
  const reread = Promise.withResolvers<void>();
  const review = Promise.withResolvers<unknown>();
  const reviews = answerRoute("POST", "/api/v1/artifacts/*/reviews").mockImplementation(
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
          <ApprovalSteps entries={data} primaryArtifactId="artifact-spec" />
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

test("the Status select keeps the focus while the status write runs", async () => {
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

    // Held, the trigger opens no list, so a second pick cannot be made.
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

/** What holds the keyboard focus, as a string a failed row prints whole: the page's body, or the
 *  focused element's tag and its accessible name, its words where it carries no `aria-label`. */
function focusedControl(): string {
  const active = document.activeElement;
  if (active === null || active === document.body) return "the body";
  const name = active.getAttribute("aria-label") ?? active.textContent?.trim();
  return `${active.tagName.toLowerCase()} ${name}`;
}

/** `details` claimed by a person, so the header draws the claim with Release beside it. */
const claimedDetails: IssueDetails = {
  ...details,
  claim: { actor: { id: "alice", kind: "user" }, at: "2026-09-24T06:00:00Z" },
};

// Release is held, not disabled, while its release is out: the pressed Release keeps the focus,
// where a disabled one dropped it onto the page's body (Chromium's, which the row emulates).
// Once the release lands the claim goes, and Release with it, and the header draws no Claim
// control in their place, so the Attention group's hand-off sends the focus on: the group then
// holds no control, and the walk over the main content lands on the control now at Release's
// place there, the labels' control, "Edit labels".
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

// A reader typing Chinese, Japanese or Korean drops a candidate with Escape: that Escape is the
// input method's, marked `isComposing`, or sent unmarked with keyCode 229 after the composition's
// end, as Safari sends it (WebKit bug 165004). In the route's and the parent's boxes, which
// Details holds (`HeaderDetails`), it drops nothing and closes nothing; a plain Escape after it
// drops the draft and closes the box. The title's box takes the same keys in the rows above.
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

// Save route and Save parent close their editor with their own press, which takes the form away
// with the focus inside it, and the close draws the control that opens the editor again in its
// place: the focus goes to that control, not to the page's body, by a click on Save or by Enter
// in the editor's field, which submits the form. It stays there while the save is out and once
// its answer is drawn.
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
      // The route and the parent are rows of the header's Details, which the reader opens.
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
