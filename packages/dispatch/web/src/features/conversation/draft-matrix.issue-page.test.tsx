import { beforeAll, expect, type Mock, spyOn, test } from "bun:test";
import { type MutationKey, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter, Route, Routes, useLocation, useNavigate } from "react-router-dom";

import { commentThreadPage } from "../../__tests__/comment-fixture";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import {
  alice,
  BODY,
  commentA,
  commentB,
  expectedBack,
  HELD,
  type Held,
  listTurn,
  newQueryClient,
  noteIn,
  REFUSAL,
  REFUSED_NOTE,
  STOPPED_NOTES,
} from "../../__tests__/draft-matrix-fixture";
import { answerRequests } from "../../__tests__/network";
import { sentRequest, stopSend } from "../../__tests__/stop-late-write";
import { api } from "../../api/client";
import type { Comment, IssueDetails } from "../../api/types";
import { DocumentRuntime } from "../doc/runtime";
import { IssuePage } from "../issue-page/IssuePage";
import { MarginProvider } from "../margin/margin-context";
import {
  DESKTOP_WIDTH,
  issue,
  PHONE_WIDTH,
  specArtifact,
  stubViewport,
} from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { commentQuery } from "../refs/reference-target";
import { KeymapProvider } from "../shell/KeymapProvider";
import type { SentRequest } from "./send-request";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const DOCKED_KEY: MutationKey = ["conversation-composer", "CORE-1"];
const THREAD_KEY: MutationKey = ["conversation-composer", "CORE-1", "phone-thread"];
const THREADS_ROOT_KEY: MutationKey = ["threads-root-post", "CORE-1", "comment"];

const otherIssue: IssueDetails = {
  ...issue,
  artifacts: [{ ...specArtifact, id: "artifact-2", issue_key: "CORE-2", ref_key: "CORE-2/spec" }],
  key: "CORE-2",
  number: 2,
  primary_artifact_id: "artifact-2",
  title: "Second issue",
};

const ownedComment: Comment = {
  ...commentA,
  body: "Comment on the other issue",
  id: "comment-other",
  issue_key: otherIssue.key,
};

function request(replyToA: boolean): SentRequest {
  return sentRequest(
    BODY,
    replyToA ? { actor: alice, excerpt: "Comment A", id: commentA.id, parentKind: "comment" } : null
  );
}

type IssueWritingTab = "conversation" | "threads";

function Travel({ tab }: { readonly tab: IssueWritingTab }): ReactNode {
  const navigate = useNavigate();
  const { pathname } = useLocation();
  return (
    <>
      <button
        onClick={() => navigate(buildIssuePath({ key: otherIssue.key, kind: tab }))}
        type="button"
      >
        Open the other issue
      </button>
      <button onClick={() => navigate(buildIssuePath({ key: issue.key, kind: tab }))} type="button">
        Back to the first issue
      </button>
      <button
        onClick={() => navigate(buildIssuePath({ key: issue.key, kind: "activity" }))}
        type="button"
      >
        Open the Activity tab
      </button>
      <button
        onClick={() =>
          navigate(buildIssuePath({ id: ownedComment.id, key: issue.key, kind: "comment" }))
        }
        type="button"
      >
        Follow the wrong-owner link
      </button>
      <output data-testid="current-route">{pathname}</output>
    </>
  );
}

interface Page {
  readonly createComment: Mock<typeof api.createComment>;
  readonly getComment: Mock<typeof api.getComment>;
  readonly restore: () => void;
  readonly user: UserEvent;
}

async function openIssuePage(
  phone: boolean,
  stopped?: { readonly key: MutationKey; readonly request: SentRequest },
  ownerRedirect = false,
  tab: IssueWritingTab = "conversation"
): Promise<Page> {
  const user = userEvent.setup();
  const queryClient = newQueryClient();
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  if (ownerRedirect) {
    queryClient.setQueryData(commentQuery(ownedComment.id).queryKey, {
      comment: ownedComment,
      replies: [],
    });
  }
  const getComment = spyOn(api, "getComment");
  const state = { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 };
  const reads = [
    getComment,
    spyOn(api, "getIssue").mockImplementation(async (key) =>
      key === otherIssue.key ? otherIssue : issue
    ),
    spyOn(api, "getMyState").mockResolvedValue({ "CORE-1": state, "CORE-2": state }),
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "listIssueAskThreads").mockResolvedValue([]),
    spyOn(api, "listAskThreads").mockResolvedValue({ before: null, remaining: 0, threads: [] }),
    spyOn(api, "listMessageThreads").mockResolvedValue({ before: null, remaining: 0, threads: [] }),
    spyOn(api, "listComments").mockImplementation(async (key) =>
      key === issue.key
        ? [commentA, commentB]
        : ownerRedirect && key === otherIssue.key
          ? [ownedComment]
          : []
    ),
    spyOn(api, "listCommentThreads").mockImplementation(async (key) =>
      commentThreadPage(
        key === issue.key
          ? [commentA, commentB]
          : ownerRedirect && key === otherIssue.key
            ? [ownedComment]
            : []
      )
    ),
    spyOn(api, "listIssueMessages").mockResolvedValue([]),
    spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: commentA.created_at,
      limit: 100,
      offset: 0,
      rows: [],
      total: 0,
    }),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "listAgents").mockResolvedValue([]),
    spyOn(api, "getIssueSubscribers").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
  ];
  answerRequests(
    http.get("/api/v1/projects/:project/architecture-sources", () => Response.json([]))
  );
  const createComment = spyOn(api, "createComment");
  if (stopped !== undefined) {
    await stopSend(queryClient, stopped.key, stopped.request, [createComment]);
  }
  createComment.mockRejectedValue(REFUSAL);
  const restoreViewport = stubViewport(phone ? PHONE_WIDTH : DESKTOP_WIDTH);
  const runtime = fakeDocumentRuntime();
  const view = render(
    <MemoryRouter
      future={{ v7_relativeSplatPath: true, v7_startTransition: true }}
      initialEntries={[buildIssuePath({ key: issue.key, kind: tab })]}
    >
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <DocumentRuntime.Provider value={runtime.runtime}>
            <MarginProvider>
              <Travel tab={tab} />
              <Routes>
                <Route element={<IssuePage />} path="/issues/:key/*" />
              </Routes>
            </MarginProvider>
          </DocumentRuntime.Provider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  if (tab === "conversation") await listed();
  else await screen.findByRole("button", { name: "New comment", exact: true });
  return {
    createComment,
    getComment,
    restore: () => {
      view.unmount();
      restoreViewport();
      createComment.mockRestore();
      for (const read of reads) read.mockRestore();
    },
    user,
  };
}

async function listed(): Promise<void> {
  await waitFor(() =>
    expect(document.querySelector('[data-turn="comment:comment-b"]')).not.toBe(null)
  );
}

async function leaveTheIssueAndComeBack(user: UserEvent, ownerRedirect = false): Promise<void> {
  await user.click(
    screen.getByRole("button", {
      name: ownerRedirect ? "Follow the wrong-owner link" : "Open the other issue",
    })
  );
  await waitFor(() => expect(document.querySelector('[data-turn="comment:comment-a"]')).toBe(null));
  if (ownerRedirect) {
    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe(
        buildIssuePath({ id: ownedComment.id, key: otherIssue.key, kind: "comment" })
      )
    );
    await screen.findAllByText(ownedComment.body);
    expect(listTurn(ownedComment.id)).toHaveAttribute("aria-current", "true");
    expect(screen.queryByDisplayValue(BODY)).toBe(null);
    expect(screen.queryByText(REFUSED_NOTE)).toBe(null);
    expect(screen.queryByText(STOPPED_NOTES.comment)).toBe(null);
  } else {
    await screen.findByText("No conversations yet.");
  }
  await user.click(screen.getByRole("button", { name: "Back to the first issue" }));
  await listed();
}

async function followOwnerRedirectAndComeBack(user: UserEvent): Promise<void> {
  const composer = screen.getByRole("form", { name: "Comment composer" });
  await leaveTheIssueAndComeBack(user, true);
  expect(composer.isConnected).toBe(false);
}

async function sendAfterOwnerRedirect(
  page: Page,
  composer: HTMLElement,
  held: Held,
  replyToA: boolean,
  attempts: Parameters<typeof api.createComment>[]
): Promise<void> {
  expect(page.getComment).not.toHaveBeenCalled();
  expect(page.createComment.mock.calls).toEqual(attempts);
  await page.user.click(
    within(composer).getByRole("button", { name: held === "typed" ? "Send" : "Retry" })
  );
  await waitFor(() => expect(page.createComment).toHaveBeenCalledTimes(attempts.length + 1));
  const sent = page.createComment.mock.calls.at(-1);
  expect(sent).toEqual([
    issue.key,
    replyToA ? { body: BODY, reply_to: commentA.id } : { anchor: undefined, body: BODY },
    expect.objectContaining({ key: expect.any(String) }),
  ]);
  if (held !== "typed") {
    const previousKey = attempts.at(-1)?.[2]?.key;
    expect(previousKey).toEqual(expect.any(String));
    if (held === "stopped") expect(sent?.[2]?.key).toBe(previousKey);
    else expect(sent?.[2]?.key).not.toBe(previousKey);
  }
  await within(composer).findByText(REFUSED_NOTE);
}

async function openAnotherTabAndComeBack(user: UserEvent): Promise<void> {
  await user.click(screen.getByRole("button", { name: "Open the Activity tab" }));
  await waitFor(() =>
    expect(document.getElementById("issue-conversation-panel")?.hidden).toBe(true)
  );
  await user.click(screen.getByRole("button", { name: "Back to the first issue" }));
  await waitFor(() =>
    expect(document.getElementById("issue-conversation-panel")?.hidden).toBe(false)
  );
}

const docked = () => screen.getByRole("form", { name: "Comment composer" });
const dockedField = () =>
  within(docked()).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });

async function holdInDocked(page: Page, held: Held): Promise<void> {
  if (held === "stopped") {
    await waitFor(() => expect(noteIn(docked())).toBe("stopped"));
    return;
  }
  await page.user.click(dockedField());
  await page.user.paste(BODY);
  if (held === "refused") {
    await page.user.click(within(docked()).getByRole("button", { name: "Send" }));
    await within(docked()).findByText(REFUSED_NOTE);
  }
}

const stoppedDocked = (held: Held) =>
  held === "stopped" ? { key: DOCKED_KEY, request: request(false) } : undefined;

const DOCKED_MOVES = [
  { move: leaveTheIssueAndComeBack, name: "issue left, then back" },
  { move: openAnotherTabAndComeBack, name: "another tab, then back" },
  { move: followOwnerRedirectAndComeBack, name: "owner redirect, then back" },
] as const;

for (const { move, name } of DOCKED_MOVES) {
  for (const held of HELD) {
    test(`docked composer · ${name} · ${held}`, async () => {
      const page = await openIssuePage(
        false,
        stoppedDocked(held),
        move === followOwnerRedirectAndComeBack
      );
      try {
        await holdInDocked(page, held);
        const attempts = page.createComment.mock.calls.slice();
        await move(page.user);
        expect({ note: noteIn(docked()), text: dockedField().value }).toEqual(expectedBack(held));
        if (move === followOwnerRedirectAndComeBack) {
          await sendAfterOwnerRedirect(page, docked(), held, false, attempts);
        }
      } finally {
        page.restore();
      }
    });
  }
}

for (const held of ["stopped", "refused"] as const) {
  test(`new comment · issue left, then back · ${held} · open again with no press`, async () => {
    const stopped =
      held === "stopped" ? { key: THREADS_ROOT_KEY, request: request(false) } : undefined;
    const page = await openIssuePage(false, stopped, false, "threads");
    try {
      if (held === "refused") {
        await page.user.click(screen.getByRole("button", { name: "New comment", exact: true }));
      }
      await holdInDocked(page, held);
      const box = screen.getByRole("region", { name: "New comment", exact: true });
      expect(within(box).getByRole("form", { name: "Comment composer" })).toBe(docked());
      await page.user.click(screen.getByRole("button", { name: "Open the other issue" }));
      await screen.findByRole("heading", { level: 1, name: otherIssue.title });
      expect(screen.queryByRole("region", { name: "New comment", exact: true })).toBeNull();
      await page.user.click(screen.getByRole("button", { name: "Back to the first issue" }));
      const restored = await screen.findByRole("region", { name: "New comment", exact: true });
      expect(within(restored).getByRole("form", { name: "Comment composer" })).toBe(docked());
      expect({ note: noteIn(docked()), text: dockedField().value }).toEqual(expectedBack(held));
    } finally {
      page.restore();
    }
  });
}

async function replyToA(user: UserEvent): Promise<HTMLElement> {
  await user.click(within(listTurn(commentA.id)).getByRole("button", { name: "Reply" }));
  return screen.findByRole("dialog", { name: "Thread" });
}

const threadField = (dialog: HTMLElement) =>
  within(dialog).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });

async function holdInThreadA(page: Page, held: Held): Promise<void> {
  const dialog = await replyToA(page.user);
  if (held === "stopped") {
    expect(noteIn(dialog)).toBe("stopped");
    return;
  }
  await page.user.click(threadField(dialog));
  await page.user.paste(BODY);
  if (held === "refused") {
    await page.user.click(within(dialog).getByRole("button", { name: "Send" }));
    await within(dialog).findByText(REFUSED_NOTE);
  }
}

const stoppedThread = (held: Held) =>
  held === "stopped" ? { key: THREAD_KEY, request: request(true) } : undefined;

async function threadAOnReturn(user: UserEvent): Promise<HTMLElement> {
  return screen.queryByRole("dialog", { name: "Thread" }) ?? replyToA(user);
}

for (const { move, name } of DOCKED_MOVES) {
  for (const held of HELD) {
    test(`phone thread · ${name} · ${held}`, async () => {
      const page = await openIssuePage(
        true,
        stoppedThread(held),
        move === followOwnerRedirectAndComeBack
      );
      try {
        await holdInThreadA(page, held);
        const attempts = page.createComment.mock.calls.slice();
        await move(page.user);
        const dialog = await threadAOnReturn(page.user);
        expect({ note: noteIn(dialog), text: threadField(dialog).value }).toEqual(
          expectedBack(held)
        );
        if (move === followOwnerRedirectAndComeBack) {
          await sendAfterOwnerRedirect(page, dialog, held, true, attempts);
        }
      } finally {
        page.restore();
      }
    });
  }
}
