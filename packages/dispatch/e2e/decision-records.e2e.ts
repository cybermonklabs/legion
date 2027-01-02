/** @stack real Keep and Change are writes, and "out of date" is the server's judgement */
import { createIssue, createProject, editArtifact, getArtifact, listComments } from "./api";
import { blockId } from "./editor";
import { serveWithoutDisplayTrees } from "./strip-trees";
import { expect, test } from "./test";

const STALE_TITLE = "A decision that shaped this block changed after it.";
const DECISION = "Store notices in a table";
const REASON = "Chosen for the simplest storage.";
const LISTED = "Name the notice store";
const LISTED_OPENING = "Notices live in a table, as";
const LISTED_CHANGE = "Measure the file store first.";

function decisionsPart(id: string, heading: string, body: string, shaped: string[] = []): string {
  const pointers = shaped.length === 0 ? "" : ` shaped="${shaped.join(" ")}"`;
  return `## Decisions\n\n:::decision{#${id}${pointers}}\n### ${heading}\n\n${body}\n:::\n`;
}

test("a decision links the spec blocks it shaped, goes out of date with them, and takes Keep and Change", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Notices are lost today.\n\nStore each notice.\n\nShow the newest first.\n",
    title: "Decision records",
  });
  const spec = await getArtifact(issue.primary_artifact_id ?? "");
  const stored = await blockId(spec.id, "Store each notice.");
  const newest = await blockId(spec.id, "Show the newest first.");
  const reference = `dispatch://${issue.key}/spec`;
  await editArtifact(
    spec.id,
    {
      ops: [
        {
          after: "end",
          markdown: decisionsPart("d1", DECISION, REASON, [
            `${reference}#b-${stored}`,
            `${reference}#b-${newest}`,
          ]),
          op: "insert",
        },
      ],
      summary: "decided",
    },
    { as: "agent" }
  );

  await page.goto(`/issues/${issue.key}/spec`);
  const cards = page.getByRole("article", { name: `Decision: ${DECISION}` });
  await expect(cards).toHaveCount(2);
  await expect(page.locator(`[data-margin-item$=":${issue.key}/spec#${stored}"]`)).toHaveCount(1);
  await expect(page.locator(`[data-margin-item$=":${issue.key}/spec#${newest}"]`)).toHaveCount(1);
  await expect(page.locator(`[title="${STALE_TITLE}"]`)).toHaveCount(0);

  await page.goto(`/issues/${issue.key}/decisions`);
  const waiting = page.getByRole("region", { name: "Waiting for your review" });
  await expect(waiting.getByRole("heading", { name: DECISION })).toBeVisible();
  await expect(waiting.getByText("out of date")).toHaveCount(0);

  await waiting.getByRole("button", { name: "Change" }).click();
  const composer = page.getByRole("form", { name: `Change ${DECISION}` });
  await expect(composer.getByTestId("decision-quote")).toContainText(REASON);
  await composer.getByRole("textbox").fill("Measure the file store first.");
  await composer.getByRole("button", { name: "Send change" }).click();
  await expect(composer).toBeHidden();

  await editArtifact(
    spec.id,
    {
      ops: [{ find: REASON, op: "replace", with: `${REASON} Measured against the file store.` }],
      summary: "measured",
    },
    { as: "agent" }
  );
  await page.goto(`/issues/${issue.key}/decisions`);
  await expect(page.getByText("out of date")).toHaveCount(2);
  await page.goto(`/issues/${issue.key}/spec`);
  await expect(page.locator(`[title="${STALE_TITLE}"]`)).toHaveCount(2);

  await editArtifact(
    spec.id,
    {
      ops: [{ find: "Store each notice.", op: "replace", with: "Store each notice in a table." }],
      summary: "stored",
    },
    { as: "agent" }
  );
  await page.goto(`/issues/${issue.key}/spec`);
  await expect(page.locator(`[title="${STALE_TITLE}"]`)).toHaveCount(1);
  await page.goto(`/issues/${issue.key}/decisions`);
  await expect(page.getByText("out of date")).toHaveCount(1);

  await page
    .getByRole("region", { name: "Waiting for your review" })
    .getByRole("button", { name: "Keep" })
    .click();
  await expect(
    page.getByRole("region", { name: "Waiting for your review" }).getByRole("heading", {
      name: DECISION,
    })
  ).toHaveCount(0);
  await expect(
    page.getByRole("region", { name: "Your decisions" }).getByRole("heading", { name: DECISION })
  ).toBeVisible();
});

test("a decision written as a list keeps its link and its key, and anchors its Change on the words that list flattens to", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Notices are lost today.\n\nStore each notice.\n",
    title: "Decisions written as a list",
  });
  const spec = await getArtifact(issue.primary_artifact_id ?? "");
  const reference = `dispatch://${issue.key}/spec`;
  const list = [
    `- ${LISTED_OPENING} [the spec](${reference}) asks.`,
    `- A \`${issue.key}\`-style key names where each notice came from.`,
  ].join("\n");
  const words = `${LISTED_OPENING} the spec asks. A ${issue.key}-style key names where each notice came from.`;
  await editArtifact(
    spec.id,
    {
      ops: [
        {
          after: "end",
          markdown: decisionsPart("d2", LISTED, `${list}\n\nNothing else about a notice changes.`),
          op: "insert",
        },
      ],
      summary: "decided",
    },
    { as: "agent" }
  );
  const listBlock = await blockId(spec.id, list);

  await page.goto(`/issues/${issue.key}/decisions`);
  const card = page
    .getByRole("region", { name: "Waiting for your review" })
    .locator("[data-decision]");
  await expect(card.getByRole("heading", { name: LISTED })).toBeVisible();

  const items = card.getByRole("listitem");
  await expect(items).toHaveCount(2);
  await expect(items.first()).toContainText(LISTED_OPENING);
  await expect(items.last()).toHaveText(
    `A ${issue.key}-style key names where each notice came from.`
  );

  await expect(card.locator(`a[data-dispatch-ref="${reference}"]`)).toHaveAttribute(
    "href",
    `/issues/${issue.key}/spec`
  );
  await expect(card.locator("code")).toHaveText(issue.key);

  await card.getByRole("button", { name: "Change" }).click();
  const composer = page.getByRole("form", { name: `Change ${LISTED}` });
  await expect(composer.getByTestId("decision-quote")).toHaveText(words);
  await composer.getByRole("textbox").fill(LISTED_CHANGE);
  await composer.getByRole("button", { name: "Send change" }).click();
  await expect(composer).toBeHidden();
  await expect
    .poll(async () => {
      const comments = await listComments(issue.key, spec.id);
      return comments.find((comment) => comment.body === LISTED_CHANGE)?.anchor;
    })
    .toMatchObject({ block_id: listBlock, orphaned: false, quote: words });
});

test("a decision whose answer carries no reading is drawn block by block", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Notices are lost today.\n",
    title: "Decisions with no reading",
  });
  const spec = await getArtifact(issue.primary_artifact_id ?? "");
  await editArtifact(
    spec.id,
    {
      ops: [
        {
          after: "end",
          markdown: decisionsPart(
            "d3",
            LISTED,
            "Notices live in a table.\n\nUnsure: the index may be slow."
          ),
          op: "insert",
        },
      ],
      summary: "decided",
    },
    { as: "agent" }
  );

  const taken = await serveWithoutDisplayTrees(page);

  await page.goto(`/issues/${issue.key}/decisions`);
  const card = page
    .getByRole("region", { name: "Waiting for your review" })
    .locator("[data-decision]");
  await expect(card.getByRole("heading", { name: LISTED })).toBeVisible();

  await expect(card.getByTestId("decision-unsure")).toHaveText("Unsure: the index may be slow.");
  await expect(card.getByText("Notices live in a table.")).toHaveCount(1);
  await expect(card).not.toContainText("##");
  expect([...taken], "the decision's reading was taken out").toContain(
    `/api/v2/nodes?issue=${issue.key}&kind=decision&limit=200 text_tree`
  );

  await card.getByRole("button", { name: "Change" }).click();
  await expect(
    page.getByRole("form", { name: `Change ${LISTED}` }).getByTestId("decision-quote")
  ).toHaveText("Notices live in a table.");
});
