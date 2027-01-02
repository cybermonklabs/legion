/** @stack real a thread the reader wrote in is marked read from the Conversation tree: an agent's
 *  reply under the reader's post, below the window as the tree loads, stays unread in the Inbox
 *  through the load, and once j brings the focus to it and it stays on screen for the dwell, the
 *  Inbox holds the thread read */

import { setTimeout as sleep } from "node:timers/promises";

import { DWELL_MS } from "../web/src/features/shell/useDwell";
import {
  baseUrl,
  createIssue,
  createProject,
  e2eAgentToken,
  listMyReplies,
  userHeaders,
} from "./api";
import { sessionIds } from "./session-ids";
import { expect, test } from "./test";

const PROJECT = "READMARKS";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

const POSTS_ABOVE = 30;

const LONG =
  "A reader that holds a lease reads the log in the order it was written, and a reader whose lease ran out reads nothing until it takes a new one; the store refuses a read without a lease.";

async function comment(
  key: string,
  under: string,
  body: string,
  agent: boolean,
  after?: string
): Promise<string> {
  const place = after === undefined ? { body, under } : { after, body, under };
  const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify(agent ? { actor: SESSION, ...place } : place),
    headers: agent
      ? { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" }
      : { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `a comment under ${under}: ${await response.clone().text()}`).toBe(true);
  const written: { readonly id: string } = await response.json();
  return written.id;
}

async function unreadInInbox(key: string, thread: string): Promise<boolean | undefined> {
  const read = await listMyReplies({ issue: key, state: "inbox" }, { login: "alice" });
  return (read.rows ?? []).find((row) => row.thread_id === thread)?.unread;
}

// SLOW(>=2s): thirty-three posts written, a page load, the dwell waited out at load, thirty-two presses of j and the dwell on the reply.
test("tree-thread-read: at 1440 px an agent's reply under the reader's post stays unread in the Inbox while the tree loads with the reply below the window, and once j brings the focus to the reply and it stays on screen for the dwell, the Inbox holds the thread read", async ({
  page,
}) => {
  await createProject({ key: PROJECT, name: "Threads read in the tree" });
  const key = (await createIssue({ project: PROJECT, title: "A log read in order" })).key;
  const above: string[] = [];
  for (let index = 1; index <= POSTS_ABOVE; index += 1) {
    above.push(
      await comment(key, `dispatch://${key}`, `Post ${index} above the thread. ${LONG}`, true)
    );
  }
  const post = await comment(
    key,
    `dispatch://${key}`,
    "Should the log keep its order across a restart?",
    false
  );
  const reply = await comment(
    key,
    `dispatch://${key}/comment/${post}`,
    "It does: each reader takes its lease again after a restart.",
    true
  );
  const first = await comment(
    key,
    `dispatch://${key}`,
    "The newest post, placed first in the tree.",
    true,
    `dispatch://${key}`
  );
  await expect
    .poll(() => unreadInInbox(key, post), {
      message: "the agent's reply left the reader's thread read in the Inbox",
    })
    .toBe(true);

  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const tree = page.getByRole("tree", { name: "Conversation tree" });
  const replyRow = tree.locator(`[data-tree-row="comment/${reply}"]`);
  await expect(
    tree.locator(`[data-tree-row="comment/${first}"]`),
    "the tree did not open on the newest post, first in the tree"
  ).toBeFocused();
  await expect(replyRow, "the tree draws no row of the agent's reply").toHaveCount(1);
  await expect(replyRow, "the reply is in the window as the tree loads").not.toBeInViewport();
  await sleep(2 * DWELL_MS);
  expect(
    await unreadInInbox(key, post),
    "the thread was marked read before its reply came into the window"
  ).toBe(true);

  for (const next of [...above, post, reply]) {
    await page.keyboard.press("j");
    await expect(
      tree.locator(`[data-tree-row="comment/${next}"]`),
      `j did not bring the focus to the row of comment ${next}`
    ).toBeFocused();
  }
  await expect(replyRow, "the reply j focused is not in the window").toBeInViewport();
  await expect
    .poll(() => unreadInInbox(key, post), {
      message: "the reply on screen for the dwell did not mark the thread read in the Inbox",
    })
    .toBe(false);
});
