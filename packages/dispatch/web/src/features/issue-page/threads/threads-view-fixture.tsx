/**
 * What the unit tests of Threads' records and addresses share (`ThreadRecord.test.tsx`,
 * `draft-matrix.threads.test.tsx`, `ThreadRow.test.tsx`, `NewThread.test.tsx`,
 * `ThreadsView.test.tsx`, `ThreadsView.addresses.test.tsx`, `ThreadsView.live.test.tsx`,
 * `../address-target.test.tsx`): the issue the captured fixtures were read from
 * (`fixtures/README.md`), the server's answers to every read Threads sends, Threads drawn at an
 * address under what the app and the page provide, with the router's
 * address and its Back, and a window whose width a case sets.
 */
import { spyOn } from "bun:test";
import type { QueryClient } from "@tanstack/react-query";
import { act, render } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, type NavigateFunction, useLocation, useNavigate } from "react-router-dom";

import { newQueryClient, signedInAsReader } from "../../../__tests__/draft-matrix-fixture";
import { whoami } from "../../../__tests__/fake-answers/auth";
import { type ReceivedRequest, received, serve, serveError } from "../../../__tests__/fake-server";
import { issueCollaborators } from "../../../__tests__/search-fixture";
import { api } from "../../../api/client";
import type { Result } from "../../../api/paths";
import type {
  AskThreadPage,
  CommentThreadPage,
  MessageThreadPage,
  MyThreadsV2,
} from "../../../api/types";
import { parseIssuePath } from "../../refs/page-routes";
import type { PublishedReferences } from "../../refs/reference-names";
import { useKeymapScope } from "../../shell/keymap";
import { issueDetails } from "../decisions-filter/decisions-fixtures";
import { NoTooltips } from "../NoTooltips";
import { Publisher } from "../projection-fixture";
import { AppProviders } from "../slots/stage-fixtures";
import asksThreadBody from "./fixtures/asks-thread.json";
import comment404Body from "./fixtures/comment-404.json";
import commentsInBody from "./fixtures/comments-in.json";
import commentsInBeforeBody from "./fixtures/comments-in-before.json";
import eventsBody from "./fixtures/events.json";
import meStateBody from "./fixtures/me-state.json";
import messagesInBody from "./fixtures/messages-in.json";
import messagesNoneAuthorBody from "./fixtures/messages-none-author.json";
import repliesLimitBody from "./fixtures/replies-limit-200.json";
import repliesUnreadBody from "./fixtures/replies-unread.json";
import { ThreadsView } from "./ThreadsView";
import { KEY, PROJECT } from "./thread-fixtures";

/** The seeded issue the fixtures were read from (`thread-fixtures.ts`), as the page's issue read
 *  answers it. */
export const ISSUE = { ...issueDetails(), key: KEY, project: PROJECT };

/** The address of Threads, and of the record `id`. */
export function threadsAt(id?: string): string {
  return id === undefined ? `/issues/${KEY}/threads` : `/issues/${KEY}/threads/${id}`;
}

/** What a case answers a route of All with in place of its captured first page. */
export type PageAnswers = Partial<Record<"asks" | "comments" | "messages", () => unknown>>;

/** How many reads of each route the page sent: All's three, Agents', and the reader's unread
 *  threads with no limit (Waiting on me's) and with `limit=200` (the read mark's), each read from
 *  what the fake server received. */
export interface SentReads {
  readonly agents: number;
  readonly asks: number;
  readonly comments: number;
  readonly messages: number;
  readonly unread: number;
  readonly limited: number;
}

/** Whether `request` of a message-threads route is Agents' read, of the threads no person wrote
 *  in, rather than All's. */
export const agentsRead = ({ query }: Pick<ReceivedRequest, "query">) =>
  query.with_person === "false";

/** Answers every read Threads sends with the server's captured answers, a route of All its own
 *  way where `pages` names one, and counts them from what the fake server received. A case that
 *  serves one of these routes itself afterwards answers it in their place: the answer served last
 *  takes each request it fits (`fake-server.ts`). */
export function answerThreads(pages: PageAnswers = {}): SentReads {
  // The captured pages are the server's own answers, which the fake server holds to the routes'
  // contracts as it sends them.
  serve("get", "/api/v2/issues/{key}/comment-threads", ({ query }) =>
    query.before === undefined
      ? ((pages.comments?.() ?? commentsInBody) as CommentThreadPage)
      : (commentsInBeforeBody as CommentThreadPage)
  );
  serve("get", "/api/v2/issues/{key}/message-threads", (request) =>
    agentsRead(request)
      ? (messagesNoneAuthorBody as MessageThreadPage)
      : ((pages.messages?.() ?? messagesInBody) as MessageThreadPage)
  );
  serve(
    "get",
    "/api/v2/issues/{key}/ask-threads",
    () => (pages.asks?.() ?? asksThreadBody) as AskThreadPage
  );
  serve(
    "get",
    "/api/v2/issues/{key}/events",
    eventsBody as unknown as Result<"/api/v2/issues/{key}/events", "get">
  );
  serve("get", "/api/v2/me/threads", ({ query }) =>
    query.limit === undefined
      ? (repliesUnreadBody as unknown as MyThreadsV2)
      : (repliesLimitBody as unknown as MyThreadsV2)
  );
  serve("get", "/api/v2/me/marks", meStateBody as Result<"/api/v2/me/marks", "get">);
  // An edit reads its comment's blocks as it opens (`include=blocks`). A server that holds no
  // blocks refuses the read, and the edit then carries no block ids (`MentionComposer`); every
  // other read of a comment goes on to the answer a case serves for it.
  serveError("get", "/api/v2/comments/{id}", 404, comment404Body, {
    when: ({ query }) =>
      [query.include ?? []]
        .flat()
        .flatMap((value) => value.split(","))
        .includes("blocks"),
  });
  // New thread's chooser reads the issue's collaborators as it opens, as the `@` picker does.
  // No capture holds that read, so it answers as every picker's test does: no agent on the
  // issue (`search-fixture.ts`). A case about the chooser's parties answers it its own way.
  serve("get", "/api/v2/issues/{key}/collaborators", issueCollaborators({ issue_key: KEY }));
  const reads = (route: string, takes: (request: ReceivedRequest) => boolean = () => true) =>
    received({ method: "get", route }).filter(takes).length;
  return {
    get agents() {
      return reads("/api/v2/issues/{key}/message-threads", agentsRead);
    },
    get asks() {
      return reads("/api/v2/issues/{key}/ask-threads");
    },
    get comments() {
      return reads("/api/v2/issues/{key}/comment-threads");
    },
    get limited() {
      return reads("/api/v2/me/threads", ({ query }) => query.limit !== undefined);
    },
    get messages() {
      return reads("/api/v2/issues/{key}/message-threads", (request) => !agentsRead(request));
    },
    get unread() {
      return reads("/api/v2/me/threads", ({ query }) => query.limit === undefined);
    },
  };
}

/** The routes of the three reads that look a record up by its id (`useThreadLookup`). */
const LOOKUP_ROUTES: readonly string[] = [
  "/api/v2/asks/{id}",
  "/api/v2/comments/{id}",
  "/api/v2/messages/{id}",
];

/** Each read that looked a record up by its id (`useThreadLookup`) the fake server received, by
 *  its path, so that a case can say none was sent. */
export function lookupsSent(): string[] {
  return received({ method: "get" })
    .filter(({ route }) => LOOKUP_ROUTES.includes(route))
    .map(({ path }) => path);
}

/** What the router holds as a case reads it: its own navigation, which a case moves the address
 *  with as the app does, and the address it holds now. */
interface Held {
  navigate?: NavigateFunction;
  pathname?: string;
}

/** Threads at the address the router holds, as the stage draws it, with the router's navigation
 *  and address handed out in `held`. */
function AtAddress({ held }: { held: Held }): ReactNode {
  // The page's keys stand in its scope, which the page pushes (`useIssueKeymap`).
  useKeymapScope("issue");
  const { pathname, search } = useLocation();
  held.navigate = useNavigate();
  held.pathname = pathname;
  const route = parseIssuePath(pathname, search);
  return route === undefined ? null : <ThreadsView issue={ISSUE} route={route} />;
}

/** Threads drawn at `path`, signed in as the reader the fixtures were read for, with `published`
 *  the names the page published of what the texts cite. */
export function drawThreads(
  path: string,
  {
    client = signedInAsReader(newQueryClient()),
    published,
  }: { readonly client?: QueryClient; readonly published?: PublishedReferences } = {}
) {
  // The page's sign-in read, where its client reads it again, is the reader's own. The registry
  // is the fake server's default, no session listed, which a case lists its sessions in by
  // serving `GET /api/v2/agents`; it is watched, answering nothing, so that a case of
  // `MessageBox.test.tsx` can say opening a record never read it.
  serve("get", "/auth/whoami", whoami());
  const registry = spyOn(api, "listAgents");
  const held: Held = {};
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <AppProviders client={client}>
        {published === undefined ? null : <Publisher published={published} />}
        <NoTooltips>
          <AtAddress held={held} />
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
  return {
    /** The address the router holds now. */
    address(): string | undefined {
      return held.pathname;
    },
    /** Returns to the entry before, as the browser's Back does. */
    back(): void {
      act(() => {
        void held.navigate?.(-1);
      });
    },
    client,
    /** Moves the address to `to`, as a link the reader follows does. */
    go(to: string): void {
      act(() => {
        void held.navigate?.(to);
      });
    },
    view,
    done(): void {
      view.unmount();
      registry.mockRestore();
    },
  };
}

/** Whether a window `width` px wide matches `query`, one `(min-width: …)` or `(max-width: …)`
 *  clause in `px` or `rem`, or `not all and` one, as the page's stage asks; any other query
 *  throws, naming it. */
function widthMatches(width: number, query: string): boolean {
  const negated = /^not all and (.+)$/.exec(query.trim());
  if (negated !== null) return !widthMatches(width, negated[1] ?? "");
  const clause = /^\((min|max)-width:\s*([\d.]+)(px|rem)\)$/.exec(query.trim());
  if (clause === null) throw new Error(`The window's stub answers no media query "${query}".`);
  const px = Number(clause[2]) * (clause[3] === "rem" ? 16 : 1);
  return clause[1] === "min" ? width >= px : width <= px;
}

/** A window `width` px wide that a case can narrow and widen, as a resize does. */
export function stubWindow(width: number) {
  const original = window.matchMedia;
  let current = width;
  const heard = new Set<() => void>();
  window.matchMedia = ((query: string) => ({
    addEventListener: (_type: string, listener: () => void) => heard.add(listener),
    addListener: () => {},
    dispatchEvent: () => true,
    get matches() {
      return widthMatches(current, query);
    },
    media: query,
    onchange: null,
    removeEventListener: (_type: string, listener: () => void) => heard.delete(listener),
    removeListener: () => {},
  })) as unknown as typeof window.matchMedia;
  return {
    resize(next: number): void {
      current = next;
      act(() => {
        for (const listener of heard) listener();
      });
    },
    restore(): void {
      window.matchMedia = original;
    },
  };
}
