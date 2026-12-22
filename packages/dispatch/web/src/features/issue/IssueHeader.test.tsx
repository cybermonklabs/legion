import { beforeAll, expect, type Mock, spyOn, test } from "bun:test";
import { hashKey, QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the presses that end a title edit go inside one act, so React commits what they change after them as a browser does; user-event commits inside each event; and a key that ends an IME composition is marked as the input method's, which user-event has no form for
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { onFakeClock, settle, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import {
  COMPOSING,
  KEY_CODE_229,
  pressAsInputMethod,
  pressInputMethodKey,
} from "../../__tests__/input-method-keys";
import { openIssueDetails } from "../../__tests__/issue-details";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { answerWaitingReads } from "../../__tests__/waiting-reads";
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
import { HEADER_SCROLLS_QUERY } from "../issue-page/identity-block";
import { patchAnswer } from "../issue-page/issue-fixtures";
import { MarginProvider } from "../margin/margin-context";
import * as markdownEngine from "../refs/markdown-engine";
import { dueDateControlName } from "./DueDateControl";
import { mockHeaderReads } from "./header-fixture";
import { HeaderWithSidebar } from "./header-host-fixture";
import { CODE_GROUP_ID } from "./IssueSidebar";
import { stateForIssue } from "./pins";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await markdownEngine.warmMarkdownRenderer();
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
  return issue === undefined ? null : <HeaderWithSidebar isClosed={isClosed} issue={issue} />;
}

/** The header of `drawn`, `details` unless a row about another state of the issue hands it, in
 *  the main content, with the page's text after it, and the title writes it makes answered as
 *  Dispatch answers them. The issue is closed where `drawn` has closed (`closed_at`). */
function header(
  drawn: IssueDetails = details,
  address = "/"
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
  // The header reads the project list, the project's architecture sources and the issue's
  // subscribers at once; none of them is what these rows are about. The sidebar it draws into
  // the page's slot counts what waits on the reader from its own reads (`answerWaitingReads`),
  // and nothing waits in these rows.
  const restoreReads = mockHeaderReads();
  const waitingReads = answerWaitingReads(drawn);
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const patches = answerIssuePatches().mockImplementation(async (_key, input) => ({
    ...base,
    title: input.title ?? base.title,
    updated_at: "2026-09-24T07:00:00Z",
  }));
  const user = userEvent.setup();
  const view = render(
    <MemoryRouter initialEntries={[address]}>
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
      waitingReads();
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
    const view = renderHeader(client, <HeaderWithSidebar issue={issue} state={unpinnedState} />);
    try {
      // The title's editor opens from its Edit title button (`IssueHeader`'s title control).
      await view.user.click(view.q.getByRole("button", { name: "Edit title" }));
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

// The heading is the title and no control: it takes no Tab stop, and the keys and a voice
// reader reach the editor through Edit title alone. A press on the heading opens the editor,
// which is what a reader gets in a browser: on `main` the press landed on the button laid over
// the heading, and here on the heading's own handler, which the new page's title row draws the
// same way (`IssueTitleRow`). A click made on the heading in jsdom reaches no overlay, so the
// press is read here, where the heading answers it.
test("the title's heading takes no Tab stop, and a press on it opens the editor", async () => {
  const { unmount, user } = header();
  try {
    const heading = await screen.findByRole("heading", { level: 1, name: base.title });
    expect(heading).not.toHaveAttribute("tabindex");
    await user.click(heading);
    await afterFrameAndTasks();
    expect(await screen.findByRole("textbox", { name: "Issue title" })).toHaveFocus();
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

/** The header as the issue page draws it: given the viewer's state of the issue from the page's
 *  one read of that state (`useIssueDetail`). */
function PageHeader(): ReactNode {
  const userState = useQuery(userStateQuery());
  return <HeaderWithSidebar issue={issue} state={stateForIssue(userState.data, issue.key)} />;
}

/** `ui` on `client`, signed in as alice, with every read of the viewer's state (`getMyState`) and
 *  the pin's PUT (`pinSave`) held until the test answers it. The header's other reads find no
 *  project default repository, architecture source or subscriber. */
function renderHeader(client: QueryClient, ui: ReactNode) {
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const restoreReads = mockHeaderReads();
  const projects = spyOn(api, "listProjects").mockResolvedValue([]);
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  // The header counts what waits on the reader from its own reads (`answerWaitingReads`); these
  // rows are about the pin and the state, so nothing waits.
  const waitingReads = answerWaitingReads(issue);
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
      waitingReads();
    },
    user: userEvent.setup(),
  };
}

// The pin's answer went into the cache under a read of the viewer's state asked while the PUT was
// out, and that read's answer, of the state from before Dispatch took the pin, landed over it: the
// issue read as unpinned again wherever the state was next drawn. Nothing reads the state here,
// as when the reader has left the page, so the pin's settling does not read it again over that.
test("a read of the state asked while the header's pin is out does not put back the unpinned state its answer replaced", async () => {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = renderHeader(client, <HeaderWithSidebar issue={issue} state={unpinnedState} />);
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

/** Every control of the sidebar a reader can reach, in the order the sidebar draws them. */
function sidebarControls(): HTMLElement[] {
  const sidebar = document.querySelector("[data-issue-sidebar]");
  if (sidebar === null) throw new Error("the page drew no sidebar");
  return [...sidebar.querySelectorAll<HTMLElement>("a[href], button, input, select, textarea")];
}

// Release is held, not disabled, while its release is out: the pressed Release keeps the focus,
// where a disabled one dropped it onto the page's body (Chromium's, which the row emulates).
// Once the release lands the claim goes, and Release with it, and nothing is drawn in their
// place, so the hand-off sends the focus on to the control now at Release's place. The claim
// stands in the sidebar's People group now (the design's Part 2, 11.2), where `main` read it in
// the header's Attention group, so the hand-off is the sidebar's (`IssueSidebarGroups`).
test.each(["click", "Enter"] as const)(
  "Release pressed by %s keeps the focus while its release is out, and hands it to the control at its place once the claim has gone",
  async (press) => {
    const released = Promise.withResolvers<Issue>();
    const release = spyOn(api, "releaseIssueClaim").mockReturnValue(released.promise);
    const { unmount, user } = header(claimedDetails);
    const stopFocusFixup = emulateChromiumFocusFixup();
    const name = "Release the claim on CORE-1 so another agent can take the issue";
    try {
      const button = await screen.findByRole<HTMLButtonElement>("button", { name });
      // The control the hand-off is to land on: the one that takes Release's place once Release
      // and the claim beside it have gone.
      const controls = sidebarControls();
      const next = controls[controls.indexOf(button) + 1];
      if (next === undefined) throw new Error("the sidebar draws no control after Release");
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
      expect(document.activeElement, `the focus is on ${focusedControl()}`).toBe(next);
    } finally {
      stopFocusFixup();
      unmount();
      release.mockRestore();
    }
  }
);

// A reader typing Chinese, Japanese or Korean drops a candidate with Escape: that Escape is the
// input method's, marked `isComposing`, or sent unmarked with keyCode 229 after the composition's
// end, as Safari sends it (WebKit bug 165004). In the route's and the parent's boxes, which the
// page's sidebar holds (`openIssueDetails`), it drops nothing and closes nothing; a plain Escape
// after it drops the draft and closes the box. The title's box takes the same keys in the rows
// above.
test("an input method's Escape in the route's or the parent's box keeps the edit, and a plain Escape ends it", async () => {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = renderHeader(client, <HeaderWithSidebar issue={issue} state={unpinnedState} />);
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

// The sidebar holds the issue's due date in Where it sits, beside the children's progress, its
// box holding the day the issue is due. Dispatch refuses the due date of a closed issue as it
// refuses its repository (`ISSUE_CLOSED`), so a closed issue's box and clear control are
// disabled.
test("the sidebar draws Due date after All under it, and a closed issue's is disabled", async () => {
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
      <HeaderWithSidebar isClosed={isClosed} issue={dated} state={unpinnedState} />
    );
    try {
      const row = await waitFor(() => {
        const found = document.querySelector<HTMLElement>('[data-sidebar-row="Due date"]');
        if (found === null) throw new Error("the sidebar drew no Due date row");
        return found;
      });
      expect(
        row.previousElementSibling?.getAttribute("data-sidebar-row"),
        "Due date is not drawn directly after All under it"
      ).toBe("All under it");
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

// A status Dispatch does not know - one a newer server sends, or a free-text status an older one
// kept - reads as its own word, as `main`'s header read it (`statusText`): the status's tooltip
// read nothing for it.
test("a status Dispatch does not know reads as its own word on the header's status", async () => {
  const { unmount } = header({ ...details, status: "archived" });
  try {
    await screen.findByRole("heading", { level: 1, name: base.title });
    expect(document.querySelector("[data-header-status]")).toHaveAttribute("title", "archived");
  } finally {
    unmount();
  }
});

/** `HEADER_SCROLLS_QUERY` answered as a window of 760 px or less answers it, and every other
 *  query as happy-dom's own 1024 px window answers it. Answers what puts the window back. */
function narrowWindow(): () => void {
  const original = window.matchMedia;
  const narrow = {
    addEventListener: () => {},
    addListener: () => {},
    dispatchEvent: () => true,
    matches: true,
    media: HEADER_SCROLLS_QUERY,
    onchange: null,
    removeEventListener: () => {},
    removeListener: () => {},
  } as MediaQueryList;
  window.matchMedia = (query: string) =>
    query === HEADER_SCROLLS_QUERY ? narrow : original.call(window, query);
  return () => {
    window.matchMedia = original;
  };
}

test.each(["the Dashboard chunk", "the Markdown engine", "a Markdown paint"] as const)(
  "after the body, Review waits for %s beyond a quiet window",
  async (waitingFor) => {
    const widen = narrowWindow();
    const panel = document.createElement("div");
    panel.id = "issue-dashboard-panel";
    const engine = Promise.withResolvers<void>();
    const warm =
      waitingFor === "the Markdown engine"
        ? spyOn(markdownEngine, "warmMarkdownRenderer").mockReturnValue(engine.promise)
        : undefined;
    if (waitingFor !== "the Dashboard chunk") {
      const body = panel.appendChild(document.createElement("div"));
      if (waitingFor === "a Markdown paint") body.setAttribute("data-markdown-pending", "true");
    }
    document.body.append(panel);
    try {
      await onFakeClock(async () => {
        const view = header(details);
        try {
          await act(settle);
          await tick(600, 50);
          const review = screen.getByTestId("issue-review");
          expect(review.querySelector("[data-approval-loading]")).not.toBeNull();
          await act(async () => {
            panel.replaceChildren(document.createElement("p"));
            engine.resolve();
          });
          await tick(250, 50);
          expect(review.querySelector("[data-approval-loading]")).toBeNull();
          expect(within(review).getByText("Not requested")).toBeTruthy();
        } finally {
          view.unmount();
        }
      });
    } finally {
      panel.remove();
      warm?.mockRestore();
      widen();
    }
  }
);

/** Places the document on either side of the real sidebar in DOM order. CSS can draw the
 *  sidebar after the document in either order, so readiness must not depend on that order. */
async function placePendingDocument(
  body: HTMLElement,
  order: "before" | "after"
): Promise<HTMLElement> {
  const review = await screen.findByTestId("issue-review");
  const sidebar = review.closest("[data-issue-sidebar]");
  if (sidebar === null) throw new Error("Review is drawn outside the issue's sidebar");
  if (order === "before") document.body.prepend(body);
  else document.body.append(body);
  expect(
    (body.compareDocumentPosition(sidebar) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0,
    `the document is not ${order} the sidebar in DOM order`
  ).toBe(order === "before");
  return review;
}

test.each([
  ["drawn", "before"],
  ["drawn", "after"],
  ["failed", "before"],
  ["failed", "after"],
  ["hidden", "before"],
  ["hidden", "after"],
] as const)(
  "after the body, Review waits for every visible editor until the last is %s with the document %s the sidebar in DOM order",
  async (ending, order) => {
    const widen = narrowWindow();
    const body = document.createElement("section");
    // Both articles are still empty: the editor has not constructed its first block or taken
    // its minimum height. A zero-height article must not be mistaken for a hidden editor.
    const editors = [document.createElement("article"), document.createElement("article")] as const;
    for (const editor of editors) editor.setAttribute("data-document-pending", "true");
    body.append(...editors);
    document.body.append(body);
    try {
      await onFakeClock(async () => {
        const view = header(details);
        try {
          await act(settle);
          const review = await placePendingDocument(body, order);
          await tick(600, 50);
          expect(review.querySelector("[data-approval-loading]")).not.toBeNull();
          expect(within(review).queryByText("Not requested")).toBeNull();
          const [first, last] = editors;
          await act(async () => {
            first.textContent = "The live document";
            first.removeAttribute("data-document-pending");
            first.setAttribute("data-document-drawn", "true");
          });
          await tick(250, 50);
          expect(review.querySelector("[data-approval-loading]")).not.toBeNull();
          expect(within(review).queryByText("Not requested")).toBeNull();
          await act(async () => {
            if (ending === "hidden") {
              last.hidden = true;
            } else {
              last.removeAttribute("data-document-pending");
              if (ending === "drawn") {
                last.textContent = "The historical document";
                last.setAttribute("data-document-drawn", "true");
              } else {
                last.textContent = "This version could not be rendered.";
                last.setAttribute("role", "alert");
              }
            }
          });
          await tick(250, 50);
          expect(review.querySelector("[data-approval-loading]")).toBeNull();
          expect(within(review).getByText("Not requested")).toBeTruthy();
        } finally {
          view.unmount();
        }
      });
    } finally {
      body.remove();
      widen();
    }
  }
);

test.each([
  ["hidden", "before"],
  ["hidden", "after"],
  ["display", "before"],
  ["display", "after"],
  ["visibility", "before"],
  ["visibility", "after"],
] as const)(
  "after the body, Review ignores a pending editor under an ancestor hidden by %s with the document %s the sidebar in DOM order",
  async (hiding, order) => {
    const widen = narrowWindow();
    const body = document.createElement("section");
    const editor = body.appendChild(document.createElement("article"));
    editor.setAttribute("data-document-pending", "true");
    if (hiding === "hidden") body.hidden = true;
    else if (hiding === "display") body.style.display = "none";
    else body.style.visibility = "hidden";
    document.body.append(body);
    try {
      await onFakeClock(async () => {
        const view = header(details);
        try {
          await act(settle);
          const review = await placePendingDocument(body, order);
          await tick(600, 50);
          expect(review.querySelector("[data-approval-loading]")).toBeNull();
          expect(within(review).getByText("Not requested")).toBeTruthy();
        } finally {
          view.unmount();
        }
      });
    } finally {
      body.remove();
      widen();
    }
  }
);

// At 760 px and below the pull request stands under the title and nowhere else (the design's
// 11.1, "Order"). The header mounted a second copy in the state line, hidden by its class, which
// read the pull request's state and checks a second time; and on an issue with no pull request
// it drew an empty item under the title, which the column's 12 px gap stood beside.
test("at 760 px and below the header draws its pull request once, under the title, and no empty item without one", async () => {
  const widen = narrowWindow();
  const githubRest = spyOn(api, "githubRest").mockImplementation(
    async () =>
      new Response(JSON.stringify({ state: "open", title: "Ship the widgets" }), {
        headers: { "Content-Type": "application/json" },
      })
  );
  try {
    const bare = header(details);
    try {
      const state = await screen.findByTestId("issue-state");
      const column = state.parentElement;
      if (column === null) throw new Error("the header's state line stands in no column");
      expect(
        [...column.children].filter((item) => item.childNodes.length === 0).length,
        "the column under the title holds an empty item"
      ).toBe(0);
      expect(document.querySelector("[data-header-pull-request]")).toBeNull();
      expect(
        within(screen.getByRole("complementary", { name: "Issue properties" }))
          .getByText("Pull requests")
          .closest("[data-sidebar-row]")?.textContent
      ).toContain("None");
    } finally {
      bare.unmount();
    }
    const linked = header({
      ...details,
      external_links: [{ kind: "url", url: "https://github.com/acme/widgets/pull/7" }],
    });
    try {
      const state = await screen.findByTestId("issue-state");
      await waitFor(() =>
        expect(document.querySelectorAll("[data-header-pull-request]")).toHaveLength(1)
      );
      const pull = document.querySelector("[data-header-pull-request]");
      expect(state.contains(pull), "the pull request stands in the state line").toBe(false);
      expect(
        document.querySelectorAll('a[href="https://github.com/acme/widgets/pull/7"]')
      ).toHaveLength(2);
      expect(document.querySelector('[data-sidebar-row="Pull requests"]')?.textContent).toContain(
        "Ship the widgets"
      );
    } finally {
      linked.unmount();
    }
  } finally {
    githubRest.mockRestore();
    widen();
  }
});

test.each([
  ["the attributed pull request", 7, [7, 12, 3], 7],
  ["the highest-numbered link", undefined, [7, 12, 3], 12],
  ["an attributed pull request with no stored link", 5, [7, 12, 3], 5],
  ["the only linked pull request", undefined, [7], 7],
] as const)(
  "the header draws %s and Code keeps every linked pull request",
  async (_name, attributed, linked, primary) => {
    const url = (number: number) => `https://github.com/acme/widgets/pull/${number}`;
    const githubRest = spyOn(api, "githubRest").mockImplementation(async (path) => {
      const number = path.match(/\/pulls\/(\d+)$/)?.[1];
      return new Response(JSON.stringify({ state: "open", title: `Live pull ${number}` }), {
        headers: { "Content-Type": "application/json" },
      });
    });
    const view = header({
      ...details,
      external_links: [
        ...linked.map((number) => ({ kind: "url", url: url(number) })),
        { kind: "url", url: "https://example.com/design" },
      ],
      pull_request:
        attributed === undefined
          ? undefined
          : { number: attributed, repo: "acme/widgets", state: "open", url: url(attributed) },
    });
    try {
      const head = screen.getByTestId("issue-header");
      const sidebar = screen.getByRole("complementary", { name: "Issue properties" });
      // The nested number span can separate the repository and number in the accessible name.
      const primaryLink = await within(head).findByRole("link", {
        name: new RegExp(`acme/widgets\\s*#${primary}\\s+Live pull ${primary}\\b`),
      });
      expect(primaryLink.getAttribute("href")).toBe(url(primary));
      expect(within(primaryLink).getByText(`Live pull ${primary}`, { exact: true })).toBeVisible();
      // The link is words of the head's line; its state is a chip beside it, not inside it.
      const pullLine = primaryLink.parentElement;
      if (pullLine === null) throw new Error("the pull request link has no line");
      expect(within(pullLine).getByText("open", { exact: true })).toBeVisible();
      const others = linked.filter((number) => number !== primary);
      for (const number of new Set([primary, ...linked])) {
        const links = document.querySelectorAll(`a[href="${url(number)}"]`);
        expect(
          links,
          `pull ${number} is drawn in the header and the complete Code list`
        ).toHaveLength(number === primary && linked.some((value) => value === number) ? 2 : 1);
        expect([...links].some((link) => head.contains(link))).toBe(number === primary);
        expect([...links].some((link) => sidebar.contains(link))).toBe(
          linked.some((value) => value === number)
        );
      }
      expect(
        within(sidebar).getByRole("link", { name: "https://example.com/design" })
      ).toBeTruthy();
      const more = within(head).queryByRole("link", { name: `+${others.length} more` });
      if (others.length === 0) {
        expect(more).toBeNull();
      } else {
        expect(more?.getAttribute("href")).toBe(`#${CODE_GROUP_ID}`);
      }
      for (const number of linked) {
        await within(sidebar).findByRole("link", {
          name: new RegExp(`acme/widgets\\s*#${number}\\s+Live pull ${number}\\b`),
        });
      }
    } finally {
      view.unmount();
      githubRest.mockRestore();
    }
  }
);

test("the legacy collaborators address leaves the sidebar list closed until its control is pressed", async () => {
  const read = spyOn(api, "getIssueCollaborators").mockResolvedValue({
    agents: [],
    issue_key: details.key,
    legion_registry: "ok",
    people: [{ kind: "user", last_at: details.created_at, login: "morgan", reasons: ["posted"] }],
  });
  const view = header(details, `/issues/${details.key}/collaborators`);
  try {
    const sidebar = screen.getByRole("complementary", { name: "Issue properties" });
    const control = within(sidebar).getByRole("button", { name: "Count them" });
    await afterFrameAndTasks();
    expect(read).not.toHaveBeenCalled();
    expect(within(sidebar).queryByRole("region", { name: "Collaborators" })).toBeNull();
    await view.user.click(control);
    const list = await within(sidebar).findByRole("region", { name: "Collaborators" });
    expect(within(list).getByText("morgan")).toBeTruthy();
    expect(control.getAttribute("aria-label")).toBe("Collaborators 1");
    expect(control.getAttribute("aria-expanded")).toBe("true");
    expect(document.activeElement).toBe(control);
    await view.user.click(control);
    expect(within(sidebar).queryByRole("region", { name: "Collaborators" })).toBeNull();
    expect(control.getAttribute("aria-expanded")).toBe("false");
  } finally {
    view.unmount();
    read.mockRestore();
  }
});
