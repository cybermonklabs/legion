/** @stack real pastes into the live document */
import { createIssue, createProject } from "./api";
import { actionBar, documentEditor, paste, selectEditorText } from "./editor";
import { expect, test } from "./test";
import { asUser } from "./users";

// The live document editor's plain-text paste (`parsePlainText` in
// packages/proof-editor/src/clipboard-paste.ts) reads the editor's parser, uncaught, for every
// text/plain paste. A parse that throws once it has opened the document leaves that parser's stack
// open, so a parser kept after it would break the next, perfectly ordinary paste in the same
// document too, for the rest of the session. The throw comes from a text runner of the page
// editor's own schema, reached through the editor's test handle (`window.__dispatchEditorHandles`,
// web/src/features/doc/editor.ts), and is put back before the next paste.
const REFUSED = "The host refuses this paste.";

test("a refused paste no longer breaks the next paste in the live document", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Intro text.",
    title: "Paste recovery",
  });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.addInitScript(() => {
      window.__dispatchEditorHandles = new WeakMap();
    });
    await page.goto(`/issues/${issue.key}`);
    const editor = documentEditor(page);
    await expect
      .poll(() => editor.evaluate((dom) => window.__dispatchEditorHandles?.has(dom) === true), {
        message: "the document editor registers its test handle",
      })
      .toBe(true);
    await selectEditorText(page, "text.");
    await page.keyboard.press("ArrowRight");
    await expect(actionBar(page)).toBeHidden();

    const refusal = await editor.evaluateHandle((dom, text) => {
      const handle = window.__dispatchEditorHandles?.get(dom);
      if (handle === undefined) throw new Error("the document editor has no test handle");
      const spec = handle.view.state.schema.nodes.text.spec;
      const parse = spec.parseMarkdown;
      const control = {
        refusals: 0,
        restore: () => {
          spec.parseMarkdown = parse;
        },
      };
      spec.parseMarkdown = {
        ...parse,
        runner: (...args: unknown[]) => {
          const node = args[1];
          if (typeof node === "object" && node !== null && "value" in node && node.value === text) {
            control.refusals += 1;
            throw new Error("The host refused a text runner.");
          }
          return parse.runner(...args);
        },
      };
      return control;
    }, REFUSED);
    let refusals: number;
    try {
      await paste(page, { html: "", text: REFUSED });
    } finally {
      refusals = await refusal.evaluate((control) => {
        control.restore();
        return control.refusals;
      });
    }
    expect(refusals, "the paste reaches the editor schema's refusing runner").toBe(1);

    await paste(page, { html: "", text: "Fixed two bugs" });
    await expect(editor).toContainText("Fixed two bugs");
  } finally {
    await alice.close();
  }
});
