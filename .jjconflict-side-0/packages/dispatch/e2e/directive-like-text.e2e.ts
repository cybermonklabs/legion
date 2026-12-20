/**
 * A line a person types that reads like a text directive, `:0{x}`, reads back as typed after a
 * reload, and stays editable.
 *
 * Both readers of a stored text refuse a paragraph line that, past the whitespace it opens with,
 * starts with a colon, a character a directive's name can start with, and holds a `{`. So each
 * writer escapes that colon: the browser editor's, which writes a priority's description, and
 * Go's, which stores a document from its tree. A description the server cannot read is drawn
 * read-only with a line that says so (`PriorityDescription.tsx`); a document's text the server
 * cannot read is one an upload of that same text is refused.
 *
 * @stack real a priority's description and a document's text are saved to the Go server and read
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
import { documentEditor, openSpec, placeCaretAtEnd, typeAtEnd } from "./editor";
import { expect, test } from "./test";
import { asUser } from "./users";

/** The line both rows type. */
const LINE = ":0{x}";

/** The same line after a no-break space, which both readers trim before they read a line. */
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

    // A paragraph of its own after the first, written when the editor is left.
    await placeCaretAtEnd(editor);
    await page.keyboard.press("Enter");
    await page.keyboard.type(LINE);
    await expect(editor.locator("p")).toHaveText(["Why it matters.", LINE]);
    await editor.blur();
    await expect.poll(async () => (await stored())?.description ?? "").toContain("0{x}");

    // The page loaded again draws the server's text: the line as typed, in an editor that takes
    // edits, with no line that says the server cannot read it.
    await page.reload();
    await expect(editor.locator("p")).toHaveText(["Why it matters.", LINE]);
    await expect(page.getByText(NOT_MARKDOWN)).toHaveCount(0);
    await expect(editor).toHaveAttribute("contenteditable", "true");
    expect((await stored())?.description_tree_exact).toBe(true);

    // A second edit of the same line saves and reads back as well.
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
// reload.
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
    // toHaveText reads a no-break space as a space, so the texts are compared as they are.
    expect(await paragraphs.allTextContents()).toEqual(["First paragraph.", LINE, SPACED]);
    // The text the server stored is one it takes whole again: an upload of it stores it unchanged.
    const { markdown } = await getIssueArtifactText(issue.key, "spec");
    expect((await markdownRoundTrip({ markdown })).markdown).toBe(markdown);
  } finally {
    await context.close();
  }
});
