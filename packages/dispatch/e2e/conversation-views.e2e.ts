/** @stack real Spec, Verification, Decisions and Plan are tabs of the one row of every issue,
 *  beside Conversation: with a parent or none, open or done, with a written spec or none. Each
 *  tab keeps its address, Back returns to the tab before, and a written document stays readable
 *  beside the requirements of the tree. The bare address of an issue with nothing written opens
 *  the whole conversation. Back from another page returns to the line that was read. The row
 *  takes the lines it needs, so every tab is in sight at a phone's width and at a wide one. The
 *  first line of each document tab stands 8 px below the row, and when an answer takes the Threads
 *  count and the header's "Waiting on you" away, their room stays and nothing below moves. */

import { setLiveSessions } from "./agents";
import {
  baseUrl,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  e2eAgentToken,
  getArtifactText,
  getIssue,
  handAskOn,
  listMyReplies,
  patchIssue,
  userHeaders,
} from "./api";
import { documentEditor, paste, placeCaretAtEnd, selectEditorQuote } from "./editor";
import { asAgent } from "./issue-page-p";
import {
  expectView,
  type IssueView,
  issueTabList,
  openView,
  planRows,
  viewPanel,
  viewTab,
  writtenPlanStep,
} from "./issue-views";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { stillFaults, takeFrames, watchRow } from "./tree-still";

const PROJECT = "VIEW";
const SPEC = "The log keeps each write in the place it was written.";
const VIEWS = [
  ["Spec", "spec"],
  ["Verification", "verification"],
  ["Plan", "plan"],
  ["Decisions", "decisions"],
] as const satisfies readonly (readonly [IssueView, string])[];

test.use({ conversation: "rule" });

test.beforeEach(async () => {
  await createProject({ key: PROJECT, name: "Views of a conversation" });
});

async function postIn(key: string, body: string): Promise<string> {
  const posted = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify({ body, under: `dispatch://${key}` }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(posted.ok, `a post in ${key}: ${await posted.clone().text()}`).toBe(true);
  const { id }: { readonly id: string } = await posted.json();
  return id;
}

async function requirementIn(key: string, text: string): Promise<string> {
  const id = await postIn(key, "Keep the photos too.");
  const written = await fetch(new URL(`/api/v2/issues/${key}/node-operations`, baseUrl), {
    body: JSON.stringify({
      actor: { id: sessionIds.planner, kind: "session" },
      ops: [{ kind: "requirement", op: "create", text, under: `dispatch://${key}/comment/${id}` }],
    }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(written.status, `a requirement in ${key}: ${await written.clone().text()}`).toBe(200);
  const { nodes }: { readonly nodes: readonly { readonly address: string }[] } =
    await written.json();
  const [node] = nodes;
  if (node === undefined) throw new Error("the proposal wrote no node");
  return node.address;
}

async function writtenPlan(key: string, tail: string): Promise<string> {
  const lines = Array.from({ length: 60 }, (_, at) => `Line ${at + 1} of the written plan.`);
  const { artifact } = await createIssueArtifact(key, {
    content: `${lines.join("\n\n")}\n${tail}`,
    name: "plan.md",
  });
  return artifact.id;
}

function planStep(id: string, words: string, serves: readonly string[]): string {
  return `\n:::plan_task{#${id} serves="${serves.join(" ")}"}\n${words}\n:::\n`;
}

async function planOfOneStep(key: string, words: string, serves: readonly string[]): Promise<void> {
  await writtenPlan(key, planStep("t0", words, serves));
}

async function expectOneRow(page: Page): Promise<void> {
  const tabs = issueTabList(page);
  await expect(tabs.getByRole("tab", { name: "Activity" })).toBeVisible();
  for (const view of ["Conversation", ...VIEWS.map(([name]) => name)]) {
    await expect(tabs.getByRole("tab", { exact: true, name: view })).toHaveCount(1);
  }
  await expect(page.getByRole("group", { exact: true, name: "View" })).toHaveCount(0);
}

function rowWords(page: Page, words: string, exact?: boolean): Locator {
  return viewPanel(page, "Conversation").locator("[data-tree-row]").getByText(words, { exact });
}

// SLOW(>=2s): four issues, and the four tabs of each.
test("views-everywhere: an issue with or without a parent, open or done, has Spec, Verification, Plan and Decisions tabs in its one row, and each address opens its tab", async ({
  page,
}) => {
  const top = await createIssue({ project: PROJECT, title: "Keep the log" });
  const child = await createIssue({ parent: top.key, project: PROJECT, title: "Read it back" });
  const written = await createIssue({ project: PROJECT, spec: SPEC, title: "Write the log" });
  const done = await createIssue({
    project: PROJECT,
    spec: "Rain fell more often this spring than last year.",
    title: "Weather of the year",
  });
  await patchIssue(done.key, { status: "done" });
  for (const { key } of [top, child, written, done]) {
    for (const [view, address] of VIEWS) {
      await page.goto(`/issues/${key}/${address}`);
      await expectView(page, view);
      await expect(viewPanel(page, view)).toBeVisible();
      await expect(page).toHaveURL(new RegExp(`/issues/${key}/${address}$`));
    }
    await expectOneRow(page);
  }
});

// SLOW(>=2s): one issue, one page load, two presses and Back.
test("views-back: a press on a tab changes the address, and Back returns to the tab before", async ({
  page,
}) => {
  const { key } = await createIssue({ project: PROJECT, spec: SPEC, title: "Keep the log" });
  await page.goto(`/issues/${key}/activity`);
  await openView(page, "Spec");
  await expect(page).toHaveURL(new RegExp(`/issues/${key}/spec$`));
  await expect(viewPanel(page, "Spec")).toContainText(SPEC);
  await openView(page, "Decisions");
  await expect(page).toHaveURL(new RegExp(`/issues/${key}/decisions$`));
  await expect(viewPanel(page, "Spec")).toBeHidden();
  await page.goBack();
  await expect(page).toHaveURL(new RegExp(`/issues/${key}/spec$`));
  await expectView(page, "Spec");
  await expect(viewPanel(page, "Spec")).toContainText(SPEC);
  await page.goBack();
  await expect(page).toHaveURL(new RegExp(`/issues/${key}/activity$`));
  await expect(page.getByRole("tab", { name: "Activity" })).toHaveAttribute(
    "aria-selected",
    "true"
  );
});

// SLOW(>=2s): one issue with 40 posts, and each tab opened and left with the mouse and the keyboard.
test("views-off: a press on a tab and then on Conversation returns to the whole conversation at the place it was read, and Back opens the tab again", async ({
  page,
}) => {
  const { key } = await createIssue({ project: PROJECT, title: "Keep the log" });
  await requirementIn(key, "The log keeps every photo.");
  for (let at = 1; at <= 40; at += 1) await postIn(key, `Thought ${at} about the log.`);
  await page.goto(`/issues/${key}/conversation`);
  await expectView(page, "Conversation");
  const post = rowWords(page, "Thought 25 about the log.", true);
  await post.evaluate((row) => row.scrollIntoView({ block: "center" }));
  await page.evaluate(() => new Promise((drawn) => requestAnimationFrame(drawn)));
  const placeOf = async () => Math.round((await post.boundingBox())?.y ?? Number.NaN);
  const read = await placeOf();
  for (const [view, address] of VIEWS) {
    for (const press of ["mouse", "keyboard"] as const) {
      const pressOn = async (tab: Locator) => {
        if (press === "mouse") return tab.dispatchEvent("click");
        await tab.evaluate((each) => (each as HTMLElement).focus({ preventScroll: true }));
        await page.keyboard.press("Enter");
      };
      await pressOn(viewTab(page, view));
      await expectView(page, view);
      await expect(page).toHaveURL(new RegExp(`/issues/${key}/${address}$`));
      await pressOn(viewTab(page, "Conversation"));
      await expectView(page, "Conversation");
      await expect(page).toHaveURL(new RegExp(`/issues/${key}/conversation$`));
      await expect.poll(placeOf, `the place after ${view} by ${press}`).toBe(read);
      await page.goBack();
      await expectView(page, view);
      await page.goBack();
      await expectView(page, "Conversation");
      await expect.poll(placeOf, `the place after Back from ${view}`).toBe(read);
    }
  }
});

// SLOW(>=2s): each tab opened and left with a real click, at two widths.
test("views-press: at 1440 and 390 px a click opens each tab, and a click on the Conversation tab returns to the whole conversation, where the page stands as before", async ({
  page,
}) => {
  const { key } = await createIssue({ project: PROJECT, title: "Press each view" });
  await requirementIn(key, "The log keeps every photo.");
  for (let at = 1; at <= 40; at += 1) await postIn(key, `Thought ${at} about the log.`);
  const conversation = viewTab(page, "Conversation");
  const scrolled = () => page.evaluate(() => Math.round(window.scrollY));
  const drawn = () =>
    page.evaluate(
      () =>
        new Promise<void>((done) =>
          requestAnimationFrame(() => requestAnimationFrame(() => done()))
        )
    );
  for (const width of [1440, 390]) {
    await page.setViewportSize({ height: 800, width });
    await page.goto(`/issues/${key}/conversation`);
    await expect(rowWords(page, "Thought 40 about the log.")).toBeAttached();
    for (const [view, address] of VIEWS) {
      await page.evaluate(() => window.scrollTo(0, 0));
      await viewTab(page, view).click();
      await expectView(page, view);
      await expect(page).toHaveURL(new RegExp(`/issues/${key}/${address}$`));
      await conversation.click();
      await expectView(page, "Conversation");
      await expect(page).toHaveURL(new RegExp(`/issues/${key}/conversation$`));
      await expect(rowWords(page, "Thought 1 about the log.")).toBeVisible();
      await drawn();
      expect(await scrolled(), `${width} px, back from ${view}`).toBe(0);
      await page.goBack();
      await expectView(page, view);
      await page.goBack();
      await expectView(page, "Conversation");
    }
  }
});

// SLOW(>=2s): three issues and three page loads.
test("views-landing: the bare address opens the whole conversation where nothing is written, and the written spec where there is one", async ({
  page,
}) => {
  const top = await createIssue({ project: PROJECT, title: "Keep the log" });
  const written = await createIssue({ project: PROJECT, spec: SPEC, title: "Write the log" });
  const child = await createIssue({ parent: top.key, project: PROJECT, title: "Read it back" });
  await page.goto(`/issues/${top.key}`);
  await expect(page).toHaveURL(new RegExp(`/issues/${top.key}/conversation$`));
  await expectView(page, "Conversation");
  await page.goto(`/issues/${written.key}`);
  await expectView(page, "Spec");
  await expect(viewPanel(page, "Spec")).toContainText(SPEC);
  await page.goto(`/issues/${child.key}`);
  await expectView(page, "Spec");
});

// SLOW(>=2s): one issue with a requirement in its tree and a page load.
test("views-both: a requirement of the tree and the written spec stand in the Spec tab together, the requirement first", async ({
  page,
}) => {
  const { key } = await createIssue({ project: PROJECT, spec: SPEC, title: "Keep the log" });
  await requirementIn(key, "The log keeps every photo.");
  await page.goto(`/issues/${key}/spec`);
  const tree = page.locator('[data-tree-view="spec"]');
  const words = viewPanel(page, "Spec").getByText(SPEC);
  await expect(tree).toContainText("The log keeps every photo.");
  await expect(words).toBeVisible();
  const [above, below] = await Promise.all([tree.boundingBox(), words.boundingBox()]);
  if (above === null || below === null) throw new Error("the view draws no box");
  expect(above.y + above.height).toBeLessThanOrEqual(below.y);
});

// SLOW(>=2s): an issue with a question, a requirement in its tree, and two page loads.
test("views-open-questions: the Decisions tab of an issue with nothing written holds its open question, with a requirement in its tree or none", async ({
  page,
}) => {
  const { key } = await createIssue({ project: PROJECT, title: "Keep the log" });
  const question = "Which disk keeps the log?";
  const ask = await createAsk(key, { question });
  const open = viewPanel(page, "Decisions").getByRole("region", { name: "Open questions" });
  const expectQuestion = async () => {
    await page.goto(`/issues/${key}/decisions`);
    await expectView(page, "Decisions");
    await expect(open.getByRole("link", { exact: true, name: question })).toHaveAttribute(
      "href",
      `/issues/${key}/asks/${ask.id}`
    );
  };
  await expectQuestion();
  await requirementIn(key, "The log keeps every photo.");
  await expectQuestion();
});

// SLOW(>=2s): one issue, a requirement in its tree, and three page loads.
test("views-unwritten-verification: the Verification tab of an issue with nothing written shows the command for its document until the tree holds a requirement", async ({
  page,
}) => {
  const { key } = await createIssue({ project: PROJECT, title: "Keep the log" });
  const panel = viewPanel(page, "Verification");
  const command = panel.getByText(`dispatch artifact --issue ${key} --name verification.md`);
  for (const search of ["", "?conversation=tree"]) {
    await page.goto(`/issues/${key}/verification${search}`);
    await expectView(page, "Verification");
    await expect(command).toBeVisible();
  }
  await requirementIn(key, "The log keeps every photo.");
  await page.goto(`/issues/${key}/verification`);
  await expect(panel).toContainText("The log keeps every photo.");
  await expect(command).toHaveCount(0);
});

// SLOW(>=2s): one issue with a plan of 142 table rows and a typed step, and a page load.
test("views-plan: the Plan tab holds the whole written plan, its tables and its typed step with what the step serves", async ({
  page,
}) => {
  const { key } = await createIssue({
    project: PROJECT,
    spec: `:::requirement{#r1}\n${SPEC}\n:::\n`,
    title: "Keep the log",
  });
  const rows = Array.from({ length: 142 }, (_, at) => `| ${at + 1} | Row ${at + 1} of the plan |`);
  await createIssueArtifact(key, {
    content: `| Row | Work |\n| --- | --- |\n${rows.join("\n")}\n\n:::plan_task{#t0 serves="dispatch://${key}/spec#b-r1"}\nWrite the log.\n:::\n`,
    name: "plan.md",
  });
  await page.goto(`/issues/${key}/plan`);
  await expectView(page, "Plan");
  const plan = viewPanel(page, "Plan");
  await expect(plan.getByRole("cell", { exact: true, name: "Row 1 of the plan" })).toBeVisible();
  const last = plan.getByRole("cell", { exact: true, name: "Row 142 of the plan" });
  await last.scrollIntoViewIfNeeded();
  await expect(last).toBeVisible();
  await expect(
    plan.getByTestId("plan-task-serves").getByRole("link", { exact: true, name: SPEC })
  ).toHaveAttribute("href", `/issues/${key}/spec#b-r1`);
});

function longText(of: string): string {
  return Array.from({ length: 60 }, (_, at) => `Line ${at + 1} of the ${of}.`).join("\n\n");
}

async function longPlan(key: string): Promise<void> {
  const steps = Array.from(
    { length: 8 },
    (_, at) => `:::plan_task{#t${at}}\nWrite photo ${at} to the log.\n:::`
  );
  await createIssueArtifact(key, {
    content: `${longText("plan")}\n\n${steps.join("\n\n")}\n`,
    name: "plan.md",
  });
}

/** How far the first line of a tab's panel, its first text or control, stands below the tab row. */
function roomBelowTheRow(page: Page, view: IssueView): Promise<number> {
  return viewPanel(page, view).evaluate((panel) => {
    const row = document.querySelector('[data-testid="issue-tabs"]')?.getBoundingClientRect();
    const walker = document.createTreeWalker(panel, NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      let box: DOMRect | undefined;
      if (node instanceof Text && node.data.trim() !== "") {
        const range = document.createRange();
        range.selectNodeContents(node);
        box = range.getBoundingClientRect();
      } else if (node instanceof HTMLElement && node.matches("button, input, textarea")) {
        box = node.getBoundingClientRect();
      }
      if (box !== undefined && box.height > 0) return box.top - (row?.bottom ?? Number.NaN);
    }
    return Number.NaN;
  });
}

// SLOW(>=2s): one issue with a written spec, verification and plan; four tabs in two views at two
// widths.
test("views-room-below: at 390 and 1280 px the first line of Spec, Verification, Plan and Decisions stands at least 8 px below the tab row, in today's view and in the tree", async ({
  page,
}) => {
  const { key } = await createIssue({
    project: PROJECT,
    spec: longText("spec"),
    title: "Keep the log",
  });
  await createIssueArtifact(key, { content: longText("checks"), name: "verification.md" });
  await longPlan(key);
  const firstWords = {
    Decisions: "This issue has no decisions yet.",
    Plan: "Line 1 of the plan.",
    Spec: "Line 1 of the spec.",
    Verification: "Line 1 of the checks.",
  } as const;
  for (const width of [390, 1280]) {
    await page.setViewportSize({ height: 800, width });
    for (const conversation of ["today", "tree"]) {
      for (const [view, tab] of VIEWS) {
        await page.goto(`/issues/${key}/${tab}?conversation=${conversation}`);
        await expectView(page, view);
        const panel = viewPanel(page, view);
        await expect(panel.getByText(firstWords[view], { exact: true }).first()).toBeVisible();
        if (view === "Spec")
          await expect(panel.locator("[data-spec-toolbar] button").first()).toBeVisible();
        await expect
          .poll(
            () => roomBelowTheRow(page, view),
            `the first line of ${view} at ${width} px in the ${conversation} view`
          )
          .toBeGreaterThanOrEqual(8);
      }
    }
  }
});

async function longConversation(key: string): Promise<string> {
  const first = await postIn(key, "The log loses photos.");
  for (let at = 1; at <= 40; at += 1) await postIn(key, `Thought ${at} about the log.`);
  return first;
}

const LEFT_PAGES: readonly {
  readonly what: string;
  readonly words: string;
  readonly open: (key: string) => Promise<string>;
}[] = [
  {
    open: async () => "spec",
    what: "the written spec",
    words: "Line 30 of the spec.",
  },
  {
    open: async (key) => {
      await createIssueArtifact(key, { content: longText("checks"), name: "verification.md" });
      return "verification";
    },
    what: "the written verification",
    words: "Line 30 of the checks.",
  },
  {
    open: async (key) => {
      await longPlan(key);
      return "plan";
    },
    what: "the plan",
    words: "Line 30 of the plan.",
  },
  {
    open: async (key) => {
      await longPlan(key);
      return "plan?task=t2";
    },
    what: "the plan, opened at a task",
    words: "Line 30 of the plan.",
  },
  {
    open: async (key) => {
      const { artifact } = await createIssueArtifact(key, {
        content: longText("notes"),
        name: "notes.md",
      });
      return `artifacts/${artifact.slug}`;
    },
    what: "a document",
    words: "Line 30 of the notes.",
  },
  {
    open: async (key) => {
      const quote = "Line 2 of the spec.";
      const { id } = await createComment(key, {
        anchor: { artifact: "spec", quote },
        body: "Which log?",
      });
      return `spec?comment=${id}`;
    },
    what: "the written spec, opened at a comment",
    words: "Line 30 of the spec.",
  },
  {
    open: async (key) => {
      const question =
        ':::ask{#which urgency="med" multiple="false"}\nWhich log?\n\n- The old log\n- The new log\n:::';
      const { artifact } = await createIssueArtifact(key, {
        content: `${question}\n\n${longText("notes")}`,
        name: "notes.md",
      });
      return `artifacts/${artifact.slug}#b-which`;
    },
    what: "a document, opened at the block of its question",
    words: "Line 30 of the notes.",
  },
  {
    open: async (key) => {
      await longConversation(key);
      return "conversation";
    },
    what: "the whole conversation",
    words: "Thought 25 about the log.",
  },
  {
    open: async (key) =>
      `conversation?conversation=tree&row=comment/${await longConversation(key)}`,
    what: "the whole conversation, opened at a row",
    words: "Thought 25 about the log.",
  },
];

for (const { open, what, words } of LEFT_PAGES) {
  // SLOW(>=2s): one issue with a text longer than the window, a page load, the Inbox, and Back twice.
  test(`views-return: Back from the Inbox returns to the line that was read in ${what}`, async ({
    page,
  }) => {
    const { key } = await createIssue({
      project: PROJECT,
      spec: `:::requirement{#r1}\n${SPEC}\n:::\n\n${longText("spec")}\n`,
      title: "Keep the log",
    });
    await page.goto(`/issues/${key}/${await open(key)}`);
    const line = page
      .locator("article, [data-tree-row]")
      .getByText(words, { exact: true })
      .filter({ visible: true });
    const drawn = page
      .locator("[data-document-drawn], [data-tree-row]:focus")
      .filter({ visible: true });
    const placeOf = async () => Math.round((await line.boundingBox())?.y ?? Number.NaN);
    await expect(line).toBeVisible();
    await expect(drawn).toHaveCount(1);
    await line.evaluate((each) => each.scrollIntoView({ block: "center" }));
    await page.evaluate(() => new Promise((next) => requestAnimationFrame(next)));
    const read = await placeOf();
    for (const visit of ["first", "second"]) {
      await page.getByRole("link", { name: /^Inbox/ }).click();
      await expect(page).toHaveURL((url) => url.pathname === "/");
      await expect(line).toHaveCount(0);
      await page.goBack();
      await expect(drawn).toHaveCount(1);
      await expect.poll(placeOf, `the line after the ${visit} Back`).toBe(read);
    }
  });
}

const ELEVEN = [
  "Dashboard",
  "Conversation",
  "Spec",
  "Verification",
  "Decisions",
  "Plan",
  /^Threads( \d+)?$/u,
  /^Artifacts( \d+)?$/u,
  "Children",
  "Activity",
  "Collaborators",
];

function readRow(page: Page) {
  return issueTabList(page).evaluate((list) => {
    const selected = list.querySelector('[role="tab"][aria-selected="true"]');
    if (selected === null) throw new Error("no tab of the row is selected");
    let lined: Element | null = list;
    while (lined !== null && Number.parseFloat(getComputedStyle(lined).borderBottomWidth) === 0) {
      lined = lined.parentElement;
    }
    const line =
      lined === null
        ? Number.NaN
        : lined.getBoundingClientRect().bottom -
          Number.parseFloat(getComputedStyle(lined).borderBottomWidth);
    const row = list.getBoundingClientRect();
    const tab = selected.getBoundingClientRect();
    const inRow = (box: DOMRect) => box.left >= row.left - 0.5 && box.right <= row.right + 0.5;
    const x = (Math.max(tab.left, row.left) + Math.min(tab.right, row.right)) / 2;
    const hits = (y: number) => {
      const hit = document.elementFromPoint(x, y);
      return hit !== null && selected.contains(hit);
    };
    const all = [...list.querySelectorAll('[role="tab"]')].map((each) =>
      each.getBoundingClientRect()
    );
    const tops = all.map((box) => Math.round(box.top));
    const root = document.documentElement;
    return {
      everyTabInSight: all.every(inRow),
      height: Math.round(tab.height),
      hitsItsBottom: hits(tab.bottom - 1),
      hitsItsTop: hits(tab.top + 1),
      inSight: inRow(tab),
      name: selected.textContent,
      onLastLine: Math.round(tab.top) === Math.max(...tops),
      scrolls: list.scrollWidth > list.clientWidth + 0.5,
      secondRow: list.scrollHeight > list.clientHeight + 0.5,
      sideways: Math.max(0, root.scrollWidth - root.clientWidth),
      underlineOffTheLine: Math.abs(tab.bottom - line),
    };
  });
}

for (const { hasTouch, width } of [
  { hasTouch: true, width: 390 },
  { hasTouch: true, width: 700 },
  { hasTouch: false, width: 1440 },
] as const) {
  const how = `${width} px ${hasTouch ? "by touch" : "with a mouse"}`;
  // The row takes the lines it needs: INFRA-1196 R18 lets it scroll sideways at no width.
  const shape = { everyTabInSight: true, scrolls: false, secondRow: false, sideways: 0 };
  test.describe(how, () => {
    test.use({ hasTouch, viewport: { height: 844, width } });

    // SLOW(>=2s): one issue, a page load, eleven presses and a deep link.
    test(`views-one-row: at ${how} the eleven tabs of an issue all stand in sight with nothing to scroll, with no View pill; each opens its panel, the underlines of the last line lie on the row's line, the selected tab stands in sight after a deep link, and the page does not scroll sideways`, async ({
      page,
    }) => {
      const { key } = await createIssue({ project: PROJECT, spec: SPEC, title: "Keep the log" });
      await page.goto(`/issues/${key}/conversation`);
      await expectView(page, "Conversation");
      const tabs = issueTabList(page).getByRole("tab");
      await expect(tabs).toHaveText(ELEVEN);
      await expect(page.getByRole("group", { exact: true, name: "View" })).toHaveCount(0);
      await expect(page.getByTestId("issue-tabs").locator("[aria-pressed]")).toHaveCount(0);
      await expect.poll(() => readRow(page), "the row at the conversation").toMatchObject(shape);

      for (const tab of await tabs.all()) {
        const name = await tab.textContent();
        await tab.click();
        await expect(tab).toHaveAttribute("aria-selected", "true");
        const panel = page.locator(`[id="${await tab.getAttribute("aria-controls")}"]`);
        await expect(panel, `${name}'s panel`).toBeVisible();
        await expect(panel).toHaveAttribute(
          "aria-labelledby",
          (await tab.getAttribute("id")) ?? ""
        );
        await expect(page.locator('[role="tabpanel"][id^="issue-"]:visible')).toHaveCount(1);
        await expect
          .poll(() => readRow(page), `the row with ${name} selected`)
          .toMatchObject({ ...shape, inSight: true, name });
        const read = await readRow(page);
        // Collaborators, the last tab, is always on the last line.
        if (read.onLastLine) {
          expect(read.underlineOffTheLine, `${name}'s underline to the row's line`).toBeLessThan(
            0.5
          );
        }
        if (hasTouch) {
          expect(read.height, `the height of ${name}`).toBeGreaterThanOrEqual(44);
          expect(read, `a finger at both ends of ${name}`).toMatchObject({
            hitsItsBottom: true,
            hitsItsTop: true,
          });
        }
      }

      await page.goto(`/issues/${key}/collaborators`);
      const collaborators = tabs.filter({ hasText: "Collaborators" });
      await expect(collaborators).toHaveAttribute("aria-selected", "true");
      await expect(page.locator("#issue-collaborators-panel")).toBeVisible();
      await expect
        .poll(() => readRow(page), "the row after a deep link to Collaborators")
        .toMatchObject({ ...shape, inSight: true, name: "Collaborators", onLastLine: true });
    });
  });
}

async function questionUnder(key: string, post: string, question: string): Promise<string> {
  const asked = await fetch(new URL(`/api/v2/issues/${key}/asks`, baseUrl), {
    body: JSON.stringify({
      actor: { id: sessionIds.planner, kind: "session" },
      options: [{ label: "The first way" }, { label: "The second way" }],
      question,
      under: `dispatch://${key}/comment/${post}`,
    }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(asked.ok, `a question in ${key}: ${await asked.clone().text()}`).toBe(true);
  const { id }: { readonly id: string } = await asked.json();
  return id;
}

for (const width of [390, 1024]) {
  test.describe(`${width} px by touch`, () => {
    test.use({ hasTouch: true, viewport: { height: 1300, width } });

    // SLOW(>=2s): one issue with one open question, two page loads and one answer sent by touch
    // while every frame is read.
    test(`views-room-stays: at ${width} px by touch, the answer to the last open question takes "Waiting on you" from the header and the count from Threads, their room stays, and the row below the question stands still in every frame; the next load keeps no room`, async ({
      page,
    }) => {
      await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
      const { key } = await createIssue({ project: PROJECT, title: "Keep the log" });
      const post = await postIn(key, "A store whose readers agree.");
      const id = await questionUnder(key, post, "Which way keeps the order?");
      const later = await postIn(key, "A post after the question.");
      await page.goto(`/issues/${key}/conversation?conversation=tree`);
      const below = `[data-tree-row="comment/${later}"]`;
      const question = page.locator(`[data-tree-row="ask/${id}"]`);
      const turn = page.getByTestId("issue-whose-turn");
      const threads = issueTabList(page).getByRole("tab", { name: /^Threads/u });
      await expect(page.locator(below)).toBeVisible();
      await expect(turn).toHaveText("Waiting on you (1)");
      await expect(threads).toHaveAccessibleName("Threads 1");
      await question
        .locator("label:has(> [data-ask-option])")
        .filter({ hasText: "The second way" })
        .tap();
      await expect(question.getByRole("radio", { name: "The second way" })).toBeChecked();
      const before = await page.locator(below).evaluate((row) => row.getBoundingClientRect().top);
      await watchRow(page, below);
      await question.locator("[data-ask-action]").tap();
      await expect(page.locator(`[data-tree-row="ask/${id}/answer"]`)).toBeVisible();
      await expect(turn).toHaveCount(0);
      await expect(threads).toHaveAccessibleName("Threads");
      await page.waitForTimeout(700);
      expect(
        stillFaults(await takeFrames(page), before),
        "the row below stood still in every frame from the press until 700 ms after the answer, the header and the tab row changed"
      ).toEqual([]);
      await expect(threads).toHaveText("Threads");

      await page.reload();
      await expect(page.locator(below)).toBeVisible();
      await expect(threads).toHaveAccessibleName("Threads");
      await expect(page.getByTestId("issue-attention").locator("[data-kept]")).toHaveCount(0);
      await expect(threads.locator("[data-kept]")).toHaveCount(0);
    });
  });
}

interface TabRowFrame {
  readonly top: number;
  readonly turn: boolean;
}

function recordTabRow(): void {
  const frames: TabRowFrame[] = [];
  Object.assign(globalThis, { tabRowFrames: frames });
  const read = () => {
    const row = document.querySelector('[role="tablist"][aria-label="Issue detail"]');
    if (row !== null && document.querySelector('[data-testid="issue-header"]') !== null) {
      frames.push({
        top: row.getBoundingClientRect().top + window.scrollY,
        turn: document.querySelector('[data-testid="issue-whose-turn"]') !== null,
      });
    }
    requestAnimationFrame(read);
  };
  requestAnimationFrame(read);
}

async function issueOnTheReader(title: string): Promise<string> {
  const { key } = await createIssue({ project: PROJECT, title });
  await patchIssue(key, { assignee: "alice" });
  return key;
}

async function fourWaitingKinds(): Promise<Record<"none" | "other" | "reply" | "yours", string>> {
  const yours = await issueOnTheReader("A question waits on the reader");
  await createAsk(yours, { question: "Which width does it read first?" }, asAgent);
  const reply = await issueOnTheReader("A reply waits on the reader");
  const thread = await createComment(reply, { body: "Does the count hold this thread?" });
  await createComment(
    reply,
    { body: "It holds it until you read it.", reply_to: thread.id },
    asAgent
  );
  const other = await issueOnTheReader("A question waits on another person");
  const asked = await createAsk(other, { question: "Which typeface?" }, asAgent);
  await handAskOn(asked.id, "bob");
  const none = await issueOnTheReader("Nothing waits on anyone");
  await expect
    .poll(async () => {
      const rows = (await listMyReplies({ issue: reply, state: "unread" })).rows ?? [];
      const onOther = (await getIssue(other)).open_asks?.[0]?.waiting_on_person;
      return rows.some((row) => row.thread_id === thread.id) && onOther === "bob";
    })
    .toBe(true);
  return { none, other, reply, yours };
}

const WAITING_KINDS = [
  ["a question that waits on the reader", "yours", "Waiting on you (1)"],
  ["only a reply the reader has not read", "reply", "Waiting on you (1)"],
  ["only a question that waits on another person", "other", null],
  ["nothing that waits", "none", null],
] as const;

// SLOW(>=2s): four issues, each loaded at three widths with the reads of what waits held 1.5 s
// while every frame of the tab row is read.
test("views-turn-still: with the reads of what waits held 1.5 s, the tab row stands where it was first drawn at 390, 800 and 1440 px, for a question on the reader, a reply alone, a question on another person and nothing", async ({
  page,
}) => {
  test.setTimeout(240_000);
  const keys = await fourWaitingKinds();
  await page.addInitScript(recordTabRow);
  const seen: string[] = [];
  const faults: string[] = [];
  for (const width of [390, 800, 1440]) {
    for (const [kind, name, words] of WAITING_KINDS) {
      const key = keys[name];
      const at = `${kind} at ${width} px`;
      await page.goto("about:blank");
      await page.unrouteAll({ behavior: "wait" });
      await page.setViewportSize({ height: 900, width });
      const late = new Set([
        `/api/v1/issues/${key}/asks`,
        `/api/v1/issues/${key}/decisions`,
        `/api/v1/issues/${key}/coverage`,
        "/api/v1/me/replies",
      ]);
      const held = new Set<string>();
      await page.route(
        (url) => late.has(url.pathname),
        async (route) => {
          if (route.request().method() === "GET") {
            held.add(new URL(route.request().url()).pathname);
            await new Promise((done) => setTimeout(done, 1_500));
          }
          await route.fallback();
        }
      );
      await page.goto(`/issues/${key}/conversation`);
      const turn = page.getByTestId("issue-whose-turn");
      if (words === null) {
        await page.waitForTimeout(2_500);
        await expect(turn, at).toHaveCount(0);
      } else {
        await expect(turn, at).toHaveText(words, { timeout: 15_000 });
      }
      await page.waitForTimeout(500);
      const frames: TabRowFrame[] = await page.evaluate(() => {
        const read: unknown = Reflect.get(globalThis, "tabRowFrames");
        return Array.isArray(read) ? read : [];
      });
      const first = frames[0];
      const last = frames.at(-1);
      if (held.size < late.size || first === undefined || last === undefined) {
        faults.push(
          `UNKNOWN ${at}: ${held.size} of ${late.size} reads held, ${frames.length} frames`
        );
        continue;
      }
      const moved = frames.filter((frame) => Math.abs(frame.top - last.top) > 0.5).length;
      const counted = frames.findIndex((frame) => frame.turn);
      seen.push(
        `${at}: tab row top ${first.top} px first, ${last.top} px last, count from frame ${counted} of ${frames.length}`
      );
      if (moved > 0)
        faults.push(`${at}: ${moved} of ${frames.length} frames away from ${last.top} px`);
    }
  }
  console.log(seen.join("\n"));
  expect(faults, seen.join("\n")).toEqual([]);
});

// SLOW(>=2s): one issue with two requirements and a plan, a page load and two presses.
test("views-plan-query: the Plan tab shows each requirement of the tree with the plan step that serves it above the written plan, and each press on the step opens it there", async ({
  page,
}) => {
  const { key } = await createIssue({ project: PROJECT, title: "Keep the log" });
  const photos = await requirementIn(key, "The log keeps every photo.");
  const order = await requirementIn(key, "The log keeps the order of its writes.");
  const words = "Write each photo to the log at its place.";
  await planOfOneStep(key, words, [photos, order]);

  await page.setViewportSize({ height: 800, width: 1280 });
  await page.goto(`/issues/${key}/plan`);
  await expectView(page, "Plan");
  const tree = page.locator('[data-tree-view="plan"]');
  const rows = planRows(page);
  await expect(rows).toHaveCount(2);
  await expect(rows.nth(0)).toContainText("The log keeps every photo.");
  await expect(rows.nth(1)).toContainText("The log keeps the order of its writes.");
  for (const at of [0, 1]) await expect(rows.nth(at).locator("[data-view-step]")).toHaveText(words);

  const written = viewPanel(page, "Plan").getByTestId("plan-tab");
  const first = written.getByText("Line 1 of the written plan.", { exact: true });
  await expect(first).toBeVisible();
  await expect(written.getByText("Line 60 of the written plan.", { exact: true })).toBeVisible();
  const [above, below] = await Promise.all([tree.boundingBox(), written.boundingBox()]);
  if (above === null || below === null) throw new Error("the view draws no box");
  expect(above.y + above.height).toBeLessThanOrEqual(below.y);

  const step = writtenPlanStep(page, words);
  await expect(step).not.toBeInViewport();
  const link = rows.nth(1).locator("[data-view-open-step]");
  await expect(link).toHaveAccessibleName(`Open in the plan: ${words}`);
  for (const press of ["first", "second"]) {
    await link.click();
    await expect(step, `the ${press} press opens the step`).toBeInViewport();
    await expect(page).toHaveURL(new RegExp(`/issues/${key}/plan#b-t0$`));
    await link.scrollIntoViewIfNeeded();
    await expect(step).not.toBeInViewport();
  }
});

// SLOW(>=2s): one plan of 60 lines, three page loads that each hold one read back, and Back.
test("views-plan-late: while the tree or the view's code is read the loaded plan is not on the screen, then it comes in one frame with the requirements above it, at the top or at the step its address names, and Back returns there", async ({
  page,
}) => {
  const { key } = await createIssue({ project: PROJECT, title: "Keep the log" });
  const photos = await requirementIn(key, "The log keeps every photo.");
  const words = "Write each photo to the log at its place.";
  await planOfOneStep(key, words, [photos]);
  await page.setViewportSize({ height: 800, width: 1280 });
  const written = page.getByTestId("plan-tab");
  const rows = planRows(page);
  const step = writtenPlanStep(page, words);

  const treeRead = "**/api/v2/issues/*/tree**";
  const viewCode = "**/assets/TreeViewTab-*.js";
  for (const [address, held, answered] of [
    ["plan", treeRead, viewCode],
    ["plan", viewCode, treeRead],
    ["plan#b-t0", treeRead, viewCode],
  ] as const) {
    const asked = Promise.withResolvers<void>();
    const answer = Promise.withResolvers<void>();
    await page.route(held, async (route) => {
      asked.resolve();
      await answer.promise;
      await route.continue();
    });
    await page.goto("about:blank");
    const other = page.waitForResponse(answered);
    await page.goto(`/issues/${key}/${address}`);
    await Promise.all([asked.promise, other]);
    await expect(written).toContainText("Line 60 of the written plan.");
    await expect(written, `${address} without ${held}`).toBeHidden();
    const frames = await page.evaluateHandle(() => {
      const seen: string[] = [];
      const look = () => {
        const drawn = ['[data-tree-view="plan"]', '[data-testid="plan-tab"]'].filter(
          (part) => (document.querySelector(part)?.getClientRects().length ?? 0) > 0
        );
        const now = drawn.join(" ");
        if (now !== seen.at(-1)) seen.push(now);
        requestAnimationFrame(look);
      };
      look();
      return seen;
    });
    answer.resolve();
    await expect(rows).toHaveCount(1);
    await expect(written).toBeVisible();
    expect(await frames.jsonValue(), `${address} without ${held}`).toEqual([
      "",
      '[data-tree-view="plan"] [data-testid="plan-tab"]',
    ]);
    if (address === "plan") {
      await expect(viewTab(page, "Plan")).toBeInViewport();
      await expect(rows).toBeInViewport();
      expect(await page.evaluate(() => window.scrollY)).toBe(0);
    } else {
      await expect(step).toBeInViewport();
    }
    await page.unroute(held);
  }

  const placeOf = async () => Math.round((await step.boundingBox())?.y ?? Number.NaN);
  await expect(async () => {
    const before = await placeOf();
    await page.evaluate(() => new Promise((drawn) => setTimeout(drawn, 300)));
    expect(await placeOf()).toBe(before);
  }).toPass();
  const read = await placeOf();
  await viewTab(page, "Decisions").evaluate((tab: HTMLElement) => tab.click());
  await expectView(page, "Decisions");
  await page.goBack();
  await expectView(page, "Plan");
  await expect(step).toBeInViewport();
  await expect.poll(placeOf).toBe(read);
});

const STEP_WORDS = [
  "Write each photo to the log at its place.",
  "Write each photo to the log in the order it came.",
  "Write each photo and the time it came to the log.",
] as const;

function literally(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

for (const width of [1280, 390]) {
  // SLOW(>=2s): a step pasted into a written plan and two edits of it, each read after its save, after Back and after a reload.
  test(`views-plan-edit: at ${width} px a step a person pastes into the written plan to serve two requirements is stored and stands under both; opened through each requirement in turn and changed in the written plan, it stands with its new words under both, also after Back and a reload`, async ({
    page,
  }) => {
    const { key } = await createIssue({ project: PROJECT, title: "Keep the log" });
    const photos = await requirementIn(key, "The log keeps every photo.");
    const order = await requirementIn(key, "The log keeps the order of its writes.");
    const plan = await writtenPlan(key, "");
    const storedPlan = async () => (await getArtifactText(plan)).markdown;
    const [pasted, ...changes] = STEP_WORDS;
    await page.setViewportSize({ height: 800, width });
    await page.goto(`/issues/${key}/plan`);
    await expectView(page, "Plan");
    const editor = documentEditor(page);
    await expect(editor).toBeEditable();
    await expect(editor.getByText("Line 60 of the written plan.", { exact: true })).toBeVisible();
    await placeCaretAtEnd(editor);
    await paste(page, { html: "", text: planStep("t0", pasted, [photos, order]) });
    const stored = new RegExp(
      `:::plan_task\\{#([^ }]+)[^}]*serves="${literally(`${photos} ${order}`)}"[^}]*\\}\\n${literally(pasted)}\\n:::`
    );
    await expect.poll(storedPlan, { timeout: 15_000 }).toMatch(stored);
    const step = stored.exec(await storedPlan())?.[1];
    if (step === undefined) throw new Error("the stored plan holds no step");

    const rows = planRows(page);
    let words: string = pasted;
    const expectUnderBoth = async (moment: string) => {
      await expectView(page, "Plan");
      await expect(rows).toHaveCount(2);
      for (const row of [0, 1]) {
        await expect(
          rows.nth(row).locator("[data-view-step]"),
          `at ${width} px after ${moment}, the step under requirement ${row + 1}`
        ).toHaveText(words);
      }
    };
    await expectUnderBoth("the paste");
    await page.reload();
    await expect(writtenPlanStep(page, words)).toHaveCount(1);
    await expectUnderBoth("a reload");

    for (const [through, next] of changes.entries()) {
      await rows.nth(through).locator("[data-view-open-step]").click();
      await expect(page).toHaveURL(new RegExp(`/issues/${key}/plan#b-${literally(step)}$`));
      await expect(writtenPlanStep(page, words)).toBeInViewport();
      await selectEditorQuote(page, words);
      await page.keyboard.type(next);
      await expect.poll(storedPlan, { timeout: 15_000 }).toContain(`\n${next}\n:::`);
      words = next;
      await expectUnderBoth(`the save through requirement ${through + 1}`);
      await page.goBack();
      await expect(page).toHaveURL(new RegExp(`/issues/${key}/plan$`));
      await expectUnderBoth(`Back through requirement ${through + 1}`);
      await page.reload();
      await expectUnderBoth(`a reload through requirement ${through + 1}`);
    }
  });
}
