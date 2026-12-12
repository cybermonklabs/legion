/** @stack real The server stores each ask and answer; Chromium reads their shared card layout. */
import { writeFile } from "node:fs/promises";
import type { AskOption } from "../web/src/api/types";
import { answerAsk, createAsk, createIssue } from "./api";
import { openSurface, PICTURE_URL, PROJECT, seedProject, seedSurface } from "./ask-card";
import { boxesApart } from "./layout";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { settledValue } from "./settled";
import { expect, type Locator, type TestInfo, test } from "./test";
import { assertNoSidewaysScroll, assertWhole } from "./unclipped";

const SLACK = 0.5;
const ASKER = { actor: { id: "session-1", kind: "session" as const }, as: "agent" as const };
const LONG_LABEL =
  "one table per model: a row per published result, a column per selected scorer, cells the score with its confidence interval";
const LONG_DESCRIPTION =
  "Wrong grain: a publish is per engagement and a scorer setting is per engagement, so a per-model table repeats the same selection on every row and hides which engagement chose it.";
const CHOICES: readonly AskOption[] = [
  { description: LONG_DESCRIPTION, label: LONG_LABEL },
  { description: "Cheapest; every new engagement needs an engineer.", label: "**no** UI" },
];

async function record(testInfo: TestInfo, name: string, reading: unknown): Promise<void> {
  const path = testInfo.outputPath(`${name}.json`);
  await writeFile(path, `${JSON.stringify(reading, null, 2)}\n`);
  await testInfo.attach(name, { contentType: "application/json", path });
}

const ANSWERED_FIXTURES: readonly {
  readonly name: string;
  readonly options: readonly AskOption[];
  readonly text?: string;
}[] = [
  {
    name: "selected options",
    options: [{ label: "Ship" }, { description: "Wait for QA", label: "Hold" }],
  },
  {
    name: "submitted free text",
    options: [
      { description: "Ship immediately", label: "Ship" },
      { description: "Wait for review", label: "Hold" },
    ],
    text: "Proceed.",
  },
];

for (const fixture of ANSWERED_FIXTURES) {
  // SLOW(>=2s): seed an issue and an answered ask, then measure its real Conversation record.
  test(`an answered AskCard's asked header precedes its ${fixture.name} result`, async ({
    page,
  }, testInfo) => {
    await seedProject();
    const issue = await createIssue({ assignee: "alice", project: PROJECT, title: "Answer order" });
    const input = await createAsk(
      issue.key,
      { options: [...fixture.options], question: "Which option should ship?", urgency: "med" },
      ASKER
    );
    expect(input).toMatchObject({
      author: ASKER.actor,
      options: fixture.options,
      state: "open",
    });
    const completed = await answerAsk(
      input.id,
      { expected_edited_at: null, selected: ["Ship"], text: fixture.text },
      { login: "alice" }
    );
    expect(completed).toMatchObject({
      id: input.id,
      state: "answered",
      answer: { selected: ["Ship"], user: "alice", text: fixture.text ?? null },
    });
    if (completed.answer === null) throw new Error("The seed stored no answer");

    await page.setViewportSize({ height: 1200, width: 1440 });
    await page.goto(`/issues/${issue.key}/conversation`);
    const card = page.locator(`[data-turn="ask:${input.id}"] [data-ask-record="${input.id}"]`);
    await expect(card).toHaveCount(1);
    await expect(card).toBeVisible();
    const who = card.locator('header [data-place="who"]');
    const time = card.locator('header [data-place="time"] time');
    const answer = card.locator(`[data-ask-answer-result="${input.id}"]`);
    const result = card.locator(`p:has([data-ask-answer-result="${input.id}"])`);
    await expect(who).toHaveCount(1);
    await expect(who.getByRole("link", { exact: true, name: "session:session-…" })).toBeVisible();
    await expect(who).toHaveText(/session:session-…\s*·\s*Asked$/);
    await expect(time).toHaveCount(1);
    await expect(time).toBeVisible();
    await expect(time).toHaveAttribute("datetime", input.created_at);
    await expect(time).not.toBeEmpty();
    await expect(answer).toHaveCount(1);
    await expect(answer).toHaveAttribute("data-ask-answer-at", completed.answer.at);
    await expect(result).toHaveCount(1);
    await expect(result).toBeVisible();
    await expect(result).toHaveText(/^Answered by alice /);
    await expect(result.locator("time")).toHaveAttribute("datetime", completed.answer.at);
    await expect(result.locator("time")).toBeVisible();
    await expect(result.locator("time")).not.toBeEmpty();
    await expect(card.locator("time")).toHaveCount(2);
    const options = card.getByRole("list", { name: "Options" }).getByRole("listitem");
    await expect(options).toHaveCount(2);
    await expect(options.nth(0)).toHaveAttribute("data-selected", "true");
    await expect(options.nth(0).getByRole("img", { name: "Selected" })).toBeVisible();
    await expect(options.nth(1)).toHaveAttribute("data-selected", "false");
    if (fixture.text !== undefined) {
      await expect(card.getByText(fixture.text, { exact: true })).toBeVisible();
    }
    await card.scrollIntoViewIfNeeded();
    await page.evaluate(() => document.fonts.ready.then(() => undefined));
    const reading = await settledValue("the answered card's asked and answer boxes", () =>
      card.evaluate((root) => {
        const who = root.querySelector('header [data-place="who"]');
        const time = root.querySelector('header [data-place="time"]');
        const result = root.querySelector("[data-ask-answer-result]")?.closest("p");
        if (who === null || time === null || result == null) throw new Error("Missing card places");
        const box = (node: Element) => {
          const rect = node.getBoundingClientRect();
          return { height: rect.height, width: rect.width, x: rect.x, y: rect.y };
        };
        return {
          answer: box(result),
          header: [box(who), box(time)],
          readingOrder: [who, time].map(
            (part) =>
              (part.compareDocumentPosition(result) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0
          ),
        };
      })
    );
    await record(testInfo, "answered-header-order", reading);
    expect(reading.readingOrder).toEqual([true, true]);
    expect(reading.answer.height).toBeGreaterThan(0);
    expect(reading.answer.width).toBeGreaterThan(0);
    for (const header of reading.header) {
      expect(header.height).toBeGreaterThan(0);
      expect(header.width).toBeGreaterThan(0);
      expect(boxesApart(header, reading.answer)).toBe(true);
      const above = header.y + header.height <= reading.answer.y + SLACK;
      const beside =
        Math.abs(header.y - reading.answer.y) <= SLACK &&
        header.x + header.width <= reading.answer.x + SLACK;
      expect(above || beside, `asked header ${JSON.stringify(header)} precedes the answer`).toBe(
        true
      );
    }
  });
}

/** Read the bordered option row, not the inner label (the foundation label owns no padding). */
async function readChoice(row: Locator) {
  return row.evaluate((root) => {
    const card = root.closest("[data-ask-card]");
    const column = root.querySelector("label > span");
    if (card === null || column === null) throw new Error("No card or option text column");
    const rect = root.getBoundingClientRect();
    const cardRect = card.getBoundingClientRect();
    const style = getComputedStyle(root);
    const probe = document.createElement("span");
    probe.hidden = true;
    probe.className = "rounded-control";
    root.append(probe);
    const controlCorner = getComputedStyle(probe).borderTopLeftRadius;
    probe.remove();
    const problems: string[] = [];
    const inside = (box: DOMRect, outer: DOMRect) =>
      box.left >= outer.left - 0.5 &&
      box.right <= outer.right + 0.5 &&
      box.top >= outer.top - 0.5 &&
      box.bottom <= outer.bottom + 0.5;
    if (!inside(rect, cardRect)) problems.push("the row extends outside its card");
    const texts = Array.from(column.children, (part) => {
      const lines: number[] = [];
      let fragments = 0;
      const walker = document.createTreeWalker(part, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        if (!(node.textContent ?? "").trim()) continue;
        const range = document.createRange();
        range.selectNodeContents(node);
        const boxes = Array.from(range.getClientRects()).filter(
          (box) => box.width > 0 && box.height > 0
        );
        if (boxes.length === 0) problems.push("option text has no rendered fragments");
        for (const box of boxes) {
          fragments += 1;
          if (!lines.some((top) => Math.abs(top - box.top) < 0.5)) lines.push(box.top);
          if (!inside(box, rect) || !inside(box, cardRect)) {
            problems.push("text extends outside its row or card");
          }
          for (let at = node.parentElement; at !== null; at = at.parentElement) {
            const own = getComputedStyle(at);
            if (
              own.visibility !== "visible" ||
              own.display === "none" ||
              Number(own.opacity) === 0
            ) {
              problems.push("option text is hidden");
            }
            if (
              own.textOverflow === "ellipsis" ||
              (own.webkitLineClamp !== "none" && own.webkitLineClamp !== "")
            ) {
              problems.push("option text has ellipsis or a line clamp");
            }
            const boundary = at.getBoundingClientRect();
            if (
              own.overflowX !== "visible" &&
              (box.left < boundary.left - 0.5 || box.right > boundary.right + 0.5)
            ) {
              problems.push("an ancestor clips text horizontally");
            }
            if (
              own.overflowY !== "visible" &&
              (box.top < boundary.top - 0.5 || box.bottom > boundary.bottom + 0.5)
            ) {
              problems.push("an ancestor clips text vertically");
            }
            if (at === card) break;
          }
        }
      }
      return { fragments, lines: lines.length, text: part.textContent };
    });
    return {
      cardWidth: cardRect.width,
      controlCorner,
      corners: [
        style.borderTopLeftRadius,
        style.borderTopRightRadius,
        style.borderBottomLeftRadius,
        style.borderBottomRightRadius,
      ],
      height: rect.height,
      problems: [...new Set(problems)],
      texts,
      width: rect.width,
    };
  });
}

for (const { surface, variant } of [
  { surface: "reading pane", variant: "full" },
  { surface: "margin", variant: "compact" },
] as const) {
  // SLOW(>=2s): seed a real ask, open its surface and settle three rows at a 320 px container.
  test(`the ${variant} AskCard wraps complete choice text inside a 320 px container with control corners`, async ({
    page,
  }, testInfo) => {
    await seedProject();
    const seeded = await seedSurface(surface, { options: CHOICES });
    await page.route(PICTURE_URL, (route) =>
      route.fulfill({
        body: Buffer.from(ONE_PIXEL_PNG, "base64"),
        contentType: "image/png",
        status: 200,
      })
    );
    const { card } = await openSurface(page, surface, seeded);
    // Account for the pane's existing indent; the containing content width stays at 320 px.
    await card.evaluate((element) => {
      const container = element.parentElement;
      if (container === null) throw new Error("The card has no containing block");
      const style = getComputedStyle(container);
      const frame =
        style.boxSizing === "border-box"
          ? Number.parseFloat(style.paddingLeft) +
            Number.parseFloat(style.paddingRight) +
            Number.parseFloat(style.borderLeftWidth) +
            Number.parseFloat(style.borderRightWidth)
          : 0;
      container.style.width = `${320 + frame}px`;
      container.style.minWidth = "0px";
      container.style.maxWidth = container.style.width;
      container.style.flex = "none";
    });
    await page.setViewportSize({ height: 1800, width: 1440 });
    await page.evaluate(() => document.fonts.ready.then(() => undefined));
    await expect(card).toHaveAttribute("data-ask-card", seeded.askId);
    const containerWidth = await settledValue("the card's 320 px containing block", () =>
      card.evaluate((element) => {
        const container = element.parentElement;
        if (container === null) throw new Error("The card has no containing block");
        const style = getComputedStyle(container);
        return (
          container.clientWidth -
          Number.parseFloat(style.paddingLeft) -
          Number.parseFloat(style.paddingRight)
        );
      })
    );
    expect(containerWidth).toBe(320);
    const options = card.getByRole("group", { exact: true, name: "Answer options" });
    await expect(options).toHaveCount(1);
    await expect(options.getByRole("radio")).toHaveCount(3);
    await expect(options.getByRole("button")).toHaveCount(0);
    const expected = [
      { label: LONG_LABEL, description: LONG_DESCRIPTION },
      { label: "no UI", description: CHOICES[1]?.description },
      { label: "Other", description: undefined },
    ];
    for (const [index, option] of expected.entries()) {
      const name = [option.label, option.description].filter(Boolean).join(" ");
      const radio = options.getByRole("radio", { exact: true, name });
      await expect(radio).toHaveCount(1);
      const row = options.locator(":scope > div").filter({
        has: page.getByRole("radio", { exact: true, name }),
      });
      await expect(row).toHaveCount(1);
      await expect(row.locator("label")).toHaveCount(1);
      await expect(row.getByText(option.label, { exact: true })).toBeVisible();
      if (option.description !== undefined) {
        await expect(row.getByText(option.description, { exact: true })).toBeVisible();
      }
      await row.scrollIntoViewIfNeeded();
      const reading = await settledValue(`${variant}: ${option.label} row geometry`, () =>
        readChoice(row)
      );
      await record(testInfo, `choice-row-${index}`, { containerWidth, variant, reading });
      expect(reading.cardWidth).toBeCloseTo(320, 1);
      expect(reading.problems).toEqual([]);
      expect(reading.width).toBeGreaterThan(0);
      expect(reading.height).toBeGreaterThan(0);
      expect(Number.parseFloat(reading.controlCorner)).toBeGreaterThan(0);
      expect(reading.corners).toEqual(Array(4).fill(reading.controlCorner));
      for (const corner of reading.corners) {
        expect(Number.parseFloat(corner)).toBeLessThan(Math.min(reading.width, reading.height) / 2);
      }
      expect(reading.texts.map((part) => part.text)).toEqual(
        [option.label, option.description].filter((text) => text !== undefined)
      );
      expect(reading.texts.every((part) => part.fragments > 0)).toBe(true);
      if (option.label === LONG_LABEL) {
        expect(reading.texts).toHaveLength(2);
        expect(reading.texts.every((part) => part.lines > 1)).toBe(true);
      }
      await assertWhole(row.getByText(option.label, { exact: true }));
      if (option.description !== undefined) {
        await assertWhole(row.getByText(option.description, { exact: true }));
      }
      await assertNoSidewaysScroll(row, `${variant} option row`);
    }
    await assertNoSidewaysScroll(options, `${variant} options`);
    await assertNoSidewaysScroll(card, `${variant} card`);
  });
}
