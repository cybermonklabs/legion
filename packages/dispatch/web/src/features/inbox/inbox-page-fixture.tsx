/**
 * What `Inbox.test.tsx` and `Inbox.reading-view.test.tsx` both render and read the Inbox page
 * with: the page under a history the test chooses, the rows it lists, the address it writes, and
 * a window width the test can move while it is mounted.
 */
import { afterEach, beforeEach, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { type ComponentProps, type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import type { Commits } from "../../__tests__/commits";
import { api } from "../../api/client";
import type { InboxRow, Issue, MyRepliesResponse, MyReplyRow } from "../../api/types";
import { useHistoryEntry, usePageAddress } from "../../lib/page-address";
import { DocumentRuntime, type DocumentRuntimeValue } from "../doc/runtime";
import { MarginProvider } from "../margin/margin-context";
import { KeymapProvider } from "../shell/KeymapProvider";
import { DIALOG_SCOPE } from "../shell/keymap";
import {
  INBOX_PHONE_VIEWPORT_QUERY,
  INBOX_SPLIT_WIDTH,
  INBOX_TIGHT_HEAD_QUERY,
} from "../shell/useDialog";
import { Inbox } from "./Inbox";
import { cardIssue, issueAsk, mockCommentThreadReads } from "./inbox-fixture";
import { type InboxRoute, parseInboxSearch } from "./inbox-route";

/** Opens the selection bar's More selection actions, where the phone layout's bar keeps the
 *  actions its line has no room for, and answers where they are drawn. */
export async function openSelectionActions(user: UserEvent) {
  await user.click(screen.getByRole("button", { name: "More selection actions" }));
  return within(screen.getByRole("dialog", { name: "More selection actions" }));
}

/** Where the selection bar's action `name` is drawn: in the bar's own line where the bar draws it
 *  there, else in its More selection actions, which this opens. */
export async function selectionActions(user: UserEvent, name: string) {
  const inLine =
    screen.queryAllByRole("button", { name }).length > 0 ||
    screen.queryAllByLabelText(name).length > 0;
  return inLine ? screen : await openSelectionActions(user);
}

export function inboxIssue(
  id: string,
  key: string,
  question: string,
  overrides: Partial<InboxRow> = {}
): InboxRow {
  return issueAsk({
    id,
    issue: { assignee: "alice", key, title: `${key} title` },
    issue_key: key,
    question,
    ...overrides,
  });
}

/** The narrow `Issue` a PATCH answers with, for an inbox row's issue. */
export function narrowIssueOf(row: InboxRow, assignee: string | null): Issue {
  return {
    advances: [],
    advances_revision: 0,
    assignee,
    claim: null,
    components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
    closed_at: null,
    created_at: row.created_at,
    created_by: { id: "alice", kind: "user" },
    due_date: null,
    external_links: [],
    key: row.issue_key ?? "",
    labels: [],
    last_seq: 2,
    number: 3,
    parent: null,
    blocked_by: [],
    needs: [],
    plan_artifact_id: "artifact-plan",
    decisions_artifact_id: "",
    primary_artifact_id: "artifact-3",
    priority: null,
    priority_from: null,
    resolved_priority: null,
    project: "CORE",
    rank: "U",
    route: null,
    repo: null,
    resolved_repo: null,
    status: "todo",
    title: row.issue?.title ?? "",
    updated_at: row.created_at,
    verification_artifact_id: "artifact-verification",
  };
}

/** The address the Inbox is on, and a way back through the history it has written. */
export function RouteProbe() {
  const { pathname, search } = usePageAddress();
  const { back } = useHistoryEntry();
  return (
    <>
      <output data-testid="location">{`${pathname}${search}`}</output>
      <button onClick={back} type="button">
        History back
      </button>
    </>
  );
}

/** The address `RouteProbe` shows less the reading column's own pick (`item`): what a row about
 *  the list's narrowings reads, since from the split width the column writes the row it shows
 *  into the address beside them. */
export function filterAddress(): string {
  return (screen.getByTestId("location").textContent ?? "")
    .replace(/([?&])item=[^&]*(&|$)/, (_, before: string, after: string) =>
      after === "&" ? before : ""
    )
    .replace(/\?$/, "");
}

/** The page drawn only on the Inbox's own path, as the app's routes draw it: a Back that leaves
 *  for another page unmounts it. */
function OnlyOnInboxPath({ children }: { children: ReactNode }): ReactNode {
  const { pathname } = usePageAddress();
  return pathname === "/" ? children : null;
}

/** One entry of the history `renderInbox` starts from: a path, or a location with its state. */
type InitialEntry = NonNullable<ComponentProps<typeof MemoryRouter>["initialEntries"]>[number];

/** The short rows and open card as the Peek drawer mounts them (`InboxDrawer`): the host holds
 *  the filter, starts it from the test's address, and never writes it back to that address.
 *  Narrowing goes to the host and keys go to the dialog's scope. */
function DrawerHostedInbox(): ReactNode {
  const { search } = usePageAddress();
  const [filter, setFilter] = useState<InboxRoute>(() => parseInboxSearch(search));
  return (
    <Inbox filter={filter} keymapScope={DIALOG_SCOPE} onFilterChange={setFilter} pane={false} />
  );
}

/** `route` is the whole history when it is a list, the last entry being where the reader is:
 *  whether a filter change replaces its entry or pushes one is only visible from a history that
 *  has something underneath it. An entry may carry the state its history entry holds, as one the
 *  reader reloads onto does. `runtime` is for the tests whose reading column opens a
 *  document: that column mounts `ProofDocument`, which wants the document runtime and the
 *  margin the app shell gives it, and every other test's column shows a card and needs
 *  neither. `commits` records each commit of the Inbox; it has no one value a host passes, so
 *  each commit's `host` is null. `pane: false` mounts the Inbox as the Peek drawer does
 *  (`DrawerHostedInbox`): press a row to read its card in place among the short rows. The page
 *  reads one row at a time in a separate view at every width. `client` is the client the page draws
 *  over, for a row whose store already holds a write (`reloadWith`), and `beside` what the shell
 *  draws beside the Inbox, such as Pending changes (`PendingWritesIndicator`). `main` draws the
 *  Inbox inside the app's own `<main id="main-content" tabIndex={-1}>` (`app.tsx`), the element a
 *  pointer press on a spot of the page that takes no focus focuses, for a test whose press lands
 *  where it lands in the page; every other test draws no `main`. `routed` draws the page only
 *  on the Inbox's own path, as the app's routes do, for a test whose Back leaves for another
 *  page: there the reading column would otherwise go on writing its pick into the address. */
export function renderInbox(
  route: InitialEntry | readonly InitialEntry[] = "/",
  {
    beside,
    client,
    commits,
    main = false,
    pane = true,
    routed = false,
    runtime,
  }: {
    beside?: ReactNode;
    client?: QueryClient;
    commits?: Commits<null>;
    main?: boolean;
    pane?: boolean;
    routed?: boolean;
    runtime?: DocumentRuntimeValue;
  } = {}
) {
  const entries = Array.isArray(route) ? [...route] : [route as InitialEntry];
  const queryClient =
    client ??
    new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
  const drawn = pane ? <Inbox /> : <DrawerHostedInbox />;
  const page = routed ? <OnlyOnInboxPath>{drawn}</OnlyOnInboxPath> : drawn;
  const list = main ? (
    <main id="main-content" tabIndex={-1}>
      {page}
    </main>
  ) : (
    page
  );
  const inbox = (
    <KeymapProvider>
      <RouteProbe />
      {beside}
      {commits === undefined ? list : <commits.Recorded host={null}>{list}</commits.Recorded>}
    </KeymapProvider>
  );
  const view = render(
    <MemoryRouter initialEntries={entries} initialIndex={entries.length - 1}>
      <QueryClientProvider client={queryClient}>
        {runtime === undefined ? (
          inbox
        ) : (
          <DocumentRuntime.Provider value={runtime}>
            <MarginProvider>{inbox}</MarginProvider>
          </DocumentRuntime.Provider>
        )}
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { queryClient, unmount: view.unmount };
}

export function headings(): string[] {
  return screen.getAllByRole("heading", { level: 2 }).map((heading) => heading.textContent ?? "");
}

/** The rows' ask ids in DOM order: the order the reader sees. */
export function rowIds(): string[] {
  return [...document.querySelectorAll("[data-inbox-row]")].map(
    (row) => row.getAttribute("data-inbox-row") ?? ""
  );
}

/** An hour from now, as the server stores it: inside any snooze window the reader can pick. */
export function soon(hours = 3): string {
  return new Date(Date.now() + hours * 60 * 60 * 1000).toISOString();
}

/** happy-dom answers `matchMedia` from the dimensions of its window, and a resize sends `change`
 *  at once to each query list it moves, so a page still drawn redraws in its other layout: take
 *  the page away (`cleanup`) before the returned restore runs. */
export function setInboxViewport(size: { width: number; height?: number }): () => void {
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number; height?: number }): void };
    innerWidth: number;
  };
  const was = { height: window.innerHeight, width: window_.innerWidth };
  window_.happyDOM.setViewport(size);
  return () => window_.happyDOM.setViewport(was);
}

/** A window 2 px below the split width of 1024 px, inside the phone layout: where the Inbox page
 *  reads a row the reader opens in place of the list. */
export const PHONE_LAYOUT_WIDTH = INBOX_SPLIT_WIDTH - 2;

/** Draws every row of the calling file in the phone layout unless the row sets its own width:
 *  happy-dom's own window is 1024 px, the split width, where the page draws its reading column. */
export function inPhoneLayoutByDefault(): void {
  let restore: (() => void) | undefined;
  beforeEach(() => {
    restore = setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
  });
  // The page goes first: the window's move back would redraw it outside the row.
  afterEach(() => {
    cleanup();
    restore?.();
  });
}

/** Draws every row of the calling file beside the reading column at 1440 px unless the row sets
 *  its own width: the width main drew its column at, where the head stands 16 px over the columns.
 *  happy-dom's own 1024 px is the split width, whose tight head stands 8 px over them
 *  (`INBOX_TIGHT_HEAD_QUERY`). */
export function inColumnsByDefault(): void {
  let restore: (() => void) | undefined;
  beforeEach(() => {
    restore = widenToReadingPane();
  });
  afterEach(() => {
    cleanup();
    restore?.();
  });
}

/** Answers, for every row of the calling file, the issue and comment reads of the row the
 *  reading column picks by itself: at happy-dom's own 1024 px, the split width, the page draws
 *  the column, which selects the first row it can show and reads its issue. A row that reads
 *  either itself spies it again over these. */
export function columnPickReadsByDefault(): void {
  let reads: { mockRestore(): void }[] = [];
  beforeEach(() => {
    reads = [mockIssueReads(), mockCommentThreadReads([])];
  });
  afterEach(() => {
    for (const read of reads) read.mockRestore();
  });
}

/** The reading column is drawn from the split width, 1024 px. */
export function widenToReadingPane(): () => void {
  return setInboxViewport({ width: 1440 });
}

/** A width the test can move while the Inbox is mounted, which `widenToReadingPane` cannot:
 *  happy-dom answers `matchMedia` from its own window, but it delivers no `change` to a list
 *  made before `setViewport`, so a column already standing never hears the viewport narrow.
 *  This is the stub `__tests__/responsive-shell.test.tsx` installs - one object per query,
 *  answering `matches` for the query it was asked - with the one addition a move needs: it keeps
 *  the listeners `useMediaQuery` registers, so `setWidth` delivers the `change` a browser sends.
 *  The Inbox's phone layout query matches below the split width of 1024 px, and its tight-head
 *  query from there to 1279 px.
 */
export function movableReadingPaneWidth(width: number): {
  restore: () => void;
  setWidth: (next: number) => void;
} {
  const originalMatchMedia = window.matchMedia;
  const changeListeners = new Set<(event: Event) => void>();
  let now = width;
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: (type: string, listener: EventListenerOrEventListenerObject | null) => {
        if (type === "change" && typeof listener === "function") changeListeners.add(listener);
      },
      addListener: () => {},
      dispatchEvent: () => true,
      get matches() {
        return (
          (query === INBOX_PHONE_VIEWPORT_QUERY && now < INBOX_SPLIT_WIDTH) ||
          (query === INBOX_TIGHT_HEAD_QUERY && now >= INBOX_SPLIT_WIDTH && now < 1280)
        );
      },
      media: query,
      onchange: null,
      removeEventListener: (type: string, listener: EventListenerOrEventListenerObject | null) => {
        if (type === "change" && typeof listener === "function") changeListeners.delete(listener);
      },
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  return {
    restore: () => {
      window.matchMedia = originalMatchMedia;
    },
    setWidth: (next: number) => {
      now = next;
      for (const listener of changeListeners) listener(new Event("change"));
    },
  };
}

/** Every element of the render with role alert that says `words`. */
export function alertsSaying(words: string): HTMLElement[] {
  const alerts = screen.queryAllByRole("alert");
  return alerts.filter((alert) => alert.textContent?.includes(words) === true);
}

/** One Inbox row by its id, whether or not its card is open. */
export function shortRow(askId: string): HTMLElement {
  const row = document.querySelector<HTMLElement>(`[data-inbox-row="${askId}"]`);
  if (row === null) throw new Error(`${askId} row missing`);
  return row;
}

/** Presses a closed drawer row's time, not a link or checkbox within the row. */
export async function pressDrawerRow(
  user: UserEvent,
  id: string,
  scope: HTMLElement = document.body
): Promise<void> {
  const time = await waitFor(() => {
    const found = scope.querySelector(
      `[data-inbox-row="${CSS.escape(id)}"] [data-inbox-row-head] time`
    );
    if (found === null) throw new Error(`${id} short drawer row has no time`);
    return found;
  });
  await user.click(time);
}

/** The ask ids of the rows marked selected: exactly one, or the test has found a second. */
export function selectedIds(): string[] {
  return [...document.querySelectorAll('[data-inbox-selected="true"]')].map(
    (row) => row.getAttribute("data-inbox-row") ?? ""
  );
}

export function address(): string {
  return screen.getByTestId("location").textContent ?? "";
}

/** The issue read shared by the card head and the reading pane. */
export function mockIssueReads() {
  return spyOn(api, "getIssue").mockImplementation(async (key) => cardIssue(key));
}

/** Presses the card's Assign action, opening More first when the head is compact. */
export async function pressHeadAssign(user: UserEvent, pane: HTMLElement, issueKey: string) {
  const head = pane.querySelector<HTMLElement>("[data-ask-card-head]");
  if (head === null) throw new Error("The reading pane has no card head");
  const controls = within(head);
  const name = `Assign ${issueKey} to me`;
  const direct = controls.queryByRole("button", { name });
  if (direct !== null) {
    await user.click(direct);
    return;
  }
  await user.click(controls.getByRole("button", { name: /^More(?: for .+)?$/ }));
  await user.click(controls.getByRole("menuitem", { name }));
}

/** A read of the reader's threads as `GET /api/v1/me/replies` answers it. */
function threadsReadOf(rows: readonly MyReplyRow[]): MyRepliesResponse {
  return {
    as_of: "2026-10-12T02:00:00Z",
    limit: 0,
    offset: 0,
    rows: [...rows],
    total: rows.length,
  };
}

/** The Inbox's thread read for `state`, held until the test lands it. The page may see that
 *  read complete after the asks' read on a reload or a link. Every other replies read, including
 *  an owner's unread set, answers at once with nothing. */
export function holdThreadsRead(state: "inbox" | "dismissed" = "inbox"): {
  land: (rows: readonly MyReplyRow[]) => Promise<void>;
  refuse: (error: Error) => Promise<void>;
  nextRead: () => {
    requested: Promise<void>;
    land: (rows: readonly MyReplyRow[]) => Promise<void>;
  };
  restore: () => void;
} {
  let held = Promise.withResolvers<MyRepliesResponse>();
  let handled = held.promise.catch(() => undefined);
  let requested = Promise.withResolvers<void>();
  const read = spyOn(api, "listMyReplies").mockImplementation((page) => {
    if (page.state !== state) return Promise.resolve(threadsReadOf([]));
    requested.resolve();
    return held.promise;
  });
  return {
    land: async (rows) => {
      await act(async () => {
        held.resolve(threadsReadOf(rows));
        await held.promise;
      });
    },
    restore: () => read.mockRestore(),
    refuse: async (error) => {
      await act(async () => {
        held.reject(error);
        await handled;
      });
    },
    nextRead: () => {
      held = Promise.withResolvers<MyRepliesResponse>();
      handled = held.promise.catch(() => undefined);
      requested = Promise.withResolvers<void>();
      const response = held;
      return {
        requested: requested.promise,
        // Keep this response addressable after another read is armed, including after a cancel.
        land: async (rows) => {
          await act(async () => {
            response.resolve(threadsReadOf(rows));
            await response.promise;
          });
        },
      };
    },
  };
}

/** The mark of the row `id` names, as the list draws it now. */
export function markOf(id: string): HTMLElement {
  const mark = document.querySelector<HTMLElement>(
    `[data-inbox-row="${id}"] input[type="checkbox"]`
  );
  if (mark === null) throw new Error(`${id} mark missing`);
  return mark;
}

/** Who the filter's popover lists: `GET /users`, read on its first open. */
export function mockPeople() {
  return spyOn(api, "listUsers").mockResolvedValue([{ login: "alice" }, { login: "bob" }]);
}

/** Hands the question of the card under `scope` to `login`, from the card's split-button menu
 *  and the people picker it opens (`PeoplePicker`). */
export async function handOnFromMenu(
  user: UserEvent,
  scope: HTMLElement,
  login: string
): Promise<void> {
  await user.click(await within(scope).findByRole("button", { name: "More actions" }));
  await user.click(await screen.findByRole("menuitem", { name: /^Hand this question to/ }));
  const picker = await screen.findByRole("dialog", { name: "Hand this question to" });
  await user.click(await within(picker).findByRole("button", { name: new RegExp(`^${login}`) }));
}
