/** @stack real the Conversation outline draws no writer's name and no time on a row, whoever wrote
 *  it; the head of a row's bullet menu names its writer from the source the Inbox names them from,
 *  and who rejected a proposal, at 1440 and at 390 px */

import { setLiveSessions } from "./agents";
import { baseUrl, createIssue, createProject, e2eAgentToken, userHeaders } from "./api";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";

const TITLE = "Architect of the ordered log";

const PERSON = "a-person-with-a-long-login-name";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

interface Written {
  readonly address: string;
  readonly revision: string;
}

async function asSession(key: string, route: string, body: object): Promise<Response> {
  return fetch(new URL(`/api/v2/issues/${key}/${route}`, baseUrl), {
    body: JSON.stringify(body),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
}

async function personPost(key: string, body: string): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify({ body, under: `dispatch://${key}` }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `the person's post: ${await response.clone().text()}`).toBe(true);
  const written: { readonly id: string } = await response.json();
  return written.id;
}

async function writeAll(
  key: string
): Promise<{ post: string; reply: string; requirement: string }> {
  const post = await personPost(key, "A log whose readers see the writes in order.");
  const under = `dispatch://${key}/comment/${post}`;
  const reply = await asSession(key, "comments", {
    actor: SESSION,
    body: "I read the post and I will ask about the readers.",
    under,
  });
  expect(reply.ok, `the session's reply: ${await reply.clone().text()}`).toBe(true);
  const ask = await asSession(key, "asks", {
    actor: { ...SESSION, origin: { session_title: TITLE } },
    options: [{ label: "One reader" }, { label: "Many readers" }],
    question: "How many readers read the log at once?",
    under,
  });
  expect(ask.status, `the session's ask: ${await ask.clone().text()}`).toBe(201);
  const proposed = await asSession(key, "node-operations", {
    actor: SESSION,
    ops: [{ kind: "requirement", op: "create", text: "Every reader sees every write.", under }],
  });
  expect(proposed.status, `the session's proposal: ${await proposed.clone().text()}`).toBe(200);
  const [requirement] = ((await proposed.json()) as { readonly nodes: readonly Written[] }).nodes;
  if (requirement === undefined) throw new Error("the proposal wrote no node");
  const rejected = await fetch(new URL(`/api/v2/issues/${key}/node-operations`, baseUrl), {
    body: JSON.stringify({
      ops: [{ node: requirement.address, op: "delete", revision: requirement.revision }],
    }),
    headers: { ...(await userHeaders(PERSON)), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(rejected.status, `the person's reject: ${await rejected.clone().text()}`).toBe(200);
  const replied: { readonly id: string } = await reply.json();
  return {
    post: `comment/${post}`,
    reply: `comment/${replied.id}`,
    requirement: requirement.address.replace(/^dispatch:\/\//, ""),
  };
}

function rowOf(page: Page, id: string): Locator {
  return page.locator(`[data-tree-row="${id}"]`);
}

async function menuHead(page: Page, row: Locator, says: string): Promise<void> {
  await row.locator("[data-tree-bullet]").click();
  const head = page.locator("[data-tree-menu-head]");
  await expect(head, "the menu's head names who wrote the row").toContainText(says);
  expect(await head.locator("time").count(), "and says when").toBeGreaterThan(0);
  await page.keyboard.press("Escape");
  await expect(head).toHaveCount(0);
}

async function rejectedFits(row: Locator): Promise<{ cut: boolean; outside: boolean }> {
  return row.locator('[data-tree-label] [data-node-state="rejected"]').evaluate((element) => {
    const box = element.getBoundingClientRect();
    const right = Math.min(
      element.closest("[data-tree-row]")?.getBoundingClientRect().right ?? window.innerWidth,
      document.documentElement.clientWidth
    );
    return { cut: element.scrollWidth > element.clientWidth + 1, outside: box.right > right + 0.5 };
  });
}

const WIDTHS = [
  { height: 900, title: "Name every writer of the log", width: 1440 },
  { height: 844, title: "Phone readers name the writers", width: 390 },
] as const;

// SLOW(>=2s): two widths, each an issue written through the API and a page load.
test("no row draws its writer's name or a time, for the person and for a session; the bullet menu's head names the session by the title its asks carry, and the person who rejected a proposal", async ({
  page,
}) => {
  await setLiveSessions([]);
  await createProject({ key: "NAMED", name: "Named writers" });
  for (const size of WIDTHS) {
    await test.step(`${size.width} px`, async () => {
      await page.setViewportSize({ height: size.height, width: size.width });
      const key = (await createIssue({ project: "NAMED", title: size.title })).key;
      const rows = await writeAll(key);
      await page.goto(`/issues/${key}/conversation?conversation=tree`);
      const post = rowOf(page, rows.post);
      const reply = rowOf(page, rows.reply);
      const requirement = rowOf(page, rows.requirement);
      await expect(requirement).toHaveAttribute("data-tree-state", "rejected");
      await expect(page.locator("[data-tree-row] time"), "no row draws a time").toHaveCount(0);
      for (const [row, writer] of [
        [post, "alice"],
        [reply, TITLE],
        [requirement, PERSON],
      ] as const) {
        expect(await row.innerText(), `no row draws the name ${writer}`).not.toContain(writer);
      }
      await expect(post.locator("[data-tree-fields]"), "nothing stands under a post").toHaveText(
        ""
      );
      await expect(reply.locator("[data-tree-fields]")).toHaveText("");
      await expect(
        requirement.locator('[data-tree-label] [data-node-state="rejected"]')
      ).toHaveText("Rejected");
      expect(await rejectedFits(requirement), "the rejected word fits in its row").toEqual({
        cut: false,
        outside: false,
      });
      await menuHead(page, post, "alice");
      await menuHead(page, reply, TITLE);
      await menuHead(page, requirement, `rejected by ${PERSON}`);
    });
  }
});
