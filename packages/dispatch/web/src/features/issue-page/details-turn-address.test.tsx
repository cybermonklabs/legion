import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { Actor, Comment, MessageRead } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter, type NavigateFunction, useLocation, useNavigate } from "react-router-dom";
import { commentDeliveryFields, commentThreadPage } from "../../__tests__/comment-fixture";
import { settle } from "../../__tests__/fake-clock";
import { nextFrame } from "../../__tests__/frames";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { answerRequests } from "../../__tests__/network";
import { statesOf } from "../../__tests__/registry-states";
import { ApiError, api } from "../../api/client";
import { AuthGate } from "../../app";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import * as readersPlace from "../../lib/readers-place";
import { buildIssuePath } from "../refs/page-routes";
import { issueDetails } from "./issue-read-fixtures";
import "./IssuePage";
import "./NewIssueFrame";
import "../margin/Margin";
import { conversationPage } from "../conversation-tree/tree-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { DETAILS_ATTRIBUTE } from "./details-attribute";
import { KeepNewIssuePage } from "./new-page-parameter";
import { CONTROL_LABELS } from "./page-words";
import { stubReads } from "./slots/stage-fixtures";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const ISSUE = issueDetails();
const KEY = ISSUE.key;
const NEW = "?issue_page=new";
const DRAWER = userPreferenceStorageKey("alice", "issue.drawer");
const PERSON: Actor = { id: "alice", kind: "user" };
const AGENT: Actor = { id: "planner", kind: "session" };
const DAEMON: Actor = { id: `legion-daemon:${ISSUE.project}`, kind: "session" };

const restores: { mockRestore(): void }[] = [];
const held: { navigate?: NavigateFunction } = {};

afterEach(() => {
  cleanup();
  for (const stub of restores.splice(0)) stub.mockRestore();
  window.localStorage.removeItem(DRAWER);
});

function comment(id: string, author: Actor, at: number, reply_to: string | null = null): Comment {
  return {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author,
    body: `The words of ${id}.`,
    created_at: new Date(Date.now() - at * 1000).toISOString(),
    edited_at: null,
    id,
    issue_key: KEY,
    reply_to,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
}

function message(
  id: string,
  author: Actor,
  at: number,
  in_reply_to: string | null = null
): MessageRead["message"] {
  return {
    author,
    body: `The words of ${id}.`,
    broadcast_id: null,
    created_at: new Date(Date.now() - at * 1000).toISOString(),
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to,
    issue_key: KEY,
    reply_block: null,
    target: null,
  };
}

const AGENTS_COMMENT = comment("c-agents", AGENT, 300);
const PERSONS_COMMENT = comment("c-person", PERSON, 240);
const REPLY_TO_PERSON = comment("c-agent-reply", AGENT, 200, PERSONS_COMMENT.id);
const COMMENTS = [AGENTS_COMMENT, PERSONS_COMMENT, REPLY_TO_PERSON];
const DAEMONS_THREAD: MessageRead = {
  message: message("m-daemon", DAEMON, 180),
  replies: [message("m-daemon-reply", AGENT, 120, "m-daemon")],
};
const AGENTS_THREAD: MessageRead = { message: message("m-agents", AGENT, 60), replies: [] };
const MESSAGES = [DAEMONS_THREAD, AGENTS_THREAD];
const EVERY_MESSAGE = MESSAGES.flatMap((one) => [one.message, ...(one.replies ?? [])]);

function Where(): ReactNode {
  const { pathname, search } = useLocation();
  held.navigate = useNavigate();
  return <output data-testid="where">{`${pathname}${search}`}</output>;
}

function drawAt(at: string): { readonly landings: (id: string) => number } {
  const landed: Element[] = [];
  answerRequests(http.get("/api/v2/issues/:key/tree", () => Response.json(conversationPage([]))));
  restores.push(
    ...stubReads(),
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "getCredentialPending").mockResolvedValue(null),
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "getIssue").mockResolvedValue(ISSUE),
    spyOn(api, "getMyState").mockResolvedValue({
      [KEY]: { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 },
    }),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "listComments").mockResolvedValue([...COMMENTS]),
    spyOn(api, "listIssueMessages").mockResolvedValue([...MESSAGES]),
    spyOn(api, "getComment").mockImplementation(async (id) => {
      const found = COMMENTS.find((one) => one.id === id);
      if (found === undefined) throw new Error(`no comment ${id}`);
      return { comment: found, replies: [] };
    }),
    spyOn(api, "getMessage").mockImplementation(async (_key, id) => {
      const found = EVERY_MESSAGE.find((one) => one.id === id);
      if (found === undefined) throw new Error(`no message ${id}`);
      return { message: found, replies: [] };
    }),
    spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage(COMMENTS)),
    spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: "2026-11-05T00:00:00Z",
      limit: 0,
      offset: 0,
      rows: [],
      total: 0,
    }),
    spyOn(api, "listAgents").mockResolvedValue([]),
    spyOn(api, "listAgentStates").mockImplementation(statesOf(() => [])),
    spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] }),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "getHandoffBodies").mockResolvedValue({ bodies: [], left: [] }),
    spyOn(api, "listIssueAskThreads").mockResolvedValue([]),
    spyOn(api, "listAskThreads").mockResolvedValue({ before: null, remaining: 0, threads: [] }),
    spyOn(api, "listMessageThreads").mockResolvedValue({ before: null, remaining: 0, threads: [] }),
    spyOn(api, "getAsk").mockRejectedValue(new ApiError(404, { code: "NOT_FOUND", error: "none" })),
    spyOn(api, "getHandoff").mockRejectedValue(
      new ApiError(404, { code: "NOT_FOUND", error: "none" })
    ),
    spyOn(api, "getIssueCollaborators").mockResolvedValue({
      agents: [],
      issue_key: KEY,
      legion_registry: "ok",
      people: [],
    }),
    spyOn(readersPlace, "placeInView").mockImplementation((element) => {
      landed.push(element);
    })
  );
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[at]}>
        <KeepNewIssuePage>
          <AuthGate />
          <Where />
        </KeepNewIssuePage>
      </MemoryRouter>
    </QueryClientProvider>
  );
  return {
    landings: (id) =>
      landed.filter((element) => element.getAttribute("data-history-item") === id).length,
  };
}

const address = () => new URL(screen.getByTestId("where").textContent ?? "", "http://x").pathname;
const turnIn = (id: string) =>
  document.querySelector<HTMLElement>(`aside[${DETAILS_ATTRIBUTE}] [data-history-item="${id}"]`);

async function settled(): Promise<void> {
  for (let turn = 0; turn < 5; turn += 1) {
    await act(async () => {
      await settle();
      await nextFrame();
    });
  }
}

test.each([
  ["an agent's comment tied to no text", "comment", AGENTS_COMMENT.id],
  ["the root of a thread the Legion daemon began", "message", DAEMONS_THREAD.message.id],
  ["an agent's reply in a thread the Legion daemon began", "message", "m-daemon-reply"],
] as const)(
  "the address of %s opens Details at the whole history with that turn marked, keeps the address, and brings the turn into view once for each following of it",
  async (_, kind, id) => {
    window.localStorage.setItem(DRAWER, "shut");
    const path = buildIssuePath({ id, key: KEY, kind });
    const page = drawAt(`${path}${NEW}`);
    await waitFor(
      () =>
        expect(
          turnIn(id)?.getAttribute("aria-current"),
          `the address marked no turn; the page stands at ${address()}`
        ).toBe("true"),
      { timeout: 5000 }
    );
    expect(address(), "the address of a turn the history holds left for Threads").toBe(path);
    expect(
      screen.queryByRole("button", { name: CONTROL_LABELS.show_history }),
      "the address drew the newest history only"
    ).toBeNull();
    await waitFor(() => expect(page.landings(id), "the turn was not brought into view").toBe(1));
    await settled();
    expect(page.landings(id), "one following of the address landed more than once").toBe(1);
    await act(async () => held.navigate?.(`${path}${NEW}`));
    await waitFor(() =>
      expect(page.landings(id), "a second following of the address did not land again").toBe(2)
    );
    await settled();
    expect(page.landings(id), "the second following landed more than once").toBe(2);
    expect(turnIn(id)?.getAttribute("aria-current")).toBe("true");
    expect(address()).toBe(path);
  }
);

test.each([
  ["a person's comment", "comment", "c-person", "c-person"],
  ["an agent's reply in a thread a person wrote in", "comment", "c-agent-reply", "c-person"],
  ["a message of a thread agents began", "message", "m-agents", "m-agents"],
] as const)("the address of %s still opens its thread in Threads", async (_, kind, id, thread) => {
  drawAt(`${buildIssuePath({ id, key: KEY, kind })}${NEW}`);
  await waitFor(() =>
    expect(address()).toBe(buildIssuePath({ key: KEY, kind: "threads", record: thread }))
  );
  expect(turnIn(id)?.getAttribute("aria-current") ?? null).not.toBe("true");
});
