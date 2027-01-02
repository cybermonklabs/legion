/** @stack real with ?conversation=tree the Spec and Verification views draw the views of the
 *  conversation tree where the tree holds a requirement, above the spec document when the issue
 *  has one, or where the tree is drawn and the issue has no spec document, and the spec document
 *  otherwise; a node's link opens its row in the outline, selected, Back returns to the same place
 *  in the view by the page's own restore, with the browser's restore off, a view or tab press
 *  keeps the switch to the tree, words selected in a view stay selected when a session moves a row
 *  above them, Spec draws a source beside or below the requirements it caused, and each decision
 *  of a statement stands beside it in Spec and as a quiet line under it in Conversation */

import {
  answerAsk,
  baseUrl,
  createAsk,
  createComment,
  createIssue,
  createProject,
  e2eAgentToken,
  userHeaders,
} from "./api";
import { selectWords } from "./ask-card";
import { openView, viewPanel } from "./issue-views";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

const COUNT = 24;

const TARGET = 20;

async function personPost(key: string, body: string, under = `dispatch://${key}`): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify({ body, under }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `the person's post: ${await response.clone().text()}`).toBe(true);
  const written: { readonly id: string } = await response.json();
  return written.id;
}

async function operate(key: string, op: object): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/node-operations`, baseUrl), {
    body: JSON.stringify({ actor: SESSION, ops: [op] }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.status, `the session's operation: ${await response.clone().text()}`).toBe(200);
  const answer: { readonly nodes: readonly { readonly address: string }[] } = await response.json();
  const [written] = answer.nodes;
  if (written === undefined) throw new Error("the operation wrote no node");
  return written.address.replace(/^dispatch:\/\//, "");
}

function propose(key: string, under: string, text: string): Promise<string> {
  return operate(key, { kind: "requirement", op: "create", text, under });
}

async function topOf(element: Locator): Promise<number> {
  return element.evaluate((each) => each.getBoundingClientRect().top);
}

function at(key: string, tab: string, row?: string): (url: URL) => boolean {
  return (url) =>
    url.pathname === `/issues/${key}/${tab}` &&
    url.searchParams.get("conversation") === "tree" &&
    (row === undefined || url.searchParams.get("row") === row);
}

// SLOW(>=2s): one issue with two dozen proposals, a page load, a link, Back, a view press and a tab press.
test("a view's link opens its row in the outline, Back returns to the same place, and a tab keeps the tree", async ({
  page,
}) => {
  await page.setViewportSize({ height: 800, width: 1280 });
  await page.addInitScript(() => {
    history.scrollRestoration = "manual";
  });
  await createProject({ key: "VIEWS", name: "Views of the tree" });
  const key = (await createIssue({ project: "VIEWS", title: "Read the spec as a list" })).key;
  const post = await personPost(key, "A log that keeps each write in its place.");
  const under = `dispatch://${key}/comment/${post}`;
  const rows: string[] = [];
  for (let n = 1; n <= COUNT; n += 1) {
    rows.push(await propose(key, under, `Write ${n} stays in place ${n} of the log.`));
  }
  const target = rows[TARGET - 1];
  if (target === undefined) throw new Error("no target row");

  await page.goto(`/issues/${key}/spec?conversation=tree`);
  const view = page.locator('[data-tree-view="spec"]');
  await expect(view).toBeVisible();
  await expect(view.locator("[data-view-requirement]")).toHaveCount(COUNT);
  const link = view.locator(`[data-view-open="${target}"]`).first();
  await link.scrollIntoViewIfNeeded();
  const before = await topOf(link);
  expect(before, "the link stands in the window").toBeLessThan(800);
  expect(await topOf(view), "the view is scrolled away from its top").toBeLessThan(0);

  await link.click();
  await expect(page).toHaveURL(at(key, "conversation", target));
  await expect(page.locator(`[data-tree-row="${target}"]`)).toHaveAttribute(
    "aria-selected",
    "true"
  );

  await page.goBack();
  await expect(page).toHaveURL(at(key, "spec"));
  await expect(view).toBeVisible();
  const soft = expect.configure({ soft: true });
  await soft
    .poll(async () => Math.abs((await topOf(link)) - before), {
      message: "Back returns to the same place in the view",
    })
    .toBeLessThanOrEqual(2);

  await openView(page, "Verification");
  await soft(page, "a view press keeps the switch to the tree").toHaveURL(at(key, "verification"));
  await soft(page.locator('[data-tree-view="verification"]')).toBeVisible();
  await page.locator("#issue-conversation-tab").click();
  await soft(page).toHaveURL(at(key, "conversation"));
  await soft(page.getByRole("tree", { name: "Conversation tree" })).toBeVisible();
});

const SPEC = "The log keeps each write in the place it was written.";

async function specTab(page: Page, key: string): Promise<void> {
  await page.setViewportSize({ height: 800, width: 1280 });
  await page.goto(`/issues/${key}/spec?conversation=tree`);
  await expect(page).toHaveURL(at(key, "spec"));
}

async function expectTodaysSpec(page: Page): Promise<void> {
  await expect(viewPanel(page, "Spec")).toContainText(SPEC);
  await expect(page.locator('[data-tree-view="spec"]')).toHaveCount(0);
}

// SLOW(>=2s): one issue and a page load.
test("tree-views-switch: with the switch on, an issue with a spec document and an empty tree shows its document under Spec", async ({
  page,
}) => {
  await createProject({ key: "VWSA", name: "A spec and no tree" });
  const { key } = await createIssue({ project: "VWSA", spec: SPEC, title: "Keep the log" });
  await specTab(page, key);
  await expectTodaysSpec(page);
});

// SLOW(>=2s): one issue, one post and a page load.
test("tree-views-switch: with the switch on, a post alone in the tree of an issue with a spec document leaves its document under Spec", async ({
  page,
}) => {
  await createProject({ key: "VWSB", name: "A spec and one post" });
  const { key } = await createIssue({ project: "VWSB", spec: SPEC, title: "Keep the log" });
  await personPost(key, "Does the log keep a write that fails?");
  await specTab(page, key);
  await expectTodaysSpec(page);
});

// SLOW(>=2s): one issue, one post, one proposal and a page load.
test("tree-views-switch: with the switch on, a requirement in the tree shows the tree's view under Spec, and the issue's spec document below it", async ({
  page,
}) => {
  await createProject({ key: "VWSC", name: "A spec and a requirement" });
  const { key } = await createIssue({ project: "VWSC", spec: SPEC, title: "Keep the log" });
  const post = await personPost(key, "Does the log keep a write that fails?");
  await propose(key, `dispatch://${key}/comment/${post}`, "A failed write stays in the log.");
  await specTab(page, key);
  const view = page.locator('[data-tree-view="spec"]');
  await expect(view.locator("[data-view-requirement]")).toHaveCount(1);
  const spec = viewPanel(page, "Spec").locator('article[aria-label="Document"]');
  await expect(spec).toContainText(SPEC);
  expect(await topOf(spec), "the spec document stands below the tree's view").toBeGreaterThan(
    await topOf(view)
  );
});

// SLOW(>=2s): two issues and a page load.
test("tree-views-switch: with the switch on, a child issue with no spec document and an empty tree shows today's document under Spec, not the tree's view", async ({
  page,
}) => {
  await createProject({ key: "VWSD", name: "No spec and no tree" });
  const parent = await createIssue({ project: "VWSD", spec: SPEC, title: "Keep the log" });
  const { key } = await createIssue({ parent: parent.key, project: "VWSD", title: "Read it back" });
  await specTab(page, key);
  await expect(viewPanel(page, "Spec").locator('article[aria-label="Document"]')).toHaveCount(1);
  await expect(page.locator('[data-tree-view="spec"]')).toHaveCount(0);
});

// SLOW(>=2s): one issue, one post, a proposal that arrives in the open tree, an accept and a second page.
test("tree-propose-under-post: a session proposes a requirement directly under a person's post; it stands one level under it and waits, and once the person accepts it the Spec view shows it with that post as its source", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  await createProject({ key: "VWSE", name: "A proposal under a post" });
  const { key } = await createIssue({ project: "VWSE", title: "Keep the log" });
  const words = "I want each failed write to stay in the log.";
  const post = `comment/${await personPost(key, words)}`;
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const postRow = page.locator(`[data-tree-row="${post}"]`);
  await expect(postRow).toBeVisible();
  const proposed = await propose(
    key,
    `dispatch://${key}/${post}`,
    "A failed write stays in the log."
  );
  const row = page.locator(`[data-tree-row="${proposed}"]`);
  await expect(row).toHaveAttribute("data-tree-state", "proposed");
  const level = Number(await postRow.getAttribute("aria-level"));
  await expect(row).toHaveAttribute("aria-level", String(level + 1));

  const view = page.locator('[data-tree-view="spec"]');
  const inSpec = view.locator(`[data-view-requirement="${proposed}"]`);
  await openView(page, "Spec");
  await expect(inSpec).toContainText("waits for you");
  await openView(page, "Conversation");
  await row.getByRole("button", { exact: true, name: "Accept" }).click();
  await expect(row).toHaveAttribute("data-tree-state", "settled");

  await page.goto(`/issues/${key}/spec?conversation=tree`);
  await expect(inSpec).toContainText("A failed write stays in the log.");
  await expect(inSpec).not.toContainText("waits for you");
  await expect(view.locator("[data-view-requirement]")).toHaveCount(1);
  await expect(view.locator("[data-view-source]")).toHaveCount(1);
  await expect(view.locator(`[data-view-source="${post}"]`)).toContainText(words);
});

for (const tab of ["spec", "verification", "decisions"] as const) {
  // SLOW(>=2s): one issue with two answered questions and four proposals, a page load and two moves.
  test(`words selected in a requirement under ${tab} stay selected when a session moves another one above it @webkit`, async ({
    page,
  }) => {
    await createProject({ key: "VWSE", name: "Words selected in a view" });
    const { key } = await createIssue({ project: "VWSE", title: "Read while a session writes" });
    const { id } = await createAsk(key, {
      options: [{ label: "The log" }, { label: "The store" }],
      question: "Where does a write go first?",
    });
    await answerAsk(id, { expected_edited_at: null, selected: ["The log"] });
    const under = `dispatch://${key}/ask/${id}`;
    const further = await createAsk(key, {
      options: [{ label: "A day" }, { label: "A week" }],
      question: "How long does the log keep it?",
      under,
    });
    await answerAsk(further.id, { expected_edited_at: null, selected: ["A week"] });
    const between = await propose(
      key,
      `dispatch://${key}/ask/${further.id}`,
      "The log keeps each write for a week."
    );
    const read = await propose(key, under, "Each write goes to the log before the store.");
    const next = await propose(key, under, "A write that fails stays in the log.");
    const last = await propose(key, under, "The store never holds what the log does not.");

    await page.setViewportSize({ height: 800, width: 1280 });
    await page.goto(`/issues/${key}/${tab}?conversation=tree`);
    const view = page.locator(`[data-tree-view="${tab}"]`);
    const drawn = () =>
      view
        .locator("[data-view-requirement]")
        .evaluateAll((rows) => rows.map((row) => row.getAttribute("data-view-requirement")));
    const inTab = (order: readonly string[]) =>
      tab === "decisions" ? [...order.filter((id) => id !== between), between] : order;
    await expect.poll(drawn).toEqual(inTab([between, read, next, last]));
    await selectWords(view.locator(`[data-view-requirement="${read}"]`), "to the log");

    for (const [moved, after, order] of [
      [last, under, [last, between, read, next]],
      [next, `dispatch://${last}`, [last, next, between, read]],
    ] as const) {
      await operate(key, { after, node: `dispatch://${moved}`, op: "move", under });
      await expect
        .poll(drawn, "the view draws the requirement at its new place")
        .toEqual(inTab(order));
      expect
        .soft(
          await page.evaluate(() => document.getSelection()?.toString()),
          "the words are still selected"
        )
        .toBe("to the log");
    }
  });
}

// SLOW(>=2s): one issue with two posts and three proposals, and a page load.
test("under Spec a source stands beside its requirements on a wide page and below them on a phone, and a long one parts no requirements @webkit", async ({
  page,
}) => {
  await createProject({ key: "VWSF", name: "A source beside its group" });
  const { key } = await createIssue({ project: "VWSF", title: "Read what caused each rule" });
  const long = await personPost(key, "A write that fails must stay in the log. ".repeat(30));
  const brief = await personPost(key, "Keep it for a week.");
  await propose(key, `dispatch://${key}/comment/${long}`, "A failed write stays in the log.");
  await propose(key, `dispatch://${key}/comment/${long}`, "A reader sees the failed write.");
  await propose(key, `dispatch://${key}/comment/${brief}`, "The log keeps a write for a week.");

  await page.setViewportSize({ height: 900, width: 1920 });
  await page.goto(`/issues/${key}/spec?conversation=tree`);
  const parts = page.locator(
    '[data-tree-view="spec"] :is([data-view-requirement], [data-view-source])'
  );
  await expect(parts).toHaveCount(5);
  const gaps = () =>
    parts.evaluateAll((drawn) => {
      const [first, second, long, third, brief] = drawn.map((each) => each.getBoundingClientRect());
      if (!first || !second || !long || !third || !brief) throw new Error("a part is missing");
      return {
        briefBelowThird: Math.round(brief.top - third.top),
        longBelowFirst: Math.round(long.top - first.top),
        longBelowSecond: Math.round(long.top - second.bottom),
        secondBelowFirst: Math.round(second.top - first.bottom),
        thirdBelowLong: Math.round(third.top - long.bottom),
      };
    });
  await expect.poll(gaps).toMatchObject({
    briefBelowThird: 0,
    longBelowFirst: 0,
    secondBelowFirst: 12,
    thirdBelowLong: 33,
  });
  await page.setViewportSize({ height: 844, width: 390 });
  await expect
    .poll(gaps)
    .toMatchObject({ longBelowSecond: 8, secondBelowFirst: 12, thirdBelowLong: 33 });
});

interface FirstPlace {
  readonly top: number;
  readonly height: number;
}

async function keepFirstPlaces(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const first: Record<string, FirstPlace> = {};
    (window as unknown as { __firstPlaces: Record<string, FirstPlace> }).__firstPlaces = first;
    const read = () => {
      for (const each of document.querySelectorAll<HTMLElement>(
        "[data-tree-row], [data-view-requirement]"
      )) {
        const id = each.dataset.treeRow ?? each.dataset.viewRequirement ?? "";
        if (id in first) continue;
        const box = each.getBoundingClientRect();
        first[id] = { height: Math.round(box.height), top: Math.round(box.top + window.scrollY) };
      }
    };
    new MutationObserver(read).observe(document, { childList: true, subtree: true });
  });
}

async function movedSinceFirst(page: Page, ids: readonly string[]): Promise<string[]> {
  return page.evaluate((wanted) => {
    const first = (window as unknown as { __firstPlaces: Record<string, FirstPlace> })
      .__firstPlaces;
    return wanted.flatMap((id) => {
      const each = document.querySelector<HTMLElement>(
        `[data-tree-row="${id}"], [data-view-requirement="${id}"]`
      );
      const was = first[id];
      if (each === null || was === undefined) return [`${id} not drawn`];
      const box = each.getBoundingClientRect();
      const now = { height: Math.round(box.height), top: Math.round(box.top + window.scrollY) };
      return now.top === was.top && now.height === was.height
        ? []
        : [`${id} from ${JSON.stringify(was)} to ${JSON.stringify(now)}`];
    });
  }, ids);
}

// SLOW(>=2s): one issue with an answered question, four posts and four proposals, and eight page loads at four widths.
test("each decision of a statement, an answered ask it cites among them, stands beside it in Spec, with its link at the statement's own end, and as a quiet line under it in Conversation that a press or f and Enter opens, and nothing moves after the first paint @webkit", async ({
  page,
}) => {
  await createProject({ key: "VWDB", name: "What decided each statement" });
  const { key } = await createIssue({ project: "VWDB", title: "Read what decided each rule" });
  const { id } = await createAsk(key, {
    options: [{ label: "The log" }, { label: "The store" }],
    question: "Where does a write go first?",
  });
  await answerAsk(id, { expected_edited_at: null, selected: ["The log"] });
  const asked = `dispatch://${key}/ask/${id}`;
  const week = await personPost(key, "Keep each write for a week.");
  const failed = await personPost(key, "A write that fails must not be lost.");
  const agent = await createComment(
    key,
    { body: "I read the log module before I wrote these." },
    { actor: SESSION, as: "agent" }
  );
  await personPost(key, "Go on.", `dispatch://${key}/comment/${agent.id}`);
  const underAnswer = await propose(key, asked, "Each write goes to the log first.");
  const reasons = [asked, `dispatch://${key}/comment/${failed}`];
  const informed = await operate(key, {
    informed_by: reasons,
    kind: "requirement",
    op: "create",
    text: "The log keeps every write, a failed one too, for a week.",
    under: `dispatch://${key}/comment/${week}`,
  });
  const alsoInformed = await operate(key, {
    informed_by: reasons,
    kind: "requirement",
    op: "create",
    text: "A failed write names what made it fail.",
    under: `dispatch://${key}/comment/${week}`,
  });
  const underAgent = await propose(
    key,
    `dispatch://${key}/comment/${agent.id}`,
    `The log is read before the store, as ${asked} says.`
  );
  const answer = `ask/${id}/answer`;
  const statements = [underAnswer, informed, alsoInformed, underAgent];
  await keepFirstPlaces(page);

  for (const width of [1440, 1280, 800, 390]) {
    await page.setViewportSize({ height: 900, width });
    await page.goto(`/issues/${key}/spec?conversation=tree`);
    const spec = page.locator('[data-tree-view="spec"]');
    await expect(spec.locator("[data-view-requirement]")).toHaveCount(4);
    const sources = () =>
      spec
        .locator("[data-view-source]")
        .evaluateAll((drawn) => drawn.map((each) => each.getAttribute("data-view-source")));
    await expect
      .poll(sources, `the decisions beside each statement at ${width} px`)
      .toEqual([
        answer,
        `comment/${week}`,
        answer,
        `comment/${failed}`,
        `comment/${agent.id}`,
        answer,
      ]);
    const full = spec.locator(`[data-view-source="${answer}"]`).nth(1);
    await expect(full).toContainText("Where does a write go first?");
    await expect(full.locator("[data-view-chosen]")).toHaveText("The log");
    const place = await page.evaluate(
      ([statement, source]) => {
        const words = document.querySelector(`[data-view-requirement="${statement}"]`);
        const beside = document.querySelector(`[data-view-source="${source}"]`);
        const view = document.querySelector('[data-tree-view="spec"]');
        if (words === null || beside === null || view === null) return undefined;
        const a = words.getBoundingClientRect();
        const b = beside.getBoundingClientRect();
        return {
          beside: b.left >= a.right,
          below: b.top >= a.bottom,
          wide: view.clientWidth >= 960,
        };
      },
      [informed, `comment/${week}`]
    );
    expect(place, `the statement and its first decision at ${width} px`).toBeDefined();
    expect(
      place?.wide ? place.beside : place?.below,
      `${JSON.stringify(place)} at ${width} px`
    ).toBe(true);
    const late = await page.evaluate(
      ([first, second, further]) => {
        const one = document.querySelector(`[data-view-requirement="${first}"]`);
        const two = document.querySelector(`[data-view-requirement="${second}"]`);
        if (one === null || two === null) return ["a statement is not drawn"];
        return further.flatMap((id) => {
          const link = [
            ...document.querySelectorAll(`[data-tree-view="spec"] a[data-view-open="${id}"]`),
          ].find(
            (each) => (one.compareDocumentPosition(each) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0
          );
          if (link === undefined) return [`${id}: no link after the first statement`];
          const before =
            (link.compareDocumentPosition(two) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0;
          const top = link.getBoundingClientRect().top;
          return before && top < two.getBoundingClientRect().top
            ? []
            : [
                `${id}: ${Math.round(top - one.getBoundingClientRect().bottom)} px below the first statement, after the second`,
              ];
        });
      },
      [informed, alsoInformed, [answer, `comment/${failed}`]] as const
    );
    expect(late, `the further decisions of the first statement of a block at ${width} px`).toEqual(
      []
    );
    await page.waitForLoadState("networkidle");
    expect(await movedSinceFirst(page, statements), `Spec at ${width} px`).toEqual([]);

    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    const lines = page.locator(`[data-tree-decided-by="${informed}"] [data-tree-decided]`);
    await expect(lines).toHaveCount(2);
    expect(
      await lines.evaluateAll((drawn) =>
        drawn.map((each) => each.getAttribute("data-tree-decided"))
      )
    ).toEqual([answer, `comment/${failed}`]);
    await expect(lines.first()).toHaveText("Where does a write go first?");
    await expect(page.locator(`[data-tree-decided-by="${underAnswer}"]`)).toHaveCount(0);
    await expect(page.locator(`[data-tree-decided-by="${underAgent}"]`)).toHaveCount(0);
    await page.waitForLoadState("networkidle");
    expect(await movedSinceFirst(page, statements), `Conversation at ${width} px`).toEqual([]);
    await page.locator(`[data-tree-row="${alsoInformed}"]`).focus();
    const focusedLine = () =>
      page.evaluate(() => document.activeElement?.getAttribute("data-tree-decided") ?? null);
    await page.keyboard.press("f");
    await expect.poll(focusedLine, `f on the statement at ${width} px`).toBe(answer);
    await page.keyboard.press("f");
    await expect.poll(focusedLine, `a second f at ${width} px`).toBe(`comment/${failed}`);
    await page.keyboard.press("Enter");
    const reached = page.locator(`[data-tree-row="comment/${failed}"]`);
    await expect(reached).toHaveAttribute("aria-selected", "true");
    await expect(reached).toBeFocused();
    await lines.first().click();
    await expect(page.locator(`[data-tree-row="${answer}"]`)).toHaveAttribute(
      "aria-selected",
      "true"
    );
  }
});
