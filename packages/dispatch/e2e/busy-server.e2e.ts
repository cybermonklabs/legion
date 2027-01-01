/** @stack real the server's limit on its open documents, which its test hook fills, and the pages
 *  whose documents it then refuses: what each one says, what it keeps, and that it connects by
 *  itself once there is space */
import { Y } from "@legion/proof-editor/sync-wire";

import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import {
  createIssue,
  createIssueArtifact,
  createProject,
  getArtifactText,
  getAsk,
  getInbox,
  getIssue,
  holdRoomLimit,
  listOpenRooms,
  quiesceDocuments,
} from "./api";
import { connectedDot, documentEditor, documentTransport, openSpec, typeAtEnd } from "./editor";
import { inboxPane, selectRow } from "./inbox-pane";
import { expectIssuePageDrawn, expectOpeningLanded, focusRow } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { keptEditEntry, keptEditsPanel, keptKey, seedRows } from "./kept-edits";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const BUSY =
  "Dispatch is busy right now. This page will connect on its own, so you don't need to reload it.";

const CONNECTS_BY_ITSELF = { timeout: 45_000 };

function busyWords(scope: Page | Locator): Locator {
  return scope.getByRole("status").filter({ hasText: BUSY });
}

async function fillRoomLimit(): Promise<void> {
  await expect
    .poll(
      async () => {
        await quiesceDocuments();
        await holdRoomLimit(true);
        return (await listOpenRooms()).rooms;
      },
      { message: "the server closes each document that nothing uses" }
    )
    .toEqual([]);
}

async function markLoad(page: Page): Promise<void> {
  await page.evaluate(() => Object.assign(window, { __busyServerLoad: true }));
}

async function expectSameLoad(page: Page): Promise<void> {
  expect(
    await page.evaluate(() => "__busyServerLoad" in window),
    `${page.url()} was reloaded`
  ).toBe(true);
}

test.afterEach(async () => {
  await holdRoomLimit(false);
});

// SLOW(>=2s): the server refuses the page several times, and the page then waits out its own delay.
test("an open editor that loses its socket to a busy server says so in view, keeps what is typed there and stores it once there is space", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "BUSY", name: "Busy server" });
  const last = "The last paragraph of a long document.";
  const issue = await createIssue({
    project: "BUSY",
    spec: `${Array.from({ length: 80 }, (_, index) => `Paragraph ${index + 1}.`).join("\n\n")}\n\n${last}\n`,
    title: "A long document",
  });
  const typed = "Typed while Dispatch is busy.";
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const transport = await documentTransport(page);
    await openSpec(page, issue.key, last);
    await markLoad(page);
    transport.hold();
    await transport.sever();
    await fillRoomLimit();
    await transport.release();
    await expect(busyWords(page)).toBeVisible(CONNECTS_BY_ITSELF);

    await typeAtEnd(page, typed);
    await expect(documentEditor(page).getByText(typed)).toBeInViewport();
    await expect(busyWords(page), "the words, with the end of the document in view").toBeInViewport(
      { ratio: 1 }
    );

    await holdRoomLimit(false);
    await expect(busyWords(page)).toHaveCount(0, CONNECTS_BY_ITSELF);
    await expect(connectedDot(page)).toHaveText("connected");
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toContain(typed);
    await expect(documentEditor(page)).toContainText(typed);
    await expectSameLoad(page);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): five pages open against a full server, and four then wait out their own delays.
test("a page whose document a busy server refuses says so and connects by itself, on the Spec tab, the Verification tab, a row opened for editing and the panel of unsent edits, and an Inbox question says so and stores its answer", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: "BUSY", name: "Busy server" });
  const issue = await createIssue({
    project: "BUSY",
    spec: "The spec's own words.\n",
    title: "Read on its tabs",
  });
  const verification = await createIssueArtifact(issue.key, {
    content: "How it is checked.\n",
    name: "verification.md",
  });
  const rowIssue = await createIssue({
    project: "BUSY",
    spec: "# Edited in its row\n\n## Requirements\n\n:::requirement{#r-one}\nThe statement of the row.\n:::\n",
    title: "Edited in its row",
  });
  const notes = await createIssueArtifact(issue.key, {
    content: "Notes with an unsent edit.\n",
    name: "Notes",
  });
  const question = "Which part moves first?";
  await createIssue({
    project: "BUSY",
    spec: `# Order\n\n:::ask{#first-part urgency="med" multiple="false" state="open"}\n${question}\n\n- The ledger\n- The mirror\n:::\n`,
    title: "A question in a decision block",
  });
  let askId = "";
  await expect
    .poll(async () => {
      askId = (await getInbox()).find((row) => row.block_id === "first-part")?.id ?? "";
      return askId;
    })
    .not.toBe("");
  const rowPrimary = (await getIssue(rowIssue.key)).artifacts?.find(({ primary }) => primary);
  const rowNode = blockNodeId(rowPrimary?.slug ?? "", "r-one");

  const alice = await asUser(browser, "alice");
  const onIssuePage = await asUser(browser, "alice");
  try {
    await withIssuePage(onIssuePage, "alice");
    const unsent = "An edit kept in this browser.";
    const kept = await alice.newPage();
    await kept.goto("/favicon.svg");
    await seedRows(kept, [
      {
        artifactId: keptKey(notes.artifact.id),
        at: Date.now(),
        clientId: 4_000_000_009,
        login: "alice",
        parked: true,
        seq: 1,
        update: unsentUpdate(4_000_000_009, unsent),
      },
    ]);
    await fillRoomLimit();

    const inbox = await alice.newPage();
    await inbox.goto("/?assignee=everyone");
    await selectRow(inbox, askId);
    const pane = inboxPane(inbox);
    await expect(pane).toContainText(question);
    await expect(pane.getByRole("alert")).toContainText("Could not open");
    await expect(pane.locator("[data-ask-answer]")).toBeEditable();
    await expect(busyWords(inbox)).toHaveCount(0);
    await pane.getByRole("radio", { name: "The ledger" }).check();
    await pane.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect
      .poll(async () => (await getAsk(askId)).ask)
      .toMatchObject({ answer: { selected: ["The ledger"] }, state: "answered" });

    await kept.goto(`/unsent-edits/${notes.artifact.id}`);
    const panel = keptEditsPanel(kept);
    await expect(keptEditEntry(panel, unsent)).toBeVisible();
    await expect(busyWords(panel)).toBeVisible();
    const applyKept = keptEditEntry(panel, unsent).getByRole("button", {
      name: "Apply to this document",
    });
    await expect(applyKept).toHaveCount(0);

    const spec = await alice.newPage();
    await spec.goto(`/issues/${issue.key}/spec`);
    await expect(busyWords(spec)).toBeVisible();

    const checks = await alice.newPage();
    await checks.goto(`/issues/${issue.key}/verification`);
    await expect(busyWords(checks)).toBeVisible();

    const row = await onIssuePage.newPage();
    await row.goto(`/issues/${rowIssue.key}/conversation`);
    await expectIssuePageDrawn(row);
    await expectOpeningLanded(row);
    const statement = await focusRow(row, rowNode);
    await row.keyboard.press("Enter");
    const box = statement.locator("[data-editor-box]");
    await expect(busyWords(box)).toBeVisible();

    const pages = [
      { id: issue.primary_artifact_id, page: spec, scope: spec, typed: "Typed on the Spec tab." },
      { id: verification.artifact.id, page: checks, scope: checks, typed: "Typed on the tab." },
      { id: rowIssue.primary_artifact_id, page: row, scope: box, typed: "Typed in the row." },
    ];
    for (const { page } of [...pages, { page: kept }]) await markLoad(page);
    await holdRoomLimit(false);

    for (const { id, page, scope, typed } of pages) {
      await expect(busyWords(scope), page.url()).toHaveCount(0, CONNECTS_BY_ITSELF);
      const editor = scope.locator(".ProseMirror").first();
      await expect(editor).toHaveAttribute("contenteditable", "true");
      await editor.click();
      await page.keyboard.press("End");
      await page.keyboard.type(` ${typed}`);
      await expect.poll(async () => (await getArtifactText(id)).markdown).toContain(typed);
      await expectSameLoad(page);
    }
    await expect(busyWords(panel)).toHaveCount(0, CONNECTS_BY_ITSELF);
    await expect(applyKept).toBeEnabled(CONNECTS_BY_ITSELF);
    await applyKept.click();
    await expect
      .poll(async () => (await getArtifactText(notes.artifact.id)).markdown)
      .toContain(unsent);
    await expectSameLoad(kept);
  } finally {
    await onIssuePage.close();
    await alice.close();
  }
});

function unsentUpdate(clientId: number, text: string): number[] {
  const doc = new Y.Doc();
  doc.clientID = clientId;
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.insert(0, [new Y.XmlText(text)]);
  doc.getXmlFragment("prosemirror").insert(0, [paragraph]);
  return [...Y.encodeStateAsUpdate(doc)];
}
