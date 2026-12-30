import { expect, type Locator, type Page, test } from "@playwright/test";
import {
  CONTROL_ROWS,
  expectedRoles,
  measureTargets,
  openControls as open,
  openPage,
  pointers,
  SCHEMES,
  seriousAxeFindings,
  setRootFont,
  TARGET_AT_ROOT_FONT,
  targetHeight,
  targetsKeepOff,
} from "./rows";

const ROWS = [...CONTROL_ROWS, "labels"] as const;

const faceAt = (width: number) => (width >= 768 ? 28 : 36);

const LONG_NAME = "Nightly release pipeline on the shared build cluster";
const SHORT_NAME = "Laptop";
const WRAPPED_NAME = "observatory/telescope-dome-controller";

const textButtons = (page: Page) => page.getByRole("region", { name: "Text buttons" });

interface Item {
  readonly name: string;
  readonly height: number;
  readonly gap: number;
  readonly right: number;
  readonly frameRight: number;
}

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
            const control = child.matches("button, label")
              ? child
              : (child.querySelector("button") ?? child);
            const own = control.getBoundingClientRect();
            const gap = previous === undefined ? own.left - box.left : own.left - previous.right;
            previous = own;
            return {
              name: nameOf(control),
              height: own.height,
              gap,
              right: own.right,
              frameRight: box.right,
            };
          });
        return [row, items];
      })
    );
  }, rows);
}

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

async function focusByKeyboard(page: Page, control: Locator): Promise<void> {
  await control.focus();
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.press("Tab");
  await expect(control).toBeFocused();
}

const escaped = (text: string) => text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");

const FOCUSABLE = [
  "Accept",
  "Edit",
  "Reject",
  "More",
  "Approve",
  "Decline",
  "Title",
  "Key",
  "Summary",
  "Notify",
  "Live",
  "Low",
  "Details",
  LONG_NAME,
  "Assign",
];

for (const width of [1440, 390]) {
  // If this test fails because it is brittle, delete it.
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
      [
        ...document.querySelectorAll(
          'main [data-row]:not([data-row="small"]) > button, main [data-row="disclosure"] button'
        ),
      ].map((button) => ({
        name: button.getAttribute("aria-label") ?? (button.textContent ?? "").trim(),
        radius: getComputedStyle(button).borderTopLeftRadius,
      }))
    );
    expect(corners.map(({ name }) => name)).toContain("Details");
    expect(corners.length).toBeGreaterThan(10);
    expect(
      [...corners, ...fieldsDrawn].filter(({ radius }) => radius !== "6px").map(({ name }) => name)
    ).toEqual([]);
    const mark = page.getByRole("checkbox", { name: "Notify" });
    expect(await mark.evaluate((node) => getComputedStyle(node).borderTopLeftRadius)).toBe("2px");

    const rings = await tabRings(page);
    const focus = (await expectedRoles(page, "light"))["focus"];
    expect(FOCUSABLE.filter((name) => !rings.some((ring) => ring.name === name))).toEqual([]);
    expect(
      rings
        .filter(
          (ring) =>
            !ring.visible ||
            ring.style !== "solid" ||
            ring.width !== "2px" ||
            ring.offset !== "2px" ||
            ring.color !== focus
        )
        .map((ring) => `${ring.name}: ${ring.style} ${ring.width} ${ring.offset} ${ring.color}`)
    ).toEqual([]);
  });
}

const radioRows = (page: Page) =>
  page
    .getByTestId("radio-list")
    .locator("label")
    .evaluateAll((rows) => {
      const list = rows[0]?.parentElement?.getBoundingClientRect();
      return rows.map((row, index) => {
        const box = row.getBoundingClientRect();
        const above = rows[index - 1]?.getBoundingClientRect().bottom ?? list?.top;
        return {
          fills: box.width === list?.width,
          gap: box.top - (above ?? 0),
          height: box.height,
        };
      });
    });

for (const [width, height] of [
  [390, 36],
  [1440, 28],
] as const) {
  test(`a list of radios has rows of ${height} px over its whole width at ${width}`, async ({
    page,
  }) => {
    await open(page, width);
    const row = { fills: true, gap: 0, height };
    expect(await radioRows(page)).toEqual([row, row]);
  });
}

test.describe("with a touch screen", () => {
  test.use({ hasTouch: true });

  for (const width of [390, 1440]) {
    test(`a list of radios has rows of 44 px and no gap at ${width}`, async ({ page }) => {
      await open(page, width);
      const media = await pointers(page);
      expect(media.anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
      const row = { fills: true, gap: 0, height: 44 };
      expect(await radioRows(page)).toEqual([row, row]);
    });
  }

  test("a touch screen keeps 28 px faces at 1440 and 44 px targets", async ({ page }) => {
    await open(page, 1440);
    const media = await pointers(page);
    expect(media.anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
    await measureTargets(page);
  });

  test("at 1280 px no press area lies over a neighbour, the words beside it or a scroll box's side", async ({
    page,
  }) => {
    await open(page, 1280);
    const media = await pointers(page);
    expect(media.anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
    expect(await targetsKeepOff(page)).toEqual([]);
  });

  for (const [font, target] of TARGET_AT_ROOT_FONT) {
    test(`with a root font of ${font} px a button is pressed ${target} px high, and no press area lies over a neighbour`, async ({
      page,
    }) => {
      await open(page, 1280);
      const media = await pointers(page);
      expect(media.anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
      await setRootFont(page, font);
      expect(await targetHeight(page.getByRole("button", { exact: true, name: "Merge" }))).toBe(
        target
      );
      expect(await targetsKeepOff(page)).toEqual([]);
    });
  }

  test("a text button keeps a 44 px target", async ({ page }) => {
    await open(page, 1440);
    const media = await pointers(page);
    expect(media.anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
    for (const name of [LONG_NAME, SHORT_NAME, WRAPPED_NAME]) {
      const target = await textButtons(page)
        .getByRole("button", { name, exact: true })
        .evaluate((button) => {
          button.scrollIntoView({ block: "center" });
          const face = button.getBoundingClientRect();
          const before = getComputedStyle(button, "::before");
          let [left, top, right, bottom] = [face.left, face.top, face.right, face.bottom];
          if (before.position === "absolute") {
            const width = Number.parseFloat(before.width);
            const height = Number.parseFloat(before.height);
            const x = face.left + face.width / 2;
            const y = face.top + face.height / 2;
            left = Math.min(left, x - width / 2);
            right = Math.max(right, x + width / 2);
            top = Math.min(top, y - height / 2);
            bottom = Math.max(bottom, y + height / 2);
          }
          const hit = document.elementFromPoint(face.left + face.width / 2, top + 1);
          return {
            width: right - left,
            height: bottom - top,
            hits: hit !== null && button.contains(hit),
          };
        });
      expect(target.width, `${name} target width`).toBeGreaterThanOrEqual(44);
      expect(target.height, `${name} target height`).toBeGreaterThanOrEqual(44);
      expect(target.hits, `${name} receives input at the top of its target`).toBe(true);
    }
  });

  for (const width of [390, 1440]) {
    test(`a touch on a checkbox, switch or radio at ${width} px lands on it, and its label takes one in 44 px`, async ({
      page,
    }) => {
      await open(page, width);
      const media = await pointers(page);
      expect(media.anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
      for (const [role, name] of [
        ["checkbox", "Notify"],
        ["switch", "Live"],
        ["radio", "High"],
      ] as const) {
        const control = page.getByRole(role, { name });
        const hits = await control.evaluate((button) => {
          button.scrollIntoView({ block: "center" });
          const label = button.closest("label") as HTMLLabelElement;
          const face = button.getBoundingClientRect();
          const line = label.getBoundingClientRect();
          const x = face.left + face.width / 2;
          const middle = line.top + line.height / 2;
          const at = (y: number) => {
            const hit = document.elementFromPoint(x, y);
            if (hit === null) return "nothing";
            if (button.contains(hit)) return "the control";
            return hit === label ? "its label" : hit.tagName;
          };
          return [at(middle - 21), at(face.top + face.height / 2), at(middle + 21)];
        });
        expect(hits, `${role} at ${width} px: 21 px above, on and 21 px below its middle`).toEqual([
          "its label",
          "the control",
          "its label",
        ]);
        await expect(control).toHaveAttribute("aria-checked", "false");
        await control.tap();
        await expect(control).toHaveAttribute("aria-checked", "true");
      }
    });
  }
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

test("a tick leaves the checkbox of a table row where it stands, with the tick in its middle", async ({
  page,
}) => {
  await open(page, 1440);
  const box = page.getByRole("checkbox", { name: "Select INFRA-1" });
  const place = () =>
    box.evaluate((node) => {
      const row = node.closest("tr")?.getBoundingClientRect();
      const { height, top } = node.getBoundingClientRect();
      return { height, inRow: top - (row?.top ?? Number.NaN), rowHeight: row?.height };
    });
  const empty = await place();
  await box.click();
  await expect(box).toBeChecked();
  expect(await place()).toEqual(empty);
  const offCentre = await box.evaluate((node) => {
    const tick = node.querySelector("svg")?.getBoundingClientRect();
    const own = node.getBoundingClientRect();
    if (tick === undefined) return null;
    return [
      tick.left + tick.width / 2 - (own.left + own.width / 2),
      tick.top + tick.height / 2 - (own.top + own.height / 2),
    ].map((off) => Math.abs(off) < 0.01);
  });
  expect(offCentre).toEqual([true, true]);
});

async function pressSendKey(page: Page, browserName: string, held: "Control" | "Meta") {
  if (browserName !== "chromium") {
    await page.keyboard.press(`${held}+Enter`);
    return;
  }
  const session = await page.context().newCDPSession(page);
  const enter = {
    code: "Enter",
    key: "Enter",
    modifiers: held === "Control" ? 2 : 4,
    windowsVirtualKeyCode: 13,
  };
  await session.send("Input.dispatchKeyEvent", { ...enter, text: "\r", type: "keyDown" });
  await session.send("Input.dispatchKeyEvent", { ...enter, type: "keyUp" });
  await session.detach();
}

for (const [role, name] of [
  ["checkbox", "Notify"],
  ["switch", "Live"],
  ["radio", "High"],
] as const) {
  test(`Ctrl+Enter and Cmd+Enter on a ${role} leave it as it is and reach the page`, async ({
    browserName,
    page,
  }) => {
    await open(page, 1440);
    await page.evaluate(() => {
      const heard = document.documentElement.dataset;
      document.addEventListener("keydown", ({ ctrlKey, defaultPrevented, key, metaKey }) => {
        if (key !== "Enter" || defaultPrevented) return;
        heard["sendKeys"] =
          `${heard["sendKeys"] ?? ""}${ctrlKey ? "Ctrl " : ""}${metaKey ? "Cmd " : ""}`;
      });
    });
    const control = page.getByRole(role, { name });
    await control.focus();
    await pressSendKey(page, browserName, "Control");
    await expect(control).toHaveAttribute("aria-checked", "false");
    await pressSendKey(page, browserName, "Meta");
    await expect(control).toHaveAttribute("aria-checked", "false");
    await expect(page.locator("html")).toHaveAttribute("data-send-keys", "Ctrl Cmd ");
    await page.keyboard.press("Space");
    await expect(control).toHaveAttribute("aria-checked", "true");
  });
}

test("a checkbox, radio and switch wrap a label wider than their line at 390 px", async ({
  page,
}) => {
  await open(page, 390);
  const choices = page.getByRole("region", { name: "Long choices" });
  for (const role of ["checkbox", "switch", "radio"] as const) {
    const drawn = await choices
      .locator("label")
      .filter({ has: page.getByRole(role) })
      .evaluate((label) => {
        const text = document.createRange();
        text.selectNodeContents(label.lastChild as Text);
        const lines = [...text.getClientRects()];
        const face = label.getBoundingClientRect();
        const frame = (label.closest("section") as HTMLElement).getBoundingClientRect();
        return {
          lines: lines.length,
          pastFrame: Math.max(0, face.right - frame.right),
          textBelow: Math.max(0, ...lines.map((line) => line.bottom - face.bottom)),
          textPast: Math.max(0, ...lines.map((line) => line.right - face.right)),
        };
      });
    expect(drawn.lines, `${role}: the lines of its label`).toBeGreaterThan(1);
    expect(drawn.pastFrame, `${role}: px of the choice past its section`).toBeLessThanOrEqual(0.5);
    expect(drawn.textPast, `${role}: px of the label past the choice`).toBeLessThanOrEqual(0.5);
    expect(drawn.textBelow, `${role}: px of the label below the choice`).toBeLessThanOrEqual(0.5);
  }
});

for (const scheme of SCHEMES) {
  test(`a success-outline and a danger-outline button draw a line and words in their colour in ${scheme}`, async ({
    page,
  }) => {
    await open(page, 1440, scheme);
    const roles = await expectedRoles(page, scheme);
    for (const [name, role] of [
      ["Approve", "success"],
      ["Decline", "danger"],
    ] as const) {
      const button = page.getByRole("button", { name, exact: true });
      await expect(button).toHaveCSS(
        "border-top-color",
        roles[`callout-${role}-line`] ?? "no such role"
      );
      await expect(button).toHaveCSS("color", roles[role] ?? "no such role");
      await expect(button).toHaveCSS("background-color", "rgba(0, 0, 0, 0)");
    }
  });
}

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

const fill = (button: HTMLElement) => getComputedStyle(button).backgroundColor;

for (const scheme of SCHEMES) {
  test(`a held button takes no fill under the pointer in ${scheme}`, async ({ page }) => {
    await open(page, 1440, scheme);
    const acts = page.getByRole("button", { exact: true, name: "Edit" });
    const resting = await acts.evaluate(fill);
    await acts.hover();
    expect(
      await acts.evaluate(fill),
      `Edit in ${scheme} lights up, so this reads the fill`
    ).not.toBe(resting);
    await expect(page.getByRole("button", { exact: true, name: "Rebuild" })).toHaveAttribute(
      "aria-busy",
      "true"
    );
    for (const name of ["Merge", "Discard", "Publish", "Revert", "Rebuild"]) {
      const button = page.getByRole("button", { exact: true, name });
      await expect(button, `${name} is not held`).toHaveAttribute("aria-disabled", "true");
      const before = await button.evaluate(fill);
      await button.hover();
      expect(await button.evaluate(fill), `${name} in ${scheme} under the pointer`).toBe(before);
    }
  });
}

test("Enter held on a button presses it once, and Space once when it goes up", async ({ page }) => {
  await open(page, 1440);
  const presses = page.getByRole("status");
  await page.getByRole("button", { name: "Accept" }).focus();
  for (const _ of [1, 2, 3]) await page.keyboard.down("Enter");
  await page.keyboard.up("Enter");
  await expect(presses).toHaveText("Presses: 1");
  for (const _ of [1, 2, 3]) await page.keyboard.down("Space");
  await page.keyboard.up("Space");
  await expect(presses).toHaveText("Presses: 2");
  await page.keyboard.press("Enter");
  await expect(presses).toHaveText("Presses: 3");
});

test("a wrapped text button shows its whole label on more lines, beside its sibling", async ({
  page,
}) => {
  await open(page, 1440);
  const line = await textButtons(page)
    .getByRole("button", { name: WRAPPED_NAME, exact: true })
    .evaluate((button) => {
      const label = button.firstElementChild;
      const sibling = button.nextElementSibling;
      if (label === null || sibling === null) {
        throw new Error("A wrapped text button needs its label and a sibling");
      }
      return {
        cut: label.scrollWidth > label.clientWidth || label.scrollHeight > label.clientHeight,
        height: button.getBoundingClientRect().height,
        lineHeight: Number.parseFloat(getComputedStyle(label).lineHeight),
        right: button.getBoundingClientRect().right,
        siblingLeft: sibling.getBoundingClientRect().left,
      };
    });
  expect(line.cut).toBe(false);
  expect(line.height).toBeGreaterThanOrEqual(2 * line.lineHeight - 0.5);
  expect(line.right).toBeLessThanOrEqual(line.siblingLeft + 0.5);
});

test("a text button takes the rest of its line and cuts a long label with an ellipsis", async ({
  page,
}) => {
  await open(page, 1440);
  for (const [name, cut] of [
    [LONG_NAME, true],
    [SHORT_NAME, false],
  ] as const) {
    const line = await textButtons(page)
      .getByRole("button", { name, exact: true })
      .evaluate((button) => {
        const label = button.firstElementChild;
        const sibling = button.nextElementSibling;
        const frame = button.parentElement;
        if (label === null || sibling === null || frame === null) {
          throw new Error("A text button needs its label, a sibling and a line");
        }
        const face = button.getBoundingClientRect();
        const next = sibling.getBoundingClientRect();
        return {
          text: label.textContent,
          overflow: getComputedStyle(label).textOverflow,
          overflows: label.scrollWidth > label.clientWidth,
          right: face.right,
          middle: face.top + face.height / 2,
          sibling: { left: next.left, right: next.right, top: next.top, bottom: next.bottom },
          lineRight: frame.getBoundingClientRect().right,
        };
      });
    expect(line.text, `${name} label`).toBe(name);
    expect(line.overflows, `${name} overflows its label`).toBe(cut);
    if (cut) expect(line.overflow, `${name} text-overflow`).toBe("ellipsis");
    expect(line.right, `${name} ends before its sibling`).toBeLessThanOrEqual(
      line.sibling.left + 0.5
    );
    expect(line.sibling.right, `${name}'s sibling ends at the end of the line`).toBeCloseTo(
      line.lineRight,
      0
    );
    expect(line.middle, `${name}'s sibling shares its line`).toBeGreaterThan(line.sibling.top);
    expect(line.middle, `${name}'s sibling shares its line`).toBeLessThan(line.sibling.bottom);
  }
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
    const tooltip = page.getByRole("tooltip", { name: label });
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
      await expect(page.getByRole("tooltip")).toHaveCount(0);
    }
  }
});

function renderedContrast(target: Locator, paint: "text" | "border"): Promise<number> {
  return target.evaluate((node, kind) => {
    const canvas = document.createElement("canvas");
    canvas.width = 1;
    canvas.height = 1;
    const pixel = canvas.getContext("2d");
    if (pixel === null) throw new Error("No sRGB canvas for contrast measurement");

    const luminance = (colours: readonly string[]) => {
      pixel.clearRect(0, 0, 1, 1);
      for (const colour of colours) {
        pixel.fillStyle = colour;
        pixel.fillRect(0, 0, 1, 1);
      }
      const [r = 0, g = 0, b = 0, alpha] = pixel.getImageData(0, 0, 1, 1).data;
      if (alpha !== 255) throw new Error("Contrast measurement needs an opaque backdrop");
      const linear = (channel: number) => {
        const srgb = channel / 255;
        return srgb <= 0.04045 ? srgb / 12.92 : ((srgb + 0.055) / 1.055) ** 2.4;
      };
      return 0.2126 * linear(r) + 0.7152 * linear(g) + 0.0722 * linear(b);
    };
    const contrast = (a: number, b: number) => (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);

    const backgrounds: string[] = [];
    for (let parent = node.parentElement; parent !== null; parent = parent.parentElement) {
      backgrounds.push(getComputedStyle(parent).backgroundColor);
    }
    backgrounds.reverse();
    const style = getComputedStyle(node);
    const fill = [...backgrounds, style.backgroundColor];
    const inside = luminance(fill);
    if (kind === "text") return contrast(luminance([...fill, style.color]), inside);

    const outside = luminance(backgrounds);
    return Math.min(
      ...(["top", "right", "bottom", "left"] as const).map((side) => {
        const property = `border-${side}`;
        if (
          style.getPropertyValue(`${property}-style`) === "none" ||
          Number.parseFloat(style.getPropertyValue(`${property}-width`)) === 0
        ) {
          return 1;
        }
        const border = luminance([...fill, style.getPropertyValue(`${property}-color`)]);
        return Math.min(contrast(border, inside), contrast(border, outside));
      })
    );
  }, paint);
}

for (const scheme of SCHEMES) {
  test(`the linked theme paints the background and readable text in ${scheme}`, async ({
    page,
  }) => {
    await openPage(page, { hash: "theme", heading: "Colour roles", scheme });
    const swatch = page.locator('[data-role="bg"]');
    await expect(swatch).toBeVisible();
    const sheet = await swatch.evaluate((node) => {
      const root = getComputedStyle(document.documentElement);
      return {
        background: root.backgroundColor,
        linked: [...document.styleSheets].some((css) => css.href && css.cssRules.length > 0),
        swatch: getComputedStyle(node).backgroundColor,
        token: root.getPropertyValue("--color-bg").trim(),
      };
    });
    expect(sheet.linked).toBe(true);
    expect(sheet.token).not.toBe("");
    expect(sheet.swatch).not.toBe("rgba(0, 0, 0, 0)");
    expect(sheet.swatch).toBe(sheet.background);
    expect(await renderedContrast(page.locator("html"), "text")).toBeGreaterThanOrEqual(4.5);
  });

  test(`attention Count text contrast in ${scheme}`, async ({ page }) => {
    await open(page, 1440, scheme);
    const count = page.locator('[data-row="labels"]').getByText(/^\d+$/).nth(1);
    await expect(count).toBeVisible();
    expect(
      await renderedContrast(count, "text"),
      `attention Count text contrast in ${scheme}`
    ).toBeGreaterThanOrEqual(4.5);
  });

  for (const [role, name] of [
    ["checkbox", "Notify"],
    ["radio", "High"],
  ] as const) {
    test(`unchecked ${role} boundary contrast in ${scheme}`, async ({ page }) => {
      await open(page, 1440, scheme);
      const control = page.getByRole(role, { name, exact: true });
      await expect(control).toBeVisible();
      await expect(control).toHaveAttribute("aria-checked", "false");
      expect(
        await renderedContrast(control, "border"),
        `unchecked ${role} ${name} boundary contrast in ${scheme}`
      ).toBeGreaterThanOrEqual(3);
    });
  }
}

const PAST_TOOLTIP_DELAY_MS = 800;

test("inside TooltipsOff no tooltip opens and the trigger keeps its accessible name", async ({
  page,
}) => {
  await page.clock.install();
  await open(page, 1440);
  const area = page.locator('[data-row="tooltips-off"]');
  for (const name of ["Assign", "Order by priority"]) {
    const trigger = area.getByRole("button", { name, exact: true });
    await expect(trigger, `a trigger named ${name}`).toHaveCount(1);
    await trigger.hover();
    await page.clock.runFor(PAST_TOOLTIP_DELAY_MS);
    await expect(page.getByRole("tooltip"), `${name} on hover`).toHaveCount(0);
    await page.mouse.move(0, 0);
    await focusByKeyboard(page, trigger);
    await page.clock.runFor(PAST_TOOLTIP_DELAY_MS);
    await expect(page.getByRole("tooltip"), `${name} on keyboard focus`).toHaveCount(0);
  }
});

for (const scheme of SCHEMES) {
  test(`no serious or critical axe finding in ${scheme}`, async ({ page }) => {
    await open(page, 1440, scheme);
    expect(await seriousAxeFindings(page)).toEqual([]);
  });
}

async function forceColours(page: Page): Promise<void> {
  await page.emulateMedia({ colorScheme: "light", forcedColors: "active" });
  const forced = await page.evaluate(() => matchMedia("(forced-colors: active)").matches);
  expect(forced, "UNKNOWN: (forced-colors: active) does not match").toBe(true);
}

test("focus stays visible under forced colours", async ({ page }) => {
  await open(page, 1440);
  await forceColours(page);
  const rings = await tabRings(page);
  expect(FOCUSABLE.filter((name) => !rings.some((ring) => ring.name === name))).toEqual([]);
  expect(
    rings
      .filter((ring) => ring.style === "none" || Number.parseFloat(ring.width) < 2)
      .map((ring) => `${ring.name}: ${ring.style} ${ring.width}`)
  ).toEqual([]);
});

test("a radio and a switch show their state under forced colours", async ({
  page,
  browserName,
}) => {
  test.skip(
    browserName !== "chromium",
    "WebKit reports forced colours to the page and paints the author's colours"
  );
  await open(page, 1440);
  const accept = page.getByRole("button", { name: "Accept" });
  const primary = (await expectedRoles(page, "light"))["primary"];
  expect(await accept.evaluate((node) => getComputedStyle(node).backgroundColor)).toBe(primary);
  await forceColours(page);
  expect(
    await accept.evaluate((node) => getComputedStyle(node).backgroundColor),
    "UNKNOWN: forced colours do not reach the page's paint"
  ).not.toBe(primary);
  const colours = (control: Locator) =>
    control.evaluate((outer) => {
      const mark = outer.firstElementChild;
      return mark === null
        ? null
        : [getComputedStyle(outer).backgroundColor, getComputedStyle(mark).backgroundColor];
    });
  const unseen: string[] = [];
  const low = page.getByRole("radio", { name: "Low" });
  await expect(low).toHaveAttribute("aria-checked", "true");
  const dot = await colours(low);
  if (dot === null || dot[0] === dot[1]) unseen.push(`Low checked: ${JSON.stringify(dot)}`);
  const live = page.getByRole("switch", { name: "Live" });
  for (const on of [false, true]) {
    if (on) await live.click();
    await expect(live).toHaveAttribute("aria-checked", String(on));
    const thumb = await colours(live);
    if (thumb === null || thumb[0] === thumb[1]) {
      unseen.push(`Live ${on ? "on" : "off"}: ${JSON.stringify(thumb)}`);
    }
  }
  expect(unseen).toEqual([]);
});

for (const [width, face] of [
  [1440, 28],
  [390, 36],
] as const) {
  test(`at ${width} px a button that wraps breaks its words inside a narrow line, and the next one goes under it`, async ({
    page,
  }) => {
    await open(page, width);
    const line = page.locator('[data-case="wrapped-words"]');
    const [frame, long, short] = await Promise.all(
      [line, line.getByRole("button").first(), line.getByRole("button").last()].map((part) =>
        part.evaluate((element) => {
          const { bottom, height, right, top } = element.getBoundingClientRect();
          return { bottom, height, right, top };
        })
      )
    );
    expect(long?.height, "the long words stand on one line").toBeGreaterThan(face);
    expect(short?.height).toBe(face);
    expect(long?.right).toBeLessThanOrEqual(frame?.right ?? 0);
    expect(short?.top).toBeGreaterThanOrEqual(long?.bottom ?? 0);
  });
}

test("each control stays inside its row in order on a narrow screen", async ({ page }) => {
  await open(page, 1440);
  const wide = await rowItems(page, ROWS);
  await page.setViewportSize({ width: 390, height: 900 });
  const rows = await rowItems(page, ROWS);
  const outside: string[] = [];
  for (const [row, items] of Object.entries(rows)) {
    if (items === null || items.length === 0) {
      outside.push(`${row}: not drawn`);
      continue;
    }
    const wideNames = wide[row]?.map(({ name }) => name);
    expect(
      items.map(({ name }) => name),
      `${row} order`
    ).toEqual(wideNames);
    for (const { name, gap, right, frameRight } of items) {
      if (gap < -0.5 || right > frameRight + 0.5) outside.push(`${row}: ${name}`);
    }
  }
  expect(outside).toEqual([]);
});

test.describe("the small looks with a touch screen", () => {
  test.use({ hasTouch: true });

  test("compact and small buttons keep 44 px targets at 1280 px and clear each other", async ({
    page,
  }) => {
    await open(page, 1280);
    const media = await pointers(page);
    expect(media.anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
    const items = await page.evaluate(() => {
      const row = document.querySelector('[data-row="small"]');
      return [...(row?.children ?? [])].map((child) => {
        const box = child.getBoundingClientRect();
        const before = getComputedStyle(child, "::before");
        const width = Math.max(box.width, Number.parseFloat(before.width));
        const height = Math.max(box.height, Number.parseFloat(before.height));
        const x = box.left + box.width / 2;
        const y = box.top + box.height / 2;
        return {
          name: (child.textContent ?? "").trim(),
          face: box.height,
          justify: getComputedStyle(child).justifyContent,
          left: x - width / 2,
          right: x + width / 2,
          top: y - height / 2,
          bottom: y + height / 2,
          hits: child.contains(document.elementFromPoint(x, y - height / 2 + 1)),
        };
      });
    });
    expect(items.length).toBe(4);
    for (const item of items) {
      expect(item.right - item.left, `${item.name} target width`).toBeGreaterThanOrEqual(44);
      expect(item.bottom - item.top, `${item.name} target height`).toBeGreaterThanOrEqual(44);
      expect(item.hits, `${item.name} takes a press above its face`).toBe(true);
      expect(item.justify, `${item.name} centres its words`).toBe("center");
    }
    for (const [index, one] of items.entries()) {
      for (const other of items.slice(index + 1)) {
        const across = Math.min(one.right, other.right) - Math.max(one.left, other.left);
        const down = Math.min(one.bottom, other.bottom) - Math.max(one.top, other.top);
        expect(across > 0.5 && down > 0.5, `${one.name} and ${other.name} targets meet`).toBe(
          false
        );
      }
    }
  });
});

for (const scheme of SCHEMES) {
  test(`a held compact button keeps its words readable in ${scheme}`, async ({ page }) => {
    await open(page, 1280, scheme);
    const ratio = await page
      .getByRole("button", { name: "Unfollowing" })
      .evaluate((button: HTMLElement) => {
        const paint = document.createElement("canvas").getContext("2d");
        const channels = (value: string) => {
          if (paint === null) return [0, 0, 0, 0];
          paint.clearRect(0, 0, 1, 1);
          paint.fillStyle = value;
          paint.fillRect(0, 0, 1, 1);
          const [red = 0, green = 0, blue = 0, alpha = 0] = paint.getImageData(0, 0, 1, 1).data;
          return [red, green, blue, alpha / 255];
        };
        const relative = (colour: number[]) => {
          const [red = 0, green = 0, blue = 0] = colour.map((channel) => {
            const part = channel / 255;
            return part <= 0.040_45 ? part / 12.92 : ((part + 0.055) / 1.055) ** 2.4;
          });
          return 0.2126 * red + 0.7152 * green + 0.0722 * blue;
        };
        const backdrop = (from: HTMLElement) => {
          let holder: HTMLElement | null = from;
          while (holder !== null) {
            const painted = channels(getComputedStyle(holder).backgroundColor);
            if ((painted[3] ?? 1) > 0) return painted;
            holder = holder.parentElement;
          }
          return channels(getComputedStyle(document.documentElement).backgroundColor);
        };
        const page = backdrop(button);
        const alpha = Number(getComputedStyle(button).opacity);
        const words = channels(getComputedStyle(button).color).map(
          (channel, index) => channel * alpha + (page[index] ?? 255) * (1 - alpha)
        );
        const [light, dark] = [relative(words), relative(page)].sort((one, other) => other - one);
        return {
          ratio: ((light ?? 0) + 0.05) / ((dark ?? 0) + 0.05),
          words: getComputedStyle(button).color,
          alpha: getComputedStyle(button).opacity,
          page: page.join(","),
        };
      });
    expect(
      ratio.ratio,
      `the held words in ${scheme}: ${ratio.words} at ${ratio.alpha} over ${ratio.page}`
    ).toBeGreaterThanOrEqual(3);
  });
}

test.describe("a small button beside its neighbours", () => {
  test.use({ hasTouch: true });

  for (const width of [1280, 390]) {
    test(`no press area reaches past its control at ${width} px`, async ({ page }) => {
      await open(page, width);
      const media = await pointers(page);
      expect(media.anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
      const seen = await page.evaluate(() => {
        const frame = document.querySelector('[data-row="small-neighbours"]');
        if (frame === null) return null;
        type Box = { bottom: number; left: number; right: number; top: number };
        const areaOf = (node: Element): Box => {
          const box = node.getBoundingClientRect();
          const before = getComputedStyle(node, "::before");
          const grown = before.position === "absolute";
          const wide = Math.max(box.width, grown ? Number.parseFloat(before.width) || 0 : 0);
          const tall = Math.max(box.height, grown ? Number.parseFloat(before.height) || 0 : 0);
          const x = box.left + box.width / 2;
          const y = box.top + box.height / 2;
          return {
            bottom: y + tall / 2,
            left: x - wide / 2,
            right: x + wide / 2,
            top: y - tall / 2,
          };
        };
        const over = (one: Box, other: Box) =>
          Math.min(one.bottom, other.bottom) - Math.max(one.top, other.top);
        const meets = (one: Box, other: Box) =>
          Math.min(one.right, other.right) - Math.max(one.left, other.left) > 0.5 &&
          over(one, other) > 0.5;
        const named = (node: Element) => (node.textContent ?? "").trim();
        const controls = [...frame.querySelectorAll("button")];
        const beside = [
          ...[...frame.querySelectorAll("[data-scroller]")].map((node) => ({
            node,
            what: "the scrolling box",
          })),
          ...[...frame.querySelectorAll("[data-words]")].map((node) => ({
            node,
            what: "the words",
          })),
        ];
        const measure = () => {
          const faults: string[] = [];
          for (const [index, control] of controls.entries()) {
            const area = areaOf(control);
            for (const other of controls.slice(index + 1)) {
              const theirs = areaOf(other);
              if (meets(area, theirs)) {
                faults.push(
                  `the press areas of ${named(control)} and ${named(other)} meet over ${over(
                    area,
                    theirs
                  ).toFixed(1)} px`
                );
              }
            }
            for (const neighbour of beside) {
              if (neighbour.node.contains(control) || control.contains(neighbour.node)) continue;
              const face = neighbour.node.getBoundingClientRect();
              if (meets(area, face)) {
                faults.push(
                  `${named(control)}'s press area reaches over ${neighbour.what} by ${over(
                    area,
                    face
                  ).toFixed(1)} px`
                );
              }
            }
          }
          return faults;
        };
        const wrapped = frame.querySelector('[data-case="wrapped"]');
        const lines = [...(wrapped?.querySelectorAll("button") ?? [])].map((node) =>
          node.getBoundingClientRect()
        );
        const first = lines[0];
        const second = lines[1];
        const kept = wrapped instanceof HTMLElement ? wrapped.style.rowGap : "";
        if (wrapped instanceof HTMLElement) wrapped.style.rowGap = "8px";
        const tooClose = measure();
        if (wrapped instanceof HTMLElement) wrapped.style.rowGap = kept;
        return {
          faces: controls.map(
            (node) => `${named(node)} ${node.getBoundingClientRect().height.toFixed(0)}`
          ),
          faults: measure(),
          tooClose,
          wraps:
            lines.length === 2 && first !== undefined && second !== undefined
              ? second.top >= first.bottom - 0.5
              : false,
        };
      });
      expect(seen, "the page draws no neighbour cases").not.toBeNull();
      console.log(`NEIGHBOURS at ${width} px: faces ${seen?.faces.join(", ")}`);
      expect(seen?.wraps, "the wrapped case drew its two buttons on one line").toBe(true);
      expect(seen?.faces.length).toBe(5);
      expect(seen?.faults ?? []).toEqual([]);
      if (width === 1280) {
        expect(
          seen?.tooClose ?? [],
          "an 8 px gap between two 28 px faces left their press areas apart"
        ).not.toEqual([]);
      }
    });
  }
});
