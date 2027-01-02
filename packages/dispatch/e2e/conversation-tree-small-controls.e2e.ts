/** @stack real the Conversation outline's small controls: the Retry of a first read of the tree that
 *  failed keeps the focus while its read is out, says it is busy and unavailable, and asks once; and
 *  no element of the tree carries a title tooltip, the Contents counts of requirements included,
 *  which carry their words as their names */

import { baseUrl, createIssue, createProject, e2eAgentToken, userHeaders } from "./api";
import { nextFrames } from "./frames";
import { sessionIds } from "./session-ids";
import { expect, type Route, test } from "./test";

const PROJECT = "SMALL";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

test.beforeEach(async () => {
  await createProject({ key: PROJECT, name: "The outline's small controls" });
});

async function send(path: string, body: object, as: "session" | "alice"): Promise<Response> {
  const headers =
    as === "session" ? { Authorization: `Bearer ${e2eAgentToken}` } : await userHeaders(as);
  return fetch(new URL(path, baseUrl), {
    body: JSON.stringify(as === "session" ? { actor: SESSION, ...body } : body),
    headers: { ...headers, "Content-Type": "application/json" },
    method: "POST",
  });
}

async function comment(key: string, body: string): Promise<string> {
  const response = await send(
    `/api/v2/issues/${key}/comments`,
    { body, under: `dispatch://${key}` },
    "alice"
  );
  expect(response.ok, `a post: ${await response.clone().text()}`).toBe(true);
  const written: { readonly id: string } = await response.json();
  return written.id;
}

async function ask(key: string, under: string, question: string): Promise<string> {
  const response = await send(
    `/api/v2/issues/${key}/asks`,
    { options: [{ label: "Yes" }, { label: "No" }], question, under },
    "session"
  );
  expect(response.status, `a session's question: ${await response.clone().text()}`).toBe(201);
  const written: { readonly id: string } = await response.json();
  return written.id;
}

async function answer(id: string): Promise<void> {
  const response = await send(
    `/api/v1/asks/${id}/answer`,
    { expected_edited_at: null, selected: [], text: "The first, for now." },
    "alice"
  );
  expect(response.ok, `an answer: ${await response.clone().text()}`).toBe(true);
}

async function propose(key: string, under: string, text: string): Promise<void> {
  const response = await send(
    `/api/v2/issues/${key}/node-operations`,
    { ops: [{ kind: "requirement", op: "create", text, under }] },
    "session"
  );
  expect(response.status, `a proposal: ${await response.clone().text()}`).toBe(200);
}

// SLOW(>=2s): one page load whose first read of the tree fails after its retries, and a held read.
test("tree-retry-busy: the Retry of a first read of the tree that failed keeps the focus while its read is out, says it is busy and unavailable, and asks once", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const key = (await createIssue({ project: PROJECT, title: "A tree read again" })).key;
  const post = await comment(key, "A store whose readers agree.");
  const tree = (url: URL) => url.pathname === `/api/v2/issues/${key}/tree`;
  const refuse = (route: Route) =>
    route.fulfill({ json: { code: "INTERNAL", error: "read unavailable" }, status: 500 });
  await page.route(tree, refuse);
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const line = page.getByRole("alert").filter({ hasText: "The tree could not be read." });
  const retry = line.getByRole("button", { exact: true, name: "Retry" });
  await expect(retry, "the refused read draws no Retry").toBeVisible();
  await expect(retry, "the Retry says it is busy before it is pressed").not.toHaveAttribute(
    "aria-busy"
  );
  await expect(retry, "the Retry is unavailable before it is pressed").not.toHaveAttribute(
    "aria-disabled"
  );

  let asked = 0;
  const answer = Promise.withResolvers<void>();
  await page.unroute(tree, refuse);
  await page.route(tree, async (route) => {
    asked += 1;
    await answer.promise;
    await route.continue();
  });
  await retry.focus();
  await page.keyboard.press("Enter");
  await expect.poll(() => asked, { message: "Retry does not ask the read again" }).toBe(1);
  await expect(
    retry,
    "the Retry left the page or lost the focus while its read is out"
  ).toBeFocused();
  await expect(retry, "a Retry whose read is out does not say it is busy").toHaveAttribute(
    "aria-busy",
    "true"
  );
  await expect(retry, "a Retry whose read is out does not say it is unavailable").toHaveAttribute(
    "aria-disabled",
    "true"
  );
  await page.keyboard.press("Enter");
  await nextFrames(page);
  expect(asked, "a second press of a held Retry asked the read again").toBe(1);
  await expect(retry, "a second press moved the focus off the held Retry").toBeFocused();

  answer.resolve();
  await expect(line, "the failed read's line stays once the read answered").toHaveCount(0);
  await expect(page.locator(`[data-tree-row="comment/${post}"]`)).toBeVisible();
});

// SLOW(>=2s): one page load of a post, a question under it and a requirement under the question.
test("tree-contents-no-title: no element of the tree carries a title tooltip, and each Contents count of requirements is named by its words", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const key = (await createIssue({ project: PROJECT, title: "A count with its words" })).key;
  const post = await comment(key, "A store whose readers agree.");
  const question = await ask(key, `dispatch://${key}/comment/${post}`, "Which way first?");
  await answer(question);
  await propose(key, `dispatch://${key}/ask/${question}`, "Each reader reads its own lease.");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const tab = page.getByTestId("tree-tab");
  const contents = tab.locator("aside").getByRole("navigation", { name: "Contents" });
  const entries = [`comment/${post}`, `ask/${question}/answer`].map((id) =>
    contents.locator(`[data-tree-map="${id}"]`)
  );
  for (const entry of entries) {
    await expect(entry, "the entry draws no count of one requirement").toHaveText(/1$/);
  }

  expect(
    await tab.evaluate((drawn) =>
      [...drawn.querySelectorAll("[title]")].map((each) => each.getAttribute("title") ?? "")
    ),
    "an element of the tree carries a title tooltip, which a reader on a phone or on the keyboard never sees"
  ).toEqual([]);
  for (const entry of entries) {
    await expect(
      entry.getByRole("img", { exact: true, name: "1 requirement" }),
      "the count of requirements has no words as its name"
    ).toHaveText("1");
  }
});
