/** The head page through a rolling deploy of lists in the four typed blocks: Dispatch B is a
 *  process of the previous release, which reads and creates no list there and sends no creation
 *  word, beside Dispatch A of this build, and both serve this build's page. While B is live, the
 *  head page on either process stays writable, takes a list in a decision and a heading at the top
 *  level, and declines each way of making a requirement's first list with a line in the status
 *  corner, keeping every character as plain text. Once B's heartbeat has left the live window, a
 *  re-check tells the open pages creation is allowed, with no reload; a page offline after that
 *  admission keeps creating; and a row the previous release's page left in its database is sent.
 *  Once B starts again behind a held re-check, the re-check tells them it is held; a document that
 *  holds a list takes another; and a page offline after a held admission keeps declining.
 *
 *  @stack real two Dispatch processes over one Postgres, B the previous release's envoy-dispatch
 *  serving this build's dist (e2e/creation-hold-rollback-run.sh), each page's document sockets
 *  routed */
import { DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE } from "@legion/contracts/dispatch-api-constants";

import { createIssue, createProject, editArtifact, getArtifact } from "./api";
import { builtSchemaVersion } from "./block-schema";
import {
  afterARecheck,
  creationLine,
  expectLine,
  expectNoLine,
  markLoad,
  type OpenPage,
  openSpecOn,
  previousReleaseLeftTheWindow,
  previousReleaseLive,
  previousReleaseServesThisPage,
  ROLL_LINE,
  readFloorOf,
  sameLoad,
  setRecheck,
  storedShapes,
} from "./creation-hold-pages";
import { changeOf, clientDoc, contextOn, paragraphText } from "./document-checks";
import { documentEditor, paste, placeCaret } from "./editor";
import { keptEditsLine, storedRows } from "./kept-edits";
import { deregisterKilledProcess, killProcess, startProcess, stopProcess } from "./process-control";
import { yjsStateOn } from "./process-hooks";
import { sql } from "./psql";
import { type Browser, expect, type Page, test } from "./test";
import {
  itemsOfLists,
  listsIn,
  pageShapes,
  paragraphTexts,
  requireBlock,
  type Shape,
  textOf,
  widenedIn,
} from "./typed-block-trees";

const PROJECT = "ROLL";

/** A document that holds no widened content: a requirement, a decision and paragraphs. */
const CASE_SPEC = [
  "Opening paragraph of the case.",
  ":::requirement{#r-case}\nRequirement words of the case.\n:::",
  ":::decision{#d-case}\nDecided words of the case.\n:::",
  "Closing paragraph of the case.",
].join("\n\n");

/** Creates the project and a document of `CASE_SPEC`, and answers its id and issue key. */
async function seedCase(title: string): Promise<{ readonly id: string; readonly key: string }> {
  await createProject({ key: PROJECT, name: "Rolling deploy" });
  const issue = await createIssue({ project: PROJECT, spec: CASE_SPEC, title });
  return { id: issue.primary_artifact_id, key: issue.key };
}

/** The head page on each process: A of this build and B of the previous release. */
async function pagesOnBoth(
  browser: Browser,
  key: string
): Promise<readonly { readonly on: string; readonly open: OpenPage }[]> {
  return [
    {
      on: "this build",
      open: await openSpecOn(browser, "a", key, "Closing paragraph of the case."),
    },
    {
      on: "the previous release",
      open: await openSpecOn(browser, "b", key, "Closing paragraph of the case."),
    },
  ];
}

/** Waits until the store holds `words` in document `id`'s text. */
async function expectStoredWords(id: string, words: string, message: string): Promise<void> {
  await expect
    .poll(async () => (await storedShapes(id)).map(textOf).join("\n"), { message, timeout: 30_000 })
    .toContain(words);
}

/** The block `blockId` of document `id` as the store holds it. */
async function storedBlock(id: string, blockId: string): Promise<Shape> {
  return requireBlock(await storedShapes(id), blockId, "the store");
}

/** Whether `page`'s document editor draws a list item reading `words` in its block `blockId`. */
function drawnItem(page: Page, blockId: string, words: string) {
  return documentEditor(page).locator(`[data-block-id="${blockId}"] li`, { hasText: words });
}

/** Puts the caret on a new paragraph at the end of the case's requirement. */
async function newRequirementParagraph(page: Page): Promise<void> {
  await placeCaret(page, "after", "Requirement words of the case.");
  await page.keyboard.press("Enter");
}

// SLOW(>=2s): a page on each build of two processes
test("case1 the head page is writable on this build and on the previous release, and each page's paragraph edit is stored and relayed", async ({
  browser,
}) => {
  await previousReleaseServesThisPage();
  await previousReleaseLive();
  const { id, key } = await seedCase("Writable on both");
  const pages = await pagesOnBoth(browser, key);
  try {
    for (const [index, { on, open }] of pages.entries()) {
      const other = pages[1 - index]?.open.page;
      const words = `Edited on ${on}.`;
      await placeCaret(open.page, "after", "Opening paragraph of the case.");
      await open.page.keyboard.type(` ${words}`);
      if (other !== undefined) {
        await expect(documentEditor(other), `the edit on ${on} is relayed`).toContainText(words);
      }
      await expectStoredWords(id, words, `the edit on ${on} is stored`);
    }
  } finally {
    for (const { open } of pages) await open.context.close();
  }
});

// SLOW(>=2s): a page on each build of two processes
test("case1 a list inside a decision and a heading at the top level are stored and relayed on both builds, with no line, no kept edit and no read floor", async ({
  browser,
}) => {
  await previousReleaseServesThisPage();
  await previousReleaseLive();
  const { id, key } = await seedCase("Outside the four types");
  const pages = await pagesOnBoth(browser, key);
  try {
    for (const [index, { on, open }] of pages.entries()) {
      const other = pages[1 - index]?.open.page;
      await placeCaret(open.page, "after", "Decided words of the case.");
      await open.page.keyboard.press("Enter");
      await open.page.keyboard.type(`- listed in the decision on ${on}`);
      await placeCaret(open.page, "after", "Closing paragraph of the case.");
      await open.page.keyboard.press("Enter");
      await open.page.keyboard.type(`# Heading on ${on}`);
      if (other !== undefined) {
        await expect(drawnItem(other, "d-case", `listed in the decision on ${on}`)).toHaveCount(1);
        await expect(
          documentEditor(other).getByRole("heading", { name: `Heading on ${on}` })
        ).toBeVisible();
      }
      await expectNoLine(open.page, `the page on ${on} shows no line`);
    }
    await expect
      .poll(async () => itemsOfLists(listsIn(await storedBlock(id, "d-case"))), {
        message: "the store holds each page's list in the decision",
        timeout: 30_000,
      })
      .toEqual(
        expect.arrayContaining(
          pages.map(({ on }) => `bullet_list:null:listed in the decision on ${on}`)
        )
      );
    const top = (await storedShapes(id)).filter((shape) => shape.name === "heading");
    expect(
      top.map((shape) => shape.text),
      "the store holds each heading at the top level"
    ).toEqual(expect.arrayContaining(pages.map(({ on }) => `Heading on ${on}`)));
    for (const { on, open } of pages) {
      await expect(keptEditsLine(open.page), `the page on ${on} keeps no edit`).toHaveCount(0);
      expect(
        (await storedRows(open.page, id)).filter((row) => row.parked),
        `the browser of the page on ${on} parks no row`
      ).toEqual([]);
    }
    expect(await readFloorOf(id), "the document gets no read floor").toBeNull();
  } finally {
    for (const { open } of pages) await open.context.close();
  }
});

/** Drops `html` onto the paragraph that holds the caret, as a drag from another page does. */
async function dropAtCaret(page: Page, html: string): Promise<void> {
  await documentEditor(page).evaluate((root, html) => {
    const anchor = getSelection()?.anchorNode ?? null;
    const paragraph = (anchor instanceof Element ? anchor : anchor?.parentElement)?.closest("p");
    if (paragraph === null || paragraph === undefined || !root.contains(paragraph)) {
      throw new Error("the caret is in no paragraph of the editor");
    }
    const box = paragraph.getBoundingClientRect();
    const data = new DataTransfer();
    data.setData("text/html", html);
    data.setData("text/plain", "");
    root.dispatchEvent(
      new DragEvent("drop", {
        bubbles: true,
        cancelable: true,
        clientX: box.x + 8,
        clientY: box.y + box.height / 2,
        dataTransfer: data,
      })
    );
  }, html);
}

/** A three-item list as HTML, its items named `item(n)`. */
function htmlList(item: (n: string) => string): string {
  return `<ul>${["first", "second", "third"].map((n) => `<li><p>${item(n)}</p></li>`).join("")}</ul>`;
}

/** Each way of putting a list, a heading or a code block inside the case's requirement, on a new
 *  paragraph of it: what it does in the page labelled `on`, and the paragraphs the requirement
 *  then holds as plain text, the last before the words typed after. */
const DECLINED_INPUTS: readonly {
  readonly name: string;
  readonly put: (page: Page, on: string) => Promise<void>;
  readonly kept: (on: string) => readonly string[];
}[] = [
  {
    kept: (on) => [`- dash words on ${on}`],
    name: 'typing "- "',
    put: (page, on) => page.keyboard.type(`- dash words on ${on}`),
  },
  {
    kept: (on) => [`1. numbered words on ${on}`],
    name: 'typing "1. "',
    put: (page, on) => page.keyboard.type(`1. numbered words on ${on}`),
  },
  {
    kept: (on) => [`command words on ${on}`],
    name: "the bullet list command",
    put: async (page, on) => {
      await page.keyboard.type(`command words on ${on}`);
      await page.keyboard.press("ControlOrMeta+Alt+8");
    },
  },
  {
    kept: (on) => [
      `- first pasted on ${on}`,
      `- second pasted on ${on}`,
      `- third pasted on ${on}`,
    ],
    name: "a plain-text paste of a three-item list",
    put: (page, on) =>
      paste(page, {
        html: "",
        text: `- first pasted on ${on}\n- second pasted on ${on}\n- third pasted on ${on}`,
      }),
  },
  {
    kept: (on) => [`first html on ${on}`, `second html on ${on}`, `third html on ${on}`],
    name: "an HTML paste of a three-item list",
    put: (page, on) => paste(page, { html: htmlList((n) => `${n} html on ${on}`), text: "" }),
  },
  {
    kept: (on) => [`first dropped on ${on}`, `second dropped on ${on}`, `third dropped on ${on}`],
    name: "a drop of a three-item list",
    put: (page, on) =>
      dropAtCaret(
        page,
        htmlList((n) => `${n} dropped on ${on}`)
      ),
  },
  {
    kept: (on) => [`# heading words on ${on}`],
    name: "a heading",
    put: (page, on) => page.keyboard.type(`# heading words on ${on}`),
  },
  {
    kept: (on) => [`\`\`\` code words on ${on}`],
    name: "a code block",
    put: (page, on) => page.keyboard.type(`\`\`\` code words on ${on}`),
  },
];

for (const input of DECLINED_INPUTS) {
  // SLOW(>=2s): a page on each build of two processes, each declining and storing as text
  test(`case1 ${input.name} inside a requirement is declined with the status line, kept after more typing, and stored as typed, with no read floor`, async ({
    browser,
  }) => {
    test.setTimeout(150_000);
    await previousReleaseServesThisPage();
    await previousReleaseLive();
    const { id, key } = await seedCase(`Declined: ${input.name}`);
    const pages = await pagesOnBoth(browser, key);
    try {
      for (const { on, open } of pages) {
        const { page } = open;
        await newRequirementParagraph(page);
        await input.put(page, on);
        await expectLine(page, ROLL_LINE, `${input.name} on ${on} is declined with the line`);
        const kept = input.kept(on);
        await placeCaret(page, "after", kept.at(-1) ?? "");
        await page.keyboard.type(" and more words");
        await expectLine(page, ROLL_LINE, `the line on ${on} stays after more typing`);
        expect(
          widenedIn(await pageShapes(page)),
          `the editor on ${on} holds no widened block`
        ).toEqual([]);
        const want = [...kept.slice(0, -1), `${kept.at(-1)} and more words`];
        await expect
          .poll(async () => paragraphTexts(await storedBlock(id, "r-case")), {
            message: `the store holds what ${input.name} on ${on} put in the requirement, as typed, in order`,
            timeout: 30_000,
          })
          .toEqual(expect.arrayContaining(want));
        const texts = paragraphTexts(await storedBlock(id, "r-case"));
        expect(
          texts.slice(texts.indexOf(want[0] ?? ""), texts.indexOf(want[0] ?? "") + want.length),
          `the requirement holds the items of ${input.name} on ${on} in their order`
        ).toEqual(want);
        await placeCaret(page, "after", "Opening paragraph of the case.");
        await page.keyboard.type(` Next edit on ${on}.`);
        await expectStoredWords(id, `Next edit on ${on}.`, `the next edit on ${on} is stored`);
      }
      expect(widenedIn(await storedShapes(id)), "the store holds no widened block").toEqual([]);
      expect(await readFloorOf(id), "the document gets no read floor").toBeNull();
    } finally {
      for (const { open } of pages) await open.context.close();
    }
  });
}

/** Whether the row running killed Dispatch B, whose registry row it then owes the rows after it. */
let killedThePreviousRelease = false;

/** Kills Dispatch B, the previous release, which leaves its registry row, and waits until its
 *  heartbeat has left Dispatch A's live window. */
async function killThePreviousRelease(): Promise<void> {
  await killProcess("b");
  killedThePreviousRelease = true;
  await previousReleaseLeftTheWindow();
}

// The registry keeps a killed process's row for `processes.PruneAge`, and a later row waits until
// no row of the previous release is left (`stopThePreviousRelease`), so a row that killed B
// deletes that row as B's own deregister would have.
test.afterEach(async () => {
  if (!killedThePreviousRelease) return;
  killedThePreviousRelease = false;
  await deregisterKilledProcess("b");
});

// SLOW(>=2s): two live windows of Dispatch A's registry and a re-check pass
test("case4 after a re-check, with no reload, the open head pages learn creation is allowed: the line goes, a list typed in a requirement is stored and relayed, and a server write's list is stored", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  await previousReleaseServesThisPage();
  await previousReleaseLive();
  const { id, key } = await seedCase("Allowed after a re-check");
  // The case's own spec again, a near copy the server refuses unforced (409 POSSIBLE_DUPLICATE).
  const written = await createIssue({
    force: true,
    project: PROJECT,
    spec: CASE_SPEC,
    title: "A server write",
  });
  const pages = await pagesOnBoth(browser, key);
  try {
    for (const { on, open } of pages) {
      await newRequirementParagraph(open.page);
      await open.page.keyboard.type(`- declined while the roll holds on ${on}`);
      await expectLine(open.page, ROLL_LINE, `the page on ${on} declines while B is live`);
      await markLoad(open.page);
    }
    await killThePreviousRelease();
    await afterARecheck("a");
    for (const { on, open } of pages) {
      await expect(
        creationLine(open.page),
        `the page opened on ${on} learns creation is allowed and its line goes`
      ).toHaveText("", { timeout: 60_000 });
      expect(await sameLoad(open.page), `the page opened on ${on} did not reload`).toBe(true);
    }
    const [first, second] = pages;
    if (first === undefined || second === undefined) throw new Error("two pages");
    await newRequirementParagraph(first.open.page);
    await first.open.page.keyboard.type("- listed after the re-check");
    await expect(drawnItem(first.open.page, "r-case", "listed after the re-check")).toHaveCount(1);
    await expect(
      drawnItem(second.open.page, "r-case", "listed after the re-check"),
      "the list is relayed to the other page"
    ).toHaveCount(1);
    await expect
      .poll(async () => itemsOfLists(listsIn(await storedBlock(id, "r-case"))), {
        message: "the store holds the list typed after the re-check",
        timeout: 30_000,
      })
      .toContain("bullet_list:null:listed after the re-check");
    await editArtifact(written.primary_artifact_id, {
      ops: [{ into: "block:r-case", markdown: "- listed by a server write", op: "insert" }],
    });
    expect(
      itemsOfLists(listsIn(await storedBlock(written.primary_artifact_id, "r-case"))),
      "a server write's first list is stored"
    ).toContain("bullet_list:null:listed by a server write");
  } finally {
    for (const { open } of pages) await open.context.close();
  }
});

// SLOW(>=2s): two live windows of Dispatch A's registry
test("case4 a page offline after an admission that allowed creation makes a list in a requirement, stored on reconnect with no kept edit", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await previousReleaseServesThisPage();
  await killThePreviousRelease();
  const { id, key } = await seedCase("Offline keeps creating");
  const { context, page, transport } = await openSpecOn(
    browser,
    "a",
    key,
    "Closing paragraph of the case."
  );
  try {
    transport.hold();
    await transport.sever();
    await newRequirementParagraph(page);
    await page.keyboard.type("- made offline");
    await expect(
      drawnItem(page, "r-case", "made offline"),
      "the page makes the list offline"
    ).toHaveCount(1);
    await expectNoLine(page, "the page offline shows no line");
    await transport.release();
    await expect
      .poll(async () => itemsOfLists(listsIn(await storedBlock(id, "r-case"))), {
        message: "the list made offline is stored on reconnect",
        timeout: 60_000,
      })
      .toContain("bullet_list:null:made offline");
    await expect(keptEditsLine(page), "the page keeps no edit").toHaveCount(0);
    expect(
      (await storedRows(page, id)).filter((row) => row.parked),
      "the browser parks no row"
    ).toEqual([]);
  } finally {
    await context.close();
  }
});

/** A Yjs client id for the previous release's page that wrote the row. */
const PREVIOUS_PAGE_CLIENT = 0x200000 + Math.floor(Math.random() * 0x1000000);

// SLOW(>=2s): a seeded row of the previous release's page, sent by the head page
test("case4 a row in dispatch-pending-edits in the previous release's form is sent by the head page and stored", async ({
  browser,
}) => {
  await previousReleaseServesThisPage();
  const { id, key } = await seedCase("The previous release's row");
  const { slug, name } = await getArtifact(id);
  const { stored } = await yjsStateOn("a", id);
  if (stored === null) throw new Error(`Dispatch A loads no history of ${id}`);
  const doc = clientDoc(PREVIOUS_PAGE_CLIENT, stored);
  const words = " Sent from the previous release's row.";
  const { update } = changeOf(doc, () => {
    const text = paragraphText(doc, "Closing paragraph of the case.");
    text.insert(text.length, words);
  });
  const context = await contextOn(browser, "a");
  try {
    const page = await context.newPage();
    await page.goto("/healthz");
    await page.evaluate(
      async ({ row }) => {
        const open = indexedDB.open("dispatch-pending-edits", 1);
        open.onupgradeneeded = () => {
          open.result.createObjectStore("edits", { keyPath: ["artifactId", "clientId", "seq"] });
        };
        const opened = Promise.withResolvers<IDBDatabase>();
        open.onsuccess = () => opened.resolve(open.result);
        open.onerror = () => opened.reject(open.error);
        const database = await opened.promise;
        try {
          const transaction = database.transaction("edits", "readwrite");
          const done = Promise.withResolvers<void>();
          transaction.oncomplete = () => done.resolve();
          transaction.onerror = () => done.reject(transaction.error);
          transaction.objectStore("edits").add({
            ...row,
            update: Uint8Array.from(atob(row.update), (char) => char.charCodeAt(0)),
          });
          await done.promise;
        } finally {
          database.close();
        }
      },
      {
        row: {
          artifactId: `\u0001${id}`,
          at: Date.now(),
          clientId: PREVIOUS_PAGE_CLIENT,
          deletes: 0,
          document: { issue: key, name, slug },
          login: "alice",
          seq: 1,
          update: Buffer.from(update).toString("base64"),
        },
      }
    );
    await page.goto(`/issues/${key}/spec`);
    await expect(documentEditor(page)).toContainText("Closing paragraph of the case.");
    await expectStoredWords(id, words.trim(), "the head page sends the previous release's row");
    await expect
      .poll(async () => (await storedRows(page, id)).length, {
        message: "the sent row leaves the browser's stores",
      })
      .toBe(0);
  } finally {
    await context.close();
  }
});

/** Stops Dispatch B, the previous release, which deregisters, and waits until no process of
 *  that release is live. */
async function stopThePreviousRelease(): Promise<void> {
  await stopProcess("b");
  await expect
    .poll(
      () =>
        sql(`select count(*) from server_processes where schema_version < ${builtSchemaVersion}`),
      { message: "the stopped process of the previous release deregistered", timeout: 60_000 }
    )
    .toBe("0");
}

// SLOW(>=2s): a held re-check, a start of the previous release and a released re-check
test("case5 after a re-check, the head page admitted while creation was allowed is writable again with creation held, and declines a list typed in a requirement", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  await previousReleaseServesThisPage();
  await stopThePreviousRelease();
  const { id, key } = await seedCase("Held after a re-check");
  const { context, page, transport } = await openSpecOn(
    browser,
    "a",
    key,
    "Closing paragraph of the case."
  );
  try {
    await markLoad(page);
    await setRecheck("a", "hold");
    await startProcess("b");
    await previousReleaseLive();
    await setRecheck("a", "release");
    await afterARecheck("a");
    await expect
      .poll(
        () =>
          transport
            .closes()
            .filter(
              (close) =>
                close.by === "server" && close.code === DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE
            ).length,
        { message: "the re-check closed the page's socket admitted while creation was allowed" }
      )
      .toBeGreaterThan(0);
    await expect(documentEditor(page), "the page is writable again").toHaveAttribute(
      "contenteditable",
      "true"
    );
    expect(await sameLoad(page), "the page did not reload").toBe(true);
    await newRequirementParagraph(page);
    await page.keyboard.type("- declined after the re-check");
    await expectLine(
      page,
      ROLL_LINE,
      "the page declines with the line once the roll holds creation"
    );
    expect(widenedIn(await pageShapes(page)), "the editor holds no widened block").toEqual([]);
    await expect
      .poll(async () => paragraphTexts(await storedBlock(id, "r-case")), {
        message: "the declined characters are stored as plain text",
        timeout: 30_000,
      })
      .toContain("- declined after the re-check");
    expect(widenedIn(await storedShapes(id)), "the store holds no widened block").toEqual([]);
    expect(await readFloorOf(id), "the document gets no read floor").toBeNull();
  } finally {
    await setRecheck("a", "release");
    await context.close();
  }
});

/** A document that holds a list inside a check. */
const WIDENED_SPEC = [
  "Opening paragraph of the widened document.",
  ":::check{#c-wide}\nCheck words of the widened document.\n\n- listed in the check before\n:::",
  "Closing paragraph of the widened document.",
].join("\n\n");

// SLOW(>=2s): the previous release stopped and started around a seed
test("case5 a list added inside a check of a document that holds widened content is stored while the roll holds creation", async ({
  browser,
}) => {
  await previousReleaseServesThisPage();
  await stopThePreviousRelease();
  await createProject({ key: PROJECT, name: "Rolling deploy" });
  const widened = await createIssue({ project: PROJECT, spec: WIDENED_SPEC, title: "Widened" });
  await startProcess("b");
  await previousReleaseLive();
  const id = widened.primary_artifact_id;
  const { context, page } = await openSpecOn(
    browser,
    "a",
    widened.key,
    "Closing paragraph of the widened document."
  );
  try {
    await placeCaret(page, "after", "Check words of the widened document.");
    await page.keyboard.press("Enter");
    await page.keyboard.type("1. added to the widened check");
    await expect(drawnItem(page, "c-wide", "added to the widened check")).toHaveCount(1);
    await expectNoLine(page, "the page shows no line for a document that holds a list");
    await expect
      .poll(async () => itemsOfLists(listsIn(await storedBlock(id, "c-wide"))), {
        message: "the store holds the list added to the widened check",
        timeout: 30_000,
      })
      .toContain("ordered_list:null:added to the widened check");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a page cut from its socket and reconnected
test("case5 a page offline after an admission that held creation declines a list typed in a requirement", async ({
  browser,
}) => {
  await previousReleaseServesThisPage();
  await previousReleaseLive();
  const { id, key } = await seedCase("Offline keeps declining");
  const { context, page, transport } = await openSpecOn(
    browser,
    "a",
    key,
    "Closing paragraph of the case."
  );
  try {
    transport.hold();
    await transport.sever();
    await newRequirementParagraph(page);
    await page.keyboard.type("- declined offline");
    await expectLine(page, ROLL_LINE, "the page offline declines with the line");
    expect(widenedIn(await pageShapes(page)), "the editor offline holds no widened block").toEqual(
      []
    );
    await transport.release();
    await expect
      .poll(async () => paragraphTexts(await storedBlock(id, "r-case")), {
        message: "the declined characters are stored as plain text on reconnect",
        timeout: 60_000,
      })
      .toContain("- declined offline");
    expect(widenedIn(await storedShapes(id)), "the store holds no widened block").toEqual([]);
  } finally {
    await context.close();
  }
});
