/**
 * The server serves each block's count from the comments and asks it stored on that block.
 * It opens the document rooms both issue pages use to draw those marks beside the text.
 */

import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { createAsk, createComment, createIssue, createProject } from "./api";
import { gotoIssue, viewportAt } from "./issue-page";
import { expectOpeningLanded, focusRow } from "./issue-page-g";
import type { Box } from "./layout";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const WIDTHS = [1920, 1440, 1280, 1024, 390] as const;
const SPEC_SLUG = "spec";
const BLOCKS = [
  { count: 1, id: "rhythm", quote: "The lantern flashes once at the start of a turn." },
  { count: 9, id: "color", quote: "The lantern shines blue in the practice round." },
  { count: 10, id: "pause", quote: "The lantern goes dark between turns.", withAsk: true },
  { count: 99, id: "end", quote: "The lantern flashes twice at the end of the game." },
];
const TOUCH_TARGET = 44;
const CENTER_TOLERANCE = 1;

/** The two pages that draw a document's count marks, each opened on the seeded issue, and the
 *  box each draws them in: today's Spec tab draws the spec's article, and the new page draws them
 *  in the editor of the first statement's row, which Enter on the focused row opens. */
const SURFACES: readonly { name: string; open: (page: Page, key: string) => Promise<Locator> }[] = [
  {
    name: "today's page",
    open: async (page, key) => {
      await page.goto(`/issues/${key}/spec`);
      return page.getByRole("article", { exact: true, name: "Document" });
    },
  },
  {
    name: "new page",
    open: async (page, key) => {
      await gotoIssue(page, `/issues/${key}/conversation?issue_page=new`);
      await expectOpeningLanded(page);
      const row = await focusRow(page, blockNodeId(SPEC_SLUG, BLOCKS[0].id));
      await page.keyboard.press("Enter");
      return row.locator("[data-editor-box]");
    },
  },
];

async function seedCountMarks() {
  const project = await createProject({ key: "LAMP", name: "Lantern game" });
  const issue = await createIssue({
    project: project.key,
    spec: BLOCKS.map(({ id, quote }) => `:::requirement{#${id}}\n${quote}\n:::\n`).join("\n"),
    title: "Lantern rules",
  });
  const marks = [];
  for (const { count, quote, withAsk } of BLOCKS) {
    const anchor = { artifact: SPEC_SLUG, quote };
    const first = await createComment(issue.key, {
      anchor,
      body: "We tried this with a paper lantern.",
    });
    const blockId = first.anchor?.block_id;
    if (!blockId) throw new Error(`The first comment on "${quote}" has no block anchor.`);
    // A quote anchors to the paragraph inside the statement, not to the statement's id.
    marks.push({ blockId, text: String(count) });
    if (withAsk) {
      const ask = await createAsk(issue.key, { anchor, question: "Does a pause end the turn?" });
      expect(ask.anchor?.block_id, "The ask and comments must count toward the same block.").toBe(
        blockId
      );
    }
    // Each anchor changes the same document room, so let each write finish before the next.
    for (let written = withAsk ? 2 : 1; written < count; written++) {
      await createComment(issue.key, {
        anchor,
        body: `Lantern trial ${written}: the signal was clear.`,
      });
    }
  }
  expect(new Set(marks.map(({ blockId }) => blockId)).size, "Distinct blocks were seeded.").toBe(
    BLOCKS.length
  );
  return { key: issue.key, marks };
}

async function readMarks(marks: Locator) {
  await marks.page().evaluate(async () => {
    await document.fonts.ready;
  });
  return marks.evaluateAll((buttons) => {
    // Canvas gives both computed rgb() and oklch() colors the same sRGB representation.
    const canvas = document.createElement("canvas");
    canvas.width = canvas.height = 1;
    const pixel = canvas.getContext("2d", { willReadFrequently: true });
    if (!pixel) throw new Error("The browser did not provide a 2D canvas to read colors.");
    const rgba = (color: string) => {
      pixel.clearRect(0, 0, 1, 1);
      pixel.fillStyle = "transparent";
      pixel.fillStyle = color;
      pixel.fillRect(0, 0, 1, 1);
      return pixel.getImageData(0, 0, 1, 1).data;
    };
    const differs = (color: Uint8ClampedArray, background: Uint8ClampedArray) =>
      color[3] > 0 && color.some((channel, index) => channel !== background[index]);
    const box = ({ x, y, width, height }: DOMRect) => ({ x, y, width, height });
    const range = document.createRange();
    return {
      coarse: matchMedia("(any-pointer: coarse)").matches,
      width: window.innerWidth,
      marks: buttons.map((button) => {
        const style = getComputedStyle(button);
        const fill = rgba(style.backgroundColor);
        let background = rgba("transparent");
        for (let parent = button.parentElement; parent !== null; parent = parent.parentElement) {
          background = rgba(getComputedStyle(parent).backgroundColor);
          if (background[3] > 0) break;
        }
        const ring = ["top", "right", "bottom", "left"].every((side) => {
          const border = style.getPropertyValue(`border-${side}-style`);
          return (
            Number.parseFloat(style.getPropertyValue(`border-${side}-width`)) >= 1 &&
            border !== "none" &&
            border !== "hidden" &&
            differs(rgba(style.getPropertyValue(`border-${side}-color`)), background)
          );
        });
        // Read the digits' text fragments, not the box of any element wrapping them.
        const nodes = document.createTreeWalker(button, NodeFilter.SHOW_TEXT);
        let textBox: DOMRect | undefined;
        for (let node = nodes.nextNode(); node !== null; node = nodes.nextNode()) {
          const content = node.textContent ?? "";
          const digits = content.trim();
          if (digits === "") continue;
          const start = content.indexOf(digits);
          range.setStart(node, start);
          range.setEnd(node, start + digits.length);
          const fragment = range.getBoundingClientRect();
          if (textBox === undefined) {
            textBox = fragment;
          } else {
            const left = Math.min(textBox.left, fragment.left);
            const top = Math.min(textBox.top, fragment.top);
            textBox = new DOMRect(
              left,
              top,
              Math.max(textBox.right, fragment.right) - left,
              Math.max(textBox.bottom, fragment.bottom) - top
            );
          }
        }
        return {
          blockId: button.getAttribute("data-block-references"),
          buttonBox: box(button.getBoundingClientRect()),
          text: button.textContent?.trim(),
          textBox: box(textBox ?? new DOMRect()),
          circle: ring || differs(fill, background),
          fill: [...fill].join(","),
          background: [...background].join(","),
        };
      }),
    };
  });
}

function describeBox(box: Box): string {
  return `(${box.x.toFixed(2)},${box.y.toFixed(2)} ${box.width.toFixed(2)}×${box.height.toFixed(2)})`;
}

// INFRA-7761 R1, check c-mark: each count mark draws its number whole inside its circle, the two
// centres at most 1 px apart, on both issue pages, at every width the page is drawn at, with a
// mouse and by touch, and keeps its 44 px target by touch. The circle must show against what is
// behind it, by its fill or its ring: on the new page the mark's pane fill is the fill of the row
// card behind it, so only its ring draws the circle. Every failure is collected and named by its
// page, pointer, width and count, since one row reads eighty marks over four page loads.
// SLOW(>=2s): Stores the anchored comments and ask, then opens both pages with a mouse and by touch.
test("c-mark: block reference counts draw whole and centred inside their circles", async ({
  browser,
}) => {
  const seeded = await seedCountMarks();
  const failures: string[] = [];
  for (const hasTouch of [false, true]) {
    const context = await asUser(browser, "alice", { hasTouch });
    try {
      const page = await context.newPage();
      for (const surface of SURFACES) {
        await page.setViewportSize(viewportAt(WIDTHS[0]));
        const scope = await surface.open(page, seeded.key);
        const marks = scope
          .getByRole("complementary", { exact: true, name: "Block references" })
          .locator("button[data-block-references]");
        for (const [index, width] of WIDTHS.entries()) {
          const at = `${surface.name}, ${hasTouch ? "touch" : "mouse"}, ${width} px`;
          if (index > 0) await page.setViewportSize(viewportAt(width));
          await expect
            .soft(marks.and(page.locator(":visible")), `${at}: visible count marks`)
            .toHaveCount(BLOCKS.length);
          const read = await settledValue(`${at}: count marks`, () => readMarks(marks));
          if (read.coarse !== hasTouch || read.width !== width) {
            failures.push(`${at}: read viewport ${read.width} px, coarse pointer ${read.coarse}.`);
          }
          expect
            .soft(
              read.marks.map(({ blockId, text }) => ({ blockId, text })),
              `${at}: seeded marks`
            )
            .toEqual(expect.arrayContaining(seeded.marks));
          expect.soft(read.marks, `${at}: total count marks`).toHaveLength(BLOCKS.length);
          for (const { background, buttonBox, circle, fill, text, textBox } of read.marks) {
            const dx = textBox.x + textBox.width / 2 - (buttonBox.x + buttonBox.width / 2);
            const dy = textBox.y + textBox.height / 2 - (buttonBox.y + buttonBox.height / 2);
            const where = `${at}, count ${text}: button ${describeBox(buttonBox)}, text ${describeBox(textBox)}`;
            if (
              textBox.width === 0 ||
              textBox.height === 0 ||
              textBox.x < buttonBox.x ||
              textBox.y < buttonBox.y ||
              textBox.x + textBox.width > buttonBox.x + buttonBox.width ||
              textBox.y + textBox.height > buttonBox.y + buttonBox.height
            ) {
              failures.push(`${where}: number is not wholly inside the button.`);
            }
            if (Math.hypot(dx, dy) > CENTER_TOLERANCE) {
              failures.push(
                `${where}: the number's centre is more than ${CENTER_TOLERANCE} px from the circle's (dx=${dx.toFixed(2)}, dy=${dy.toFixed(2)}).`
              );
            }
            if (hasTouch && (buttonBox.width < TOUCH_TARGET || buttonBox.height < TOUCH_TARGET)) {
              failures.push(
                `${where}: touch target is smaller than ${TOUCH_TARGET}×${TOUCH_TARGET} px.`
              );
            }
            if (!circle) {
              failures.push(
                `${where}: circle is not drawn (fill ${fill}, ancestor ${background}, no contrasting ring).`
              );
            }
          }
        }
      }
    } finally {
      await context.close();
    }
  }
  expect(failures, "Count mark failures (boxes in CSS pixels: x,y width×height)").toEqual([]);
});
