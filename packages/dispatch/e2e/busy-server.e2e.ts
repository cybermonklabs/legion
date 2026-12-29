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

// A page waits up to 30 s between two attempts.
const CONNECTS_BY_ITSELF = { timeout: 45_000 };

function busyWords(scope: Page | Locator): Locator {
  return scope.getByRole("status").filter({ hasText: BUSY });
}

/** Takes the whole limit and waits until the server has closed each document nothing uses. The
 *  server opens a new document for its first settlement, and a page that comes then joins it past
 *  the limit, so that settlement ends first. */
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

test("control: the previous release's page says nothing of a busy server and connects by itself", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: "BUSY", name: "Busy server" });
  const issue = await createIssue({ project: "BUSY", spec: "Words of the spec.\n", title: "Older page" });
  const typed = "Typed on the previous page.";
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    let sockets = 0;
    page.on("websocket", (socket) => {
      if (socket.url().includes("/ws/doc/")) sockets += 1;
    });
    await fillRoomLimit();
    await page.goto(`/issues/${issue.key}/spec`);
    await markLoad(page);
    await expect.poll(() => sockets, { timeout: 45_000 }).toBeGreaterThanOrEqual(4);
    await expect(page.getByText(/Dispatch is busy/u)).toHaveCount(0);
    console.log(`PREVIOUS|sockets while full ${sockets}|open documents ${(await listOpenRooms()).rooms.length}`);
    await holdRoomLimit(false);
    await expect(connectedDot(page)).toHaveText("connected", CONNECTS_BY_ITSELF);
    await expect(documentEditor(page)).toContainText("Words of the spec.");
    await typeAtEnd(page, typed);
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toContain(typed);
    await expectSameLoad(page);
    console.log("PREVIOUS|connected by itself and stored what was typed");
  } finally {
    await alice.close();
  }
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
test("a page whose document a busy server refuses says so and connects by itself, on the Spec tab, the Verification tab, a row opened for editing and the panel of unsent edits, and an Inbox question shows its answer box", async ({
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
    await expect(inboxPane(inbox)).toContainText(question);
    await expect(inboxPane(inbox).locator("[data-ask-answer]")).toBeEditable();
    await expect(busyWords(inbox)).toHaveCount(0);

    await kept.goto(`/unsent-edits/${notes.artifact.id}`);
    const panel = keptEditsPanel(kept);
    await expect(keptEditEntry(panel, unsent)).toBeVisible();
    await expect(busyWords(panel)).toBeVisible();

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
    await expect(keptEditEntry(panel, unsent)).toBeVisible();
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
