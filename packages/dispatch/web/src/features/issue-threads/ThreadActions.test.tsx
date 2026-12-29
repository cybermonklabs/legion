import { afterEach, expect, jest, spyOn } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { test } from "../../__tests__/unmounting-test";
import { ApiError, api } from "../../api/client";
import { issueQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { Comment, CommentRead, IssueDetails, MyReplyRow } from "../../api/types";
import type { ThreadTurn } from "../inbox/ThreadBody";
import commentBody from "../issue-page/threads/fixtures/comment-head.json";
import { commentQuery } from "../refs/reference-target";
import { useThreadActions } from "./ThreadActions";

const ISSUE = "CORE-1";
const READ = commentBody as unknown as CommentRead;
const ROOT = READ.comment;
const THREAD = { kind: "comment", thread_id: ROOT.id } as MyReplyRow;
const ANCHORED = {
  ...ROOT,
  anchor: {
    artifact_id: "spec",
    block_id: null,
    mark_id: "mark-1",
    orphaned: false,
    quote: "Mirror 1",
    version: 1,
  },
  suggestion: { accepted: null, replace_with: "Mirror 2" },
} as Comment;

afterEach(() => {
  cleanup();
  jest.restoreAllMocks();
});

function turnOf(comment: Comment): ThreadTurn {
  return {
    author: comment.author,
    body: comment.body,
    created_at: comment.created_at,
    deleted: null,
    edited: null,
    id: comment.id,
    issue: ISSUE,
    kind: "comment",
    questionDocument: null,
  };
}

function seeded(root: Comment, issue?: Partial<IssueDetails>): DispatchQueryClient {
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(commentQuery(root.id).queryKey, { ...READ, comment: root });
  if (issue !== undefined) client.setQueryData(issueQuery(ISSUE).queryKey, issue as IssueDetails);
  return client;
}

function Actions({
  thread,
  turn,
}: {
  readonly thread: MyReplyRow;
  readonly turn: ThreadTurn;
}): ReactNode {
  const actions = useThreadActions(ISSUE, thread);
  return <div data-testid="actions">{actions === undefined ? "none" : actions(turn)}</div>;
}

function drawActions(client: DispatchQueryClient, turn = turnOf(ROOT), thread = THREAD) {
  return render(
    <QueryClientProvider client={client}>
      <Actions thread={thread} turn={turn} />
    </QueryClientProvider>
  );
}

test("the root turn of an open comment thread offers Resolve and a resolved one Reopen, each sent for that comment", async () => {
  const user = userEvent.setup();
  const client = seeded(ROOT, { closed_at: null });
  const resolve = spyOn(api, "resolveComment").mockResolvedValue({ ...ROOT, resolved: true });
  const reopen = spyOn(api, "reopenComment").mockResolvedValue(ROOT);
  drawActions(client);
  expect(screen.queryByRole("button", { name: "Reopen" })).toBeNull();
  await user.click(screen.getByRole("button", { name: "Resolve" }));
  await waitFor(() => expect(resolve).toHaveBeenCalledTimes(1));
  expect(resolve.mock.calls[0]?.[0]).toBe(ROOT.id);

  act(() => {
    client.setQueryData(commentQuery(ROOT.id).queryKey, {
      ...READ,
      comment: { ...ROOT, resolved: true },
    });
  });
  expect(screen.queryByRole("button", { name: "Resolve" })).toBeNull();
  await user.click(await screen.findByRole("button", { name: "Reopen" }));
  await waitFor(() => expect(reopen).toHaveBeenCalledTimes(1));
  expect(reopen.mock.calls[0]?.[0]).toBe(ROOT.id);
});

test("an open suggestion offers Accept and Reject in place of Resolve, and each is sent for that comment", async () => {
  const user = userEvent.setup();
  const client = seeded(ANCHORED);
  const accept = spyOn(api, "acceptComment").mockResolvedValue({ ...ANCHORED, lost: false });
  const reject = spyOn(api, "rejectComment").mockResolvedValue(ANCHORED);
  drawActions(client, turnOf(ANCHORED));
  expect(screen.queryByRole("button", { name: "Resolve" })).toBeNull();
  await user.click(screen.getByRole("button", { name: "Accept suggestion" }));
  await waitFor(() => expect(accept).toHaveBeenCalledTimes(1));
  await user.click(screen.getByRole("button", { name: "Reject suggestion" }));
  await waitFor(() => expect(reject).toHaveBeenCalledTimes(1));
  expect([accept.mock.calls[0]?.[0], reject.mock.calls[0]?.[0]]).toEqual([ROOT.id, ROOT.id]);
});

test("a failed Resolve says why beside the button and Retry sends it again", async () => {
  const user = userEvent.setup();
  const client = seeded(ROOT);
  const resolve = spyOn(api, "resolveComment")
    .mockRejectedValueOnce(new ApiError(409, { error: "The comment changed." }))
    .mockResolvedValue({ ...ROOT, resolved: true });
  drawActions(client);
  await user.click(screen.getByRole("button", { name: "Resolve" }));
  expect(await screen.findByRole("alert")).toHaveTextContent("The comment changed.");
  await user.click(screen.getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(resolve).toHaveBeenCalledTimes(2));
  await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
});

test("a reply, a thread of a closed issue and a message thread offer no action", () => {
  const reply = { ...ROOT, id: "reply-1", reply_to: ROOT.id };
  drawActions(seeded(ROOT), turnOf(reply));
  expect(screen.getByTestId("actions").textContent).toBe("");
  cleanup();

  drawActions(seeded(ROOT, { closed_at: "2026-11-26T12:00:00Z" }));
  expect(screen.getByTestId("actions").textContent).toBe("");
  cleanup();

  drawActions(seeded(ROOT), turnOf(ROOT), { kind: "message", thread_id: "m-1" } as MyReplyRow);
  expect(screen.getByTestId("actions").textContent).toBe("none");
});
