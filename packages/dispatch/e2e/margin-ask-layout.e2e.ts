/** Outer document containers must not become containers inside the margin's question.
 *  @stack real the stored version and indexed ask are read through the live API
 */
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import type { ArtifactText } from "../web/src/api/types";

import { indexedBlockAsk, marginCard } from "./editor";
import { measureLayout } from "./layout-measure";
import {
  attachRecord,
  attachScreenshot,
  awaitDrawn,
  breachLines,
  drawnShape,
  editorOf,
  editorTree,
  openLayoutPage,
  seedProject,
  seedView,
  shapeOf,
  structuralDOMShape,
  visit,
  WINDOW,
} from "./nesting-layout";
import { settledValue } from "./settled";
import { expect, test } from "./test";

const DOCUMENT = "ask-in-quotes-nested-16-deep";
const QUESTION = "Which transport should we expose?";
const TITLE = "an open ask in 16 nested quotes fits the review margin without clipping";

// SLOW(>=2s): indexes a real document ask, draws its stored version and waits for the margin's source read.
test(TITLE, async ({ browser }, testInfo) => {
  const entry = fixture(DOCUMENT);
  const expected = shapeOf(entry.pm_json);
  const question = expected.blocks.find(
    (block) => block.level === 17 && block.path.endsWith("ask>paragraph")
  );
  expect(question?.text, "the corpus ask is inside sixteen quotes").toBe(QUESTION);
  expect(question?.path.split(">").filter((kind) => kind === "blockquote")).toHaveLength(16);

  await seedProject();
  const seeded = await seedView("version", entry.markdown, TITLE);
  const issueKey = seeded.path.split("/")[2] ?? "";
  expect(issueKey).toMatch(/^CORE-\d+$/);
  const ask = await indexedBlockAsk(issueKey, "ask-1");
  expect(ask).toMatchObject({
    block_artifact: { id: expect.any(String) },
    block_id: "ask-1",
    question: QUESTION,
    state: "open",
  });
  expect(ask.options?.map((option) => option.label)).toEqual(["REST", "gRPC"]);

  const { context, page } = await openLayoutPage(browser, WINDOW);
  const record = {
    askId: ask.id,
    document: DOCUMENT,
    path: seeded.path,
    readings: {} as Record<string, unknown>,
    viewport: WINDOW,
  };
  try {
    const [response] = await Promise.all([
      page.waitForResponse((candidate) => {
        const url = new URL(candidate.url());
        return (
          url.pathname === `/api/v1/artifacts/${ask.block_artifact?.id}/text` &&
          url.searchParams.get("blocks") === "true"
        );
      }),
      visit(page, seeded.path),
    ]);
    expect(response.ok(), "the margin reads the block's source successfully").toBe(true);
    const source = (await response.json()) as ArtifactText;
    record.readings.source = {
      blocks: source.blocks,
      markdown: source.markdown,
      url: response.url(),
    };
    expect(source.blocks?.find((block) => block.id === "ask-1")?.type).toBe("ask");

    await awaitDrawn(page, "version", 15_000);
    const editor = editorOf(page, "version");
    const stored = await seeded.stored();
    expect(stored, "the stored version carries its parsed document").toBeDefined();
    const storedShape = stored === undefined ? undefined : shapeOf(stored);
    const editorShape = shapeOf(await editorTree(editor));
    const drawn = await drawnShape(editor);
    const structural = await structuralDOMShape(editor);
    record.readings.document = {
      drawn,
      editor: editorShape,
      expected,
      stored: storedShape,
      structural,
    };
    expect.soft(storedShape, "the server stores the complete corpus document").toEqual(expected);
    expect
      .soft(editorShape, "the version editor holds the complete stored document")
      .toEqual(expected);
    expect
      .soft(structural, "the version's authored DOM holds the complete stored document")
      .toEqual(expected);
    expect.soft(drawn.blocks, "the authored question's text is drawn").toContainEqual(question);

    const card = marginCard(page, ask.id).locator(`[data-ask-card="${ask.id}"]`);
    await expect(card).toBeVisible();
    await expect(card.locator("[data-ask-answering]")).toBeVisible();
    await expect(card.getByRole("radio", { name: /^REST/ })).toBeVisible();
    await expect(card.getByRole("radio", { name: /^gRPC/ })).toBeVisible();
    const words = card.locator("[data-ask-question] .dispatch-markdown");
    await expect(words).toHaveCount(1);
    // The base control must reach the content and layout checks even if its bad markup hides `p`.
    await expect(words.locator("p").first()).toBeAttached();
    await expect(words).not.toHaveAttribute("data-markdown-pending", "true");
    await expect(words).not.toHaveAttribute("data-markdown-fallback", "true");
    const margin = JSON.parse(
      await settledValue(
        "the hydrated margin question",
        () =>
          words.evaluate((dom) =>
            JSON.stringify({
              codeBlocks: dom.querySelectorAll("pre").length,
              lists: dom.querySelectorAll("ul, ol").length,
              paragraphs: Array.from(
                dom.querySelectorAll("p"),
                (paragraph) => paragraph.textContent
              ),
              quotes: dom.querySelectorAll("blockquote").length,
              text: dom.textContent,
            })
          ),
        { intervals: [250] }
      )
    ) as unknown;
    record.readings.margin = margin;
    const layout = await page.evaluate(measureLayout, { column: false });
    record.readings.layout = layout;
    expect(page.viewportSize()).toEqual(WINDOW);
    expect(layout.viewport).toBe(1280);
    expect(layout.contentElements).toBeGreaterThan(0);
    expect
      .soft(margin, "only the question, without its outer containers or options, is drawn")
      .toEqual({
        codeBlocks: 0,
        lists: 0,
        paragraphs: [QUESTION],
        quotes: 0,
        text: QUESTION,
      });
    expect.soft(layout.breaches, breachLines(layout).join("\n")).toEqual([]);
  } finally {
    try {
      await Promise.all([
        attachScreenshot(page, testInfo, TITLE),
        attachRecord(testInfo, TITLE, record),
      ]);
    } finally {
      await context.close();
    }
  }
});
