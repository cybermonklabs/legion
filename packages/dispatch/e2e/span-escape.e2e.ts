/**
 * `**Zed**` that a person types into the spec editor carries the authorship mark the editor puts
 * on typed text. The browser editor writes that mark as a span, and it writes each star inside
 * the span escaped (`<span data-proof="authored" ...>\*\*Zed\*\*</span>`). So both readers read
 * the stars back as text under the mark and not as bold `Zed`: the editor's own markdown import
 * and Go's parse, which is what the server stores.
 *
 * The editor's input rules would take the stars first: the strong rule turns a typed `**Zed**`
 * into bold `Zed` before a writer sees it. So the row takes every input rules plugin off the live
 * editor before it types. Milkdown's one such plugin is keyed `MILKDOWN_CUSTOM_INPUTRULES$`
 * (`customInputRules`, `@milkdown/prose` 7.22.1), and its spec says what it is with
 * `isInputRules`, the flag that prosemirror-inputrules' own `undoInputRule` reads. The row removes
 * each plugin that has this flag.
 *
 * How the row reaches the live editor: the server serves a Vite build, so no hook of this suite is
 * inside it. As `e2e/parse-counting.ts` does, the row rewrites every JavaScript asset the browser
 * asks for as it is served (`rewriteScripts`, `e2e/rewrite-scripts.ts`). The rewrite stores the
 * receiver of each `setBlockMarks` call on the window before the call runs:
 *
 *   handle.setBlockMarks(marks)  ->  (globalThis.__spanEscapeHandle=handle).setBlockMarks(marks)
 *
 * The call itself runs unchanged. `LiveDocumentBody.tsx` makes this call on the editor's handle each
 * time it binds a live editor, so the handle stored is the live spec editor's. The row asserts
 * that the rewrite replaced at least one call and that the stored handle draws the page's document
 * editor, so a build that renames the call fails the row and cannot pass it vacuously.
 *
 * @stack real the spec is the Go server's document, opened over its live socket in the build the
 * server serves, and Go's markdown round-trip route answers what the server would store of the
 * text the browser editor wrote
 */
import { readFileSync } from "node:fs";

import { createIssue, createProject, markdownRoundTrip } from "./api";
import { documentEditor, openSpec, placeCaret } from "./editor";
import { rewriteScripts } from "./rewrite-scripts";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

/** The parts of pmdoc's span escape table this row reads. */
interface SpanEscapeTable {
  readonly marks: readonly { readonly mark: string; readonly attrs: { readonly by: string } }[];
  readonly cases: readonly {
    readonly name: string;
    readonly before: string;
    readonly marked: string;
    readonly after: string;
    readonly rows: readonly { readonly mark: string; readonly markdown: string }[];
  }[];
}

/**
 * The `star` case of `packages/envoy/internal/dispatch/pmdoc/testdata/span-escape.json` under the
 * authorship mark: the paragraph's text before, under and after the mark, the person the mark
 * names (alice, whom the row types as), and the paragraph's line as the editor writes it, its
 * row for `proofAuthored` without the line's end. The Go reader's test
 * (`pmdoc/span_escape_test.go`) and the headless writer's test
 * (`packages/proof-editor/tests/span-escape.test.ts`) hold both writers and both readers to the
 * same table.
 */
function starUnderAuthorship(): {
  after: string;
  before: string;
  by: string;
  line: string;
  typed: string;
} {
  const table = JSON.parse(
    readFileSync(
      new URL("../../envoy/internal/dispatch/pmdoc/testdata/span-escape.json", import.meta.url),
      "utf8"
    )
  ) as SpanEscapeTable;
  const star = table.cases.find((row) => row.name === "star");
  const authorship = table.marks.find((row) => row.mark === "proofAuthored");
  const written = star?.rows.find((row) => row.mark === "proofAuthored");
  if (star === undefined || authorship === undefined || written === undefined) {
    throw new Error("testdata/span-escape.json holds no star case under proofAuthored");
  }
  return {
    after: star.after,
    before: star.before,
    by: authorship.attrs.by,
    line: written.markdown.replace(/\n$/, ""),
    typed: star.marked,
  };
}

const {
  after: AFTER,
  before: BEFORE,
  by: AUTHOR,
  line: WRITTEN_LINE,
  typed: TYPED,
} = starUnderAuthorship();

/** One inline node of a block: its text, the names of its marks, and the person its authorship
 *  mark names (`by`, which the editor draws as `data-by`), or null where no authorship mark is
 *  on it. */
interface Run {
  readonly text: string;
  readonly marks: readonly string[];
  readonly by: string | null;
}

/** The paragraph after alice types: her stars as text under her authorship mark only, not bold. */
const TYPED_PARAGRAPH = {
  type: "paragraph",
  runs: [
    { by: null, marks: [], text: BEFORE },
    { by: AUTHOR, marks: ["proofAuthored"], text: TYPED },
    { by: null, marks: [], text: AFTER },
  ],
};

/** A ProseMirror node of the editor's document, with only the parts this row reads. */
interface CapturedNode {
  readonly type: { readonly name: string };
  readonly text?: string;
  readonly marks: readonly {
    readonly type: { readonly name: string };
    readonly attrs: Readonly<Record<string, unknown>>;
  }[];
  readonly childCount: number;
  readonly firstChild: CapturedNode | null;
  child(index: number): CapturedNode;
}

/** A plugin of the editor's state: its key, and its spec's input-rules flag. */
interface CapturedPlugin {
  readonly key: string;
  readonly spec: { readonly isInputRules?: boolean };
}

/** The editor's state, with only the parts this row reads. */
interface CapturedState {
  readonly doc: CapturedNode;
  readonly plugins: readonly CapturedPlugin[];
  reconfigure(config: { plugins: readonly CapturedPlugin[] }): CapturedState;
}

/** The live editor's handle (`ProofEditorHandle`), with only the parts this row uses. */
interface CapturedHandle {
  readonly view: {
    readonly dom: Element;
    readonly isDestroyed: boolean;
    readonly state: CapturedState;
    updateState(state: CapturedState): void;
  };
  getMarkdown(): string;
  setMarkdown(markdown: string): void;
}

declare global {
  interface Window {
    /** The receiver of the latest `setBlockMarks` call (`capturingHandles`). */
    __spanEscapeHandle?: CapturedHandle;
  }
}

/** A `setBlockMarks` call on a plain name: `handle.setBlockMarks(` as `LiveDocumentBody.tsx` writes
 *  it when it binds an editor, and `c.setBlockMarks(` or `(e=b.current)==null||e.setBlockMarks(`
 *  as the build's minifier writes that call and the optional call of its effect. A name that
 *  follows `.`, `#`, a letter, a digit, `_` or `$` is a member or part of a longer name, so the
 *  rewrite leaves `a.b.setBlockMarks(` alone. It also leaves the method's definition,
 *  `setBlockMarks(marks) {`, alone, because no name and `.` come before it. */
const SET_BLOCK_MARKS_CALL = /(?<![.\w$#])([A-Za-z_$][\w$]*)\.setBlockMarks\(/g;

/** `source` with the receiver of each `setBlockMarks` call stored on the window before the call
 *  runs, and the number of calls rewritten. The call itself runs unchanged. */
function capturingHandles(source: string): { code: string; rewritten: number } {
  let rewritten = 0;
  const code = source.replace(SET_BLOCK_MARKS_CALL, (_call, receiver: string) => {
    rewritten += 1;
    return `(globalThis.__spanEscapeHandle=${receiver}).setBlockMarks(`;
  });
  return { code, rewritten };
}

/** The first block of the captured editor's document: its type and its inline nodes (`Run`). */
function firstBlock(page: Page): Promise<{ type: string; runs: Run[] }> {
  return page.evaluate(() => {
    const block = window.__spanEscapeHandle?.view.state.doc.firstChild;
    if (block === undefined || block === null) {
      throw new Error("the captured editor holds no block");
    }
    const runs: Run[] = [];
    for (let index = 0; index < block.childCount; index += 1) {
      const child = block.child(index);
      const authored = child.marks.find((mark) => mark.type.name === "proofAuthored");
      runs.push({
        by: authored === undefined ? null : String(authored.attrs.by),
        marks: child.marks.map((mark) => mark.type.name),
        text: child.text ?? "",
      });
    }
    return { runs, type: block.type.name };
  });
}

// SLOW(>=2s): a live spec in a browser that rewrites each script as it is served, typed into key
// by key, then read back through the editor's own import and through Go's round-trip route.
test("**Zed** typed into the spec editor without its input rules is written escaped inside its authorship span, and reads back as the same literal text in the browser and in Go", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `${BEFORE}${AFTER}\n`,
    title: "Stars typed under an authorship mark",
  });
  const context = await asUser(browser, "alice");
  try {
    const rewritten = await rewriteScripts(context, capturingHandles);
    const page = await context.newPage();
    await openSpec(page, issue.key, `${BEFORE}${AFTER}`);

    // The rewrite reached the build's calls, and the handle it stored draws the live spec editor.
    expect(rewritten(), "no script the page loaded held a setBlockMarks call").toBeGreaterThan(0);
    const editor = documentEditor(page);
    await expect
      .poll(() =>
        editor.evaluate((dom) => {
          const view = window.__spanEscapeHandle?.view;
          return view !== undefined && view.dom === dom && !view.isDestroyed;
        })
      )
      .toBe(true);

    // Every input rules plugin goes, and none is left to take the stars.
    const inputRules = await page.evaluate(() => {
      const handle = window.__spanEscapeHandle;
      if (handle === undefined) throw new Error("no editor handle was captured");
      const { view } = handle;
      const rules = view.state.plugins.filter((plugin) => plugin.spec.isInputRules === true);
      view.updateState(
        view.state.reconfigure({
          plugins: view.state.plugins.filter((plugin) => !rules.includes(plugin)),
        })
      );
      return {
        left: view.state.plugins.filter((plugin) => plugin.spec.isInputRules === true).length,
        removed: rules.map((plugin) => plugin.key),
      };
    });
    await test.info().attach("input rules removed", {
      body: JSON.stringify(inputRules.removed),
      contentType: "application/json",
    });
    expect(inputRules.removed.length, "the editor held no input rules plugin").toBeGreaterThan(0);
    expect(inputRules.left).toBe(0);

    await placeCaret(page, "before", AFTER);
    await page.keyboard.type(TYPED);
    await expect(editor).toContainText(`${BEFORE}${TYPED}${AFTER}`);
    // The stars are text under alice's authorship mark and under no other mark: no rule made
    // them bold.
    await expect.poll(() => firstBlock(page)).toEqual(TYPED_PARAGRAPH);
    await expect(editor.locator("strong")).toHaveCount(0);

    const markdown = await page.evaluate(() => {
      const handle = window.__spanEscapeHandle;
      if (handle === undefined) throw new Error("no editor handle was captured");
      return handle.getMarkdown();
    });
    await test.info().attach("markdown", { body: markdown, contentType: "text/plain" });
    expect(markdown).toContain(WRITTEN_LINE);
    expect(markdown).not.toContain(TYPED);

    // Go reads the text back and writes it again as the same bytes, the stars still escaped
    // between the span's two tags: what the server would store is what the editor wrote.
    const stored = (await markdownRoundTrip({ markdown })).markdown;
    await test.info().attach("Go read-back", { body: stored, contentType: "text/plain" });
    expect(stored).toBe(markdown);

    // The editor's own import reads the text back as the paragraph alice typed: the stars as
    // text under her authorship mark only. `setMarkdown` puts a new document in place of the
    // typed one, so the block read next comes from the markdown and not from what was typed.
    const replaced = await page.evaluate((text) => {
      const handle = window.__spanEscapeHandle;
      if (handle === undefined) throw new Error("no editor handle was captured");
      const before = handle.view.state.doc;
      handle.setMarkdown(text);
      return handle.view.state.doc !== before;
    }, markdown);
    expect(replaced, "setMarkdown left the typed document in place").toBe(true);
    const readBack = await firstBlock(page);
    await test.info().attach("browser read-back", {
      body: JSON.stringify(readBack, null, 2),
      contentType: "application/json",
    });
    expect(readBack).toEqual(TYPED_PARAGRAPH);
  } finally {
    await context.close();
  }
});
