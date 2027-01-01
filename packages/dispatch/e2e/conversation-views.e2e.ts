/** @stack real Spec, Verification, Plan and Decisions are views inside the Conversation tab of
 *  every issue: with a parent or none, open or done, with a written spec or none. Each view keeps
 *  its address, Back returns to the view before, and a written document stays readable beside the
 *  requirements of the tree. The bare address of an issue with nothing written opens the whole
 *  conversation. Back from another page returns to the line that was read. */

import {
  baseUrl,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  e2eAgentToken,
  patchIssue,
  userHeaders,
} from "./api";
import { whileStagedElementsAreCreated } from "./block-schema";
import {
  expectView,
  type IssueView,
  issueTabList,
  openView,
  viewPanel,
  viewTab,
} from "./issue-views";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";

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

async function planOfOneStep(key: string, words: string, serves: readonly string[]): Promise<void> {
  const lines = Array.from({ length: 60 }, (_, at) => `Line ${at + 1} of the written plan.`);
  await whileStagedElementsAreCreated(() =>
    createIssueArtifact(key, {
      content: `${lines.join("\n\n")}\n\n:::plan_task{#t0 serves="${serves.join(" ")}"}\n${words}\n:::\n`,
      name: "plan.md",
    })
  );
}

async function expectNoOldTab(page: Page): Promise<void> {
  const tabs = page.getByRole("tablist", { name: "Issue detail" });
  await expect(tabs.getByRole("tab", { name: "Activity" })).toBeVisible();
  for (const [view] of VIEWS) {
    await expect(tabs.getByRole("tab", { exact: true, name: view })).toHaveCount(0);
  }
}

function rowWords(page: Page, words: string, exact?: boolean): Locator {
  return viewPanel(page, "Conversation").locator("[data-tree-row]").getByText(words, { exact });
}

// SLOW(>=2s): four issues, and the four views of each.
test("views-everywhere: an issue with or without a parent, open or done, has no Spec, Verification, Plan or Decisions tab, and each address opens its view in Conversation", async ({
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
    await expectNoOldTab(page);
  }
});

// SLOW(>=2s): one issue, one page load, five presses and Back.
test("views-back: a press on a view changes the address, and Back returns to the view before", async ({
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
  await expectView(page, "Conversation");
  await page.goBack();
  await expect(page.getByRole("tab", { name: "Activity" })).toHaveAttribute(
    "aria-selected",
    "true"
  );
});

// SLOW(>=2s): one issue with 40 posts, and each view pressed twice with the mouse and the keyboard.
test("views-off: a second press on a view returns to the whole conversation at the place it was read, and Back opens the view again", async ({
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
      const button = viewTab(page, view);
      const pressIt = async () => {
        if (press === "mouse") return button.dispatchEvent("click");
        await button.evaluate((chip) => (chip as HTMLElement).focus({ preventScroll: true }));
        await page.keyboard.press("Enter");
      };
      await pressIt();
      await expectView(page, view);
      await expect(page).toHaveURL(new RegExp(`/issues/${key}/${address}$`));
      await pressIt();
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
  await viewTab(page, "Decisions").dispatchEvent("click");
  await expectView(page, "Decisions");
  await page.getByRole("tab", { exact: true, name: "Conversation" }).dispatchEvent("click");
  await expectView(page, "Conversation");
  await expect.poll(placeOf, "the place after a press on Conversation").toBe(read);
});

// SLOW(>=2s): each view opened and left twice with a real click, at two widths.
test("views-press: at 1440 and 390 px a click opens each view, and a click on the open view or on the Conversation tab returns to the whole conversation, where the page stands as before", async ({
  page,
}) => {
  const { key } = await createIssue({ project: PROJECT, title: "Press each view" });
  await requirementIn(key, "The log keeps every photo.");
  for (let at = 1; at <= 40; at += 1) await postIn(key, `Thought ${at} about the log.`);
  const conversation = page.getByRole("tab", { exact: true, name: "Conversation" });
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
      for (const back of [viewTab(page, view), conversation]) {
        await page.evaluate(() => window.scrollTo(0, 0));
        await viewTab(page, view).click();
        await expectView(page, view);
        await expect(page).toHaveURL(new RegExp(`/issues/${key}/${address}$`));
        await back.click();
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
test("views-both: a requirement of the tree and the written spec stand in the Spec view together, the requirement first", async ({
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
test("views-open-questions: the Decisions view of an issue with nothing written holds its open question, with a requirement in its tree or none", async ({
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
test("views-unwritten-verification: the Verification view of an issue with nothing written shows the command for its document until the tree holds a requirement", async ({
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
test("views-plan: the Plan view holds the whole written plan, its tables and its typed step with what the step serves", async ({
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

for (const width of [390, 800, 1280]) {
  // SLOW(>=2s): one issue and a page load.
  test(`views-one-row: every tab of the issue stands on one line at ${width} px, and the page does not scroll sideways`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 800, width });
    const { key } = await createIssue({ project: PROJECT, title: "Keep the log" });
    await page.goto(`/issues/${key}/conversation`);
    await expectView(page, "Conversation");
    await expect(page.getByRole("group", { exact: true, name: "View" })).toHaveCount(0);
    const tops = await issueTabList(page)
      .getByRole("tab")
      .evaluateAll((tabs) => tabs.map((each) => Math.round(each.getBoundingClientRect().top)));
    expect(new Set(tops).size, `the tabs stand at ${tops.join(", ")}`).toBe(1);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth - document.documentElement.clientWidth
      ),
      "the page's sideways scroll"
    ).toBeLessThanOrEqual(0);
  });
}

// SLOW(>=2s): one issue with two requirements and a plan, a page load and two presses.
test("views-plan-query: the Plan view shows each requirement of the tree with the plan step that serves it above the written plan, and each press on the step opens it there", async ({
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
  const rows = tree.locator("[data-view-requirement]");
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

  const step = written.getByRole("textbox", { name: "Document editor" }).getByText(words);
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
  const rows = page.locator('[data-tree-view="plan"] [data-view-requirement]');
  const step = written.getByRole("textbox", { name: "Document editor" }).getByText(words);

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
  await viewTab(page, "Decisions").evaluate((button: HTMLElement) => button.click());
  await expectView(page, "Decisions");
  await page.goBack();
  await expectView(page, "Plan");
  await expect(step).toBeInViewport();
  await expect.poll(placeOf).toBe(read);
});
