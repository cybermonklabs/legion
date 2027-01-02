/** @stack real every row lives in the live document room, its connections and versions */
import { spawn } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import type { Version } from "@legion/contracts";

import {
  createComment,
  createIssue,
  createMessage,
  createNamedVersion,
  createProject,
  editArtifact,
  getArtifact,
  getArtifactText,
  getArtifactVersion,
  patchIssue,
} from "./api";
import { runDispatch } from "./dispatch-cli";
import { documentFrame } from "./document-frames";
import {
  connectedDot,
  countDocumentSockets,
  cursorLabel,
  documentEditor,
  documentTransport,
  openDocumentSockets,
  openSpecAndAwaitHeadingIds,
  openVersions,
  pickVersion,
  placeCaret,
  selectEditorText,
  typeAtEnd,
} from "./editor";
import { expectView, type IssueView, issueTabList, openView, viewPanel } from "./issue-views";
import { pressChord } from "./keyboard";
import { besideTouchTest, onHover } from "./mouse-beside-touch";
import { watchPulses } from "./pulses";
import { engineParagraphs } from "./read-back";
import { type BrowserContext, expect, test } from "./test";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

const session = {
  actor: { kind: "session" as const, id: "e2e-doc-editor", origin: { tmux: "dispatch:1.3" } },
  as: "agent" as const,
};
const longToken = `sjawhar/legion#838-${"unbreakable".repeat(12)}`;
const initialMarkdown = `## Database\n\nUse SQLite\n\n| col | value |\n|---|---|\n| a | 1 |\n| b | ${longToken} |\n\n- [ ] task\n\n\`\`\`ts\nconst x = 1;\n\`\`\`\n\nEnd of spec.\n`;

test("the spec opens as a formatted, editable document with no source pane", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "READ", name: "Readable" });
  const issue = await createIssue({
    project: "READ",
    spec: initialMarkdown,
    title: "Rendering check",
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);

    const documentArticle = page.locator('article[aria-label="Document"]');
    const editor = documentEditor(page);
    await expect(editor).toBeVisible();
    await expect(editor).toHaveAttribute("contenteditable", "true");

    const heading = documentArticle.getByRole("heading", { level: 2, name: "Database" });
    const paragraph = documentArticle.locator("p").first();
    await expect(heading).toBeVisible();
    await expect(paragraph).toBeVisible();
    const [headingSize, paragraphSize] = await Promise.all([
      heading.evaluate((element) => Number.parseFloat(getComputedStyle(element).fontSize)),
      paragraph.evaluate((element) => Number.parseFloat(getComputedStyle(element).fontSize)),
    ]);
    expect(headingSize).toBeGreaterThan(paragraphSize);

    const table = editor.locator("table");
    await expect(table).toBeVisible();
    const headerCell = table.locator("th").first();
    const [headerWeight, borderWidth, paddingLeft] = await Promise.all([
      headerCell.evaluate((element) => Number.parseInt(getComputedStyle(element).fontWeight, 10)),
      table
        .locator("td")
        .first()
        .evaluate((element) => Number.parseFloat(getComputedStyle(element).borderTopWidth)),
      table
        .locator("td")
        .first()
        .evaluate((element) => Number.parseFloat(getComputedStyle(element).paddingLeft)),
    ]);
    expect(headerWeight).toBeGreaterThanOrEqual(600);
    expect(borderWidth).toBeGreaterThan(0);
    expect(paddingLeft).toBeGreaterThan(0);
    expect(
      await table.evaluate((element) => element.scrollWidth - element.clientWidth)
    ).toBeLessThanOrEqual(1);
    await page.setViewportSize({ width: 1800, height: 1000 });
    const [editorWidth, articleWidth] = await Promise.all([
      editor.evaluate((element) => element.getBoundingClientRect().width),
      documentArticle.evaluate((element) => element.getBoundingClientRect().width),
    ]);
    expect(articleWidth).toBeGreaterThan(700);
    expect(editorWidth).toBeGreaterThanOrEqual(articleWidth - 1);
    await assertPageFits(page);
    await expect(editor.locator('input[type="checkbox"]')).toBeVisible();
    await expect(editor.locator("pre code")).toBeVisible();
    await expect(page.getByRole("button", { name: /^(Edit|Preview)$/ })).toHaveCount(0);
    await expect(viewPanel(page, "Spec")).toBeVisible();
    await expect(viewPanel(page, "Spec").locator("textarea")).toHaveCount(0);

    await page.screenshot({ path: testInfo.outputPath("rendered-document.png"), fullPage: true });
  } finally {
    await alice.close();
  }
});

test("a spec whose table holds an unbreakable token keeps the page within the screen @phone @phone-only", async ({
  browser,
}) => {
  await createProject({ key: "READ", name: "Readable" });
  const issue = await createIssue({
    project: "READ",
    spec: initialMarkdown,
    title: "Rendering width",
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    const table = documentEditor(page).locator("table");
    await expect(table).toBeVisible();
    await assertPageFits(page);
  } finally {
    await alice.close();
  }
});

test("reading a document gives its headings ids without versioning it or crediting the reader, however the headings got there", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue(
    {
      project: "CORE",
      spec: "## Plan\n\nShip it.\n\n## Plan\n\nShip it again.\n",
      title: "Headed spec",
    },
    session
  );
  const artifactId = issue.primary_artifact_id;
  const readAs = async (context: BrowserContext, text: string) => {
    const page = await context.newPage();
    await openSpecAndAwaitHeadingIds(page, issue.key, artifactId, text);
    await page.close();
  };
  const nameVersion = async (summary: string) => {
    const named = await createNamedVersion(artifactId, summary, { login: "bob" });
    expect((named.authors ?? []).map(({ id }) => id)).toEqual(["bob"]);
    return named.number;
  };

  const alice = await asUser(browser, "alice");
  try {
    await readAs(alice, "Ship it again.");
    expect(await nameVersion("after the first read")).toBe(2);

    await editArtifact(
      artifactId,
      { ops: [{ after: "end", markdown: "## Rollout\n\nOne region first.", op: "insert" }] },
      session
    );
    await expect
      .poll(async () =>
        ((await getArtifact(artifactId)).versions ?? []).map(({ number }) => number)
      )
      .toEqual([1, 2, 3]);
    await readAs(alice, "One region first.");
    expect(await nameVersion("after the agent's heading")).toBe(4);
  } finally {
    await alice.close();
  }
});

test("two users edit the same spec, see each other's text and cursor, and each version up to the first that holds both texts is attributed to both", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: initialMarkdown,
    title: "Database decision",
  });
  const artifactId = issue.primary_artifact_id;
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const [alicePage, bobPage] = await Promise.all([alice.newPage(), bob.newPage()]);
    await Promise.all([
      alicePage.goto(`/issues/${issue.key}/spec`),
      bobPage.goto(`/issues/${issue.key}/spec`),
    ]);
    const aliceEditor = documentEditor(alicePage);
    const bobEditor = documentEditor(bobPage);
    await expect(aliceEditor).toContainText("Use SQLite");
    await expect(bobEditor).toContainText("Use SQLite");
    await expect(connectedDot(alicePage)).toHaveText("connected");
    await expect(connectedDot(bobPage)).toHaveText("connected");

    await typeAtEnd(alicePage, "hello from alice");
    await expect(bobEditor).toContainText("hello from alice");

    await typeAtEnd(bobPage, "hello from bob");
    await expect(aliceEditor).toContainText("hello from bob");

    await placeCaret(bobPage, "after", "Use SQLite");
    await expect(cursorLabel(alicePage, "bob")).toBeVisible();
    await expect(cursorLabel(bobPage, "alice")).toBeVisible();

    const upToBothTexts = async (): Promise<Version[]> => {
      const versions = ((await getArtifact(artifactId)).versions ?? []).filter(
        ({ number }) => number > 1
      );
      for (const [index, { number }] of versions.entries()) {
        const { markdown } = await getArtifactVersion(artifactId, number);
        if (markdown.includes("hello from alice") && markdown.includes("hello from bob")) {
          return versions.slice(0, index + 1);
        }
      }
      return [];
    };
    let automatic: Version[] = [];
    await expect
      .poll(
        async () => {
          automatic = await upToBothTexts();
          return automatic.length;
        },
        { message: "a version after 1 that holds both people's text" }
      )
      .toBeGreaterThan(0);
    expect(automatic.map(({ number }) => number)).toEqual(
      Array.from({ length: automatic.length }, (_, index) => index + 2)
    );
    for (const version of automatic) {
      expect(version).toMatchObject({ named: false, summary: null });
      expect(
        version.authors?.map(({ id }) => id).sort(),
        `the people version ${version.number} is attributed to`
      ).toEqual(["alice", "bob"]);
    }
  } finally {
    await bob.close();
    await alice.close();
  }
});

test("named versions, the version picker, and the diff stay current across users", async ({
  browser,
}) => {
  await createProject({ key: "VERS", name: "Versions" });
  const issue = await createIssue({
    project: "VERS",
    spec: initialMarkdown,
    title: "Version naming",
  });
  const artifactId = issue.primary_artifact_id;
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    const sockets = countDocumentSockets(page);
    await page.goto(`/issues/${issue.key}/spec`);
    const editor = documentEditor(page);
    await expect(editor).toContainText("Use SQLite");
    await expect.poll(sockets).toBe(1);

    await editArtifact(
      artifactId,
      { ops: [{ find: "SQLite", op: "replace", with: "Postgres" }] },
      session
    );
    await expect(editor).toContainText("Use Postgres");
    await expect
      .poll(() =>
        getArtifact(artifactId).then((artifact) =>
          (artifact.versions ?? []).find(({ number }) => number === 2)
        )
      )
      .toMatchObject({ named: false, number: 2, summary: null });

    await page.getByRole("button", { name: "Name version" }).click();
    const nameDialog = page.getByRole("dialog", { name: "Name this version" });
    await nameDialog.getByLabel("What changed?").fill("Decided Postgres");
    await nameDialog.getByRole("button", { name: "Save" }).click();
    await expect(nameDialog).toHaveCount(0);
    await expect
      .poll(() =>
        getArtifact(artifactId).then((artifact) =>
          (artifact.versions ?? []).find(({ number }) => number === 3)
        )
      )
      .toMatchObject({ named: true, number: 3, summary: "Decided Postgres" });

    await expect(await openVersions(page)).toContainText("Version 3 — Decided Postgres");
    await page.keyboard.press("Escape");
    await pickVersion(page, 1);
    const versionView = page.getByTestId("version-view");
    await expect(versionView).toContainText("Use SQLite");
    await expect(versionView.getByRole("textbox", { name: "Document editor" })).toHaveAttribute(
      "contenteditable",
      "false"
    );
    await expect.poll(sockets).toBe(1);

    await page.getByRole("button", { name: "Diff vs current" }).click();
    await expect(page.getByTestId("change-view").locator("del")).toHaveText("SQLite");
    await expect(page.getByTestId("change-view").locator("ins")).toHaveText("Postgres");

    await pickVersion(page, null);
    await expect(documentEditor(page)).toBeVisible();
    await expect.poll(sockets).toBe(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a browser of its own starts, and a document is opened at a version.
besideTouchTest(
  "with a mouse beside touch, the pointer over a version name that is cut meets the words, whose tooltip holds the whole name",
  async ({ besideTouch }) => {
    await createProject({ key: "VERS", name: "Versions" });
    const issue = await createIssue({
      project: "VERS",
      spec: initialMarkdown,
      title: "A version with a long name",
    });
    const named = "The plan after the second review, with the store decided";
    const { number } = await createNamedVersion(issue.primary_artifact_id, named);
    const context = await asUser(besideTouch, "alice", { viewport: { height: 900, width: 1440 } });
    try {
      const page = await context.newPage();
      await page.goto(`/issues/${issue.key}/spec`);
      await expect(documentEditor(page)).toContainText("Use SQLite");
      await pickVersion(page, number);
      const version = page.getByRole("button", { name: /^Version / });
      await expect(version).toContainText(named);
      const cut = await version
        .getByText(named)
        .evaluate((words) => words.scrollWidth > words.clientWidth);
      expect(cut, "the name is longer than its button").toBe(true);
      expect((await onHover(version)).title).toBe(`Version ${number} — ${named}`);
    } finally {
      await context.close();
    }
  }
);

// SLOW(>=2s): the issue is read once, and the reader goes back and forward with a dialog open.
test("Back with Name this version open leaves nothing of it on the tab before, and Forward brings its field with the words, the caret and what Ctrl+Z takes back", async ({
  browser,
}) => {
  await createProject({ key: "BACK", name: "Back and forward" });
  const issue = await createIssue({ project: "BACK", spec: initialMarkdown, title: "Half a name" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/activity`);
    await expect(page.getByRole("tab", { exact: true, name: "Conversation" })).toBeVisible();
    await pressChord(page, "t", "s");
    const opener = page.getByRole("button", { name: "Name version" });
    await opener.click();
    const dialog = page.getByRole("dialog", { name: "Name this version" });
    const summary = dialog.getByLabel("What changed?");
    const save = dialog.getByRole("button", { name: "Save" });
    await expect(summary).toBeFocused();
    await save.click({ force: true });
    await expect(save).toBeFocused();
    for (const key of ["Tab", "Shift+Tab", "Shift+Tab"]) {
      await page.keyboard.press(key);
      await expect(dialog.locator(":focus"), `${key} left the dialog`).toHaveCount(1);
      await expect(save).not.toBeFocused();
    }
    await summary.pressSequentially("Half typed");
    await page.keyboard.press("Home");
    for (const _letter of "Half") await page.keyboard.press("ArrowRight");

    await page.goBack();
    await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}/activity$`));
    await expect(dialog).toHaveCount(0);
    const activity = page.getByRole("tab", { name: "Activity" });
    await activity.focus();
    await expect(activity).toBeFocused();
    await page.keyboard.press("Escape");

    await page.goForward();
    await expect(summary).toHaveValue("Half typed");
    await expect(summary).toBeFocused();
    await page.keyboard.type("way");
    await expect(summary).toHaveValue("Halfway typed");
    for (const _letter of "Halfway typed") {
      await page.keyboard.press("ControlOrMeta+z");
      if (!(await summary.inputValue()).includes("typed")) break;
    }
    await expect(summary).not.toHaveValue(/typed/);
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(opener).toBeFocused();
  } finally {
    await alice.close();
  }
});

test("an agent edit lands live in every open editor", async ({ browser }) => {
  await createProject({ key: "LIVE", name: "Live updates" });
  const issue = await createIssue({
    project: "LIVE",
    spec: initialMarkdown,
    title: "Agent edit",
  });
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const alicePage = await alice.newPage();
    const bobPage = await bob.newPage();
    await Promise.all([
      alicePage.goto(`/issues/${issue.key}/spec`),
      bobPage.goto(`/issues/${issue.key}/spec`),
    ]);
    const aliceEditor = documentEditor(alicePage);
    const bobEditor = documentEditor(bobPage);
    await expect(aliceEditor).toContainText("Use SQLite");
    await expect(bobEditor).toContainText("Use SQLite");

    await editArtifact(
      issue.primary_artifact_id,
      { ops: [{ find: "SQLite", op: "replace", with: "Postgres" }] },
      session
    );
    await expect(aliceEditor).toContainText("Use Postgres");
    await expect(bobEditor).toContainText("Use Postgres");
  } finally {
    await bob.close();
    await alice.close();
  }
});

test("reloading mid-edit reopens the same content", async ({ browser }) => {
  await createProject({ key: "LOAD", name: "Reloads" });
  const issue = await createIssue({
    project: "LOAD",
    spec: initialMarkdown,
    title: "Reload the document",
  });
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const alicePage = await alice.newPage();
    const aliceSockets = countDocumentSockets(alicePage);
    const bobPage = await bob.newPage();
    await Promise.all([
      alicePage.goto(`/issues/${issue.key}/spec`),
      bobPage.goto(`/issues/${issue.key}/spec`),
    ]);
    const bobEditor = documentEditor(bobPage);
    await expect(documentEditor(alicePage)).toContainText("Use SQLite");
    await expect(bobEditor).toContainText("Use SQLite");

    await typeAtEnd(alicePage, "before reload");
    await expect(bobEditor).toContainText("before reload");
    await alicePage.reload();
    await expect.poll(aliceSockets).toBe(2);
    await expect(documentEditor(alicePage)).toBeAttached();
    await expect(documentEditor(alicePage)).toContainText("Use SQLite");
    await expect(documentEditor(alicePage)).toContainText("before reload");
    await expect(await openVersions(alicePage)).toContainText("Version 1");
  } finally {
    await bob.close();
    await alice.close();
  }
});

test("view round-trips keep one document connection, the typed text, and the Conversation scroll position", async ({
  browser,
}) => {
  await createProject({ key: "TABS", name: "Tabs" });
  const issue = await createIssue({
    project: "TABS",
    spec: "# Keep this document",
    title: "Mounted panels",
  });
  for (let index = 0; index < 30; index += 1) {
    await createMessage(issue.key, { body: `Existing message ${index}` }, session);
  }

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const sockets = countDocumentSockets(page);
    await page.goto(`/issues/${issue.key}/spec`);
    const editor = documentEditor(page);
    await typeAtEnd(page, "stay mounted");
    await expect(editor).toContainText("stay mounted");
    await expect.poll(sockets).toBe(1);

    await page.getByRole("tab", { name: "Conversation" }).click();
    await expect(page.getByRole("tab", { name: "Conversation" })).toBeFocused();
    await expect(page.getByText("Existing message 29")).toBeVisible();
    await page.evaluate(() => window.scrollTo(0, 500));
    const scrollPosition = await page.evaluate(() => window.scrollY);
    expect(scrollPosition).toBeGreaterThan(0);

    const tabs = await issueTabList(page).getByRole("tab").allTextContents();
    expect(tabs).toContain("Plan");
    expect(tabs).not.toContain("Steps");
    const path: readonly (readonly [IssueView, string])[] = [
      ["Spec", "s"],
      ["Verification", "k"],
      ["Plan", "p"],
    ];
    for (const [name, key] of [...path].reverse()) {
      await pressChord(page, "t", key);
      await expectView(page, name);
    }
    await expect(editor).toContainText("stay mounted");
    for (const [name, key] of [...path.slice(1), ["Conversation", "c"] as const]) {
      await pressChord(page, "t", key);
      await expectView(page, name);
    }
    await expect(page.getByText("Existing message 29")).toBeVisible();
    await expect.poll(sockets).toBe(1);
    await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(scrollPosition);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): three visits to two documents, each mounting an editor, which is what one
test("moving between issue documents leaves one open document connection, not one per visit", async ({
  browser,
}) => {
  await createProject({ key: "NAVDOC", name: "Navigation" });
  const first = await createIssue({
    project: "NAVDOC",
    spec: "# First document\n\nFirst body.\n",
    title: "First document",
  });
  const second = await createIssue({
    project: "NAVDOC",
    spec: "# Second document\n\nSecond body.\n",
    title: "Second document",
  });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const open = openDocumentSockets(page);
    await page.goto(`/projects/NAVDOC/issues`);
    const table = page.getByRole("table", { name: "Project issues table" });
    await table.getByRole("link", { name: first.key, exact: true }).click();
    await expect(documentEditor(page)).toContainText("First body.");
    await expect.poll(open).toBe(1);

    for (let visit = 0; visit < 4; visit += 1) {
      await page.mouse.move(0, 0);
      await page.goBack();
      await table.getByRole("link", { name: second.key, exact: true }).click();
      await expect(documentEditor(page)).toContainText("Second body.");
      await page.mouse.move(0, 0);
      await page.goBack();
      await table.getByRole("link", { name: first.key, exact: true }).click();
      await expect(documentEditor(page)).toContainText("First body.");
    }
    await expect.poll(open).toBe(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two browser contexts and the provider's own reconnect after the drop, which no
test("a dropped document transport reconnects the mounted editor and leaves one connection", async ({
  browser,
}) => {
  await createProject({ key: "BLIP", name: "Blip" });
  const issue = await createIssue({
    project: "BLIP",
    spec: "# Transport blip\n\nOriginal body.\n",
    title: "Transport blip",
  });

  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");
  try {
    const page = await alice.newPage();
    const sockets = countDocumentSockets(page);
    const open = openDocumentSockets(page);
    const transport = await documentTransport(page);
    await page.goto(`/issues/${issue.key}/spec`);
    const editor = documentEditor(page);
    await expect(editor).toContainText("Original body.");
    await expect(connectedDot(page)).toHaveText("connected");
    await expect.poll(sockets).toBe(1);

    const bobPage = await bob.newPage();
    await bobPage.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(bobPage)).toContainText("Original body.");

    await transport.sever();
    await expect.poll(sockets).toBe(2);
    await expect(connectedDot(page)).toHaveText("connected");
    await expect.poll(open).toBe(1);

    await typeAtEnd(page, "written after the drop");
    await expect(documentEditor(bobPage)).toContainText("written after the drop");
    await typeAtEnd(bobPage, "answered after the drop");
    await expect(editor).toContainText("answered after the drop");
    await expect.poll(open).toBe(1);
  } finally {
    await bob.close();
    await alice.close();
  }
});

const DOCUMENT_RECEIVE_TIMEOUT_MS = 30_000;
const PAST_THE_RECEIVE_TIMEOUT_MS = DOCUMENT_RECEIVE_TIMEOUT_MS + 12_000;
const PROVIDER_TIMER_STEP_MS = DOCUMENT_RECEIVE_TIMEOUT_MS / 10;
const PROVIDER_ECHO_MS = 100;

for (const row of [
  { key: "IDLE", reader: "an editor", readOnly: false },
  { key: "VIEW", reader: "a read-only viewer", readOnly: true },
]) {
  // SLOW(>=2s): fourteen clock steps through the provider's half-minute receive timeout, each
  test(`an idle document provider stays on one connection past its receive timeout, as ${row.reader}`, async ({
    browser,
  }) => {
    await createProject({ key: row.key, name: "Idle document" });
    const issue = await createIssue({
      project: row.key,
      spec: "# Quiet document\n\nIt stays connected.\n",
      title: "Idle document connection",
    });
    if (row.readOnly) {
      await patchIssue(issue.key, { status: "done" });
    }

    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.clock.install();
      const sockets = countDocumentSockets(page, issue.primary_artifact_id);
      await page.goto(`/issues/${issue.key}/spec`);
      await expect(documentEditor(page)).toContainText("It stays connected.");
      if (row.readOnly) {
        await expect(
          page.getByText("This issue is closed. Its document is read-only.")
        ).toBeVisible();
      }
      await expect(connectedDot(page)).toHaveText("connected");
      await expect.poll(sockets).toBe(1);

      const started = await page.evaluate(() => Date.now());
      for (let spent = 0; spent < PAST_THE_RECEIVE_TIMEOUT_MS; spent += PROVIDER_TIMER_STEP_MS) {
        await page.clock.runFor(PROVIDER_TIMER_STEP_MS);
        await sleep(PROVIDER_ECHO_MS);
      }
      const spentOnThePage = (await page.evaluate(() => Date.now())) - started;
      expect(spentOnThePage).toBeGreaterThanOrEqual(PAST_THE_RECEIVE_TIMEOUT_MS);

      await expect(connectedDot(page)).toHaveText("connected");
      expect(sockets()).toBe(1);
    } finally {
      await alice.close();
    }
  });
}

const HIDDEN_TAB_TIMER_MS = 60_000;

// SLOW(>=2s): four clock steps of a minute, each followed by the server's echo
test("a document in a hidden tab, whose timers run once a minute, stays on one connection and is live as the tab comes to the front", async ({
  browser,
}) => {
  await createProject({ key: "HIDE", name: "Hidden tab" });
  const issue = await createIssue({
    project: "HIDE",
    spec: "# Document behind another tab\n\nIt stays connected.\n",
    title: "Hidden document connection",
  });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.install();
    const sockets = countDocumentSockets(page, issue.primary_artifact_id);
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(page)).toContainText("It stays connected.");
    await expect(connectedDot(page)).toHaveText("connected");
    await expect.poll(sockets).toBe(1);

    await page.evaluate(() => {
      Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
      document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
    });
    for (let minute = 0; minute < 4; minute += 1) {
      await page.clock.fastForward(HIDDEN_TAB_TIMER_MS);
      await sleep(PROVIDER_ECHO_MS);
    }
    await expect(connectedDot(page)).toHaveText("connected");
    expect(sockets(), "the hidden tab kept its connection").toBe(1);

    await page.evaluate(() => {
      Reflect.deleteProperty(document, "visibilityState");
      document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
    });
    await typeAtEnd(page, " Typed in front.");
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toContain("Typed in front.");
    expect(sockets(), "the tab in front kept it too").toBe(1);
  } finally {
    await alice.close();
  }
});

test("document marks and table alignment use classes rather than inline styles", async ({
  browser,
}) => {
  await createProject({ key: "MARKS", name: "Marks" });
  const issue = await createIssue({
    project: "MARKS",
    spec: "A marked phrase.\n\n| One | Two |\n| :--- | ---: |\n| Left | Right |\n",
    title: "Document decoration style",
  });
  await createComment(
    issue.key,
    { anchor: { artifact: "spec", quote: "marked phrase" }, body: "Review this." },
    session
  );

  const [alice, selectionAlice, selectionBob] = await Promise.all([
    asUser(browser, "alice"),
    asUser(browser, "alice", { viewport: { height: 900, width: 1440 } }),
    asUser(browser, "bob", { viewport: { height: 900, width: 1440 } }),
  ]);
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    const editor = documentEditor(page);
    const decoration = editor.locator(".mark-comment");
    const rightCell = editor.locator("tbody td").nth(1);
    await expect(decoration).toHaveCount(1);
    await expect(editor.locator("[style]")).toHaveCount(0);
    await expect(rightCell).toHaveAttribute("data-proof-text-align", "right");
    await expect(rightCell.evaluate((cell) => getComputedStyle(cell).textAlign)).resolves.toBe(
      "right"
    );

    const selectionPage = await selectionAlice.newPage();
    await selectionPage.goto(`/issues/${issue.key}/spec`);
    const selectionEditor = documentEditor(selectionPage);
    const bobPage = await selectionBob.newPage();
    await bobPage.goto(`/issues/${issue.key}/spec`);
    await selectEditorText(bobPage, "marked phrase");
    const selection = selectionEditor.locator(".proof-collab-selection");
    await expect(selection).toHaveCount(1);
    await expect(selectionEditor.locator("[style]")).toHaveCount(0);
    await expect(
      selection.evaluate((span) => getComputedStyle(span).backgroundImage !== "none")
    ).resolves.toBe(true);
  } finally {
    await selectionBob.close();
    await selectionAlice.close();
    await alice.close();
  }
});

const editorTransportMarkers = [/[^.\w$]getXmlFragment\(/u, /permissionDeniedHandler/u];

test("the Conversation tab downloads no editor transport; the Spec view loads it on demand", async ({
  browser,
}) => {
  await createProject({ key: "LAZY", name: "Lazy" });
  const issue = await createIssue({
    project: "LAZY",
    spec: "# Lazy\n\nUse SQLite\n",
    title: "Transport on demand",
  });
  await createMessage(issue.key, { body: "A message, no document" }, session);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const scripts = new Set<string>();
    page.on("request", (request) => {
      if (/\/assets\/.*\.js(\?|$)/u.test(request.url())) {
        scripts.add(request.url());
      }
    });
    const transportChunks = async () => {
      const chunks: string[] = [];
      for (const url of scripts) {
        const body = await (await page.request.get(url)).text();
        if (editorTransportMarkers.some((marker) => marker.test(body))) {
          chunks.push(url);
        }
      }
      return chunks;
    };

    await page.goto(`/issues/${issue.key}/conversation`);
    await expectView(page, "Conversation");
    await expect(page.getByText("A message, no document")).toBeVisible();
    expect(scripts.size).toBeGreaterThan(1);
    expect(await transportChunks()).toEqual([]);

    await openView(page, "Spec");
    await expect(documentEditor(page)).toContainText("Use SQLite");
    expect((await transportChunks()).length).toBeGreaterThan(0);
  } finally {
    await alice.close();
  }
});

test("a version deep link renders the comment's original quote highlighted in a read-only editor", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "LINK", name: "Linked documents" });
  const issue = await createIssue({
    project: "LINK",
    spec: "SQLite is local",
    title: "Deep link highlight",
  });
  const comment = await createComment(
    issue.key,
    { anchor: { artifact: "spec", quote: "SQLit" }, body: "Use the embedded store." },
    session
  );
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    const pulses = await watchPulses(page, '[data-testid="version-view"]');
    await page.goto(
      `/issues/${issue.key}/artifact/spec?v=1&comment=${encodeURIComponent(comment.id)}`
    );

    const versionView = page.getByRole("region", { name: "Document version 1" });
    const highlight = versionView.locator(`[data-id="${comment.id}"]`);
    await expect(highlight).toHaveText("SQLit");
    await pulses.expectOn(comment.id);
    expect(new Set(await pulses.seen())).toEqual(new Set([comment.id]));
    await expect(versionView.getByRole("textbox", { name: "Document editor" })).toHaveAttribute(
      "contenteditable",
      "false"
    );
    await page.screenshot({
      path: testInfo.outputPath("spec-deep-link-highlight.png"),
      fullPage: true,
    });
  } finally {
    await alice.close();
  }
});

test("clicking a Markdown dispatch:// link in the live editor navigates in-app without a reload", async ({
  browser,
}) => {
  await createProject({ key: "NAV", name: "Navigation" });
  const target = await createIssue({
    project: "NAV",
    title: "Navigation target",
  });
  const source = await createIssue({
    project: "NAV",
    spec: `See [the other issue](dispatch://${target.key}) for context.`,
    title: "Navigation source",
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${source.key}/spec`);

    const editor = documentEditor(page);
    const link = editor.getByRole("link", { name: "the other issue" });
    await expect(link).toBeVisible();
    await link.hover();
    await expect(page.getByRole("tooltip")).toContainText("Navigation target");
    await page.keyboard.press("Escape");
    await expect(page.getByRole("tooltip")).toHaveCount(0);

    await page.evaluate(() => {
      (window as unknown as { __e2eNavMarker?: boolean }).__e2eNavMarker = true;
    });
    await link.click();

    await expect(page).toHaveURL(new RegExp(`/issues/${target.key}(/|$)`));
    expect(
      await page.evaluate(() => (window as unknown as { __e2eNavMarker?: boolean }).__e2eNavMarker)
    ).toBe(true);
  } finally {
    await alice.close();
  }
});

test("a backslash before a character reference reads as its text in a document, a comment and the command line", async ({
  browser,
}, testInfo) => {
  const written = "Plain \\&amp; end.";
  const text = "Plain &amp; end.";
  await createProject({ key: "REF", name: "References" });
  const issue = await createIssue(
    { project: "REF", spec: `${written}\n`, title: "Escaped reference" },
    session
  );
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    const editor = documentEditor(page);
    await expect.poll(() => editor.locator("p").allTextContents()).toEqual([text]);

    const stored = (await getArtifactText(issue.primary_artifact_id)).markdown;
    expect(stored).toBe("Plain &amp;amp; end.\n");
    expect(engineParagraphs(stored)).toEqual([text]);

    const comment = await createComment(issue.key, { body: written }, session);
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(
      page.locator(`[data-turn="comment:${comment.id}"]`).getByText(text, { exact: true })
    ).toBeVisible();

    if (testInfo.project.name === "chromium") {
      const home = mkdtempSync(join(tmpdir(), "dispatch-cli-doc-read-"));
      try {
        const read = await runDispatch(
          ["doc-read", "--issue", issue.key, "--artifact", "spec"],
          home
        );
        expect(read.code, `${read.stdout}${read.stderr}`).toBe(0);
        const trailer = read.stdout.indexOf("Document token:");
        expect(trailer, read.stdout).toBeGreaterThan(-1);
        expect(read.stdout.slice(0, trailer)).toBe("Plain &amp;amp; end.\n\n\n");
      } finally {
        rmSync(home, { force: true, recursive: true });
      }
    }
  } finally {
    await alice.close();
  }
});

const letters = (n: number) => String.fromCharCode(65 + Math.floor(n / 26), 65 + (n % 26));

async function hiddenCase(
  browser: Parameters<typeof asUser>[0],
  name: string,
  key: string,
  held: "nothing" | "every answer" | "answer to the heading" | "answer to an edit",
  heading: boolean,
  expected: number
): Promise<void> {
  const trail: string[] = [];
  const began = Date.now();
  const step = (what: string) => trail.push(`${what}@${Date.now() - began}`);
  await createProject({ key, name: "Hidden tab" });
  const issue = await createIssue({
    project: key,
    spec: `${heading ? "# Document behind another tab\n\n" : ""}It stays connected.\n`,
    title: "Hidden document connection",
  });
  const alice = await asUser(browser, "alice");
  let outcome = "ERROR";
  try {
    const page = await alice.newPage();
    await page.clock.install();
    const sockets = countDocumentSockets(page, issue.primary_artifact_id);
    let opened = 0;
    page.on("websocket", (socket) => {
      if (!new URL(socket.url()).pathname.startsWith("/ws/doc/")) return;
      const id = opened++;
      step(`open ${id}`);
      socket.on("close", () => step(`close ${id}`));
      const seen = (from: "page" | "server") => (data: { payload: string | Buffer }) => {
        const frame = documentFrame(data.payload, from, 0, id);
        if (from === "page" && (frame.sync === "step2" || frame.sync === "update")) {
          step(`> ${frame.sync} ${id}`);
        }
        if (from === "server" && frame.status !== undefined) step(`< status ${frame.status} ${id}`);
      };
      socket.on("framesent", seen("page"));
      socket.on("framereceived", seen("server"));
    });
    const transport = held === "nothing" ? undefined : await documentTransport(page);
    if (held === "every answer") transport?.holdServerFrames();
    if (held === "answer to the heading") {
      let answers = 0;
      transport?.holdServerFrames(({ status }) => status !== undefined && ++answers > 1);
    }
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(page)).toContainText("It stays connected.");
    await expect(connectedDot(page)).toHaveText("connected");
    await expect.poll(sockets).toBe(1);
    if (held === "answer to an edit") {
      await expect
        .poll(() => transport?.serverFrames().some(({ status }) => status !== undefined))
        .toBe(true);
      transport?.holdServerFrames();
      await typeAtEnd(page, " Kept.");
      await expect
        .poll(() => transport?.clientFrames().some(({ sync }) => sync === "update"))
        .toBe(true);
    }
    await page.evaluate(() => {
      Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
      document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
    });
    step("hidden");
    for (let minute = 0; minute < 4; minute += 1) {
      await page.clock.fastForward(HIDDEN_TAB_TIMER_MS);
      step(`minute ${minute}`);
      await sleep(PROVIDER_ECHO_MS);
      if (minute === 0) {
        await transport?.releaseServerFrames();
        step("released");
      }
    }
    await expect(connectedDot(page)).toHaveText("connected");
    outcome = `SOCKETS ${sockets()}`;
    expect(sockets(), "the document's connections").toBe(expected);
  } finally {
    console.log(`THLOG ${name} ${outcome} ${JSON.stringify(trail)}`);
    await alice.close();
  }
}

for (let n = 0; n < 5; n++) {
  test(`TH case heading, every answer held ${n}`, ({ browser }) =>
    hiddenCase(browser, `heading-all ${n}`, `DO${letters(n)}`, "every answer", true, 2));
  test(`TH case heading, its answer held ${n}`, ({ browser }) =>
    hiddenCase(browser, `heading-own ${n}`, `DH${letters(n)}`, "answer to the heading", true, 2));
  test(`TH case no heading, every answer held ${n}`, ({ browser }) =>
    hiddenCase(browser, `bare-all ${n}`, `DB${letters(n)}`, "every answer", false, 1));
  test(`TH case no heading, an edit's answer held ${n}`, ({ browser }) =>
    hiddenCase(browser, `bare-edit ${n}`, `DE${letters(n)}`, "answer to an edit", false, 2));
}

for (const loaded of [false, true]) {
  test.describe(loaded ? "TH loaded" : "TH calm", () => {
    const burners: { kill: () => void }[] = [];
    if (loaded) {
      test.beforeAll(() => {
        for (let n = 0; n < 3; n++) burners.push(spawn("sh", ["-c", "while :; do :; done"]));
      });
      test.afterAll(() => {
        for (const burner of burners) burner.kill();
      });
    }
    for (let n = 0; n < (loaded ? 30 : 20); n++) {
      test(`TH case ${n}`, ({ browser }) =>
        hiddenCase(
          browser,
          `${loaded ? "loaded" : "calm"} ${n}`,
          `D${loaded ? "L" : "C"}${letters(n)}`,
          "nothing",
          true,
          1
        ));
    }
  });
}
