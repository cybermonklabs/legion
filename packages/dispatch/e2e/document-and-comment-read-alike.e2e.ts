/** @stack real each row asserts inside the live spec editor */
import { createComment, createIssue, createProject, getIssueArtifactText } from "./api";
import { documentEditor, openSpec } from "./editor";
import { type Browser, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const agentSession = {
  actor: { kind: "session" as const, id: "e2e-document-and-comment-read-alike" },
  as: "agent" as const,
};

const footnoteDefinition = 'dl[data-type="footnote_definition"]';
const inlineHtml = 'span[data-type="html"]';

async function seed({
  body,
  spec,
  title,
}: {
  body?: string;
  spec?: string;
  title: string;
}): Promise<{ commentId: string; key: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec, title }, agentSession);
  const commentId =
    body === undefined ? "" : (await createComment(issue.key, { body }, agentSession)).id;
  return { commentId, key: issue.key };
}

async function withAlice(browser: Browser, check: (page: Page) => Promise<void>): Promise<void> {
  const alice = await asUser(browser, "alice");
  try {
    await check(await alice.newPage());
  } finally {
    await alice.close();
  }
}

function textsOf(locator: Locator): Promise<string[]> {
  return locator.evaluateAll((elements) => elements.map((element) => element.textContent ?? ""));
}

async function expandComment(
  page: Page,
  key: string,
  commentId: string
): Promise<{ drawn: Locator; turn: Locator }> {
  await page.goto(`/issues/${key}/conversation`);
  const turn = page.locator(`[data-turn="comment:${commentId}"]`);
  await turn.getByRole("button", { name: "Expand thread" }).click();
  return { drawn: turn.locator(".dispatch-markdown"), turn };
}

async function openFirstVersion(page: Page, key: string): Promise<Locator> {
  await page.goto(`/issues/${key}/artifacts/spec?v=1`);
  return page.getByTestId("version-view");
}

async function refusalOf(write: Promise<unknown>): Promise<{ code?: string; error?: string }> {
  const refusal = await write.then(
    () => undefined,
    (error: unknown) => error
  );
  expect(refusal, "the write was accepted").toBeInstanceOf(Error);
  const message = refusal instanceof Error ? refusal.message : "";
  expect(message).toContain(" failed: 400 ");
  return JSON.parse(message.slice(message.indexOf("{")));
}

const definitionUnderline = "Text[^g].\n\n[^g]: other\n|-|-|\n    ===\n";
const underlinedHeading = ["other |-|-|"];

test("a footnote definition over a delimiter-like line and an indented underline draws one heading in the spec editor and in a comment", async ({
  browser,
}) => {
  const { commentId, key } = await seed({
    body: definitionUnderline,
    spec: definitionUnderline,
    title: "A definition before an indented underline",
  });
  await withAlice(browser, async (page) => {
    await openSpec(page, key, "other");
    await expect
      .poll(() => textsOf(documentEditor(page).locator(`${footnoteDefinition} h1`)))
      .toEqual(underlinedHeading);

    const { drawn } = await expandComment(page, key, commentId);
    await expect
      .poll(() => textsOf(drawn.locator(`${footnoteDefinition} h1`)))
      .toEqual(underlinedHeading);
  });
});

const narrowHeaderRow = "| a |\n|-|-|\n";
const narrowHeaderParagraphs = ["| a | |-|-|"];

test("a header row of one cell over a delimiter row of two draws a paragraph and no table in the spec editor and in a comment", async ({
  browser,
}) => {
  const { commentId, key } = await seed({
    body: narrowHeaderRow,
    spec: `# Rows\n\n${narrowHeaderRow}`,
    title: "A header row narrower than its delimiter row",
  });
  await withAlice(browser, async (page) => {
    await openSpec(page, key, "Rows");
    const editor = documentEditor(page);
    await expect.poll(() => textsOf(editor.locator("p"))).toEqual(narrowHeaderParagraphs);
    await expect(editor.locator("table")).toHaveCount(0);

    const { drawn } = await expandComment(page, key, commentId);
    await expect.poll(() => textsOf(drawn.locator("p"))).toEqual(narrowHeaderParagraphs);
    await expect(drawn.locator("table")).toHaveCount(0);
  });
});

const quotedDefinition = "Ref[^f].\n\n>[^f]: note\n>    <b>\n";
const quotedDefinitionBodies = ["note <b>"];
const quotedDefinitionBody = `blockquote ${footnoteDefinition} dd`;

test("a quoted footnote definition before a lone tag line keeps its text in the spec editor, in a past version and in a comment", async ({
  browser,
}) => {
  const { commentId, key } = await seed({
    body: quotedDefinition,
    spec: quotedDefinition,
    title: "A quoted definition before a lone tag line",
  });
  await withAlice(browser, async (page) => {
    await openSpec(page, key, "note");
    await expect
      .poll(() => textsOf(documentEditor(page).locator(quotedDefinitionBody)))
      .toEqual(quotedDefinitionBodies);

    const version = await openFirstVersion(page, key);
    await expect
      .poll(() => textsOf(version.locator(quotedDefinitionBody)))
      .toEqual(quotedDefinitionBodies);

    const { drawn } = await expandComment(page, key, commentId);
    await expect
      .poll(() => textsOf(drawn.locator(quotedDefinitionBody)))
      .toEqual(quotedDefinitionBodies);
  });
});

const lazyQuote = "> a\n<b>\n";
const lazyQuoteText = ["a <b>"];

test("a lazy line holding one tag keeps its blockquote's text in a comment and in the spec editor", async ({
  browser,
}) => {
  const { commentId, key } = await seed({
    body: lazyQuote,
    spec: `# Quote\n\n${lazyQuote}`,
    title: "A lazy line holding one tag",
  });
  await withAlice(browser, async (page) => {
    const { drawn } = await expandComment(page, key, commentId);
    await expect.poll(() => textsOf(drawn.locator("blockquote"))).toEqual(lazyQuoteText);
    await expect(drawn.locator(`blockquote ${inlineHtml}`)).toHaveText(["<b>"]);

    await openSpec(page, key, "Quote");
    const editor = documentEditor(page);
    await expect.poll(() => textsOf(editor.locator("blockquote"))).toEqual(lazyQuoteText);
    await expect(editor.locator(`blockquote ${inlineHtml}`)).toHaveText(["<b>"]);
  });
});

const codeSpanTagLine = "> a `x\n> <b>\n> y` z\n";
const codeSpanStored = "# Quote\n\n> a `x\n> <b>\ny` z\n";
const codeSpanText = ["x\n<b>\ny"];

test("a code span's tag line is stored behind the quote's prefix and draws the same code in a past version and in the spec editor", async ({
  browser,
}) => {
  const { key } = await seed({
    spec: `# Quote\n\n${codeSpanTagLine}`,
    title: "A code span whose line holds one tag",
  });
  expect((await getIssueArtifactText(key, "spec")).markdown).toBe(codeSpanStored);

  await withAlice(browser, async (page) => {
    const version = await openFirstVersion(page, key);
    await expect.poll(() => textsOf(version.locator("blockquote code"))).toEqual(codeSpanText);

    await openSpec(page, key, "Quote");
    await expect
      .poll(() => textsOf(documentEditor(page).locator("blockquote code")))
      .toEqual(codeSpanText);
  });
});

const nulReference = "a&#0;b\n";
const replacedParagraphs = ["a\uFFFDb"];

test("a NUL reads as the replacement character in the spec editor and in a past version, and a raw one is refused", async ({
  browser,
}) => {
  const { key } = await seed({ spec: `# NUL\n\n${nulReference}`, title: "A NUL in a paragraph" });

  const raw = await refusalOf(
    createIssue({ project: "CORE", spec: "a\u0000b\n", title: "A raw NUL" }, agentSession)
  );
  expect(raw.code).toBe("NUL_CHARACTER");
  expect(raw.error).toContain("spec holds a NUL character (U+0000) at character 2");

  await withAlice(browser, async (page) => {
    await openSpec(page, key, "NUL");
    await expect.poll(() => textsOf(documentEditor(page).locator("p"))).toEqual(replacedParagraphs);
    const editor = await textsOf(documentEditor(page).locator("p"));

    const version = await openFirstVersion(page, key);
    await expect.poll(() => textsOf(version.locator("p"))).toEqual(editor);
  });
});

test("a comment holding a block of HTML draws it as a paragraph, and the Conversation goes on drawing", async ({
  browser,
}) => {
  const { commentId, key } = await seed({ body: "<div>\n", title: "A comment holding a block" });
  const after = await createComment(key, { body: "After the block." }, agentSession);

  await withAlice(browser, async (page) => {
    const { drawn, turn } = await expandComment(page, key, commentId);
    await expect.poll(() => textsOf(drawn.locator("p"))).toEqual(["<div>"]);
    await expect(drawn.locator(inlineHtml)).toHaveText(["<div>"]);
    await expect(turn.locator("[data-markdown-fallback]")).toHaveCount(0);
    await expect(
      page.locator(`[data-turn="comment:${after.id}"]`).getByText("After the block.")
    ).toBeVisible();
  });
});

const itemCalloutBlank =
  '-\n\n- a\n  :::callout{#c1 kind="note" title="T"}\n  one\n\n  two\n  :::\n';
const calloutParagraphs = ["one", "two"];

test("a blank line inside a typed block in a list item is stored and draws both its paragraphs in the spec editor and in a comment", async ({
  browser,
}) => {
  const { commentId, key } = await seed({
    body: itemCalloutBlank,
    spec: itemCalloutBlank,
    title: "A callout holding a blank line in a list item",
  });
  expect((await getIssueArtifactText(key, "spec")).markdown).toContain("one");

  await withAlice(browser, async (page) => {
    await openSpec(page, key, "one");
    await expect
      .poll(() =>
        textsOf(
          documentEditor(page).locator(
            '[data-proof-block-type="callout"] [data-proof-block-content] p'
          )
        )
      )
      .toEqual(calloutParagraphs);

    const { drawn } = await expandComment(page, key, commentId);
    await expect
      .poll(() =>
        textsOf(drawn.locator('[data-proof-block-type="callout"] [data-proof-block-content] p'))
      )
      .toEqual(calloutParagraphs);
  });
});
