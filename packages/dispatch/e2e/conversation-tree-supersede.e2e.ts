/** @stack real a superseded branch of the Conversation outline: a session marks a fact and writes the
 *  corrected post in its place, a person accepts the mark, and every open page follows; the Spec
 *  shows the branch's requirement as waiting before the agreement and not after it; a branch
 *  without a requirement is superseded at once; what responds to a row of the branch goes with it
 *  and an unrelated post does not; a person who marks writes the new branch in the row that opens
 *  above the head, and Ctrl+Z takes the mark back, and an Accept or a Reject of it; an answer that
 *  was replaced keeps its own row below the answer that stands; the head with its acts fits at 800
 *  and 390 px */

import { setLiveSessions } from "./agents";
import { answerAsk, baseUrl, createIssue, createProject, e2eAgentToken, userHeaders } from "./api";
import { openView, viewPanel } from "./issue-views";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { topOf } from "./tree-words-place";
import { asUser } from "./users";

const PROJECT = "SWAP";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

const WORDS = {
  answer: "Every hour, as the backup does.",
  corrected: "The backup runs once a day.",
  fact: "The backup runs every hour.",
  requirement: "The copy is written every hour.",
  topic: "The report is sent each Monday.",
  unrelated: "The report has a dark theme.",
  wish: "Then write the copy as often as the backup runs.",
} as const;

interface Written {
  readonly address: string;
  readonly revision: string;
}

type Writer = "alice" | "session";

async function send(path: string, body: object, as: Writer): Promise<Response> {
  const headers =
    as === "session" ? { Authorization: `Bearer ${e2eAgentToken}` } : await userHeaders(as);
  return fetch(new URL(path, baseUrl), {
    body: JSON.stringify(as === "session" ? { actor: SESSION, ...body } : body),
    headers: { ...headers, "Content-Type": "application/json" },
    method: "POST",
  });
}

async function written<Body>(path: string, body: object, as: Writer): Promise<Body> {
  const response = await send(path, body, as);
  expect(response.ok, `${path}: ${await response.clone().text()}`).toBe(true);
  return (await response.json()) as Body;
}

interface Place {
  readonly after?: string;
  readonly responds_to?: string;
  readonly under: string;
}

async function comment(key: string, body: string, place: Place, as: Writer): Promise<string> {
  const path = `/api/v2/issues/${key}/comments`;
  return (await written<{ readonly id: string }>(path, { body, ...place }, as)).id;
}

async function ask(key: string, question: string, place: Place): Promise<string> {
  const path = `/api/v2/issues/${key}/asks`;
  return (await written<{ readonly id: string }>(path, { question, ...place }, "session")).id;
}

async function operate(key: string, op: object, as: Writer): Promise<Written> {
  const path = `/api/v2/issues/${key}/node-operations`;
  const { nodes } = await written<{ readonly nodes: readonly Written[] }>(path, { ops: [op] }, as);
  const [node] = nodes;
  if (node === undefined) throw new Error("the operation wrote no node");
  return node;
}

function supersede(key: string, under: string, of?: "answer"): Promise<Written> {
  const op = { kind: "supersession", op: "create", under, ...(of === undefined ? {} : { of }) };
  return operate(key, op, "session");
}

function rowOf(page: Page, id: string): Locator {
  return page.locator(`[data-tree-row="${id}"]`);
}

async function drawnRows(page: Page): Promise<readonly string[]> {
  return page
    .locator("[data-tree-row]")
    .evaluateAll((rows) => rows.map((row) => row.getAttribute("data-tree-row") ?? ""));
}

async function superseded(page: Page): Promise<Readonly<Record<string, string>>> {
  return page
    .locator("[data-tree-superseded]")
    .evaluateAll((rows) =>
      Object.fromEntries(
        rows.map((row) => [
          row.getAttribute("data-tree-row"),
          row.getAttribute("data-tree-superseded"),
        ])
      )
    );
}

const all = (state: "proposed" | "settled", ids: readonly string[]) =>
  Object.fromEntries(ids.map((id) => [id, state]));

function act(row: Locator, name: "Accept" | "Reject"): Locator {
  return row.getByRole("button", { exact: true, name });
}

async function pressThenRead(row: Locator, name: "Accept" | "Reject"): Promise<void> {
  const page = row.page();
  const read = page
    .waitForResponse((response) => response.url().endsWith("/node-operations"))
    .then(() => page.waitForRequest((request) => /\/tree(?:\?|$)/.test(request.url())))
    .then((request) => request.response());
  await act(row, name).click();
  await read;
}

async function openTree(page: Page, key: string): Promise<void> {
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(page.getByRole("tree", { name: "Conversation tree" })).toBeVisible();
}

async function pickInMenu(row: Locator, name: string): Promise<void> {
  await row.locator("[data-tree-bullet]").click();
  await row.page().getByRole("menuitem", { name }).click();
}

interface Story {
  readonly key: string;
  readonly fact: string;
  readonly wish: string;
  readonly question: string;
  readonly requirement: string;
  readonly unrelated: string;
  readonly topic: string | undefined;
  readonly branch: readonly string[];
}

async function story(title: string, { flat }: { readonly flat: boolean }): Promise<Story> {
  const { key } = await createIssue({ project: PROJECT, title });
  const issue = `dispatch://${key}`;
  const beside = (id: string): Place =>
    flat ? { responds_to: `${issue}/${id}`, under: issue } : { under: `${issue}/${id}` };
  const fact = `comment/${await comment(key, WORDS.fact, { under: issue }, "session")}`;
  const wish = `comment/${await comment(key, WORDS.wish, beside(fact), "alice")}`;
  const question = `ask/${await ask(key, "How often is that?", beside(wish))}`;
  await answerAsk(question.replace(/^ask\//, ""), {
    expected_edited_at: null,
    selected: [],
    text: WORDS.answer,
  });
  const proposed = await operate(
    key,
    {
      kind: "requirement",
      op: "create",
      text: WORDS.requirement,
      under: `${issue}/${question}`,
    },
    "session"
  );
  const { address, revision } = proposed;
  await operate(key, { node: address, op: "settle", revision }, "alice");
  const topic = flat
    ? `comment/${await comment(key, WORDS.topic, { under: issue }, "session")}`
    : undefined;
  const unrelatedAt: Place =
    topic === undefined ? { under: issue } : { responds_to: `${issue}/${topic}`, under: issue };
  const unrelated = `comment/${await comment(key, WORDS.unrelated, unrelatedAt, "alice")}`;
  const requirement = address.replace(/^dispatch:\/\//, "");
  return {
    branch: [fact, wish, question, `${question}/answer`, requirement],
    fact,
    key,
    question,
    requirement,
    topic,
    unrelated,
    wish,
  };
}

test.beforeEach(async () => {
  await createProject({ key: PROJECT, name: "Superseded branches" });
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
});

// SLOW(>=2s): two open pages, four loads, a mark and an agreement that both pages follow.
test("tree-supersede-agreed: a session supersedes a fact and writes the corrected post in its place, the person accepts, and the Spec no longer has the requirement, on every open page and after a reload", async ({
  browser,
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const { branch, fact, key, requirement, unrelated } = await story("A wrong fact", {
    flat: false,
  });
  await openTree(page, key);
  const context = await asUser(browser, "alice");
  try {
    const other = await context.newPage();
    await other.setViewportSize({ height: 900, width: 1440 });
    await openTree(other, key);
    await openView(other, "Spec");
    const inSpec = viewPanel(other, "Spec").locator(`[data-view-requirement="${requirement}"]`);
    await expect(inSpec).toContainText(WORDS.requirement);
    await expect(inSpec.locator("[data-view-waits]")).toHaveCount(0);

    await supersede(key, `dispatch://${key}/${fact}`);
    const place = { after: `dispatch://${key}`, under: `dispatch://${key}` };
    const corrected = `comment/${await comment(key, WORDS.corrected, place, "session")}`;
    const head = rowOf(page, fact);
    await expect(act(head, "Accept"), "the open page follows the mark").toBeVisible();
    await expect.poll(() => superseded(page)).toEqual(all("proposed", branch));
    await expect(inSpec.locator("[data-view-waits]")).toHaveText("waits for you");
    await expect(rowOf(page, corrected)).toBeVisible();
    await expect(page.locator("[data-tree-line]"), "no row opens by itself").toHaveCount(0);

    await act(head, "Accept").click();
    await expect.poll(() => superseded(page)).toEqual(all("settled", branch));
    await expect(inSpec, "the Spec of the other page follows the agreement").toHaveCount(0);

    const agreed = async () => {
      expect(await drawnRows(page)).toEqual([corrected, ...branch, unrelated]);
      expect(await superseded(page)).toEqual(all("settled", branch));
      await expect(head.locator("[data-tree-superseded-by]")).toHaveText(
        /^superseded by Architect · \S/
      );
      await expect(page.locator("[data-tree-superseded-by]")).toHaveCount(1);
      await expect(page.locator("[data-tree-act]")).toHaveCount(0);
    };
    await agreed();
    await page.reload();
    await expect(rowOf(page, unrelated)).toBeVisible();
    await agreed();
    await other.reload();
    await expect(viewPanel(other, "Spec")).toBeVisible();
    await expect(inSpec).toHaveCount(0);
    await expect(viewPanel(other, "Spec")).not.toContainText(WORDS.requirement);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): three writes, a page load and a mark that the page follows.
test("tree-supersede-at-once: a branch without a requirement is superseded without an agreement", async ({
  page,
}) => {
  const { key } = await createIssue({ project: PROJECT, title: "A branch without a requirement" });
  const under = `dispatch://${key}`;
  const fact = `comment/${await comment(key, WORDS.fact, { under }, "session")}`;
  const wish = `comment/${await comment(key, WORDS.wish, { under: `${under}/${fact}` }, "alice")}`;
  await openTree(page, key);
  await supersede(key, `${under}/${fact}`);
  await expect.poll(() => superseded(page)).toEqual(all("settled", [fact, wish]));
  await expect(page.locator("[data-tree-act]")).toHaveCount(0);
  await expect(rowOf(page, fact).locator("[data-tree-superseded-by]")).toBeVisible();
});

// SLOW(>=2s): nine writes, a page load and a mark that the page follows.
test("tree-supersede-responses: a wish, its question and the answer that stand beside the fact go with it, and a post beside them that answers another post stays", async ({
  page,
}) => {
  const { branch, fact, key, topic, unrelated, wish } = await story("A fact with responses", {
    flat: true,
  });
  if (topic === undefined) throw new Error("a flat story writes the other post");
  await openTree(page, key);
  await supersede(key, `dispatch://${key}/${fact}`);
  await expect.poll(() => superseded(page)).toEqual(all("proposed", branch));
  await act(rowOf(page, fact), "Accept").click();
  await expect.poll(() => superseded(page)).toEqual(all("settled", branch));
  await expect(rowOf(page, topic)).not.toHaveAttribute("data-tree-superseded");
  await expect(rowOf(page, unrelated)).not.toHaveAttribute("data-tree-superseded");
  const colour = (id: string, words: string) =>
    rowOf(page, id)
      .getByText(words, { exact: true })
      .evaluate((element) => getComputedStyle(element).color);
  const [factColour, wishColour, topicColour, unrelatedColour] = await Promise.all([
    colour(fact, WORDS.fact),
    colour(wish, WORDS.wish),
    colour(topic, WORDS.topic),
    colour(unrelated, WORDS.unrelated),
  ]);
  expect(wishColour, "the wish is quieter than a post by the same writer").not.toBe(
    unrelatedColour
  );
  expect(factColour, "the fact is quieter than a post by the same writer").not.toBe(topicColour);
  expect(factColour, "the branch has one colour, whoever wrote it").toBe(wishColour);
});

// SLOW(>=2s): two pages, a mark by mouse, a post typed in its place, and two undos.
test("tree-supersede-by-hand: a person marks a post, writes the new one in the row that opens above it, and Ctrl+Z takes back the post and then the mark", async ({
  browser,
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const { branch, fact, key, unrelated } = await story("Marked by hand", { flat: false });
  await openTree(page, key);
  const context = await asUser(browser, "bob");
  try {
    const watching = await context.newPage();
    await openTree(watching, key);
    await expect(rowOf(watching, fact)).toBeVisible();
    await pickInMenu(rowOf(page, fact), "Mark as superseded");
    const line = page.locator("[data-tree-line]");
    await expect(line).toBeVisible();
    await expect(line.getByRole("textbox", { name: "Row words" })).toBeFocused();
    const opened = (await line.getAttribute("data-tree-row")) ?? "";
    expect(await drawnRows(page)).toEqual([opened, ...branch, unrelated]);
    expect(await line.getAttribute("aria-level")).toBe(
      await rowOf(page, fact).getAttribute("aria-level")
    );
    await expect.poll(() => superseded(page)).toEqual(all("proposed", branch));
    await expect.poll(() => superseded(watching)).toEqual(all("proposed", branch));
    await expect(watching.locator("[data-tree-line]"), "a watcher gets no row").toHaveCount(0);

    await page.keyboard.type(WORDS.corrected);
    await page.keyboard.press("Escape");
    await expect(line).toHaveCount(0);
    const [stored = "", ...rest] = await drawnRows(page);
    expect(rest).toEqual([...branch, unrelated]);
    await expect(rowOf(page, stored)).toContainText(WORDS.corrected);
    await expect.poll(() => drawnRows(watching)).toEqual([stored, ...branch, unrelated]);

    await page.keyboard.press("Control+z");
    await expect.poll(() => drawnRows(page)).toEqual([...branch, unrelated]);
    expect(await superseded(page)).toEqual(all("proposed", branch));
    await page.keyboard.press("Control+z");
    await expect.poll(() => superseded(page)).toEqual({});
    await expect.poll(() => superseded(watching)).toEqual({});
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): nine writes, a page load, and a Reject and an Accept that are each taken back.
test("tree-supersede-undo: Ctrl+Z takes back a Reject of the mark and an Accept of it, one step each", async ({
  page,
}) => {
  const { branch, fact, key } = await story("Pressed by mistake", { flat: false });
  await supersede(key, `dispatch://${key}/${fact}`);
  await openTree(page, key);
  await expect.poll(() => superseded(page)).toEqual(all("proposed", branch));
  await pressThenRead(rowOf(page, fact), "Reject");
  await expect.poll(() => superseded(page)).toEqual({});
  await page.keyboard.press("Control+z");
  await expect.poll(() => superseded(page)).toEqual(all("proposed", branch));
  await pressThenRead(rowOf(page, fact), "Accept");
  await expect.poll(() => superseded(page)).toEqual(all("settled", branch));
  await page.keyboard.press("Control+z");
  await expect.poll(() => superseded(page)).toEqual(all("proposed", branch));
  await page.reload();
  await expect.poll(() => superseded(page)).toEqual(all("proposed", branch));
});

// SLOW(>=2s): an answer marked, changed and read again; one page load and a reload.
test("tree-supersede-answer: an answer that was superseded and then changed keeps its own row, with what was written under it, below the answer that stands", async ({
  page,
}) => {
  const { key } = await createIssue({ project: PROJECT, title: "An answer that changed" });
  const under = `dispatch://${key}`;
  const id = await ask(key, "How often does it run?", { under });
  const first = await answerAsk(id, {
    expected_edited_at: null,
    selected: [],
    text: WORDS.answer,
  });
  const note = await comment(key, "So 24 copies a day.", { under: `${under}/ask/${id}` }, "alice");
  await openTree(page, key);
  const mark = (await supersede(key, `${under}/ask/${id}`, "answer")).address.split("/").at(-1);
  const live = `ask/${id}/answer`;
  await expect.poll(() => superseded(page)).toEqual(all("settled", [live, `comment/${note}`]));

  await answerAsk(id, {
    expected_answer_at: first.answer?.at,
    expected_edited_at: null,
    selected: [],
    text: "Once a day.",
  });
  const former = `${live}/${mark}`;
  const order = [`ask/${id}`, live, former, `comment/${note}`];
  await expect.poll(() => drawnRows(page)).toEqual(order);
  expect(await superseded(page)).toEqual(all("settled", [former, `comment/${note}`]));
  await expect(rowOf(page, live)).toContainText("Once a day.");
  await expect(rowOf(page, former)).toContainText(WORDS.answer);
  await page.reload();
  await expect.poll(() => drawnRows(page)).toEqual(order);
});

for (const width of [800, 390] as const) {
  // SLOW(>=2s): nine writes, a page load, a mark that arrives and an agreement, measured.
  test(`tree-supersede-fits at ${width} px: the head shows Accept and Reject whole, and the mark's arrival and the agreement move what stands under it by no more than the head's own line`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 844, width });
    const { fact, key, wish } = await story("A head that fits", { flat: false });
    await openTree(page, key);
    const head = rowOf(page, fact);
    const next = rowOf(page, wish);
    await expect(next).toBeVisible();
    const gap = async () => (await topOf(next)) - (await topOf(head));
    const before = await gap();
    await supersede(key, `dispatch://${key}/${fact}`);
    await expect(act(head, "Accept")).toBeVisible();
    const line = await head
      .locator("[data-tree-act]")
      .first()
      .evaluate((button) => {
        const field = button.closest("[data-tree-field]");
        const drawn = [...(field?.children ?? [])].map((each) => each.getBoundingClientRect());
        return Math.max(...drawn.map((box) => box.height));
      });
    expect((await gap()) - before, "the head grows by its status line alone").toBeLessThanOrEqual(
      line + 0.5
    );
    for (const name of ["Accept", "Reject"] as const) {
      const box = await act(head, name).boundingBox();
      if (box === null) throw new Error(`${name} is not drawn`);
      expect(box.x, `${name} starts in the window`).toBeGreaterThanOrEqual(0);
      expect(box.x + box.width, `${name} ends in the window`).toBeLessThanOrEqual(width);
      expect(
        await act(head, name).evaluate((button) => button.scrollWidth - button.clientWidth),
        `${name} is not cut`
      ).toBeLessThanOrEqual(0);
    }
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth),
      "the page does not scroll sideways"
    ).toBeLessThanOrEqual(0);
    await act(head, "Accept").click();
    await expect(head).toHaveAttribute("data-tree-superseded", "settled");
    await expect(head.locator("[data-tree-act]")).toHaveCount(0);
    expect(Math.abs((await gap()) - before), "the status line is gone again").toBeLessThan(1);
  });
}
