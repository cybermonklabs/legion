import { expect, type Locator, type Page, test } from "@playwright/test";
import {
  expectedRoles,
  expectInsideTheWindow,
  openPage,
  pointers,
  SCHEMES,
  type Scheme,
  seriousAxeFindings,
  setRootFont,
  targetHeight,
} from "./rows";

const LABELS = [
  "Repository",
  "Components",
  "Messages go to",
  "All under it",
  "Pull requests",
  "Blocked by",
  "Opened by",
  "Collaborators",
  "Documents and files",
  "Collaborators",
  "Messages go to",
];

const FACE = { 1024: 28, 390: 36 } as const;

const fold = (page: Page, name: string) => page.getByRole("button", { name, exact: true });

async function open(page: Page, width: number, scheme: Scheme) {
  await openPage(page, { hash: "property-group", heading: "Property groups", scheme, width });
  await page.evaluate(() => document.fonts.ready.then(() => undefined));
}

async function openAll(page: Page, width: number, scheme: Scheme = "light") {
  await open(page, width, scheme);
  await fold(page, "Review").click();
  await expect(fold(page, "Review")).toHaveAttribute("aria-expanded", "true");
}

function readRows(page: Page) {
  return page.locator("main section > dl > div").evaluateAll((rows) =>
    rows.map((row) => {
      const label = row.querySelector(":scope > dt");
      const value = row.querySelector(":scope > dd");
      if (label === null || value === null) throw new Error("a Property row lacks its dt or dd");
      const dt = label.getBoundingClientRect();
      const dd = value.getBoundingClientRect();
      const words = getComputedStyle(label);
      const ink = getComputedStyle(value);
      return {
        group: row.closest("section")?.getAttribute("data-testid") ?? "",
        name: label.textContent ?? "",
        height: row.getBoundingClientRect().height,
        dt: { left: dt.left, right: dt.right, top: dt.top, bottom: dt.bottom, height: dt.height },
        dd: { left: dd.left, right: dd.right, top: dd.top, height: dd.height },
        label: { size: words.fontSize, line: words.lineHeight, colour: words.color },
        value: { size: ink.fontSize, line: ink.lineHeight, colour: ink.color },
        spill: value.scrollWidth - value.clientWidth,
      };
    })
  );
}

const wordsOf = (heading: Locator) =>
  heading.evaluate((node) => {
    const style = getComputedStyle(node);
    return { size: style.fontSize, weight: style.fontWeight, colour: style.color };
  });

for (const scheme of SCHEMES) {
  test(`the property group page has no serious or critical axe finding in ${scheme}`, async ({
    page,
  }) => {
    await openAll(page, 1440, scheme);
    expect(await seriousAxeFindings(page)).toEqual([]);
  });

  for (const width of [1024, 390] as const) {
    test(`at ${width} px in ${scheme} a row is at least ${FACE[width]} px high, with 12 px muted labels, 14 px values and 12 px semibold headings in the ink of the text`, async ({
      page,
    }) => {
      await openAll(page, width, scheme);
      expect((await pointers(page)).anyCoarse, "UNKNOWN: (any-pointer: coarse) matches").toBe(
        false
      );
      const roles = await expectedRoles(page, scheme);
      const rows = await readRows(page);
      expect(rows.map(({ name }) => name)).toEqual(LABELS);
      expect(
        rows
          .filter(({ height }) => height < FACE[width])
          .map(({ name, height }) => `${name} ${height}`)
      ).toEqual([]);
      expect(Math.min(...rows.map(({ height }) => height))).toBe(FACE[width]);
      for (const row of rows) {
        expect(row.label, row.name).toEqual({
          size: "12px",
          line: "16px",
          colour: roles["text-muted"],
        });
        expect(row.value, row.name).toEqual({ size: "14px", line: "20px", colour: roles["text"] });
      }
      const heading = { size: "12px", weight: "600", colour: roles["text"] };
      expect(await wordsOf(page.getByRole("heading", { name: "About" }))).toEqual(heading);
      expect(await wordsOf(fold(page, "Where it sits").getByText("Where it sits"))).toEqual(
        heading
      );
      for (const name of ["Where it sits", "Review"]) {
        expect((await fold(page, name).boundingBox())?.height, name).toBe(FACE[width]);
      }
    });
  }
}

for (const width of [1024, 390] as const) {
  test(`at ${width} px a value stands beside its label in a wide group and under it in a narrow one, and nothing runs off sideways`, async ({
    page,
  }) => {
    await openAll(page, width);
    const rows = await readRows(page);
    const narrow = rows.filter(({ group }) => group === "narrow-group");
    const wide = rows.filter(({ group }) => group !== "narrow-group");
    expect(narrow.length).toBe(2);
    expect(wide.length).toBe(9);
    for (const { dd, dt, name } of wide) {
      expect(dd.left - dt.right, `${name}: the gap beside its label`).toBe(8);
      expect(dd.top, `${name}: the value starts on the label's line`).toBeLessThan(dt.bottom);
    }
    for (const { dd, dt, name } of narrow) {
      expect(dd.left, `${name}: the value starts under its label`).toBe(dt.left);
      expect(dd.top - dt.bottom, `${name}: the gap under its label`).toBe(8);
    }
    expect(
      rows.filter(({ spill }) => spill > 0).map(({ name, spill }) => `${name} ${spill}`)
    ).toEqual([]);
    const route = rows.filter(({ name }) => name === "Messages go to");
    expect(route.map(({ dd }) => dd.height > 20)).toEqual([true, true]);
    const drawn = await page.evaluate(() => ({
      scroll: document.documentElement.scrollWidth,
      window: window.innerWidth,
      main: document.querySelector("main")?.getBoundingClientRect().right ?? 0,
      groups: [...document.querySelectorAll("main section")].map(
        (group) => group.getBoundingClientRect().right
      ),
    }));
    expect(drawn.scroll).toBeLessThanOrEqual(drawn.window);
    expect(drawn.groups.filter((right) => right > drawn.main)).toEqual([]);
  });
}

for (const font of [16, 32]) {
  test(`with a root font of ${font} px each label stays on one line beside its value`, async ({
    page,
  }) => {
    await openAll(page, 1440);
    await setRootFont(page, font);
    const rows = (await readRows(page)).filter(({ group }) => group !== "narrow-group");
    expect(new Set(rows.map(({ name }) => name))).toEqual(new Set(LABELS));
    for (const { dd, dt, name } of rows) {
      expect(dd.left, `${name}: the value stands beside its label`).toBeGreaterThan(dt.right);
      expect(dt.height, `${name}: the label is one line`).toBe(font);
    }
  });
}

for (const scheme of SCHEMES) {
  test(`the fold opens and closes by click, Enter and Space, with a visible focus ring, in ${scheme}`, async ({
    page,
  }) => {
    await open(page, 1024, scheme);
    const control = fold(page, "Review");
    const group = page.getByRole("region", { name: "Review" });
    const row = group.getByText("Pull requests", { exact: true });
    const list = group.locator(":scope > dl");
    const listId = await list.getAttribute("id");
    expect(listId).not.toBeNull();
    await expect(control).toHaveAttribute("aria-expanded", "false");
    await expect(row).toBeHidden();
    await control.click();
    await expect(control).toHaveAttribute("aria-expanded", "true");
    await expect(control).toHaveAttribute("aria-controls", listId ?? "");
    await expect(row).toBeVisible();
    await control.click();
    await expect(control).toHaveAttribute("aria-expanded", "false");
    await expect(row).toBeHidden();

    await page.getByRole("button", { name: "Envoy listener", exact: true }).focus();
    await page.keyboard.press("Tab");
    await expect(control).toBeFocused();
    const ring = await control.evaluate((node) => {
      const style = getComputedStyle(node);
      return {
        visible: node.matches(":focus-visible"),
        style: style.outlineStyle,
        width: style.outlineWidth,
        colour: style.outlineColor,
      };
    });
    expect(ring).toEqual({
      visible: true,
      style: "solid",
      width: "2px",
      colour: (await expectedRoles(page, scheme))["focus"],
    });
    await page.keyboard.press("Enter");
    await expect(control).toHaveAttribute("aria-expanded", "true");
    await expect(row).toBeVisible();
    await page.keyboard.press("Space");
    await expect(control).toHaveAttribute("aria-expanded", "false");
    await expect(row).toBeHidden();
    await page.keyboard.press("Space");
    await expect(control).toHaveAttribute("aria-expanded", "true");
    await page.keyboard.press("Enter");
    await expect(control).toHaveAttribute("aria-expanded", "false");
  });
}

test.describe("with a touch screen", () => {
  test.use({ hasTouch: true });

  for (const scheme of SCHEMES) {
    for (const width of [1024, 390] as const) {
      test(`at ${width} px in ${scheme} each row is at least 44 px high and a tap at the edge of the fold's 44 px press area folds it`, async ({
        page,
      }) => {
        await openAll(page, width, scheme);
        expect(
          (await pointers(page)).anyCoarse,
          "UNKNOWN: (any-pointer: coarse) does not match"
        ).toBe(true);
        const rows = await readRows(page);
        expect(rows.map(({ name }) => name)).toEqual(LABELS);
        expect(
          rows.filter(({ height }) => height < 44).map(({ name, height }) => `${name} ${height}`)
        ).toEqual([]);
        expect(Math.min(...rows.map(({ height }) => height))).toBe(44);
        const control = fold(page, "Review");
        for (const name of ["Where it sits", "Review"]) {
          expect((await fold(page, name).boundingBox())?.height, name).toBe(FACE[width]);
          expect(await targetHeight(fold(page, name)), name).toBeGreaterThanOrEqual(44);
        }
        await control.scrollIntoViewIfNeeded();
        const face = await control.boundingBox();
        if (face === null) throw new Error("the Review fold has no drawn box");
        const at = { x: face.x + face.width / 2, y: face.y + face.height / 2 - 21 };
        await expectInsideTheWindow(page, at, "the edge of the Review fold's press area");
        expect(at.y).toBeLessThan(face.y);
        await page.touchscreen.tap(at.x, at.y);
        await expect(control).toHaveAttribute("aria-expanded", "false");
        await expect(page.getByText("Pull requests", { exact: true })).toBeHidden();
      });
    }
  }
});
