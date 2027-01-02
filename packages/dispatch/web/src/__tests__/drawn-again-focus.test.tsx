import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: one `fireEvent.change` puts the reader's words in the box; user-event's own typing and paste let this shell's background reads land outside the harness's act, and the row needs the words, not the keystrokes. Every press of these rows is user-event's.
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { Suspense, useRef } from "react";
import { MemoryRouter, type NavigateFunction, useNavigate } from "react-router-dom";

import { api } from "../api/client";
import { AuthGate, DASHBOARD_ROUTES } from "../app";
import { rowIdOf } from "../features/conversation-tree/assemble";
import { ROW_ATTRIBUTE } from "../features/conversation-tree/row-name";
import { IDS, samplePage } from "../features/conversation-tree/tree-fixtures";
import { PageDrawings } from "../features/issue-page/drawing";
import commentThreads from "../features/issue-threads/fixtures/comments-in.json";
import { issue } from "../features/margin/margin-fixture";
import { treeRowPath } from "../features/refs/page-routes";
import { focusPageMain } from "../features/shell/roving";
import { ROUTES } from "../route-data";
import { preloadableLazy, ROUTE_LOADERS } from "../route-loaders";
import { afterFrameAndTasks, holdFrames } from "./frames";
import { answerIssuePageReads } from "./issue-page-reads";
import { answerRequests } from "./network";
import "../features/issue-page/IssuePage";
import "../features/conversation-tree/ConversationTreeTab";
import "../features/issue-page/NewIssueFrame";
import "../features/issue-threads/ThreadsTab";
import "../features/margin/Margin";

/**
 * The shell hides a page under its one Suspense fallback while a route's code loads (`app.tsx`)
 * and draws the same tree again where the reader comes back to it, so the page is never mounted
 * again and the browser has dropped the focus of what it held
 * (`features/issue-page/drawing.tsx`).
 */
const CONVERSATION = `/issues/${issue.key}/conversation?conversation=tree&issue_page=new`;
const THREADS = `/issues/${issue.key}/threads?conversation=tree&issue_page=new`;
const atRow = (id: string) => `${treeRowPath(issue.key, id)}&issue_page=new`;
const REPLY = rowIdOf("comment", IDS.reply2);
const POST = rowIdOf("comment", IDS.post);
const CONSTRAINT = rowIdOf("constraint", IDS.constraint);
const REQUIREMENT = rowIdOf("requirement", IDS.r2);
const thread = commentThreads.threads[0];
if (thread === undefined) throw new Error("the fixture holds no comment thread");
const comment = { ...thread.comment, issue_key: issue.key };
const DRAFT = "A draft of mine.";

const steer: { navigate?: NavigateFunction } = {};
function Steer(): null {
  steer.navigate = useNavigate();
  return null;
}

const undo: (() => void | Promise<void>)[] = [];

/** Gives the Threads tab the width that draws its list and its pane side by side. */
function wideThreads(): void {
  const width = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientWidth");
  if (width === undefined) throw new Error("no clientWidth to stand in for");
  Object.defineProperty(HTMLElement.prototype, "clientWidth", {
    configurable: true,
    get(this: HTMLElement) {
      return this.hasAttribute("data-issue-threads") ? 1_440 : width.get?.call(this);
    },
  });
  undo.push(() => {
    Object.defineProperty(HTMLElement.prototype, "clientWidth", width);
  });
}

afterEach(async () => {
  for (const step of undo.splice(0).reverse()) await act(async () => step());
  cleanup();
});

/** The shell at `at`, with the code of the Agents page held back: a move to it leaves this page
 *  hidden under the shell's fallback. */
function shellAt(at: string): void {
  const entry = ROUTES.find(({ id }) => id === "agents");
  const destination = DASHBOARD_ROUTES.find(({ path }) => path === entry?.paths[0]);
  if (entry === undefined || destination === undefined) throw new Error("no Agents page to hold");
  const code = Promise.withResolvers<void>();
  const held = code.promise.then(ROUTE_LOADERS.agents);
  const { component: HeldPage } = preloadableLazy(() => held);
  const { element } = destination;
  destination.element = <HeldPage route={entry} />;
  undo.push(async () => {
    destination.element = element;
    code.resolve();
    await held;
  });
  const none = { before: null, remaining: 0, threads: [] };
  for (const spy of [
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
    spyOn(api, "getIssue").mockResolvedValue(issue),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] }),
    spyOn(api, "listComments").mockResolvedValue([]),
    spyOn(api, "listIssueMessages").mockResolvedValue([]),
    spyOn(api, "listSteps").mockResolvedValue({ issue: issue.key, tasks: [] }),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "listIssueAskThreads").mockResolvedValue([]),
    spyOn(api, "listMessageThreads").mockResolvedValue(none),
    spyOn(api, "listCommentThreads").mockResolvedValue({
      ...none,
      threads: [{ ...thread, comment }],
    }),
    spyOn(api, "getComment").mockResolvedValue({ comment, replies: [] }),
  ]) {
    undo.push(() => spy.mockRestore());
  }
  answerIssuePageReads((id) => issue.artifacts?.find((each) => each.id === id));
  answerRequests(
    http.get("/api/v1/issues/:key/asks", () => Response.json([])),
    http.get("/api/v2/issues/:key/tree", () => Response.json(samplePage()))
  );
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[at]}>
        <AuthGate />
        <Steer />
      </MemoryRouter>
    </QueryClientProvider>
  );
}

/** The reader's trip away and Back, with the page they go to still loading its code. */
async function awayAndBack(): Promise<void> {
  const page = document.querySelector("[data-issue-page]");
  const title = page?.querySelector("h1");
  await act(async () => steer.navigate?.("/agents"));
  expect(
    document.querySelector('main [aria-busy="true"]'),
    "the shell drew no fallback for the route whose code is held"
  ).not.toBeNull();
  await act(async () => steer.navigate?.(-1));
  expect(
    document.querySelector("[data-issue-page]"),
    "the shell drew another page rather than the one it hid"
  ).toBe(page);
  expect(page?.querySelector("h1"), "the shell drew another head over the page").toBe(title);
}

function focusedRow(): string | null {
  return document.activeElement?.getAttribute(ROW_ATTRIBUTE) ?? null;
}

function rowOf(id: string): Element | null {
  return document.querySelector(`[${ROW_ATTRIBUTE}="${id}"]`);
}

/** The row the tree opens on, once its own landing has nothing left to move. */
async function openedRow(): Promise<string> {
  const row = await waitFor(() => {
    const focused = focusedRow();
    expect(focused, "the page opened on no row").not.toBeNull();
    return focused as string;
  });
  await afterFrameAndTasks();
  return row;
}

test.each([
  ["with no row named", CONVERSATION],
  ["at a row", atRow(REPLY)],
])(
  "the page opened %s gives the focus back to its row when the shell draws it again",
  async (_, at) => {
    shellAt(at);
    const row = await openedRow();
    if (at !== CONVERSATION) expect(row).toBe(REPLY);

    await awayAndBack();
    await waitFor(() => expect(focusedRow(), "the focus went to no row").toBe(row));
  }
);

test.each(["a fold", "a zoom"] as const)(
  "Back keeps %s the reader made over the row the address names, and the next address opens its own row",
  async (hiddenBy) => {
    shellAt(atRow(REPLY));
    expect(await openedRow()).toBe(REPLY);

    const reader = userEvent.setup();
    await reader.keyboard("{ArrowLeft}");
    expect(focusedRow()).toBe(POST);
    await reader.keyboard(hiddenBy === "a fold" ? "{ArrowLeft}" : `${"{ArrowDown}".repeat(4)}.`);
    const left = hiddenBy === "a fold" ? POST : CONSTRAINT;
    await waitFor(() => expect(focusedRow()).toBe(left));
    expect(rowOf(REPLY), `${hiddenBy} left the addressed row drawn`).toBeNull();

    await awayAndBack();
    await waitFor(() => expect(focusedRow(), "Back moved the focus").toBe(left));
    expect(rowOf(REPLY), `Back undid ${hiddenBy}`).toBeNull();

    await act(async () => steer.navigate?.(atRow(REQUIREMENT)));
    await waitFor(() => expect(focusedRow(), "the next address opened no row").toBe(REQUIREMENT));
  }
);

test("a second visit to the row an address names takes that row again", async () => {
  shellAt(atRow(REPLY));
  expect(await openedRow()).toBe(REPLY);
  const row = rowOf(REPLY);

  await act(async () => steer.navigate?.(CONVERSATION));
  await act(async () => focusPageMain(screen.getByTestId("main-content")));
  expect(focusedRow()).toBeNull();
  await act(async () => steer.navigate?.(atRow(REPLY)));
  await waitFor(() => expect(focusedRow(), "the second visit took no row").toBe(REPLY));
  expect(rowOf(REPLY), "the second visit drew another row").toBe(row);
});

async function openReply(): Promise<HTMLTextAreaElement> {
  const reader = userEvent.setup();
  const row = await waitFor(() => {
    const drawn = document.querySelector("[data-issue-threads-list] [data-inbox-row]");
    expect(drawn, "the list drew no thread").not.toBeNull();
    return drawn as Element;
  });
  await reader.click(row);
  await reader.click(await screen.findByRole("textbox", { name: "Reply" }));
  return openedBox("Reply");
}

async function openNewThread(): Promise<HTMLTextAreaElement> {
  await userEvent.setup().click(await screen.findByRole("button", { name: "New thread" }));
  return openedBox("Comment");
}

async function openedBox(name: string): Promise<HTMLTextAreaElement> {
  const box = await screen.findByRole<HTMLTextAreaElement>("textbox", { name });
  await waitFor(() => expect(document.activeElement, "the box took no focus").toBe(box));
  return box;
}

const tabsControl = () => within(screen.getByTestId("issue-tabs")).getByRole("button");

test.each(["a new thread's box", "a thread's reply box"] as const)(
  "%s keeps its words and takes the focus again when the shell draws it again",
  async (which) => {
    wideThreads();
    const fresh = which === "a new thread's box";
    shellAt(THREADS);
    const box = fresh ? await openNewThread() : await openReply();
    await act(async () => fireEvent.change(box, { target: { value: DRAFT } }));

    await awayAndBack();
    await waitFor(() => expect(document.activeElement, "the box took no focus").toBe(box));
    expect(box.value, "the box drawn again lost the reader's words").toBe(DRAFT);
  }
);

test("a control the reader moved to keeps the focus when the shell draws the page again", async () => {
  wideThreads();
  shellAt(THREADS);
  await openNewThread();
  const tabs = tabsControl();
  await act(async () => tabs.focus());

  await awayAndBack();
  await waitFor(() => expect(document.activeElement).toBe(tabs));
});

test("a reader who moves to a control cancels the pending return of the focus", async () => {
  wideThreads();
  shellAt(THREADS);
  const box = await openNewThread();
  const tabs = tabsControl();

  const runFrames = holdFrames();
  undo.push(runFrames);
  await awayAndBack();
  expect(document.activeElement, "the focus came back before its frame").not.toBe(box);

  await act(async () => tabs.focus());
  await runFrames();
  expect(
    document.activeElement,
    "the pending return took the focus from the control the reader moved to"
  ).toBe(tabs);
});

test("a surviving control keeps the focus while the addressed row is folded", async () => {
  const hold = Promise.withResolvers<void>();
  let hidden = false;

  function Hold(): null {
    if (hidden) throw hold.promise;
    return null;
  }

  function Page() {
    const main = useRef<HTMLElement>(null);
    const drawerDeparture = useRef<HTMLButtonElement>(null);
    const navigationTrigger = useRef<HTMLButtonElement>(null);
    return (
      <main ref={main}>
        <Suspense fallback={<p>Route loading</p>}>
          <PageDrawings
            drawerDeparture={drawerDeparture}
            navigationTrigger={navigationTrigger}
            page={main}
          >
            <Hold />
            <div data-address-reveal="folded-reply" role="tree">
              <div data-node-id="comment-1" data-node-row="" role="treeitem" tabIndex={-1}>
                <button type="button">Let close</button>
              </div>
            </div>
          </PageDrawings>
        </Suspense>
      </main>
    );
  }

  const view = render(<Page />);
  try {
    const control = view.getByRole("button", { name: "Let close" });
    act(() => control.focus());
    expect(document.activeElement).toBe(control);
    await act(async () => {
      hidden = true;
      view.rerender(<Page />);
    });
    expect(view.getByText("Route loading")).not.toBeNull();
    expect(control.isConnected).toBe(true);
    act(() => control.blur());
    expect(document.activeElement).toBe(document.body);

    await act(async () => {
      hidden = false;
      hold.resolve();
      view.rerender(<Page />);
    });
    expect(view.queryByText("Route loading")).toBeNull();
    expect(view.getByRole("button", { name: "Let close" })).toBe(control);
    await waitFor(() =>
      expect(document.activeElement, "the outline took focus from the surviving control").toBe(
        control
      )
    );
  } finally {
    hold.resolve();
    view.unmount();
  }
});
