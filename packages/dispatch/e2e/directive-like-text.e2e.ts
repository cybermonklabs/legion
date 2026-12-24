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
import { documentEditor, openSpec, placeCaretAtEnd, typeAtEnd } from "./editor";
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
    await editor.focus();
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
    await editor.focus();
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
