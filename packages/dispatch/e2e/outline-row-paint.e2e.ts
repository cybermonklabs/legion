/** @stack real outline selection, standing and ownership paint use stored nodes and live editors */

import { oklchToSrgb8 } from "@legion/design/theme/contrast";
import { SHEET_COLORS } from "@legion/design/theme/tokens";
import type { Locator, Page } from "@playwright/test";
import { createComment, editArtifact, getArtifactText } from "./api";
import { documentTransport, selectTextIn } from "./editor";
import { nextFrames } from "./frames";
import { closeDetails, gotoIssue, marginShell, openDetails, phase } from "./issue-page";
import {
  type BoxPixels,
  expectOpeningLanded,
  nodeRow,
  nodeRows,
  readBoxPixels,
  unfoldEveryBranch,
} from "./issue-page-g";
import { caretInNode, SHAPE_CONTRAST, shapesPainted } from "./issue-page-i";
import { composerField } from "./issue-page-l";
import { holdReviewReads } from "./issue-page-p";
import type { Box } from "./layout";
import {
  seedOutlineDirectMarks,
  seedOutlineKinds,
  seedOutlineSelection,
  seedOutlineStanding,
  seedOutlineTime,
} from "./outline-row-seed";
import { expect, test } from "./test";

type Scheme = "light" | "dark";
type RGB = readonly [number, number, number];
type Role =
  | "bg"
  | "surface-hover"
  | "border"
  | "text"
  | "text-muted"
  | "attention"
  | "attention-tint"
  | "success"
  | "progress"
  | "accent";

type Pixels = Omit<BoxPixels, "png">;

function roleColour(role: Role, scheme: Scheme): RGB {
  return oklchToSrgb8(SHEET_COLORS[role].pair[scheme].oklch);
}

function contrast(one: RGB, two: RGB): number {
  const luminance = (rgb: RGB) =>
    rgb.reduce((sum, value, index) => {
      const channel = value / 255;
      return (
        sum +
        (index === 0 ? 0.2126 : index === 1 ? 0.7152 : 0.0722) *
          (channel <= 0.04045 ? channel / 12.92 : ((channel + 0.055) / 1.055) ** 2.4)
      );
    }, 0);
  const a = luminance(one);
  const b = luminance(two);
  return (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);
}

function near(one: readonly number[], two: readonly number[], tolerance = 3): boolean {
  return [0, 1, 2].every(
    (channel) => Math.abs((one[channel] ?? 0) - (two[channel] ?? 0)) <= tolerance
  );
}

async function pixelsIn(scope: Locator, clip: Box, checkpoint: string): Promise<Pixels> {
  const visibility = await scope.evaluate((element, patch) => {
    const box = element.getBoundingClientRect();
    let opacity = 1;
    for (let at: Element | null = element; at !== null; at = at.parentElement) {
      const look = getComputedStyle(at);
      if (look.display === "none" || look.visibility !== "visible") {
        return { ok: false, reason: `hidden-ancestor:${at.tagName}`, box, patch };
      }
      opacity *= Number.parseFloat(look.opacity);
      if (/(hidden|clip|scroll|auto)/.test(`${look.overflowX} ${look.overflowY}`)) {
        const boundary = at.getBoundingClientRect();
        if (
          patch.x < boundary.left ||
          patch.y < boundary.top ||
          patch.x + patch.width > boundary.right ||
          patch.y + patch.height > boundary.bottom
        ) {
          return {
            ok: false,
            reason: `clipped:${at.tagName}.${at.className}`,
            boundary: {
              left: boundary.left,
              top: boundary.top,
              right: boundary.right,
              bottom: boundary.bottom,
            },
            patch,
          };
        }
      }
    }
    if (!(opacity > 0 && patch.width > 0 && patch.height > 0)) {
      return { ok: false, reason: `empty-or-transparent:${opacity}`, box, patch };
    }
    if (
      patch.x < Math.max(0, box.left) ||
      patch.y < Math.max(0, box.top) ||
      patch.x + patch.width > Math.min(innerWidth, box.right) ||
      patch.y + patch.height > Math.min(innerHeight, box.bottom)
    ) {
      return { ok: false, reason: "outside-box-or-viewport", box, patch };
    }
    const topInset = Math.min(1, patch.height / 4);
    for (const y of [topInset, patch.height / 2, patch.height - topInset]) {
      const top = document.elementFromPoint(patch.x + patch.width / 2, patch.y + y);
      if (top === null || !element.contains(top)) {
        return {
          ok: false,
          reason: `covered-at-y=${y}:${top?.tagName ?? "null"}.${top?.className ?? ""}`,
          box,
          patch,
        };
      }
    }
    return { ok: true, reason: "ok" };
  }, clip);
  expect(
    visibility,
    `${checkpoint}: the paint patch is clipped, covered or off screen`
  ).toEqual({ ok: true, reason: "ok" });
  const read = await readBoxPixels(scope, clip);
  await test.info().attach(checkpoint, { body: read.png, contentType: "image/png" });
  return read;
}

function colourCoverage(read: Pixels, colour: RGB): { count: number; rows: number } {
  let count = 0;
  const rows = new Set<number>();
  for (let at = 0; at < read.pixels.length; at += 4) {
    if (read.pixels[at + 3] === 0 || !near(read.pixels.slice(at, at + 3), colour)) continue;
    count += 1;
    rows.add(Math.floor(at / 4 / read.width));
  }
  return { count, rows: rows.size };
}

async function boxOf(element: Locator): Promise<Box> {
  const box = await element.boundingBox();
  expect(box, "the mounted carrier has no box").not.toBeNull();
  if (!box) throw new Error("the mounted carrier has no box");
  return box;
}

function inside(box: Box): Box {
  const x = Math.ceil(box.x);
  const y = Math.ceil(box.y);
  return {
    x,
    y,
    width: Math.floor(box.x + box.width) - x,
    height: Math.floor(box.y + box.height) - y,
  };
}

async function renderedColours(element: Locator) {
  return element.evaluate((target) => {
    type Colour = [number, number, number, number];
    const pixel = document.createElement("canvas").getContext("2d", { willReadFrequently: true });
    if (!pixel) throw new Error("the browser has no rendered-colour reader");
    const rgba = (colour: string): Colour => {
      pixel.clearRect(0, 0, 1, 1);
      pixel.fillStyle = "transparent";
      pixel.fillStyle = colour;
      pixel.fillRect(0, 0, 1, 1);
      const [r = 0, g = 0, b = 0, a = 0] = pixel.getImageData(0, 0, 1, 1).data;
      return [r, g, b, a / 255];
    };
    const over = (top: Colour, bottom: Colour): Colour => [
      top[0] * top[3] + bottom[0] * (1 - top[3]),
      top[1] * top[3] + bottom[1] * (1 - top[3]),
      top[2] * top[3] + bottom[2] * (1 - top[3]),
      1,
    ];
    const layers: Element[] = [];
    for (let at: Element | null = target; at !== null; at = at.parentElement) layers.push(at);
    let ground: Colour = rgba("Canvas");
    for (const layer of layers.reverse()) {
      const style = getComputedStyle(layer);
      const background = rgba(style.backgroundColor);
      ground = over(background, ground);
    }
    const own = getComputedStyle(target);
    let ink = over(rgba(own.color), ground);
    for (const layer of layers.reverse()) {
      const opacity = Number.parseFloat(getComputedStyle(layer).opacity);
      if (opacity === 1) continue;
      const behind: Colour[] = [];
      for (let at = layer.parentElement; at !== null; at = at.parentElement)
        behind.push(rgba(getComputedStyle(at).backgroundColor));
      const under = behind.reduceRight((result, paint) => over(paint, result), rgba("Canvas"));
      ink = over([ink[0], ink[1], ink[2], opacity], under);
      ground = over([ground[0], ground[1], ground[2], opacity], under);
    }
    return { ink, ground, raw: rgba(own.color) };
  });
}

async function expectWords(
  element: Locator,
  role: Role,
  scheme: Scheme,
  checkpoint: string,
  groundRole?: Role
) {
  await expect(element).toBeVisible();
  await element.scrollIntoViewIfNeeded();
  const colours = await renderedColours(element);
  expect(near(colours.raw, roleColour(role, scheme)), `${checkpoint}: wrong foreground role`).toBe(
    true
  );
  const ink = colours.ink.slice(0, 3) as unknown as RGB;
  const ground = colours.ground.slice(0, 3) as unknown as RGB;
  expect(
    contrast(ink, ground),
    `${checkpoint}: words are below 4.5:1 on their actual ground`
  ).toBeGreaterThanOrEqual(4.5);
  const read = await pixelsIn(element, inside(await boxOf(element)), checkpoint);
  const coverage = colourCoverage(read, ink);
  if (groundRole !== undefined) {
    const expectedGround = roleColour(groundRole, scheme);
    expect(near(colours.ground, expectedGround), `${checkpoint}: wrong rendered ground role`).toBe(
      true
    );
    expect(
      colourCoverage(read, expectedGround).count,
      `${checkpoint}: the expected ground paints no visible area`
    ).toBeGreaterThanOrEqual(4);
  }
  expect(coverage.count, `${checkpoint}: computed ink paints no words`).toBeGreaterThanOrEqual(2);
  expect(coverage.rows, `${checkpoint}: the words have no visible height`).toBeGreaterThanOrEqual(
    2
  );
  await test.info().attach(`${checkpoint}-colours`, {
    body: JSON.stringify({ colours, coverage }),
    contentType: "application/json",
  });
}

async function expectGlyph(
  scope: Locator,
  token: string,
  role: Role,
  scheme: Scheme,
  checkpoint: string
) {
  const glyph = scope.locator(`svg[data-glyph="${token}"]`);
  await expect(glyph).toBeVisible();
  await glyph.scrollIntoViewIfNeeded();
  const colours = await renderedColours(glyph);
  const ink = colours.ink.slice(0, 3) as unknown as RGB;
  const ground = colours.ground.slice(0, 3) as unknown as RGB;
  expect(near(colours.raw, roleColour(role, scheme))).toBe(true);
  expect(
    contrast(ink, ground),
    `${checkpoint}: informative shape is below 3:1`
  ).toBeGreaterThanOrEqual(SHAPE_CONTRAST);
  const paint = await pixelsIn(glyph, inside(await boxOf(glyph)), checkpoint);
  const delta = ink.map((channel, index) => channel - (ground[index] ?? 0));
  const magnitude = delta.reduce((sum, channel) => sum + channel * channel, 0);
  let count = 0;
  const rows = new Set<number>();
  for (let at = 0; at < paint.pixels.length; at += 4) {
    if (paint.pixels[at + 3] === 0) continue;
    const pixel = paint.pixels.slice(at, at + 3) as unknown as RGB;
    const alpha =
      pixel.reduce(
        (sum, channel, index) => sum + (channel - (ground[index] ?? 0)) * (delta[index] ?? 0),
        0
      ) / magnitude;
    const blended = ground.map((channel, index) => channel + alpha * (delta[index] ?? 0));
    // A subpixel stroke can paint no fully opaque pixel, but its visible pixels must retain
    // the expected hue and the informative shape's actual 3:1 contrast against its ground.
    if (
      alpha < 0.5 ||
      alpha > 1 ||
      !near(pixel, blended) ||
      contrast(pixel, ground) < SHAPE_CONTRAST
    )
      continue;
    count += 1;
    rows.add(Math.floor(at / 4 / paint.width));
  }
  const coverage = { count, rows: rows.size };
  expect(coverage.count, `${checkpoint}: the glyph's path paints no ink`).toBeGreaterThanOrEqual(2);
  expect(
    coverage.rows,
    `${checkpoint}: the glyph has no visible path height`
  ).toBeGreaterThanOrEqual(2);
}

async function expectSelection(
  row: Locator,
  scheme: Scheme,
  selected: boolean,
  checkpoint: string
) {
  if (selected) await expect(row).toHaveAttribute("data-selected", "true");
  else await expect(row).not.toHaveAttribute("data-selected");
  const box = await boxOf(row);
  const scope = row.page().getByTestId("issue-column");
  const top = Math.ceil(box.y) + 10;
  const left = Math.floor(box.x);
  const patches = {
    fill: { x: left + 8, y: top, width: 4, height: 12 },
    enclosure: { x: left - 1, y: top, width: 1, height: 12 },
    leading: { x: left + 1, y: top, width: 1, height: 12 },
  };
  const roles = { fill: "surface-hover", enclosure: "border", leading: "text-muted" } as const;
  const reads: Record<string, Pixels> = {};
  for (const constituent of ["fill", "enclosure", "leading"] as const) {
    const read = await pixelsIn(scope, patches[constituent], `${checkpoint}-${constituent}`);
    reads[constituent] = read;
    const coverage = colourCoverage(read, roleColour(roles[constituent], scheme));
    if (selected) {
      expect(
        coverage.count,
        `${checkpoint}: missing selected ${constituent}`
      ).toBeGreaterThanOrEqual(Math.ceil(read.height / 2));
      expect(
        coverage.rows,
        `${checkpoint}: selected ${constituent} has no vertical extent`
      ).toBeGreaterThanOrEqual(Math.ceil(read.height / 2));
    } else {
      expect(coverage.count, `${checkpoint}: released ${constituent} remains painted`).toBe(0);
    }
  }
  return reads;
}

async function expectKeyboardRing(
  row: Locator,
  scheme: Scheme,
  painted: boolean,
  checkpoint: string
) {
  const box = await boxOf(row);
  const scope = row.page().getByTestId("issue-column");
  const ring = await pixelsIn(
    scope,
    { x: Math.floor(box.x) - 4, y: Math.ceil(box.y) + 10, width: 2, height: 12 },
    checkpoint
  );
  const ink = roleColour("accent", scheme);
  const coverage = colourCoverage(ring, ink);
  const focusState = await row.evaluate((element) => {
    const style = getComputedStyle(element);
    return {
      focused: document.activeElement === element,
      keyboardVisible: element.matches(":focus-visible"),
      outlineStyle: style.outlineStyle,
      outlineWidth: style.outlineWidth,
      outlineOffset: style.outlineOffset,
      outlineColor: style.outlineColor,
    };
  });
  await test.info().attach(`${checkpoint}-focus-state`, {
    body: JSON.stringify(focusState),
    contentType: "application/json",
  });
  if (painted) {
    expect(focusState.keyboardVisible, `${checkpoint}: the row has no native keyboard focus`).toBe(
      true
    );
    expect(
      coverage.rows,
      `${checkpoint}: the keyboard focus boundary paints no ring`
    ).toBeGreaterThanOrEqual(6);
    const ground = await pixelsIn(
      scope,
      { x: Math.floor(box.x) - 6, y: Math.ceil(box.y) + 10, width: 1, height: 12 },
      `${checkpoint}-ground`
    );
    const pixel = ground.pixels.slice(0, 3) as unknown as RGB;
    expect(
      contrast(ink, pixel),
      `${checkpoint}: focus boundary is below 3:1`
    ).toBeGreaterThanOrEqual(3);
  } else {
    expect(
      coverage.count,
      `${checkpoint}: keyboard ring follows retained selection instead of actual focus`
    ).toBe(0);
  }
}

async function outsideControl(page: Page) {
  await page.evaluate(() => {
    const control = document.createElement("button");
    control.type = "button";
    control.textContent = "Outside control";
    control.dataset.outlinePaintOutside = "";
    control.style.cssText = "position:fixed;right:8px;bottom:8px;z-index:700";
    document.body.append(control);
  });
  return page.locator("[data-outline-paint-outside]");
}

async function recordBodyAtClicks(control: Locator, row: Locator) {
  const id = await row.getAttribute("data-node-id");
  expect(id).not.toBeNull();
  await control.evaluate((element, nodeId) => {
    const bodies: boolean[] = [];
    element.addEventListener("click", () => {
      const row = Array.from(document.querySelectorAll("[data-node-row]")).find(
        (candidate) => candidate.getAttribute("data-node-id") === nodeId
      );
      bodies.push(row?.querySelector("[data-node-body]") !== null && row !== undefined);
      (element as HTMLElement).dataset.outlinePaintClickBodies = JSON.stringify(bodies);
    });
  }, id);
}

async function holdOn(control: Locator) {
  const box = await boxOf(control);
  await control.page().mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await control.page().mouse.down();
  await expect(control).toBeFocused();
}

async function letGo(page: Page) {
  await page.mouse.up();
  await page.evaluate(async () => {
    const { promise, resolve } = Promise.withResolvers<void>();
    setTimeout(resolve, 0);
    await promise;
  });
}

async function markOn(row: Locator, scheme: Scheme, checkpoint: string) {
  await row.focus();
  await expect(row).toBeFocused();
  await expect(row.locator("[data-node-body]")).toHaveCount(1);
  await row.page().mouse.move(0, 0);
  await expectSelection(row, scheme, true, checkpoint);
  await expectWords(
    row.locator("[data-node-words]").first(),
    "text",
    scheme,
    `${checkpoint}-words`
  );
}

for (const scheme of ["light", "dark"] as const) {
  test.describe(`outline Row paint in ${scheme}`, () => {
    // SLOW(>=2s): reads the same comment's three paint constituents through keyboard, blur and held-pointer transitions.
    test("IssueTree direct marks retain through an outside press and release after Tab or blur", async ({
      browser,
    }) => {
      await phase(browser, seedOutlineDirectMarks, async (page, seeded) => {
        await page.emulateMedia({ colorScheme: scheme });
        await gotoIssue(page, `/issues/${seeded.key}/conversation`);
        await expectOpeningLanded(page);
        const row = nodeRow(page, seeded.first);
        const outside = await outsideControl(page);
        await expect(page.locator('[data-node-type="comment"]')).toHaveCount(2);
        await expect(row.locator("[data-node-words]")).toHaveText("The first words.");
        await expect(nodeRow(page, seeded.second).locator("[data-node-words]")).toHaveText(
          "The second words."
        );
        await outside.focus();
        const baseline = await expectSelection(row, scheme, false, "unmarked-baseline");
        await page.keyboard.press("Tab");
        await markOn(row, scheme, "1063-marked-before");
        await expectKeyboardRing(row, scheme, true, "1063-actual-keyboard-ring");
        await recordBodyAtClicks(outside, row);
        const left = await row
          .locator("[data-node-words]")
          .evaluate((element) => element.getBoundingClientRect().left);
        await holdOn(outside);
        await expect(row.locator("[data-node-body]")).toHaveCount(1);
        await expect(row.locator("[data-row-acts]")).toHaveCount(1);
        await expectSelection(row, scheme, true, "1063-retained-on-outside-control");
        await expectWords(
          row.locator("[data-node-words]"),
          "text",
          scheme,
          "1063-retained-on-outside-control-words"
        );
        await expectKeyboardRing(row, scheme, false, "1063-no-ring-on-retained-selection");
        expect(
          await row
            .locator("[data-node-words]")
            .evaluate((element) => element.getBoundingClientRect().left)
        ).toBe(left);
        await letGo(page);
        await expect(outside).toHaveAttribute("data-outline-paint-click-bodies", "[true]");
        await expect(outside).toBeFocused();
        await expect(row.locator("[data-node-body]")).toHaveCount(0);
        await expect(row.locator("[data-row-acts]")).toHaveCount(0);
        const released = await expectSelection(row, scheme, false, "1063-released");
        for (const constituent of ["fill", "enclosure", "leading"] as const) {
          expect(
            released[constituent]?.pixels,
            `1063: ${constituent} differs from its unmarked baseline`
          ).toEqual(baseline[constituent]?.pixels);
        }

        await markOn(row, scheme, "1088-marked-before-Tab");
        await page.keyboard.press("w");
        await expect(row.locator("[data-row-report]")).toHaveText(
          "No decision is recorded behind this row."
        );
        await page.keyboard.press("Tab");
        await expect(composerField(page)).toBeFocused();
        await expect(row.locator("[data-row-report]")).toHaveCount(0);
        await expect(row.locator("[data-node-body]")).toHaveCount(0);
        await expect(row.locator("[data-row-acts]")).toHaveCount(0);
        await expectSelection(row, scheme, false, "1100-released-by-Tab");

        await markOn(row, scheme, "1286-marked-before-blur");
        await row.evaluate((element) => (element as HTMLElement).blur());
        await expect(row.locator("[data-node-body]")).toHaveCount(0);
        await expectSelection(row, scheme, false, "1286-released-by-blur");
        await markOn(row, scheme, "1286-marked-before-no-control-press");
        await page.evaluate(() => {
          const plain = document.createElement("p");
          plain.textContent = "Words outside the outline";
          plain.dataset.outlinePaintPlain = "";
          plain.style.cssText = "position:fixed;right:8px;bottom:56px";
          document.body.append(plain);
        });
        const plain = page.locator("[data-outline-paint-plain]");
        await recordBodyAtClicks(plain, row);
        const box = await boxOf(plain);
        await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
        await page.mouse.down();
        await expect
          .poll(() => page.evaluate(() => document.activeElement === document.body))
          .toBe(true);
        await expect(row.locator("[data-node-body]")).toHaveCount(1);
        await expectSelection(row, scheme, true, "1286-retained-with-no-control");
        await expectWords(
          row.locator("[data-node-words]"),
          "text",
          scheme,
          "1286-retained-with-no-control-words"
        );
        await letGo(page);
        await expect(plain).toHaveAttribute("data-outline-paint-click-bodies", "[true]");
        await expect(row.locator("[data-node-body]")).toHaveCount(0);
        await expect(row.locator("[data-row-acts]")).toHaveCount(0);
        await expectSelection(row, scheme, false, "1286-released-after-no-control-press");
      });
    });

    // SLOW(>=2s): holds the real document transport before and after an outside press, then exercises the editor-never-draws release.
    test("IssueTree late editor keeps the selected paint with outside focus and never takes its caret", async ({
      browser,
    }) => {
      await phase(
        browser,
        () => seedOutlineSelection(),
        async (page, seeded) => {
          await page.emulateMedia({ colorScheme: scheme });
          const transport = await documentTransport(page, { holding: true });
          await gotoIssue(page, `/issues/${seeded.key}/conversation`);
          await expectOpeningLanded(page);
          const row = nodeRow(page, seeded.node);
          const outside = await outsideControl(page);
          await markOn(row, scheme, "3079-marked-before-edit");
          await page.keyboard.press("Enter");
          await expect(row.locator("[data-editor-box]")).toHaveCount(1);
          await holdOn(outside);
          await expectSelection(row, scheme, true, "3079-retained-during-outside-press");
          await letGo(page);
          await expect(outside).toBeFocused();
          await expectSelection(row, scheme, true, "3079-retained-before-editor-draws");
          await transport.release();
          await expect(row.locator('[contenteditable="true"]')).toHaveCount(1);
          const editable = row.locator('[contenteditable="true"]');
          await expect(row.locator('[contenteditable="true"] [data-block-id="r1"]')).toBeVisible();
          await nextFrames(page);
          await expect(outside).toBeFocused();
          expect(await caretInNode(page)).toBe(false);
          expect(
            await editable.evaluate((element) =>
              element.contains(window.getSelection()?.anchorNode ?? null)
            ),
            "3079: the late editor took a caret while the outside control held focus"
          ).toBe(false);
          await expect(row.locator("[data-node-body]")).toHaveCount(1);
          await expectSelection(row, scheme, true, "3079-retained-after-editor-draws");
          await row.focus();
          await page.keyboard.press("Escape");
          await outside.focus();
          await expect(row.locator("[data-node-body]")).toHaveCount(0);
          await expectSelection(row, scheme, false, "3079-released");
        }
      );
      await phase(
        browser,
        () => seedOutlineSelection(),
        async (page, seeded) => {
          await page.emulateMedia({ colorScheme: scheme });
          const transport = await documentTransport(page, { holding: true });
          const reads = await holdReviewReads(page, seeded.key, seeded.specId);
          try {
            await gotoIssue(page, `/issues/${seeded.key}/conversation`);
            await expectOpeningLanded(page);
            const row = nodeRow(page, seeded.node);
            await outsideControl(page);
            await markOn(row, scheme, "3233-marked-before-editor-never-draws");
            const admitted = page.waitForResponse(
              (response) =>
                response.request().method() === "GET" &&
                new URL(response.url()).pathname === `/api/v1/artifacts/${seeded.specId}/text`
            );
            await page.keyboard.press("Enter");
            await expect(row.locator("[data-editor-box]")).toHaveCount(1);
            await expect(row).toBeFocused();
            await admitted;
            reads.hold();
            await editArtifact(seeded.specId, { ops: [{ op: "delete", block: "r1" }] });
            await expect.poll(() => reads.issueReadsHeld()).toBeGreaterThan(0);
            await expect(row).toHaveCount(1);
            await transport.release();
            const editable = row.locator('[contenteditable="true"]');
            await expect(editable.locator('[data-block-id="t2"]')).toBeVisible();
            await expect(editable.locator('[data-block-id="r1"]')).toHaveCount(0);
            await nextFrames(page);
            await expect(row).toBeFocused();
            await page.keyboard.press("Shift");
            await expect(row).toBeFocused();
            // First Tab enters the editable; the second Tab leaves the unplaced editor, ending
            // editing (`useNodeEditing.ts` `endUnplaced(movedOn)`) and releasing the row's paint.
            await page.keyboard.press("Tab");
            await expect(editable).toBeFocused();
            await page.keyboard.press("Tab");
            await expect(row.locator("[data-editor-box]")).toHaveCount(0);
            await expect(row.locator("[data-node-body]")).toHaveCount(0);
            await expectSelection(row, scheme, false, "3233-released-editor-never-draws");
          } finally {
            reads.release();
            await transport.release();
          }
        }
      );
    });

    // SLOW(>=2s): each shared-helper caller enters a live document before its original release action.
    test("IssueTree rowLetGo callers release paint only after their marked-before state", async ({
      browser,
    }) => {
      test.setTimeout(120_000);
      for (const caller of [2251, 4378, 4493, 4547, 4608, 12601] as const) {
        await phase(
          browser,
          () => seedOutlineSelection(caller === 4493 ? "task" : "statement", true),
          async (page, seeded) => {
            await page.emulateMedia({ colorScheme: scheme });
            if (caller === 4608) {
              await createComment(seeded.key, {
                body: "A reference on the statement.",
                anchor: { artifact: seeded.slug, quote: "A statement of the spec." },
              });
              await createComment(seeded.key, {
                body: "A reference below it.",
                anchor: { artifact: seeded.slug, quote: "The task below the statement." },
              });
            }
            await gotoIssue(page, `/issues/${seeded.key}/conversation`);
            await expectOpeningLanded(page);
            if (caller === 4493) {
              await unfoldEveryBranch(page);
              await expect(nodeRow(page, seeded.node)).toHaveAttribute(
                "data-node-type",
                "plan_task"
              );
            }
            const row = nodeRow(page, seeded.node);
            await outsideControl(page);
            const before = (await getArtifactText(seeded.specId)).markdown;
            await markOn(row, scheme, `${caller}-marked-before-edit`);
            await page.keyboard.press("Enter");
            const editable = row.locator('[contenteditable="true"]');
            await expect(editable).toBeFocused();
            await expectSelection(row, scheme, true, `${caller}-marked-while-editing`);
            const otherLink = editable.locator('[data-block-id="t2"] header a[href]');
            await expect(otherLink).toHaveCount(1);
            let released = row;
            if (caller === 2251) {
              released = nodeRow(page, seeded.last);
              await markOn(released, scheme, "2251-marked-after-script-focus");
            } else if (caller === 12601) {
              await editArtifact(seeded.specId, {
                ops: ["r0", "r1", "t2"].map((block) => ({ op: "delete" as const, block })),
              });
              await expect(row).toHaveCount(0);
              expect(await caretInNode(page)).toBe(false);
              await expect(page.locator("[data-editor-box]")).toHaveCount(0);
              await nextFrames(page);
              expect(await page.evaluate(() => document.activeElement === document.body)).toBe(
                true
              );
              released = nodeRow(page, seeded.first);
              await page.keyboard.press("Tab");
              await expect(released).toBeFocused();
              await markOn(released, scheme, "12601-marked-after-return");
            } else if (caller === 4493) {
              await page.keyboard.press("Tab");
              await expectSelection(row, scheme, true, "4493-marked-on-own-link");
              await expect(editable.locator('[data-block-id="r1"] header a[href]')).toBeFocused();
              await expect(editable).toHaveCount(1);
            } else if (caller === 4547) {
              await editable.dispatchEvent("touchstart");
              await editable.dispatchEvent("touchend");
              await selectTextIn(page, editable.locator('[data-block-id="r1"]'), "statement");
              const bar = row.locator(".dispatch-action-bar");
              await expect(bar).toBeVisible();
              for (const name of ["Comment", "Suggest", "Ask", "Define"]) {
                await page.keyboard.press("Tab");
                await expect(bar.getByRole("button", { name, exact: true })).toBeFocused();
                await expectSelection(row, scheme, true, `4547-marked-on-${name}`);
                await expect(editable).toHaveCount(1);
              }
            } else if (caller === 4608) {
              await page.keyboard.press("Tab");
              await expect
                .poll(() =>
                  row.evaluate((element) => {
                    const named = document.activeElement?.getAttribute("data-block-references");
                    if (!named) return false;
                    const block = element.querySelector(
                      `[contenteditable="true"] [data-block-id="${CSS.escape(named)}"]`
                    );
                    return block?.closest('[data-block-id="r1"]') !== null && block !== null;
                  })
                )
                .toBe(true);
              await expectSelection(row, scheme, true, "4608-marked-on-own-reference");
              await page.keyboard.press("Shift+Tab");
              await expect(editable).toBeFocused();
              await page.keyboard.press("Tab");
            }
            await page.keyboard.press("Tab");
            await expect(composerField(page)).toBeFocused();
            await expect(row.locator('[contenteditable="true"]')).toHaveCount(0);
            await expect(row.locator("[data-node-body]")).toHaveCount(0);
            await expect(released.locator('[contenteditable="true"]')).toHaveCount(0);
            await expect(released.locator("[data-node-body]")).toHaveCount(0);
            await expectSelection(released, scheme, false, `${caller}-released`);
            if (caller !== 12601)
              expect((await getArtifactText(seeded.specId)).markdown).toBe(before);
          }
        );
      }
    });

    // SLOW(>=2s): reads every standing and ownership carrier in a stored Decisions fixture, then changes the reviewed decision.
    test("Decisions standing paint, separate Unsure and the reader-owned answer edge", async ({
      browser,
    }) => {
      await phase(browser, seedOutlineStanding, async (page, seeded) => {
        await page.emulateMedia({ colorScheme: scheme });
        await gotoIssue(page, `/issues/${seeded.key}/decisions`);
        await expectOpeningLanded(page);
        const row = (id: string) => nodeRow(page, `${seeded.slug}#b-${id}`);
        const foot = page.locator("[data-decisions-foot] button");
        await foot.click();
        const outside = await outsideControl(page);
        await outside.focus();
        const standing = [
          ["second", "Waiting for review", "attention", "decision-waiting-review"],
          ["kept", "Kept by alice", "success", "decision-kept"],
          ["replaced", "Replaced", "text-muted", "decision-replaced"],
          ["minor", "Waiting for review", "text-muted", "decision-waiting-review"],
        ] as const;
        for (const [id, word, role, glyph] of standing) {
          const standingRow = row(id);
          const status = standingRow.locator('[data-row-part="status"] [data-node-state]');
          await expect(standingRow).toHaveAttribute(
            "data-node-state",
            id === "kept" || id === "replaced" ? id : "waiting_review"
          );
          await expect(status).toHaveText(word);
          if (id === "kept")
            await expect(standingRow.locator("[data-kept-by][data-author-text]")).toHaveText(
              "alice"
            );
          await expectWords(status, role, scheme, `${id}-standing`);
          const painted = status.locator("..");
          if (id === "second") {
            const colours = await renderedColours(painted);
            expect(near(colours.ground, roleColour("attention-tint", scheme))).toBe(true);
            const crop = await pixelsIn(
              painted,
              inside(await boxOf(painted)),
              "second-attention-ground"
            );
            expect(
              colourCoverage(crop, roleColour("attention-tint", scheme)).count
            ).toBeGreaterThan(4);
          }
          await expect(painted.locator(`svg[data-glyph="${glyph}"] path`)).toHaveAttribute(
            "d",
            /\S/
          );
          const shapes = (await shapesPainted(page)).find(
            (shape) => shape.id === `${seeded.slug}#b-${id}`
          )?.shapes;
          expect(shapes?.find((shape) => shape.token === glyph)?.contrast).toBeGreaterThanOrEqual(
            SHAPE_CONTRAST
          );
          await expectGlyph(painted, glyph, role, scheme, `${id}-standing-visible-shape`);
        }
        await expect(row("second").locator("[data-node-unsure]")).toHaveText("Unsure");
        await expect(row("first").locator("[data-node-unsure]")).toHaveCount(0);
        const declined = nodeRow(page, seeded.declined);
        await expect(declined).toHaveAttribute("data-node-state", "declined");
        await expect(declined.locator('[data-row-part="status"] [data-node-state]')).toHaveText(
          "Declined"
        );
        await expect(declined.locator("[data-declined-by]")).toHaveText("alice");
        await expectGlyph(
          declined.locator("[data-declined-by]"),
          "author-person",
          "text-muted",
          scheme,
          "declined-person-visible-shape"
        );
        await expectWords(
          declined.locator('[data-row-part="status"] [data-node-state]'),
          "text-muted",
          scheme,
          "declined-actual-standing-branch"
        );
        await expectGlyph(
          declined.locator('[data-row-part="status"]'),
          "ask-declined",
          "text-muted",
          scheme,
          "declined-visible-shape"
        );
        await expect(declined.locator("[data-declined-note]")).toHaveText(
          "The release owner decides this one."
        );
        await expect(declined.locator("[data-node-answer]")).toHaveCount(0);
        const own = row("a-answered");
        await expect(own).toHaveAttribute("data-node-type", "ask");
        const other = nodeRow(page, seeded.other);
        const edge = async (checkpoint: string) => {
          await own.scrollIntoViewIfNeeded();
          await expect(own.locator("[data-node-words]")).toHaveText(
            "Does the built page work for you?"
          );
          await expect
            .poll(() =>
              own
                .locator("[data-answer-text] p")
                .evaluateAll((paragraphs) => paragraphs.map((paragraph) => paragraph.textContent))
            )
            .toEqual(["Keep the rail.", "It is 56 px wide -  no wider."]);
          expect(
            await own
              .locator("[data-node-option]")
              .evaluateAll((options) =>
                options.map((option) => [
                  option.getAttribute("data-node-option"),
                  option.textContent,
                ])
              )
          ).toEqual([
            ["", "○Works"],
            ["chosen", "●Changes needed"],
          ]);
          await expect(own.locator("[data-answer-author]")).toHaveText("alice");
          const geometry = await own.evaluate((element) => {
            const answer = element.querySelector<HTMLElement>("[data-node-answer]");
            const words = element.querySelector("[data-node-words]");
            const text = answer?.querySelector("[data-answer-text]");
            if (!answer || !words || !text)
              throw new Error("the own-answer fixture has no text carrier");
            const box = answer.getBoundingClientRect();
            const parent = element
              .querySelector('[data-row-part="words"]')
              ?.getBoundingClientRect();
            const range = document.createRange();
            range.selectNodeContents(text);
            const rects = Array.from(range.getClientRects(), (rect) => ({
              x: rect.x,
              right: rect.right,
              y: rect.y,
              bottom: rect.bottom,
            }));
            const style = getComputedStyle(answer);
            return {
              x: box.x,
              y: box.y,
              width: box.width,
              height: box.height,
              firstEdge: words.getBoundingClientRect().left,
              padding: Number.parseFloat(style.paddingLeft),
              rule: Number.parseFloat(style.borderLeftWidth),
              colour: style.borderLeftColor,
              rects,
              parent: parent ? { x: parent.x, right: parent.right } : null,
            };
          });
          expect([4, 8, 12, 16, 24, 32]).toContain(geometry.padding);
          expect(geometry.x).toBeCloseTo(geometry.firstEdge, 1);
          expect(geometry.rule).toBe(2);
          expect(geometry.rects.length).toBeGreaterThan(0);
          for (const rect of geometry.rects) {
            expect(rect.x - (geometry.x + geometry.rule)).toBeGreaterThanOrEqual(
              geometry.padding - 0.5
            );
            expect(rect.y).toBeGreaterThanOrEqual(geometry.y);
            expect(rect.bottom).toBeLessThanOrEqual(geometry.y + geometry.height);
            expect(rect.right).toBeLessThanOrEqual(geometry.x + geometry.width + 0.5);
            expect(rect.x).toBeGreaterThanOrEqual(geometry.parent?.x ?? Number.POSITIVE_INFINITY);
            expect(rect.right).toBeLessThanOrEqual(geometry.parent?.right ?? 0);
          }
          const rule = await pixelsIn(
            own.locator("[data-node-answer]"),
            {
              x: Math.ceil(geometry.x),
              y: Math.ceil(geometry.y) + 4,
              width: 2,
              height: Math.min(12, Math.floor(geometry.height) - 8),
            },
            `${checkpoint}-ink-rule`
          );
          expect(colourCoverage(rule, roleColour("text", scheme)).rows).toBeGreaterThanOrEqual(
            Math.ceil(rule.height / 2)
          );
          const paragraphs = own.locator("[data-answer-text] p");
          await expect(paragraphs).toHaveCount(2);
          for (let index = 0; index < 2; index += 1) {
            await expectWords(
              paragraphs.nth(index),
              "text",
              scheme,
              `${checkpoint}-contained-words-${index}`
            );
          }
        };
        await edge("own-answer-before-focus");
        await own.focus();
        await expect(own).toBeFocused();
        await edge("own-answer-after-focus");
        await expect(
          page.locator(`[data-decisions-body] [data-node-id="${seeded.slug}#b-reading"]`)
        ).toHaveCount(0);
        await expect(page.locator("[data-decisions-body]")).not.toContainText(
          "The reader wants the rail kept."
        );
        await expect(other.locator("[data-answer-author]")).toHaveText("bob");
        expect(
          await other
            .locator("[data-node-answer]")
            .evaluate((element) => Number.parseFloat(getComputedStyle(element).borderLeftWidth))
        ).toBe(0);
        await expectWords(
          other.locator("[data-answer-text]"),
          "text",
          scheme,
          "other-person-answer-comparison"
        );

        const second = row("second");
        await second.focus();
        await page.keyboard.press("Shift+C");
        const change = second.locator("form");
        await change.getByRole("textbox").fill("Name the read, please.");
        await change.getByRole("button", { name: "Send change", exact: true }).click();
        await expect(second).toHaveAttribute("data-node-state", "change_requested");
        await expect(second.locator('[data-row-part="status"] [data-node-state]')).toHaveText(
          "Change requested"
        );
        await expectWords(
          second.locator('[data-row-part="status"] [data-node-state]'),
          "progress",
          scheme,
          "change-requested-standing"
        );
        await expectGlyph(
          second.locator('[data-row-part="status"]'),
          "decision-change-requested",
          "progress",
          scheme,
          "change-requested-visible-shape"
        );
      });
    });

    // SLOW(>=2s): replays both Decisions mark pairs, including the refused-asks Retry destination.
    test("Decisions mark pairs connect mark-on to Tab and Shift+Tab release", async ({
      browser,
    }) => {
      await phase(browser, seedOutlineStanding, async (page, seeded) => {
        await page.emulateMedia({ colorScheme: scheme });
        await gotoIssue(page, `/issues/${seeded.key}/decisions`);
        await expectOpeningLanded(page);
        const row = nodeRow(page, `${seeded.slug}#b-first`);
        await markOn(row, scheme, "680-mark-on");
        await page.keyboard.press("Tab");
        await expect(page.locator("[data-decisions-foot] button")).toBeFocused();
        await expect(row.locator("[data-node-body]")).toHaveCount(0);
        await expectSelection(row, scheme, false, "684-mark-off");
      });
      await phase(browser, seedOutlineStanding, async (page, seeded) => {
        await page.emulateMedia({ colorScheme: scheme });
        await page.route(`**/api/v1/issues/${seeded.key}/asks*`, (route) =>
          route.fulfill({
            status: 503,
            contentType: "application/json",
            body: JSON.stringify({
              error: { code: "UNAVAILABLE", message: "The asks could not be read." },
            }),
          })
        );
        await gotoIssue(page, `/issues/${seeded.key}/decisions`);
        const retry = page
          .locator("[data-decisions-body]")
          .getByRole("button", { name: "Retry", exact: true });
        await expect(retry).toBeVisible();
        const row = nodeRow(page, `${seeded.slug}#b-first`);
        await markOn(row, scheme, "815-mark-on");
        await page.keyboard.press("Shift+Tab");
        await expect(retry).toBeFocused();
        await expect(row.locator("[data-node-body]")).toHaveCount(0);
        await expectSelection(row, scheme, false, "819-mark-off");
      });
    });

    // SLOW(>=2s): paints requirement, reading and option fixtures through actual hover, held and chosen states.
    test("NodeRow kinds stay neutral, reading keeps its unique path and only waiting options use attention", async ({
      browser,
    }) => {
      await phase(browser, seedOutlineKinds, async (page, seeded) => {
        await page.emulateMedia({ colorScheme: scheme });
        await gotoIssue(page, `/issues/${seeded.key}/conversation`);
        await expectOpeningLanded(page);
        await unfoldEveryBranch(page);
        const outside = await outsideControl(page);
        await outside.focus();
        for (const [id, word, glyph] of [
          [seeded.node, "statement", "requirement"],
          [seeded.planNode, "requirement", null],
          [seeded.reading, "reading", "reading"],
          [seeded.open, "question", "ask"],
          [seeded.decision, "decision", "decision"],
        ] as const) {
          const row = nodeRow(page, id);
          const tag = row.locator("[data-node-tag]");
          await expect(tag).toHaveText(word);
          await expectWords(tag, "text-muted", scheme, `${word}-${id}-neutral-tag`);
          const bullet = row.locator('[data-row-part="mark"] i');
          await bullet.scrollIntoViewIfNeeded();
          const pixels = await pixelsIn(
            bullet,
            inside(await boxOf(bullet)),
            `${word}-${id}-neutral-bullet`
          );
          expect(
            colourCoverage(pixels, roleColour("text-muted", scheme)).count
          ).toBeGreaterThanOrEqual(4);
          const bulletGround = (await renderedColours(bullet.locator(".."))).ground;
          expect(
            contrast(roleColour("text-muted", scheme), bulletGround.slice(0, 3) as unknown as RGB),
            `${word}-${id}-neutral-bullet: the mark is below 3:1 on its actual ground`
          ).toBeGreaterThanOrEqual(SHAPE_CONTRAST);
          if (glyph === null) await expect(tag.locator("svg")).toHaveCount(0);
          else {
            await expect(tag.locator("svg")).toHaveAttribute("data-glyph", glyph);
            const painted = (await shapesPainted(page))
              .find((entry) => entry.id === id)
              ?.shapes.find((entry) => entry.token === glyph);
            expect(painted?.contrast).toBeGreaterThanOrEqual(SHAPE_CONTRAST);
            await expectGlyph(tag, glyph, "text-muted", scheme, `${id}-kind-visible-path`);
          }
        }
        const reading = nodeRow(page, seeded.reading).locator("[data-node-tag] svg path");
        await expect(reading).toHaveAttribute(
          "d",
          "M1 3 h5 l2 2 l2 -2 h5 v10 h-5 l-2 2 l-2 -2 h-5 Z M8 5 v10"
        );
        const inventory = await page.locator("svg[data-glyph] path").evaluateAll((paths) =>
          paths.map((path) => ({
            token: path.parentElement?.getAttribute("data-glyph"),
            path: path.getAttribute("d"),
          }))
        );
        const otherPaths = inventory.filter(({ token }) => token !== "reading");
        expect(otherPaths.length).toBeGreaterThan(0);
        for (const { path } of otherPaths) expect(path).toMatch(/\S/);
        expect(
          otherPaths.some(
            ({ path }) => path === "M1 3 h5 l2 2 l2 -2 h5 v10 h-5 l-2 2 l-2 -2 h-5 Z M8 5 v10"
          )
        ).toBe(false);
        for (const [id, role] of [
          [seeded.open, "attention"],
          [seeded.quiet, "text-muted"],
        ] as const) {
          const row = nodeRow(page, id);
          const option = row.locator('[data-pick-option="1024 px"]');
          const words = option.locator("[data-author-text]").first();
          const mark = option.locator("[data-page-chrome]").first();
          await expect(option).toHaveText("○1024 px");
          await expect(mark).toHaveText("○");
          await expectWords(
            mark,
            role,
            scheme,
            `${id}-option-rest-mark`,
            role === "attention" ? "attention-tint" : undefined
          );
          await expectWords(
            words,
            role,
            scheme,
            `${id}-option-rest`,
            role === "attention" ? "attention-tint" : undefined
          );
          await option.hover();
          await expectWords(
            words,
            role,
            scheme,
            `${id}-option-hover`,
            role === "attention" ? "attention-tint" : undefined
          );
          await expectWords(
            mark,
            role,
            scheme,
            `${id}-option-hover-mark`,
            role === "attention" ? "attention-tint" : undefined
          );
          await page.mouse.down();
          await expect(outside).toBeFocused();
          await expectWords(
            words,
            role,
            scheme,
            `${id}-option-held`,
            role === "attention" ? "attention-tint" : undefined
          );
          await expectWords(
            mark,
            role,
            scheme,
            `${id}-option-held-mark`,
            role === "attention" ? "attention-tint" : undefined
          );
          if (id === seeded.open) {
            await letGo(page);
            await expect(option).toHaveAttribute("aria-pressed", "true");
            await expect(mark).toHaveText("●");
            await expectWords(mark, role, scheme, `${id}-option-chosen-mark`, "attention-tint");
            await expectWords(words, role, scheme, `${id}-option-chosen`, "attention-tint");
            await outside.focus();
          } else {
            await page.mouse.move(0, 0);
            await page.mouse.up();
          }
        }
      });
    });

    // SLOW(>=2s): selects three stored nodes by tree keys and opens Details by Shift+M for each full-date checkpoint.
    test("Time full dates are visible through keyboard Details and follow timed and undated rows", async ({
      browser,
    }) => {
      await phase(browser, seedOutlineTime, async (page, seeded) => {
        await page.emulateMedia({ colorScheme: scheme });
        await gotoIssue(page, `/issues/${seeded.key}/conversation`);
        await expectOpeningLanded(page);
        await unfoldEveryBranch(page);
        const rows = nodeRows(page);
        const undated = nodeRow(page, seeded.node);
        await expect(undated).toHaveAttribute("data-node-type", "requirement");
        await expect(undated.locator("time")).toHaveCount(0);
        for (const { id } of seeded.timed) await expect(nodeRow(page, id)).toHaveCount(1);
        const order = await rows.evaluateAll((elements) =>
          elements.map((element) => element.getAttribute("data-node-id"))
        );
        const choose = async (id: string) => {
          const index = order.indexOf(id);
          expect(index, `the ordered outline has no row for ${id}`).toBeGreaterThanOrEqual(0);
          await page.keyboard.press("Home");
          await expect(rows.first()).toBeFocused();
          for (let step = 0; step < index; step += 1) await page.keyboard.press("ArrowDown");
          await expect(nodeRow(page, id)).toBeFocused();
        };
        const expected = await page.evaluate(
          (timed) =>
            timed.map(({ id, at }) => {
              const date = new Date(at);
              const day = date.toLocaleDateString("en-GB", { day: "numeric", month: "short" });
              return {
                id,
                at,
                full: date.toLocaleString(),
                short:
                  date.getFullYear() === new Date().getFullYear()
                    ? day
                    : `${day} ${date.getFullYear()}`,
              };
            }),
          seeded.timed
        );
        await page.keyboard.press("j");
        await expect(rows.first()).toBeFocused();
        const facts = marginShell(page).getByTestId("focused-node-facts");
        const timeLabel = facts.locator("dt").filter({ hasText: /^Time:$/ });
        const value = timeLabel.locator("..").locator(":scope > dd");
        const previous: string[] = [];
        for (const [index, timed] of expected.entries()) {
          await choose(timed.id);
          const time = nodeRow(page, timed.id).locator("time[data-node-time]");
          await expect(time).toHaveCount(1);
          await expect(time).toHaveText(timed.short);
          await expect(time).toBeVisible();
          await expect(time.locator("*")).toHaveCount(0);
          await expect(time).toHaveAttribute("datetime", timed.at);
          await expect(time).toHaveJSProperty("tabIndex", -1);
          await expect(time).toHaveAttribute("aria-description", timed.full);
          await expect(time).toHaveAccessibleDescription(timed.full);
          await expect(time).not.toHaveAttribute("aria-describedby");
          await expect(time).not.toHaveAttribute("data-base-ui-tooltip-trigger");
          await expect(marginShell(page)).toBeHidden();
          await openDetails(page);
          await expect(facts).toHaveAttribute("data-focused-node", timed.id);
          const checkpoint =
            index === 0
              ? "time-first-keyboard-details-visible-value"
              : "time-second-keyboard-details-visible-value";
          await expect(value, checkpoint).toHaveText(timed.full);
          expect(await value.textContent(), checkpoint).toBe(timed.full);
          await expectWords(value, "text", scheme, checkpoint);
          await expect(value.locator("time, button, a, input, [tabindex]")).toHaveCount(0);
          await expect(page.getByRole("tooltip")).toHaveCount(0);
          for (const full of previous) await expect(facts).not.toContainText(full);
          previous.push(timed.full);
          await closeDetails(page);
          await expect(nodeRow(page, timed.id)).toBeFocused();
        }
        expect(new Set(previous).size, "the fixture must exercise two different full dates").toBe(
          2
        );
        await choose(seeded.node);
        await expect(undated.locator("time")).toHaveCount(0);
        await expect(marginShell(page)).toBeHidden();
        await openDetails(page);
        await expect(facts).toHaveAttribute("data-focused-node", seeded.node);
        await expect(facts).toBeVisible();
        await expect(timeLabel, "time-undated-keyboard-details-has-no-time-fact").toHaveCount(0);
        for (const full of previous) await expect(facts).not.toContainText(full);
      });
    });
  });
}
