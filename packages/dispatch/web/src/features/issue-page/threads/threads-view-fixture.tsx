import { spyOn } from "bun:test";
import type { CommentThreadPage, MessageThreadPage } from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
import { act, type RenderResult, render } from "@testing-library/react";
import { http } from "msw";
import { type ReactNode, useState } from "react";
import { MemoryRouter, type NavigateFunction, useLocation, useNavigate } from "react-router-dom";

import { movedThreadPage } from "../../../__tests__/comment-fixture";
import { newQueryClient, signedInAsReader } from "../../../__tests__/draft-matrix-fixture";
import { answerRequests } from "../../../__tests__/network";
import { issueCollaborators } from "../../../__tests__/search-fixture";
import { api } from "../../../api/client";
import { useKeymapScope } from "../../../hooks/keymap";
import { compareTimestamps } from "../../../lib/timestamps";
import { parseIssuePath } from "../../refs/page-routes";
import type { PublishedReferences } from "../../refs/reference-names";
import { issueDetails } from "../decisions-filter/decisions-fixtures";
import { NoTooltips } from "../NoTooltips";
import { Publisher } from "../projection-fixture";
import { AppProviders } from "../slots/stage-fixtures";
import asksThreadBody from "./fixtures/asks-thread.json";
import commentsInBody from "./fixtures/comments-in.json";
import commentsInBeforeBody from "./fixtures/comments-in-before.json";
import eventsBody from "./fixtures/events.json";
import meStateBody from "./fixtures/me-state.json";
import messagesInBody from "./fixtures/messages-in.json";
import messagesNoneAuthorBody from "./fixtures/messages-none-author.json";
import repliesLimitBody from "./fixtures/replies-limit-200.json";
import repliesUnreadBody from "./fixtures/replies-unread.json";
import { ThreadsView } from "./ThreadsView";

export const KEY = "PDFD720CB-1";
export const ISSUE = { ...issueDetails(), key: KEY, project: "PDFD720CB" };

export function threadsAt(id?: string): string {
  return id === undefined ? `/issues/${KEY}/threads` : `/issues/${KEY}/threads/${id}`;
}

export type PageAnswers = Partial<Record<"asks" | "comments", () => unknown>>;

export interface SentReads {
  agents: number;
  asks: number;
  comments: number;
  unread: number;
  limited: number;
}

export function releaseOneFirstPage(
  commentPage: CommentThreadPage = commentsInBody as unknown as CommentThreadPage,
  messagePage: MessageThreadPage = messagesInBody as unknown as MessageThreadPage
): CommentThreadPage {
  const comments = commentPage;
  const messages = movedThreadPage(messagePage);
  const threads = [...(comments.threads ?? []), ...(messages.threads ?? [])].sort(
    (left, right) =>
      compareTimestamps(right.last_activity_at, left.last_activity_at) ||
      right.comment.id.localeCompare(left.comment.id)
  );
  return {
    before: comments.before,
    remaining: comments.remaining + messages.remaining,
    threads,
  };
}

export function answerThreads(pages: PageAnswers = {}): SentReads {
  const sent: SentReads = { agents: 0, asks: 0, comments: 0, limited: 0, unread: 0 };
  answerRequests(
    http.get("/api/v1/issues/:key/comments", ({ request }) => {
      const query = new URL(request.url).searchParams;
      if (query.get("person") === "none") {
        sent.agents += 1;
        return Response.json(
          movedThreadPage(messagesNoneAuthorBody as unknown as MessageThreadPage)
        );
      }
      sent.comments += 1;
      if (query.has("before")) {
        return Response.json(commentsInBeforeBody);
      }
      return Response.json(pages.comments?.() ?? releaseOneFirstPage());
    }),
    http.get("/api/v1/issues/:key/asks", () => {
      sent.asks += 1;
      return Response.json(pages.asks?.() ?? asksThreadBody);
    }),
    http.get("/api/v1/asks/:id", ({ params }) => {
      const listed = (pages.asks?.() ?? asksThreadBody) as {
        readonly threads?: readonly { readonly id: string }[];
      };
      const ask = listed.threads?.find((row) => row.id === String(params.id));
      if (ask === undefined) return new Response(null, { status: 404 });
      return Response.json({
        answers: [],
        ask,
        claimant: null,
        edits: [],
        followers: [],
        replies: [],
        route: null,
        route_holder: null,
        route_status: null,
        route_status_reason: null,
      });
    }),
    http.get("/api/v1/issues/:key/events", () => Response.json(eventsBody)),
    http.get("/api/v1/me/replies", ({ request }) => {
      if (new URL(request.url).searchParams.has("limit")) {
        sent.limited += 1;
        return Response.json(repliesLimitBody);
      }
      sent.unread += 1;
      return Response.json(repliesUnreadBody);
    }),
    http.get("/api/v1/me/state", () => Response.json(meStateBody)),
    http.get("/api/v2/comments/:id/body", ({ params }) => {
      const id = String(params.id);
      const body = capturedCommentBody(id);
      if (body === undefined) return new Response(null, { status: 404 });
      return Response.json({ blocks: [], body, id, indexed: false }, { headers: { ETag: '"0"' } });
    }),
    http.get("/api/v1/issues/:key/collaborators", () =>
      Response.json(issueCollaborators({ issue_key: KEY }))
    )
  );
  return sent;
}

function capturedCommentBody(id: string): string | undefined {
  interface CapturedPost {
    readonly body: string;
    readonly id: string;
  }
  interface CapturedPage {
    readonly threads?: readonly {
      readonly comment: CapturedPost;
      readonly replies?: readonly CapturedPost[];
    }[];
  }
  const pages = [
    commentsInBody,
    commentsInBeforeBody,
    movedThreadPage(messagesInBody as unknown as MessageThreadPage),
  ] as unknown as readonly CapturedPage[];
  for (const page of pages) {
    for (const thread of page.threads ?? []) {
      for (const post of [thread.comment, ...(thread.replies ?? [])]) {
        if (post.id === id) return post.body;
      }
    }
  }
  return undefined;
}

interface Held {
  close?: () => void;
  navigate?: NavigateFunction;
  pathname?: string;
}

function AtAddress({ held }: { held: Held }): ReactNode {
  useKeymapScope("issue");
  const { pathname, search } = useLocation();
  const [issue, setIssue] = useState(ISSUE);
  held.close = () => setIssue({ ...ISSUE, closed_at: "2026-11-27T09:00:00Z" });
  held.navigate = useNavigate();
  held.pathname = pathname;
  const route = parseIssuePath(pathname, search);
  return route === undefined ? null : <ThreadsView issue={issue} route={route} />;
}

interface DrawnThreads {
  address(): string | undefined;
  back(): void;
  client: QueryClient;
  closeIssue(): void;
  go(to: string): void;
  view: RenderResult;
  done(): void;
}

export function drawThreads(
  path: string,
  {
    client = signedInAsReader(newQueryClient()),
    published,
  }: { readonly client?: QueryClient; readonly published?: PublishedReferences } = {}
): DrawnThreads {
  const spies = [
    spyOn(api, "whoAmI").mockResolvedValue({ kind: "user", login: "alice" } as never),
    spyOn(api, "listAgents").mockResolvedValue([]),
  ];
  const held: Held = {};
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <AppProviders client={client}>
        {published === undefined ? null : <Publisher published={published} />}
        <NoTooltips>
          <main>
            <AtAddress held={held} />
          </main>
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
  return {
    address(): string | undefined {
      return held.pathname;
    },
    back(): void {
      act(() => {
        void held.navigate?.(-1);
      });
    },
    client,
    closeIssue(): void {
      act(() => held.close?.());
    },
    go(to: string): void {
      act(() => {
        void held.navigate?.(to);
      });
    },
    view,
    done(): void {
      view.unmount();
      for (const spy of spies) spy.mockRestore();
    },
  };
}

const REDUCED_MOTION_QUERY = "(prefers-reduced-motion: reduce)";

function mediaMatches(width: number, query: string): boolean {
  const negated = /^not all and (.+)$/.exec(query.trim());
  if (negated !== null) return !mediaMatches(width, negated[1] ?? "");
  if (query.trim() === REDUCED_MOTION_QUERY) return false;
  const clause = /^\((min|max)-width:\s*([\d.]+)(px|rem)\)$/.exec(query.trim());
  if (clause === null) throw new Error(`The window's stub answers no media query "${query}".`);
  const px = Number(clause[2]) * (clause[3] === "rem" ? 16 : 1);
  return clause[1] === "min" ? width >= px : width <= px;
}

export function stubWindow(width: number) {
  const original = window.matchMedia;
  let current = width;
  const heard = new Set<() => void>();
  window.matchMedia = ((query: string) => ({
    addEventListener: (_type: string, listener: () => void) => heard.add(listener),
    addListener: () => {},
    dispatchEvent: () => true,
    get matches() {
      return mediaMatches(current, query);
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
