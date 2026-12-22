import { expect, type Locator, type Page, test } from "@playwright/test";
import { expectedRoles, SCHEMES, type Scheme } from "./rows";

const WIDTHS = [1440, 1024, 390] as const;
const COPY_TEXT = "dispatch://CORE-72";
const TITLE = "Keep the full title beside the issue key even when the list shortens it";
const PREVIEW = "Read the original note before closing the review and publishing the changes.";
const WRITER = "Legion architect with a long display name";
const part = (root: Locator, name: string) => root.locator(`[data-row-part="${name}"]`);

async function openRows(page: Page, width: number, scheme: Scheme = "light") {
  await page.emulateMedia({ colorScheme: scheme });
  await page.setViewportSize({ width, height: 900 });
  // A fragment-only navigation reuses the document and the host's React state.
  await page.goto(`/?row-proof=${scheme}-${width}#row`);
  await expect(page.getByRole("heading", { name: "Rows and forms" })).toBeVisible();
  await page.evaluate(() => document.fonts.ready.then(() => undefined));
}

async function box(locator: Locator) {
  const value = await locator.boundingBox();
  if (value === null || value.width <= 0 || value.height <= 0)
    throw new Error(`No drawn box for ${locator}`);
  return value;
}

/** Read the actual CSS paint in sRGB over the face on which it is drawn. */
function paintWitness(target: Locator, property: "color" | "stroke" | "fill", expected: string) {
  return target.evaluate(
    (node, [property, expected]) => {
      const canvas = document.createElement("canvas");
      canvas.width = canvas.height = 1;
      const context = canvas.getContext("2d");
      if (context === null) throw new Error("No sRGB canvas for the Row color witness");
      const sample = (colors: readonly string[]) => {
        context.clearRect(0, 0, 1, 1);
        for (const color of colors) {
          if (!CSS.supports("color", color)) throw new Error(`Not a visible CSS paint: ${color}`);
          context.fillStyle = color;
          context.fillRect(0, 0, 1, 1);
        }
        const [red, green, blue, alpha] = Array.from(context.getImageData(0, 0, 1, 1).data);
        if (alpha !== 255) throw new Error("Row paint has no opaque backdrop");
        return [red ?? 0, green ?? 0, blue ?? 0];
      };
      const luminance = (rgb: number[]) =>
        rgb.reduce((sum, channel, index) => {
          const srgb = channel / 255;
          const linear = srgb <= 0.04045 ? srgb / 12.92 : ((srgb + 0.055) / 1.055) ** 2.4;
          return sum + linear * ([0.2126, 0.7152, 0.0722][index] ?? 0);
        }, 0);
      const backgrounds: string[] = [];
      for (let current: Element | null = node; current !== null; current = current.parentElement) {
        backgrounds.push(getComputedStyle(current).backgroundColor);
      }
      backgrounds.reverse();
      const style = getComputedStyle(node);
      const actual = style.getPropertyValue(property);
      const paint = actual.toLowerCase() === "currentcolor" ? style.color : actual;
      const background = sample(backgrounds);
      const ink = sample([...backgrounds, paint]);
      const expectedInk = sample([expected]);
      const a = luminance(ink);
      const b = luminance(background);
      return {
        ink,
        expectedInk,
        background,
        contrast: (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05),
      };
    },
    [property, expected] as const
  );
}

test("Proposed uses warning ink with 4.5:1 text contrast in both schemes", async ({
  page,
}, info) => {
  for (const scheme of SCHEMES) {
    await openRows(page, 1440, scheme);
    await page.getByRole("button", { name: "Show Proposed", exact: true }).click();
    const label = page.getByTestId("general-row").getByText("Proposed", { exact: true });
    await expect(label).toBeVisible();
    const witness = await paintWitness(
      label,
      "color",
      scheme === "light" ? "oklch(47.3% .137 46.201)" : "oklch(87.9% .169 91.605)"
    );
    await info.attach(`proposed-${scheme}`, {
      body: JSON.stringify(witness),
      contentType: "application/json",
    });
    expect.soft(witness.contrast, `${scheme} Proposed text contrast`).toBeGreaterThanOrEqual(4.5);
    expect.soft(witness.ink, `${scheme} Proposed warning ink`).toEqual(witness.expectedInk);
  }
});

test("the general Row follows the captured outline layout without overflow", async ({
  page,
}, info) => {
  // NodeRow at a159b46f: Chromium and WebKit measured these offsets from data-node-card
  // for the same title, decision, author and date. 885 px checks reflow, not a capture.
  for (const [width, capture] of [
    [1440, { wordStart: 26, foldStart: 0, foldWidth: 18 }],
    [1024, { wordStart: 26, foldStart: 0, foldWidth: 18 }],
    [885, undefined],
    [390, { wordStart: 22, foldStart: -4, foldWidth: 24 }],
  ] as const) {
    await openRows(page, width);
    const row = page.getByTestId("general-row");
    await page.getByRole("button", { name: "Show Proposed", exact: true }).click();
    const status = part(row, "status").getByText("Proposed", { exact: true });
    await expect(status).toBeVisible();
    const words = await box(part(row, "words"));
    const title = row.getByRole("link", { name: "Retain the review layout", exact: true });
    const wordStart = await box(title);
    const mark = await box(part(row, "mark"));
    const unfold = row.getByRole("button", { name: "Unfold requirement", exact: true });
    const foldBox = await box(unfold);
    const actions = await box(part(row, "actions"));
    const attribution = await box(part(row, "attribution"));
    const tag = await box(row.getByText("Decision", { exact: true }));
    const who = await box(row.getByRole("link", { name: "Robin Diaz", exact: true }));
    const time = await box(row.locator("time"));
    const state = await box(status);
    const frame = await box(row);
    const at = (name: string) => `${width}px: ${name}`;
    const middle = (part: { y: number; height: number }) => part.y + part.height / 2;

    if (capture !== undefined) {
      expect
        .soft(wordStart.x - frame.x, at("words start at the captured offset"))
        .toBeCloseTo(capture.wordStart, 0);
      expect
        .soft(foldBox.x - frame.x, at("fold starts in the captured mark column"))
        .toBeCloseTo(capture.foldStart, 0);
      expect.soft(foldBox.width, at("fold target width")).toBeCloseTo(capture.foldWidth, 0);
      expect
        .soft(foldBox.x + foldBox.width, at("fold target does not cover the words"))
        .toBeLessThanOrEqual(wordStart.x);
    }
    expect.soft(mark.x + mark.width, at("mark precedes words")).toBeLessThanOrEqual(words.x + 1);
    expect.soft(who.x, at("author follows kind")).toBeGreaterThan(tag.x);
    expect.soft(time.x, at("time follows author")).toBeGreaterThan(who.x);
    expect.soft(actions.x, at("actions align with words")).toBeCloseTo(words.x, 0);
    expect
      .soft(actions.y, at("actions are under words"))
      .toBeGreaterThanOrEqual(words.y + words.height - 1);
    if (width === 390) {
      expect.soft(attribution.x, at("phone metadata starts below words")).toBeCloseTo(words.x, 0);
      expect
        .soft(tag.y, at("phone metadata follows actions"))
        .toBeGreaterThanOrEqual(actions.y + actions.height - 1);
      expect.soft(state.x, at("phone state follows time")).toBeGreaterThan(time.x);
      expect
        .soft(Math.abs(middle(state) - middle(time)), at("phone state shares the metadata line"))
        .toBeLessThanOrEqual(2);
    } else {
      expect
        .soft(tag.x, at("desktop metadata is right of words"))
        .toBeGreaterThan(words.x + words.width - 1);
      expect
        .soft(tag.y, at("desktop metadata starts with words"))
        .toBeLessThan(words.y + words.height);
      expect
        .soft(state.y, at("desktop status sits below attribution"))
        .toBeGreaterThanOrEqual(tag.y + tag.height - 1);
    }
    for (const place of [words, mark, actions, tag, who, time, state]) {
      expect
        .soft(place.x + place.width, at("each part stays within the row"))
        .toBeLessThanOrEqual(frame.x + frame.width + 1);
    }
    expect
      .soft(
        await row.evaluate((node) => node.scrollWidth - node.clientWidth),
        at("no horizontal overflow")
      )
      .toBeLessThanOrEqual(1);
    await info.attach(`general-layout-${width}`, {
      body: JSON.stringify({
        frame,
        words,
        wordStart,
        mark,
        foldBox,
        actions,
        attribution,
        tag,
        who,
        time,
        state,
      }),
      contentType: "application/json",
    });

    const fold = row.getByRole("button", { name: "Fold requirement", exact: true });
    const body = row.getByText("The host keeps the row open until it receives a fold press.");
    await expect(unfold).toHaveAttribute("aria-expanded", "false");
    await expect(body).toBeHidden();
    await unfold.click();
    await expect(fold).toHaveAttribute("aria-expanded", "true");
    await expect(body).toBeVisible();
    // The last state-setting button precedes Row in the fixture's tab order.
    await page.getByRole("button", { name: "Show Overtaken", exact: true }).focus();
    await page.keyboard.press("Tab");
    await expect(fold).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(unfold).toBeFocused();
    await expect(unfold).toHaveAttribute("aria-expanded", "false");
    await expect(body).toBeHidden();
    await page.keyboard.press("Space");
    await expect(fold).toBeFocused();
    await expect(fold).toHaveAttribute("aria-expanded", "true");
    await expect(body).toBeVisible();
  }
});

const TYPED_MARKS = [
  ["status", "Done"],
  ["kind", "Decision"],
] as const;

test("outline leaf marks are directly named without a fold button", async ({ page }) => {
  await openRows(page, 390);
  for (const [id, name] of TYPED_MARKS) {
    const mark = part(page.getByTestId(`leaf-${id}`), "mark");
    await expect(mark).toMatchAriaSnapshot(`
      - /children: deep-equal
      - img "${name}"
    `);
  }
});

test("outline leaf and fold bullets both draw a 7 px dot", async ({ page }) => {
  await openRows(page, 390);
  for (const id of ["leaf-bullet", "fold-bullet"]) {
    const dot = part(page.getByTestId(id), "mark").locator("circle[fill='currentColor']");
    const { width, height } = await box(dot);
    expect.soft([width, height], `${id}: 7 px dot`).toEqual([7, 7]);
  }
});

for (const [id, name] of TYPED_MARKS) {
  test(`outline ${id} mark is a named sibling of a childless fold`, async ({ page }) => {
    await openRows(page, 390);
    const mark = part(page.getByTestId(`fold-${id}`), "mark");
    await expect(mark).toMatchAriaSnapshot(`
      - /children: deep-equal
      - button "Unfold ${id}" [expanded=false]
      - img "${name}"
    `);
  });

  test(`outline ${id} fold keeps keyboard order, focus and geometry`, async ({ page }, info) => {
    for (const [width, wordStart, foldStart, foldWidth] of [
      [1440, 26, 0, 18],
      [1024, 26, 0, 18],
      [390, 22, -4, 24],
    ] as const) {
      await openRows(page, width);
      const host = page.getByTestId(`fold-${id}`);
      const mark = part(host, "mark");
      const fold = mark.getByRole("button");
      const title = host.getByRole("link", { name: `Read ${id}`, exact: true });
      const presses = host.getByTestId("fold-presses");
      const body = host.getByText(`Open ${id}`, { exact: true });
      await host.getByRole("button", { name: `Before ${id}`, exact: true }).focus();
      await page.keyboard.press("Tab");
      await expect(fold).toBeFocused();
      await expect(fold).toHaveAccessibleName(`Unfold ${id}`);
      await expect(fold).toHaveAttribute("aria-expanded", "false");
      await expect(presses).toHaveText("Fold presses: 0");
      await expect(body).toBeHidden();

      const geometry = async () => {
        const frame = await box(host.locator("[data-row-layout]"));
        const words = await box(title);
        const target = await box(fold);
        const place = await box(mark);
        const outline = await fold.evaluate((node) => {
          const computed = getComputedStyle(node);
          const { outlineColor, outlineOffset, outlineStyle, outlineWidth } = computed;
          return { outlineColor, outlineOffset, outlineStyle, outlineWidth };
        });
        return {
          wordStart: words.x - frame.x,
          foldStart: target.x - frame.x,
          foldTop: target.y - frame.y,
          foldWidth: target.width,
          foldHeight: target.height,
          markWidth: place.width,
          outline,
        };
      };
      const closed = await geometry();
      expect(closed.wordStart).toBeCloseTo(wordStart, 0);
      expect(closed.foldStart).toBeCloseTo(foldStart, 0);
      expect(closed.foldWidth).toBeCloseTo(foldWidth, 0);
      expect(closed.foldHeight).toBe(24);
      expect(closed.outline).toMatchObject({
        outlineOffset: "2px",
        outlineStyle: "solid",
        outlineWidth: "2px",
      });
      expect(closed.foldStart + closed.foldWidth).toBeLessThan(closed.wordStart);

      await page.keyboard.press("Space");
      await expect(fold).toBeFocused();
      await expect(fold).toHaveAccessibleName(`Fold ${id}`);
      await expect(fold).toHaveAttribute("aria-expanded", "true");
      await expect(presses).toHaveText("Fold presses: 1");
      await expect(body).toBeVisible();
      expect(await geometry()).toEqual(closed);

      await page.keyboard.press("Enter");
      await expect(fold).toBeFocused();
      await expect(fold).toHaveAccessibleName(`Unfold ${id}`);
      await expect(fold).toHaveAttribute("aria-expanded", "false");
      await expect(presses).toHaveText("Fold presses: 2");
      await expect(body).toBeHidden();
      expect(await geometry()).toEqual(closed);
      await page.keyboard.press("Tab");
      await expect(title).toBeFocused();
      await info.attach(`${id}-${width}-geometry`, {
        body: JSON.stringify(closed),
        contentType: "application/json",
      });
    }
  });
}

async function foldPaint(page: Page, id: string) {
  const host = page.getByTestId(`fold-${id}`);
  const fold = part(host, "mark").getByRole("button");
  const before = host.getByRole("button", { name: `Before ${id}`, exact: true });
  await fold.evaluate((node) => node.scrollIntoView({ block: "center" }));
  await page.mouse.move(0, 0);
  const { x, y, width, height } = await box(fold);
  const center = { x: x + width / 2, y: y + height / 2 };
  const words = (await box(part(host, "words"))).x;
  const left = Math.floor(center.x - 17);
  // Keep neighbouring blocks out of the comparison; the fold target is 24 px tall.
  const clip = {
    x: left,
    y: Math.floor(y),
    width: Math.ceil(words + 6) - left,
    height: 24,
  };
  const screenshot = () => page.screenshot({ animations: "disabled", clip, scale: "css" });
  await expect(fold).toHaveAttribute("aria-expanded", "false");
  const closed = await screenshot();
  await fold.focus();
  await page.keyboard.press("Space");
  await expect(fold).toHaveAttribute("aria-expanded", "true");
  await before.evaluate((node) => {
    (node as HTMLElement).focus({ preventScroll: true });
    (node as HTMLElement).blur();
  });
  expect(await box(fold)).toEqual({ x, y, width, height });
  const open = await screenshot();
  return page.evaluate(
    async ({ captures, center, clip, words }) => {
      const canvas = document.createElement("canvas");
      canvas.width = clip.width;
      canvas.height = clip.height;
      const context = canvas.getContext("2d");
      if (context === null) throw new Error("Cannot read fold screenshots");
      const [closed, open] = await Promise.all(
        captures.map(async (png) => {
          const image = new Image();
          image.src = `data:image/png;base64,${png}`;
          await image.decode();
          if (image.width !== clip.width || image.height !== clip.height)
            throw new Error("Fold screenshot does not match its crop");
          context.clearRect(0, 0, clip.width, clip.height);
          context.drawImage(image, 0, 0);
          return context.getImageData(0, 0, clip.width, clip.height).data;
        })
      );
      if (closed === undefined || open === undefined) throw new Error("Missing fold screenshots");
      let changed = 0;
      let outsideGlyph = 0;
      let insideGlyph = 0;
      let intoWords = 0;
      let rightmost: number | null = null;
      for (let row = 0; row < clip.height; row++) {
        for (let column = 0; column < clip.width; column++) {
          const i = 4 * (row * clip.width + column);
          if (
            closed[i] === open[i] &&
            closed[i + 1] === open[i + 1] &&
            closed[i + 2] === open[i + 2]
          ) {
            continue;
          }
          const x = clip.x + column + 0.5;
          const y = clip.y + row + 0.5;
          changed++;
          const dx = x - center.x;
          const dy = y - center.y;
          if (Math.abs(dx) >= 8 || Math.abs(dy) >= 8) outsideGlyph++;
          // Leave one raster pixel at the edge of the circular silhouette for antialiasing.
          if (dx * dx + dy * dy < 7 * 7) insideGlyph++;
          if (x >= words) intoWords++;
          if (rightmost === null || x > rightmost) rightmost = x;
        }
      }
      return { changed, outsideGlyph, insideGlyph, intoWords, rightmost, center, words };
    },
    {
      captures: [closed.toString("base64"), open.toString("base64")],
      center,
      clip,
      words,
    }
  );
}

test("outline folded marks paint their cues outside the glyph without touching the words", async ({
  page,
}, info) => {
  test.setTimeout(60_000);
  for (const scheme of SCHEMES) {
    for (const width of WIDTHS) {
      await openRows(page, width, scheme);
      const bullet = await foldPaint(page, "bullet");
      expect.soft(bullet.changed, `${scheme}/${width}: positive bullet cue`).toBeGreaterThan(0);
      expect.soft(bullet.outsideGlyph, `${scheme}/${width}: 15 px bullet halo fits`).toBe(0);
      for (const [id] of TYPED_MARKS) {
        const typed = await foldPaint(page, id);
        const label = `${scheme}/${width}/${id}`;
        await info.attach(`fold-paint-${scheme}-${width}-${id}`, {
          body: JSON.stringify({ bullet, typed }),
          contentType: "application/json",
        });
        expect
          .soft(typed.outsideGlyph, `${label}: outside-glyph cue`)
          .toBeGreaterThanOrEqual(Math.ceil(bullet.changed / 2));
        expect.soft(typed.insideGlyph, `${label}: glyph paint unchanged`).toBe(0);
        expect.soft(typed.intoWords, `${label}: paint stops before words`).toBe(0);
        if (typed.rightmost !== null) {
          const edgeError = Math.abs(typed.rightmost - typed.center.x - 11.5);
          expect.soft(edgeError, `${label}: 4 px halo`).toBeLessThanOrEqual(1);
        }
      }
    }
  }
});

test("the row keeps its words and first action still when its status changes", async ({ page }) => {
  test.setTimeout(60_000);
  for (const scheme of SCHEMES) {
    for (const width of WIDTHS) {
      await openRows(page, width, scheme);
      const row = page.getByTestId("general-row");
      const words = part(row, "words");
      const action = row.getByRole("button", { name: "Edit requirement" });
      const edits = page.getByTestId("general-action-result");
      await expect(edits, `${scheme}/${width}: initial edit count`).toHaveText("Edits: 0");
      const titleAt = await box(words);
      const actionAt = await box(action);
      const changes = [
        ["Pending", "Pending"],
        ["Saving", "Saving…"],
        ["Saved", "Saved"],
        ["Failed", "Could not save."],
        ["Conflict", "Changed elsewhere"],
        ["Proposed", "Proposed"],
        ["Settled", "Settled"],
        ["Overtaken", "Overtaken"],
      ] as const;
      for (const [control, label] of changes) {
        await page.getByRole("button", { name: `Show ${control}`, exact: true }).click();
        await expect(part(row, "status"), `${scheme}/${width}/${label}`).toHaveText(label);
        for (const [element, before] of [
          [words, titleAt],
          [action, actionAt],
        ] as const) {
          const after = await box(element);
          for (const axis of ["x", "y", "width", "height"] as const) {
            expect(
              Math.abs(after[axis] - before[axis]),
              `${scheme}/${width}/${label}: ${element} ${axis}`
            ).toBeLessThanOrEqual(1);
          }
        }
      }
      await action.focus();
      await page.keyboard.press("Enter");
      await expect(edits, `${scheme}/${width}: one Enter`).toHaveText("Edits: 1");
    }
  }
});

test("the status form draws the rings set for every status", async ({ page }) => {
  const paths = [
    ["Triage", 'circle[r="1.75"]', 2],
    ["Icebox", 'path[d="M5 8h6"]', 2],
    ["Backlog", 'circle[stroke-dasharray="2.45 1.83"]', 1],
    ["Todo", 'circle[r="6.25"]', 1],
    ["In progress", 'path[d="M8 8V4.25A3.75 3.75 0 0 1 11.75 8Z"]', 2],
    ["Testing", 'path[d="M8 8V4.25A3.75 3.75 0 0 1 8 11.75Z"]', 2],
    ["Needs review", 'path[d="M8 8V4.25A3.75 3.75 0 1 1 4.25 8Z"]', 2],
    ["Retro", 'circle[r="3.75"]', 2],
    ["Done", 'path[d="M4.9 8.2l2.1 2.1 4.1-4.6"]', 2],
  ] as const;
  for (const scheme of SCHEMES) {
    await openRows(page, 1440, scheme);
    const forms = page.getByTestId("status-forms");
    await expect(forms.getByRole("img")).toHaveCount(paths.length);
    for (const [name, shape, count] of paths) {
      const mark = forms.getByRole("img", { name, exact: true });
      expect(await box(mark)).toMatchObject({ width: 16, height: 16 });
      await expect(mark.locator("circle, path"), name).toHaveCount(count);
      await expect(mark.locator(shape), name).toHaveCount(1);
      await expect(mark).toHaveText("");
    }
  }
});

test("issue rings use the reviewed palette and a 3:1 in-progress outline", async ({
  page,
}, info) => {
  // PR #10136: status-glyph.ts role mapping and both built-theme fixtures at ac10e59b.
  const colors = {
    idle: ["#6b7280", "#99a1af"],
    active: ["#a16207", "#ffb900"],
    done: ["#15803d", "#05df72"],
  } as const;
  for (const scheme of SCHEMES) {
    await openRows(page, 1440, scheme);
    const forms = page.getByTestId("status-forms");
    const index = scheme === "light" ? 0 : 1;
    for (const [name, family] of [
      ["Triage", "idle"],
      ["Icebox", "idle"],
      ["Backlog", "idle"],
      ["Todo", "idle"],
      ["In progress", "active"],
      ["Testing", "active"],
      ["Needs review", "active"],
      ["Retro", "active"],
      ["Done", "done"],
    ] as const) {
      const ring = forms.getByRole("img", { name, exact: true }).locator("circle").first();
      await expect(ring).toBeVisible();
      const witness = await paintWitness(
        ring,
        family === "done" ? "fill" : "stroke",
        colors[family][index]
      );
      expect.soft(witness.ink, `${scheme} ${name} ring paint`).toEqual(witness.expectedInk);
      if (name === "In progress") {
        await info.attach(`in-progress-${scheme}`, {
          body: JSON.stringify(witness),
          contentType: "application/json",
        });
        expect
          .soft(witness.contrast, `${scheme} in-progress boundary contrast`)
          .toBeGreaterThanOrEqual(3);
      }
    }
    const check = forms.getByRole("img", { name: "Done", exact: true }).locator("path");
    const witness = await paintWitness(check, "stroke", scheme === "light" ? "#fff" : "#020618");
    expect.soft(witness.ink, `${scheme} Done check paint`).toEqual(witness.expectedInk);
  }
});

test("the copy action copies and says Copied in place", async ({ browserName, page }) => {
  // WebKit guards clipboard reads behind its native paste prompt. Observe its real write's
  // resolved promise, without replacing the write; Chromium also reads the actual clipboard.
  await page.addInitScript(() => {
    const clipboard = navigator.clipboard;
    const write = clipboard.writeText.bind(clipboard);
    clipboard.writeText = async (text) => {
      await write(text);
      document.documentElement.setAttribute("data-copied-text", text);
    };
  });
  if (browserName === "chromium") {
    await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  }
  await openRows(page, 390);
  const row = page.getByTestId("general-row");
  const copy = row.getByRole("button", { name: "Copy reference" });
  const before = await box(copy);
  await copy.click();
  await expect(row.getByText("Copied", { exact: true })).toBeVisible();
  await expect(page.locator("html")).toHaveAttribute("data-copied-text", COPY_TEXT);
  if (browserName === "chromium")
    expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(COPY_TEXT);
  expect(await box(copy)).toEqual(before);
  await expect(copy).toHaveAccessibleName("Copy reference");
});

async function readLine(row: Locator, line: string, order: readonly string[]) {
  const lineBox = await box(part(row, line));
  let last = Number.NEGATIVE_INFINITY;
  for (const place of order) {
    const value = await box(part(row, place));
    expect(value.x, `${line}: ${place} is in reading order`).toBeGreaterThan(last);
    const center = value.y + value.height / 2;
    expect(center, `${line}: ${place} is on its line`).toBeGreaterThan(lineBox.y);
    expect(center, `${line}: ${place} is on its line`).toBeLessThan(lineBox.y + lineBox.height);
    last = value.x;
  }
}

test("compact Row keeps each named place on its approved line at the split", async ({
  page,
}, info) => {
  for (const scheme of SCHEMES) {
    for (const width of [1440, 1024, 1023, 390]) {
      await openRows(page, width, scheme);
      const first = page.getByTestId("compact-issue");
      const second = page.getByTestId("compact-no-issue");
      const documentRow = page.getByTestId("compact-document");
      const list = page.getByTestId("compact-list");
      await list.scrollIntoViewIfNeeded();
      const firstBox = await box(first);
      const secondBox = await box(second);
      expect(firstBox.height, `${scheme}/${width}: compact rhythm`).toBe(56);
      expect(secondBox.y - firstBox.y, `${scheme}/${width}: no gap`).toBe(56);
      expect(secondBox.height).toBe(56);
      if (width >= 1024) {
        await readLine(first, "line-one", [
          "unread",
          "issue-status",
          "key",
          "title",
          "priority",
          "urgency",
        ]);
        await expect(part(first, "avatar")).toBeVisible();
        expect((await box(part(first, "avatar"))).width).toBe(36);
        expect((await box(part(first, "kind-badge"))).width).toBe(20);
        await expect(part(first, "title")).toHaveCSS("font-weight", "500");
      } else {
        await readLine(first, "line-one", [
          "selection",
          "writer",
          "issue-status",
          "key",
          "priority",
          "urgency",
        ]);
        await expect(part(first, "title")).toBeHidden();
        await expect(part(first, "avatar")).toBeHidden();
        await expect(part(first, "writer")).toHaveText(WRITER);
        await expect(part(first, "writer").getByText(WRITER, { exact: true })).toHaveCSS(
          "text-overflow",
          "ellipsis"
        );
      }
      await readLine(first, "line-two", ["approval", "preview", "age"]);
      if (width === 390) {
        expect((await box(list)).width).toBe(350);
        expect((await box(part(first, "line-two"))).x).toBe(firstBox.x);
        expect((await box(part(first, "approval"))).x - firstBox.x).toBe(24);
      }
      await expect(first.getByRole("link", { name: "INFRA-123456", exact: true })).toBeVisible();
      await expect(first.getByRole("img", { name: "Testing", exact: true })).toBeVisible();
      await expect(first.getByText("P1", { exact: true })).toBeVisible();
      await expect(first.getByText("Blocking", { exact: true })).toBeVisible();
      await expect(
        first.getByText("Verification · Awaiting approval", { exact: true })
      ).toBeVisible();
      await expect(first.getByRole("link", { name: "original note" })).toBeVisible();
      await expect(part(first, "age").locator("time")).toHaveAccessibleDescription(
        "21 December 2026, 10:00 UTC"
      );
      await expect(part(second, "issue-status")).toHaveCount(0);
      await expect(part(second, "key")).toHaveCount(0);
      await expect(part(second, "approval")).toHaveCount(0);
      await expect(part(second, "priority")).toBeEmpty();
      await expect(documentRow.getByRole("link", { name: "CORE · Runbook" })).toBeVisible();
      await expect(part(documentRow, "issue-status")).toHaveCount(0);
      await expect(part(documentRow, "approval")).toHaveCount(0);
      await expect(part(documentRow, "urgency")).toHaveText("Low");
      expect((await box(part(first, "priority"))).width).toBe(36);
      expect((await box(part(first, "urgency"))).width).toBe(56);
      expect((await box(part(second, "urgency"))).x).toBeCloseTo(
        (await box(part(first, "urgency"))).x,
        0
      );
      if (width === 1440) {
        const roles = await expectedRoles(page, scheme);
        for (const [id, words, role] of [
          ["issue", "Verification · Awaiting approval", "text"],
          ["approved", "Approved v3", "success"],
          ["changed", "Approved v2", "success"],
          ["changed", "· changed since", "text-muted"],
          ["refused", "Changes requested", "text"],
          ["not-requested", "Not requested", "text-muted"],
        ] as const) {
          const wordsBox = part(page.getByTestId(`compact-${id}`), "approval").getByText(words, {
            exact: true,
          });
          expect(await wordsBox.evaluate((node) => getComputedStyle(node).color)).toBe(roles[role]);
        }
      }
      await list.screenshot({ path: info.outputPath(`compact-${scheme}-${width}.png`) });
      if (width === 1440 && scheme === "light") {
        const time = part(first, "age").locator("time");
        await time.hover();
        await expect(page.getByRole("tooltip")).toHaveText("21 December 2026, 10:00 UTC");
        await page.keyboard.press("Escape");
        await expect(page.getByRole("tooltip")).toHaveCount(0);
      }
    }
  }
});

async function setListWidth(list: Locator, width: number) {
  await list.evaluate((element, width) => {
    element.style.inlineSize = `${width}px`;
  }, width);
  expect((await box(list)).width).toBe(width);
}

for (const coarse of [false, true]) {
  test.describe(`${coarse ? "coarse" : "fine"} pointer`, () => {
    test.use({ hasTouch: coarse });
    test("the compact title and preview give way only below 40 px", async ({ page }, info) => {
      await openRows(page, 1440);
      const list = page.getByTestId("compact-list");
      const row = page.getByTestId("compact-issue");
      expect(await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches)).toBe(coarse);
      await setListWidth(list, 440);
      for (const [name, full] of [
        ["title", TITLE],
        ["preview", PREVIEW],
      ] as const) {
        const place = part(row, name);
        const words = place.locator("[data-row-clip-words]");
        await expect(place).toHaveAttribute("title", full);
        const original = await box(place);
        const limit = Math.ceil(440 - original.width + 40);
        const widths = [...new Set([320, ...(coarse ? [352, 353] : [328, 329]), limit - 1, limit])];
        for (const width of widths) {
          await setListWidth(list, width);
          const remaining = await place.evaluate((node) => node.getBoundingClientRect().width);
          const diagnostic = `${name}: ${coarse ? "coarse" : "fine"}, list ${width}px, place ${remaining}px`;
          if (remaining < 40) await expect(words, diagnostic).toBeHidden();
          else {
            await expect(words, diagnostic).toBeVisible();
            expect(
              await words.evaluate((node) => getComputedStyle(node).textOverflow),
              diagnostic
            ).toBe("ellipsis");
          }
          await expect(row.getByRole("link", { name: "INFRA-123456" })).toBeVisible();
          await expect(row.getByText("P1", { exact: true })).toBeVisible();
          await expect(row.getByText("Blocking", { exact: true })).toBeVisible();
          await expect(part(row, "approval")).toHaveText("Verification · Awaiting approval");
          await expect(part(row, "age")).toHaveText("8m");
          await info.attach(`${name}-${width}`, { body: diagnostic, contentType: "text/plain" });
        }
      }
    });

    test("the host keeps focus, marking and navigation apart", async ({ page }) => {
      await openRows(page, 1440);
      const first = page.getByTestId("compact-issue");
      const second = page.getByTestId("compact-no-issue");
      const firstMark = first.getByRole("checkbox", { name: "Mark INFRA-123456" });
      const secondMark = second.getByRole("checkbox", { name: "Mark standalone message" });
      const selection = part(first, "selection");
      const host = page.getByTestId("compact-host-result");
      await expect(selection).toHaveCSS("opacity", coarse ? "1" : "0");
      await first.scrollIntoViewIfNeeded();
      if (coarse) {
        await expect(part(first, "avatar")).toBeVisible();
        const mark = await box(firstMark);
        await page.touchscreen.tap(mark.x + mark.width / 2, mark.y - 10);
      } else {
        await part(first, "age").hover();
        await expect(selection).toHaveCSS("opacity", "1");
        await expect(part(first, "avatar")).toBeHidden();
        await page.mouse.move(0, 0);
        await first.focus();
        await expect(selection).toHaveCSS("opacity", "1");
        await page.keyboard.press("Tab");
        await expect(firstMark).toBeFocused();
        await page.keyboard.press("Space");
      }
      await expect(firstMark).toBeChecked();
      await expect(secondMark).not.toBeChecked();
      await expect(part(second, "selection")).toHaveCSS("opacity", "1");
      await expect(host).toHaveText("Opened: none. Linked: none. Marked: 1.");
      await first.focus();
      await page.keyboard.press("j");
      await expect(second).toBeFocused();
      await page.keyboard.press("k");
      await expect(first).toBeFocused();
      await part(second, "age").click();
      await expect(second).toHaveAttribute("aria-current", "true");
      await first.getByRole("link", { name: "INFRA-123456" }).click();
      await expect(host).toHaveText("Opened: standalone. Linked: #issue-link. Marked: 1.");
      await expect(second).toHaveAttribute("aria-current", "true");

      await openRows(page, 390);
      await expect(host).toHaveText("Opened: none. Linked: none. Marked: 0.");
      await expect(selection).toHaveCSS("opacity", "1");
      if (coarse) {
        // Tap the checkbox's extension, outside its 16 px face.
        const mark = await box(firstMark);
        await page.touchscreen.tap(mark.x + mark.width + 4, mark.y + mark.height / 2);
      } else {
        await first.focus();
        await page.keyboard.press("Tab");
        await expect(firstMark).toBeFocused();
        await page.keyboard.press("Space");
      }
      await expect(firstMark).toBeChecked();
      await expect(host).toHaveText("Opened: none. Linked: none. Marked: 1.");
      if (coarse) {
        await first.getByRole("link", { name: "INFRA-123456" }).tap();
        await expect(first).toHaveAttribute("aria-current", "true");
        await expect(host).toHaveText("Opened: issue. Linked: none. Marked: 1.");
      }
    });
  });
}
