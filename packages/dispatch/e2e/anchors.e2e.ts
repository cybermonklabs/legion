/** @stack real throwaway readings, never committed */
import { createComment, createIssue, createProject, getArtifactBlocks, getArtifactText } from "./api";
import { documentEditor, installEditorHandles, placeCaret, selectEditorText } from "./editor";
import { inboxPane } from "./inbox-pane";
import { replyRowId } from "./inbox-threads";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const say = (what: string, value: unknown) =>
  console.log(`READING ${JSON.stringify({ what, value })}`);

const CODE = "```js\nconst lantern = 1;\nconst other = 2;\n```";
const DIAGRAM = "```mermaid\ngraph TD\n  Reader --> Writer\n```";
const KINDS = [
  "# Heading",
  "A plain paragraph of words.",
  CODE,
  DIAGRAM,
  "| Colour | Use |\n| --- | --- |\n| Blue | Practice |",
  "> A quote.",
  "- One\n- Two",
  "1. First\n2. Second",
  "- [ ] A task",
  "***",
  ':::callout{#k kind="note" title="T"}\nCallout text.\n:::',
  ":::requirement{#r1}\nIt holds.\n:::",
  ":::ask{#a1}\nWhich one?\n\n- Option A\n- After\n:::",
  ":::plan_task{#t1}\nBuild it.\n:::",
  ':::check{#c1 surface="browser" run="bun run e2e"}\nIt is checked.\n:::',
  "Words with a note[^1].",
  "[^1]: The note.",
];

async function modelAgainstPage(page: Page) {
  return documentEditor(page).evaluate((element) => {
    const root = element.matches(".ProseMirror") ? element : element.querySelector(".ProseMirror");
    const handle = root === null ? undefined : window.__dispatchEditorHandles?.get(root);
    if (handle === undefined) return "UNKNOWN: no handle";
    const kinds: Record<string, number> = {};
    const wrong: string[] = [];
    handle.view.state.doc.descendants((node, pos) => {
      if (!node.isBlock || typeof node.attrs["blockId"] !== "string") return;
      kinds[node.type.name] = (kinds[node.type.name] ?? 0) + 1;
      const drawn = handle.view.nodeDOM(pos) as HTMLElement;
      const id = node.attrs["blockId"];
      const holders = element.querySelectorAll(`[data-block-id="${CSS.escape(id)}"]`).length;
      if (drawn.dataset["blockId"] !== id || holders !== 1) {
        wrong.push(`${node.type.name}: drawn ${drawn.dataset["blockId"]}, held ${id}, on ${holders}`);
      }
    });
    return { kinds, wrong };
  });
}

function boxes(page: Page) {
  return page.evaluate(() => {
    const article = document.querySelector("article.dispatch-doc");
    const from = article?.getBoundingClientRect().top ?? 0;
    return [...document.querySelectorAll<HTMLElement>(".proof-code-block")].map((frame) => {
      const pre = frame.querySelector("pre") as HTMLElement;
      const code = pre.querySelector("code") as HTMLElement;
      const summary = frame.querySelector("summary");
      const read = (element: Element) => {
        const rect = element.getBoundingClientRect();
        const style = getComputedStyle(element);
        return {
          font: `${style.fontSize}/${style.lineHeight}`,
          height: rect.height,
          margin: `${style.marginTop} ${style.marginBottom}`,
          top: rect.top - from,
        };
      };
      const next = frame.nextElementSibling;
      const before = frame.previousElementSibling;
      return {
        after: next === null ? null : next.getBoundingClientRect().top - frame.getBoundingClientRect().bottom,
        before: before === null ? null : frame.getBoundingClientRect().top - before.getBoundingClientRect().bottom,
        code: read(code),
        frame: read(frame),
        pre: read(pre),
        summary: summary === null ? null : read(summary),
      };
    });
  });
}

test("readings", async ({ browser }) => {
  test.setTimeout(240_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: `${KINDS.join("\n\n")}\n`, title: "Every kind" });
  const artifactId = issue.primary_artifact_id;
  const { anchor } = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "const lantern" },
    body: "On the code.",
  });
  if (anchor === null || anchor.block_id === null) throw new Error("no anchor");
  const context = await asUser(browser, "alice", { viewport: { height: 1200, width: 1440 } });
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  try {
    const page = await context.newPage();
    await installEditorHandles(page);
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(
      documentEditor(page).getByRole("img", { exact: true, name: "Rendered Mermaid diagram" })
    ).toBeVisible();
    await page.waitForTimeout(1500);
    say("every kind", await modelAgainstPage(page));
    say("page, id on the frame", await boxes(page));

    const takeIds = () =>
      page.evaluate(() => {
        for (const frame of document.querySelectorAll<HTMLElement>(".proof-code-block")) {
          frame.dataset["was"] = frame.dataset["blockId"];
          delete frame.dataset["blockId"];
        }
      });
    const giveIds = () =>
      page.evaluate(() => {
        for (const frame of document.querySelectorAll<HTMLElement>(".proof-code-block")) {
          frame.dataset["blockId"] = frame.dataset["was"];
          delete frame.dataset["was"];
        }
      });
    await takeIds();
    say("page, no id (as on main)", await boxes(page));
    await giveIds();
    await page.evaluate(() =>
      document.querySelector("article.dispatch-doc")?.parentElement?.setAttribute("data-ask-documents", "")
    );
    await page.waitForTimeout(300);
    say("in a question's document, id on the frame", await boxes(page));
    await takeIds();
    say("in a question's document, no id (as on main)", await boxes(page));
    await giveIds();
    await page.evaluate(() =>
      document.querySelector("[data-ask-documents]")?.removeAttribute("data-ask-documents")
    );

    const offset = () =>
      page.evaluate((id) => {
        const frame = document.querySelector(`.proof-code-block[data-block-id="${CSS.escape(id)}"]`);
        const number = document.querySelector(`[data-block-references="${CSS.escape(id)}"]`);
        if (frame === null || number === null) return "UNKNOWN: not drawn";
        return number.getBoundingClientRect().top - frame.getBoundingClientRect().top;
      }, anchor.block_id as string);
    say("number below its code's top", await offset());
    await placeCaret(page, "after", "const other = 2;");
    await page.keyboard.press("Enter");
    await page.keyboard.type("const third = 3;");
    await placeCaret(page, "after", "A plain paragraph of words.");
    await page.keyboard.press("Enter");
    await page.keyboard.type("A new paragraph above the code.");
    await page.waitForTimeout(1500);
    say("the same after typing in the code and above it", await offset());
    await expect
      .poll(async () => {
        const text = await getArtifactText(artifactId);
        return !text.unsettled && text.markdown.includes("const third = 3;") && text.markdown.includes("above the code.");
      })
      .toBe(true);
    const { markdown } = await getArtifactText(artifactId);
    const stored = (await getArtifactBlocks(artifactId)).filter((block) =>
      markdown.slice(block.from, block.to).startsWith("```")
    );
    say("stored", {
      anchored: anchor.block_id,
      blocks: stored.map((block) => ({ id: block.id, text: markdown.slice(block.from, block.to) })),
    });

    await selectEditorText(page, "const third = 3;");
    await page.keyboard.press("ControlOrMeta+A");
    await page.keyboard.press("ControlOrMeta+C");
    const html = await page.evaluate(async () => {
      const [item] = await navigator.clipboard.read();
      return item === undefined ? "" : await (await item.getType("text/html")).text();
    });
    say("copied code", [...html.matchAll(/<(?:pre|div)[^>]*(?:data-language|proof-)[^>]*>/g)].map((m) => m[0]));
    await placeCaret(page, "after", "Words with a note");
    await page.waitForTimeout(500);
    say("every kind after the edits", await modelAgainstPage(page));
  } finally {
    await context.close();
  }
});

test("pane", async ({ browser }) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `Introduction.\n\n${CODE}\n\n${DIAGRAM}\n\nThe last paragraph.\n`,
    title: "Pane",
  });
  const context = await asUser(browser, "alice", { viewport: { height: 1200, width: 1440 } });
  try {
    for (const quote of ["Introduction", "const lantern", "Reader"]) {
      const root = await createComment(
        issue.key,
        { anchor: { artifact: "spec", quote }, body: `Bob on ${quote}` },
        { login: "bob" }
      );
      await createComment(issue.key, { body: "Which one?", reply_to: root.id });
      await createComment(issue.key, { body: "This one.", reply_to: root.id }, { login: "bob" });
      const page = await context.newPage();
      await page.goto(`/?item=${encodeURIComponent(replyRowId(root.id))}`);
      const pane = inboxPane(page);
      await expect(pane.locator(`[data-id="${root.anchor?.mark_id}"]`).first()).toBeAttached();
      await page.waitForTimeout(4000);
      say(`pane at a comment on ${quote}`, {
        diagrams: await pane.getByRole("img", { exact: true, name: "Rendered Mermaid diagram" }).count(),
        frames: await pane.locator(".proof-code-block").count(),
        held: await pane
          .locator("[data-dispatch-thread-anchor] > [data-block-id]")
          .evaluateAll((found) => found.map((one) => `${one.tagName} ${one.textContent?.slice(0, 20)}`)),
        pres: await pane.locator("pre").count(),
      });
      await page.close();
    }
  } finally {
    await context.close();
  }
});

test("palette", async ({ browser }) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `Introduction.\n\n${CODE}\n\n${DIAGRAM}\n\nThe last paragraph.\n`,
    title: "Palette",
  });
  const context = await asUser(browser, "alice", { viewport: { height: 1200, width: 1440 } });
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(
      documentEditor(page).getByRole("img", { exact: true, name: "Rendered Mermaid diagram" })
    ).toBeVisible();
    for (const [words, asOnMain] of [
      ["Introduction.", false],
      ["const other = 2;", false],
      ["Reader --> Writer", false],
      ["const other = 2;", true],
      ["Reader --> Writer", true],
    ] as const) {
      await placeCaret(page, "after", words);
      if (asOnMain) {
        await page.evaluate(() => {
          for (const frame of document.querySelectorAll<HTMLElement>(".proof-code-block")) delete frame.dataset["blockId"];
        });
      }
      await page.keyboard.press("ControlOrMeta+K");
      await page.waitForTimeout(1500);
      const chip = async () => (await page.getByTestId("search-scope").allInnerTexts()).join(" / ").replaceAll("\n", " ");
      const focus = () => page.evaluate(() => `${document.activeElement?.tagName} ${document.activeElement?.getAttribute("aria-label")} ${document.activeElement?.textContent?.slice(0, 40)}`);
      const read = [await chip(), await focus()];
      await page.keyboard.press("Tab");
      await page.waitForTimeout(500);
      say(`palette with the caret after ${words}${asOnMain ? ", no id as on main" : ""}`, { afterTab: [await chip(), await focus()], read });
      await page.keyboard.press("Escape");
      await page.waitForTimeout(500);
    }
  } finally {
    await context.close();
  }
});
