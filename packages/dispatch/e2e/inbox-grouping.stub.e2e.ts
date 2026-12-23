/** @stack stub
 *  How the Inbox bands its rows by priority and by whose turn it is, and that the bands leave one
 *  flat keyboard list: what the page arranges out of one fixed answer, so it runs against a
 *  recording (packages/dispatch/e2e/stub/README.md, "The stubbed layer").
 */
import { expect, type Page } from "@playwright/test";

import {
  createArtifactAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  patchIssue,
} from "./api";
import { inboxList, selectedRow } from "./inbox-pane";
import { stubbed } from "./stub/stub-test";

const session = {
  actor: { id: "e2e-inbox-grouping", kind: "session" as const },
  as: "agent" as const,
};

const test = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const urgent = await createIssue({ project: "CORE", title: "Urgent issue" });
  await patchIssue(urgent.key, { priority: 0 });
  const steady = await createIssue({ project: "CORE", title: "Steady issue" });
  await patchIssue(steady.key, { priority: 2 });

  const urgentAsk = await createAsk(urgent.key, { question: "Urgent ask" }, session);
  const steadyFirst = await createAsk(steady.key, { question: "Steady first" }, session);
  const steadySecond = await createAsk(steady.key, { question: "Steady second" }, session);
  const handed = await createAsk(steady.key, { question: "Handed back" }, session);
  await createComment(steady.key, { ask_id: handed.id, body: "Which widths matter?" });

  const document = await createProjectDocument("CORE", {
    content: "# Banded document\n",
    name: "Banded document",
  });
  const documentAsk = await createArtifactAsk(
    document.artifact.id,
    { question: "Document ask" },
    session
  );

  return {
    handed: handed.id,
    rows: [urgentAsk.id, steadyFirst.id, steadySecond.id, handed.id, documentAsk.id],
    unbanded: documentAsk.id,
  };
});

async function bandHeadings(page: Page): Promise<string[]> {
  return inboxList(page)
    .locator("h2 button")
    .evaluateAll((nodes) => nodes.map((node) => (node.textContent ?? "").trim()));
}

async function inboxRows(page: Page): Promise<string[]> {
  return page
    .locator("[data-inbox-row]")
    .evaluateAll((rows) => rows.map((row) => row.getAttribute("data-inbox-row") ?? ""));
}

test("the list bands by priority and by whose turn it is, and its rows stay one flat keyboard list", async ({
  page,
  scene,
}) => {
  await page.goto("/?assignee=everyone");
  await expect(page.locator("[data-inbox-row]")).toHaveCount(scene.rows.length);

  expect(await bandHeadings(page)).toEqual(["P0 (1)", "P2 (3)", "No priority (1)"]);

  await page.goto("/?assignee=everyone&group=waiting-on");
  await expect(page.locator("[data-inbox-row]")).toHaveCount(scene.rows.length);
  expect(await bandHeadings(page)).toEqual(["Waiting on a person (4)", "Waiting on agents (1)"]);
  await expect(page.locator(`[data-inbox-row="${scene.handed}"]`)).toHaveAttribute(
    "data-inbox-section",
    "agent"
  );
  await expect(page.locator(`[data-inbox-row="${scene.unbanded}"]`)).toHaveAttribute(
    "data-inbox-section",
    "human"
  );

  // Whatever the banding, the rows are one list: the Inbox selects its first row, `j` walks
  // down it and `k` walks back up, across every band heading on the way. The count above
  // waited for every row of the scene, so the list read here is the whole of it.
  const forward = await inboxRows(page);
  await page.locator("body").focus();
  for (const [index, id] of forward.entries()) {
    if (index > 0) await page.keyboard.press("j");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", id);
  }
  for (const [index, id] of [...forward].reverse().entries()) {
    if (index > 0) await page.keyboard.press("k");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", id);
  }
});
