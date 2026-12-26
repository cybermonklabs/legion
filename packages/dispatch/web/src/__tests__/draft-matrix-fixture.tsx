import { expect, spyOn } from "bun:test";
import type { CommentBodyBlockV2 } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { type ReactNode, useEffect } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { ApiError, api } from "../api/client";
import type {
  Actor,
  Agent,
  Artifact,
  Comment,
  DispatchEvent,
  Handoff,
  IssueAskThreadRow,
  MessageRead,
  MyReplyRow,
  UserState,
} from "../api/types";
import { ConversationTab } from "../features/conversation/ConversationTab";
import { draftStoresReloaded, draftStoresSignedIn } from "../features/conversation/unsent-drafts";
import { DocumentRuntime } from "../features/doc/runtime";
import { ReadingPane } from "../features/inbox/ReadingPane";
import { Margin } from "../features/margin/Margin";
import { type DocumentBridge, MarginProvider, useMargin } from "../features/margin/margin-context";
import {
  comment,
  issue,
  specArtifact,
  stubDocumentBridge,
} from "../features/margin/margin-fixture";
import { issueMarginCommentsKey } from "../features/margin/useMarginItems";
import { buildIssuePath } from "../features/refs/page-routes";
import { KeymapProvider } from "../features/shell/KeymapProvider";
import { SendStoppedError } from "../features/writes/keyed-write";
import { entryNames, removeEntry } from "../features/writes/tab-storage";
import { writesOf } from "../features/writes/write-store";
import { SEND_KIND_WORDS, UNKEYED_RETRY_NOTE } from "../features/writes/write-words";
import { commentDeliveryFields, commentThreadPage } from "./comment-fixture";
import { fakeDocumentRuntime } from "./document-runtime";
import { sameKeyRetryWords } from "./kept-sends-harness";
import { answerRegistry } from "./registry-states";

export const REFUSAL = new ApiError(400, {
  code: "INPUT_REFUSED",
  error: "Dispatch refused the message",
});

export const REFUSED_NOTE = "Couldn't send — Dispatch refused the message";
export const STOPPED_NOTES = {
  comment: `Dispatch has not confirmed your comment: it may have been posted. ${sameKeyRetryWords("posted")}`,
  edit: `Dispatch has not confirmed your comment: it may have been posted. ${UNKEYED_RETRY_NOTE}`,
  message: new SendStoppedError().message,
} as const;

export function movedNote(kind: keyof typeof SEND_KIND_WORDS, sent: string): string {
  const { made, noun } = SEND_KIND_WORDS[kind];
  return (
    `Dispatch has not confirmed this ${noun}, sent ${sent}: it may have been ${made} there. ` +
    "Sending from here is a new write. Your text may appear twice."
  );
}

export const BODY = "Draft the reader wrote";

export type Held = "typed" | "refused" | "stopped";
export const HELD: readonly Held[] = ["typed", "refused", "stopped"];

export function noteIn(place: HTMLElement): Held | "none" {
  const shown = within(place);
  if (shown.queryByText(REFUSED_NOTE) !== null) return "refused";
  return Object.values(STOPPED_NOTES).some((note) => shown.queryByText(note) !== null)
    ? "stopped"
    : "none";
}

export function expectedBack(held: Held): { note: Held | "none"; text: string } {
  return { note: held === "typed" ? "none" : held, text: BODY };
}

export function replyField(place: HTMLElement): HTMLTextAreaElement {
  return within(place).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
}

export function heldIn(place: HTMLElement): { note: Held | "none"; text: string } {
  return { note: noteIn(place), text: replyField(place).value };
}

export function keptLineNaming(...names: string[]): boolean {
  return screen.queryAllByRole("status").some((line) => {
    const text = line.textContent ?? "";
    return /\bkept\b/.test(text) && names.some((name) => text.includes(name));
  });
}

export function keptInSight(draft: string): boolean {
  return (
    screen.queryAllByRole("status").some((line) => /\bkept\b/.test(line.textContent ?? "")) ||
    screen.queryAllByRole<HTMLTextAreaElement>("textbox").some((box) => box.value === draft)
  );
}

export function goneLead(parent: "comment" | "message"): string {
  return `The ${parent} by alice that your reply answered is no longer listed. Your reply is kept here:`;
}

export function goneIn(place: HTMLElement): {
  discard: boolean;
  line: string | undefined;
  pressReply: boolean;
  use: boolean;
} {
  const shown = within(place);
  return {
    discard: shown.queryByRole("button", { name: "Discard my draft" }) !== null,
    line: shown
      .queryAllByRole("status")
      .map((status) => status.textContent ?? "")
      .find((text) => text.includes(BODY)),
    pressReply: screen
      .queryAllByRole("status")
      .some((status) => /\bPress Reply\b/.test(status.textContent ?? "")),
    use: shown.queryByRole("button", { name: "Use it here" }) !== null,
  };
}

export function inTheTab(text: string): boolean {
  return entryNames(sessionStorage, "").some((name) =>
    (sessionStorage.getItem(name) ?? "").includes(text)
  );
}

export const alice: Actor = { id: "alice", kind: "user" };

export function conversationComment(
  id: string,
  body: string,
  createdAt: string,
  author: Actor
): Comment {
  return {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author,
    body,
    created_at: createdAt,
    edited_at: null,
    id,
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
}

export const commentA = conversationComment(
  "comment-a",
  "Comment A",
  "2026-09-20T00:00:00Z",
  alice
);
export const commentB = conversationComment("comment-b", "Comment B", "2026-09-20T00:01:00Z", {
  id: "bob",
  kind: "user",
});

export function listTurn(id: string): HTMLElement {
  const found = [
    ...document.querySelectorAll<HTMLElement>(
      `[data-turn="comment:${id}"]:not([data-turn-deferred])`
    ),
  ].find((element) => element.closest('[role="dialog"]') === null);
  if (found === undefined) throw new Error(`expected ${id}'s turn`);
  return found;
}

export function mountedTurn(id: string): Promise<HTMLElement> {
  return waitFor(() => {
    const found = document.querySelector<HTMLElement>(
      `[data-turn="${id}"]:not([data-turn-deferred])`
    );
    if (found === null) throw new Error(`expected ${id}'s turn to mount`);
    return found;
  });
}

export async function everyTurnMounted(): Promise<void> {
  await waitFor(() => {
    expect(document.querySelector("[data-turn]")).not.toBeNull();
    expect(document.querySelector("[data-turn-deferred]")).toBeNull();
  });
}

export interface BodyRead {
  readonly blocks?: readonly CommentBodyBlockV2[];
  readonly indexed?: boolean;
  readonly revision?: number;
}

export interface Lists {
  agents?: Agent[];
  asks?: IssueAskThreadRow[];
  bodyRead?: BodyRead;
  comments?: Comment[];
  handoffs?: Handoff[];
  head?: DispatchEvent[];
  messages?: MessageRead[];
  messagesFail?: boolean;
  unread?: DispatchEvent[];
}

function compareInstants(left: string, right: string): number {
  const parts = (at: string): [number, number] => {
    const match = /^(.*?)(?:\.(\d+))?Z$/.exec(at);
    return [Date.parse(`${match?.[1] ?? at}Z`), Number((match?.[2] ?? "").padEnd(9, "0"))];
  };
  const [leftSeconds, leftFraction] = parts(left);
  const [rightSeconds, rightFraction] = parts(right);
  return leftSeconds - rightSeconds || leftFraction - rightFraction;
}

export function stubLists(initial: Lists = {}): { lists: Lists; restore: () => void } {
  const lists: Lists = { ...initial };
  const registry = answerRegistry(() => lists.agents ?? []);
  const spies = [
    spyOn(api, "listIssueAskThreads").mockImplementation(async () => lists.asks ?? []),
    spyOn(api, "listAskThreads").mockImplementation(async () => ({
      before: null,
      remaining: 0,
      threads: (lists.asks ?? []).map((ask) => ({ ...ask, last_activity_at: ask.created_at })),
    })),
    spyOn(api, "listComments").mockImplementation(async () => lists.comments ?? []),
    spyOn(api, "listCommentThreads").mockImplementation(async (_key, query = {}) => {
      const rows = [...(commentThreadPage(lists.comments ?? []).threads ?? [])].sort(
        (left, right) =>
          compareInstants(right.last_activity_at, left.last_activity_at) ||
          left.comment.id.localeCompare(right.comment.id)
      );
      const cursor = (row: { last_activity_at: string; comment: { id: string } }) =>
        `${row.last_activity_at},${row.comment.id}`;
      const [at = "", id = ""] = (query.before ?? "").split(",");
      const qualifies = (row: { last_activity_at: string; comment: { id: string } }) => {
        if (query.before === undefined) return true;
        const order = compareInstants(row.last_activity_at, at);
        return order < 0 || (order === 0 && row.comment.id > id);
      };
      const after = rows.filter(qualifies);
      const threads = after.slice(0, query.limit ?? after.length);
      const remaining = after.length - threads.length;
      const last = threads.at(-1);
      return {
        before: remaining > 0 && last !== undefined ? cursor(last) : null,
        remaining,
        threads,
      };
    }),
    spyOn(api, "listIssueMessages").mockImplementation(async () => {
      if (lists.messagesFail === true)
        throw new ApiError(503, { error: "the messages read failed" });
      return lists.messages ?? [];
    }),
    spyOn(api, "listHandoffs").mockImplementation(async () => lists.handoffs ?? []),
    spyOn(api, "getHandoff").mockImplementation(async (id) => {
      const found = lists.handoffs?.find((row) => row.id === id);
      if (found === undefined) throw new ApiError(404, { error: `no handoff ${id}` });
      return found;
    }),
    registry.listAgents,
    registry.listAgentStates,
    spyOn(api, "getCommentBody").mockImplementation(async (id) => {
      const comment = lists.comments?.find((row) => row.id === id);
      if (comment === undefined) {
        throw new ApiError(404, { code: "COMMENT_NOT_FOUND", error: `no comment ${id}` });
      }
      const read = lists.bodyRead;
      return {
        answer: {
          blocks: [...(read?.blocks ?? [])],
          body: comment.body,
          id,
          indexed: read?.indexed ?? false,
        },
        etag: `"${read?.revision ?? 0}"`,
      };
    }),
    spyOn(api, "getComment").mockImplementation(async (id) => {
      const comment = lists.comments?.find((row) => row.id === id);
      if (comment === undefined) {
        throw new ApiError(404, { code: "COMMENT_NOT_FOUND", error: `no comment ${id}` });
      }
      return { comment, replies: [] } as never;
    }),
    spyOn(api, "getIssueEvents").mockImplementation(async (_key, options = {}) =>
      options.order === "desc" ? (lists.head ?? []) : (lists.unread ?? [])
    ),
  ];
  return {
    lists,
    restore: () => {
      for (const spy of spies) spy.mockRestore();
    },
  };
}

export function newQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
}

const READER_LOGIN = "alice";

export function signedInAsReader(queryClient: QueryClient): QueryClient {
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: READER_LOGIN });
  writesOf(queryClient).signedIn(READER_LOGIN);
  draftStoresSignedIn(queryClient, READER_LOGIN);
  writesOf(queryClient).resume(READER_LOGIN);
  return queryClient;
}

export function endAsAReload(end: () => void): void {
  act(() => {
    window.dispatchEvent(new Event("pagehide"));
  });
  const left = entryNames(sessionStorage, "").map(
    (name) => [name, sessionStorage.getItem(name) ?? ""] as const
  );
  end();
  draftStoresReloaded();
  for (const name of entryNames(sessionStorage, "")) removeEntry(sessionStorage, name);
  for (const [name, value] of left) sessionStorage.setItem(name, value);
}

export const NOTHING_READ: UserState = {
  "CORE-1": { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 },
};

export function tab(
  state: UserState,
  visible: boolean,
  queryClient: QueryClient,
  isClosed = false,
  issueArtifacts: ReadonlyMap<string, Artifact> = new Map(),
  focusItemId?: string
): ReactNode {
  return (
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <KeymapProvider>
        <QueryClientProvider client={queryClient}>
          <ConversationTab
            focusItemId={focusItemId}
            issueArtifacts={issueArtifacts}
            isClosed={isClosed}
            issueKey="CORE-1"
            state={state}
            visible={visible}
          />
        </QueryClientProvider>
      </KeymapProvider>
    </MemoryRouter>
  );
}

export const threadA: Comment = comment;
export const threadB: Comment = {
  ...comment,
  anchor: comment.anchor === null ? null : { ...comment.anchor, mark_id: "m-2", quote: "fox" },
  body: "and how?",
  id: "comment-2",
};

export function RegisterDocument(): ReactNode {
  const { registerDocument } = useMargin();
  useEffect(() => {
    registerDocument(stubDocumentBridge(specArtifact.id));
    return () => registerDocument(undefined);
  }, [registerDocument]);
  return null;
}

export function RegisterRouteDocument({
  first,
  second,
}: {
  readonly first: DocumentBridge;
  readonly second: DocumentBridge;
}): ReactNode {
  const { registerDocument } = useMargin();
  const { pathname } = useLocation();
  const bridge = pathname === buildIssuePath({ key: "CORE-2", kind: "issue" }) ? second : first;
  useEffect(() => {
    registerDocument(bridge);
    return () => registerDocument(undefined);
  }, [bridge, registerDocument]);
  return null;
}

export function marginCard(id: string): HTMLElement {
  return screen.getByTestId(`margin-comment-${id}`);
}

export async function openMarginThread(user: UserEvent, id: string): Promise<void> {
  await user.click(within(marginCard(id)).getByRole("button", { expanded: false }));
}

export function marginClient(comments: readonly Comment[]): QueryClient {
  const queryClient = newQueryClient();
  queryClient.setQueryData(["issue", issue.key], issue);
  queryClient.setQueryData(["inbox"], []);
  queryClient.setQueryData(["asks", issue.key], []);
  queryClient.setQueryData(["asks", issue.key, "open"], []);
  queryClient.setQueryData(
    ["asks", issue.key, "document", issue.primary_artifact_id, "include-open"],
    []
  );
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), comments);
  return queryClient;
}

export function marginPage(queryClient: QueryClient, children: ReactNode): ReactNode {
  return (
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          {children}
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

export function inboxPane(): HTMLElement {
  return screen.getByTestId("inbox-pane");
}

export function inboxBoxField(name: "Reply" | "Comment" = "Reply"): HTMLTextAreaElement {
  return within(inboxPane()).getByRole<HTMLTextAreaElement>("textbox", { name });
}

export function inboxNote(): Held | "none" {
  return noteIn(inboxPane());
}

export async function holdInInboxBox(
  user: UserEvent,
  held: Held,
  name: "Reply" | "Comment" = "Reply"
): Promise<void> {
  const field = await within(
    await screen.findByTestId("inbox-pane")
  ).findByRole<HTMLTextAreaElement>("textbox", { name });
  if (held === "stopped") {
    await waitFor(() => expect(inboxNote()).toBe("stopped"));
    return;
  }
  await user.click(field);
  await user.keyboard("{Control>}a{/Control}");
  await user.paste(BODY);
  if (held === "refused") {
    await user.click(within(inboxPane()).getByRole("button", { name: "Send" }));
    await within(inboxPane()).findByText(REFUSED_NOTE);
  }
}

export interface InboxColumn {
  readonly client: QueryClient;
  readonly move: (row: MyReplyRow) => void;
  readonly reload: (row: MyReplyRow) => void;
  readonly unmount: () => void;
}

export function drawInboxColumn(
  client: QueryClient,
  row: MyReplyRow,
  newClient: () => QueryClient
): InboxColumn {
  let shownClient = client;
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const tree = (shown: MyReplyRow) => (
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider client={shownClient}>
        <DocumentRuntime.Provider value={fake.runtime}>
          <MarginProvider>
            <ReadingPane
              onAnswered={() => {}}
              row={{ kind: "thread", thread: shown }}
              viewer={READER_LOGIN}
            />
          </MarginProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  let view = render(tree(row));
  return {
    get client() {
      return shownClient;
    },
    move: (shown) => view.rerender(tree(shown)),
    reload: (shown) => {
      endAsAReload(() => view.unmount());
      shownClient = newClient();
      view = render(tree(shown));
    },
    unmount: () => view.unmount(),
  };
}

export const planner: Agent = {
  capabilities: ["aside", "btw"],
  dir: "/workspaces/planner",
  host: "build-host",
  last_activity: new Date(Date.now() - 60_000).toISOString(),
  last_seen: Date.now() - 30_000,
  machine_id: "build-host",
  open_asks: 0,
  roles: ["planner"],
  session_id: "planner-session",
  state: "running",
  title: "Planner",
};
