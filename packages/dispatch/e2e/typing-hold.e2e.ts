import { spawn } from "node:child_process";
import type { Route } from "@playwright/test";
/** @stack real the server closes a document's connection as its block schema changes, refuses an
 *  update, admits a page read-only and closes an issue, and stores every value a key of the page
 *  can write
 */
import { randomUUID } from "node:crypto";

import { DOCUMENT_SCHEMA_CLOSE_CODE } from "@legion/contracts";
import type { Y } from "@legion/proof-editor/sync-wire";

import {
  answerAsk,
  createArtifactComment,
  createAsk,
  createComment,
  createIssue,
  createNamedVersion,
  createPriority,
  createProject,
  createProjectDocument,
  editArtifact,
  getArtifact,
  getArtifactText,
  getAsk,
  getIssue,
  listArtifactComments,
  listPriorities,
  patchIssue,
  requestApproval,
  uploadIssueFile,
} from "./api";
import { expectHosted } from "./ask-blocks-rows";
import {
  newerSchemaVersion,
  restoreStagedType,
  servedStagedCreatableSince,
  shippedStagedCreatableSince,
  stageType,
} from "./block-schema";
import { refusalCloses } from "./document-checks";
import { emptyLineAfter, insertMenu, item } from "./document-pages";
import {
  blockId,
  connectedDot,
  type DocumentTransport,
  documentEditor,
  documentTransport,
  holdFirstRequest,
  indexedBlockAsk,
  installEditorHandles,
  openSpec,
  type PageReading,
  placeCaret,
  placeCaretIn,
  selectEditorQuote,
} from "./editor";
import { listTrigger } from "./filters";
import { serveNextBuild } from "./foot-floats";
import { nextFrames } from "./frames";
import { inboxList, inboxPane, readingView, selectedRow, selectRow } from "./inbox-pane";
import { INBOX, seedInbox } from "./inbox-reading-pane";
import { asSession, replyRowId, seedCommentThread } from "./inbox-threads";
import { gotoIssue, phase } from "./issue-page";
import { blockNode, focusRow, nodeRow } from "./issue-page-g";
import { composerField } from "./issue-page-l";
import { issueHeader } from "./issue-page-p";
import { openView, viewPanel } from "./issue-views";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { sql } from "./psql";
import { PHONE_LAYOUT_WIDTH } from "./reading-pane";
import { sqlLiteral } from "./seed";
import { expect, type Locator, type Page, type Request, test } from "./test";
import { asUser } from "./users";

const TITLE = "Typing hold";
const SPEC = "# Notes\n\nFirst line.\n\nLast line.\n";
const ROW_SPEC =
  ':::callout{#summary kind="note"}\nIssue summary.\n:::\n\n:::callout{#note kind="note"}\nLast line.\n:::\n';
const SENTENCE = "testing\nThe quick brown fox jumps over 13 lazy dogs, 24567890.";

const HELD_WORD = "heldword";

const lineWords = {
  closed:
    "This document takes no text now. Click beside it or press Control+M, then Tab, to use the page.",
  coming:
    "The text is coming back. Your keys are not going into it yet. Press Control+M, then Tab, to use the page.",
  retired:
    "Dispatch was updated. Reload the page to type on, or press Control+M, then Tab, to use the page.",
  there:
    "Your keys are not going into the document. Click into the text to type on, or press Control+M, then Tab, to use the page.",
} as const;

function heldLine(page: Page): Locator {
  return page.locator("[data-held-keys]").and(page.getByRole("status"));
}

async function expectLine(page: Page, words: string): Promise<void> {
  await expect(heldLine(page).locator("p")).toHaveText(words);
  await expect(heldLine(page)).toBeInViewport({ ratio: 1 });
}

async function typesAWordThatStandsNowhere(page: Page, artifactId: string): Promise<void> {
  await page.keyboard.type(HELD_WORD);
  await nextFrames(page);
  await expect(page.locator("body")).not.toContainText(HELD_WORD);
  expect((await getArtifactText(artifactId)).markdown).not.toContain(HELD_WORD);
}

async function typesOnInTheText(page: Page, artifactId: string, line: string): Promise<void> {
  await expect(documentEditor(page)).toBeFocused();
  await expect(heldLine(page)).toHaveCount(0);
  await page.keyboard.type(" Then more.");
  await expect
    .poll(async () => (await getArtifactText(artifactId)).markdown)
    .toContain(`${line} Then more.`);
}

async function shipStagedType(): Promise<void> {
  await restoreStagedType();
  await expect.poll(() => servedStagedCreatableSince()).toBe(shippedStagedCreatableSince());
}

test.beforeEach(shipStagedType);
test.afterEach(shipStagedType);

interface Opened {
  readonly artifactId: string;
  readonly key: string;
  readonly transport: DocumentTransport;
}

async function issueValues(key: string) {
  const { blocked_by, labels, priority, status, title } = await getIssue(key);
  return { blocked_by, labels, priority, status, title };
}

async function typeInTheText(page: Page, artifactId: string, line: string): Promise<void> {
  await placeCaret(page, "after", line);
  await page.keyboard.type(" Typed.");
  await expect
    .poll(async () => (await getArtifactText(artifactId)).markdown)
    .toContain(`${line} Typed.`);
}

async function openWithCaret(page: Page, spec = SPEC, line = "Last line."): Promise<Opened> {
  await createProject({ key: "CORE", name: "Core" });
  return openIssueWithCaret(page, await createIssue({ project: "CORE", spec, title: TITLE }), line);
}

async function clickBesideTheDocument(page: Page): Promise<void> {
  const row = viewPanel(page, "Spec").locator("[data-spec-toolbar]");
  const box = await row.boundingBox();
  if (box === null) throw new Error("the Spec panel draws no row of version controls");
  await row.click({ position: { x: box.width - 4, y: box.height / 2 } });
}

async function openIssueWithCaret(
  page: Page,
  issue: { readonly key: string; readonly primary_artifact_id: string },
  line = "Last line."
): Promise<Opened> {
  await installEditorHandles(page);
  const transport = await documentTransport(page);
  await openSpec(page, issue.key, line);
  await typeInTheText(page, issue.primary_artifact_id, line);
  return { artifactId: issue.primary_artifact_id, key: issue.key, transport };
}

async function switchTheSchema(transport: DocumentTransport): Promise<void> {
  await stageType();
  await expect.poll(() => servedStagedCreatableSince()).toBe(newerSchemaVersion);
  await expect
    .poll(
      () =>
        transport
          .closes()
          .some(({ by, code }) => by === "server" && code === DOCUMENT_SCHEMA_CLOSE_CODE),
      "the schema's switch closed the connection"
    )
    .toBe(true);
}

async function loseTheEditor(page: Page, transport: DocumentTransport): Promise<void> {
  transport.hold();
  await switchTheSchema(transport);
  await expect(documentEditor(page)).toHaveCount(0);
}

const ISSUE_STATE = /^\/api\/v\d+\/me\/issues\/[^/]+\/state$/u;

function marksTheIssueRead(request: Request): boolean {
  if (!ISSUE_STATE.test(new URL(request.url()).pathname)) return false;
  return request.postDataJSON().last_read_seq !== undefined;
}

const LAYERS = '[role="dialog"], [role="menu"], [role="listbox"]';

async function changesNothing(page: Page, key: string, act: () => Promise<void>): Promise<void> {
  await nextFrames(page);
  const writes: Request[] = [];
  const note = (request: Request) => {
    if (
      request.method() !== "GET" &&
      /^\/api\/v\d+\/(?:artifacts|asks|issues|me\/issues)\b/u.test(
        new URL(request.url()).pathname
      ) &&
      !marksTheIssueRead(request)
    ) {
      writes.push(request);
    }
  };
  const before = await issueValues(key);
  const at = page.url();
  const layers = await page.locator(LAYERS).count();
  const focused = await page.evaluateHandle(() => document.activeElement);
  page.on("request", note);
  await act();
  await nextFrames(page);
  await nextFrames(page);
  page.off("request", note);
  await Promise.all(writes.map((request) => request.response()));
  const sent = writes.map((request) => `${request.method()} ${new URL(request.url()).pathname}`);
  expect(
    sent.filter((write) => /\/(?:answer|reviews)$/u.test(write)),
    "the reviews and answers that the page sent"
  ).toEqual([]);
  expect(sent, "the page's writes").toEqual([]);
  expect(await issueValues(key), "the issue's values").toEqual(before);
  expect(page.url(), "the page's address").toBe(at);
  expect(await page.locator(LAYERS).count(), "the open dialogs and menus").toBe(layers);
  expect(
    await focused.evaluate((element) => document.activeElement === element),
    "the focus stays where it was"
  ).toBe(true);
}

interface PostRead {
  readonly nodes: readonly { readonly id: string; readonly kind: string; readonly state: string }[];
}

async function postsOf(page: Page, key: string): Promise<string[]> {
  const read = await page.request.get(`/api/v2/issues/${key}/tree?view=conversation`);
  expect(read.status()).toBe(200);
  return ((await read.json()) as PostRead).nodes
    .filter(({ kind }) => kind === "comment")
    .map(({ state }) => state);
}

const KEYS_OF_THE_PAGE: readonly { readonly keys: readonly string[]; readonly words?: string }[] = [
  { keys: ["2"] },
  { keys: ["e"], words: "word" },
  { keys: ["c"], words: "word" },
  { keys: ["s", "b"] },
  { keys: ["g", "i"] },
  { keys: ["Space"] },
  { keys: ["Enter"] },
  { keys: ["Control+k"], words: "word" },
  { keys: ["Control+z", "u"] },
  { keys: ["Home", "Meta+ArrowLeft", "Alt+ArrowLeft", "Control+ArrowLeft"] },
  { keys: ["Backspace", "Alt+Backspace", "Control+Backspace", "Control+Delete"] },
  { keys: [], words: "so\n" },
  { keys: [], words: "/close issue\n" },
  { keys: [], words: SENTENCE },
  { keys: ["Escape"] },
];

// SLOW(>=2s): a post is written, the document's connection closes, and every key is compared.
test("no key that acts on an issue page acts while the document is gone for ten seconds, and then the cursor is back", async ({
  page,
}) => {
  await page.clock.install();
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: SPEC, title: TITLE });
  const transport = await documentTransport(page);
  await page.goto(`/issues/${issue.key}/conversation?conversation=tree`);
  await expect(page.getByRole("textbox", { name: "Row words" })).toBeFocused();
  await page.keyboard.type("A post.");
  await page.keyboard.press("Escape");
  await expect.poll(() => postsOf(page, issue.key)).toEqual(["live"]);
  await openView(page, "Spec");
  await expect(connectedDot(page)).toHaveText("connected");
  await typeInTheText(page, issue.primary_artifact_id, "Last line.");

  await loseTheEditor(page, transport);
  await page.clock.fastForward(10_000);
  for (const { keys, words = "" } of KEYS_OF_THE_PAGE) {
    await test.step(JSON.stringify([...keys, words]), () =>
      changesNothing(page, issue.key, async () => {
        for (const pressed of keys) await page.keyboard.press(pressed);
        await page.keyboard.type(words);
      })
    );
  }
  expect(await postsOf(page, issue.key), "the person's post").toEqual(["live"]);

  await expectLine(page, lineWords.coming);

  await transport.release();
  await typesOnInTheText(page, issue.primary_artifact_id, "Last line. Typed.");
});

const olderProcess = randomUUID();

test.afterEach(async () => {
  await sql(`delete from server_processes where instance = '${olderProcess}'`);
});

async function admitReadOnly(page: Page, transport: DocumentTransport): Promise<void> {
  await sql(
    `insert into server_processes (instance, signing_keys, heartbeat_at, owner_lock_protocol)
     select '${olderProcess}', signing_keys, now() + interval '1 hour', owner_lock_protocol
     from server_processes order by heartbeat_at desc limit 1`
  );
  await transport.sever();
  await expect(page.getByText("Reload to edit.")).toBeVisible();
}

async function fallBehind(page: Page, transport: DocumentTransport): Promise<void> {
  await serveNextBuild(page);
  await admitReadOnly(page, transport);
}

// Once the older process is gone, the server's next check closes the page's read-only connection, and
// the page comes back writable and without the line. So the process goes after the press, and before
// the loaded page reaches the server.
async function reloadByTheLine(page: Page, transport: DocumentTransport): Promise<void> {
  await page.unroute("**/api/v2/dashboard-builds");
  transport.hold();
  const loaded = page.waitForEvent("load");
  await heldLine(page).getByRole("button", { name: "Reload" }).click();
  await loaded;
  await sql(`delete from server_processes where instance = '${olderProcess}'`);
  await transport.release();
}

const CAUSES: readonly {
  readonly after?: (page: Page, opened: Opened) => Promise<void>;
  readonly line: string;
  readonly name: string;
  readonly come: (page: Page, opened: Opened) => Promise<void>;
}[] = [
  {
    come: async (page, { transport }) => {
      transport.hold();
      await documentEditor(page).evaluate((dom) => {
        const view = window.__dispatchEditorHandles?.get(dom)?.view;
        const states = view?.state as unknown as Record<string, { doc?: Y.Doc } | undefined>;
        const fragment = states["y-sync$"]?.doc?.getXmlFragment("prosemirror");
        const block = fragment?.get(0);
        if (fragment === undefined || block === undefined) {
          throw new Error("the page's document editor holds no Yjs document");
        }
        const Element = block.constructor as new (name: string) => Y.XmlElement;
        fragment.insert(fragment.length, [new Element("never_admitted")]);
      });
      await expect
        .poll(() => refusalCloses(transport).length, "the server refused the update")
        .toBeGreaterThan(0);
      await expect(documentEditor(page)).toHaveCount(0);
    },
    line: lineWords.coming,
    name: "the server refused an update",
  },
  {
    come: (page, { transport }) => admitReadOnly(page, transport),
    line: lineWords.closed,
    name: "it was admitted read-only",
  },
  {
    after: async (page, { artifactId, transport }) => {
      await reloadByTheLine(page, transport);
      await typesOnInTheText(page, artifactId, "Last line. Typed.");
    },
    come: (page, { transport }) => fallBehind(page, transport),
    line: lineWords.retired,
    name: "it was admitted read-only to a build that is behind",
  },
  {
    come: async (page, { key }) => {
      await patchIssue(key, { status: "done" }, { login: "bob" });
      await expect(
        page.getByText("This issue is closed. Its document is read-only.")
      ).toBeVisible();
    },
    line: lineWords.closed,
    name: "somebody else closed the issue",
  },
];

for (const { after, come, line, name } of CAUSES) {
  // SLOW(>=2s): the document's connection ends, and most causes open a new one.
  test(`a sentence typed on into a document that takes no text, since ${name}, changes nothing`, async ({
    page,
  }) => {
    const opened = await openWithCaret(page);
    await come(page, opened);
    await expect(heldLine(page)).toHaveCount(0);
    await changesNothing(page, opened.key, async () => {
      await page.keyboard.type(SENTENCE);
      await typesAWordThatStandsNowhere(page, opened.artifactId);
    });
    await expectLine(page, line);
    await expect(heldLine(page).getByRole("button", { name: "Reload" })).toHaveCount(
      line === lineWords.retired ? 1 : 0
    );
    await after?.(page, opened);
  });
}

async function rebuildTheEditor(page: Page, transport: DocumentTransport): Promise<void> {
  const editor = await documentEditor(page).elementHandle();
  await switchTheSchema(transport);
  await expect
    .poll(() => editor?.evaluate((root) => root.isConnected), "the page took its editor down")
    .toBe(false);
  await expect(documentEditor(page)).toContainText("Typed.");
  await expect(connectedDot(page)).toHaveText("connected");
}

// SLOW(>=2s): the document's connection closes and the page builds its editor again.
test("a key in the task in which the editor leaves the page changes nothing, and a sentence once it is built again goes into the text", async ({
  page,
}) => {
  const { artifactId, key, transport } = await openWithCaret(page);
  await documentEditor(page).evaluate((root) => {
    const leaving = new MutationObserver(() => {
      if (root.isConnected) return;
      leaving.disconnect();
      (document.activeElement ?? document.body).dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, cancelable: true, code: "Digit2", key: "2" })
      );
    });
    leaving.observe(document.body, { childList: true, subtree: true });
  });
  await rebuildTheEditor(page, transport);
  await expect(documentEditor(page)).toBeFocused();
  await changesNothing(page, key, () => page.keyboard.type(SENTENCE));
  expect(await issueValues(key), "the key in the editor's last task").toMatchObject({
    priority: null,
  });
  await typesOnInTheText(page, artifactId, SENTENCE.split("\n").at(-1) ?? "");
});

async function reloadByItself(page: Page): Promise<void> {
  const loaded = page.waitForEvent("load");
  await page.evaluate(() => window.__dispatchChunkFailed?.());
  await loaded;
}

// SLOW(>=2s): the page loads five times, each time with its document.
test("a reload that the page does by itself keeps the hold until the cursor is back, and none for another issue or a reload by the person", async ({
  page,
}) => {
  const { artifactId, key, transport } = await openWithCaret(page);
  const other = await createIssue({
    project: "CORE",
    spec: "Where the person goes.\n",
    title: "Another place",
  });
  transport.hold();
  await reloadByItself(page);
  await expect(page.getByTestId("issue-header")).toBeVisible();
  await changesNothing(page, key, () => page.keyboard.type(SENTENCE));
  await expectLine(page, lineWords.coming);
  await transport.release();
  await typesOnInTheText(page, artifactId, "Last line. Typed.");

  transport.hold();
  await reloadByItself(page);
  await page.goto(`/issues/${other.key}/spec`);
  await expect(page.getByTestId("issue-header")).toBeVisible();
  await nextFrames(page);
  await page.keyboard.press("2");
  await expect.poll(() => issueValues(other.key)).toMatchObject({ priority: 2 });

  await transport.release();
  await expect(documentEditor(page)).toContainText("Where the person goes.");
  await expect(connectedDot(page)).toHaveText("connected");
  await placeCaret(page, "after", "Where the person goes.");
  transport.hold();
  await reloadByItself(page);
  await page.reload();
  await expect(page.getByTestId("issue-header")).toBeVisible();
  await nextFrames(page);
  await page.keyboard.press("1");
  await expect.poll(() => issueValues(other.key)).toMatchObject({ priority: 1 });
});

async function openRowSpec() {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: ROW_SPEC,
    title: TITLE,
  });
  await requestApproval(issue.primary_artifact_id, { summary: "Read it." });
  const { slug } = await getArtifact(issue.primary_artifact_id);
  return { artifactId: issue.primary_artifact_id, key: issue.key, slug };
}

async function typeInTheRow(
  page: Page,
  { artifactId, key, slug }: Awaited<ReturnType<typeof openRowSpec>>
): Promise<DocumentTransport> {
  const transport = await documentTransport(page);
  await gotoIssue(page, `/issues/${key}/conversation`);
  await focusRow(page, blockNode(slug, "note"));
  await page.keyboard.press("Enter");
  await expect(documentEditor(page)).toBeFocused();
  await typeInTheText(page, artifactId, "Last line.");
  return transport;
}

// SLOW(>=2s): the outline page opens with a request for approval, and the connection closes.
test("a focus set on Approve or in a field ends no hold, and nothing is pressed or written there", async ({
  browser,
}) => {
  await phase(browser, openRowSpec, async (page, seeded) => {
    const transport = await typeInTheRow(page, seeded);
    const { artifactId, key } = seeded;
    const before = await issueValues(key);
    await page.keyboard.down("Space");
    await loseTheEditor(page, transport);

    const approve = issueHeader(page).getByRole("button", { exact: true, name: "Approve" });
    await createNamedVersion(artifactId, "As typed");
    await expect(approve, "the typed text passed the request to its agent").toHaveCount(0);
    await requestApproval(artifactId, { summary: "Read it." });
    await expect(approve, "the request is back with the person").toBeVisible();
    await approve.evaluate((element: HTMLElement) => element.focus());
    await expect(approve).toBeFocused();
    await changesNothing(page, key, async () => {
      await page.keyboard.up("Space");
      for (const pressed of ["a", "Space", "Enter"]) await page.keyboard.press(pressed);
    });
    expect((await getArtifact(artifactId)).approval?.state).toBe("awaiting");

    const field = composerField(page);
    const cdp = await page.context().newCDPSession(page);
    for (const [name, write] of [
      ["keys", () => page.keyboard.type(SENTENCE)],
      ["text without a key", () => page.keyboard.insertText("dictated")],
      [
        "a paste",
        async () => {
          const taken = await field.evaluate((element) => {
            const clipboardData = new DataTransfer();
            clipboardData.setData("text/plain", "pasted");
            return element.dispatchEvent(
              new ClipboardEvent("paste", { bubbles: true, cancelable: true, clipboardData })
            );
          });
          expect(taken, "the browser may paste into the field").toBe(false);
        },
      ],
      [
        "a composition",
        () =>
          cdp.send("Input.imeSetComposition", { selectionEnd: 2, selectionStart: 2, text: "かな" }),
      ],
    ] as const) {
      await field.evaluate((element: HTMLElement) => element.focus());
      await expect(field).toBeFocused();
      await write();
      await nextFrames(page);
      await expect(field, `the field after ${name}`).toHaveValue("");
    }
    expect(await issueValues(key)).toEqual(before);
    await expectLine(page, lineWords.coming);
  });
});

// SLOW(>=2s): the document's connection closes, and its paragraph is deleted before it is back.
test("a sentence typed on after somebody else deleted the cursor's paragraph is written nowhere, and a click brings the text back", async ({
  page,
}) => {
  const { artifactId, key, transport } = await openWithCaret(page);
  const paragraph = await blockId(artifactId, "Last line. Typed.");
  await loseTheEditor(page, transport);
  await editArtifact(artifactId, { ops: [{ block: paragraph, op: "delete" }] }, { as: "agent" });
  await transport.release();
  await expect(documentEditor(page)).toContainText("First line.");
  await expect(connectedDot(page)).toHaveText("connected");
  await changesNothing(page, key, () => page.keyboard.type(SENTENCE));
  expect((await getArtifactText(artifactId)).markdown).not.toContain("quick");
  await expectLine(page, lineWords.there);
  await documentEditor(page).getByText("First line.").click();
  await page.keyboard.press("End");
  await typesOnInTheText(page, artifactId, "First line.");
});

async function openTheDecision(page: Page, settle?: (key: string) => Promise<void>) {
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({
    project: "CORE",
    spec: 'Intro.\n\n:::ask{#checks urgency="med" multiple="true"}\nWhich checks run?\n\n- Docs\n- Tests\n:::\n',
    title: TITLE,
  });
  await settle?.(key);
  const transport = await documentTransport(page);
  await openSpec(page, key, "Which checks run?");
  const block = documentEditor(page).locator('[data-dispatch-ask-block="checks"]');
  return { block, key, transport };
}

async function typeInTheAnswerBox(page: Page) {
  const { block, key, transport } = await openTheDecision(page);
  const card = await expectHosted(block);
  await card.getByRole("checkbox", { exact: true, name: "Other" }).check();
  const box = card.locator("[data-ask-answer]");
  await box.click();
  await page.keyboard.type("Both of them");
  return { box, key, transport };
}

async function typeInTheReplyBox(page: Page) {
  const { block, key, transport } = await openTheDecision(page, async (issue) => {
    const { id } = await indexedBlockAsk(issue, "checks");
    await answerAsk(id, { expected_edited_at: null, selected: ["Docs"] }, { login: "bob" });
  });
  await block.getByRole("button", { name: "Write a reply" }).click();
  const box = block.getByRole("textbox", { exact: true, name: "Reply" });
  await box.click();
  await page.keyboard.type("Both of them");
  return { key, transport };
}

const REFUSED_WRITE = {
  json: { code: "INVALID_ARGUMENT", error: "The write was refused." },
  status: 400,
};

// SLOW(>=2s): an open decision is drawn in the document, and the document's connection closes.
test("a sentence typed on after the document of an answer that its form refused is gone changes nothing", async ({
  page,
}) => {
  const { box, key, transport } = await typeInTheAnswerBox(page);
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.press("Backspace");
  await page.keyboard.press("Control+Enter");
  await expect(box).toBeFocused();
  await loseTheEditor(page, transport);
  await changesNothing(page, key, () => page.keyboard.type(SENTENCE));
  await expectLine(page, lineWords.coming);
});

// SLOW(>=2s): an open decision is drawn in the document, and the document's connection closes.
test("a sentence typed on after an answer went as the connection closed and was refused changes nothing, and the cursor comes back to its box", async ({
  page,
}) => {
  const { box, key, transport } = await typeInTheAnswerBox(page);
  const sent = await holdFirstRequest(page, /\/api\/v1\/asks\/[^/]+\/answer$/u, { method: "POST" });
  await page.keyboard.press("Control+Enter");
  const route = await sent.held;
  await loseTheEditor(page, transport);
  const refused = page.waitForResponse((response) => response.request() === route.request());
  await route.fulfill(REFUSED_WRITE);
  await refused;
  await changesNothing(page, key, () => page.keyboard.type(SENTENCE));
  await expectLine(page, lineWords.coming);
  await transport.release();
  await expect(box).toBeFocused();
  await expect(box).toHaveValue("Both of them");
});

// SLOW(>=2s): an answered decision is drawn in the document, and the document's connection closes.
test("the first key after the person sent a reply and its document has gone acts on the page", async ({
  page,
}) => {
  const { key, transport } = await typeInTheReplyBox(page);
  const sent = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      /\/api\/v1\/issues\/[^/]+\/comments$/u.test(new URL(response.url()).pathname)
  );
  await page.keyboard.press("Control+Enter");
  expect((await sent).ok()).toBe(true);
  await loseTheEditor(page, transport);
  await page.keyboard.press("2");
  await expect.poll(() => issueValues(key)).toMatchObject({ priority: 2 });
  await expect(heldLine(page)).toHaveCount(0);
});

const LEDGER = "The mirror replays the ledger.";
const DISMISSES_AND_DECLINES = "2 days, enjoy";

async function sendAReplyThatActsAsKeys(page: Page): Promise<void> {
  await page.keyboard.type(DISMISSES_AND_DECLINES);
  await page.keyboard.press("Control+Enter");
}

async function expectUntouched(asks: readonly string[], root?: string): Promise<void> {
  for (const id of asks) expect((await getAsk(id)).ask.state).toBe("open");
  if (root === undefined) return;
  const dismissed = await sql(
    `select count(*) from user_threads where thread_id = ${sqlLiteral(root)} and dismissed_at is not null`
  );
  expect(Number(dismissed), "the people who dismissed the thread").toBe(0);
}

async function seedAThreadBetweenQuestions() {
  await createProject({ key: "CORE", name: "Core" });
  const { artifact } = await createProjectDocument("CORE", {
    content: `# Runbook\n\n${LEDGER}\n`,
    name: "runbook.md",
  });
  const asks: string[] = [];
  const question = async (title: string, priority: 0 | 3) => {
    const { key } = await createIssue({ project: "CORE", title });
    await patchIssue(key, { priority });
    const options = [{ label: "Ship" }, { label: "Hold" }, { label: "Wait" }];
    asks.push((await createAsk(key, { options, question: `${title}?` }, asSession())).id);
    return key;
  };
  const key = await question("Before", 0);
  const root = await createArtifactComment(artifact.id, {
    anchor: { artifact: artifact.slug, quote: "replays the ledger" },
    body: "How far back?",
  });
  await createArtifactComment(artifact.id, { body: "One hour.", reply_to: root.id }, asSession());
  await question("After", 3);
  return { artifactId: artifact.id, asks, key, root: root.id, thread: replyRowId(root.id) };
}

async function replyInThePane(page: Page, thread: string): Promise<Locator> {
  await page.goto("/");
  await selectRow(page, thread);
  const box = inboxPane(page)
    .locator("[data-held-foot]")
    .getByRole("textbox", { exact: true, name: "Reply" });
  await box.click();
  await page.keyboard.type("It is ");
  await expect(
    inboxPane(page)
      .locator("[data-held-foot-send-row]")
      .getByRole("button", { exact: true, name: "Reply" })
  ).toBeEnabled();
  return box;
}

async function actsOnNothingInTheInbox(
  page: Page,
  {
    asks,
    key,
    root,
    thread,
  }: { asks: readonly string[]; key: string; root: string; thread: string }
): Promise<void> {
  await changesNothing(page, key, () => sendAReplyThatActsAsKeys(page));
  await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", thread);
  await expectUntouched(asks, root);
}

for (const width of [1440, 390]) {
  // SLOW(>=2s): a thread is drawn in its document in the Inbox's pane, and the connection closes.
  test(`a reply goes on in its box while its document in the reading pane is gone and after it is back, and is sent as one, ${width} px wide`, async ({
    browser,
  }) => {
    const seeded = await seedAThreadBetweenQuestions();
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.setViewportSize({ height: 900, width });
      const transport = await documentTransport(page);
      const box = await replyInThePane(page, seeded.thread);
      const block = inboxPane(page).locator("[data-dispatch-thread-anchor]");
      await expect(block).toHaveCount(1);
      transport.hold();
      await switchTheSchema(transport);
      await expect(block).toHaveCount(0);
      await page.keyboard.type(DISMISSES_AND_DECLINES);
      await expect(box).toHaveValue(`It is ${DISMISSES_AND_DECLINES}`);
      await transport.release();
      await expect(block.getByText("How far back?")).toBeVisible();
      await expect(inboxPane(page).locator("[data-held-foot] [data-foot-line-text]")).toContainText(
        "One hour."
      );
      await expect(box).toBeFocused();
      await page.keyboard.type(" it");
      await expect(heldLine(page)).toHaveCount(0);
      await page.keyboard.press("Control+Enter");
      await expect
        .poll(async () => (await listArtifactComments(seeded.artifactId)).map(({ body }) => body))
        .toContain(`It is ${DISMISSES_AND_DECLINES} it`);
      await expectUntouched(seeded.asks, seeded.root);
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): a thread is drawn in its document in the Inbox's pane, and somebody else edits it.
test("a reply typed on and sent after somebody else deleted its paragraph answers no question of the Inbox, and a click into the box goes on with it", async ({
  browser,
}) => {
  const seeded = await seedAThreadBetweenQuestions();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const box = await replyInThePane(page, seeded.thread);
    const first = await box.elementHandle();
    await editArtifact(
      seeded.artifactId,
      { ops: [{ find: LEDGER, op: "delete" }] },
      { as: "agent" }
    );
    await expect.poll(() => first?.evaluate((element) => element.isConnected)).toBe(false);
    await actsOnNothingInTheInbox(page, seeded);
    await expect(heldLine(page)).toHaveCount(1);
    await box.click();
    await expect(heldLine(page)).toHaveCount(0);
    await page.keyboard.press("End");
    await page.keyboard.type("one hour");
    await expect(box).toHaveValue("It is one hour");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a thread is drawn in its document in the Inbox's pane, and the connection closes.
test("a reply in the reading pane that went as the connection closed and was refused stays in its box, and the next keys go into it", async ({
  browser,
}) => {
  const seeded = await seedAThreadBetweenQuestions();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const transport = await documentTransport(page);
    const box = await replyInThePane(page, seeded.thread);
    const sent = await holdFirstRequest(page, /\/api\/v1\/artifacts\/[^/]+\/comments$/u, {
      method: "POST",
    });
    await page.keyboard.press("Control+Enter");
    const route = await sent.held;
    transport.hold();
    await switchTheSchema(transport);
    await expect(inboxPane(page).locator("[data-dispatch-thread-anchor]")).toHaveCount(0);
    await route.fulfill(REFUSED_WRITE);
    await expect(box).toHaveValue(/^It is ?$/u);
    await expect(box).toBeEditable();
    await expect(box).toBeFocused();
    await page.keyboard.type(DISMISSES_AND_DECLINES);
    await expect(box).toHaveValue(new RegExp(`^It is ?${DISMISSES_AND_DECLINES}$`, "u"));
    await expect(heldLine(page)).toHaveCount(0);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seeded.thread);
    await expectUntouched(seeded.asks, seeded.root);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the Inbox is seeded, and somebody else answers the question that its pane shows.
test("an answer typed on and sent after somebody else answered the question of the reading pane answers no other question", async ({
  browser,
}) => {
  const { decisionAskId, decisionIssueKey, documentAskId, plainAskId } = await seedInbox();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(INBOX);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", decisionAskId);
    const card = inboxPane(page).locator(`[data-ask-card="${decisionAskId}"]`);
    await card.getByRole("radio").first().check();
    const box = card.locator("[data-ask-answer]");
    await box.click();
    await page.keyboard.type("It is ");
    const asked = (await getAsk(decisionAskId)).ask.options;
    await answerAsk(
      decisionAskId,
      { expected_edited_at: null, selected: [asked?.[0]?.label ?? ""] },
      { login: "bob" }
    );
    await expect(box).toHaveCount(0);
    await changesNothing(page, decisionIssueKey, () => sendAReplyThatActsAsKeys(page));
    await expectUntouched([documentAskId, plainAskId]);
    await expect(heldLine(page)).toHaveCount(1);
  } finally {
    await alice.close();
  }
});

const AGENTS_DECISION =
  ':::ask{#checks urgency="med" multiple="false" state="open"}\nWhich check runs first?\n\n- Docs\n- Tests\n:::\n';

// SLOW(>=2s): an agent asks in a document, and its question is opened twice in one column.
test("in one column the keys act after the person's own Back from the answer box, and not after somebody else's answer led the page back", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const { key, primary_artifact_id } = await createIssue({
    project: "CORE",
    spec: SPEC,
    title: TITLE,
  });
  await editArtifact(
    primary_artifact_id,
    { ops: [{ after: "end", markdown: AGENTS_DECISION, op: "insert" }] },
    asSession()
  );
  const { id } = await indexedBlockAsk(key, "checks");
  await seedCommentThread(key, "Is the canary ready?", "The canary is ready.");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: PHONE_LAYOUT_WIDTH });
    await page.goto(INBOX);
    await expect(inboxList(page)).toBeVisible();
    const box = inboxPane(page).locator("[data-held-foot] [data-ask-answer]");
    const create = page.getByRole("dialog", { name: "Create issue" });
    const openTheBox = async () => {
      await selectRow(page, id);
      await expect(inboxPane(page).locator("[data-document-drawn]")).toHaveCount(1);
      await box.click();
      await expect(box).toBeFocused();
    };

    await openTheBox();
    await page.goBack();
    await expect(readingView(page)).toHaveCount(0);
    await page.keyboard.press("c");
    await expect(create).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(create).toHaveCount(0);

    await openTheBox();
    await answerAsk(id, { expected_edited_at: null, selected: ["Docs"] }, { login: "bob" });
    await expect(readingView(page)).toHaveCount(0);
    await expect(inboxList(page)).toBeVisible();
    await changesNothing(page, key, async () => {
      await page.keyboard.press("j");
      await page.keyboard.press("c");
    });
    await expect(heldLine(page)).toHaveCount(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the outline page opens with a row's editor, and somebody else deletes the row's block.
test("a sentence typed on after somebody else deleted the block of the row changes nothing, and a line at the head of the page says so", async ({
  browser,
}) => {
  await phase(browser, openRowSpec, async (page, seeded) => {
    await typeInTheRow(page, seeded);
    const row = nodeRow(page, blockNode(seeded.slug, "note"));
    await editArtifact(
      seeded.artifactId,
      { ops: [{ block: "note", op: "delete" }] },
      { as: "agent" }
    );
    await expect(row).toHaveCount(0);
    await expect(documentEditor(page)).toHaveCount(0);
    await changesNothing(page, seeded.key, () => page.keyboard.type(SENTENCE));
    await expectLine(page, lineWords.closed);
    await page.keyboard.press("Control+m");
    await page.keyboard.press("Tab");
    await expect(heldLine(page)).toHaveCount(0);
  });
});

// SLOW(>=2s): the outline page loads twice, the first time with a row's editor.
test("a person who reloads by the line in a row of an issue's page reads why the keys do nothing, and a click lets them act", async ({
  browser,
}) => {
  await phase(browser, openRowSpec, async (page, seeded) => {
    const transport = await typeInTheRow(page, seeded);
    await fallBehind(page, transport);
    await page.keyboard.press("c");
    await expectLine(page, lineWords.retired);
    await reloadByTheLine(page, transport);
    const row = nodeRow(page, blockNode(seeded.slug, "note")).first();
    await expect(row).toBeVisible();
    await expect(documentEditor(page)).toHaveCount(0);
    await page.keyboard.press("c");
    await expectLine(page, lineWords.closed);
    const create = page.getByRole("dialog", { name: "Create issue" });
    await expect(create).toHaveCount(0);
    await row.click();
    await expect(heldLine(page)).toHaveCount(0);
    await page.keyboard.press("c");
    await expect(create).toBeVisible();
  });
});

// SLOW(>=2s): an open decision is drawn in the document, and the connection closes.
test("a sentence typed on after the document with the answer box is gone changes nothing, and then the cursor is back in the box", async ({
  page,
}) => {
  const { box, key, transport } = await typeInTheAnswerBox(page);
  await page.keyboard.press("ArrowLeft");

  await loseTheEditor(page, transport);
  await changesNothing(page, key, () => page.keyboard.type(SENTENCE));
  await expectLine(page, lineWords.coming);
  await transport.release();
  await expect(box).toBeFocused();
  await expect(heldLine(page)).toHaveCount(0);
  await page.keyboard.type("!");
  await expect(box).toHaveValue("Both of the!m");
});

// SLOW(>=2s): an open decision is drawn in the document, and somebody else answers it.
test("a sentence typed on after somebody else answered the question changes nothing", async ({
  page,
}) => {
  const { box, key } = await typeInTheAnswerBox(page);
  const { id } = await indexedBlockAsk(key, "checks");
  await answerAsk(id, { expected_edited_at: null, selected: ["Docs"] }, { login: "bob" });
  await expect(box).toHaveCount(0);
  await changesNothing(page, key, () => page.keyboard.type(SENTENCE));
  await expectLine(page, lineWords.there);
});

// SLOW(>=2s): an open decision is drawn in the document, and the person answers it.
test("the page's keys act after the person sent the answer", async ({ page }) => {
  const { box } = await typeInTheAnswerBox(page);
  await page.keyboard.press("Control+Enter");
  await expect(box).toHaveCount(0);
  await page.keyboard.press("c");
  await expect(page.getByRole("dialog", { name: "Create issue" })).toBeVisible();
});

for (const { key, leaves } of [
  { key: "Control+Enter", leaves: "sends the answer" },
  { key: "Escape", leaves: "leaves the answer box" },
]) {
  // SLOW(>=2s): the Inbox is seeded, and the decision's document is drawn in its pane.
  test(`j acts on the Inbox after the person ${leaves} in its reading pane with ${key}`, async ({
    browser,
  }) => {
    const { decisionAskId } = await seedInbox();
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.setViewportSize({ height: 900, width: 1440 });
      await page.goto(INBOX);
      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", decisionAskId);
      const card = inboxPane(page).locator(`[data-ask-card="${decisionAskId}"]`);
      await card.getByRole("radio").first().check();
      const box = card.locator("[data-ask-answer]");
      await box.click();
      await page.keyboard.type("Ledger first.");
      await page.keyboard.press(key);
      if (key === "Escape") await expect(box).not.toBeFocused();
      else await expect(selectedRow(page)).not.toHaveAttribute("data-inbox-row", decisionAskId);
      await nextFrames(page);
      const at = (await selectedRow(page).getAttribute("data-inbox-row")) ?? "";
      await page.keyboard.press("j");
      await expect(selectedRow(page)).not.toHaveAttribute("data-inbox-row", at);
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): the document's connection closes while the address box of a link is open.
test("an address typed on after the document of its link is gone changes nothing, and once it is back the line asks for a click", async ({
  page,
}) => {
  const { key, transport } = await openWithCaret(page);
  await emptyLineAfter(page, "Last line. Typed.");
  await page.keyboard.press("ControlOrMeta+/");
  await item(insertMenu(page), "Link").click();
  const box = page.getByRole("dialog", { exact: true, name: "Link address" });
  await expect(box.getByRole("textbox")).toBeFocused();
  await page.keyboard.type("exam");
  await loseTheEditor(page, transport);
  await expect(box).toHaveCount(0);
  await changesNothing(page, key, () => page.keyboard.type(SENTENCE));
  await expectLine(page, lineWords.coming);
  await transport.release();
  await expect(documentEditor(page)).toContainText("Last line. Typed.");
  await expectLine(page, lineWords.there);
  await expect(documentEditor(page)).not.toBeFocused();
});

// SLOW(>=2s): the document's connection closes while the mouse is down.
test("a sentence typed on after the document went with the mouse down in it changes nothing", async ({
  page,
}) => {
  const { key, transport } = await openWithCaret(page);
  await documentEditor(page).getByText("Last line. Typed.").hover();
  await page.mouse.down();
  await loseTheEditor(page, transport);
  await page.mouse.up();
  await changesNothing(page, key, () => page.keyboard.type(SENTENCE));
  await expectLine(page, lineWords.coming);
});

const TABLE = [
  "# Notes\n\nThe first line of the notes.\n",
  "| Name | Count | Note |\n| - | - | - |\n| old | 5 | ok |",
  "|  |  |  |\n".repeat(40),
  "The last line.\n",
].join("\n");
const PLAIN_CELLS = ["12", ""];
const CELL_WITH_A_BLANK = "3 400";
const ROW_OF_CELLS = ["12", "1 200", CELL_WITH_A_BLANK, "x", "", "7 x"];
const TABS = 60;

async function fillIn(page: Page, ...cells: readonly string[]): Promise<void> {
  for (const cell of cells) {
    await page.keyboard.type(cell);
    await nextFrames(page);
    await page.keyboard.press("Tab");
    await nextFrames(page);
  }
}

for (const { lose, name, words } of [
  { lose: loseTheEditor, name: "is gone", words: lineWords.coming },
  { lose: rebuildTheEditor, name: "was built again", words: undefined },
  { lose: admitReadOnly, name: "turned read-only", words: lineWords.closed },
]) {
  // SLOW(>=2s): sixty cells are filled in, and the page draws what each one did.
  test(`a person who fills in the table of a document that ${name}, with Tab between the cells, sends no approval`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 800, width: 1280 });
    const { artifactId, key, transport } = await openWithCaret(page, TABLE, "old");
    await createNamedVersion(artifactId, "As typed");
    await requestApproval(artifactId, { summary: "Read it." });
    const approve = page.getByRole("button", { exact: true, name: "Approve" });
    await expect(approve.first()).toBeVisible();
    await expect(documentEditor(page)).toBeFocused();
    await lose(page, transport);
    if (words === undefined) await expect(documentEditor(page)).toBeFocused();

    let approved = false;
    page.on("request", (request) => {
      if (request.method() === "POST" && /\/(?:answer|reviews)$/u.test(request.url())) {
        approved = true;
      }
    });
    await changesNothing(page, key, async () => {
      for (let tab = 0; tab < TABS && !approved; tab += 1) {
        const onApprove = await approve.evaluateAll((buttons) =>
          buttons.some((button) => button === document.activeElement)
        );
        await fillIn(page, onApprove ? CELL_WITH_A_BLANK : (PLAIN_CELLS[tab % 2] ?? ""));
      }
      if (approved) return;
      await fillIn(page, ...ROW_OF_CELLS);
      if (words === undefined) await page.keyboard.type(WORDS);
      else await typesAWordThatStandsNowhere(page, artifactId);
    });
    expect((await getArtifact(artifactId)).approval?.state).toBe("awaiting");
    if (words !== undefined) {
      await expectLine(page, words);
      return;
    }
    await expect(heldLine(page)).toHaveCount(0);
    await expect
      .poll(async () => (await getArtifactText(artifactId)).markdown)
      .toContain(WORDS.trimStart());
  });
}

for (const { leave, name } of [
  {
    leave: clickBesideTheDocument,
    name: "a click beside the document",
  },
  {
    leave: async (page: Page) => {
      await page.keyboard.press("Control+m");
      await page.keyboard.press("Tab");
    },
    name: "Control+M and then Tab",
  },
]) {
  // SLOW(>=2s): three rows of cells are filled in, and the page draws what each cell did.
  test(`a person who fills in a table while somebody else closes the issue changes nothing, and the page's keys act after ${name}`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 800, width: 1280 });
    const { artifactId, key } = await openWithCaret(page, TABLE, "old");
    await createNamedVersion(artifactId, "As typed");
    await requestApproval(artifactId, { summary: "Read it." });
    await expect(page.getByRole("button", { exact: true, name: "Approve" }).first()).toBeVisible();
    const before = await issueValues(key);
    await fillIn(page, ...ROW_OF_CELLS);
    const closing = patchIssue(key, { status: "done" }, { login: "bob" });
    await fillIn(page, ...ROW_OF_CELLS);
    await closing;
    await expect(page.getByText("This issue is closed. Its document is read-only.")).toBeVisible();
    const approvalNow = async () => {
      const { approval } = await getArtifact(artifactId);
      return { carries_version: approval?.carries_version, state: approval?.state };
    };
    const approval = await approvalNow();
    expect(await issueValues(key)).toEqual({ ...before, status: "done" });

    await changesNothing(page, key, async () => {
      await fillIn(page, ...ROW_OF_CELLS);
      for (const pressed of ["Space", "Enter", "a", "c"]) await page.keyboard.press(pressed);
      await typesAWordThatStandsNowhere(page, artifactId);
    });
    expect(await approvalNow()).toEqual(approval);

    await leave(page);
    await page.keyboard.press("c");
    await expect(page.getByRole("dialog", { name: "Create issue" })).toBeVisible();
  });
}

for (const { line, lose, name, spec, words } of [
  {
    line: "Last line.",
    lose: loseTheEditor,
    name: "a paragraph of a document that is gone",
    spec: SPEC,
    words: lineWords.coming,
  },
  {
    line: "cell one",
    lose: loseTheEditor,
    name: "a table of a document that is gone",
    spec: "| A | B |\n| - | - |\n| cell one | cell two |\n",
    words: lineWords.coming,
  },
  {
    line: "Nested item",
    lose: admitReadOnly,
    name: "a nested list of a document that turned read-only",
    spec: "- First item\n  - Nested item\n",
    words: lineWords.closed,
  },
]) {
  // SLOW(>=2s): the document's connection ends, and the issue's priority is written after.
  test(`in ${name} Tab is typing, and Control+M and then Tab lets the page's keys act again`, async ({
    page,
  }) => {
    const { key, transport } = await openWithCaret(page, spec, line);
    await lose(page, transport);
    await changesNothing(page, key, async () => {
      await page.keyboard.press("Tab");
      await page.keyboard.press("Shift+Tab");
      await page.keyboard.type(SENTENCE);
    });
    await expectLine(page, words);
    await page.keyboard.press("Control+m");
    await page.keyboard.press("Tab");
    await expect(heldLine(page)).toHaveCount(0);
    await page.keyboard.press("1");
    await expect.poll(() => issueValues(key)).toMatchObject({ priority: 1 });
  });
}

// SLOW(>=2s): the document's connection closes, and a new one opens while the person types.
test("a person who clicks into another field while the document is gone writes there before, while and after it comes back", async ({
  page,
}) => {
  const { transport } = await openWithCaret(page);
  await loseTheEditor(page, transport);
  await page.getByTestId("issue-header").getByRole("button", { name: "Edit title" }).click();
  const title = page.getByLabel("Issue title");
  await expect(title).toBeFocused();
  await page.keyboard.press("End");
  await page.keyboard.type(" one");
  await transport.release();
  await page.keyboard.type(" two");
  await expect(documentEditor(page)).toContainText("Last line. Typed.");
  await expect(connectedDot(page)).toHaveText("connected");
  await page.keyboard.type(" three");
  await expect(title).toBeFocused();
  await expect(title).toHaveValue(`${TITLE} one two three`);
});

// SLOW(>=2s): the document's connection closes, and a new one opens after the person tabs on.
test("a person who presses Control+M and Tab while the document is gone keeps the focus where it went, and the page's keys act", async ({
  page,
}) => {
  const { key, transport } = await openWithCaret(page);
  await loseTheEditor(page, transport);
  await page.keyboard.press("2");
  await expectLine(page, lineWords.coming);
  await page.keyboard.press("Control+m");
  await page.keyboard.press("Tab");
  await expect(heldLine(page)).toHaveCount(0);
  const focused = await page.evaluateHandle(() => document.activeElement);
  expect(await focused.evaluate((element) => element === document.body)).toBe(false);
  await transport.release();
  await expect(documentEditor(page)).toContainText("Last line. Typed.");
  await expect(connectedDot(page)).toHaveText("connected");
  expect(await focused.evaluate((element) => document.activeElement === element)).toBe(true);
  await page.keyboard.press("1");
  await expect.poll(() => issueValues(key)).toMatchObject({ priority: 1 });
});

for (const { lose, name } of [
  { lose: loseTheEditor, name: "is gone" },
  { lose: admitReadOnly, name: "turned read-only" },
]) {
  // SLOW(>=2s): the document's connection ends, and one row opens a new one.
  test(`a click where the text stands ends nothing while the document ${name}, and one beside it lets the page's keys act`, async ({
    page,
  }) => {
    const { key, transport } = await openWithCaret(page);
    const line = documentEditor(page).getByText("Last line. Typed.");
    const stood = await line.boundingBox();
    await lose(page, transport);
    const stands = (await line.count()) === 0 ? stood : await line.boundingBox();
    if (stands === null) throw new Error("the text has no box on the page");
    await page.mouse.click(stands.x + 10, stands.y + stands.height / 2);
    await changesNothing(page, key, async () => {
      for (const pressed of ["s", "d", "2"]) await page.keyboard.press(pressed);
    });

    await clickBesideTheDocument(page);
    await page.keyboard.press("2");
    await expect.poll(() => issueValues(key)).toMatchObject({ priority: 2 });
  });
}

// SLOW(>=2s): the document's connection closes and the page builds its editor again.
test("a person who rests for an hour after the document was built again types over what was selected", async ({
  page,
}) => {
  await page.clock.install();
  const { artifactId, key, transport } = await openWithCaret(page);
  await selectEditorQuote(page, "Typed.");
  await rebuildTheEditor(page, transport);
  await expect(documentEditor(page)).toBeFocused();
  await page.clock.fastForward("01:00:00");
  await changesNothing(page, key, () => page.keyboard.type("Replaced"));
  await expect
    .poll(async () => (await getArtifactText(artifactId)).markdown)
    .toContain("Last line. Replaced\n");
});

const LONG_BLOCKS = 200;

function longSpec(cursorAt: number): string {
  const lines = Array.from({ length: LONG_BLOCKS }, (_, index) =>
    index === cursorAt ? "Last line." : `Line ${index} of the plan.`
  );
  return `${lines.join("\n\n")}\n`;
}

// SLOW(>=2s): a document of 200 blocks is drawn twice.
test("the cursor is back, and in view, in a long document before the page has drawn it to its end", async ({
  page,
}) => {
  const { artifactId, transport } = await openWithCaret(page, longSpec(30));
  await loseTheEditor(page, transport);
  const drawn = await page.evaluateHandle(() => {
    const atTheReturn = { blocks: 0 };
    const focused = ({ target }: FocusEvent) => {
      if (!(target instanceof HTMLElement) || !target.isContentEditable) return;
      atTheReturn.blocks = target.childElementCount;
      window.removeEventListener("focusin", focused, true);
    };
    window.addEventListener("focusin", focused, true);
    return atTheReturn;
  });
  await transport.release();
  await expect(documentEditor(page)).toBeFocused();
  const blocks = await drawn.evaluate((atTheReturn) => atTheReturn.blocks);
  expect(blocks, "blocks drawn as the cursor came back").toBeGreaterThan(0);
  expect(blocks, "blocks drawn as the cursor came back").toBeLessThan(LONG_BLOCKS);
  await expect(documentEditor(page)).toContainText(`Line ${LONG_BLOCKS - 1} of the plan.`);
  await expect(documentEditor(page).getByText("Last line. Typed.")).toBeInViewport();
  await typesOnInTheText(page, artifactId, "Last line. Typed.");
});

// SLOW(>=2s): a document of 200 blocks is drawn twice.
test("a document that was opened by the link of a block stays at the cursor that is back", async ({
  page,
}) => {
  const { artifactId, key, transport } = await openWithCaret(page, longSpec(2));
  const linked = documentEditor(page).getByText("Line 150 of the plan.");
  const id = await blockId(artifactId, "Line 150 of the plan.");
  await page.goto(`/issues/${key}/spec#b-${id}`);
  await expect(linked).toBeInViewport();
  const line = documentEditor(page).getByText("Last line. Typed.");
  await line.click();
  await page.keyboard.press("End");
  await loseTheEditor(page, transport);
  await transport.release();
  await expect(documentEditor(page)).toBeFocused();
  await expect(page.locator('article[aria-label="Document"]')).toHaveAttribute(
    "data-document-drawn",
    "true"
  );
  await nextFrames(page);
  await expect(line).toBeInViewport();
  await expect(linked).not.toBeInViewport();
  await typesOnInTheText(page, artifactId, "Last line. Typed.");
});

// SLOW(>=2s): the document's connection closes, and the issue's priority is written after.
test("the page's keys act while a document in which nobody has the cursor is gone", async ({
  page,
}) => {
  const { key, transport } = await openWithCaret(page);
  await clickBesideTheDocument(page);
  await loseTheEditor(page, transport);
  await page.keyboard.press("2");
  await expect.poll(() => issueValues(key)).toMatchObject({ priority: 2 });
});

async function openPictureReadOnly(page: Page): Promise<Opened & { readonly large: Locator }> {
  await createProject({ key: "PICS", name: "Pictures" });
  const { key: holder } = await createIssue({ project: "PICS", title: "The picture's issue" });
  await uploadIssueFile(holder, {
    bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
    contentType: "image/png",
    name: "plan.png",
  });
  const opened = await openWithCaret(
    page,
    `Last line.\n\n![Plan](dispatch://${holder}/artifact/plan-png@v1)\n`
  );
  await admitReadOnly(page, opened.transport);
  await documentEditor(page).getByRole("img", { name: "Plan" }).click();
  const large = page.getByRole("dialog", { name: "Plan" });
  await expect(large).toBeVisible();
  return { ...opened, large };
}

async function takeTextAgain(
  page: Page,
  transport: DocumentTransport,
  reading?: PageReading
): Promise<void> {
  await sql(`delete from server_processes where instance = '${olderProcess}'`);
  await transport.sever();
  await expect(documentEditor(page, reading)).toHaveAttribute("contenteditable", "true");
}

// SLOW(>=2s): a picture is uploaded, and the document's connection ends while the person types.
test("a picture that a person opens from a document that turned read-only closes with Escape or a click, and the hold goes on after it", async ({
  page,
}) => {
  const { artifactId, key, large } = await openPictureReadOnly(page);
  const before = await issueValues(key);
  await page.keyboard.press("2");
  await page.keyboard.press("Escape");
  await expect(large).toHaveCount(0);
  await changesNothing(page, key, () => page.keyboard.press("2"));
  await documentEditor(page).getByRole("img", { name: "Plan" }).click();
  await large.click({ position: { x: 4, y: 4 } });
  await expect(large).toHaveCount(0);
  await changesNothing(page, key, async () => {
    await page.keyboard.press("2");
    await typesAWordThatStandsNowhere(page, artifactId);
  });
  expect(await issueValues(key), "a digit over the open picture").toEqual(before);
  await expectLine(page, lineWords.closed);
});

// SLOW(>=2s): a picture is uploaded, and the document's connection ends twice.
test("the cursor is back once the person has closed the picture over a document that takes text again", async ({
  page,
}) => {
  const { artifactId, large, transport } = await openPictureReadOnly(page);
  await takeTextAgain(page, transport, { behindDialog: true });
  await expect(connectedDot(page, { behindDialog: true })).toHaveText("connected");
  await page.keyboard.press("Escape");
  await expect(large).toHaveCount(0);
  await typesOnInTheText(page, artifactId, "Last line. Typed.");
});

async function openCommentedReadOnly(page: Page): Promise<Opened> {
  const opened = await openWithCaret(page);
  await createComment(opened.key, {
    anchor: { artifact: "spec", quote: "First line." },
    body: "Is this the first?",
  });
  await admitReadOnly(page, opened.transport);
  const highlight = documentEditor(page)
    .locator("span[data-id]", { hasText: "First line." })
    .first();
  await expect(highlight).toBeVisible();
  await highlight.click();
  return opened;
}

// SLOW(>=2s): a comment stands beside the text, and the document's connection ends.
test("the comments sheet that a highlight opens on a narrow screen closes with Escape, and the hold goes on after it", async ({
  page,
}) => {
  await page.setViewportSize({ height: 800, width: 900 });
  const { key } = await openCommentedReadOnly(page);
  const sheet = page.getByRole("dialog", { name: "Review panel" });
  await expect(sheet.getByRole("textbox", { name: "Reply" })).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(sheet.getByRole("button", { name: "Is this the first?" })).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(sheet).toHaveCount(0);
  await changesNothing(page, key, () => page.keyboard.press("2"));
  await expectLine(page, lineWords.closed);
});

// SLOW(>=2s): a comment stands beside the text, and the document's connection ends twice.
test("a document that takes text again leaves the cursor in the reply box of the open comments sheet, and has it back once that has closed", async ({
  page,
}) => {
  await page.setViewportSize({ height: 800, width: 900 });
  const { artifactId, transport } = await openCommentedReadOnly(page);
  const sheet = page.getByRole("dialog", { name: "Review panel" });
  const reply = sheet.getByRole("textbox", { name: "Reply" });
  await expect(reply).toBeFocused();
  await page.keyboard.type("It ");
  await takeTextAgain(page, transport, { behindDialog: true });
  await nextFrames(page);
  await page.keyboard.type("is.");
  await expect(reply).toHaveValue("It is.");
  expect((await getArtifactText(artifactId)).markdown).not.toContain("is.");

  await reply.fill("");
  await page.keyboard.press("Escape");
  await page.keyboard.press("Escape");
  await expect(sheet).toHaveCount(0);
  await typesOnInTheText(page, artifactId, "Last line. Typed.");
});

// SLOW(>=2s): the document's connection closes while the server's answer to a status change is out.
test("Enter on a button of a dialog that opens by itself while the document is gone closes it, and the hold goes on after it", async ({
  page,
}) => {
  const answered = Promise.withResolvers<void>();
  await page.route(/\/api\/v\d+\/issues\/[^/]+\/status-change$/u, async (route) => {
    await answered.promise;
    await route.continue();
  });
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: SPEC, title: TITLE });
  await createIssue({ parent: issue.key, project: "CORE", title: "Work below it" });
  const { artifactId, key, transport } = await openIssueWithCaret(page, issue);
  await page.getByRole("button", { exact: true, name: "Close issue" }).click();
  await typeInTheText(page, artifactId, "Last line. Typed.");
  await loseTheEditor(page, transport);
  answered.resolve();
  const dialog = page.getByRole("dialog", { name: `Move ${key} to` });
  await expect(dialog.getByRole("button", { name: "Keep as it is" })).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(dialog).toHaveCount(0);
  await changesNothing(page, key, () => page.keyboard.press("2"));
  await expectLine(page, lineWords.coming);
});

async function expectKeysAct(page: Page, key: string): Promise<void> {
  await expect(page).toHaveURL(new RegExp(`/issues/${key}(?:[/?#]|$)`, "u"));
  await expect(page.getByRole("textbox", { name: "Document editor" })).toContainText("Last line.");
  await page.keyboard.press("1");
  await expect.poll(() => issueValues(key)).toMatchObject({ priority: 1 });
  await page.keyboard.press("s");
  await expect(listTrigger(page.getByTestId("issue-header"), "Status")).toBeFocused();
}

for (const { how, place } of [
  { how: "at once", place: "" },
  { how: "after a read", place: "/spec#b-none@v1" },
]) {
  // SLOW(>=2s): two issue pages load, each with its document.
  test(`a person who leaves the document by the link at the cursor, which opens ${how}, finds the next page's keys free`, async ({
    page,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const other = await createIssue({ project: "CORE", spec: SPEC, title: "The other issue" });
    const issue = await createIssue({
      project: "CORE",
      spec: `See [the other](dispatch://${other.key}${place}) here.\n`,
      title: TITLE,
    });
    const read = Promise.withResolvers<void>();
    await page.route(`**/api/v1/issues/${other.key}/summary`, async (route) => {
      await read.promise;
      await route.continue();
    });
    await openSpec(page, issue.key, "here.");
    await placeCaret(page, "after", "the oth");
    await page.keyboard.press("ArrowRight");
    await page.keyboard.press("Alt+Enter");
    await nextFrames(page);
    if (place !== "") expect(new URL(page.url()).pathname).toContain(issue.key);
    read.resolve();
    await expectKeysAct(page, other.key);
  });
}

// SLOW(>=2s): two issue pages load, each with its document.
test("a person who picks another issue by Ctrl+K from the text finds its keys free", async ({
  page,
}) => {
  await openWithCaret(page);
  const other = await createIssue({
    project: "CORE",
    spec: "Where the person goes.\n",
    title: "Another place",
  });
  await page.keyboard.press("ControlOrMeta+k");
  const search = page.getByRole("combobox", { name: "Search" });
  await expect(search).toBeFocused();
  await search.fill(other.key);
  await expect(
    page.getByRole("dialog", { name: "Search" }).getByRole("option").first()
  ).toHaveAttribute("id", `search-option-issue-${other.key}`);
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(new RegExp(`/issues/${other.key}(?:/|$)`, "u"));
  await page.keyboard.press("c");
  await expect(page.getByRole("dialog", { name: "Create issue" })).toBeVisible();
});

// SLOW(>=2s): the outline page opens, and the document's connection closes.
test("a person who writes in the reply box beside a document goes on there while it is gone", async ({
  browser,
}) => {
  await phase(browser, openRowSpec, async (page, seeded) => {
    const transport = await typeInTheRow(page, seeded);
    const field = composerField(page);
    await field.click();
    await page.keyboard.type("A reply");
    await switchTheSchema(transport);
    await page.keyboard.type(" that goes on, 2 lines.");
    await expect(field).toBeFocused();
    await expect(field).toHaveValue("A reply that goes on, 2 lines.");
    await expect(heldLine(page)).toHaveCount(0);
  });
});

declare global {
  interface Window {
    __dispatchChunkFailed?: () => void;
    __keysHeard?: { readonly hearer: number; readonly key?: string }[];
    __keysPressed?: KeyboardEvent[];
  }
}

const MODIFIERS = ["Alt", "Control", "Meta", "Shift"];

// SLOW(>=2s): the document's connection closes before the keys are pressed.
test("a held key reaches the page's first listener alone, and the browser keeps its own shortcuts", async ({
  page,
}) => {
  await page.addInitScript(() => {
    window.__keysHeard = [];
    window.__keysPressed = [];
    const add = EventTarget.prototype.addEventListener;
    const remove = EventTarget.prototype.removeEventListener;
    add.call(
      window,
      "keydown",
      (event) => window.__keysPressed?.push(event as KeyboardEvent),
      true
    );
    const wrappers = new WeakMap<object, Map<string, EventListener>>();
    const nameOf = (type: string, options: unknown) => {
      const capture =
        typeof options === "object" && options !== null
          ? (options as AddEventListenerOptions).capture === true
          : options === true;
      return `${type} ${capture}`;
    };
    let registered = 0;
    EventTarget.prototype.addEventListener = function (type, listener, options) {
      if (listener === null || !/^(?:key|beforeinput$|paste$)/u.test(type)) {
        add.call(this, type, listener, options);
        return;
      }
      const byName = wrappers.get(listener) ?? new Map<string, EventListener>();
      wrappers.set(listener, byName);
      const name = nameOf(type, options);
      const hearer = registered;
      registered += 1;
      const wrapper =
        byName.get(name) ??
        function (this: EventTarget, event: Event) {
          window.__keysHeard?.push({
            hearer,
            ...(event instanceof KeyboardEvent ? { key: event.key } : {}),
          });
          if (typeof listener === "function") listener.call(this, event);
          else listener.handleEvent(event);
        };
      byName.set(name, wrapper);
      add.call(this, type, wrapper, options);
    };
    EventTarget.prototype.removeEventListener = function (type, listener, options) {
      const wrapper =
        listener === null ? undefined : wrappers.get(listener)?.get(nameOf(type, options));
      remove.call(this, type, wrapper ?? listener, options);
    };
  });
  const { transport } = await openWithCaret(page);
  expect(
    await page.evaluate(() => new Set(window.__keysHeard?.map(({ hearer }) => hearer)).size),
    "the page's listeners that hear the keys typed into the text"
  ).toBeGreaterThan(3);

  await loseTheEditor(page, transport);
  await page.evaluate(() => {
    window.__keysHeard = [];
    window.__keysPressed = [];
  });
  const kept = ["Control+r", "Control+f", "Control+c", "Control+Shift+t", "Meta+l", "F5"];
  const stopped = [
    ...["a", "u", "Shift+A", "Escape", "Space", "Enter", "ArrowDown", "PageDown", "Alt+Enter"],
    ...["Control+k", "Control+z", "Control+b", "Control+Enter", "Control+Backspace"],
    ...["Control+ArrowLeft", "Alt+ArrowLeft", "Meta+ArrowLeft"],
  ];
  for (const key of [...kept, ...stopped]) await page.keyboard.press(key);
  const { heard, pressed } = await page.evaluate((modifiers) => {
    const held = (key = "") => !modifiers.includes(key);
    return {
      heard: (window.__keysHeard ?? []).filter(({ key }) => held(key)),
      pressed: (window.__keysPressed ?? [])
        .filter(({ key }) => held(key))
        .map(({ defaultPrevented }) => defaultPrevented),
    };
  }, MODIFIERS);
  expect(Object.fromEntries([...kept, ...stopped].map((key, at) => [key, pressed[at]]))).toEqual({
    ...Object.fromEntries(kept.map((key) => [key, false])),
    ...Object.fromEntries(stopped.map((key) => [key, true])),
  });
  expect(
    [...new Set(heard.map(({ hearer }) => hearer))].sort(),
    "the guard's keydown and keyup listeners, which the page registers first, hear a held key alone"
  ).toEqual([0, 1]);
});

const WORDS = " says 2 apple pies";

function wayOutLine(page: Page): Locator {
  return page.getByText("To leave the text, press Control+M, then Tab.", { exact: true });
}

// SLOW(>=2s): a table is filled in to its end and past it, and the page draws what each key did.
test("numbers with Tab between them past a table's last cell, and a sentence, go into the table, and Control+M and then Tab leads out", async ({
  page,
}) => {
  const { artifactId, key } = await openWithCaret(
    page,
    "| Count | Sum |\n| - | - |\n| old | 5 |\n",
    "old"
  );
  await changesNothing(page, key, async () => {
    await fillIn(page, "", "12");
    await expect(wayOutLine(page)).toBeVisible();
    await fillIn(page, "3 400", "2");
    await page.keyboard.type(WORDS);
  });
  await expect
    .poll(async () => (await getArtifactText(artifactId)).markdown)
    .toMatch(/\| old Typed\. +\| 123 4002 says 2 apple pies +\|/u);
  await page.keyboard.press("Control+m");
  await page.keyboard.press("Tab");
  await expect(documentEditor(page)).not.toBeFocused();
  await expect(wayOutLine(page)).toHaveCount(0);
});

// SLOW(>=2s): seven places of one document take a Tab and words, and the server stores them.
test("Tab or Shift+Tab that can move no item and no cell stays in the text, wherever the cursor is", async ({
  page,
}) => {
  const places = [
    ["Tab", "A heading", "# A heading"],
    ["Shift+Tab", "A paragraph", "A paragraph"],
    ["Tab", "A quote", "> A quote"],
    ["Tab", "some code", "```\nsome code\n```"],
    ["Tab", "First item", "- First item\n- Second item"],
    ["Shift+Tab", "Top left", "| Top left | B |\n| - | - |\n| one | two |"],
    ["Tab", "two", ""],
  ] as const;
  const spec = `${places.map(([, , block]) => block).join("\n\n")}\nLast line.\n`;
  const { artifactId, key } = await openWithCaret(page, spec);
  await changesNothing(page, key, async () => {
    for (const [pressed, line] of places) {
      await placeCaret(page, "after", line);
      await page.keyboard.press(pressed);
      await expect(wayOutLine(page)).toBeVisible();
      await page.keyboard.type(WORDS);
    }
  });
  await expect
    .poll(async () => {
      const { markdown } = await getArtifactText(artifactId);
      return places.map(([, line]) => line).filter((line) => !markdown.includes(`${line}${WORDS}`));
    }, "the places whose words are not stored")
    .toEqual([]);
});

// SLOW(>=2s): the outline page opens with a request for approval, and a row's editor.
test("Tab and Shift+Tab stay in a row of an issue's page, and Control+M and then Shift+Tab goes to the row", async ({
  browser,
}) => {
  await phase(browser, openRowSpec, async (page, seeded) => {
    await typeInTheRow(page, seeded);
    await changesNothing(page, seeded.key, async () => {
      for (const pressed of ["Tab", "Shift+Tab"]) {
        await page.keyboard.press(pressed);
        await expect(wayOutLine(page)).toBeVisible();
        await page.keyboard.type(WORDS);
      }
    });
    await expect
      .poll(async () => (await getArtifactText(seeded.artifactId)).markdown)
      .toContain(`Last line. Typed.${WORDS}${WORDS}`);
    await page.keyboard.press("Control+m");
    await page.keyboard.press("Shift+Tab");
    const row = nodeRow(page, blockNode(seeded.slug, "note")).first();
    await expect(row).toBeFocused();
    await expect(row.locator('[contenteditable="true"]')).toHaveCount(0);
  });
});

test("Tab stays in a priority's description, and Control+M and then Tab leads out", async ({
  page,
}) => {
  const { id } = await createPriority({
    description: "Some words.\n",
    owner: "alice",
    title: "Tab stays",
  });
  await page.goto(`/priorities/${id}`);
  const description = page.getByRole("textbox", { exact: true, name: "Description" });
  await expect(description).toContainText("Some words.");
  await placeCaretIn(description, "after", "Some words.");
  await page.keyboard.press("Tab");
  await expect(wayOutLine(page)).toBeVisible();
  await page.keyboard.type(WORDS);
  await expect(description).toBeFocused();
  await page.keyboard.press("Control+m");
  await page.keyboard.press("Tab");
  await expect(description).not.toBeFocused();
  await expect
    .poll(async () => (await listPriorities()).find((row) => row.id === id)?.description)
    .toContain(`Some words.${WORDS}`);
});

test("Tab moves on from the text of a document that is only read, and shows no line", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({ project: "CORE", spec: SPEC, title: TITLE });
  await patchIssue(key, { status: "done" });
  await openSpec(page, key, "Last line.");
  await expect(page.getByText("This issue is closed. Its document is read-only.")).toBeVisible();
  await documentEditor(page).getByText("Last line.").click();
  await page.keyboard.press("Tab");
  expect(await page.evaluate(() => document.activeElement === document.body)).toBe(false);
  await expect(documentEditor(page)).not.toBeFocused();
  await expect(wayOutLine(page)).toHaveCount(0);
});

async function replyAtOnce(page: Page, thread: string): Promise<Locator> {
  await page.goto("/");
  await selectRow(page, thread);
  const box = inboxPane(page)
    .locator("[data-held-foot]")
    .getByRole("textbox", { exact: true, name: "Reply" });
  await box.click();
  await page.keyboard.type("It is ");
  return box;
}

test("TH case as it was, the read held", async ({
  browser,
}) => {
  const seeded = await seedAThreadBetweenQuestions();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.route(/\/api\/v\d+\/comments\/[^/?]+(?:\?.*)?$/u, async (route) => {
      if (route.request().method() === "GET") await new Promise((done) => setTimeout(done, 3_000));
      await route.fallback();
    });
    const transport = await documentTransport(page);
    const box = await replyAtOnce(page, seeded.thread);
    const sent = await holdFirstRequest(page, /\/api\/v1\/artifacts\/[^/]+\/comments$/u, {
      method: "POST",
    });
    await page.keyboard.press("Control+Enter");
    const route = await sent.held;
    transport.hold();
    await switchTheSchema(transport);
    await expect(inboxPane(page).locator("[data-dispatch-thread-anchor]")).toHaveCount(0);
    await route.fulfill(REFUSED_WRITE);
    await expect(box).toHaveValue(/^It is ?$/u);
    await expect(box).toBeEditable();
    await expect(box).toBeFocused();
    await page.keyboard.type(DISMISSES_AND_DECLINES);
    await expect(box).toHaveValue(new RegExp(`^It is ?${DISMISSES_AND_DECLINES}$`, "u"));
    await expect(heldLine(page)).toHaveCount(0);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seeded.thread);
    await expectUntouched(seeded.asks, seeded.root);
  } finally {
    await alice.close();
  }
});

test("TH case repaired, the read held", async ({
  browser,
}) => {
  const seeded = await seedAThreadBetweenQuestions();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.route(/\/api\/v\d+\/comments\/[^/?]+(?:\?.*)?$/u, async (route) => {
      if (route.request().method() === "GET") await new Promise((done) => setTimeout(done, 3_000));
      await route.fallback();
    });
    const transport = await documentTransport(page);
    const box = await replyInThePane(page, seeded.thread);
    const sent = await holdFirstRequest(page, /\/api\/v1\/artifacts\/[^/]+\/comments$/u, {
      method: "POST",
    });
    await page.keyboard.press("Control+Enter");
    const route = await sent.held;
    transport.hold();
    await switchTheSchema(transport);
    await expect(inboxPane(page).locator("[data-dispatch-thread-anchor]")).toHaveCount(0);
    await route.fulfill(REFUSED_WRITE);
    await expect(box).toHaveValue(/^It is ?$/u);
    await expect(box).toBeEditable();
    await expect(box).toBeFocused();
    await page.keyboard.type(DISMISSES_AND_DECLINES);
    await expect(box).toHaveValue(new RegExp(`^It is ?${DISMISSES_AND_DECLINES}$`, "u"));
    await expect(heldLine(page)).toHaveCount(0);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seeded.thread);
    await expectUntouched(seeded.asks, seeded.root);
  } finally {
    await alice.close();
  }
});

for (const loaded of [false]) {
  test.describe(loaded ? "TH loaded" : "TH dump", () => {
    const burners: { kill: () => void }[] = [];
    if (loaded) {
      test.beforeAll(() => {
        for (let n = 0; n < 3; n++) burners.push(spawn("sh", ["-c", "while :; do :; done"]));
      });
      test.afterAll(() => {
        for (const burner of burners) burner.kill();
      });
    }
    for (let n = 0; n < 1; n++) {
      test(`TH case ${n}`, async ({ browser }) => {
        const began = Date.now();
        const trail: string[] = [];
        const step = (name: string) => trail.push(`${name}@${Date.now() - began}`);
        const say = (kind: string, rest: unknown) =>
          console.log(`THLOG ${kind} ${loaded ? "loaded" : "calm"} ${n} ${JSON.stringify(rest)}`);
        let page: Page | undefined;
        const dump = async (why: string) => {
          say("STALL", { why, trail });
          if (page === undefined) return;
          const seen = await Promise.race([
            page.evaluate(() => {
              const name = (node: Element | null) =>
                node === null ? "none" : `${node.tagName}[${node.getAttribute("aria-label") ?? ""}] ${[...node.attributes].filter((a) => a.name.startsWith("data-")).map((a) => a.name).join(",")}`;
              const text = (node: Element) => (node.textContent ?? "").slice(0, 400);
              return {
                active: name(document.activeElement),
                boxes: [...document.querySelectorAll("textarea")].map((box) => ({
                  disabled: box.disabled, foot: box.closest("[data-held-foot]") !== null, name: name(box),
                  readOnly: box.readOnly, ariaDisabled: box.getAttribute("aria-disabled"), value: box.value,
                })),
                buttons: [...document.querySelectorAll("[data-held-foot] button")].map((b) => ({
                  text: text(b), disabled: (b as HTMLButtonElement).disabled, aria: b.getAttribute("aria-disabled"), described: b.getAttribute("title"),
                })),
                events: (window as unknown as { th: unknown[] }).th,
                foot: [...document.querySelectorAll("[data-held-foot]")].map(text),
                held: [...document.querySelectorAll("[data-held-keys]")].map(text),
                live: [...document.querySelectorAll('[role="status"],[role="alert"]')].map(text).filter((t) => t !== ""),
                now: Math.round(performance.now()),
                url: location.href,
              };
            }),
            new Promise((done) => setTimeout(() => done("the page does not answer"), 5_000)),
          ]).catch((error: unknown) => String(error));
          say("PAGE", seen);
        };
        const watchdog = setTimeout(() => void dump("the whole case"), 45_000);
        try {
          const seeded = await seedAThreadBetweenQuestions();
          step("seeded");
          const alice = await asUser(browser, "alice");
          try {
            page = await alice.newPage();
            page.on("request", (request) => {
              if (request.method() !== "GET") step(`> ${request.method()} ${new URL(request.url()).pathname}`);
            });
            page.on("requestfailed", (request) => step(`x ${request.method()} ${new URL(request.url()).pathname} ${request.failure()?.errorText}`));
            page.on("response", (response) => {
              const path = new URL(response.url()).pathname;
              if (response.request().method() !== "GET" || response.status() >= 400) step(`< ${response.status()} ${path}`);
            });
            page.on("framenavigated", () => step("navigated"));
            page.on("pageerror", (error) => step(`pageerror ${error.message.slice(0, 200)}`));
            await page.addInitScript(() => {
              const kept: unknown[] = [];
              (window as unknown as { th: unknown[] }).th = kept;
              const name = (node: EventTarget | null) =>
                node instanceof Element ? `${node.tagName}[${node.getAttribute("aria-label") ?? ""}]` : String(node);
              for (const type of ["keydown", "beforeinput", "submit", "focusin", "focusout", "pointerdown"]) {
                addEventListener(type, (event) => {
                  const entry: unknown[] = [Math.round(performance.now()), type, (event as KeyboardEvent).key ?? "", (event as KeyboardEvent).ctrlKey ?? "", name(event.target)];
                  kept.push(entry);
                  setTimeout(() => entry.push(event.defaultPrevented ? "prevented" : "free"), 0);
                }, true);
              }
            });
            await page.setViewportSize({ height: 900, width: 1440 });
        await page.route(/\/api\/v\d+\/comments\/[^/?]+(?:\?.*)?$/u, async (route) => {
      if (route.request().method() === "GET") await new Promise((done) => setTimeout(done, 3_000));
      await route.fallback();
    });
            const transport = await documentTransport(page);
            step("transport");
            const box = await replyAtOnce(page, seeded.thread);
            step(`typed ${JSON.stringify(await box.inputValue())}`);
            const sent = await holdFirstRequest(page, /\/api\/v1\/artifacts\/[^/]+\/comments$/u, { method: "POST" });
            step("route set");
            await page.keyboard.press("Control+Enter");
            step("pressed");
            const late = Symbol("late");
            const first = await Promise.race([
              sent.held,
              new Promise<typeof late>((done) => setTimeout(() => done(late), 12_000)),
            ]);
            if (first === late) {
              await dump("the reply was not sent");
              await page.keyboard.press("Control+Enter");
              const second = await Promise.race([
                sent.held,
                new Promise<typeof late>((done) => setTimeout(() => done(late), 8_000)),
              ]);
              step(second === late ? "a second press sends nothing" : "a second press sends it");
              await dump("after the second press");
              throw new Error("THSTALL the reply was not sent");
            }
            const route = first as Route;
            step("held");
            transport.hold();
            await switchTheSchema(transport);
            step("schema switched");
            await expect(inboxPane(page).locator("[data-dispatch-thread-anchor]")).toHaveCount(0);
            step("anchor gone");
            await route.fulfill(REFUSED_WRITE);
            step("refused");
            await expect(box).toHaveValue(/^It is ?$/u);
            await expect(box).toBeEditable();
            await expect(box).toBeFocused();
            step("box back");
            await page.keyboard.type(DISMISSES_AND_DECLINES);
            await expect(box).toHaveValue(new RegExp(`^It is ?${DISMISSES_AND_DECLINES}$`, "u"));
            await expect(heldLine(page)).toHaveCount(0);
            await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seeded.thread);
            step("typed on");
            await expectUntouched(seeded.asks, seeded.root);
            step("untouched");
          } finally {
            await alice.close();
          }
          say("OK", trail);
        } catch (error) {
          say("FAIL", { error: String(error).slice(0, 600), trail });
          throw error;
        } finally {
          clearTimeout(watchdog);
        }
      });
    }
  });
}
