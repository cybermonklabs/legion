/** @stack real the backlink index the server rebuilds after each write */
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";

import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  createProjectDocument,
  editArtifact,
  editAsk,
  editComment,
  getIssue,
} from "./api";
import { designFindings, NOTHING_READ } from "./design-audits";
import { documentEditor } from "./editor";
import { askCard, inboxList } from "./inbox-pane";
import { openIssueDetails } from "./issue-details";
import { sql } from "./psql";
import { expectIssueReference } from "./reference-surfaces";
import { expect, test } from "./test";

// SLOW(>=2s): it seeds two projects, three issues, an ask and a message, then reads the backlinks
test("an issue and its ask show a cross-project message and structural backlinks", async ({
  page,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Operations" });
  const target = await createIssue({ project: "CORE", title: "Target issue" });
  const decision = await createAsk(target.key, { question: "Should the target issue ship?" });
  const child = await createIssue({ parent: target.key, project: "CORE", title: "Child issue" });
  const source = await createIssue({ project: "OPS", title: "Source issue" });
  await createMessage(source.key, {
    body: `Depends on dispatch://${target.key} and dispatch://${target.key}/ask/${decision.id}.`,
  });

  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(`/issues/${target.key}`);
  await openIssueDetails(page);
  await page
    .getByTestId("issue-header")
    .getByRole("button", { name: /^Referenced by/ })
    .click();

  const issueReferences = page.getByTestId("issue-header").getByRole("region", {
    name: "Referenced by",
  });
  await expect(issueReferences).toContainText(`Message · ${source.key}`);
  await expect(issueReferences).toContainText(`Depends on ${target.key} and`);
  await expectIssueReference(
    issueReferences.locator(`a[data-dispatch-ref="dispatch://${target.key}"]`),
    target
  );
  await expect(issueReferences).not.toContainText("dispatch://");
  await expect(issueReferences).toContainText(`Child issue · ${child.key}`);
  await expect(issueReferences).toContainText("Child issue");
  await expect(issueReferences).toContainText(`Attached document · ${target.key}`);
  await expect(issueReferences).toContainText("spec.md");

  const desktopHeader = testInfo.outputPath("referenced-by-issue-header-1440.png");
  await page.getByTestId("issue-header").screenshot({ path: desktopHeader });
  await testInfo.attach("Referenced by issue header (1440px)", {
    contentType: "image/png",
    path: desktopHeader,
  });

  await page.setViewportSize({ height: 844, width: 390 });
  const phoneHeader = testInfo.outputPath("referenced-by-issue-header-390.png");
  await page.getByTestId("issue-header").screenshot({ path: phoneHeader });
  await testInfo.attach("Referenced by issue header (390px)", {
    contentType: "image/png",
    path: phoneHeader,
  });
  await expect(
    page.evaluate(
      () => document.documentElement.scrollWidth === document.documentElement.clientWidth
    )
  ).resolves.toBe(true);

  await page.goto("/");
  const phoneCard = await askCard(page, decision.id);
  await phoneCard.getByRole("button", { name: /^Referenced by \(1\)$/ }).click();
  await expect(phoneCard.getByRole("region", { name: "Referenced by" })).toContainText(
    `Message · ${source.key}`
  );

  const phoneAsk = testInfo.outputPath("referenced-by-ask-card-390.png");
  await phoneCard.screenshot({ path: phoneAsk });
  await testInfo.attach("Referenced by ask card (390px)", {
    contentType: "image/png",
    path: phoneAsk,
  });

  await page.setViewportSize({ height: 900, width: 1440 });
  const desktopCard = await askCard(page, decision.id);
  await expect(desktopCard).toBeVisible();
  await desktopCard.getByRole("button", { name: /^Referenced by \(1\)$/ }).click();
  await expect(desktopCard.getByRole("region", { name: "Referenced by" })).toContainText(
    `Message · ${source.key}`
  );

  const desktopAsk = testInfo.outputPath("referenced-by-ask-card-1440.png");
  await desktopCard.screenshot({ path: desktopAsk });
  await testInfo.attach("Referenced by ask card (1440px)", {
    contentType: "image/png",
    path: desktopAsk,
  });
});

test("an open backlink panel follows a mention added, replied to, and removed", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Operations" });
  const target = await createIssue({ project: "CORE", title: "Target issue" });
  const source = await createIssue({ project: "OPS", title: "Source issue" });

  await page.clock.install();
  await page.goto(`/issues/${target.key}`);
  await openIssueDetails(page);
  await page.getByRole("button", { name: /^Referenced by/ }).click();
  const references = page.getByTestId("issue-header").getByRole("region", {
    name: "Referenced by",
  });
  const live = { timeout: 30_000 };
  await expect(references).toContainText("Attached document", live);

  await createMessage(source.key, { body: `Blocked on dispatch://${target.key} today.` });
  await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
  await expect(references).toContainText(`Blocked on ${target.key} today.`, live);
  await expectIssueReference(
    references.locator(`a[data-dispatch-ref="dispatch://${target.key}"]`),
    target
  );

  const reply = await createComment(source.key, {
    body: `Still blocked on dispatch://${target.key} after the rollback.`,
  });
  await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
  await expect(references).toContainText("after the rollback", live);

  await editComment(reply.id, { body: "Unblocked; the dependency is gone." });
  await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
  await expect(references).not.toContainText("after the rollback", live);
});

test.describe("a finger on a wide window", () => {
  test.use({ hasTouch: true, viewport: { height: 900, width: 1440 } });

  // SLOW(>=2s): it seeds two issues, a plan and a document that cites it, then opens the backlinks
  test("no press square of a backlink list's text buttons covers the link next to it", async ({
    page,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const target = await createIssue({ project: "CORE", title: "Cited plan" });
    const plan = `dispatch://${target.key}/artifact/plan-md`;
    await createIssueArtifact(target.key, {
      content: `:::plan_task{#t0}
Add the routes.
:::

:::plan_task{#t1 needs="${plan}#b-t0"}
Draw the panel.
:::
`,
      name: "plan.md",
    });
    const source = await createIssue({ project: "CORE", title: "Citing issue" });
    await createIssueArtifact(source.key, {
      content: ["First", "Second"]
        .map((which) => `${which} wait on ${plan}#b-t1. ${"The panel comes last. ".repeat(12)}`)
        .join("\n\n"),
      name: "notes.md",
    });

    await page.goto(`/issues/${target.key}/plan`);
    await expect(documentEditor(page)).toContainText("Draw the panel.");
    const root = '[data-plan-task="t1"]';
    const task = page.locator(root);
    const covered = async () =>
      (await designFindings(page, root, "presses")).filter(
        (finding) => finding.startsWith(NOTHING_READ) || finding.endsWith("'s press square")
      );

    const toggle = task.getByRole("button", { exact: true, name: "Referenced by" });
    await toggle.scrollIntoViewIfNeeded();
    await expect(toggle).toBeInViewport({ ratio: 1 });
    await expect(task.getByRole("link", { name: "Add the routes." })).toBeInViewport({ ratio: 1 });
    expect(await covered(), "around Referenced by").toEqual([]);

    await toggle.tap();
    const more = task.getByRole("button", { exact: true, name: "Show more" });
    await expect(more).toHaveCount(2);
    const second = task
      .getByRole("region", { name: "Referenced by" })
      .locator("a:has(time)")
      .nth(1);
    await second.scrollIntoViewIfNeeded();
    await expect(second).toBeInViewport({ ratio: 1 });
    await expect(more.first()).toBeInViewport({ ratio: 1 });
    expect(await covered(), "around Show more").toEqual([]);
  });
});

test("Inbox cards gain and move their backlink control as writes elsewhere cite their asks", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Operations" });
  const target = await createIssue({ project: "CORE", title: "Target issue" });
  const uncited = await createAsk(target.key, { question: "Nothing cites this yet?" });
  const cited = await createAsk(target.key, { question: "Should the target issue ship?" });
  const source = await createIssue({ project: "OPS", title: "Source issue" });
  await createMessage(source.key, {
    body: `Waiting on dispatch://${target.key}/ask/${cited.id}.`,
  });

  await page.clock.install();
  await page.goto("/");
  const openCard = async (askId: string) => {
    const card = await askCard(page, askId);
    await expect(card).toBeVisible();
    return card;
  };
  const live = { timeout: 30_000 };
  await expect(
    (await openCard(cited.id)).getByRole("button", { name: /^Referenced by \(1\)$/ })
  ).toBeVisible(live);
  await expect(
    (await openCard(uncited.id)).getByRole("button", { name: /^Referenced by/ })
  ).toHaveCount(0);

  await createMessage(source.key, {
    body: `Now also waiting on dispatch://${target.key}/ask/${uncited.id}.`,
  });
  await createMessage(source.key, {
    body: `Second cite of dispatch://${target.key}/ask/${cited.id}.`,
  });
  await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
  await expect(
    (await openCard(uncited.id)).getByRole("button", { name: /^Referenced by \(1\)$/ })
  ).toBeVisible(live);
  await expect(
    (await openCard(cited.id)).getByRole("button", { name: /^Referenced by \(2\)$/ })
  ).toBeVisible(live);

  const note = await createComment(source.key, {
    body: `Third citation of dispatch://${target.key}/ask/${cited.id}.`,
  });
  await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
  await expect(
    (await openCard(cited.id)).getByRole("button", { name: /^Referenced by \(3\)$/ })
  ).toBeVisible(live);

  await editComment(note.id, { body: "Withdrawn; nothing to wait on." });
  await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
  await expect(
    (await openCard(cited.id)).getByRole("button", { name: /^Referenced by \(2\)$/ })
  ).toBeVisible(live);
});

test("an answered decision keeps its backlink control and still moves with a later citation", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Operations" });
  const target = await createIssue({
    project: "CORE",
    spec: "## Specification\n\nContext\n",
    title: "Answered decision",
  });
  await editArtifact(
    target.primary_artifact_id,
    {
      ops: [
        {
          after: "end",
          markdown:
            ':::ask{#ship-decision urgency="med" multiple="false" state="open"}\nShould the answered decision ship?\n:::\n',
          op: "insert",
        },
      ],
    },
    { as: "agent" }
  );
  const live = { timeout: 30_000 };
  const decision = await expect
    .poll(async () => ((await getIssue(target.key)).open_asks ?? []).at(0)?.id, {
      ...live,
      intervals: [50, 50, 100, 200, 500],
    })
    .not.toBeUndefined()
    .then(async () => ((await getIssue(target.key)).open_asks ?? [])[0]);

  const source = await createIssue({ project: "OPS", title: "Citing source" });
  await createMessage(source.key, {
    body: `Waiting on dispatch://${target.key}/ask/${decision.id}.`,
  });

  await page.setViewportSize({ height: 900, width: 1440 });
  await page.clock.install();
  await page.goto(`/issues/${target.key}`);
  const card = documentEditor(page).locator('[data-dispatch-ask-block="ship-decision"]');
  await expect(card.getByRole("button", { name: /^Referenced by \(1\)$/ })).toBeVisible(live);

  const answer = card.getByLabel("Your answer");
  await expect(answer).toBeVisible(live);
  await answer.fill("Ship it.");
  await card.getByRole("button", { exact: true, name: "Answer" }).click();
  await expect(card).toContainText("Ship it.", live);
  await expect(card.getByRole("button", { name: /^Referenced by \(1\)$/ })).toBeVisible(live);

  await createMessage(source.key, {
    body: `Second citation of dispatch://${target.key}/ask/${decision.id}.`,
  });
  await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
  await expect(card.getByRole("button", { name: /^Referenced by \(2\)$/ })).toBeVisible(live);
});

test("an ask's own clarification replies are not backlinks", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Reply-counted" });
  const decision = await createAsk(issue.key, { question: "Reply-counted?" });
  await createComment(issue.key, { ask_id: decision.id, body: "First clarification." });
  await createComment(issue.key, { ask_id: decision.id, body: "Second clarification." });

  await page.goto("/");
  const askCard = page.getByTestId(`ask-${decision.id}`);
  await expect(askCard).toContainText("Second clarification.");
  await expect(askCard.getByRole("button", { name: /^Referenced by/ })).toHaveCount(0);
});

test("an Inbox card gains its count when a project document cites the ask", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Document-cited" });
  const decision = await createAsk(issue.key, { question: "Should the document decide this?" });

  await page.goto("/");
  const askCard = page.getByTestId(`ask-${decision.id}`);
  await expect(askCard).toContainText("Should the document decide this?");
  await expect(askCard.getByRole("button", { name: /^Referenced by/ })).toHaveCount(0);

  await createProjectDocument("CORE", {
    content: `# Decision record\n\nWaiting on dispatch://${issue.key}/ask/${decision.id}.\n`,
    name: "Decision record",
  });
  await expect(askCard.getByRole("button", { name: /^Referenced by \(1\)$/ })).toBeVisible({
    timeout: 30_000,
  });
});

test("an Inbox card gains its count when a document edit cites the ask", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Edit-cited" });
  const decision = await createAsk(issue.key, { question: "Should the edit decide this?" });
  const document = await createProjectDocument("CORE", {
    content: "# Decision record\n\nPending.\n",
    name: "Decision record",
  });

  await page.goto("/");
  const askCard = page.getByTestId(`ask-${decision.id}`);
  await expect(askCard).toContainText("Should the edit decide this?");
  await expect(askCard.getByRole("button", { name: /^Referenced by/ })).toHaveCount(0);

  await editArtifact(document.artifact.id, {
    ops: [
      {
        op: "replace",
        find: "Pending.",
        with: `Waiting on dispatch://${issue.key}/ask/${decision.id}.`,
      },
    ],
  });
  await expect(askCard.getByRole("button", { name: /^Referenced by \(1\)$/ })).toBeVisible({
    timeout: 30_000,
  });
});

test("an issue header's count follows an ask whose question cites it @phone", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Operations" });
  const target = await createIssue({ project: "CORE", title: "Cited by a question" });
  const source = await createIssue({ project: "OPS", title: "Asking issue" });

  await page.clock.install();
  await page.goto(`/issues/${target.key}`);
  const header = page.getByTestId("issue-header");
  await openIssueDetails(page);
  await header.getByRole("button", { exact: true, name: "Referenced by" }).click();
  await expect(header.getByRole("button", { name: /^Referenced by \(1\)$/ })).toBeVisible();

  const decision = await createAsk(source.key, {
    question: `Does dispatch://${target.key} ship first?`,
  });
  await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
  await expect(header.getByRole("button", { name: /^Referenced by \(2\)$/ })).toBeVisible({
    timeout: 30_000,
  });

  await editAsk(decision.id, { question: "Does anything ship first?" });
  await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
  await expect(header.getByRole("button", { name: /^Referenced by \(1\)$/ })).toBeVisible({
    timeout: 30_000,
  });
});

test("an issue's backlinks skip an edge of a node kind this build does not know", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Operations" });
  const target = await createIssue({ project: "CORE", title: "Cited by two builds" });
  const source = await createIssue({ project: "OPS", title: "Citing issue" });
  await createMessage(source.key, { body: `Waiting on dispatch://${target.key} to land.` });
  await sql(
    `insert into refs (from_kind, from_id, to_kind, to_id) values ('future', 'x#y', 'issue', '${target.key}')`
  );

  await page.goto(`/issues/${target.key}`);
  await openIssueDetails(page);
  const header = page.getByTestId("issue-header");
  await header.getByRole("button", { exact: true, name: "Referenced by" }).click();
  await expect(header.getByRole("button", { name: /^Referenced by \(2\)$/ })).toBeVisible();
  const references = header.getByRole("region", { name: "Referenced by" });
  await expect(references).toContainText(`Message · ${source.key}`);
  await expect(references).toContainText(`Waiting on ${target.key} to land.`);
  await expectIssueReference(
    references.locator(`a[data-dispatch-ref="dispatch://${target.key}"]`),
    target
  );
  await expect(references).not.toContainText("Referenced by unavailable.");
});

test("an Inbox of twenty asks reads no backlinks until a card is opened", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Operations" });
  const issue = await createIssue({ project: "CORE", title: "Twenty decisions" });
  const source = await createIssue({ project: "OPS", title: "Citing issue" });
  const asks = await Promise.all(
    Array.from({ length: 20 }, (_, index) =>
      createAsk(issue.key, { question: `Decision ${index + 1}?` })
    )
  );
  const cited = asks[0];
  if (cited === undefined) {
    throw new Error("seeded no asks");
  }
  await createMessage(source.key, {
    body: `The rollout waits on dispatch://${issue.key}/ask/${cited.id}.`,
  });

  let referenceReads = 0;
  page.on("request", (request) => {
    if (new URL(request.url()).pathname === "/api/v1/references") {
      referenceReads += 1;
    }
  });

  await page.goto("/");
  await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(20);
  await expect(inboxList(page).getByText("Decision 20?")).toBeVisible();
  const citedCard = await askCard(page, cited.id);
  const panelControl = citedCard.getByRole("button", { name: /^Referenced by \(1\)$/ });
  await expect(panelControl).toBeVisible();
  expect(referenceReads).toBe(0);

  await panelControl.click();
  await expect(citedCard.getByRole("region", { name: "Referenced by" })).toContainText(
    `Message · ${source.key}`
  );
  expect(referenceReads).toBe(1);
});
