/** @stack real two signed-in readers' carets over `/ws/doc` in the issue's written spec on the one
 *  issue page */
import { createIssue, createProject } from "./api";
import { documentEditor, installEditorHandles, mountedEditorHandle, placeCaret } from "./editor";
import { nextFrames } from "./frames";
import { rewriteScripts } from "./rewrite-scripts";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const PROJECT = "CARET";
const STATEMENT = "r-plain";
const WORDS = "Tworeaderseditthisstatementwhoselinerunstotheendofthebox";

async function seedSharedStatement(): Promise<string> {
  await createProject({ key: PROJECT, name: "Shared carets" });
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    spec: [
      "# A statement two readers edit at once",
      "",
      "## Requirements",
      "",
      `:::requirement{#${STATEMENT}}`,
      WORDS.repeat(6),
      ":::",
      "",
    ].join("\n"),
    title: "An issue whose statement two readers edit",
  });
  return issue.key;
}

async function openWrittenSpec(page: Page, key: string): Promise<Locator> {
  await page.setViewportSize({ height: 900, width: 1280 });
  await installEditorHandles(page);
  await page.goto(`/issues/${key}/spec?conversation=tree&issue_page=new`);
  await expect(
    page.locator("[data-identity-block]"),
    "the address did not open the one issue page"
  ).toHaveCount(1);
  const editor = documentEditor(page);
  await expect(
    page.locator("#issue-spec-panel").getByRole("textbox", { name: "Document editor" }),
    "the Spec tab draws no written document"
  ).toBeVisible();
  await expect(editor).toContainText(WORDS);
  await expect(editor, "the written document takes no typing").toHaveAttribute(
    "contenteditable",
    "true"
  );
  await expect(
    page.locator('[data-tree-view="spec"]'),
    "the Spec tab draws the tree's view, not the written document"
  ).toHaveCount(0);
  return editor;
}

function statementOf(editor: Locator): Locator {
  return editor.locator(`[data-block-id="${STATEMENT}"]`);
}

function caretAgainstFirstLine(
  page: Page,
  words: string
): Promise<{ caret: number | null; firstLineEnd: number; length: number }> {
  return page.evaluate((start) => {
    const editable = document.activeElement?.closest('[contenteditable="true"]');
    if (editable === null || editable === undefined) throw new Error("no editor holds the focus");
    const walker = document.createTreeWalker(editable, NodeFilter.SHOW_TEXT);
    let text: Node | null = walker.nextNode();
    while (text !== null && !(text.textContent ?? "").startsWith(start)) text = walker.nextNode();
    if (text === null) throw new Error(`the editor draws no text that starts with ${start}`);
    const found = text;
    const length = found.textContent?.length ?? 0;
    const top = (index: number) => {
      const range = document.createRange();
      range.setStart(found, index);
      range.setEnd(found, index + 1);
      return range.getBoundingClientRect().top;
    };
    const first = top(0);
    let firstLineEnd = 1;
    while (firstLineEnd < length && top(firstLineEnd) === first) firstLineEnd += 1;
    const selection = getSelection();
    const caret = selection?.anchorNode === found ? selection.anchorOffset : null;
    return { caret, firstLineEnd, length };
  }, words);
}

function textBetweenCaretAndWords(
  editor: Locator,
  name: string,
  words: string
): Promise<string | null> {
  return editor.evaluate(
    (root, { name, words }) => {
      const label = Array.from(root.querySelectorAll(".proof-collab-cursor__label")).find(
        (element) => element.textContent === name
      );
      const caret = label?.closest(".ProseMirror-yjs-cursor");
      if (caret === null || caret === undefined) return null;
      let between = "";
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      for (let text = walker.nextNode(); text !== null; text = walker.nextNode()) {
        if (text.parentElement?.isContentEditable !== true) continue;
        const content = text.textContent ?? "";
        const followsCaret =
          (caret.compareDocumentPosition(text) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0;
        if (content.startsWith(words)) return followsCaret ? between : null;
        if (followsCaret) between += content;
      }
      return null;
    },
    { name, words }
  );
}

async function holdTheBuildsHandBacks(page: Page): Promise<() => number> {
  const rewritten = await rewriteScripts(page.context(), (source, url) => {
    if (/\.worker-[^/]+\.js$/.test(new URL(url).pathname)) return { code: source, rewritten: 0 };
    const definition =
      /function\s+([$\w]+)\(\)\{const\{promise:([$\w]+),resolve:([$\w]+)\}=Promise\.withResolvers\(\);return setTimeout\(\3,0\),\2\}/.exec(
        source
      );
    const symbol = definition?.[1];
    if (symbol === undefined) return { code: source, rewritten: 0 };
    const name = symbol.replace(/[$]/g, "\\$&");
    const call = `await ${name}\\(\\)`;
    let count = 0;
    let code = source.replace(
      new RegExp(`${call},([\\w$]+)\\.composing&&!\\1\\.isDestroyed`, "g"),
      (site) => {
        count += 1;
        return site.replace(
          new RegExp(call),
          `await globalThis.__holdBuildHandBack("adopt",()=>${symbol}())`
        );
      }
    );
    code = code.replace(
      new RegExp(
        `${call},!([\\w$]+)\\)\\|\\|([\\w$]+)\\.awareness&&\\([^;{}]*?\\.setLocalStateField\\("user",[^;{}]*?${call}`,
        "g"
      ),
      (site) => {
        let position = 0;
        return site.replace(new RegExp(call, "g"), () => {
          count += 1;
          const phase = position++ === 0 ? "before-cursors" : "after-cursors";
          return `await globalThis.__holdBuildHandBack("${phase}",()=>${symbol}())`;
        });
      }
    );
    return { code, rewritten: count };
  });
  await page.addInitScript(() => {
    const held: { phase: string; run: () => void }[] = [];
    let holding = true;
    const report = () => {
      document.documentElement.dataset.heldHandBackPhases = JSON.stringify(
        held.map((handBack) => handBack.phase)
      );
    };
    Object.assign(window, {
      __holdBuildHandBack: (phase: string, task: () => Promise<void>) => {
        if (!holding) return task();
        const { promise, resolve, reject } = Promise.withResolvers<void>();
        held.push({ phase, run: () => void task().then(resolve, reject) });
        report();
        return promise;
      },
    });
    const run = (count: number) => {
      for (const handBack of held.splice(0, count)) handBack.run();
      report();
    };
    document.addEventListener("run-hand-backs", (event) => {
      run(event instanceof CustomEvent ? Number(event.detail) : 0);
    });
    document.addEventListener("let-hand-backs-go", () => {
      holding = false;
      run(held.length);
    });
  });
  return rewritten;
}

async function heldHandBackPhases(page: Page): Promise<string> {
  return page.evaluate(() => document.documentElement.dataset.heldHandBackPhases ?? "[]");
}

async function runHandBack(page: Page, next: string, message: string): Promise<void> {
  await page.evaluate(() => {
    document.dispatchEvent(new CustomEvent("run-hand-backs", { detail: 1 }));
  });
  await expect.poll(() => heldHandBackPhases(page), { message }).toBe(JSON.stringify([next]));
}

// SLOW(>=2s): a spec written, two readers' contexts each loading the Spec tab, a caret moved.
test("a collaborator's caret label near a line's end hangs back inside the written spec's editor", async ({
  browser,
}) => {
  const key = await seedSharedStatement();
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");
  try {
    const alicePage = await alice.newPage();
    const bobPage = await bob.newPage();
    const aliceEditor = await openWrittenSpec(alicePage, key);
    const bobEditor = await openWrittenSpec(bobPage, key);
    await mountedEditorHandle(alicePage);
    await mountedEditorHandle(bobPage);
    await placeCaret(bobPage, "before", WORDS, statementOf(bobEditor));
    await bobPage.keyboard.press("End");
    await bobPage.keyboard.press("ArrowLeft");
    const label = aliceEditor.locator(".proof-collab-cursor__label", { hasText: "bob" });
    await expect(label, "alice's editor draws no caret of bob's").toBeVisible();
    const readLabel = () =>
      label.evaluate((element) => {
        const box = element.closest('[role="textbox"]');
        if (box === null) throw new Error("bob's caret label stands in no editor");
        const bar = element.parentElement?.getBoundingClientRect();
        if (bar === undefined) throw new Error("bob's caret label stands on no caret");
        const edges = ({ bottom, left, right, top }: DOMRect) => ({ bottom, left, right, top });
        return {
          box: edges(box.getBoundingClientRect()),
          caret: bar.left + bar.width / 2,
          label: {
            ...edges(element.getBoundingClientRect()),
            clientWidth: element.clientWidth,
            scrollWidth: element.scrollWidth,
            text: element.textContent,
            width: element.getBoundingClientRect().width,
          },
          sideways: document.documentElement.scrollWidth - document.documentElement.clientWidth,
        };
      });
    await expect
      .poll(
        async () => {
          const near = await readLabel();
          return near.caret + near.label.width > near.box.right;
        },
        { message: "bob's caret never stood so near a line's end that his label would pass it" }
      )
      .toBe(true);
    await nextFrames(alicePage);
    const drawn = await readLabel();
    expect(
      drawn.sideways,
      "alice's page scrolls sideways while bob's caret stands near a line's end"
    ).toBeLessThanOrEqual(0);
    expect(
      {
        bottom: drawn.label.bottom <= drawn.box.bottom,
        left: drawn.label.left >= drawn.box.left,
        right: drawn.label.right <= drawn.box.right,
        top: drawn.label.top >= drawn.box.top,
      },
      `bob's label (${JSON.stringify(drawn.label)}) passes an edge of alice's editor (${JSON.stringify(drawn.box)})`
    ).toEqual({ bottom: true, left: true, right: true, top: true });
    expect(drawn.label.text, "bob's label does not read his name").toBe("bob");
    expect(drawn.label.scrollWidth, "bob's label cuts his name short").toBeLessThanOrEqual(
      drawn.label.clientWidth
    );
  } finally {
    await bob.close();
    await alice.close();
  }
});

// SLOW(>=2s): a spec written, two readers' contexts each loading the Spec tab, one build held.
test("End pressed on a caret a collaborator's caret shares as the written spec's editor installs collaborators' carets takes the caret to the line's end", async ({
  browser,
}) => {
  const key = await seedSharedStatement();
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");
  try {
    const alicePage = await alice.newPage();
    const aliceEditor = await openWrittenSpec(alicePage, key);
    await mountedEditorHandle(alicePage);
    await placeCaret(alicePage, "before", WORDS, statementOf(aliceEditor));
    const bobPage = await bob.newPage();
    const rewrittenBuildHandBacks = await holdTheBuildsHandBacks(bobPage);
    const bobEditor = await openWrittenSpec(bobPage, key);
    expect(
      rewrittenBuildHandBacks(),
      "bob's page did not load the three editor build hand-back sites"
    ).toBe(3);
    await expect
      .poll(() => heldHandBackPhases(bobPage), {
        message: "bob's editor holds no hand-back before its binding adopts the document",
      })
      .toBe('["adopt"]');
    await placeCaret(bobPage, "before", WORDS, statementOf(bobEditor));
    await runHandBack(
      bobPage,
      "before-cursors",
      "bob's editor did not hand back before it installs collaborators' carets"
    );
    await runHandBack(
      bobPage,
      "after-cursors",
      "bob's editor did not hand back after it installed collaborators' carets"
    );
    await bobPage.keyboard.press("End");
    await bobPage.evaluate(() => {
      document.dispatchEvent(new CustomEvent("let-hand-backs-go"));
    });
    const read = await caretAgainstFirstLine(bobPage, WORDS);
    expect(read.firstLineEnd, "the statement's first line draws all of it").toBeLessThan(
      read.length
    );
    expect(read.caret, "End stopped past alice's caret, before the line's end").toBe(
      read.firstLineEnd
    );
    await expect(
      bobEditor.locator(".proof-collab-cursor__label", { hasText: "alice" }),
      "bob's editor draws no caret of alice's once his caret left hers"
    ).toBeVisible();
    await alicePage.keyboard.press("ArrowRight");
    await expect
      .poll(() => textBetweenCaretAndWords(bobEditor, "alice", WORDS), { timeout: 10_000 })
      .not.toBe("");
    expect(
      await textBetweenCaretAndWords(bobEditor, "alice", WORDS),
      "alice's caret does not stand where bob's stood before End, at the statement's start"
    ).toBe("");
  } finally {
    await bob.close();
    await alice.close();
  }
});
