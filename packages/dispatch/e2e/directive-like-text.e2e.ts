/** @stack real a priority's description and a document's text are saved to the Go server and read
 * back after a reload; the server's parser decides whether a stored text reads, and its markdown
 * round-trip route answers what it would store
 */

import {
  createIssue,
  createPriority,
  createProject,
  getIssueArtifactText,
  listPriorities,
  markdownRoundTrip,
} from "./api";
import { documentEditor, openSpec, placeCaret, placeCaretAtEnd, typeAtEnd } from "./editor";
import { expect, test } from "./test";
import { asUser } from "./users";

const LINE = ":0{x}";

const SPACED = "\u00a0:0{x}";

const NOT_MARKDOWN =
  "Dispatch cannot read this description as markdown, so it cannot be edited on this page.";

// SLOW(>=2s): two writes through the page, each read back from the server and after a reload.
test("a line :0{x} typed in a priority's description reads back as typed after a reload, and a second edit of it saves", async ({
  browser,
}) => {
  const priority = await createPriority({
    description: "Why it matters.",
    owner: "alice",
    title: "Read every line back",
  });
  const stored = async () =>
    (await listPriorities({}, { headers: { "Dispatch-Trees": "1" } })).priorities?.find(
      (one) => one.id === priority.id
    );
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/priorities/${priority.id}`);
    const editor = page.getByRole("textbox", { exact: true, name: "Description" });
    await expect(editor.locator("p")).toHaveText(["Why it matters."]);
    await expect(editor).toHaveAttribute("contenteditable", "true");

    await placeCaretAtEnd(editor);
    await page.keyboard.press("Enter");
    await page.keyboard.type(LINE);
    await expect(editor.locator("p")).toHaveText(["Why it matters.", LINE]);
    await editor.blur();
    await expect.poll(async () => (await stored())?.description ?? "").toContain("0{x}");

    await page.reload();
    await expect(editor.locator("p")).toHaveText(["Why it matters.", LINE]);
    await expect(page.getByText(NOT_MARKDOWN)).toHaveCount(0);
    await expect(editor).toHaveAttribute("contenteditable", "true");
    expect((await stored())?.description_tree_exact).toBe(true);

    await placeCaretAtEnd(editor);
    await page.keyboard.type(" now");
    await editor.blur();
    await expect.poll(async () => (await stored())?.description ?? "").toContain("0{x} now");
    expect((await stored())?.description_tree_exact).toBe(true);
    await page.reload();
    await expect(editor.locator("p")).toHaveText(["Why it matters.", `${LINE} now`]);
    await expect(page.getByText(NOT_MARKDOWN)).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two paragraphs typed into a live document, read back from the server and after a
test("a line :0{x} typed in a document's paragraph reads back as typed after a reload, after a no-break space too", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "First paragraph.\n",
    title: "Read every line back",
  });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openSpec(page, issue.key, "First paragraph.");
    await typeAtEnd(page, LINE);
    await typeAtEnd(page, SPACED);
    const paragraphs = documentEditor(page).locator("p");
    await expect(paragraphs).toHaveText(["First paragraph.", LINE, SPACED]);
    await expect
      .poll(async () => (await getIssueArtifactText(issue.key, "spec")).markdown)
      .toContain(`0{x}\n\n\u00a0`);

    await page.reload();
    await expect(paragraphs).toHaveText(["First paragraph.", LINE, SPACED]);
    expect(await paragraphs.allTextContents()).toEqual(["First paragraph.", LINE, SPACED]);
    const { markdown } = await getIssueArtifactText(issue.key, "spec");
    expect((await markdownRoundTrip({ markdown })).markdown).toBe(markdown);
  } finally {
    await context.close();
  }
});

const STARRED = "https://x.test/a*b*c";

const ADDRESSES = [
  { address: "https://en.wikipedia.org/wiki/Go_(programming_language)", put: "type" },
  { address: "https://github.com/a/b/blob/main/__init__.py", put: "type" },
  { address: STARRED, put: "insertText" },
] as const;

const HELD_WORDS = ["Paragraph.", "Heading", "Cell", "Quote.", "Item."] as const;

const EVERY_PLACE =
  "Paragraph.\n\n*Slanted.*\n\n# Heading\n\n| Column |\n| --- |\n| Cell |\n\n> Quote.\n\n- Item.\n";

for (const { address, put } of ADDRESSES) {
  // SLOW(>=2s): six addresses typed into a live document, and the stored text opened as another.
  test(`${address} typed in each kind of block is stored as typed and links to the typed address`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", spec: EVERY_PLACE, title: "Addresses" });
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openSpec(page, issue.key, "Item.");
      await placeCaret(page, "after", "Slanted.");
      await page.keyboard.insertText(` ${STARRED} now`);
      let typed = EVERY_PLACE.replace("Slanted.", `Slanted. ${STARRED} now`);
      for (const word of HELD_WORDS) {
        await placeCaret(page, "after", word);
        await page.keyboard[put](` ${address} now`);
        typed = typed.replace(word, `${word} ${address} now`);
      }
      await expect
        .poll(async () => (await getIssueArtifactText(issue.key, "spec")).markdown)
        .toBe(typed);

      const again = await createIssue({
        force: true,
        project: "CORE",
        spec: typed,
        title: "Read again",
      });
      await openSpec(page, again.key, "Item.");
      const editor = documentEditor(page);
      const links = editor.locator('a[href*="://"]');
      const linked = [address, STARRED, address, address, address, address];
      await expect(links).toHaveText(linked);
      expect(
        await links.evaluateAll((all) => all.map((link) => link.getAttribute("href")))
      ).toEqual(linked);
      await expect(editor.locator("h1")).toHaveText([`Heading ${address} now`]);
      await expect(editor).not.toContainText("\\");
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): line breaks typed at the end of six paragraphs, read back from the server.
test("a line break typed at the end of a paragraph leaves no backslash in the stored text", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const spec = "One.\n\n> Two.\n\n- Three.\n\nFour.\n\nFive *six*\n\nLast.\n";
  const issue = await createIssue({ project: "CORE", spec, title: "Line breaks" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openSpec(page, issue.key, "Last.");
    for (const word of ["One.", "Two.", "Three.", "Four.", "six"]) {
      await placeCaret(page, "after", word);
      await page.keyboard.press("Shift+Enter");
    }
    await typeAtEnd(page, "");
    await page.keyboard.press("Shift+Enter");
    const typedBreaks = documentEditor(page).locator("br:not(.ProseMirror-trailingBreak)");
    await expect(typedBreaks).toHaveCount(6);
    await placeCaret(page, "after", "Last.");
    await page.keyboard.type(" The end.");
    await expect
      .poll(async () => (await getIssueArtifactText(issue.key, "spec")).markdown)
      .toContain("The end.");
    const { markdown } = await getIssueArtifactText(issue.key, "spec");
    expect(markdown.trimEnd()).toBe(`${spec.trimEnd()} The end.`);
    await expect(typedBreaks).toHaveCount(6);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): ten addresses typed into a live document, and the stored text opened as another.
test("an address typed before a blank or a line break links to the typed address", async ({
  browser,
}) => {
  const spec =
    "One\n\n# Two\n\n| Column |\n| --- |\n| Three |\n\nFour\n\n*Five*\n\n*Six*\n\nSeven\n\nEight\n\nNine\n\nTen\n\nLast.\n";
  const address = "https://x.test/a";
  const typed = [
    { word: "One", keys: [` ${address} `], stored: `One <${address}>&#32;` },
    { word: "Two", keys: [` ${address} `], stored: `Two <${address}>&#32;` },
    { word: "Three", keys: [` ${address} `], stored: `Three <${address}>&#32;` },
    { word: "Four", keys: [` ${address}. `], stored: `Four <${address}>.&#32;` },
    { word: "*Five*", keys: [` ${address} `], stored: `*Five <${address}>&#32;*` },
    { word: "*Six*", keys: [` ${address}`, "italic", " "], stored: `*Six <${address}>*&#32;` },
    { word: "Seven", keys: [` ${address}`, "break", "next"], stored: `Seven <${address}>\\\nnext` },
    {
      word: "Eight",
      keys: [" www.x.test/a", "break", "next"],
      stored: "Eight [www.x.test/a](http://www.x.test/a)\\\nnext",
    },
    {
      word: "Nine",
      keys: [` ${address}`, "break", "https://x.test/b"],
      stored: `Nine <${address}>\\\nhttps://x.test/b`,
    },
    { word: "Ten", keys: [` ${address} `, "break"], stored: `Ten <${address}>&#32;` },
  ];
  const shortcuts = new Map([
    ["break", "Shift+Enter"],
    ["italic", "ControlOrMeta+i"],
  ]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec, title: "Blanks after addresses" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openSpec(page, issue.key, "Last.");
    let expected = spec;
    for (const { word, keys, stored } of typed) {
      await placeCaret(page, "after", word.replaceAll("*", ""));
      for (const key of keys) {
        const shortcut = shortcuts.get(key);
        await (shortcut === undefined ? page.keyboard.type(key) : page.keyboard.press(shortcut));
      }
      expected = expected.replace(word, () => stored);
    }
    await expect
      .poll(async () => (await getIssueArtifactText(issue.key, "spec")).markdown)
      .toBe(expected);

    const again = await createIssue({
      force: true,
      project: "CORE",
      spec: expected,
      title: "Read again",
    });
    await openSpec(page, again.key, "Last.");
    const links = documentEditor(page).locator('a[href*="://"]');
    const linked: string[] = typed.map(({ word }) =>
      word === "Eight" ? "http://www.x.test/a" : address
    );
    linked.splice(linked.length - 1, 0, "https://x.test/b");
    await expect(links).toHaveCount(linked.length);
    expect(await links.evaluateAll((all) => all.map((link) => link.getAttribute("href")))).toEqual(
      linked
    );
    await expect(documentEditor(page)).not.toContainText("\\");
    await expect(documentEditor(page)).not.toContainText("&#");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two lines typed into a live document, read back from the server and after a reload.
test("a line that reads as a link's definition with an address in its label stays as typed", async ({
  browser,
}) => {
  const lines = ["[https://a.test]: https://b.test", "[see https://x.test/1]: /u"];
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "First.\n", title: "Definitions" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openSpec(page, issue.key, "First.");
    for (const line of lines) await typeAtEnd(page, line);
    const paragraphs = documentEditor(page).locator("p");
    await expect(paragraphs).toHaveText(["First.", ...lines]);
    await expect
      .poll(async () => (await getIssueArtifactText(issue.key, "spec")).markdown)
      .toBe(`First.\n\n${lines.map((line) => `\\${line}`).join("\n\n")}\n`);

    await page.reload();
    await expect(paragraphs).toHaveText(["First.", ...lines]);
    const { markdown } = await getIssueArtifactText(issue.key, "spec");
    expect((await markdownRoundTrip({ markdown })).markdown).toBe(markdown);
  } finally {
    await context.close();
  }
});
