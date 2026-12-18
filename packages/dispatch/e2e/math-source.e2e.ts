/** @stack real Two real browser clients edit the same stored document and the actual CLI reads its bytes.
 *  A recording cannot apply or persist either browser's source edits. */

import { mkdirSync } from "node:fs";
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { createIssue, createProject, getArtifactText, listComments } from "./api";
import { runDispatch } from "./dispatch-cli";
import { documentEditor, markSpan, openSpec, placeCaret, selectTextIn } from "./editor";
import { expect, test } from "./test";
import { asUser } from "./users";

const forms = fixture("math-release");

/** The members of the served ProseMirror view that the link row calls inside the page. The e2e
 *  program does not depend on the editor's packages, so the shape is written here. */
interface ServedEditorView {
  readonly state: {
    readonly selection: { readonly from: number; readonly to: number };
    readonly schema: {
      readonly marks: { readonly link: { create(attrs: { href: string }): unknown } };
    };
    readonly tr: { addMark(from: number, to: number, mark: unknown): unknown };
  };
  dispatch(tr: unknown): void;
}
const source = "e^{i\\pi} + 1 = 0";
/** `source` once the first row's `dispatch doc-edit` has replaced the `i\pi` inside it. */
const editedSource = "e^{i\\theta} + 1 = 0";
const marked = "[see $x_{linked}$ now](https://example.com/a) and **strong $y_{bold}$**.";

test.skip(process.env.DISPATCH_TEST_CREATE_STAGED !== "1", "requires the staged math server");

// Read the server's actual stored Markdown, not the editor's serializer or a request mock.
test("prose edits keep formula bytes and math source edits reach a second browser", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    title: "Math collaboration",
    spec: `${forms.markdown}\n${marked}\n`,
  });
  const home = testInfo.outputPath("cli-home");
  mkdirSync(home, { recursive: true });
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");
  try {
    const first = await alice.newPage();
    const second = await bob.newPage();
    await openSpec(first, issue.key, "Math forms begin.");
    await openSpec(second, issue.key, "Math forms begin.");
    const initial = (await getArtifactText(issue.primary_artifact_id)).markdown;
    expect(initial).toContain(source);
    await placeCaret(first, "after", "Math forms begin.");
    await first.keyboard.type(" Adjacent prose.");
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toBe(initial.replace("Math forms begin.", "Math forms begin. Adjacent prose."));
    await expect(documentEditor(second)).toContainText("Adjacent prose.");
    const math = documentEditor(first).locator('[data-math="inline"]').first();
    await math.locator("[data-math-preview]").click();
    await expect(math.locator("[data-math-source]")).toBeVisible();
    await placeCaret(first, "after", source, math.locator("[data-math-source]"));
    await first.keyboard.type("+z_2");
    const peer = documentEditor(second).locator('[data-math="inline"]').first();
    await expect(peer.locator("annotation")).toHaveText(`${source}+z_2`);
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toContain(`$${source}+z_2$`);
    // The same node moves from valid to invalid and back, without replacing nearby prose.
    await first.keyboard.type("{");
    await expect(math).toHaveAttribute("data-math-state", "error");
    await expect(peer).toHaveAttribute("data-math-state", "error");
    await expect(peer.locator("[data-math-source]")).toBeVisible();
    await expect(peer.locator("[data-math-error]")).not.toBeEmpty();
    await first.keyboard.press("Backspace");
    await expect(peer).toHaveAttribute("data-math-state", "ready");
    await expect(peer.locator("[data-math-error]")).toBeEmpty();
    await placeCaret(first, "after", "Math forms end.");
    await expect(math.locator("[data-math-source]")).toBeHidden();
    await expect(math.locator("math")).toBeVisible();
    await expect(documentEditor(second)).toContainText("Math forms end.");
    const edit = await runDispatch(
      [
        "doc-edit",
        "--issue",
        issue.key,
        "--artifact",
        "spec",
        "--ops-json",
        JSON.stringify([
          {
            op: "replace",
            find: "\\sum_{i=1}^{n} a_i",
            with: "\\sum_{i=1}^{n} a_i + \\text{CORE-1} + \\$5",
          },
        ]),
      ],
      home
    );
    expect(edit.code, edit.stdout + edit.stderr).toBe(0);
    await expect(
      documentEditor(second).locator('[data-math="block"]').first().locator("annotation")
    ).toHaveText("\\sum_{i=1}^{n} a_i + \\text{CORE-1} + \\$5");
    // A replace whose find lies inside an inline formula's source is taken too: it edits that
    // source literally, as the display replace above does, and reaches the second browser.
    const inlineEdit = await runDispatch(
      [
        "doc-edit",
        "--issue",
        issue.key,
        "--artifact",
        "spec",
        "--ops-json",
        JSON.stringify([{ op: "replace", find: "i\\pi", with: "i\\theta" }]),
      ],
      home
    );
    expect(inlineEdit.code, inlineEdit.stdout + inlineEdit.stderr).toBe(0);
    await expect(peer.locator("annotation")).toHaveText(`${editedSource}+z_2`);
    const expected = initial
      .replace("Math forms begin.", "Math forms begin. Adjacent prose.")
      .replace(`$${source}$`, `$${editedSource}+z_2$`)
      .replace("\\sum_{i=1}^{n} a_i", "\\sum_{i=1}^{n} a_i + \\text{CORE-1} + \\$5");
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toBe(expected);
    const read = await runDispatch(["doc-read", "--issue", issue.key], home);
    expect(read.code, read.stdout + read.stderr).toBe(0);
    expect(read.stdout.startsWith(expected)).toBe(true);
    await testInfo.attach("stored-math-cli.txt", {
      body: [edit, inlineEdit, read].map((run) => run.stdout + run.stderr).join(""),
      contentType: "text/plain",
    });
    const linked = documentEditor(first).locator('a[href="https://example.com/a"]');
    await expect(linked).toHaveCount(1);
    await expect(linked.locator("annotation")).toHaveText("x_{linked}");
    await expect(documentEditor(second).locator("strong annotation")).toHaveText("y_{bold}");
    await linked.locator("[data-math-preview]").click();
    await placeCaret(first, "after", "x_{linked}", linked.locator("[data-math-source]"));
    await first.keyboard.type("+1");
    const editedMarked = marked.replace("$x_{linked}$", "$x_{linked}+1$");
    let saved = expected.replace(marked, editedMarked);
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toBe(saved);
    await second.reload();
    await expect(documentEditor(second).locator('a[href="https://example.com/a"]')).toHaveCount(1);
    await expect(
      documentEditor(second).locator('a[href="https://example.com/a"] annotation')
    ).toHaveText("x_{linked}+1");
    await expect(documentEditor(second).locator("strong annotation")).toHaveText("y_{bold}");
    let previous = editedMarked;
    for (const replacement of [
      editedMarked.replace("https://example.com/a", "https://example.com/updated"),
      "see $x_{linked}+1$ now and strong $y_{bold}$.",
    ]) {
      const update = await runDispatch(
        [
          "doc-edit",
          "--issue",
          issue.key,
          "--artifact",
          "spec",
          "--ops-json",
          JSON.stringify([{ op: "replace", find: previous, with: replacement }]),
        ],
        home
      );
      expect(update.code, update.stdout + update.stderr).toBe(0);
      saved = saved.replace(previous, replacement);
      await expect
        .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
        .toBe(saved);
      previous = replacement;
    }
    await second.reload();
    await expect(documentEditor(second)).toContainText("see ");
    await expect(documentEditor(second).locator('a[href^="https://example.com/"]')).toHaveCount(0);
    await expect(documentEditor(second).locator("strong [data-math]")).toHaveCount(0);
    await expect(
      documentEditor(second).locator("annotation").filter({ hasText: "x_{linked}+1" })
    ).toHaveText("x_{linked}+1");
    const finalRead = await runDispatch(["doc-read", "--issue", issue.key], home);
    expect(finalRead.code, finalRead.stdout + finalRead.stderr).toBe(0);
    expect(finalRead.stdout.startsWith(saved)).toBe(true);
    await testInfo.attach("stored-math-marks-cli.txt", {
      body: finalRead.stdout,
      contentType: "text/plain",
    });
    // Erasing source is a real edit, not a Markdown replacement of the surrounding paragraph.
    const inlineSource = math.locator("[data-math-source]");
    await math.locator("[data-math-preview]").click();
    await selectTextIn(first, inlineSource, `${editedSource}+z_2`);
    await first.keyboard.press("Backspace");
    await expect(inlineSource).toHaveText("");
    saved = saved.replace(`$${editedSource}+z_2$`, "");
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toBe(saved);
    await placeCaret(first, "after", "Math forms end.");
    await expect(documentEditor(first).locator('[data-math="inline"]')).toHaveCount(3);
    await expect(documentEditor(second).locator('[data-math="inline"]')).toHaveCount(3);
    const display = documentEditor(first).locator('[data-math="block"]').first();
    const displaySource = "\\sum_{i=1}^{n} a_i + \\text{CORE-1} + \\$5";
    await display.locator("[data-math-preview]").click();
    await selectTextIn(first, display.locator("[data-math-source]"), displaySource);
    await first.keyboard.press("Backspace");
    saved = saved.replace(`$$\n${displaySource}\n$$`, () => "$$\n$$");
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toBe(saved);
    await placeCaret(first, "after", "Math forms end.");
    await second.reload();
    await expect(documentEditor(second).locator('[data-math="inline"]')).toHaveCount(3);
    await expect(
      documentEditor(second).locator('[data-math="block"]').first().locator("[data-math-source]")
    ).toHaveText("");
    const erasedRead = await runDispatch(["doc-read", "--issue", issue.key], home);
    expect(erasedRead.code, erasedRead.stdout + erasedRead.stderr).toBe(0);
    expect(erasedRead.stdout.startsWith(saved)).toBe(true);
    await testInfo.attach("stored-erased-math-cli.txt", {
      body: erasedRead.stdout,
      contentType: "text/plain",
    });
  } finally {
    await alice.close();
    await bob.close();
  }
});

// SLOW(>=2s): a document saved through the live editor and read by the actual CLI.
test("percent formulas and a \\text group holding dollars keep every source byte through adjacent prose edits", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const markdown =
    "Before $a % b$ after.\n\nBelow $50% off$ beside.\n\nThen $\\text{if $x>0$}$ holds.\n";
  const issue = await createIssue({
    project: "CORE",
    title: "One-line percent formula source",
    spec: markdown,
  });
  const home = testInfo.outputPath("cli-home");
  mkdirSync(home, { recursive: true });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openSpec(page, issue.key, "Before");
    const formulas = documentEditor(page).locator("[data-math='inline']");
    await expect(formulas).toHaveCount(3);
    await expect(formulas.locator("[data-math-source]")).toHaveText([
      "a % b",
      "50% off",
      "\\text{if $x>0$}",
    ]);
    expect((await getArtifactText(issue.primary_artifact_id)).markdown).toBe(markdown);
    await selectTextIn(page, documentEditor(page), "Before");
    await page.keyboard.type("Earlier");
    await selectTextIn(page, documentEditor(page), "Below");
    await page.keyboard.type("Under");
    await selectTextIn(page, documentEditor(page), "Then");
    await page.keyboard.type("Now");
    const saved = markdown
      .replace("Before", "Earlier")
      .replace("Below", "Under")
      .replace("Then", "Now");
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toBe(saved);
    const read = await runDispatch(["doc-read", "--issue", issue.key], home);
    expect(read.code, read.stdout + read.stderr).toBe(0);
    expect(read.stdout.startsWith(saved)).toBe(true);
    await testInfo.attach("stored-percent-formulas-cli.txt", {
      body: read.stdout + read.stderr,
      contentType: "text/plain",
    });
  } finally {
    await alice.close();
  }
});

// A comment whose quote lies inside an inline formula's source is refused in words that name the
// formula (the route answers it 400 INVALID_ANCHOR) and stores nothing; one whose quote holds the
// formula's whole source and the words beside it is taken, quotes that source, and the editor
// draws its mark around the formula.
// SLOW(>=2s): two runs of the actual CLI, each a Bun process of its own, and a spec that draws math.
test("a comment quote inside an inline formula is refused naming it, and one holding it whole is taken", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Math anchors", spec: forms.markdown });
  const home = testInfo.outputPath("cli-home");
  mkdirSync(home, { recursive: true });
  const transcript: string[] = [];
  const comment = async (quote: string) => {
    const args = [
      "comment",
      "--issue",
      issue.key,
      "--artifact",
      "spec",
      "--quote",
      quote,
      "--body",
      "Why this form?",
    ];
    const answer = await runDispatch(args, home);
    transcript.push(
      `dispatch ${args.join(" ")}\n${answer.stdout}${answer.stderr}\nexit ${answer.code}\n`
    );
    return answer;
  };
  const alice = await asUser(browser, "alice");
  try {
    const inside = "i\\pi";
    const refused = await comment(inside);
    expect(refused.code, refused.stdout + refused.stderr).toBe(1);
    // The CLI prints the route's code and words, which quote the quote and the formula with Go's
    // %q; that writes these two as JSON does.
    expect(refused.stdout + refused.stderr).toContain(
      `INVALID_ANCHOR: anchor quote ${JSON.stringify(inside)}: mark "proofComment" is not ` +
        `allowed inside the source of the inline formula ${JSON.stringify(source)}`
    );
    const whole = `Inline ${source} remains`;
    const taken = await comment(whole);
    expect(taken.code, taken.stdout + taken.stderr).toBe(0);
    const comments = await listComments(issue.key);
    expect(comments.map((stored) => stored.anchor?.quote)).toEqual([whole]);
    const page = await alice.newPage();
    await openSpec(page, issue.key, "Math forms begin.");
    const formula = markSpan(page, comments[0]?.anchor?.mark_id ?? "").locator(
      '[data-math="inline"]'
    );
    await expect(formula).toHaveCount(1);
    await expect(formula.locator("annotation")).toHaveText(source);
  } finally {
    await testInfo.attach("math-anchor-cli.txt", {
      body: transcript.join("\n"),
      contentType: "text/plain",
    });
    await alice.close();
  }
});

test("selection formatting saves one mark around prose and its inline formula", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const paragraphs = [
    "Bold me $y_2$ here.",
    "Italic me $z_3$ here.",
    "Strike me $w_4$ here.",
    "Link me $v_5$ here.",
  ];
  const issue = await createIssue({
    project: "CORE",
    title: "Selection formatting",
    spec: `${paragraphs.join("\n\n")}\n`,
  });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    // As parse-counting.ts does, instrument served assets rather than adding a production hook.
    // Capture the real view at setProps, returning it unchanged so selection and edits are real.
    await page.route(/\.js(\?|$)/, async (route) => {
      const response = await route.fetch();
      const source = await response.text();
      const capture =
        "globalThis.__dispatchMathViews ??= new WeakMap();" +
        "globalThis.__dispatchCaptureMathView ??= view => {" +
        "if(view.dom) globalThis.__dispatchMathViews.set(view.dom,view); return view;};";
      const body =
        capture +
        source.replace(
          /(?<![\w$.])([A-Za-z_$][\w$]*)\.setProps\(/g,
          "globalThis.__dispatchCaptureMathView($1).setProps("
        );
      const headers = { ...response.headers() };
      delete headers["content-encoding"];
      delete headers["content-length"];
      await route.fulfill({ body, headers, status: response.status() });
    });
    await openSpec(page, issue.key, "Bold me");
    let saved = (await getArtifactText(issue.primary_artifact_id)).markdown;
    for (const [index, chord, selector, marked] of [
      [0, "Control+b", "strong", `**${paragraphs[0]}**`],
      [1, "Control+i", "em", `*${paragraphs[1]}*`],
      [2, "Control+Alt+x", "del", `~~${paragraphs[2]}~~`],
      [
        3,
        undefined,
        'a[href="https://example.com/a"]',
        `[${paragraphs[3]}](https://example.com/a)`,
      ],
    ] as const) {
      const paragraph = documentEditor(page)
        .locator("p")
        .filter({
          hasText: paragraphs[index].split(" $")[0],
        });
      await selectTextIn(page, paragraph, paragraphs[index].replaceAll("$", ""));
      if (chord !== undefined) {
        await page.keyboard.press(chord);
      } else {
        // Link has no preset keyboard binding. Apply its AddMarkStep to the browser's actual
        // selection, as ToggleLink does, rather than importing already-marked Markdown.
        await documentEditor(page).evaluate((element) => {
          const view = (
            globalThis as unknown as {
              __dispatchMathViews: WeakMap<Element, ServedEditorView>;
            }
          ).__dispatchMathViews.get(element);
          if (view === undefined) throw new Error("the served editor view was not captured");
          const { from, to } = view.state.selection;
          view.dispatch(
            view.state.tr.addMark(
              from,
              to,
              view.state.schema.marks.link.create({ href: "https://example.com/a" })
            )
          );
        });
      }
      saved = saved.replace(paragraphs[index], marked);
      await expect
        .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
        .toBe(saved);
      await page.reload();
      await expect(documentEditor(page).locator(`${selector} annotation`)).toHaveCount(1);
    }
    expect(saved).not.toContain("&#");
    await testInfo.attach("selection-math-markdown.txt", {
      body: saved,
      contentType: "text/plain",
    });
  } finally {
    await alice.close();
  }
});

test("typing follows the dashboard creation policy and saves inline and display source", async ({
  browser,
}, testInfo) => {
  const creates = process.env.DISPATCH_MATH_PAGE_CREATES === "1";
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Math typing", spec: "Type here.\n" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openSpec(page, issue.key, "Type here.");
    await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
    await placeCaret(page, "after", "Type here.");
    await page.keyboard.type(" $typed_1$.");
    await expect(documentEditor(page).locator('[data-math="inline"]')).toHaveCount(creates ? 1 : 0);
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toContain(creates ? "$typed_1$" : "\\$typed_1\\$");
    await page.keyboard.press("Enter");
    await page.keyboard.type("$$");
    await page.keyboard.press("Enter");
    await page.keyboard.type("z_2");
    await expect(documentEditor(page).locator('[data-math="block"]')).toHaveCount(creates ? 1 : 0);
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toContain(creates ? "$$\nz_2\n$$" : "z_2");
    await page.reload();
    await expect(documentEditor(page).locator('[data-math="inline"]')).toHaveCount(creates ? 1 : 0);
    await expect(documentEditor(page).locator('[data-math="block"]')).toHaveCount(creates ? 1 : 0);
    if (creates) {
      await expect(documentEditor(page).locator('[data-math="inline"] annotation')).toHaveText(
        "typed_1"
      );
      await expect(documentEditor(page).locator('[data-math="block"] annotation')).toHaveText(
        "z_2"
      );
    } else {
      await expect(documentEditor(page)).toContainText("$typed_1$");
      await expect(documentEditor(page)).toContainText("$$");
      await expect(documentEditor(page)).toContainText("z_2");
    }
    await testInfo.attach("typed-math-markdown.txt", {
      body: (await getArtifactText(issue.primary_artifact_id)).markdown,
      contentType: "text/plain",
    });
  } finally {
    await alice.close();
  }
});
