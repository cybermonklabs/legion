/** R3 of dispatch://INFRA-4848, the check `c-paste-stores-what-was-pasted`, in Chromium on the
 *  real stack: a paste into the browser editor puts into the document what the writer pasted. A
 *  pasted text is put in as the engine reads that text when it loads a document, with no round
 *  trip through the page's HTML (@milkdown/plugin-clipboard's `parsePlainText`, patched), so the
 *  block the settlement versions is the block an upload of the same text stores, read through the
 *  API; and a Dispatch link pasted as HTML from a page Dispatch drew keeps its target, whether the
 *  page drew it as the editor does (`data-dispatch-href`) or as a comment draws a reference
 *  (`data-dispatch-ref`, `web/src/features/refs/RefLink.tsx`), since the link mark's HTML reading
 *  takes the target from those before `href` (`src/dispatch-links.ts` in packages/proof-editor).
 *
 *  Each row pastes on an empty top-level line after a paragraph of its own
 *  (docs/solutions/testing/a-proof-editor-paste-is-tested-through-handlepaste-...-INFRA-565.md),
 *  reads the settled version as INFRA-4848's plan reads one for a row in a browser (section 5,
 *  item 6: `e2e/settled-version.ts`), and ends with the stored-order judge over its database
 *  (`e2e/stored-order.ts`). The headless rows of the same paste are
 *  packages/proof-editor/tests/paste-stores-what-was-pasted.test.ts. */
import { parseNodeReference, referenceHref } from "../web/src/features/refs/routes";
import { createComment, createIssue, createProject } from "./api";
import { copy, documentEditor, openSpec, paste, placeCaret, selectEditorText } from "./editor";
import { goReadBack } from "./read-back";
import { conversationTurn } from "./reference-surfaces";
import {
  expectSettledReadsBack,
  roundTrip,
  settledVersion,
  startingBlocks,
} from "./settled-version";
import { expectStoredOrder } from "./stored-order";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

/** The paragraph before the empty line each row pastes on. */
const intro = "The text below was pasted.";

/** The target of every pasted link: the spec of CORE-1, the first issue each row makes. */
const target = "dispatch://CORE-1/spec";

/** The route the host gives `target`: the path a click on a link to it opens
 *  (`useReferenceClick`, web/src/features/doc/document-references.tsx). */
const targetRoute = (() => {
  const route = parseNodeReference(target);
  const href = route === undefined ? undefined : referenceHref(route);
  if (href === undefined) throw new Error(`${target} opens no page of the dashboard`);
  return href;
})();

/** The project, CORE-1 (the issue whose spec the pasted links name), and the issue whose spec
 *  the row pastes into, holding `intro` alone. */
async function seedDocuments() {
  await createProject({ key: "CORE", name: "Core" });
  const linked = await createIssue({
    project: "CORE",
    spec: "The spec a pasted link names.\n",
    title: "The linked spec",
  });
  expect(`dispatch://${linked.key}/spec`).toBe(target);
  return createIssue({ project: "CORE", spec: `${intro}\n`, title: "A pasted text" });
}

/** Opens the spec of `issueKey` with the caret on an empty top-level line after `intro`. */
async function openOnEmptyLine(page: Page, issueKey: string): Promise<void> {
  await openSpec(page, issueKey, intro);
  await placeCaret(page, "after", intro);
  await page.keyboard.press("Enter");
}

/** Fails unless `page`'s editor draws one link to `target` over `text`, and a click on it opens the
 *  route the host gives `target`. */
async function expectDrawnLinkOpensTarget(page: Page, text: string): Promise<void> {
  const link = documentEditor(page).locator(`a[data-dispatch-href="${target}"]`);
  await expect(link).toHaveText(text);
  await link.click();
  await expect(page).toHaveURL((url) => url.pathname === targetRoute);
}

/** The check's texts that an upload stores as written, each pasted as plain text. At main the
 *  paste's round trip through HTML stored the quote's list alone, read the unaligned column as
 *  left aligned, dropped the `<br>`, and drew the link with an empty href and no target
 *  (the planner's probe, dispatch://INFRA-4848/comment/f23001cb-79ec-46b0-b22c-2f8d23bda379). */
const pastedTexts = [
  { name: "a quote holding the list item Hello world", text: "> - Hello world" },
  {
    name: "a table with columns aligned left, center and right and one unaligned",
    text: "| left | center | right | none |\n| :--- | :---: | ---: | --- |\n| a | b | c | d |",
  },
  { name: "Hello<br>world", text: "Hello<br>world" },
];

for (const { name, text } of pastedTexts) {
  // SLOW(>=2s): an upload of the text, a paste of it into a live document, its settlement, and the
  // stored-order check.
  test(`${name}, pasted as plain text, is stored as an upload of the same text stores it`, async ({
    browser,
  }) => {
    const issue = await seedDocuments();
    const artifactId = issue.primary_artifact_id;
    const started = await startingBlocks(artifactId);
    const uploaded = await goReadBack(`${intro}\n\n${text}\n`);
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await openOnEmptyLine(page, issue.key);
      await paste(page, { html: "", text });

      await expectSettledReadsBack(await settledVersion(artifactId, uploaded), started);
      await expectStoredOrder();
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): an upload of the link, a paste of it into a live document, its settlement, a click
// on the drawn link, and the stored-order check.
test("[a](dispatch://CORE-1/spec), pasted as plain text, is stored as an upload stores it, drawn with its target, and opens it", async ({
  browser,
}) => {
  const text = `[a](${target})`;
  const issue = await seedDocuments();
  const artifactId = issue.primary_artifact_id;
  const started = await startingBlocks(artifactId);
  const uploaded = await goReadBack(`${intro}\n\n${text}\n`);
  expect(uploaded).toBe(`${intro}\n\n${text}\n`);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openOnEmptyLine(page, issue.key);
    await paste(page, { html: "", text });

    await expectSettledReadsBack(await settledVersion(artifactId, uploaded), started);
    await expectDrawnLinkOpensTarget(page, "a");
    await expectStoredOrder();
  } finally {
    await alice.close();
  }
});

// The one difference R3 keeps, as main's paste makes it: a soft line break in a pasted text is put
// in as a hard break, so each pasted line stays the line the editor shows (the patch region
// "legion: a pasted soft line break is a hard break", and the rows "a soft line break into ..." of
// packages/proof-editor/tests/paste-matrix-cases.ts). An upload of the same text stores the soft
// break as the space a reader is shown (pinned from a run at the head), so the paste is stored as
// Dispatch stores the two lines with a hard break, which the round-trip route answers (a second
// upload of near the same text is refused as a possible duplicate issue).
// SLOW(>=2s): an upload of the two lines, a paste of them into a live document, its settlement,
// and the stored-order check.
test("two lines pasted as plain text are one paragraph with a hard break between them, as an upload of them with that break stores it", async ({
  browser,
}) => {
  const issue = await seedDocuments();
  const artifactId = issue.primary_artifact_id;
  const started = await startingBlocks(artifactId);
  const soft = await goReadBack(`${intro}\n\nFirst\nSecond\n`);
  expect(soft, "an upload of the two lines").toBe(`${intro}\n\nFirst Second\n`);
  const hard = await roundTrip(`${intro}\n\nFirst\\\nSecond\n`);
  expect(hard, "the two lines with a hard break, as Dispatch stores them").toBe(
    `${intro}\n\nFirst\\\nSecond\n`
  );
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openOnEmptyLine(page, issue.key);
    await paste(page, { html: "", text: "First\nSecond" });

    await expectSettledReadsBack(await settledVersion(artifactId, hard), started);
    const pasted = documentEditor(page).locator("p", { hasText: "First" });
    await expect(pasted).toHaveText("FirstSecond");
    await expect(pasted.locator("br:not(.ProseMirror-trailingBreak)")).toHaveCount(1);
    await expectStoredOrder();
  } finally {
    await alice.close();
  }
});

// A Dispatch link copied from a document Dispatch drew, through the editor's own copy handler
// (`copy`, e2e/editor.ts), carries its target in `data-dispatch-href` under an empty `href`;
// pasted as HTML into another document it keeps that target, and a click on it opens it. At
// production 90ad5088 such a paste drew an empty href and no target (dispatch://INFRA-6785).
// SLOW(>=2s): two documents opened in the editor, a copy from one, a paste into the other, its
// settlement, a click on the pasted link, and the stored-order check.
test("a Dispatch link copied from a document Dispatch drew and pasted as HTML into another keeps its target and opens it", async ({
  browser,
}) => {
  const issue = await seedDocuments();
  const source = await createIssue({
    project: "CORE",
    spec: `See [the spec](${target}) for the rule.\n`,
    title: "A copied link",
  });
  const artifactId = issue.primary_artifact_id;
  const started = await startingBlocks(artifactId);
  const uploaded = await goReadBack(`${intro}\n\n[the spec](${target})\n`);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openSpec(page, source.key, "the spec");
    await selectEditorText(page, "the spec");
    const clipboard = await copy(page);
    expect(clipboard.html, "the copy of the drawn link").toContain(
      `data-dispatch-href="${target}"`
    );
    await openOnEmptyLine(page, issue.key);
    await paste(page, clipboard);

    await expectSettledReadsBack(await settledVersion(artifactId, uploaded), started);
    await expectDrawnLinkOpensTarget(page, "the spec");
    await expectStoredOrder();
  } finally {
    await alice.close();
  }
});

// A reference in a comment Dispatch drew carries its target in `data-dispatch-ref` beside the
// dashboard's path in `href` (`collectReferenceAnchors`, RefLink.tsx). The person selects its
// words in the drawn comment and copies them with the browser's own copy, which writes the
// selection's HTML to the clipboard; pasted as HTML into a document, the link keeps the
// reference's own target, and a click on it opens it. At main 8d354c25 it stored a link to the
// dashboard path `/issues/CORE-1/spec` (the plan's gap analysis,
// dispatch://INFRA-4848/comment/95910bd7-583f-4fb4-ad57-1f26eeb2d2f0).
// SLOW(>=2s): a comment drawn in the Conversation, a copy through the system clipboard, a paste
// into a live document, its settlement, a click on the pasted link, and the stored-order check.
test("a reference copied from a comment Dispatch drew and pasted as HTML keeps its own target and opens it", async ({
  browser,
}) => {
  const issue = await seedDocuments();
  const comment = await createComment("CORE-1", { body: `The rule is in [the spec](${target}).` });
  const artifactId = issue.primary_artifact_id;
  const started = await startingBlocks(artifactId);
  // The browser's copy writes the computed style of what it copies beside it, and a comment draws
  // a reference at a weight Milkdown's `strong` reads from a pasted `font-weight` (bold, or 500 and
  // above), so the pasted words are strong: the HTML's own reading, as at main, which R3 leaves.
  const uploaded = await goReadBack(`${intro}\n\n[**the spec**](${target})\n`);
  const alice = await asUser(browser, "alice", {
    permissions: ["clipboard-read", "clipboard-write"],
  });
  try {
    const page = await alice.newPage();
    await page.goto("/issues/CORE-1/conversation");
    const card = conversationTurn(page, "comment", comment.id);
    await card.getByRole("button", { name: "Expand thread" }).click();
    const reference = card.locator(`a[data-dispatch-ref="${target}"]`);
    await expect(reference).toHaveText("the spec");
    await reference.evaluate((anchor) => {
      const range = document.createRange();
      range.selectNodeContents(anchor);
      const selection = window.getSelection();
      selection?.removeAllRanges();
      selection?.addRange(range);
    });
    await page.keyboard.press("ControlOrMeta+C");
    const clipboard = await page.evaluate(async () => {
      const [item] = await navigator.clipboard.read();
      const read = async (type: string) =>
        item?.types.includes(type) ? (await item.getType(type)).text() : "";
      return { html: await read("text/html"), text: await read("text/plain") };
    });
    expect(clipboard.html, "the copy of the drawn reference").toContain(
      `data-dispatch-ref="${target}"`
    );
    expect(clipboard.html, "the weight the copy gives the reference").toMatch(
      /font-weight: ?(?:bold|[5-9]\d\d)/
    );

    await openOnEmptyLine(page, issue.key);
    await paste(page, clipboard);
    await expectSettledReadsBack(await settledVersion(artifactId, uploaded), started);
    await expectDrawnLinkOpensTarget(page, "the spec");
    await expectStoredOrder();
  } finally {
    await alice.close();
  }
});
