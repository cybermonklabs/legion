import { expect, type Locator, type Page, test } from "@playwright/test";
import {
  button,
  CONTROL_ROWS,
  choiceLabel,
  controlTarget,
  expectedRoles,
  forceColours,
  measureOwnLookTargets,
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
const FILLED_NAME = "33% of the window";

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
  for (let press = 0; press < 240; press += 1) {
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
      if (entered) return rings;
      continue;
    }
    entered = true;
    rings.push(ring);
  }
  throw new Error(`240 presses of Tab did not pass the page: ${rings.length} controls read`);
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
  "Approve v3",
  "Request changes",
  "Title",
  "Key",
  "Summary",
  "Notify",
  "Live",
  "Low",
  "Details",
  LONG_NAME,
  "Assign",
  "Undo",
  "Erase",
  "Past changes",
  "Move #1 Telescope",
  "Digest",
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
          'main [data-row]:not([data-row="small"]) > :is(a, button), main [data-row="disclosure"] button'
        ),
      ].map((button) => ({
        name: button.getAttribute("aria-label") ?? (button.textContent ?? "").trim(),
        radius: getComputedStyle(button).borderTopLeftRadius,
      }))
    );
    expect(corners.map(({ name }) => name)).toEqual(
      expect.arrayContaining(["Back to the list", "Details"])
    );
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

for (const width of [1440, 390]) {
  test(`a compact button has words of 12 px and sides of 8 px at ${width} px`, async ({ page }) => {
    await open(page, width);
    const drawn = await page
      .locator('[data-row="compact"]')
      .getByRole("button")
      .evaluateAll((buttons) =>
        buttons.map((button) => {
          const { fontSize, fontWeight, paddingLeft, paddingRight } = getComputedStyle(button);
          return [button.textContent, fontSize, fontWeight, paddingLeft, paddingRight];
        })
      );
    expect(drawn).toEqual([
      ["Approve v3", "12px", "500", "8px", "8px"],
      ["Request changes", "12px", "500", "8px", "8px"],
    ]);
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

  test("a checkbox with a hidden label and a press square takes a tap on 44 px, and no room beyond its box", async ({
    page,
  }) => {
    await open(page, 1440);
    const box = page.getByRole("checkbox", { name: "Select INFRA-1" });
    const other = page.getByRole("checkbox", { name: "Select INFRA-2" });
    expect(await box.boundingBox()).toMatchObject({ height: 16, width: 16 });
    const inset = await box.evaluate((face) => {
      const cell = face.closest("td");
      if (cell === null) throw new Error("the box stands in no cell");
      const own = face.getBoundingClientRect();
      return (
        own.left -
        cell.getBoundingClientRect().left -
        parseFloat(getComputedStyle(cell).paddingLeft)
      );
    });
    expect(inset, "the room beside the box in its cell").toBe(0);
    await box.tap({ position: { x: 28, y: 28 } });
    await expect(box).toBeChecked();
    await box.tap({ position: { x: -14, y: -14 } });
    await expect(box).not.toBeChecked();
    await expect(other).not.toBeChecked();
  });

  for (const width of [1280, 390]) {
    test(`at ${width} px no press area lies over a neighbour or a scroll box, and over words only its own note, error or group heading by up to 8 px`, async ({
      page,
    }) => {
      await open(page, width);
      const media = await pointers(page);
      expect(media.anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
      expect(await targetsKeepOff(page)).toEqual([]);
    });
  }

  test("two compact buttons on lines 8 px apart are named as pressed over each other", async ({
    page,
  }) => {
    await open(page, 1280);
    await page.locator('[data-case="wrapped"]').evaluate((row: HTMLElement) => {
      row.style.rowGap = "8px";
    });
    expect(await targetsKeepOff(page)).toEqual([
      "Retry and Throw away: their press areas lie over each other",
    ]);
  });

  test("a compact button 4 px under a box that scrolls is named as pressed over it", async ({
    page,
  }) => {
    await open(page, 1280);
    await page.locator('[data-case="under-a-scroll-box"]').evaluate((column: HTMLElement) => {
      column.style.rowGap = "4px";
    });
    expect(await targetsKeepOff(page)).toContain(
      "Stop: its press area lies over a scroll box beside it"
    );
  });

  test("under an app's 44 px floor on every button, a checkbox, radio and switch keep their own size in a 44 px label", async ({
    page,
  }) => {
    await open(page, 390);
    await page.addStyleTag({ content: "button { min-width: 44px; min-height: 44px; }" });
    const plain = await page.getByRole("button", { name: "Merge" }).boundingBox();
    expect(plain?.height, "the floor on a plain button").toBe(44);
    for (const [role, name, size] of [
      ["checkbox", "Notify", { height: 16, width: 16 }],
      ["radio", "Low", { height: 16, width: 16 }],
      ["switch", "Live", { height: 20, width: 32 }],
    ] as const) {
      const mark = page.getByRole(role, { exact: true, name });
      expect(await mark.boundingBox(), `${role}: its size`).toMatchObject(size);
      const target = await mark.evaluate((button) => {
        const label = button.closest("label") as HTMLElement;
        const { minHeight } = getComputedStyle(label, "::before");
        return Math.max(label.getBoundingClientRect().height, Number.parseFloat(minHeight) || 0);
      });
      expect(target, `${role}: px of its label's target`).toBeGreaterThanOrEqual(44);
    }
  });

  test("a compact and a small button keep their faces and take a press from 44 px", async ({
    page,
  }) => {
    await open(page, 1280);
    const media = await pointers(page);
    expect(media.anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
    const row = page.locator('[data-row="small"]');
    for (const [name, height] of [
      ["+3", 28],
      ["Details", 24],
    ] as const) {
      const button = row.getByRole("button", { exact: true, name });
      const read = await button.evaluate((face) => {
        face.scrollIntoView({ block: "center" });
        const box = face.getBoundingClientRect();
        const target = getComputedStyle(face, "::before");
        const x = box.left + box.width / 2;
        const above = box.top + box.height / 2 - Number.parseFloat(target.height) / 2 + 1;
        return {
          height: box.height,
          hits: document.elementFromPoint(x, above) === face,
          width: Math.max(box.width, Number.parseFloat(target.width)),
        };
      });
      expect(read.height, `${name}'s face`).toBe(height);
      expect(await targetHeight(button), `${name}'s target height`).toBe(44);
      expect(read.width, `${name}'s target width`).toBeGreaterThanOrEqual(44);
      expect(read.hits, `${name} takes no press above its face`).toBe(true);
    }
  });

  for (const { found, gap, height, title } of [
    { found: [], gap: 0, height: 28, title: "a press area 8 px over its own note is allowed" },
    {
      found: ['Subject: it lies over the words "Note obscured"'],
      gap: -21,
      height: 28,
      title: "a button over the whole of its own note is reported",
    },
    {
      found: [
        'Subject: its press area reaches more than 8 px past its face over the words "Note obscured"',
      ],
      gap: 0,
      height: 20,
      title: "a press area 12 px over its own note is reported",
    },
  ]) {
    test(`at 1280 px ${title}`, async ({ page }) => {
      await open(page, 1280);
      const media = await pointers(page);
      expect(media.anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
      await textButtons(page)
        .getByRole("button", { name: SHORT_NAME, exact: true })
        .evaluate(
          (shared, { gap, height }) => {
            const button = shared.cloneNode(true) as HTMLButtonElement;
            button.textContent = "Subject";
            button.setAttribute("aria-describedby", "planted-note");
            button.style.height = `${height}px`;
            const note = document.createElement("p");
            note.id = "planted-note";
            note.textContent = "Note obscured";
            note.style.cssText = `font: 12px/14px sans-serif; margin: ${gap}px 0 0`;
            const place = document.createElement("div");
            place.style.cssText = "display: grid; justify-items: start; padding: 40px";
            place.append(button, note);
            document.querySelector("main")?.append(place);
          },
          { gap, height }
        );
      expect(await targetsKeepOff(page)).toEqual(found);
    });
  }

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
    for (const name of [LONG_NAME, SHORT_NAME, WRAPPED_NAME, FILLED_NAME]) {
      const button = textButtons(page).getByRole("button", { name, exact: true });
      const target = await controlTarget(button);
      expect(target.right - target.left, `${name} target width`).toBeGreaterThanOrEqual(44);
      expect(target.bottom - target.top, `${name} target height`).toBeGreaterThanOrEqual(44);
      expect(target.reached.top, `${name} receives input at the top of its target`).toBe(true);
      const met = await button.evaluate((element) => {
        const label = element.firstElementChild;
        if (label === null) throw new Error("A text button needs its label");
        const words = label.getBoundingClientRect();
        const drawn = document.elementFromPoint(
          words.left + words.width / 2,
          words.top + words.height / 2
        );
        return drawn !== null && label.contains(drawn);
      });
      expect(met, `the pointer meets what ${name} draws, not its press area`).toBe(true);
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

  test("text links, a disclosure button and a drag handle each hold a 44 px target of their own", async ({
    page,
  }) => {
    await open(page, 1440);
    const media = await pointers(page);
    expect(media.anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
    await measureOwnLookTargets(page);
  });
});

test("a medium-weight checkbox draws its label at 500 and a plain one at 400", async ({ page }) => {
  await open(page, 1440);
  await expect(choiceLabel(page, "Digest")).toHaveCSS("font-weight", "500");
  await expect(choiceLabel(page, "Notify")).toHaveCSS("font-weight", "400");
});

test("a disclosure button's triangle stands before its label and turns down while it is open", async ({
  page,
}) => {
  await open(page, 1440);
  const disclosure = button(page, "Past changes");
  for (const [expanded, turn] of [
    ["false", "none"],
    ["true", "90deg"],
    ["false", "none"],
  ] as const) {
    await expect(disclosure).toHaveAttribute("aria-expanded", expanded);
    await expect(disclosure.locator("svg")).toHaveCSS("rotate", turn);
    const drawn = await disclosure.evaluate((node) => {
      const triangle = node.querySelector("svg")?.getBoundingClientRect();
      const words = node.lastChild;
      if (triangle === undefined || words === null) {
        throw new Error("A disclosure button needs its triangle and its label");
      }
      const range = document.createRange();
      range.selectNodeContents(words);
      const label = range.getBoundingClientRect();
      return {
        width: triangle.width,
        height: triangle.height,
        gap: label.left - triangle.right,
        off: Math.abs(triangle.top + triangle.height / 2 - (label.top + label.height / 2)),
      };
    });
    expect(drawn.width, "the triangle's width").toBeCloseTo(10, 1);
    expect(drawn.height, "the triangle's height").toBeCloseTo(10, 1);
    expect(drawn.gap, "the space from the triangle to the label").toBeCloseTo(8, 0);
    expect(drawn.off, "the triangle's centre off the label's").toBeLessThanOrEqual(1);
    await disclosure.click();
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

  test(`a link and a link-danger button draw words in their colour, with no line and no fill, in ${scheme}`, async ({
    page,
  }) => {
    await open(page, 1440, scheme);
    const roles = await expectedRoles(page, scheme);
    for (const [name, role] of [
      ["Undo", "link"],
      ["Erase", "danger"],
    ] as const) {
      const link = button(page, name);
      await expect(link).toHaveCSS("color", roles[role] ?? "no such role");
      await expect(link).toHaveCSS("background-color", "rgba(0, 0, 0, 0)");
      for (const side of ["top", "right", "bottom", "left"]) {
        await expect(link).toHaveCSS(`border-${side}-width`, "0px");
      }
      await expect(link).toHaveCSS("text-decoration-line", "none");
      await link.hover();
      await expect(link).toHaveCSS("text-decoration-line", "underline");
    }
  });

  test(`a disclosure button's triangle has a colour of its own, and another under the pointer, in ${scheme}`, async ({
    page,
  }) => {
    await open(page, 1440, scheme);
    const roles = await expectedRoles(page, scheme);
    const disclosure = button(page, "Past changes");
    const triangle = disclosure.locator("svg");
    await expect(disclosure).toHaveCSS("color", roles["disclosure"] ?? "no such role");
    await expect(triangle).toHaveCSS("color", roles["text-disabled"] ?? "no such role");
    await disclosure.hover();
    await expect(triangle).toHaveCSS("color", roles["text-muted"] ?? "no such role");
  });
}

test("loading bars pulse, and stand still for a reader who asks for less motion", async ({
  page,
}) => {
  await open(page, 1440);
  const motions = () =>
    page
      .getByTestId("loading-bars")
      .locator("> *")
      .evaluateAll((bars) => bars.map((bar) => getComputedStyle(bar).animationName));
  expect(await motions()).toEqual(["pulse", "pulse", "pulse"]);
  await page.emulateMedia({ reducedMotion: "reduce" });
  expect(await motions()).toEqual(["none", "none", "none"]);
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

const fill = (button: HTMLElement) => {
  const { backgroundColor, color } = getComputedStyle(button);
  return `${backgroundColor} ${color}`;
};

for (const scheme of SCHEMES) {
  test(`a held button takes no fill and no other words under the pointer in ${scheme}`, async ({
    page,
  }) => {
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
    for (const name of ["Merge", "Discard", "Publish", "Revert", "Postpone", "Rebuild"]) {
      const button = page.getByRole("button", { exact: true, name });
      await expect(button, `${name} is not held`).toHaveAttribute("aria-disabled", "true");
      await expect(button, `${name} is drawn as faint as a held button`).toHaveCSS(
        "opacity",
        "0.6"
      );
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

test("a link button that wraps stays as wide as its longest word in a row with no room left", async ({
  page,
}) => {
  await open(page, 1440);
  const link = await page
    .getByRole("button", { name: "Show references", exact: true })
    .evaluate((button) => {
      const words = button.firstChild;
      const before = button.previousElementSibling;
      const row = button.parentElement;
      if (!(words instanceof Text) || before === null || row === null) {
        throw new Error("A link button needs its words, the text before it and a row");
      }
      const [first, last] = [...words.data.matchAll(/\S+/gu)].map((word) => {
        const range = document.createRange();
        range.setStart(words, word.index);
        range.setEnd(words, word.index + word[0].length);
        return { lines: range.getClientRects().length, width: range.getBoundingClientRect().width };
      });
      return {
        first,
        last,
        room: row.getBoundingClientRect().right - before.getBoundingClientRect().right,
        width: button.getBoundingClientRect().width,
      };
    });
  expect(link.room, "the row has room left").toBeLessThanOrEqual(0);
  expect([link.first?.lines, link.last?.lines], "a word stands on more than one line").toEqual([
    1, 1,
  ]);
  expect(link.width).toBeGreaterThanOrEqual((link.last?.width ?? Number.POSITIVE_INFINITY) - 0.5);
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

test("a text button's focus ring is square, or has the corner the button is given", async ({
  page,
}) => {
  await open(page, 1440);
  const drawn: Record<string, { style: string; radius: string }> = {};
  for (const name of [SHORT_NAME, FILLED_NAME]) {
    const button = textButtons(page).getByRole("button", { name, exact: true });
    await focusByKeyboard(page, button);
    drawn[name] = await button.evaluate((node) => {
      const style = getComputedStyle(node);
      return { style: style.outlineStyle, radius: style.borderTopLeftRadius };
    });
  }
  expect(drawn).toEqual({
    [SHORT_NAME]: { style: "solid", radius: "0px" },
    [FILLED_NAME]: { style: "solid", radius: "8px" },
  });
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
    const pixel = new OffscreenCanvas(1, 1).getContext("2d");
    const layer = new OffscreenCanvas(1, 1).getContext("2d");
    if (pixel === null || layer === null) {
      throw new Error("No sRGB canvas for contrast measurement");
    }

    const style = getComputedStyle(node);
    const luminance = (behind: readonly string[], own: readonly string[] = []) => {
      for (const [context, colours] of [
        [pixel, behind],
        [layer, own],
      ] as const) {
        context.clearRect(0, 0, 1, 1);
        for (const colour of colours) {
          context.fillStyle = colour;
          context.fillRect(0, 0, 1, 1);
        }
      }
      pixel.globalAlpha = Number(style.opacity);
      pixel.drawImage(layer.canvas, 0, 0);
      pixel.globalAlpha = 1;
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
    const fill = style.backgroundColor;
    const inside = luminance(backgrounds, [fill]);
    if (kind === "text") return contrast(luminance(backgrounds, [fill, style.color]), inside);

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
        const border = luminance(backgrounds, [fill, style.getPropertyValue(`${property}-color`)]);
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

  test(`text contrast of a held compact button in ${scheme}`, async ({ page }) => {
    await open(page, 1440, scheme);
    const held = page.getByRole("button", { exact: true, name: "Unfollowing" });
    await expect(held).toHaveAttribute("aria-busy", "true");
    expect(await renderedContrast(held, "text")).toBeGreaterThanOrEqual(3);
  });

  test(`attention Count text contrast in ${scheme}`, async ({ page }) => {
    await open(page, 1440, scheme);
    const count = page.locator('[data-row="labels"]').getByText(/^\d+$/).nth(1);
    await expect(count).toBeVisible();
    expect((await count.boundingBox())?.height, "the height of the count's box").toBe(20);
    expect(
      await renderedContrast(count, "text"),
      `attention Count text contrast in ${scheme}`
    ).toBeGreaterThanOrEqual(4.5);
  });

  test(`text link and disclosure label contrast in ${scheme}`, async ({ page }) => {
    await open(page, 1440, scheme);
    for (const name of ["Undo", "Erase", "Past changes"]) {
      const control = button(page, name);
      await expect(control).toBeVisible();
      expect(
        await renderedContrast(control, "text"),
        `${name} text contrast in ${scheme}`
      ).toBeGreaterThanOrEqual(4.5);
    }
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

const THEME = ":root {}";
const ISSUE_PAGE = {
  light:
    ":root { --color-success: #15803d; --color-danger: #b91c1c; --color-surface-hover: #efedea; }",
  dark: ":root { --color-success: #05df72; --color-danger: #ff6467; --color-surface-hover: #1d293d; }",
} as const;

for (const [colours, sheet, scheme] of [
  ["the theme's colours", THEME, "light"],
  ["the theme's colours", THEME, "dark"],
  ["the issue page's colours", ISSUE_PAGE.light, "light"],
  ["the issue page's colours", ISSUE_PAGE.dark, "dark"],
] as const) {
  test(`a green and a red button are readable under the pointer in ${colours} in ${scheme}`, async ({
    page,
  }) => {
    await open(page, 1440, scheme);
    await page.addStyleTag({ content: sheet });
    for (const name of ["Approve", "Decline"]) {
      const button = page.getByRole("button", { exact: true, name });
      await expect(button).toHaveCSS("background-color", "rgba(0, 0, 0, 0)");
      await button.hover();
      await expect(button).not.toHaveCSS("background-color", "rgba(0, 0, 0, 0)");
      expect(await renderedContrast(button, "text"), name).toBeGreaterThanOrEqual(4.5);
    }
  });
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

test("a small button that wraps stays inside a place narrower than its words, and its words inside it, also in a font of 32 px", async ({
  page,
}) => {
  await open(page, 390);
  const place = page.locator('[data-case="wrapped-small"]');
  for (const font of [16, 32]) {
    await page.addStyleTag({ content: `html { font-size: ${font}px; }` });
    const past = await place.evaluate((line) => {
      const button = line.querySelector("button");
      if (button === null) throw new Error("the small button is not drawn");
      const drawn = document.createRange();
      drawn.selectNodeContents(button);
      const [frame, box, words] = [line, button, drawn].map((one) => one.getBoundingClientRect());
      if (frame === undefined || box === undefined || words === undefined)
        throw new Error("no box");
      const sides = [box.right - frame.right, words.right - box.right, box.left - words.left];
      return { lines: Math.round(words.height), px: Math.max(0, Math.round(Math.max(...sides))) };
    });
    expect(past.lines, `the words stand on one line in a font of ${font} px`).toBeGreaterThan(
      font * 3
    );
    expect(past.px, `px past its place in a font of ${font} px`).toBe(0);
  }
});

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

test("the Colour roles page draws each role in the value the package expects, light and dark", async ({
  page,
}) => {
  for (const scheme of SCHEMES) {
    await openPage(page, { hash: "theme", heading: "Colour roles", scheme });
    const drawn = await page.evaluate(() =>
      Object.fromEntries(
        [...document.querySelectorAll<HTMLElement>("[data-role]")].map((swatch) => [
          swatch.getAttribute("data-role"),
          getComputedStyle(swatch).backgroundColor,
        ])
      )
    );
    expect(drawn, `the roles in ${scheme}`).toEqual(await expectedRoles(page, scheme));
  }
});
