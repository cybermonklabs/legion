/**
 * What `Inbox.test.tsx` and `Inbox.reading-view.test.tsx` both render and read the Inbox page
 * with: the page under a history the test chooses, the rows it lists, the address it writes, and
 * a window width the test can move while it is mounted.
 */
import { spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { type ComponentProps, type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import type { Commits } from "../../__tests__/commits";
import { api } from "../../api/client";
import { inboxKey, inboxQuery } from "../../api/queries";
import type { InboxRow, Issue, IssueDetails, MyRepliesResponse, MyReplyRow } from "../../api/types";
import { useHistoryEntry, usePageAddress } from "../../lib/page-address";
import { DocumentRuntime, type DocumentRuntimeValue } from "../doc/runtime";
import { MarginProvider } from "../margin/margin-context";
import { KeymapProvider } from "../shell/KeymapProvider";
import { DIALOG_SCOPE } from "../shell/keymap";
import { READING_PANE_QUERY } from "../shell/useDialog";
import { Inbox } from "./Inbox";
import { issueAsk } from "./inbox-fixture";
import { type InboxRoute, parseInboxSearch } from "./inbox-route";
import { INBOX_WAITING_ON_ANYONE, INBOX_WAITING_ON_ME } from "./one-read";

/**
 * Puts `asks` in `client` as the asks an earlier read of the Inbox left, for the reader's own list
 * and for every open ask (`waiting_on` `me` and `anyone`), and keeps them until a row invalidates
 * them: no mount reads them again. The Inbox draws them at once, and its first read of the
 * threads goes out alone. A cold load reads the asks and the threads in one request
 * (`readMyInbox`), so this is how the page stands with its asks drawn and its first thread read
 * out or refused: Done reads the asks and not the threads, so a reader who opened Done and then
 * the Inbox list stands here.
 */
export function seedAsksReadBefore(client: QueryClient, asks: readonly InboxRow[]): void {
  client.setQueryDefaults(inboxKey, { staleTime: Number.POSITIVE_INFINITY });
  for (const waitingOn of [INBOX_WAITING_ON_ME, INBOX_WAITING_ON_ANYONE]) {
    client.setQueryData(inboxQuery(waitingOn).queryKey, [...asks]);
  }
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

/** One entry of the history `renderInbox` starts from: a path, or a location with its state. */
type InitialEntry = NonNullable<ComponentProps<typeof MemoryRouter>["initialEntries"]>[number];

/** The list of cards as the Peek drawer mounts it (`InboxDrawer`): a filter the host holds
 *  itself, starting from the address the test opens on and never written back to it, every
 *  narrowing reported to that host, and the keys on the dialog's scope. */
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
 *  each commit's `host` is null. `pane: false` is the list of cards, mounted as the Peek drawer
 *  mounts it (`DrawerHostedInbox`): the one screen that draws a question's card in its row, where
 *  it is answered, snoozed and assigned. The page reads one row at a time at every width, and the
 *  rows that drive a card in its row drive that list. `client` is the client the page draws
 *  over, for a row whose store already holds a write (`reloadWith`), and `beside` what the shell
 *  draws beside the Inbox, such as Pending changes (`PendingWritesIndicator`). `main` draws the
 *  Inbox inside the app's own `<main id="main-content" tabIndex={-1}>` (`app.tsx`), the element a
 *  pointer press on a spot of the page that takes no focus focuses, for a test whose press lands
 *  where it lands in the page; every other test draws no `main`. `asksReadBefore` puts those asks
 *  in the client before the page mounts (`seedAsksReadBefore`), for a row whose asks are drawn
 *  while its first thread read is out. */
export function renderInbox(
  route: InitialEntry | readonly InitialEntry[] = "/",
  {
    asksReadBefore,
    beside,
    client,
    commits,
    main = false,
    pane = true,
    runtime,
  }: {
    asksReadBefore?: readonly InboxRow[];
    beside?: ReactNode;
    client?: QueryClient;
    commits?: Commits<null>;
    main?: boolean;
    pane?: boolean;
    runtime?: DocumentRuntimeValue;
  } = {}
) {
  const entries = Array.isArray(route) ? [...route] : [route as InitialEntry];
  const queryClient =
    client ??
    new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
  if (asksReadBefore !== undefined) seedAsksReadBefore(queryClient, asksReadBefore);
  const page = pane ? <Inbox /> : <DrawerHostedInbox />;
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

/** happy-dom answers `matchMedia` from the dimensions of its window. */
export function setInboxViewport(size: { width: number; height?: number }): () => void {
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number; height?: number }): void };
    innerWidth: number;
  };
  const was = { height: window.innerHeight, width: window_.innerWidth };
  window_.happyDOM.setViewport(size);
  return () => window_.happyDOM.setViewport(was);
}

/** The reading column is drawn from 1280 px. */
export function widenToReadingPane(): () => void {
  return setInboxViewport({ width: 1440 });
}

/** A width the test can move while the Inbox is mounted, which `widenToReadingPane` cannot:
 *  happy-dom answers `matchMedia` from its own window, but it delivers no `change` to a list
 *  made before `setViewport`, so a column already standing never hears the viewport narrow.
 *  This is the stub `__tests__/responsive-shell.test.tsx` installs - one object per query,
 *  answering `matches` for the query it was asked - with the one addition a move needs: it keeps
 *  the listeners `useMediaQuery` registers, so `setWidth` delivers the `change` a browser sends.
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
        return query === READING_PANE_QUERY && now >= 1280;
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

/** One row by its ask id: a short row holds no card, so there is no `ask-<id>` to find it by. */
export function shortRow(askId: string): HTMLElement {
  const row = document.querySelector<HTMLElement>(`[data-inbox-row="${askId}"]`);
  if (row === null) throw new Error(`${askId} row missing`);
  return row;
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

/** The pane reads one field of the question's issue: whether it is closed. */
export function mockIssueReads() {
  return spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails);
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

/** The Inbox's thread read for `state`, held until the test lands it. The one Inbox read answers
 *  the asks with the threads (`__tests__/network.ts` builds it from this read and the asks'), so
 *  holding it holds a cold load's asks too; a row whose asks are drawn while this read is out
 *  starts from asks an earlier read left (`seedAsksReadBefore`). Every other replies read,
 *  including an owner's unread set, answers at once with nothing. */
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

export const ROW_MARK_SELECTOR =
  '[data-row-part="selection"] button[role="checkbox"], input[type="checkbox"]:not([aria-hidden="true"])';

/** The mark of the row `id` names, as the list draws it now. */
export function markOf(id: string): HTMLElement {
  const mark = shortRow(id).querySelector<HTMLElement>(ROW_MARK_SELECTOR);
  if (mark === null) throw new Error(`No selection mark on Inbox row ${id}`);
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
