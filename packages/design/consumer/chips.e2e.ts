import { expect, type Locator, type Page, test } from "@playwright/test";
import {
  expectChosenByItsEdge,
  expectedRoles,
  expectHeldEnterPressesOnce,
  expectOwnTouchTargets,
  forceColours,
  openPage,
  SCHEMES,
  seriousAxeFindings,
} from "./rows";

const open = (page: Page, width: number, scheme: (typeof SCHEMES)[number] = "light") =>
  openPage(page, { hash: "chips", heading: "Chips", scheme, width });

const PAGE_COLOURS = {
  page: {
    chosen: "primary",
    danger: "danger",
    edge: "border-strong",
    face: "surface",
    muted: "text-muted",
    onChosen: "on-primary",
    quiet: ["border", "surface-hover", "ink-muted-strong"],
    stated: "surface-muted-strong",
    success: "success",
    waiting: ["warning-line", "attention-tint", "attention-text"],
  },
  "page palette": {
    chosen: "text",
    danger: "danger",
    edge: "border-choice",
    face: "bg",
    muted: "danger",
    onChosen: "bg",
    quiet: ["border-choice", "surface-recessed", "text"],
    stated: "surface-recessed",
    success: "text",
    waiting: ["danger", "bg", "danger"],
  },
} as const;
const PAGE_SETS = ["page", "page palette"] as const;
const NO_FILL = "rgba(0, 0, 0, 0)";
const NO_LINE = NO_FILL;

const row = (page: Page, set: (typeof PAGE_SETS)[number], name: string) =>
  page
    .getByRole("region", { exact: true, name: set })
    .locator(`[data-row="${name}"]`)
    .getByRole("button");

const looks = (chips: Locator) =>
  chips.evaluateAll((faces) =>
    faces.map((face) => {
      const { backgroundColor, borderTopColor, borderTopStyle, color, fontSize, fontWeight } =
        getComputedStyle(face);
      return [
        face.textContent,
        `${fontSize} ${fontWeight}`,
        `${borderTopStyle} ${borderTopColor}`,
        backgroundColor,
        color,
      ];
    })
  );

for (const scheme of SCHEMES) {
  for (const set of PAGE_SETS) {
    test(`the chips of a page have the colours of the ${set} in ${scheme}`, async ({ page }) => {
      await open(page, 1440, scheme);
      const roles = await expectedRoles(page, scheme);
      const colours = PAGE_COLOURS[set];
      const { chosen, danger, edge, face, muted, onChosen, stated, success } = colours;
      const [quietEdge, quietFace, quietInk] = colours.quiet;
      const [waitingEdge, waitingFace, waitingInk] = colours.waiting;
      expect(new Set([chosen, edge, face, muted].map((role) => roles[role])).size).toBe(4);
      expect(await looks(row(page, set, "choices"))).toEqual([
        ["All", "14px 600", `solid ${roles[edge]}`, roles[face], roles[muted]],
        ["Failing 1", "14px 600", `solid ${roles[chosen]}`, roles[chosen], roles[onChosen]],
        ["Passing 2", "14px 600", `solid ${roles[edge]}`, roles[face], roles[muted]],
      ]);
      expect(await looks(row(page, set, "kinds"))).toEqual([
        [
          "Question",
          "14px 600",
          `solid ${roles["page-question"]}`,
          roles[face],
          roles["page-question"],
        ],
        [
          "Question",
          "14px 600",
          `solid ${roles["page-question"]}`,
          roles["page-question"],
          roles["page-paper"],
        ],
        ["Blocking", "14px 600", `solid ${roles[edge]}`, roles[face], roles[muted]],
        [
          "Blocking",
          "14px 600",
          `solid ${NO_LINE}`,
          roles["badge-danger-raised"],
          roles["badge-danger-ink"],
        ],
      ]);
      const signs = row(page, set, "kinds").locator("[data-sign]");
      expect(
        await signs.evaluateAll((drawn) =>
          drawn.map((sign) => {
            const { height, stroke, width } = getComputedStyle(sign);
            return [sign.getAttribute("data-sign"), width, height, stroke];
          })
        )
      ).toEqual([
        ["question", "16px", "16px", roles["page-question"]],
        ["question", "16px", "16px", roles["page-paper"]],
      ]);
      expect(await looks(row(page, set, "stated"))).toEqual([
        ["3 new replies", "12px 500", `solid ${NO_LINE}`, roles[stated], roles[muted]],
        ["Owner Ada", "12px 500", `solid ${NO_LINE}`, roles[stated], roles[muted]],
        ["Planner", "12px 500", `solid ${roles[quietEdge]}`, roles[quietFace], roles[quietInk]],
        ["Silent", "12px 500", `solid ${roles[quietEdge]}`, roles[quietFace], roles[danger]],
      ]);
      expect(await looks(row(page, set, "states"))).toEqual([
        ["Approved", "12px 500", `solid ${roles[success]}`, NO_FILL, roles[success]],
        [
          "Awaiting approval",
          "12px 500",
          `solid ${roles[waitingEdge]}`,
          roles[waitingFace],
          roles[waitingInk],
        ],
        ["Changes requested", "12px 500", `solid ${roles[danger]}`, NO_FILL, roles[danger]],
      ]);
      const text = page
        .getByRole("region", { exact: true, name: set })
        .locator('[data-row="text"] > span');
      const [owner] = await looks(row(page, set, "stated").nth(1));
      expect(owner).toBeDefined();
      expect(await looks(text)).toEqual([
        owner,
        ["Not requested", "12px 500", `dashed ${roles[edge]}`, NO_FILL, roles[muted]],
        ["Rewriting…", "12px 500", `solid ${roles[quietEdge]}`, roles[quietFace], roles[quietInk]],
      ]);
      const labels = page
        .getByRole("region", { exact: true, name: set })
        .locator('[data-row="labels"] > span');
      expect(await looks(labels)).toEqual([
        ["api", "12px 500", `solid ${NO_LINE}`, roles[quietFace], roles[quietInk]],
        ["2 unread replies", "12px 500", `solid ${NO_LINE}`, roles[stated], roles[muted]],
        ["In progress", "12px 600", `solid ${NO_LINE}`, roles[quietFace], roles["status-pill-ink"]],
        ["Read", "12px 500", `solid ${NO_LINE}`, roles[quietFace], roles[quietInk]],
      ]);
      const value = row(page, set, "choices").nth(1).getByText("1", { exact: true });
      await expect(value).toHaveCSS("font-size", "12px");
      await expect(value).toHaveCSS("font-weight", "500");
    });
  }

  test(`the chips page has no serious or critical axe finding in ${scheme}`, async ({ page }) => {
    await open(page, 1440, scheme);
    expect(await seriousAxeFindings(page)).toEqual([]);
  });
}

for (const [width, height] of [
  [390, 36],
  [1440, 28],
] as const) {
  test(`the size of a chip takes the chip's room at ${width} px`, async ({ page }) => {
    await open(page, width);
    for (const [name, least] of [
      ["size", 40],
      ["line size", 30],
      ["line size with an edge", 32],
    ] as const) {
      const sizes = await page
        .getByRole("region", { exact: true, name: "page" })
        .locator(`[data-row="${name}"] > *`)
        .evaluateAll((faces) =>
          faces.map((face) => {
            const box = face.getBoundingClientRect();
            return { height: box.height, width: box.width };
          })
        );
      expect(sizes, name).toHaveLength(2);
      expect(sizes[0]?.width, name).toBeGreaterThan(least);
      expect(sizes[1], name).toEqual(sizes[0]);
    }
  });

  test(`a chip of a page is ${height} px high at ${width} px`, async ({ page }) => {
    await open(page, width);
    const heights = (name: string) =>
      row(page, "page", name).evaluateAll((faces) =>
        faces.map((face) => face.getBoundingClientRect().height)
      );
    expect(await heights("choices")).toEqual([height, height, height]);
    expect(await heights("small choices")).toEqual([height, height, height]);
    expect(await heights("stated")).toEqual([height, height, height, height]);
    expect(await heights("states")).toEqual([height, height, height]);
    const [button, text] = await Promise.all(
      [row(page, "page", "stated").nth(1), page.locator('[data-row="text"] > span').first()].map(
        (chip) => chip.boundingBox()
      )
    );
    expect(text).toMatchObject({ height, width: button?.width });
    const [wrapped, cut, wrappedChoice, shortChoice] = await row(
      page,
      "page",
      "narrow"
    ).evaluateAll((faces) =>
      faces.map((face) => {
        const words = document.createRange();
        words.selectNodeContents(face);
        const [box, all] = [face, words].map((part) => part.getBoundingClientRect());
        const column = face.parentElement?.getBoundingClientRect();
        if (box === undefined || all === undefined || column === undefined) return null;
        return {
          height: box.height,
          inColumn: box.right <= column.right + 0.5,
          whole: all.right <= box.right && all.bottom <= box.bottom,
        };
      })
    );
    expect(wrapped).toMatchObject({ inColumn: true, whole: true });
    expect(wrapped?.height).toBeGreaterThan(height);
    expect(cut).toMatchObject({ height, inColumn: true });
    expect(wrappedChoice).toMatchObject({ inColumn: true, whole: true });
    expect(wrappedChoice?.height).toBeGreaterThan(height);
    expect(shortChoice).toMatchObject({ height, inColumn: true, whole: true });
  });
}

for (const [width, small] of [
  [390, "12px"],
  [767, "12px"],
  [768, "14px"],
  [1440, "14px"],
] as const) {
  test(`the words of small choices are ${small} at ${width} px, and those of the others 14px`, async ({
    page,
  }) => {
    await open(page, width);
    for (const [name, size] of [
      ["small choices", small],
      ["wrapped choices", "14px"],
    ] as const) {
      const drawn = await looks(row(page, "page", name));
      expect(drawn.map(([words, type]) => [words, type])).toEqual([
        ["All", `${size} 600`],
        ["Failing", `${size} 600`],
        ["Passing", `${size} 600`],
      ]);
    }
  });
}

for (const width of [390, 1440]) {
  test(`text in a line is 24 px high at ${width} px, or 26 px where it may wrap, and wraps or is cut inside its room`, async ({
    page,
  }) => {
    await open(page, width);
    const drawn = await page
      .getByRole("region", { exact: true, name: "page" })
      .locator('[data-row="lines"] > span')
      .evaluateAll((faces) =>
        faces.map((face) => {
          const words = face.querySelector("span");
          const room = face.parentElement?.clientWidth ?? 0;
          const { height, width: across } = face.getBoundingClientRect();
          const own = getComputedStyle(face);
          return {
            corner: own.borderTopLeftRadius,
            edge: `${own.borderTopWidth} ${own.borderTopStyle}`,
            cut: words !== null && words.scrollWidth > words.clientWidth,
            height,
            inRoom: across <= room,
            room: `${own.paddingTop} ${own.paddingLeft}`,
          };
        })
      );
    const whole = {
      corner: "12px",
      cut: false,
      edge: "1px solid",
      height: 24,
      inRoom: true,
      room: "0px 8px",
    };
    expect(drawn).toEqual([
      whole,
      { ...whole, edge: "1px dashed", height: 26, room: "4px 8px" },
      { ...whole, cut: true },
      { ...whole, height: 42, room: "4px 8px" },
    ]);
  });
}

test("text in a table's cell is as wide as its words, however little room the table has", async ({
  page,
}) => {
  await open(page, 1440);
  const words = page
    .getByRole("region", { exact: true, name: "page" })
    .locator('[data-row="cell"] td:first-child > span > span');
  await expect(words).toHaveText("Awaiting approval");
  const [room, whole] = await words.evaluate((node) => [node.clientWidth, node.scrollWidth]);
  expect(whole).toBeGreaterThan(50);
  expect(room).toBe(whole);
});

test("two long texts in a grid's row share its width, and each is cut", async ({ page }) => {
  await open(page, 1440);
  const drawn = await page
    .getByRole("region", { exact: true, name: "page" })
    .locator('[data-row="grid"] > span')
    .evaluateAll((faces) =>
      faces.map((face) => {
        const words = face.firstElementChild;
        const room = face.parentElement?.getBoundingClientRect().right ?? 0;
        return {
          cut: words !== null && words.scrollWidth > words.clientWidth,
          inRoom: face.getBoundingClientRect().right <= room,
        };
      })
    );
  expect(drawn).toEqual([
    { cut: true, inRoom: true },
    { cut: true, inRoom: true },
  ]);
});

test("text in a line without an edge is 24 px high and 16 px wider than its words, or as wide as they are without its side padding", async ({
  page,
}) => {
  await open(page, 390);
  const facts = await page
    .getByRole("region", { exact: true, name: "page" })
    .locator('[data-row="labels"] > span')
    .evaluateAll((faces) =>
      faces.map((face) => {
        const words = document.createRange();
        words.selectNodeContents(face);
        const box = face.getBoundingClientRect();
        const beside = box.width - words.getBoundingClientRect().width;
        return { beside: Math.round(beside * 10) / 10, height: box.height };
      })
    );
  const padded = { beside: 16, height: 24 };
  expect(facts).toEqual([padded, padded, padded, { beside: 0, height: 24 }]);
});

test("the words of a chip that is wider than they are stand in its middle", async ({ page }) => {
  await open(page, 1440);
  const room = await row(page, "page", "wide").evaluate((chip) => {
    const words = document.createRange();
    words.selectNodeContents(chip);
    const [face, text] = [chip, words].map((part) => part.getBoundingClientRect());
    if (face === undefined || text === undefined) return null;
    return { after: face.right - text.right, before: text.left - face.left };
  });
  expect(room?.before).toBeGreaterThan(50);
  expect(room?.after).toBeCloseTo(room?.before ?? 0, 0);
});

test("a chip shows the shared focus outline and is chosen by keyboard", async ({ page }) => {
  await open(page, 1440);
  const chip = page.getByRole("region", { name: "compact" }).getByRole("button", {
    name: "Choose muted",
  });
  await chip.focus();
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.press("Tab");
  await expect(chip).toBeFocused();
  const outline = await chip.evaluate((node) => {
    const { outlineColor, outlineOffset, outlineStyle, outlineWidth } = getComputedStyle(node);
    return [outlineStyle, outlineWidth, outlineOffset, outlineColor];
  });
  const focus = (await expectedRoles(page, "light"))["focus"];
  expect(outline).toEqual(["solid", "2px", "2px", focus]);
  await expect(chip).toHaveAttribute("aria-pressed", "false");
  await page.keyboard.press("Space");
  await expect(chip).toHaveAttribute("aria-pressed", "true");
});

const chipLinks = (page: Page) =>
  page.getByRole("region", { exact: true, name: "page" }).locator('[data-row="links"] > a');

const linesUnder = (links: Locator) =>
  links
    .locator("[data-chip]")
    .evaluateAll((chips) => chips.map((chip) => getComputedStyle(chip).textDecorationLine));

test("a link drawn as a chip takes a line under the mouse and on the keyboard's focus, and one without an address takes none", async ({
  page,
}) => {
  await open(page, 1440);
  const links = chipLinks(page);
  const [issue, gone] = [links.nth(0), links.nth(1)];
  expect(await linesUnder(links)).toEqual(["none", "none"]);
  await issue.hover();
  expect(await linesUnder(links)).toEqual(["underline", "none"]);
  await gone.hover();
  expect(await linesUnder(links)).toEqual(["none", "none"]);
  await page.mouse.move(0, 0);
  await issue.focus();
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.press("Tab");
  await expect(issue).toBeFocused();
  expect(await linesUnder(links)).toEqual(["underline", "none"]);
});

test("a chip too long for its room cuts its words and keeps its mark", async ({ page }) => {
  await open(page, 1440);
  const chip = page.getByRole("region", { name: "compact" }).getByRole("button", {
    name: "Project: a name too long for the room",
  });
  const drawn = await chip.evaluate((node) => {
    const words = node.querySelector("[title]");
    const mark = node.querySelector("[aria-hidden]")?.getBoundingClientRect();
    const face = node.getBoundingClientRect();
    return {
      cut: words !== null && words.scrollWidth > words.clientWidth,
      inRoom: face.width <= (node.parentElement?.clientWidth ?? 0),
      markInside: mark !== undefined && mark.width > 0 && mark.right <= face.right,
    };
  });
  expect(drawn).toEqual({ cut: true, inRoom: true, markInside: true });
});

test("a chip in a disabled group does not look as if it can be pressed", async ({ page }) => {
  await open(page, 1440);
  const underThePointer = async (name: string) => {
    const chip = page.getByRole("button", { exact: true, name }).first();
    const border = () => chip.evaluate((node) => getComputedStyle(node).borderTopColor);
    const rest = await border();
    await chip.hover();
    return {
      cursor: await chip.evaluate((node) => getComputedStyle(node).cursor),
      lights: (await border()) !== rest,
    };
  };
  expect(await underThePointer("No choice")).toEqual({ cursor: "pointer", lights: true });
  expect(await underThePointer("Off")).toEqual({ cursor: "default", lights: false });
});

test("Enter held on a chip presses it once", async ({ page }) => {
  await open(page, 1440);
  await expectHeldEnterPressesOnce(page, page.getByRole("button", { name: "No choice" }).first());
  await expect(page.getByRole("status")).toHaveText("Presses: 2");
});

test("a chosen chip stands out from the others under forced colours", async ({ page }) => {
  await open(page, 1440);
  await forceColours(page);
  const compact = page.getByRole("region", { name: "compact" });
  const held = compact.getByRole("button", { exact: true, name: "Held" });
  for (const tone of ["neutral", "muted", "danger"]) {
    const chip = compact.getByRole("button", { name: `Choose ${tone}` });
    await chip.click();
    await expectChosenByItsEdge(chip, held);
    await page.mouse.move(0, 0);
    await expectChosenByItsEdge(chip, held);
  }
  const choices = row(page, "page", "choices");
  await expectChosenByItsEdge(choices.nth(1), choices.nth(0));
});

test.describe("on a phone", () => {
  test.use({ hasTouch: true, isMobile: true });

  test("a tap on a link drawn as a chip leaves no line under it", async ({ page }) => {
    await open(page, 390);
    const links = chipLinks(page);
    await links.nth(0).tap();
    expect(await links.nth(0).evaluate((link) => link.matches(":hover"))).toBe(true);
    expect(await linesUnder(links)).toEqual(["none", "none"]);
  });
});

test.describe("with a touch screen", () => {
  test.use({ hasTouch: true });

  for (const width of [1440, 390]) {
    test(`each chip keeps a 44 px target of its own at ${width} px`, async ({ page }) => {
      await open(page, width);
      await expectOwnTouchTargets(page, 86);
    });
  }
});
