/** @stack real the Conversation outline names each writer from the source the Inbox names them
 *  from, and the line that says who rejected a proposal, and when, shows less before anything
 *  of it is cut, at 800 and at 390 px */

import { setLiveSessions } from "./agents";
import {
  baseUrl,
  createIssue,
  createProject,
  e2eAgentToken,
  mintAgentToken,
  userHeaders,
} from "./api";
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

async function writeAll(key: string): Promise<{ reply: string; requirement: string }> {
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
    reply: `comment/${replied.id}`,
    requirement: requirement.address.replace(/^dispatch:\/\//, ""),
  };
}

function rowOf(page: Page, id: string): Locator {
  return page.locator(`[data-tree-row="${id}"]`);
}

interface Fit {
  readonly cut: boolean;
  readonly outside: boolean;
  readonly shown: string;
  readonly said: string;
}

async function fitOf(row: Locator): Promise<Fit> {
  return row.locator('[data-tree-state="rejected"]').evaluate((element) => {
    const box = element.getBoundingClientRect();
    const rowElement = element.closest("[data-tree-row]");
    const right = Math.min(
      rowElement?.getBoundingClientRect().right ?? window.innerWidth,
      document.documentElement.clientWidth
    );
    const shown = [...element.childNodes]
      .filter((part) =>
        part instanceof HTMLElement ? getComputedStyle(part).position !== "absolute" : true
      )
      .map((part) => part.textContent ?? "")
      .join("");
    return {
      cut: element.scrollWidth > element.clientWidth + 1,
      outside: box.right > right + 0.5,
      said: element.textContent ?? "",
      shown,
    };
  });
}

const WIDTHS = [
  { height: 900, title: "Name every writer of the log", width: 800 },
  { height: 844, title: "Phone readers name the writers", width: 390 },
] as const;

// SLOW(>=2s): two widths, each an issue written through the API and a page load.
test("the outline names a session by the title its asks carry, and the rejected line is never cut", async ({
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
      const soft = expect.configure({ soft: true });
      const reply = rowOf(page, rows.reply);
      await soft(
        reply.locator('[data-tree-field="by"]'),
        "the session is named as the Inbox names it"
      ).toContainText(TITLE);
      const requirement = rowOf(page, rows.requirement);
      await expect(requirement).toHaveAttribute("data-tree-state", "rejected");
      await expect(requirement.locator('[data-tree-state="rejected"]')).toContainText(PERSON);
      await soft
        .poll(() => fitOf(requirement), { message: "the rejected line fits in its row" })
        .toMatchObject({ cut: false, outside: false, shown: expect.stringMatching(/^rejected/) });
      const fit = await fitOf(requirement);
      expect(fit.said, "a screen reader still hears who rejected it").toContain(PERSON);
    });
  }
});

const SHORT_TITLE = "Architect";

async function deepQuestion(key: string, token: string): Promise<string> {
  let under = `dispatch://${key}`;
  for (let step = 0; step < 5; step += 1) {
    const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
      body: JSON.stringify({ body: `A word of the chain, step ${step + 1}.`, under }),
      headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
      method: "POST",
    });
    expect(response.ok, `a post of the chain: ${await response.clone().text()}`).toBe(true);
    under = `dispatch://${key}/comment/${((await response.json()) as { id: string }).id}`;
  }
  const asked = await fetch(new URL(`/api/v2/issues/${key}/asks`, baseUrl), {
    body: JSON.stringify({
      actor: { ...SESSION, origin: { session_title: SHORT_TITLE } },
      question: "Which reader reads the log first?",
      under,
    }),
    headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(asked.status, `the agent's ask: ${await asked.clone().text()}`).toBe(201);
  return ((await asked.json()) as { readonly id: string }).id;
}

// SLOW(>=2s): one page load at 800 px over a chain six levels deep written through the API.
test("a question six levels deep at 800 px keeps the name and unanswered, and drops the person the agent writes for", async ({
  page,
}) => {
  await setLiveSessions([{ session_id: sessionIds.planner, title: SHORT_TITLE }]);
  await createProject({ key: "DEEPBY", name: "Deep by-lines" });
  const key = (await createIssue({ project: "DEEPBY", title: "A question deep in the tree" })).key;
  const token = await mintAgentToken("tree-by-line", PERSON);
  const id = await deepQuestion(key, token);
  await page.setViewportSize({ height: 900, width: 800 });
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const row = rowOf(page, `ask/${id}`);
  await expect(row).toBeVisible();
  expect(Number(await row.getAttribute("aria-level")), "the question stands six levels deep").toBe(
    6
  );
  const by = row.locator('[data-tree-field="by"]');
  await expect(
    by.locator("[data-agent-name]"),
    "the name of the writer stands in the line"
  ).toBeVisible();
  await expect(by, "the line names the writer and says the question waits").toContainText(
    SHORT_TITLE
  );
  await expect(by).toContainText("unanswered");
  await expect(
    by.locator("[data-agent-attribution]"),
    "the person the agent writes for is the part the narrow line drops"
  ).toBeHidden();
  const drawn = await by.evaluate((element) => (element as HTMLElement).innerText);
  expect(drawn, `no part of (for ${PERSON}) is drawn`).not.toContain(PERSON);
  await expect(row.locator("[data-tree-margin]"), "the kind stays in the margin").toContainText(
    "question"
  );
});
