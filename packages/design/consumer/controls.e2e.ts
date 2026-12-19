import AxeBuilder from "@axe-core/playwright";
import { expect, type Locator, type Page, test } from "@playwright/test";

// The package's controls on the consumer page (pages/controls.tsx): their size, corner and focus
// ring, the coarse pointer's targets, how a choice changes, a refused button, the tooltip and its
// boundary, axe, focus under forced colours, and each control's size and place in its row at the
// widths the design audits read.

type Scheme = "light" | "dark";

const ACCENT: Readonly<Record<Scheme, string>> = {
  light: "rgb(29, 78, 216)",
  dark: "rgb(81, 162, 255)",
};

/** The rows of controls, whose faces the control size holds. */
const CONTROL_ROWS = [
  "actions",
  "held",
  "icons",
  "choices",
  "radios",
  "tooltips-on",
  "tooltips-off",
] as const;
/** Every row of the page: the control rows and the labels, which hold no control. */
const ROWS = [...CONTROL_ROWS, "labels"] as const;

/** The face's height at a viewport width: 28 px from 768 px up, 36 px below. */
const faceAt = (width: number) => (width >= 768 ? 28 : 36);

async function open(page: Page, width: number, scheme: Scheme = "light"): Promise<void> {
  await page.emulateMedia({ colorScheme: scheme });
  await page.setViewportSize({ width, height: 900 });
  await page.goto("/#controls");
  await expect(page.getByRole("heading", { level: 1, name: "Controls" })).toBeVisible();
}

/** An item of a row: its name, its box, its gap to the item before it and its vertical centre
 *  against the row's. */
interface Item {
  readonly name: string;
  readonly width: number;
  readonly height: number;
  readonly gap: number;
  readonly center: number;
  readonly right: number;
}

/** Each row's items, in their order; null for a row the page does not draw. */
function rowItems(page: Page, rows: readonly string[]): Promise<Record<string, Item[] | null>> {
  return page.evaluate((names) => {
    const nameOf = (element: Element) =>
      element.getAttribute("aria-label") ??
      element.querySelector("[aria-label]")?.getAttribute("aria-label") ??
      (element.textContent ?? "").trim();
    return Object.fromEntries(
      names.map((row) => {
        const frame = document.querySelector(`[data-row="${row}"]`);
        if (frame === null) return [row, null];
        const box = frame.getBoundingClientRect();
        let previous: DOMRect | undefined;
        const items = [...frame.children]
          .filter(
            (child) =>
              getComputedStyle(child).position !== "absolute" &&
              child.getBoundingClientRect().width > 1
          )
          .map((child) => {
            const own = child.getBoundingClientRect();
            const gap = previous === undefined ? own.left - box.left : own.left - previous.right;
            previous = own;
            return {
              name: nameOf(child),
              width: own.width,
              height: own.height,
              gap,
              center: own.top + own.height / 2 - (box.top + box.height / 2),
              right: own.right,
            };
          });
        return [row, items];
      })
    );
  }, rows);
}

/** The text fields of the page, by their label, with each one's height and corner. */
function fields(page: Page) {
  return page.evaluate(() =>
    [
      ...document.querySelectorAll<HTMLInputElement | HTMLTextAreaElement>(
        "main input, main textarea"
      ),
    ]
      .filter((field) => !field.hidden && !["checkbox", "radio", "hidden"].includes(field.type))
      .map((field) => ({
        name: field.labels?.[0]?.textContent ?? "",
        textarea: field instanceof HTMLTextAreaElement,
        height: field.getBoundingClientRect().height,
        radius: getComputedStyle(field).borderTopLeftRadius,
      }))
  );
}

interface Ring {
  readonly name: string;
  readonly visible: boolean;
  readonly style: string;
  readonly width: string;
  readonly offset: string;
  readonly color: string;
}

/** Each control of the page's main region that Tab reaches, in order, with the outline it draws
 *  while it holds the focus. */
async function tabRings(page: Page): Promise<Ring[]> {
  const rings: Ring[] = [];
  let entered = false;
  for (let press = 0; press < 120; press += 1) {
    await page.keyboard.press("Tab");
    const ring = await page.evaluate(() => {
      const element = document.activeElement;
      if (element === null || element.closest("main") === null) return null;
      const style = getComputedStyle(element);
      const labels = (element as HTMLInputElement).labels;
      return {
        name:
          element.getAttribute("aria-label") ??
          labels?.[0]?.textContent ??
          (element.textContent ?? "").trim(),
        visible: element.matches(":focus-visible"),
        style: style.outlineStyle,
        width: style.outlineWidth,
        offset: style.outlineOffset,
        color: style.outlineColor,
      };
    });
    if (ring === null) {
      if (entered) break;
      continue;
    }
    entered = true;
    rings.push(ring);
  }
  return rings;
}

/** Puts the focus on `control` with the keyboard: from the control before it, by Tab. */
async function focusByKeyboard(page: Page, control: Locator): Promise<void> {
  await control.focus();
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.press("Tab");
  await expect(control).toBeFocused();
}

const escaped = (text: string) => text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");

/** The controls row 8 reads, each by the name Tab finds it under. */
const FOCUSABLE = [
  "Accept",
  "Edit",
  "Reject",
  "More",
  "Title",
  "Key",
  "Summary",
  "Notify",
  "Live",
  "Low",
  "Details",
  "Assign",
];

for (const width of [1440, 390]) {
  test(`each control draws its size, corner and focus ring at ${width} px`, async ({ page }) => {
    await open(page, width);
    const face = faceAt(width);
    const rows = await rowItems(page, CONTROL_ROWS);
    expect(
      Object.entries(rows).filter(([, items]) => items === null || items.length === 0)
    ).toEqual([]);
    const wrongFaces = Object.entries(rows).flatMap(([row, items]) =>
      (items ?? [])
        .filter(({ height }) => height !== face)
        .map(({ name, height }) => `${row} ${name}: ${height}`)
    );
    const fieldsDrawn = await fields(page);
    expect(fieldsDrawn.length).toBe(3);
    wrongFaces.push(
      ...fieldsDrawn
        .filter(({ textarea, height }) => !textarea && height !== face)
        .map(({ name, height }) => `field ${name}: ${height}`)
    );
    expect(wrongFaces).toEqual([]);

    const corners = await page.evaluate(() =>
      [...document.querySelectorAll("main [data-row] > button")].map((button) => ({
        name: button.getAttribute("aria-label") ?? (button.textContent ?? "").trim(),
        radius: getComputedStyle(button).borderTopLeftRadius,
      }))
    );
    expect(corners.length).toBeGreaterThan(10);
    expect(
      [...corners, ...fieldsDrawn].filter(({ radius }) => radius !== "6px").map(({ name }) => name)
    ).toEqual([]);
    const mark = page.getByRole("checkbox", { name: "Notify" });
    expect(await mark.evaluate((node) => getComputedStyle(node).borderTopLeftRadius)).toBe("2px");

    const rings = await tabRings(page);
    expect(FOCUSABLE.filter((name) => !rings.some((ring) => ring.name === name))).toEqual([]);
    expect(
      rings
        .filter(
          (ring) =>
            !ring.visible ||
            ring.style !== "solid" ||
            ring.width !== "2px" ||
            ring.offset !== "2px" ||
            ring.color !== ACCENT.light
        )
        .map((ring) => `${ring.name}: ${ring.style} ${ring.width} ${ring.offset} ${ring.color}`)
    ).toEqual([]);
  });
}

test.describe("with a touch screen beside the fine pointer", () => {
  test.use({ hasTouch: true });

  test("fine pointer with touch keeps 28 px faces and 44 px targets", async ({ page }) => {
    await open(page, 1440);
    const media = await page.evaluate(() => ({
      anyCoarse: matchMedia("(any-pointer: coarse)").matches,
      fine: matchMedia("(pointer: fine)").matches,
    }));
    test.info().annotations.push({ type: "media", description: JSON.stringify(media) });
    expect(media.anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
    const targets = await page.evaluate((rows) => {
      const read = (face: Element, holder: Element) => {
        holder.scrollIntoView({ block: "center" });
        const box = face.getBoundingClientRect();
        const own = holder.getBoundingClientRect();
        const before = getComputedStyle(holder, "::before");
        let [left, top, right, bottom] = [box.left, box.top, box.right, box.bottom];
        if (before.position === "absolute") {
          const width = Number.parseFloat(before.width);
          const height = Number.parseFloat(before.height);
          const x = own.left + own.width / 2;
          const y = own.top + own.height / 2;
          left = Math.min(left, x - width / 2);
          right = Math.max(right, x + width / 2);
          top = Math.min(top, y - height / 2);
          bottom = Math.max(bottom, y + height / 2);
        }
        const hit = document.elementFromPoint(box.left + box.width / 2, top + 1);
        return {
          name: face.getAttribute("aria-label") ?? (face.textContent ?? "").trim(),
          face: box.height,
          left: left + window.scrollX,
          top: top + window.scrollY,
          right: right + window.scrollX,
          bottom: bottom + window.scrollY,
          hits: hit !== null && holder.contains(hit),
        };
      };
      const controls = rows.flatMap((row) =>
        [...(document.querySelector(`[data-row="${row}"]`)?.children ?? [])]
          .filter((child) => getComputedStyle(child).position !== "absolute")
          .map((child) => read(child, child))
      );
      const inputs = [...document.querySelectorAll<HTMLInputElement>("main input")]
        .filter((input) => !input.hidden && !["checkbox", "radio", "hidden"].includes(input.type))
        .map((input) => ({
          ...read(input, input.parentElement ?? input),
          name: input.labels?.[0]?.textContent ?? "",
        }));
      return [...controls, ...inputs];
    }, CONTROL_ROWS);
    expect(targets.length).toBeGreaterThan(20);
    expect(
      targets.filter(({ face }) => face !== 28).map(({ name, face }) => `${name}: ${face}`)
    ).toEqual([]);
    expect(
      targets
        .filter(({ left, top, right, bottom }) => right - left < 44 || bottom - top < 44)
        .map(({ name, left, top, right, bottom }) => `${name}: ${right - left} × ${bottom - top}`)
    ).toEqual([]);
    expect(targets.filter(({ hits }) => !hits).map(({ name }) => name)).toEqual([]);
    const overlaps: string[] = [];
    for (const [index, one] of targets.entries()) {
      for (const other of targets.slice(index + 1)) {
        const across = Math.min(one.right, other.right) - Math.max(one.left, other.left);
        const down = Math.min(one.bottom, other.bottom) - Math.max(one.top, other.top);
        if (across > 0.5 && down > 0.5) overlaps.push(`${one.name} and ${other.name}`);
      }
    }
    expect(overlaps).toEqual([]);
  });
});

test("a checkbox, radio and switch change by keyboard and pointer", async ({ page }) => {
  await open(page, 1440);
  for (const [role, name] of [
    ["checkbox", "Notify"],
    ["switch", "Live"],
  ] as const) {
    const control = page.getByRole(role, { name });
    await expect(control).toHaveAttribute("aria-checked", "false");
    await control.click();
    await expect(control).toHaveAttribute("aria-checked", "true");
    await page
      .locator("main label")
      .filter({ hasText: name })
      .click({ position: { x: 40, y: 8 } });
    await expect(control).toHaveAttribute("aria-checked", "false");
    await control.focus();
    await page.keyboard.press("Space");
    await expect(control).toHaveAttribute("aria-checked", "true");
  }
  const low = page.getByRole("radio", { name: "Low" });
  const high = page.getByRole("radio", { name: "High" });
  await expect(low).toHaveAttribute("aria-checked", "true");
  await page
    .locator("main label")
    .filter({ hasText: "High" })
    .click({ position: { x: 40, y: 8 } });
  await expect(high).toHaveAttribute("aria-checked", "true");
  await low.click();
  await expect(low).toHaveAttribute("aria-checked", "true");
  await low.focus();
  await page.keyboard.press("ArrowRight");
  await expect(high).toHaveAttribute("aria-checked", "true");
  await expect(high).toBeFocused();
});

test("a refused button keeps its label and focus", async ({ page }) => {
  await open(page, 1440);
  const presses = page.getByRole("status");
  await page.getByRole("button", { name: "Accept" }).click();
  await expect(presses).toHaveText("Presses: 1");
  for (const [name, state] of [
    ["Merge", "aria-disabled"],
    ["Save", "aria-busy"],
  ] as const) {
    const button = page.getByRole("button", { name, exact: true });
    await expect(button).toHaveAttribute(state, "true");
    await button.click({ force: true });
    await button.focus();
    await page.keyboard.press("Enter");
    await page.keyboard.press("Space");
    await expect(button).toBeFocused();
    await expect(button).toHaveText(name);
    await expect(presses).toHaveText("Presses: 1");
  }
  await expect(page.getByRole("button", { name: "Merge" })).toHaveAccessibleDescription(
    "Checks have not passed"
  );
});

test("the tooltip has its role and description link on hover and on keyboard focus", async ({
  page,
}) => {
  await open(page, 1440);
  const area = page.locator('[data-row="tooltips-on"]');
  for (const [name, label, shortcut] of [
    ["Order", "Order by priority", undefined],
    ["Assign", "Assign", "A"],
  ] as const) {
    const trigger = area.getByRole("button", { name, exact: true });
    const tooltip = page.getByRole("tooltip");
    for (const opening of ["hover", "keyboard focus"] as const) {
      if (opening === "hover") await trigger.hover();
      else await focusByKeyboard(page, trigger);
      await expect(tooltip, `${name} on ${opening}`).toBeVisible();
      await expect(tooltip).toContainText(label);
      if (shortcut !== undefined) await expect(tooltip.locator("kbd")).toHaveText(shortcut);
      const id = (await tooltip.getAttribute("id")) ?? "";
      expect(id).not.toBe("");
      await expect(trigger).toHaveAttribute(
        "aria-describedby",
        new RegExp(`(^|\\s)${escaped(id)}(\\s|$)`)
      );
      await page.mouse.move(0, 0);
      await page.locator("h1").click();
      await expect(tooltip).toHaveCount(0);
    }
  }
});

test("inside TooltipsOff no tooltip opens and the trigger keeps its accessible name", async ({
  page,
}) => {
  await open(page, 1440);
  const area = page.locator('[data-row="tooltips-off"]');
  for (const name of ["Assign", "Order by priority"]) {
    const trigger = area.getByRole("button", { name, exact: true });
    await expect(trigger, `a trigger named ${name}`).toHaveCount(1);
    await trigger.hover();
    await page.waitForTimeout(800);
    await expect(page.getByRole("tooltip"), `${name} on hover`).toHaveCount(0);
    await focusByKeyboard(page, trigger);
    await page.waitForTimeout(800);
    await expect(page.getByRole("tooltip"), `${name} on keyboard focus`).toHaveCount(0);
  }
});

for (const scheme of ["light", "dark"] as const) {
  test(`no serious or critical axe finding in ${scheme}`, async ({ page }) => {
    await open(page, 1440, scheme);
    const { violations } = await new AxeBuilder({ page }).analyze();
    expect(
      violations
        .filter(({ impact }) => impact === "serious" || impact === "critical")
        .map(({ id, nodes }) => `${id}: ${nodes.map(({ target }) => target.join(" ")).join(", ")}`)
    ).toEqual([]);
  });
}

test("focus stays visible under forced colours", async ({ page }) => {
  await open(page, 1440);
  await page.emulateMedia({ colorScheme: "light", forcedColors: "active" });
  const forced = await page.evaluate(() => matchMedia("(forced-colors: active)").matches);
  expect(forced, "UNKNOWN: (forced-colors: active) does not match").toBe(true);
  const rings = await tabRings(page);
  expect(FOCUSABLE.filter((name) => !rings.some((ring) => ring.name === name))).toEqual([]);
  expect(
    rings
      .filter((ring) => ring.style === "none" || Number.parseFloat(ring.width) < 2)
      .map((ring) => `${ring.name}: ${ring.style} ${ring.width}`)
  ).toEqual([]);
});

test("each control keeps its size and its place in its row at 1440, 1024 and 390 px", async ({
  page,
}) => {
  const readings: { width: number; rows: Record<string, Item[] | null> }[] = [];
  for (const width of [1440, 1024, 390]) {
    await open(page, width);
    readings.push({ width, rows: await rowItems(page, ROWS) });
  }
  const [wide] = readings;
  if (wide === undefined) throw new Error("no reading");
  const moved: string[] = [];
  for (const row of ROWS) {
    const base = wide.rows[row];
    if (base === null || base === undefined || base.length === 0) {
      moved.push(`${row}: not drawn`);
      continue;
    }
    for (const { width, rows } of readings) {
      const items = rows[row] ?? [];
      const names = items.map(({ name }) => name);
      if (names.join("|") !== base.map(({ name }) => name).join("|")) {
        moved.push(`${row} at ${width}: order ${names.join(", ")}`);
        continue;
      }
      const control = (CONTROL_ROWS as readonly string[]).includes(row);
      for (const [index, item] of items.entries()) {
        const first = base[index];
        if (first === undefined) continue;
        const square = first.width === first.height;
        const face = faceAt(width);
        const wantWidth = control && square ? face : first.width;
        const wantHeight = control ? face : first.height;
        const wantGap = index === 0 ? 0 : (base[index]?.gap ?? 0);
        if (Math.abs(item.width - wantWidth) > 0.5 || Math.abs(item.height - wantHeight) > 0.5) {
          moved.push(`${row} ${item.name} at ${width}: ${item.width} × ${item.height}`);
        }
        if (Math.abs(item.gap - wantGap) > 0.5) {
          moved.push(`${row} ${item.name} at ${width}: ${item.gap} px from the item before`);
        }
        if (Math.abs(item.center) > 0.5) {
          moved.push(`${row} ${item.name} at ${width}: off the row's line by ${item.center} px`);
        }
        if (item.right > width) {
          moved.push(`${row} ${item.name} at ${width}: past the page's right edge`);
        }
      }
    }
  }
  expect(moved).toEqual([]);
});
