/** @stack real the person's acts in the Conversation outline keep their place: after Answer the
 *  focus stays on the answer while a session's proposals arrive under it, keys alone choose an
 *  option and send it, Ctrl+Z takes back the person's own post, no state word is cut seven
 *  levels down at 800 and 390 px, a session's own title names its rows, and the tree mode's
 *  views carry no margin */

import { setLiveSessions } from "./agents";
import { baseUrl, createIssue, createProject, e2eAgentToken, userHeaders } from "./api";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";

const PROJECT = "ACTS";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

const PERSON = "a-person-with-a-long-login-name";

const OPTIONS = ["The first way", "The second way", "The third way"] as const;

interface Written {
  readonly address: string;
  readonly revision: string;
}

interface ReadNode {
  readonly kind: string;
  readonly id: string;
  readonly state: string;
  readonly author?: readonly {
    readonly kind: string;
    readonly id: string;
    readonly origin?: { readonly session_title?: string };
  }[];
  readonly answer?: { readonly selected?: readonly string[]; readonly text?: string } | null;
}

let made = false;

test.beforeEach(() => {
  made = false;
});

async function newIssue(title: string): Promise<string> {
  if (!made) {
    await createProject({ key: PROJECT, name: "Acts that keep their place" });
    made = true;
  }
  return (await createIssue({ project: PROJECT, title })).key;
}

async function send(path: string, body: object, as: "session" | string): Promise<Response> {
  const headers =
    as === "session" ? { Authorization: `Bearer ${e2eAgentToken}` } : await userHeaders(as);
  return fetch(new URL(path, baseUrl), {
    body: JSON.stringify(as === "session" ? { actor: SESSION, ...body } : body),
    headers: { ...headers, "Content-Type": "application/json" },
    method: "POST",
  });
}

async function comment(key: string, under: string, body: string, as = "alice"): Promise<string> {
  const response = await send(`/api/v2/issues/${key}/comments`, { body, under }, as);
  expect(response.ok, `a comment under ${under}: ${await response.clone().text()}`).toBe(true);
  return ((await response.json()) as { readonly id: string }).id;
}

async function ask(
  key: string,
  under: string,
  question: string,
  options: readonly string[]
): Promise<string> {
  const response = await send(
    `/api/v2/issues/${key}/asks`,
    { options: options.map((label) => ({ label })), question, under },
    "session"
  );
  expect(response.status, `a session's ask: ${await response.clone().text()}`).toBe(201);
  return ((await response.json()) as { readonly id: string }).id;
}

async function operate(key: string, op: object, as: "session" | string): Promise<Written> {
  const response = await send(`/api/v2/issues/${key}/node-operations`, { ops: [op] }, as);
  expect(response.status, `a node operation: ${await response.clone().text()}`).toBe(200);
  const [written] = ((await response.json()) as { readonly nodes: readonly Written[] }).nodes;
  if (written === undefined) throw new Error("the operation wrote no node");
  return written;
}

function propose(key: string, under: string, text: string): Promise<Written> {
  return operate(key, { kind: "requirement", op: "create", text, under }, "session");
}

async function readNodes(key: string): Promise<readonly ReadNode[]> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/tree?view=conversation`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the conversation read: ${await response.clone().text()}`).toBe(200);
  return ((await response.json()) as { readonly nodes: readonly ReadNode[] }).nodes;
}

function rowOf(page: Page, id: string): Locator {
  return page.locator(`[data-tree-row="${id}"]`);
}

function nodeRow(address: string): string {
  return address.replace(/^dispatch:\/\//, "");
}

async function topOf(row: Locator): Promise<number> {
  return row.evaluate((element) => element.getBoundingClientRect().top);
}

async function cutWords(row: Locator): Promise<readonly string[]> {
  return row.evaluate((element) => {
    const fields = element.querySelector("[data-tree-fields]");
    if (fields === null) return ["the row draws no fields"];
    const right = Math.min(
      fields.getBoundingClientRect().right,
      element.getBoundingClientRect().right,
      document.documentElement.clientWidth
    );
    const unseen = (from: Element | null): boolean => {
      for (let each = from; each !== null && each !== element; each = each.parentElement) {
        const style = getComputedStyle(each);
        if (style.display === "none" || style.visibility === "hidden") return true;
        if (style.textOverflow === "ellipsis") return true;
        const tiny = Number.parseFloat(style.width) <= 1 && style.overflow === "hidden";
        if (style.position === "absolute" && tiny) return true;
      }
      return false;
    };
    const cut: string[] = [];
    const walker = document.createTreeWalker(fields, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const words = node.textContent?.trim() ?? "";
      if (words === "" || unseen(node.parentElement)) continue;
      const range = document.createRange();
      range.selectNodeContents(node);
      if ([...range.getClientRects()].some((box) => box.width > 0 && box.right > right + 0.5)) {
        cut.push(words);
      }
    }
    return cut;
  });
}

// SLOW(>=2s): one page load; a person answers by mouse while a session writes two proposals.
test("tree-answer-focus: after Answer the focus stays on the answer row, and the session's proposals arriving under it move nothing", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("Answer and keep the place");
  const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const id = await ask(key, `dispatch://${key}/comment/${post}`, "Which way first?", OPTIONS);
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const question = rowOf(page, `ask/${id}`);
  await question.locator("[data-tree-options] li").filter({ hasText: OPTIONS[0] }).click();
  const field = question.locator("[data-ask-answer]");
  await expect(field).toBeFocused();
  await field.fill("The first, for now.");
  await question.locator("[data-ask-answer-form] button[type=submit]").click();
  const answer = rowOf(page, `ask/${id}/answer`);
  await expect(answer).toBeVisible();
  await expect(answer, "the answer row has the focus after Answer").toBeFocused();
  await expect(answer).toHaveAttribute("aria-selected", "true");
  const before = await topOf(answer);
  const under = `dispatch://${key}/ask/${id}`;
  const first = await propose(key, under, "Readers agree on the first way.");
  const second = await propose(key, under, "A reader that lags says so.");
  await expect(rowOf(page, nodeRow(first.address))).toBeVisible();
  await expect(rowOf(page, nodeRow(second.address))).toBeVisible();
  await page.waitForTimeout(300);
  expect(Math.abs((await topOf(answer)) - before), "the answer row did not move").toBeLessThan(1);
  await expect(answer, "the focus stays on the answer row").toBeFocused();
  const proposal = rowOf(page, nodeRow(first.address));
  await proposal.getByRole("button", { exact: true, name: "Accept" }).click();
  await expect(proposal).toHaveAttribute("data-tree-state", "settled");
  await expect(proposal, "Accept by mouse leaves the focus on its row").toBeFocused();
});

// SLOW(>=2s): one page load, answered with keys only.
test("tree-keys-option: keys alone open the answer, choose the first of three options and send it, and the views in tree mode carry no margin", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("Choose by keys alone");
  const post = await comment(key, `dispatch://${key}`, "A queue that keeps its order.");
  const id = await ask(
    key,
    `dispatch://${key}/comment/${post}`,
    "Which way should it keep?",
    OPTIONS
  );
  for (const view of ["spec", "verification", "decisions"]) {
    await page.goto(`/issues/${key}/${view}?conversation=tree`);
    await expect(page.locator(`#issue-${view}-panel`)).toBeVisible();
    await expect(
      page.getByText(/^Review \(\d+\)$/),
      `the ${view} view in tree mode has no margin drawer`
    ).toHaveCount(0);
  }
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const question = rowOf(page, `ask/${id}`);
  await expect(question).toBeFocused();
  await page.keyboard.press("Enter");
  const field = question.locator("[data-ask-answer]");
  await expect(field).toBeFocused();
  const radio = (name: string) => question.getByRole("radio", { name });
  await page.keyboard.press("Shift+Tab");
  await expect(radio(OPTIONS[0]), "Shift+Tab reaches the first option").toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(radio(OPTIONS[1])).toBeFocused();
  await expect(radio(OPTIONS[1])).toHaveAttribute("aria-checked", "true");
  await page.keyboard.press("ArrowUp");
  await expect(radio(OPTIONS[0])).toBeFocused();
  await expect(radio(OPTIONS[0])).toHaveAttribute("aria-checked", "true");
  await expect(question, "the arrows stay in the question").toHaveAttribute(
    "aria-selected",
    "true"
  );
  await page.keyboard.press("Tab");
  await expect(field).toBeFocused();
  await page.keyboard.press("Control+Enter");
  await expect
    .poll(
      async () =>
        (await readNodes(key)).find((node) => node.kind === "ask" && node.id === id)?.answer
          ?.selected ?? [],
      { message: "the stored answer chose the first option" }
    )
    .toEqual([OPTIONS[0]]);
});

// SLOW(>=2s): one page load; the person writes a post, a session writes under it, Ctrl+Z.
test("tree-undo-post: Ctrl+Z takes back the person's own post even with a session's proposals under it", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  const key = await newIssue("Take back a post");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const words = "A post the person takes back.";
  await expect(page.getByRole("textbox", { name: "Row words" })).toBeFocused();
  await page.keyboard.type(words);
  await page.keyboard.press("Escape");
  let post = "";
  await expect
    .poll(async () => {
      post = (await readNodes(key)).find((node) => node.kind === "comment")?.id ?? "";
      return post;
    })
    .not.toBe("");
  const postRow = rowOf(page, `comment/${post}`);
  await expect(postRow).toBeVisible();
  const under = `dispatch://${key}/comment/${post}`;
  const first = await propose(key, under, "The post holds a first requirement.");
  const second = await propose(key, under, "The post holds a second requirement.");
  await expect(rowOf(page, nodeRow(second.address))).toBeVisible();
  await expect(postRow, "the saved post keeps the focus while proposals arrive").toBeFocused();
  await page.keyboard.press("Control+z");
  await expect(postRow, "the post is taken back").toHaveAttribute("data-tree-state", "deleted");
  await expect(rowOf(page, nodeRow(first.address))).toBeVisible();
  await expect
    .poll(async () => (await readNodes(key)).find((node) => node.id === post)?.state)
    .toBe("deleted");
});

const DEPTHS = [
  { height: 900, title: "Seven levels at a desk", width: 800 },
  { height: 844, title: "Seven levels on a phone", width: 390 },
] as const;

test.describe("signed in with a long login", () => {
  test.use({ signedIn: PERSON });

  // SLOW(>=2s): two widths, each an issue seven levels deep and a page load.
  test("tree-depth-words: seven levels down, no state word and no kind word is cut, at 800 and 390 px", async ({
    page,
  }) => {
    await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect of the deep log" }]);
    for (const size of DEPTHS) {
      await test.step(`${size.width} px`, async () => {
        await page.setViewportSize({ height: size.height, width: size.width });
        const key = await newIssue(size.title);
        let under = `dispatch://${key}`;
        for (let level = 1; level <= 6; level += 1) {
          under = `dispatch://${key}/comment/${await comment(key, under, `Level ${level}.`)}`;
        }
        const proposed = await propose(key, under, "This one waits.");
        const accepted = await propose(key, under, "This one is accepted.");
        await operate(key, { node: accepted.address, op: "settle" }, PERSON);
        const rejected = await propose(key, under, "This one is rejected by a long name.");
        await operate(key, { node: rejected.address, op: "delete" }, PERSON);
        const onPage = await propose(key, under, "This one is rejected on the page.");
        const open = await ask(key, under, "Is this one open?", []);
        const closed = await ask(key, under, "Is this one closed?", []);
        const resolved = await send(
          `/api/v1/asks/${closed}/resolve`,
          { kind: "resolved", reason: "Answered elsewhere." },
          "session"
        );
        expect(resolved.ok, `the session closes its ask: ${await resolved.clone().text()}`).toBe(
          true
        );
        const gone = await comment(key, under, "A post deleted at once.");
        await comment(key, `dispatch://${key}/comment/${gone}`, "A reply that keeps it drawn.");
        const deleted = await fetch(new URL(`/api/v2/comments/${gone}`, baseUrl), {
          body: "{}",
          headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
          method: "DELETE",
        });
        expect(deleted.ok, `the person deletes the post: ${await deleted.clone().text()}`).toBe(
          true
        );
        await page.goto(`/issues/${key}/conversation?conversation=tree`);
        const pageRow = rowOf(page, nodeRow(onPage.address));
        await pageRow.getByRole("button", { exact: true, name: "Reject" }).click();
        await expect(pageRow).toHaveAttribute("data-tree-state", "rejected");
        await expect(pageRow.locator('[data-tree-state="rejected"]')).toContainText(PERSON);
        const rows: Record<string, Locator> = {
          accepted: rowOf(page, nodeRow(accepted.address)),
          closed: rowOf(page, `ask/${closed}`),
          deleted: rowOf(page, `comment/${gone}`),
          open: rowOf(page, `ask/${open}`),
          "page-rejected": pageRow,
          proposed: rowOf(page, nodeRow(proposed.address)),
          rejected: rowOf(page, nodeRow(rejected.address)),
        };
        await expect(rows.deleted ?? pageRow).toHaveAttribute("data-tree-state", "deleted");
        const soft = expect.configure({ soft: true });
        for (const [name, row] of Object.entries(rows)) {
          await expect(row, `${name} is drawn`).toBeVisible();
          await soft(row, `${name} stands seven levels down`).toHaveAttribute("aria-level", "7");
          await soft
            .poll(() => cutWords(row), { message: `${name}: nothing in its lines is cut` })
            .toEqual([]);
        }
      });
    }
  });
});

// SLOW(>=2s): one page load with no agent registry.
test("tree-origin-title: a session's own title on its write names its row when no registry knows it", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1280 });
  await setLiveSessions([]);
  const key = await newIssue("A title the writer brings");
  const title = "Architect who names itself";
  const post = await comment(key, `dispatch://${key}`, "A post for the session to answer.");
  const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify({
      actor: { ...SESSION, origin: { session_title: title } },
      body: "A reply that carries its writer's title.",
      under: `dispatch://${key}/comment/${post}`,
    }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `the session's reply: ${await response.clone().text()}`).toBe(true);
  const reply = ((await response.json()) as { readonly id: string }).id;
  const stored = (await readNodes(key)).find((node) => node.id === reply);
  expect(stored?.author?.[0]?.origin?.session_title, "the read keeps the writer's title").toBe(
    title
  );
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const by = rowOf(page, `comment/${reply}`).locator('[data-tree-field="by"]');
  await expect(by, "the page names the session by the title its write carried").toContainText(
    title
  );
  await expect(by).not.toContainText("An agent");
});
