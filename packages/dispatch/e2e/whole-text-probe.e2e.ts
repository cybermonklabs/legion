/**
 * The tester's probes of LINUX-3408 on a scratch branch only: a composition over the whole
 * document, which the head starts at a caret by deleting the document at `compositionstart`.
 * (1) Ctrl+A over documents whose first block is a table, a code block, a list, a heading or a
 * quote, then `Zed` composed set once and in steps: the one paragraph `Zed`, the typist's, and
 * nothing of the old content. (2) Undo at a person's pace after a composition over the whole
 * document and over a selection across paragraphs, and after keys typed over the whole document,
 * recorded after each Undo. Rows read the live blocks, marks, composition events and the saved
 * Markdown after each step and attach every reading.
 */
import { createIssue, createProject, getArtifactText } from "./api";
import { authorship, documentEditor, openSpec, placeCaret, selectTextIn } from "./editor";
import { type CDPSession, expect, type Page, test } from "./test";

const TYPIST = "human:alice";

function liveBlocks(page: Page): Promise<string[]> {
  return documentEditor(page).evaluate((root) => {
    const out: string[] = [];
    for (const el of root.querySelectorAll("p, h1, h2, h3, h4, h5, h6, pre, td, th")) {
      if (el.closest('[contenteditable="false"]') && el.closest('[contenteditable="false"]') !== root)
        continue;
      const where = [
        el.closest("li") ? "li" : "",
        el.closest("blockquote") ? "quote" : "",
        el.closest("td, th") && el.tagName !== "TD" && el.tagName !== "TH" ? "cell" : "",
      ]
        .filter(Boolean)
        .join(">");
      out.push(`${where ? `${where}>` : ""}${el.tagName.toLowerCase()}: ${el.textContent ?? ""}`);
    }
    return out;
  });
}

async function liveAuthorship(page: Page): Promise<[string, string | null][][]> {
  const blocks = await documentEditor(page).locator("p, h1, h2, h3, h4, h5, h6").all();
  return Promise.all(blocks.map((block) => authorship(block)));
}

async function recordCompositions(page: Page): Promise<() => Promise<[string, string][]>> {
  const log = await page.evaluateHandle(() => {
    const events: [string, string][] = [];
    for (const type of ["compositionstart", "compositionupdate", "compositionend"]) {
      document.addEventListener(
        type,
        (event) => events.push([type, event instanceof CompositionEvent ? event.data : ""]),
        true
      );
    }
    return events;
  });
  return () => log.jsonValue();
}

async function compose(cdp: CDPSession, words: string): Promise<void> {
  await cdp.send("Input.imeSetComposition", {
    selectionEnd: words.length,
    selectionStart: words.length,
    text: words,
  });
}

async function selectAll(page: Page): Promise<void> {
  await placeCaret(page, "after", "Bravo");
  await page.keyboard.press("ControlOrMeta+a");
}

const SEEDS = [
  { name: "a table", spec: "| A |\n| - |\n| Alpha |\n\nBravo\n" },
  { name: "a code block", spec: "```\nAlpha\n```\n\nBravo\n" },
  { name: "a list", spec: "- Alpha\n- Charlie\n\nBravo\n" },
  { name: "a heading", spec: "# Alpha\n\nBravo\n" },
  { name: "a quote", spec: "> Alpha\n\nBravo\n" },
];

for (const seed of SEEDS) {
  for (const [how, steps] of [
    ["set once", ["Zed"]],
    ["in steps", ["Z", "Ze", "Zed"]],
  ] as const) {
    test(`probe Zed composed ${how} over the whole document that starts with ${seed.name} leaves one paragraph Zed`, async ({
      page,
    }) => {
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", spec: seed.spec, title: `Zed over ${seed.name}` });
      const saved = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
      const reads: Record<string, unknown>[] = [];
      let events: [string, string][] = [];
      let markdown = await saved();
      const before = markdown;
      try {
        await openSpec(page, issue.key, "Bravo");
        await selectAll(page);
        const compositions = await recordCompositions(page);
        const cdp = await page.context().newCDPSession(page);
        for (const step of steps) {
          await compose(cdp, step);
          await page.waitForTimeout(150);
          reads.push({ after: step, blocks: await liveBlocks(page), by: await liveAuthorship(page) });
        }
        await cdp.send("Input.insertText", { text: "Zed" });
        await page.waitForTimeout(300);
        events = await compositions();
        await expect
          .poll(async () => {
            markdown = await saved();
            return markdown;
          }, "the saved Markdown")
          .toBe("Zed\n");
        const blocks = await liveBlocks(page);
        const by = await liveAuthorship(page);
        reads.push({ after: "commit", blocks, by });
        expect.soft(blocks, "the live blocks").toEqual(["p: Zed"]);
        expect.soft(by, "who each character is by").toEqual([[["Zed", TYPIST]]]);
        expect
          .soft(events.filter(([type]) => type === "compositionstart").length, "compositionstarts")
          .toBe(1);
      } finally {
        await test.info().attach("probe.json", {
          body: JSON.stringify({ before, events, markdown, reads, seed: seed.name, how }, null, 2),
          contentType: "application/json",
        });
      }
    });
  }
}

type Paced = {
  name: string;
  select: (page: Page) => Promise<void>;
  input: (page: Page) => Promise<void>;
};

const PACE = 700;

async function composeAtPace(page: Page, steps: string[], commit: string): Promise<void> {
  const cdp = await page.context().newCDPSession(page);
  for (const step of steps) {
    await compose(cdp, step);
    await page.waitForTimeout(PACE);
  }
  await cdp.send("Input.insertText", { text: commit });
}

const PACED: Paced[] = [
  {
    name: "Alo composed in steps over the whole document",
    select: selectAll,
    input: (page) => composeAtPace(page, ["A", "Al", "Alo"], "Alo"),
  },
  {
    name: "Zed composed in steps over Al|pha to Bra|vo",
    select: (page) => selectTextIn(page, documentEditor(page), "phaBra"),
    input: (page) => composeAtPace(page, ["Z", "Ze", "Zed"], "Zed"),
  },
  {
    name: "Alo typed key by key over the whole document",
    select: selectAll,
    input: async (page) => {
      for (const key of "Alo") {
        await page.keyboard.type(key);
        await page.waitForTimeout(PACE);
      }
    },
  },
  {
    name: "Alo composed set once over the whole document",
    select: selectAll,
    input: (page) => composeAtPace(page, ["Alo"], "Alo"),
  },
];

for (const paced of PACED) {
  test(`probe Undo at a person's pace after ${paced.name}`, async ({ page }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", spec: "Alpha\n\nBravo\n", title: paced.name });
    const saved = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
    const reads: Record<string, unknown>[] = [];
    try {
      await openSpec(page, issue.key, "Bravo");
      await paced.select(page);
      await paced.input(page);
      await page.waitForTimeout(PACE);
      reads.push({ after: "input", blocks: await liveBlocks(page), by: await liveAuthorship(page), markdown: await saved() });
      for (let undo = 1; undo <= 4; undo += 1) {
        await page.keyboard.press("ControlOrMeta+z");
        await page.waitForTimeout(PACE);
        reads.push({ after: `undo ${undo}`, blocks: await liveBlocks(page), markdown: await saved() });
      }
    } finally {
      await test.info().attach("probe.json", {
        body: JSON.stringify({ name: paced.name, reads }, null, 2),
        contentType: "application/json",
      });
    }
  });
}
