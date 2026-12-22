/** The head page through a rollback of lists in the four typed blocks and the roll forward after
 *  it: Dispatch B is a process of the previous release and A one of this build, both serving this
 *  build's page, and a row leaves one of them alone to serve. The head page's unsent rows stay in
 *  its own database, where the previous release's page never looks, and `dispatch-pending-edits`
 *  stays at version 1; the previous release refuses the head page's list once and the page keeps
 *  it with the hold's words; on the previous release alone the head page is writable and declines
 *  a list; that release's outside-schema answer keeps a page offline with no repair upload; and
 *  once a process of this build admits the page again it sends its pending rows with no reload.
 *
 *  @stack real two Dispatch processes over one Postgres, B the previous release's envoy-dispatch
 *  serving this build's dist (e2e/creation-hold-rollback-run.sh), each page's document sockets
 *  routed */
import { DOCUMENT_SCHEMA_CLOSE_CODE } from "@legion/contracts/dispatch-api-constants";

import { createIssue, createProject } from "./api";
import { builtSchemaVersion, installedVersion } from "./block-schema";
import { connectionStatus } from "./creation-hold-daemons";
import {
  DOES_NOT_TAKE,
  expectLine,
  markLoad,
  type OpenPage,
  openSpecOn,
  previousReleaseLive,
  previousReleaseServesThisPage,
  ROLL_KEPT_WORDS,
  ROLL_LINE,
  sameLoad,
  storedShapes,
} from "./creation-hold-pages";
import { refusalCloses, roomOverSocket } from "./document-checks";
import { connectedDot, documentEditor, placeCaret } from "./editor";
import { openKeptEditsFromInbox, storedRows } from "./kept-edits";
import { startProcess, stopProcess } from "./process-control";
import { readTree } from "./process-hooks";
import { sql } from "./psql";
import { type Browser, expect, type Page, test } from "./test";
import {
  listsIn,
  pageShapes,
  paragraphTexts,
  requireBlock,
  type Shape,
  shapesOfTree,
  textOf,
  widenedIn,
} from "./typed-block-trees";

const PROJECT = "ROLLBACK";

/** A document that never held widened content. */
const PLAIN_SPEC = [
  "Opening paragraph of the plain document.",
  ":::requirement{#r-plain}\nRequirement words of the plain document.\n:::",
  "Closing paragraph of the plain document.",
].join("\n\n");

/** A document that holds a list inside a requirement: widened content the previous release
 *  cannot read. */
const WIDENED_SPEC = [
  "Opening paragraph of the widened document.",
  ":::requirement{#r-wide}\nRequirement words of the widened document.\n\n- listed in the widened requirement\n:::",
  "Closing paragraph of the widened document.",
].join("\n\n");

/** The page's sentence for content this build of the page cannot show yet. */
const NEWER_CONTENT = "This document holds content this version of Dispatch cannot show yet.";

/** The page's offer to replace a document whose stored tree no build's schema holds. */
const REPAIR_OFFER = "Upload markdown to replace and repair this document.";

/** Stops Dispatch B, the previous release, and waits until it deregistered: this build's process
 *  then serves alone, and creation is allowed. */
async function thisBuildAlone(): Promise<void> {
  await stopProcess("b");
  await expect
    .poll(
      () =>
        sql(`select count(*) from server_processes where schema_version < ${builtSchemaVersion}`),
      { message: "the previous release's stopped process deregistered", timeout: 60_000 }
    )
    .toBe("0");
}

/** Rolls back: starts Dispatch B, the previous release, and stops A, this build. */
async function rollBack(): Promise<void> {
  await startProcess("b");
  await previousReleaseLive();
  await stopProcess("a");
}

/** Rolls forward: starts Dispatch A, this build, and stops B, the previous release. */
async function rollForward(): Promise<void> {
  await startProcess("a");
  await stopProcess("b");
}

/** Creates the project and an issue of `spec`, and answers its document's id and its key. */
async function seed(
  spec: string,
  title: string
): Promise<{ readonly id: string; readonly key: string }> {
  await createProject({ key: PROJECT, name: "Rollback" });
  const issue = await createIssue({ project: PROJECT, spec, title });
  return { id: issue.primary_artifact_id, key: issue.key };
}

/** The document `id` as Dispatch B's room holds it, read over a document socket of its own, as
 *  the previous release serves any socket. */
async function shapesOnB(browser: Browser, id: string): Promise<Shape[]> {
  const answer = await roomOverSocket(browser, "b", id, await installedVersion("b"));
  if (answer.state === null) {
    throw new Error(`Dispatch B answered no state of ${id}: ${JSON.stringify(answer.close)}`);
  }
  return shapesOfTree(readTree(answer.state).tree);
}

/** The rows of `page`'s origin in each database of unsent edits, `dispatch-pending-rows`, which
 *  this build's page writes, and `dispatch-pending-edits`, which the previous release's page
 *  reads, each by its document key, with the version each database is at (0 for one that does
 *  not exist). The previous release's page opens that database at version 1 and lists every row
 *  it holds. */
function unsentDatabases(
  page: Page
): Promise<Record<string, { readonly version: number; readonly keys: readonly string[] }>> {
  return page.evaluate(async () => {
    const read: Record<string, { version: number; keys: string[] }> = {};
    const known = await indexedDB.databases();
    for (const name of ["dispatch-pending-rows", "dispatch-pending-edits"]) {
      const version = known.find((database) => database.name === name)?.version ?? 0;
      read[name] = { keys: [], version };
      if (version === 0) continue;
      const open = indexedDB.open(name, version);
      const opened = Promise.withResolvers<IDBDatabase>();
      open.onsuccess = () => opened.resolve(open.result);
      open.onerror = () => opened.reject(open.error);
      const database = await opened.promise;
      try {
        if (!database.objectStoreNames.contains("edits")) continue;
        const all = database.transaction("edits", "readonly").objectStore("edits").getAllKeys();
        const done = Promise.withResolvers<IDBValidKey[]>();
        all.onsuccess = () => done.resolve(all.result);
        all.onerror = () => done.reject(all.error);
        read[name] = {
          keys: (await done.promise).map((key) => String((key as unknown[])[0])),
          version,
        };
      } finally {
        database.close();
      }
    }
    return read;
  });
}

/** A head page on this build alone, with a stored paragraph change and then, cut from its socket,
 *  an unsent list made in the requirement while creation was allowed; then the previous release
 *  alone serves. */
async function pendingListThenRollBack(browser: Browser): Promise<{
  readonly id: string;
  readonly open: OpenPage;
}> {
  await thisBuildAlone();
  const { id, key } = await seed(PLAIN_SPEC, "A list pending across the rollback");
  const open = await openSpecOn(browser, "a", key, "Closing paragraph of the plain document.");
  const { page, transport } = open;
  await placeCaret(page, "after", "Opening paragraph of the plain document.");
  await page.keyboard.type(" A stored paragraph change.");
  await expect
    .poll(async () => (await storedShapes(id)).map(textOf).join("\n"), { timeout: 30_000 })
    .toContain("A stored paragraph change.");
  transport.hold();
  await transport.sever();
  await placeCaret(page, "after", "Requirement words of the plain document.");
  await page.keyboard.press("Enter");
  await page.keyboard.type("- an unsent list made while creation was allowed");
  expect(
    listsIn(requireBlock(await pageShapes(page), "r-plain", "the editor")),
    "the page makes the list while creation is allowed"
  ).toEqual([
    {
      items: [{ checked: null, text: "an unsent list made while creation was allowed" }],
      list: "bullet_list",
    },
  ]);
  await expect
    .poll(async () => (await storedRows(page, id)).length, {
      message: "the browser keeps the unsent list's rows",
    })
    .toBeGreaterThan(0);
  await rollBack();
  return { id, open };
}

// SLOW(>=2s): a stop and a start of each process
test("the rollback leaves dispatch-pending-edits as the previous release's page reads it", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await previousReleaseServesThisPage();
  const { id, open } = await pendingListThenRollBack(browser);
  try {
    // The page wrote its rows before the rollback and is cut from its socket, so nothing sends or
    // changes them while the stores are read.
    const databases = await unsentDatabases(open.page);
    expect(
      databases["dispatch-pending-rows"]?.keys.filter((key) => key.includes(id)).length,
      "the head page keeps its rows in its own database"
    ).toBeGreaterThan(0);
    expect(
      databases["dispatch-pending-edits"]?.version,
      "dispatch-pending-edits stays at version 1, which the previous release's page opens"
    ).toBe(1);
    expect(
      databases["dispatch-pending-edits"]?.keys.filter((key) => key.includes(id)),
      "the database the previous release's page reads holds none of the head page's rows"
    ).toEqual([]);
  } finally {
    await open.context.close();
  }
});

// SLOW(>=2s): a stop and a start of each process, then the Inbox's kept edits
test("the previous release refuses the head page's list row once, and the page keeps it with the hold's words while the paragraph change stays stored", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await previousReleaseServesThisPage();
  const { id, open } = await pendingListThenRollBack(browser);
  const { page, transport } = open;
  try {
    await transport.release();
    await expect
      .poll(() => refusalCloses(transport).length, {
        message: "the previous release refuses the list row",
        timeout: 60_000,
      })
      .toBe(1);
    await expect(connectionStatus(page), "the page's notice names the hold").toContainText(
      ROLL_KEPT_WORDS
    );
    await expect(
      connectionStatus(page),
      "the page's notice never says the document does not take it"
    ).not.toContainText(DOES_NOT_TAKE);
    const panel = await openKeptEditsFromInbox(page, id);
    await expect(panel, "the kept edit's words name the hold").toContainText(ROLL_KEPT_WORDS);
    await expect(
      panel,
      "the kept edit's words never say the document does not take it"
    ).not.toContainText(DOES_NOT_TAKE);
    await expect(
      panel.getByRole("heading", { name: "Saved edits that no longer fit this document" }),
      "no kept edit of the list, its typed words among them, is filed as content the document does not fit"
    ).toHaveCount(0);
    expect(refusalCloses(transport).length, "the page sent the refused row once").toBe(1);
    const held = await shapesOnB(browser, id);
    expect(widenedIn(held), "the list is never stored").toEqual([]);
    expect(held.map(textOf).join("\n"), "the paragraph change stays stored").toContain(
      "A stored paragraph change."
    );
  } finally {
    await open.context.close();
  }
});

// SLOW(>=2s): a stop and a start of each process around a page cut from its socket
test("the head page is writable on the previous release alone and declines a list", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await previousReleaseServesThisPage();
  await thisBuildAlone();
  const { id, key } = await seed(PLAIN_SPEC, "The previous release alone");
  const { context, page, transport } = await openSpecOn(
    browser,
    "a",
    key,
    "Closing paragraph of the plain document."
  );
  try {
    transport.hold();
    await transport.sever();
    await rollBack();
    await transport.release();
    await expect(connectedDot(page)).toHaveText("connected", { timeout: 60_000 });
    await expect(
      documentEditor(page),
      "the previous release alone admits the head page writable"
    ).toHaveAttribute("contenteditable", "true");
    await placeCaret(page, "after", "Opening paragraph of the plain document.");
    await page.keyboard.type(" Edited on the previous release alone.");
    await placeCaret(page, "after", "Requirement words of the plain document.");
    await page.keyboard.press("Enter");
    await page.keyboard.type("- declined on the previous release alone");
    await expectLine(page, ROLL_LINE, "the page declines the list with the line");
    expect(widenedIn(await pageShapes(page)), "the editor holds no widened block").toEqual([]);
    await expect
      .poll(
        async () => {
          const held = await shapesOnB(browser, id);
          return {
            edited: held.map(textOf).join("\n").includes("Edited on the previous release alone."),
            requirement: paragraphTexts(requireBlock(held, "r-plain", "Dispatch B's room")),
          };
        },
        {
          message:
            "the previous release stores the paragraph edit and the list's characters as plain text",
          timeout: 30_000,
        }
      )
      .toEqual({
        edited: true,
        requirement: expect.arrayContaining(["- declined on the previous release alone"]),
      });
  } finally {
    await context.close();
  }
});

/** A head page on a widened document, opened on this build alone, its load marked; then the
 *  previous release alone serves, which closes the page's socket as outside its schema. */
async function widenedThenRollBack(browser: Browser): Promise<{
  readonly id: string;
  readonly key: string;
  readonly open: OpenPage;
}> {
  await thisBuildAlone();
  const { id, key } = await seed(WIDENED_SPEC, "A widened document across the rollback");
  const open = await openSpecOn(browser, "a", key, "Closing paragraph of the widened document.");
  await markLoad(open.page);
  await rollBack();
  // Stopping A closes the page's socket too, and the page is offline until it reaches B.
  await expect
    .poll(
      () =>
        open.transport
          .closes()
          .filter((close) => close.by === "server" && close.code === DOCUMENT_SCHEMA_CLOSE_CODE)
          .length,
      { message: "the previous release closes the page's socket as outside its schema" }
    )
    .toBeGreaterThan(0);
  await expect(
    connectionStatus(open.page),
    "the previous release's outside-schema close leaves the page offline"
  ).toHaveAccessibleName(/^offline/u);
  return { id, key, open };
}

/** Requires `page` to keep its editor of the widened document and to offer no repair upload. */
async function expectKeptWithNoRepair(page: Page, what: string): Promise<void> {
  await expect(documentEditor(page), `${what}: the editor stays`).toContainText(
    "listed in the widened requirement"
  );
  await expect(page.getByText(REPAIR_OFFER), `${what}: no repair upload is offered`).toHaveCount(0);
}

// SLOW(>=2s): a rollback and a roll forward, then the page's reads on its offline schedule
test("pending rows go out once a process of this release admits the page", async ({ browser }) => {
  test.setTimeout(300_000);
  await previousReleaseServesThisPage();
  const { id, open } = await widenedThenRollBack(browser);
  const { page } = open;
  try {
    await expectKeptWithNoRepair(page, "while the previous release serves");
    await placeCaret(page, "after", "Opening paragraph of the widened document.");
    await page.keyboard.type(" Typed while the previous release serves.");
    await expect
      .poll(async () => (await storedRows(page, id)).length, {
        message: "the page keeps the typing as pending rows",
      })
      .toBeGreaterThan(0);
    await rollForward();
    await expect
      .poll(async () => (await storedShapes(id)).map(textOf).join("\n"), {
        message: "this build's process admits the page, which sends its pending rows",
        timeout: 180_000,
      })
      .toContain("Typed while the previous release serves.");
    await expect(connectedDot(page)).toHaveText("connected");
    expect(await sameLoad(page), "the page sent its rows with no reload").toBe(true);
  } finally {
    await open.context.close();
  }
});

// SLOW(>=2s): a rollback and a roll forward, then a tab's in-app navigation
test("another build's outside-schema answer is offline with no repair", async ({ browser }) => {
  test.setTimeout(300_000);
  await previousReleaseServesThisPage();
  const { key, open } = await widenedThenRollBack(browser);
  try {
    await expectKeptWithNoRepair(open.page, "the outside-schema close of an open page");
    // The widened document's words again, a near copy the server refuses unforced
    // (409 POSSIBLE_DUPLICATE).
    const plain = await createIssue({
      force: true,
      project: PROJECT,
      spec: PLAIN_SPEC,
      title: "A plain document",
    });
    const { context, page } = await openSpecOn(
      browser,
      "b",
      plain.key,
      "Closing paragraph of the plain document."
    );
    try {
      await markLoad(page);
      await page.evaluate((path) => {
        history.pushState({}, "", path);
        dispatchEvent(new PopStateEvent("popstate"));
      }, `/issues/${key}/spec`);
      await expect(
        page.getByText(NEWER_CONTENT),
        "a tab that navigates to the widened document in the app says it cannot show it yet"
      ).toBeVisible({ timeout: 60_000 });
      await expect(page.getByText(REPAIR_OFFER), "the tab offers no repair upload").toHaveCount(0);
      await rollForward();
      await expect(
        documentEditor(page),
        "after the roll forward the tab shows the widened document's editor"
      ).toContainText("listed in the widened requirement", { timeout: 180_000 });
      expect(await sameLoad(page), "the tab showed it with no reload").toBe(true);
    } finally {
      await context.close();
    }
  } finally {
    await open.context.close();
  }
});
