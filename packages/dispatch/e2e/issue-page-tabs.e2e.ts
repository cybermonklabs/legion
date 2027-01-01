/** @stack real the new issue page, opened with `?issue_page=new`, draws the tested conversation
 *  tree on Conversation and the tree's views on Spec, Verification and Decisions wherever today's
 *  page does; the written document stands where today's page draws it; each count is the number
 *  of entries its view draws */

import {
  answerAsk,
  baseUrl,
  createAsk,
  createIssue,
  createProject,
  e2eAgentToken,
  editArtifact,
  getArtifact,
  userHeaders,
} from "./api";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";

test.use({ conversation: "rule" });

const PROJECT = "LOG";

const DESK = { height: 900, width: 1440 } as const;

const SESSION = { id: sessionIds.planner, kind: "session" as const };

const WORDS = {
  answer: "Keep the order of the writes.",
  first: "Writes keep their order.",
  only: "Two writes read back in the order they were made.",
  post: "A reader must never see a later write before an earlier one.",
  question: "Which order should the log keep?",
  reply: "A reply written on the new page.",
  second: "A read sees every earlier write.",
  shared: "A read after two writes sees both of them.",
} as const;

interface Written {
  readonly address: string;
}

interface Seeded {
  readonly key: string;
  readonly first: Written;
  readonly second: Written;
  readonly only: Written;
  readonly shared: Written;
}

function rowIdOf(address: string): string {
  return address.replace(/^dispatch:\/\//, "");
}

async function nodeOperations(key: string, ops: readonly object[]): Promise<readonly Written[]> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/node-operations`, baseUrl), {
    body: JSON.stringify({ actor: SESSION, ops }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.status, `a session's node operations: ${await response.clone().text()}`).toBe(
    200
  );
  const answer: { readonly nodes: readonly Written[] } = await response.json();
  return answer.nodes;
}

async function storedTexts(key: string): Promise<readonly string[]> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/tree?view=conversation`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the conversation read: ${await response.clone().text()}`).toBe(200);
  const page: { readonly nodes: readonly { readonly text: string }[] } = await response.json();
  return page.nodes.map((node) => node.text);
}

async function seedTree(): Promise<Seeded> {
  await createProject({ key: PROJECT, name: "Ordered log" });
  const issue = await createIssue({ project: PROJECT, title: "Keep the log in order" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Write order" }, { label: "Clock order" }], question: WORDS.question },
    { actor: SESSION, as: "agent" }
  );
  await answerAsk(ask.id, {
    expected_edited_at: null,
    selected: ["Write order"],
    text: WORDS.answer,
  });
  const posted = await fetch(new URL(`/api/v2/issues/${issue.key}/comments`, baseUrl), {
    body: JSON.stringify({ body: WORDS.post, under: `dispatch://${issue.key}` }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(posted.ok, `the person's post: ${await posted.clone().text()}`).toBe(true);
  const source = `dispatch://${issue.key}/ask/${ask.id}`;
  const [first, second] = await nodeOperations(issue.key, [
    { kind: "requirement", op: "create", text: WORDS.first, under: source },
    { kind: "requirement", op: "create", text: WORDS.second, under: source },
  ]);
  const [only, shared] = await nodeOperations(issue.key, [
    {
      fields: { negative_control: "Swap the two writes." },
      kind: "check",
      op: "create",
      serves: [first.address],
      text: WORDS.only,
      under: first.address,
    },
    {
      fields: { negative_control: "Drop the second write." },
      kind: "check",
      op: "create",
      serves: [first.address, second.address],
      text: WORDS.shared,
      under: first.address,
    },
  ]);
  if (first === undefined || second === undefined || only === undefined || shared === undefined) {
    throw new Error("the seed wrote fewer nodes than it asked for");
  }
  return { first, key: issue.key, only, second, shared };
}

function newPage(path: string): string {
  const url = new URL(path, "http://page.invalid");
  url.searchParams.set("issue_page", "new");
  return `${url.pathname}${url.search}${url.hash}`;
}

async function openNew(page: Page, path: string): Promise<void> {
  await page.setViewportSize(DESK);
  await page.goto(newPage(path));
  await expect(page.locator("[data-issue-page]"), `${path} drew today's page`).toHaveCount(1);
}

function countOf(page: Page, view: "decisions" | "spec" | "verification"): Locator {
  return page.locator(`[data-issue-page] [data-signal-count="${view}"]`);
}

function distinct(page: Page, attribute: string): Promise<number> {
  return page
    .locator(`[${attribute}]`)
    .evaluateAll(
      (found, name) => new Set(found.map((each) => each.getAttribute(name))).size,
      attribute
    );
}

test("tabs-conversation: Conversation draws the conversation tree, and a reply written there is stored and stands after a reload", async ({
  page,
}) => {
  const seeded = await seedTree();
  await openNew(page, `/issues/${seeded.key}/conversation`);
  const tree = page.getByRole("tree", { name: "Conversation tree" });
  await expect(page.locator("[data-conversation-tree]")).toBeVisible();
  await expect(
    page.locator("[data-issue-body]"),
    "the outline is drawn on Conversation"
  ).toHaveCount(0);
  for (const written of [seeded.first, seeded.second, seeded.only, seeded.shared]) {
    await expect(tree.locator(`[data-tree-row="${rowIdOf(written.address)}"]`)).toBeVisible();
  }

  const post = tree.locator('[data-tree-row][data-tree-kind="post"]').first();
  await post.focus();
  await page.keyboard.press("Enter");
  await expect(page.locator("[data-tree-line]")).toHaveCount(1);
  await page.keyboard.type(WORDS.reply);
  const stored = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      /\/(comments|node-operations)$/.test(new URL(response.url()).pathname)
  );
  await page.keyboard.press("Escape");
  expect((await stored).ok(), "the reply's write was refused").toBe(true);
  await expect.poll(() => storedTexts(seeded.key)).toContain(WORDS.reply);

  await page.reload();
  await expect(page.locator("[data-issue-page]")).toHaveCount(1);
  await expect(tree.getByText(WORDS.reply, { exact: true })).toBeVisible();
});

test("tabs-views: Spec, Verification and Decisions draw the tree's views, and each count is the number of entries its view draws", async ({
  page,
}) => {
  const seeded = await seedTree();
  await openNew(page, `/issues/${seeded.key}/spec`);
  for (const requirement of [seeded.first, seeded.second]) {
    await expect(
      page.locator(`[data-view-requirement="${rowIdOf(requirement.address)}"]`).first()
    ).toBeVisible();
  }
  await expect(page.getByText("This issue has no statements yet.")).toHaveCount(0);
  await expect(page.locator("[data-issue-body]")).toHaveCount(0);
  await expect(countOf(page, "spec")).toHaveText("2");

  await openNew(page, `/issues/${seeded.key}/verification`);
  for (const check of [seeded.only, seeded.shared]) {
    await expect(
      page.locator(`[data-view-check="${rowIdOf(check.address)}"]`).first()
    ).toBeVisible();
  }
  expect(await distinct(page, "data-view-check"), "the checks the Verification view draws").toBe(2);
  await expect(countOf(page, "verification")).toHaveText("2");

  await openNew(page, `/issues/${seeded.key}/decisions`);
  await expect(page.locator("[data-view-decision]").first()).toBeVisible();
  const decisions = await distinct(page, "data-view-decision");
  await expect(countOf(page, "decisions")).toHaveText(String(decisions));
});

test("tabs-row-address: a tree row's address draws the new page with that row holding the focus", async ({
  page,
}) => {
  const seeded = await seedTree();
  const row = rowIdOf(seeded.second.address);
  await openNew(page, `/issues/${seeded.key}/conversation?conversation=tree&row=${row}`);
  await expect(page.locator(`[data-tree-row="${row}"]`)).toBeFocused();
});

test("tabs-old-conversation: a child issue with no tree draws today's conversation on Conversation", async ({
  page,
}) => {
  await createProject({ key: PROJECT, name: "Ordered log" });
  const parent = await createIssue({ project: PROJECT, title: "The log" });
  const child = await createIssue({
    parent: parent.key,
    project: PROJECT,
    title: "One part of the log",
  });
  await openNew(page, `/issues/${child.key}/conversation`);
  await expect(page.getByRole("group", { name: "Conversations" })).toBeVisible();
  await expect(page.locator("[data-conversation-tree]")).toHaveCount(0);
  await expect(page.locator("[data-issue-body]")).toHaveCount(0);
});

const PROSE = "Notices are lost today. Each notice is kept until its reader has seen it.";

test("tabs-written-spec: an issue with a written spec of prose only draws that document with its version picker on Spec", async ({
  page,
}) => {
  await createProject({ key: PROJECT, name: "Ordered log" });
  const issue = await createIssue({ project: PROJECT, spec: `${PROSE}\n`, title: "Notices" });
  await openNew(page, `/issues/${issue.key}/spec`);
  await expect(page.getByText(PROSE)).toBeVisible();
  await expect(page.getByRole("button", { name: /^Version(?: |$)/ })).toBeVisible();
  await expect(page.getByText("This issue has no statements yet.")).toHaveCount(0);
});

const DECISION = "Store notices in a table";

test("tabs-decisions-keep: Keep on the Decisions tab stores the decision as kept, and the reload reads it back", async ({
  page,
}) => {
  await createProject({ key: PROJECT, name: "Ordered log" });
  const issue = await createIssue({
    project: PROJECT,
    spec: "Notices are lost today.\n\nStore each notice.\n",
    title: "Decision records",
  });
  const spec = await getArtifact(issue.primary_artifact_id ?? "");
  await editArtifact(
    spec.id,
    {
      ops: [
        {
          after: "end",
          markdown: `## Decisions\n\n:::decision{#d1}\n### ${DECISION}\n\nChosen for the simplest storage.\n:::\n`,
          op: "insert",
        },
      ],
      summary: "decided",
    },
    { as: "agent" }
  );
  await openNew(page, `/issues/${issue.key}/decisions`);
  const waiting = page.getByRole("region", { name: "Waiting for your review" });
  await expect(waiting.getByRole("heading", { name: DECISION })).toBeVisible();
  const kept = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" && new URL(response.url()).pathname.endsWith("/keep")
  );
  await waiting.getByRole("button", { name: "Keep" }).click();
  expect((await kept).ok(), "the Keep was refused").toBe(true);

  await page.reload();
  await expect(page.locator("[data-issue-page]")).toHaveCount(1);
  await expect(
    page.getByRole("region", { name: "Your decisions" }).getByRole("heading", { name: DECISION })
  ).toBeVisible();
  await expect(
    page.getByRole("region", { name: "Waiting for your review" }).getByRole("heading", {
      name: DECISION,
    })
  ).toHaveCount(0);
});
