import { afterEach, beforeEach, spyOn } from "bun:test";
import type {
  InboxRow,
  Issue,
  IssueDetails,
  MyRepliesResponse,
  MyReplyRow,
} from "@legion/contracts";
import { Button } from "@legion/design/ui";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { type ComponentProps, type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import type { Commits } from "../../__tests__/commits";
import { api } from "../../api/client";
import { INBOX_WAITING_ON_ANYONE, INBOX_WAITING_ON_ME } from "../../api/inbox-one-read";
import { inboxKey, inboxQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { DIALOG_SCOPE, type KeymapPerson } from "../../hooks/keymap";
import {
  INBOX_PHONE_VIEWPORT_QUERY,
  INBOX_SPLIT_WIDTH,
  INBOX_TIGHT_HEAD_QUERY,
  PHONE_VIEWPORT_QUERY,
} from "../../hooks/useDialog";
import { useHistoryEntry, usePageAddress } from "../../lib/page-address";
import { DocumentRuntime, type DocumentRuntimeValue } from "../doc/runtime";
import { MarginProvider } from "../margin/margin-context";
import { PageReadTogether } from "../refs/reference-reads-together";
import { threadsV2Of } from "./done-fixture";
import { Inbox } from "./Inbox";
import { issueAsk, mockCommentThreadReads } from "./inbox-fixture";
import { type InboxRoute, parseInboxSearch } from "./inbox-route";

export function seedAsksReadBefore(client: QueryClient, asks: readonly InboxRow[]): void {
  client.setQueryDefaults(inboxKey, { staleTime: Number.POSITIVE_INFINITY });
  for (const waitingOn of [INBOX_WAITING_ON_ME, INBOX_WAITING_ON_ANYONE]) {
    client.setQueryData(inboxQuery(waitingOn).queryKey, [...asks]);
  }
}

export async function openSelectionActions(user: UserEvent) {
  await user.click(screen.getByRole("button", { name: "More selection actions" }));
  return within(screen.getByRole("dialog", { name: "More selection actions" }));
}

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

export function RouteProbe() {
  const { pathname, search } = usePageAddress();
  const { back } = useHistoryEntry();
  return (
    <>
      <output data-testid="location">{`${pathname}${search}`}</output>
      <Button onClick={back}>History back</Button>
    </>
  );
}

export function filterAddress(): string {
  return (screen.getByTestId("location").textContent ?? "")
    .replace(/([?&])item=[^&]*(&|$)/, (_, before: string, after: string) =>
      after === "&" ? before : ""
    )
    .replace(/\?$/, "");
}

function OnlyOnInboxPath({ children }: { children: ReactNode }): ReactNode {
  const { pathname } = usePageAddress();
  return pathname === "/" ? children : null;
}

type InitialEntry = NonNullable<ComponentProps<typeof MemoryRouter>["initialEntries"]>[number];

function DrawerHostedInbox(): ReactNode {
  const { search } = usePageAddress();
  const [filter, setFilter] = useState<InboxRoute>(() => parseInboxSearch(search));
  return (
    <Inbox filter={filter} keymapScope={DIALOG_SCOPE} onFilterChange={setFilter} pane={false} />
  );
}

export function renderInbox(
  route: InitialEntry | readonly InitialEntry[] = "/",
  {
    asksReadBefore,
    beside,
    client,
    commits,
    main = false,
    pane = true,
    pageReads = false,
    person,
    routed = false,
    runtime,
  }: {
    asksReadBefore?: readonly InboxRow[];
    // biome-ignore lint/plugin/free-element-prop: a test puts an element of its own beside the Inbox, as the render of Testing Library takes any element
    beside?: ReactNode;
    client?: QueryClient;
    commits?: Commits<null>;
    main?: boolean;
    pane?: boolean;
    pageReads?: boolean;
    person?: KeymapPerson;
    routed?: boolean;
    runtime?: DocumentRuntimeValue;
  } = {}
) {
  const entries = Array.isArray(route) ? [...route] : [route as InitialEntry];
  const queryClient =
    client ??
    new DispatchQueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
  if (asksReadBefore !== undefined) seedAsksReadBefore(queryClient, asksReadBefore);
  const drawn = pane ? <Inbox /> : <DrawerHostedInbox />;
  const page = routed ? <OnlyOnInboxPath>{drawn}</OnlyOnInboxPath> : drawn;
  const list = main ? (
    <main id="main-content" tabIndex={-1}>
      {page}
    </main>
  ) : (
    page
  );
  const content = (
    <KeymapProvider person={person}>
      <RouteProbe />
      {beside}
      {commits === undefined ? list : <commits.Recorded host={null}>{list}</commits.Recorded>}
    </KeymapProvider>
  );
  const inbox = pageReads ? <PageReadTogether page="/">{content}</PageReadTogether> : content;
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

export function rowIds(): string[] {
  return [...document.querySelectorAll("[data-inbox-row]")].map(
    (row) => row.getAttribute("data-inbox-row") ?? ""
  );
}

export function soon(hours = 3): string {
  return new Date(Date.now() + hours * 60 * 60 * 1000).toISOString();
}

export function setInboxViewport(size: { width: number; height?: number }): () => void {
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number; height?: number }): void };
    innerWidth: number;
  };
  const was = { height: window.innerHeight, width: window_.innerWidth };
  window_.happyDOM.setViewport(size);
  return () => window_.happyDOM.setViewport(was);
}

export const PHONE_LAYOUT_WIDTH = INBOX_SPLIT_WIDTH - 2;

export function inPhoneLayoutByDefault(): void {
  let restore: (() => void) | undefined;
  beforeEach(() => {
    restore = setInboxViewport({ width: PHONE_LAYOUT_WIDTH });
  });
  afterEach(() => {
    cleanup();
    restore?.();
  });
}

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

export function columnPickReadsByDefault(): void {
  let reads: { mockRestore(): void }[] = [];
  beforeEach(() => {
    reads = [mockIssueReads(), mockCommentThreadReads([])];
  });
  afterEach(() => {
    for (const read of reads) read.mockRestore();
  });
}

export function widenToReadingPane(): () => void {
  return setInboxViewport({ width: 1440 });
}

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
          (query === PHONE_VIEWPORT_QUERY && now < 768) ||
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

export function alertsSaying(words: string): HTMLElement[] {
  const alerts = screen.queryAllByRole("alert");
  return alerts.filter((alert) => alert.textContent?.includes(words) === true);
}

export function shortRow(askId: string): HTMLElement {
  const row = document.querySelector<HTMLElement>(`[data-inbox-row="${askId}"]`);
  if (row === null) throw new Error(`${askId} row missing`);
  return row;
}

export function selectedIds(): string[] {
  return [...document.querySelectorAll('[data-inbox-selected="true"]')].map(
    (row) => row.getAttribute("data-inbox-row") ?? ""
  );
}

export function address(): string {
  return screen.getByTestId("location").textContent ?? "";
}

export function onChangeAnswer(): boolean {
  const focused = document.activeElement;
  return (
    focused?.matches("[data-ask-change-answer]") === true &&
    screen.getByTestId("inbox-pane").contains(focused)
  );
}

export function mockIssueReads() {
  return spyOn(api, "getIssue").mockResolvedValue({
    assignee: null,
    closed_at: null,
  } as unknown as IssueDetails);
}

function threadsReadOf(rows: readonly MyReplyRow[]): MyRepliesResponse {
  return {
    as_of: "2026-10-12T02:00:00Z",
    limit: 0,
    offset: 0,
    rows: [...rows],
    total: rows.length,
  };
}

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
  const others =
    state === "dismissed" ? [spyOn(api, "listMyReplies").mockResolvedValue(threadsReadOf([]))] : [];
  const read =
    state === "dismissed"
      ? spyOn(api, "listMyThreadsV2").mockImplementation(async () => {
          requested.resolve();
          return threadsV2Of(await held.promise);
        })
      : spyOn(api, "listMyReplies").mockImplementation((page) => {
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
    restore: () => {
      read.mockRestore();
      for (const other of others) other.mockRestore();
    },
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

export function markOf(id: string): HTMLElement {
  const marks = document.querySelectorAll<HTMLElement>(
    `[data-inbox-row="${id}"] [role="checkbox"]`
  );
  const [mark] = marks;
  if (mark === undefined || marks.length > 1) throw new Error(`${id} has ${marks.length} marks`);
  return mark;
}

export function mockPeople() {
  return spyOn(api, "listUsers").mockResolvedValue([{ login: "alice" }, { login: "bob" }]);
}

export async function handOnFromMenu(
  user: UserEvent,
  scope: HTMLElement,
  login: string
): Promise<void> {
  await user.click(await within(scope).findByRole("button", { name: "More actions" }));
  await user.click(await screen.findByRole("menuitem", { name: /^Hand this question to/ }));
  const picker = await screen.findByRole("dialog", { name: "Hand this question to" });
  await user.click(await within(picker).findByRole("option", { name: new RegExp(`^${login}`) }));
}
