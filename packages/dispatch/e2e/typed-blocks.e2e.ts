/** @stack real asserts inside the live project-document editor */
import {
  baseUrl,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  userHeaders,
} from "./api";
import {
  newerSchemaVersion,
  restoreStagedType,
  STAGED_TYPE_REFUSAL,
  servedStagedCreatableSince,
  shippedStagedCreatableSince,
  stageType,
} from "./block-schema";
import { documentEditor } from "./editor";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

async function shipStagedType(): Promise<void> {
  await restoreStagedType();
  await expect.poll(() => servedStagedCreatableSince()).toBe(shippedStagedCreatableSince());
}

test.beforeEach(shipStagedType);
test.afterEach(shipStagedType);

test("typedBlockDirectiveRoundTrip", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProjectDocument("CORE", {
    content: ':::callout{#callout-1 kind="warning" title="Read this"}\nBody text.\n:::\n',
    name: "Typed blocks",
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto("/projects/CORE/documents/typed-blocks");

    const callout = documentEditor(page).locator('[data-proof-block-type="callout"]');
    await expect(callout).toContainText("Body text.");
    await expect(callout).toHaveAttribute("data-block-id", "callout-1");
    await expect(callout.locator("[data-proof-block-name]")).toHaveText("callout");
    await expect(callout.locator('[data-proof-block-attribute="kind"]')).toHaveText("warning");
    await expect(callout.locator('[data-proof-block-attribute="title"]')).toHaveText("Read this");
  } finally {
    await alice.close();
  }
});

test("a typed block's header shows the author's attributes and none of the internals", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProjectDocument("CORE", {
    content: ':::callout{#callout-1 kind="warning" title="Read this"}\nBody text.\n:::\n',
    name: "Typed blocks",
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto("/projects/CORE/documents/typed-blocks");
    const callout = documentEditor(page).locator('[data-proof-block-type="callout"]');
    const header = callout.locator("[data-proof-block-summary]");
    await expect(header).toBeVisible();

    await expect(header.locator("[data-proof-block-name]")).toHaveText("callout");
    await expect(header.locator("[data-proof-block-badge]")).toHaveText("warning");
    await expect(header.locator("[data-proof-block-title]")).toHaveText("Read this");

    await expect(header).not.toContainText("callout-1");
    await expect(header).not.toContainText("blockId");
    await expect(header.locator('[data-proof-block-attribute="blockId"]')).toHaveCount(0);

    const box = await header.boundingBox();
    expect(box?.height ?? 0).toBeLessThanOrEqual(40);
  } finally {
    await alice.close();
  }
});

function attributesOffTheirLabels(header: Locator): Promise<string[]> {
  return header.locator("[data-proof-block-attributes] > dt").evaluateAll((labels) =>
    labels.flatMap((label) => {
      const value = label.nextElementSibling;
      if (value?.tagName !== "DD") return [`${label.textContent}: no value follows it`];
      const words = (element: Element) => {
        const range = document.createRange();
        range.selectNodeContents(element);
        return range.getBoundingClientRect();
      };
      const labelWords = words(label);
      const valueWords = words(value);
      const after = valueWords.left - label.getBoundingClientRect().right;
      const wrong = [
        ...(Math.abs(valueWords.top - labelWords.top) > 1
          ? [`its value's line starts at ${valueWords.top}, its label's at ${labelWords.top}`]
          : []),
        ...(after > 8.5 ? [`its value starts ${after} px after its label`] : []),
      ];
      return wrong.length === 0 ? [] : [`${label.textContent}: ${wrong.join("; ")}`];
    })
  );
}

const PLAN_ROLE_BLOCK =
  ':::plan_role{#prober type="testing" model="prober-model"}\nProbe the change.\n:::\n';

async function createPlanRoleDocument(): Promise<void> {
  await stageType();
  await expect.poll(() => servedStagedCreatableSince()).toBe(newerSchemaVersion);
  const refused = await fetch(new URL("/api/v1/projects/CORE/artifacts", baseUrl), {
    body: JSON.stringify({ content: PLAN_ROLE_BLOCK, name: "Typed blocks" }),
    headers: { "Content-Type": "application/json", ...(await userHeaders("alice")) },
    method: "POST",
  });
  expect(refused.status).toBe(400);
  expect(await refused.json()).toMatchObject({
    code: "INVALID_MARKDOWN",
    error: expect.stringContaining(STAGED_TYPE_REFUSAL),
  });
  await shipStagedType();
  await createProjectDocument("CORE", { content: PLAN_ROLE_BLOCK, name: "Typed blocks" });
}

// SLOW(>=2s): 3.7 s in one one-worker run on this pod: it draws the block twice, in a document and
test("a typed block's attribute values sit beside their labels, in a document and in a body", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createPlanRoleDocument();
  const issue = await createIssue({ project: "CORE", title: "A role in a comment" });
  const comment = await createComment(
    issue.key,
    { body: PLAN_ROLE_BLOCK },
    { actor: { id: "e2e-typed-blocks-agent", kind: "session" }, as: "agent" }
  );
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto("/projects/CORE/documents/typed-blocks");
    const inDocument = documentEditor(page).locator(
      '[data-proof-block-type="plan_role"] [data-proof-block-summary]'
    );
    await expect(inDocument.locator('[data-proof-block-attribute="model"]')).toHaveText(
      "prober-model"
    );
    expect.soft(await attributesOffTheirLabels(inDocument)).toEqual([]);

    await page.goto(`/issues/${issue.key}/conversation`);
    const turn = page
      .getByRole("list", { name: "Conversation turns" })
      .locator(`:scope > li[data-turn="comment:${comment.id}"]`);
    await turn.getByRole("button", { name: "Expand thread" }).click();
    const inBody = turn.locator('[data-proof-block-type="plan_role"] [data-proof-block-summary]');
    await expect(inBody.locator('[data-proof-block-attribute="model"]')).toHaveText("prober-model");
    expect(await attributesOffTheirLabels(inBody)).toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): 2.1 s and 1.8 s over two one-worker runs on this pod, each after another row warmed
test("a plan role's header shows its id as the role's name, beside its type and model", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createPlanRoleDocument();
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto("/projects/CORE/documents/typed-blocks");
    const header = documentEditor(page).locator(
      '[data-proof-block-type="plan_role"] [data-proof-block-summary]'
    );
    await expect(header).toHaveCount(1);
    await expect(header.locator("[data-proof-block-name]")).toHaveText("plan role");

    await expect(header.locator("[data-proof-block-title]")).toHaveText("prober");

    await expect(header.locator("[data-proof-block-attributes] > dt")).toHaveText([
      "type",
      "model",
    ]);
    await expect(header.locator('[data-proof-block-attribute="type"]')).toHaveText("testing");
    await expect(header.locator('[data-proof-block-attribute="model"]')).toHaveText("prober-model");
    await expect(header).not.toContainText("blockId");
    await expect(header.locator('[data-proof-block-attribute="blockId"]')).toHaveCount(0);
  } finally {
    await alice.close();
  }
});
