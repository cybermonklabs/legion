import { expect, type Locator, type Page, test } from "@playwright/test";
import { windowOfThePage } from "./rows";

async function open(page: Page, width: number, surface = "") {
  await page.setViewportSize({ width, height: 900 });
  await page.goto(`/${surface === "" ? "" : `?card=${surface}`}#card-header`);
  const card = page.getByRole("article", { name: "Example ask" });
  await expect(card.locator("header"), "the consumer draws the package CardHeader").toBeVisible({
    timeout: 1500,
  });
  return card;
}

async function pointerMedia(page: Page) {
  return page.evaluate(() => ({
    fine: matchMedia("(pointer: fine)").matches,
    coarse: matchMedia("(pointer: coarse)").matches,
    anyCoarse: matchMedia("(any-pointer: coarse)").matches,
  }));
}

async function box(locator: Locator) {
  const rect = await locator.boundingBox();
  if (!rect) throw new Error(`No visible box for ${locator}`);
  return { ...rect, right: rect.x + rect.width, bottom: rect.y + rect.height };
}

const place = (card: Locator, name: string) => card.locator(`[data-place="${name}"]`);
const issueName =
  "CORE-1 Review the plan and validate its evidence before opening the pull request";
const actionResult = (page: Page) => page.getByTestId("card-action-result");

async function expectPhoneHeadLine(card: Locator) {
  const head = card.locator("[data-card-head-line]");
  const layout = await head.evaluate((line) =>
    [line, ...line.querySelectorAll("[data-place], button")].map((cell) => {
      const { x, y, width, height } = cell.getBoundingClientRect();
      const css = getComputedStyle(cell);
      return {
        name: cell.getAttribute("data-place") ?? cell.getAttribute("aria-label") ?? cell.tagName,
        x,
        y,
        width,
        height,
        columnGap: css.columnGap,
        paddingInline: css.paddingInline,
      };
    })
  );
  expect(layout[0]?.height, `Reading head geometry: ${JSON.stringify(layout)}`).toBe(36);
  const actions = layout.find((cell) => cell.name === "actions");
  const kind = layout.find((cell) => cell.name === "kind");
  if (actions === undefined || kind === undefined) throw new Error("Missing reading head places");
  expect(actions.x + actions.width, "actions fit before the kind").toBeLessThanOrEqual(kind.x);
}

async function rect(locator: Locator) {
  const { x, y, width, height } = await locator.evaluate((node) => {
    const { x, y, width, height } = node.getBoundingClientRect();
    return { x, y, width, height };
  });
  return { x, y, width, height, right: x + width, bottom: y + height };
}

const HEAD_ORDER = ["mark", "urgency", "status", "replied", "issue", "actions", "steps", "kind"];

for (const [width, cardWidth] of [[1440], [1440, 703], [1024], [768]] as const) {
  test(`at ${width} px ${cardWidth === undefined ? "the" : `a ${cardWidth} px`} card's head is one 44 px line in the card's order, its controls 28 px high`, async ({
    page,
  }) => {
    const card = await open(page, width, `outside${cardWidth ? `&cardWidth=${cardWidth}` : ""}`);
    const line = await rect(card.locator("[data-card-head-line]"));
    if (cardWidth !== undefined) expect(line.width).toBe(cardWidth);
    expect(line.height).toBe(44);
    let right = line.x;
    for (const name of HEAD_ORDER) {
      if (name === "steps") {
        await expect(place(card, name), "an empty steps place takes no room").toBeHidden();
        continue;
      }
      const part = await rect(place(card, name));
      expect(part.y, `${name} is on the head's line`).toBeGreaterThanOrEqual(line.y);
      expect(part.bottom, `${name} is on the head's line`).toBeLessThanOrEqual(line.bottom);
      expect(part.x, `${name} follows the part before it`).toBeGreaterThanOrEqual(right);
      if (name === "kind") expect(part.x - right, "no gap is left for the steps").toBeCloseTo(8, 0);
      right = part.right;
    }
    expect(line.right - right, "the kind's mark ends the line").toBeCloseTo(16, 0);
    const mark = await box(place(card, "kind").locator("[data-kind-mark]"));
    expect(mark.y - line.y).toBeCloseTo(12, 0);
    await expect(card.getByRole("button", { name: /^Priority/ })).toHaveCSS("height", "28px");
    await expect(place(card, "issue").getByRole("link")).toHaveCSS("height", "28px");
    const buttons = place(card, "actions").getByRole("button");
    expect(await buttons.count()).toBeGreaterThanOrEqual(3);
    for (const button of await buttons.all()) await expect(button).toHaveCSS("height", "28px");
    const size = (locator: Locator) =>
      locator.evaluate((node) => Number.parseFloat(getComputedStyle(node).fontSize));
    expect(await size(place(card, "kind"))).toBeLessThanOrEqual(await size(place(card, "issue")));
  });
}

async function inMore(page: Page, card: Locator, name: string) {
  await place(card, "actions").getByRole("button", { name: "More" }).click();
  const menu = page.getByRole("menu", { name: "More" });
  await expect(menu).toBeVisible();
  return menu.getByRole("menuitem", { name, exact: true });
}

const LIMITS: readonly {
  readonly rule: string;
  readonly rem: number;
  readonly surface?: string;
  readonly drawn: (page: Page, card: Locator, full: boolean) => Promise<void>;
}[] = [
  {
    rule: "the replied chip keeps its words, and is the agent's mark below",
    rem: 72,
    drawn: async (_page, card, full) => {
      const chip = place(card, "replied");
      await expect(chip.getByText("Rae replied", { exact: true })).toHaveCSS(
        "position",
        full ? "static" : "absolute"
      );
      const mark = chip.locator('[data-sign="agent"]');
      await (full ? expect(mark).toBeHidden() : expect(mark).toBeVisible());
    },
  },
  {
    rule: "Assign to me stands in the head, and in More below",
    rem: 64,
    drawn: async (page, card, full) => {
      const inHead = place(card, "actions").getByRole("button", { name: "Assign to me" });
      await (full ? expect(inHead).toBeVisible() : expect(inHead).toHaveCount(0));
      const item = await inMore(page, card, "Assign to me");
      await expect(item).toHaveCount(full ? 0 : 1);
      if (!full) {
        await item.click();
        await expect(actionResult(page)).toHaveText("Assigned");
      }
    },
  },
  {
    rule: "the kind keeps its word, and is its mark alone below",
    rem: 51,
    drawn: async (_page, card, full) => {
      await expect(place(card, "kind").getByText("Question", { exact: true })).toHaveCSS(
        "position",
        full ? "static" : "absolute"
      );
      await expect(place(card, "kind").locator("[data-kind-mark]")).toBeVisible();
    },
  },
  {
    rule: "Snooze keeps its word, and is its clock alone below",
    rem: 40,
    drawn: async (_page, card, full) => {
      const snooze = place(card, "actions").getByRole("button", { name: "Snooze" });
      await expect(snooze.getByText("Snooze", { exact: true })).toHaveCSS(
        "position",
        full ? "static" : "absolute"
      );
      await expect(snooze.locator("svg")).toBeVisible();
    },
  },
  {
    rule: "a snoozed head keeps the snooze's date, and drops it below",
    rem: 36,
    surface: "&snooze=indefinite",
    drawn: async (_page, card, full) => {
      await expect(
        place(card, "actions").getByText("Snoozed until you clear it", { exact: true })
      ).toHaveCSS("position", full ? "static" : "absolute");
    },
  },
  {
    rule: "Pin stands in a Conversation page head, and in More below",
    rem: 37,
    surface: "&host=conversation",
    drawn: async (page, card, full) => {
      const inHead = place(card, "actions").getByRole("button", { name: "Pin" });
      await (full ? expect(inHead).toBeVisible() : expect(inHead).toHaveCount(0));
      const item = await inMore(page, card, "Pin");
      await expect(item).toHaveCount(full ? 0 : 1);
      if (!full) {
        await item.click();
        await expect(actionResult(page)).toHaveText("Pinned");
      }
    },
  },
  {
    rule: "the head keeps 8 px gaps, Snooze's frame and the priority's arrow, and goes tight below",
    rem: 37,
    drawn: async (_page, card, full) => {
      const gap = full ? "8px" : "4px";
      await expect(place(card, "urgency").locator("..")).toHaveCSS("column-gap", gap);
      await expect(place(card, "status")).toHaveCSS("column-gap", gap);
      await expect(place(card, "actions")).toHaveCSS("column-gap", gap);
      await expect(place(card, "kind")).toHaveCSS("column-gap", gap);
      const arrow = place(card, "urgency").locator("[data-priority-chevron]");
      await (full ? expect(arrow).toBeVisible() : expect(arrow).toBeHidden());
      const snooze = place(card, "actions").getByRole("button", { name: "Snooze" });
      if (!full) await expect(snooze).toHaveCSS("width", "28px");
    },
  },
];

for (const { rule, rem, surface = "", drawn } of LIMITS) {
  test(`from ${rem} rem of head ${rule}`, async ({ page }) => {
    for (const [width, full] of [
      [rem * 16, true],
      [rem * 16 - 1, false],
    ] as const) {
      const card = await open(page, 1440, `outside&cardWidth=${width}${surface}`);
      expect((await box(card.locator("header"))).width).toBe(width);
      await drawn(page, card, full);
    }
  });
}

const WIDEST_HEADS = [
  ["an open head, High and snoozed until a date", "&snooze=until"],
  ["an open head, Blocking", "&urgency=blocking"],
  ["a settled head, Answered", "&head=settled"],
  ["a settled head, Withdrawn", "&head=settled&record=Withdrawn"],
] as const;

const HEAD_HOSTS = [
  ["in the drawer", "", 0.25],
  ["in the reading pane", "&host=pane", 0.3],
] as const;

const NARROWEST_HEADS = [
  ...WIDEST_HEADS.flatMap(([head, query]) =>
    HEAD_HOSTS.map(
      ([host, hostQuery, share]) => [`${head} ${host}`, `${query}${hostQuery}`, share] as const
    )
  ),
  ["a settled head with Move to Inbox in the reading pane", "&head=restore", 0.3] as const,
];

for (const [head, query, share] of NARROWEST_HEADS) {
  test(`at 477 px ${head} is one line inside the head, its parts apart, its key whole and the issue ${share * 100}% of the head`, async ({
    page,
  }) => {
    const width = 477;
    const card = await open(page, 1440, `outside&cardWidth=${width}${query}`);
    const drawn = await card.locator("[data-card-head-line]").evaluate((line, order) => {
      const of = (node: Element | null | undefined) => {
        if (node == null || node.getClientRects().length === 0) return null;
        const { x, y, width, height } = node.getBoundingClientRect();
        return { x, y, width, height, right: x + width, bottom: y + height };
      };
      const key = line.querySelector("[data-card-issue-key]");
      return {
        line: of(line),
        padding: Number.parseFloat(getComputedStyle(line).paddingRight),
        parts: order.flatMap((name) => {
          const part = of(line.querySelector(`[data-place="${name}"]`));
          return part === null ? [] : [{ name, ...part }];
        }),
        key: of(key),
        keyRoom: of(key?.parentElement),
        chip: of(line.querySelector('[data-place="replied"]')),
      };
    }, HEAD_ORDER);
    const widths = JSON.stringify(
      drawn.parts.map(({ name, x, width }) => ({ name, x, width: Math.round(width * 10) / 10 }))
    );
    const line = drawn.line;
    if (line === null) throw new Error("No head line");
    let right = line.x;
    for (const part of drawn.parts) {
      expect.soft(part.y, `${part.name} is on the line: ${widths}`).toBeGreaterThanOrEqual(line.y);
      expect
        .soft(part.bottom, `${part.name} is on the line: ${widths}`)
        .toBeLessThanOrEqual(line.bottom);
      expect
        .soft(part.x, `${part.name} clears the part before it: ${widths}`)
        .toBeGreaterThanOrEqual(right);
      right = part.right;
    }
    expect
      .soft(right, `the parts stay inside the head: ${widths}`)
      .toBeLessThanOrEqual(line.right - drawn.padding + 0.5);
    const issue = drawn.parts.find((part) => part.name === "issue");
    test.info().annotations.push({
      type: "widths",
      description: `${head}: issue ${issue?.width ?? 0} of ${width * share}: ${widths}`,
    });
    expect
      .soft(
        issue?.width ?? 0,
        `the issue's key and title against ${share * 100}% of ${width} px: ${widths}`
      )
      .toBeGreaterThanOrEqual(width * share);
    expect.soft(drawn.key?.width ?? 0, `the issue's key is drawn: ${widths}`).toBeGreaterThan(0);
    expect
      .soft(drawn.key?.right ?? Number.POSITIVE_INFINITY, `the issue's key is never cut: ${widths}`)
      .toBeLessThanOrEqual((drawn.keyRoom?.right ?? 0) + 0.5);
    if (query.includes("host=pane") || query.includes("head=restore")) {
      expect.soft(drawn.chip, "a pane head draws no replied chip").toBeNull();
    } else {
      expect
        .soft(drawn.chip?.width ?? 0, `the replied chip keeps its icon's width: ${widths}`)
        .toBeGreaterThanOrEqual(20);
    }
  });
}

test("on a phone the mark and the issue have a line of their own, the kind at its end, and the controls follow below in the card's order", async ({
  page,
}) => {
  const card = await open(page, 390, "outside");
  const issue = await box(place(card, "issue"));
  const mark = await box(place(card, "mark"));
  const link = await box(place(card, "issue").getByRole("link", { name: issueName }));
  const kind = await box(place(card, "kind"));
  expect(mark.y).toBeGreaterThanOrEqual(issue.y);
  expect(mark.bottom).toBeLessThanOrEqual(issue.bottom);
  expect(mark.right, "the mark comes before the issue").toBeLessThanOrEqual(link.x);
  expect(kind.x, "the kind ends the issue's line").toBeGreaterThanOrEqual(issue.right);
  expect(kind.y + kind.height / 2).toBeCloseTo(issue.y + issue.height / 2, 0);
  let previous: { readonly right: number; readonly bottom: number } | undefined;
  for (const name of ["urgency", "status", "replied", "actions"]) {
    const part = await box(place(card, name));
    expect(part.y, `${name} is below the issue`).toBeGreaterThanOrEqual(issue.bottom);
    if (previous !== undefined)
      expect(
        part.x >= previous.right || part.y >= previous.bottom,
        `${name} follows the part before it in reading order`
      ).toBe(true);
    previous = part;
  }
  const actions = place(card, "actions");
  await expect(actions.getByRole("button", { name: "Assign to me" })).toHaveCount(0);
  await expect(actions.getByRole("button", { name: "Pin" })).toHaveCount(0);
  await expect(await inMore(page, card, "Assign to me")).toBeVisible();
});

test("an ordinary phone card keeps eight pixels of padding above and below its two lines", async ({
  page,
}) => {
  const card = await open(page, 390, "outside");
  await expect(card.getByRole("navigation")).toHaveCount(0);
  const line = await box(card.locator("[data-card-head-line]"));
  const issue = await box(place(card, "issue").getByRole("link", { name: issueName }));
  const kind = await box(place(card, "kind").locator("[data-kind-mark]"));
  const actions = await box(place(card, "actions"));
  expect(actions.y).toBeGreaterThanOrEqual(issue.bottom);
  expect(kind.bottom).toBeLessThanOrEqual(issue.bottom);
  expect(issue.y - line.y, "outside phone top padding").toBe(8);
  expect(line.bottom - actions.bottom, "outside phone bottom padding").toBe(8);
});

test("phone strip owns the issue and navigation; actions and attribution keep their port geometry", async ({
  page,
}) => {
  const card = await open(page, 390);
  const strip = card.getByRole("navigation", { name: "Inbox reading navigation" });
  const line = await box(card.locator("[data-card-head-line]"));
  const byline = await box(card.locator("[data-card-byline]"));
  for (const name of ["who", "time"]) {
    expect(
      (await box(place(card, name))).y,
      `${name} belongs below the phone head, not on either line`
    ).toBeGreaterThanOrEqual(line.bottom);
  }
  await expect(strip.getByRole("link", { name: issueName })).toHaveCount(1);
  await expect(card.getByRole("link", { name: issueName })).toHaveCount(1);
  await expect(strip.getByRole("button")).toHaveCount(3);
  await expect(strip.getByRole("button", { name: "More" })).toHaveCount(0);
  const stripBox = await box(strip);
  const body = await box(card.locator("[data-card-body-start]"));
  expect(stripBox.height).toBe(44);
  expect(await pointerMedia(page)).toEqual({ fine: true, coarse: false, anyCoarse: false });
  await expect(place(card, "actions")).toHaveCSS("column-gap", "4px");
  await expectPhoneHeadLine(card);
  await expect(place(card, "kind").getByText("Question")).toHaveCSS("position", "static");
  expect(line.y - stripBox.bottom).toBe(1);
  expect(body.y - line.bottom, "reading body gap").toBe(8);
  expect(body.y - stripBox.y).toBeLessThanOrEqual(92);
  expect(byline.y - body.y).toBe(20);
  expect(byline.height).toBe(36);
  expect((await box(card.locator("[data-person-avatar]"))).width).toBe(20);
  expect((await box(card.getByTestId("card-question"))).y).toBeGreaterThanOrEqual(byline.bottom);
  for (const name of ["Snooze", "Dismiss", "More"]) {
    const action = await box(place(card, "actions").getByRole("button", { name }));
    expect(action.y).toBe(line.y);
    expect(action.bottom).toBe(line.bottom);
    expect(action.right).toBeLessThanOrEqual(line.right);
  }
  await expect(place(card, "actions").getByRole("button", { name: "Pin" })).toHaveCount(0);
  await card.getByRole("button", { name: "Snooze" }).click();
  await expect(
    card.locator("[data-card-snooze-room]").getByText("Snoozed until you clear it")
  ).toBeVisible();
  expect((await box(card.locator("[data-card-byline]"))).y).toBe(byline.y);
  await card.getByRole("button", { name: "Dismiss" }).click();
  await expect(actionResult(page)).toHaveText("Dismissed");
});

test("the host chooses issue placement at 1024 px, not the package at 768 px", async ({ page }) => {
  const card = await open(page, 768);
  const strip = card.getByRole("navigation", { name: "Inbox reading navigation" });
  for (const width of [768, 1023]) {
    await page.setViewportSize({ width, height: 900 });
    await expect(strip.getByRole("link", { name: issueName })).toBeVisible();
    await expect(card.locator("header").getByRole("link")).toHaveCount(0);
  }
  await page.setViewportSize({ width: 1024, height: 900 });
  await expect(strip).toHaveCount(0);
  await expect(card.locator("header").getByRole("link", { name: issueName })).toBeVisible();
  const outside = await open(page, 390, "outside");
  await expect(outside.getByRole("navigation")).toHaveCount(0);
  await expect(outside.locator("header").getByRole("link", { name: issueName })).toBeVisible();
});

test("issue title only cuts at a whole word, with its full accessible and hover name", async ({
  page,
}) => {
  const card = await open(page, 390, "outside");
  const link = card.locator("header").getByRole("link", { name: issueName });
  const paintedTitle = link.locator("[data-card-issue-title]");
  await expect(link).toHaveAttribute("title", issueName);
  await expect(paintedTitle, "the painted title is a prefix of complete words").toHaveText(
    /^Review(?: [a-z]+)*…$/u
  );
  const cut = await paintedTitle.textContent();
  expect(
    issueName.startsWith(`CORE-1 ${cut?.slice(0, -1)} `),
    "the painted title is a prefix of complete words"
  ).toBe(true);
  const strip = (await open(page, 390)).getByRole("navigation");
  await expect(strip.getByRole("link", { name: issueName })).toHaveAttribute("title", issueName);
  await expect(strip.locator("[data-card-issue-title]")).toHaveText(/^Review(?: [a-z]+)*…$/u);
});

test("a clipped title without a link is read in full exactly once", async ({ page }) => {
  const card = await open(page, 390, "item&cardWidth=250");
  const issue = place(card, "issue");
  await expect(issue.getByRole("link")).toHaveCount(0);
  const painted = issue.locator("[data-card-issue-title]");
  await expect(painted).toHaveText(/^Review(?: [a-z]+)*…$/u);
  const title = issueName.slice("CORE-1 ".length);
  const accessible = await issue.ariaSnapshot();
  expect(accessible.split(title), "one full accessible title").toHaveLength(2);
  expect(accessible).not.toContain(await painted.innerText());
  await expect(issue.locator(`[title="${title}"]`)).toHaveCount(1);
});

test("the issue glyph is beside the record word and the head reserves no extra status width", async ({
  page,
}) => {
  const card = await open(page, 1440, "&head=settled");
  const status = place(card, "status");
  const glyph = status.getByRole("img", { name: "Todo" });
  const word = status.getByText("Answered", { exact: true });
  await expect(glyph).toBeVisible();
  await expect(word).toBeVisible();
  await expect(place(card, "issue").getByRole("img")).toHaveCount(0);
  const [room, mark, text] = await Promise.all([box(status), box(glyph), box(word)]);
  expect(text.x - mark.right).toBe(8);
  expect(room.width, "record status uses its content width").toBeCloseTo(
    mark.width + text.width + 8,
    0
  );
});

test("priority is pressable even on a closed card; urgency is the open card's named word", async ({
  page,
}) => {
  let card = await open(page, 1440);
  const priority = (target: Locator) =>
    target.getByRole("button", { name: /Priority level of CORE-1/ });
  const picker = page.getByRole("listbox");
  await expect(place(card, "urgency").getByRole("img", { name: "Urgency: High" })).toBeVisible();
  await expect(priority(card).locator("[data-priority-chevron]")).toBeVisible();
  await priority(card).press("Enter");
  await picker.getByRole("option", { name: "P2", exact: true }).click();
  await expect(priority(card)).toHaveText(/P2/);
  card = await open(page, 1440, "closed");
  await expect(place(card, "urgency").getByRole("img")).toHaveCount(0);
  await expect(priority(card).locator("[data-priority-chevron]")).toHaveCount(0);
  await priority(card).press("Enter");
  await picker.getByRole("option", { name: "Unset" }).click();
  await expect(priority(card)).toHaveText(/No priority/);
});

const searchPriorities = (page: Page) =>
  page.getByRole("combobox", { name: "Search priority levels", exact: true });
const markedPriority = (page: Page) =>
  searchPriorities(page).evaluate(
    (node) =>
      document.getElementById(node.getAttribute("aria-activedescendant") ?? "")?.textContent ?? ""
  );

test("an arrow on the closed priority opens its list at the priority it has, and Escape gives the focus back", async ({
  page,
}) => {
  const card = await open(page, 1440, "closed");
  const priority = card.getByRole("button", { name: /Priority level of CORE-1/ });
  for (const key of ["ArrowDown", "ArrowUp"]) {
    await priority.press(key);
    await expect(searchPriorities(page), `${key}: the focus`).toBeFocused();
    await expect(searchPriorities(page)).toHaveValue("");
    await expect.poll(() => markedPriority(page), `${key}: the marked row`).toBe("P1");
    await page.keyboard.press("Escape");
    await expect(page.getByRole("listbox", { name: "Priority levels" })).toHaveCount(0);
    await expect(priority, `${key}, Escape: the focus`).toBeFocused();
  }
});

test("letters typed on the closed priority before the next frame all reach its search box, and Enter sets the match", async ({
  page,
}) => {
  const card = await open(page, 1440, "closed");
  const priority = card.getByRole("button", { name: /Priority level of CORE-1/ });
  await priority.focus();
  await page.evaluate(() => {
    const frame = window.requestAnimationFrame.bind(window);
    const held: FrameRequestCallback[] = [];
    window.requestAnimationFrame = (callback) => held.push(callback);
    window.addEventListener(
      "frames-go-on",
      () => {
        window.requestAnimationFrame = frame;
        for (const callback of held) frame(callback);
      },
      { once: true }
    );
  });
  await page.keyboard.type("p2");
  await page.evaluate(() => window.dispatchEvent(new Event("frames-go-on")));
  await expect(searchPriorities(page)).toHaveValue("p2");
  await expect(page.getByRole("option")).toHaveText(["P2"]);
  await page.keyboard.press("Enter");
  await expect(priority).toHaveText(/P2/);
  await expect(priority, "the focus after Enter").toBeFocused();
});

test("in a low window the marked priority stays in view below the search box", async ({ page }) => {
  const card = await open(page, 1440, "closed");
  await page.setViewportSize({ width: 1440, height: 190 });
  await card.getByRole("button", { name: /Priority level of CORE-1/ }).press("ArrowDown");
  const popup = page.getByRole("dialog", { name: "Priority level" });
  const room = await popup.evaluate((node) => [node.scrollHeight, node.clientHeight]);
  expect(room[0], "the rows do not all fit").toBeGreaterThan(room[1] ?? 0);
  for (const word of ["P2", "P3", "Unset", "P0", "P1"]) {
    await page.keyboard.press("ArrowDown");
    await expect.poll(() => markedPriority(page)).toBe(word);
    const row = await box(page.getByRole("option", { name: word, exact: true }));
    const head = await box(searchPriorities(page));
    const shown = await box(popup);
    expect(row.y, `${word} starts below the search box`).toBeGreaterThanOrEqual(head.bottom);
    expect(row.bottom, `${word} ends inside the popup`).toBeLessThanOrEqual(shown.bottom);
  }
});

test("inherited priority names and links its source and selecting Unset leaves it inherited", async ({
  page,
}) => {
  const card = await open(page, 1440, "closed&priority=inherited");
  const priority = card.getByRole("button", { name: "Priority level of CORE-1: P0" });
  const source = place(card, "urgency").getByRole("link", { name: "CORE-2" });
  await expect(priority).toHaveText("P0");
  await expect(source).toBeVisible();
  await expect(source).toHaveAttribute("href", "#core-parent");
  await expect(priority).toHaveAccessibleDescription("from CORE-2");
  await priority.focus();
  await page.keyboard.press("Tab");
  await expect(source).toBeFocused();
  await priority.press("Enter");
  const unset = page.getByRole("option", { name: "Unset" });
  await expect(unset).toHaveAttribute("aria-selected", "true");
  await unset.click();
  await expect(priority).toBeVisible();
  await expect(source).toBeVisible();
  await expect(actionResult(page)).toHaveText("No action");
});

test("an inherited source without a destination is visible as text, not a link", async ({
  page,
}) => {
  const card = await open(page, 1440, "closed&priority=inherited-unlinked");
  const urgency = place(card, "urgency");
  await expect(urgency.getByText(/from CORE-2/u)).toBeVisible();
  await expect(urgency.getByRole("link")).toHaveCount(0);
});

test("pending Unset keeps the prior priority and leaves the picker available", async ({ page }) => {
  const card = await open(page, 1440, "outside&priority=pending");
  const priority = card.getByRole("button", { name: "Priority level of CORE-1: P1" });
  await priority.press("Enter");
  await page.getByRole("option", { name: "Unset" }).click();
  await expect(priority).toHaveAttribute("aria-busy", "true");
  await expect(priority).toHaveCSS("opacity", "0.5");
  await priority.press("Enter");
  await expect(page.getByRole("listbox")).toBeVisible();
  await expect(priority).toHaveAccessibleName("Priority level of CORE-1: P1");
});

test("failed Unset keeps the prior priority, shows the refusal and can be retried", async ({
  page,
}) => {
  const card = await open(page, 1440, "outside&priority=retry");
  const priority = card.getByRole("button", { name: /Priority level of CORE-1/ });
  await priority.press("Enter");
  await page.getByRole("option", { name: "Unset" }).click();
  await expect(priority).toHaveAccessibleName("Priority level of CORE-1: P1");
  const failure = card.getByRole("alert");
  await expect(failure).toContainText("Could not update the priority level of CORE-1.");
  await failure.getByRole("button", { name: "Retry" }).click();
  await expect(priority).toHaveAccessibleName("Priority level of CORE-1: No priority level");
  await expect(failure).toHaveCount(0);
});

test("the kind uses the port's glyph and word, including a card without an issue", async ({
  page,
}) => {
  const card = await open(page, 1440, "no-issue");
  const kind = place(card, "kind");
  await expect(kind.locator('[data-kind-mark] [data-sign="question"]')).toBeVisible();
  const glyph = await box(kind.locator("[data-kind-mark]"));
  const word = await box(kind.getByText("Question"));
  expect(word.x - glyph.right).toBe(8);
  expect(word.width).toBeGreaterThan(20);
  expect((await box(card.locator("[data-card-head-line]"))).right).toBeCloseTo(word.right + 16, 0);
});

for (const surface of ["outside", "item"] as const) {
  test(`on a phone the kind keeps its word only where half the head stays for the title: ${surface} approval`, async ({
    page,
  }) => {
    const sidePadding = 12;
    const card = await open(page, 767, `${surface}&kind=approval&cardWidth=600`);
    await page.evaluate(() => document.fonts.ready);
    const kind = place(card, "kind");
    const word = kind.getByText("Approval request", { exact: true });
    await expect(word).toHaveCSS("position", "static");
    const issue = place(card, "issue");
    const beside = (await box(issue.locator("[data-card-issue-title]"))).x - (await box(issue)).x;
    await card.evaluate((node) => {
      node.style.width = "591px";
    });
    const kindWidth = (await box(kind)).width;
    const minimum = Math.ceil(
      surface === "outside"
        ? 2 * (kindWidth + beside + 8) + 4 * sidePadding
        : 2 * kindWidth + 2 * sidePadding
    );
    const line = card.locator("[data-card-head-line]");
    const action = place(card, "actions").getByRole("button", { name: "More" });
    await expect(action).toHaveCSS("height", "36px");
    for (const [offset, position] of [
      [-4, "absolute"],
      [4, "static"],
    ] as const) {
      const width = minimum + offset;
      await card.evaluate((node, width) => {
        node.style.width = `${width}px`;
      }, width);
      expect((await box(line)).width).toBe(width);
      const title = await box(issue);
      expect((await box(action)).y, "controls are on the second row").toBeGreaterThanOrEqual(
        title.bottom
      );
      const mark = await box(kind);
      expect(mark.y + mark.height / 2, "kind is on the title row").toBeCloseTo(
        title.y + title.height / 2,
        0
      );
      await expect
        .soft(word, `kind word at ${width} px (boundary ${minimum} px)`)
        .toHaveCSS("position", position);
    }
  });
}

test("an absent kind draws no empty mark frame", async ({ page }) => {
  const card = await open(page, 1440, "no-issue&kind=none");
  await expect(card.getByRole("button", { name: /^Priority/ })).toBeVisible();
  await expect(card.locator("[data-kind-mark]")).toHaveCount(0);
});

test.describe("coarse pointer", () => {
  test.use({ hasTouch: true });
  test("the byline uses the 44 px touch floor", async ({ page }) => {
    const card = await open(page, 390);
    expect(await pointerMedia(page)).toEqual({ fine: false, coarse: true, anyCoarse: true });
    await expectPhoneHeadLine(card);
    const hits = await place(card, "actions")
      .getByRole("button")
      .evaluateAll((buttons) =>
        buttons.map((button) => {
          const { x, width } = button.getBoundingClientRect();
          const floor = Number.parseFloat(getComputedStyle(button, "::before").minWidth);
          const inset = Math.max(0, (floor - width) / 2);
          return { start: x - inset, end: x + width + inset };
        })
      );
    expect(hits).toHaveLength(3);
    let right = 0;
    for (const hit of hits) {
      expect(hit.end - hit.start).toBeGreaterThanOrEqual(44);
      expect(hit.start, "touch targets do not overlap").toBeGreaterThanOrEqual(right);
      right = hit.end;
    }
    expect((await box(card.locator("[data-card-byline]"))).height, "coarse byline height").toBe(44);
    expect((await box(card.locator("[data-person-avatar]"))).height).toBe(20);
  });

  test("a narrow ordinary phone card uses four pixels above and none below the head on touch", async ({
    page,
  }) => {
    const card = await open(page, 390, "outside");
    expect(await page.evaluate(() => matchMedia("(pointer: coarse)").matches)).toBe(true);
    const line = await box(card.locator("[data-card-head-line]"));
    const issue = await box(place(card, "issue"));
    const actions = await box(place(card, "actions"));
    expect(issue.y - line.y, "coarse outside phone top padding").toBe(4);
    expect(line.bottom - actions.bottom, "coarse outside phone bottom padding").toBe(0);
  });

  for (const [width, least] of [
    [1024, 5],
    [390, 5],
  ] as const) {
    test(`at ${width} px a finger presses each control of the head over 44 by 44 px, clear of the others`, async ({
      page,
    }) => {
      const card = await open(page, width, "outside");
      const { count, marked, misses, bare } = await card
        .locator("[data-card-head-line]")
        .evaluate((line) => {
          const controls = [...line.querySelectorAll<HTMLElement>("button, a[href], label")].filter(
            (control) =>
              !(control.tagName === "BUTTON" && control.closest("label") !== null) &&
              (matchMedia("(width < 48rem)").matches ||
                control.closest('[data-place="mark"]') === null) &&
              control.getClientRects().length > 0
          );
          const probe = (control: HTMLElement) => {
            const missed: string[] = [];
            const face = control.getBoundingClientRect();
            const across = Math.max(face.width, 44) / 2 - 2;
            const down = Math.max(face.height, 44) / 2 - 2;
            const x = face.x + face.width / 2;
            const y = face.y + face.height / 2;
            for (const [dx, dy] of [
              [-across, -down],
              [across, -down],
              [-across, down],
              [across, down],
            ] as const) {
              const hit = document.elementFromPoint(x + dx, y + dy);
              if (hit === null || !control.contains(hit))
                missed.push(
                  `${control.getAttribute("aria-label") ?? control.textContent} at ${dx},${dy}: ${hit?.outerHTML.slice(0, 120)}`
                );
            }
            return missed;
          };
          const mark = matchMedia("(width < 48rem)").matches
            ? null
            : line.querySelector('[data-place="mark"] label');
          const markMisses: string[] = [];
          if (mark !== null) {
            const face = mark.getBoundingClientRect();
            for (const [x, y, inside] of [
              [face.left - 27, face.top + face.height / 2 - 21, true],
              [face.left - 27, face.top + face.height / 2 + 21, true],
              [face.right - 2, face.top + face.height / 2 - 21, true],
              [face.right - 2, face.top + face.height / 2 + 21, true],
              [face.right + 2, face.top + face.height / 2, false],
            ] as const) {
              const hit = document.elementFromPoint(x, y);
              if ((hit !== null && mark.contains(hit)) !== inside)
                markMisses.push(
                  `mark at ${x - face.left},${y - face.top}: ${hit?.outerHTML.slice(0, 120)}`
                );
            }
          }
          const missed = [...controls.flatMap(probe), ...markMisses];
          const more = line.querySelector<HTMLElement>(
            '[data-place="actions"] [aria-label="More"]'
          );
          const style = document.createElement("style");
          style.textContent = "[data-probe-bare]::before { content: none !important; }";
          document.head.append(style);
          more?.setAttribute("data-probe-bare", "");
          const bareMisses = more === null ? [] : probe(more);
          more?.removeAttribute("data-probe-bare");
          style.remove();
          return {
            count: controls.length,
            marked: line.querySelector('[data-place="mark"] label') !== null,
            misses: missed,
            bare: bareMisses.length,
          };
        });
      expect(count, "the head's controls").toBeGreaterThanOrEqual(least);
      expect(marked, "the head draws its mark").toBe(true);
      expect(bare, "the probe misses a button without its press area").toBeGreaterThan(0);
      expect(misses).toEqual([]);
    });
  }
});

for (const width of [1440, 1024, 390]) {
  test(`a status change moves no place or first action at ${width} px`, async ({ page }) => {
    const card = await open(page, width);
    await windowOfThePage(page, width);
    const room = card.locator("[data-card-badge-room]");
    const issue =
      width === 390 ? card.getByRole("navigation").getByRole("link") : place(card, "issue");
    const locators = [
      issue,
      ...["urgency", "kind", "who", "time", "status", "actions"].map((name) => place(card, name)),
      room,
      card.getByRole("button", { name: "Snooze" }),
      card.getByTestId("card-question"),
    ];
    const before = await Promise.all(locators.map(box));
    expect((await box(card.locator("[data-card-byline]"))).height).toBe(width === 390 ? 36 : 28);
    for (const state of ["Saving…", "Saved", "Could not save", "Rewriting…", "Rewritten", ""]) {
      await page.getByRole("button", { name: "Next state" }).click();
      if (state !== "") await expect(room.getByText(state, { exact: true })).toBeVisible();
      await expect(place(card, "status")).toHaveText("");
      const after = await Promise.all(locators.map(box));
      for (const [index, rect] of after.entries()) {
        const original = before[index];
        if (original === undefined) throw new Error(`Missing original box at index ${index}`);
        for (const edge of ["x", "y", "width", "height"] as const) {
          expect(
            Math.abs(rect[edge] - original[edge]),
            `${state}: ${locators[index]} ${edge}`
          ).toBeLessThanOrEqual(1);
        }
      }
    }
  });
}

test("the rewriting pill starts four pixels past the eight-pixel gap from the time", async ({
  page,
}) => {
  const card = await open(page, 1440, "outside&badge=rewriting");
  const pill = card.getByText("Rewriting…", { exact: true });
  const time = await box(place(card, "time"));
  expect((await box(pill)).x - time.right).toBeCloseTo(12, 0);
  await expect(pill).toHaveCSS("border-top-style", "solid");
  await expect(pill).toHaveCSS("animation-name", "pulse");
});

test("the Rewrite failed pill explains the failure and retries it directly", async ({ page }) => {
  const card = await open(page, 1440, "outside&badge=rewrite-failed");
  const room = card.locator("[data-card-badge-room]");
  await expect(room.getByText("Rewrite failed", { exact: true })).toBeVisible();
  const pill = room.getByRole("button", { name: "Rewrite failed" });
  await expect(pill).toHaveAccessibleDescription(/^The rewrite did not finish\./u);
  await pill.click();
  await expect(actionResult(page)).toHaveText("Retried");
});

test("the Write failed pill takes precedence and opens the reason and Retry", async ({ page }) => {
  const card = await open(page, 1440, "outside&badge=write-failed");
  const room = card.locator("[data-card-badge-room]");
  const pill = room.getByRole("button", { name: "Write failed" });
  await expect(room.getByText("Write failed", { exact: true })).toBeVisible();
  await expect(room.getByText("Rewritten", { exact: true })).toHaveCount(0);
  const retry = page.getByRole("button", { name: "Retry" });
  await expect(retry).toBeHidden();
  await pill.click();
  await expect(pill).toHaveAttribute("aria-expanded", "true");
  await expect(page.getByText("The answer was not recorded.", { exact: true })).toBeVisible();
  await retry.click();
  await expect(actionResult(page)).toHaveText("Retried");
});

test("the wording pill toggles pressed state and question text without moving any other place", async ({
  page,
}) => {
  const card = await open(page, 1440, "outside&badge=toggle");
  const room = card.locator("[data-card-badge-room]");
  const fixed = [room, ...["who", "time", "actions"].map((name) => place(card, name))];
  const before = await Promise.all(fixed.map(box));
  const pill = room.getByRole("button");
  await expect(room.getByText("Rewritten", { exact: true })).toBeVisible();
  await expect(pill).toHaveAccessibleName("Rewritten");
  await expect(pill).toHaveAttribute("aria-pressed", "false");
  await expect(card.getByTestId("card-question")).toHaveText("Does the plan cover this case?");
  await pill.click();
  await expect(pill).toHaveAccessibleName("Original");
  await expect(pill).toHaveAttribute("aria-pressed", "true");
  await expect(card.getByTestId("card-question")).toHaveText("Was this case covered in the plan?");
  expect(await Promise.all(fixed.map(box))).toEqual(before);
  await pill.press("Enter");
  await expect(pill).toHaveAttribute("aria-pressed", "false");
  await expect(card.getByTestId("card-question")).toHaveText("Does the plan cover this case?");
});

test("a typed menu action opens by keyboard and selects the enabled item", async ({ page }) => {
  const card = await open(page, 1440);
  const more = card.getByRole("button", { name: "More" });
  await more.focus();
  await page.keyboard.press("Enter");
  const menu = page.getByRole("menu", { name: "More" });
  await expect(menu.getByRole("menuitem", { name: "Unavailable" })).toHaveAttribute(
    "aria-disabled",
    "true"
  );
  await menu.getByRole("menuitem", { name: "Open page" }).press("Enter");
  await expect(actionResult(page)).toHaveText("Opened page");
  await expect(menu).toBeHidden();
});

test("the empty state keeps its dashed frame, message, and one working action", async ({
  page,
}) => {
  await page.goto("/#card-header");
  const empty = page.getByRole("region", { name: "Results" });
  await expect(empty, "the consumer draws the package EmptyState").toBeVisible({ timeout: 1500 });
  await expect(empty).toHaveAttribute("data-testid", "empty-results");
  await expect(empty).toHaveAttribute("tabindex", "-1");
  await expect(empty).toHaveCSS("border-top-style", "dashed");
  await expect(empty).toHaveCSS("border-top-left-radius", "12px");
  await expect(empty).toHaveCSS("padding-inline-start", "16px");
  await expect(empty).toHaveCSS("padding-block-start", "24px");
  await expect(empty).toHaveCSS("text-align", "center");
  await expect(empty.getByText("No requests yet.")).toHaveAttribute(
    "elementtiming",
    "empty-results"
  );
  for (const [colorScheme, shade] of [
    ["light", 600],
    ["dark", 400],
  ] as const) {
    await page.emulateMedia({ colorScheme });
    const colors = await empty.getByText("No requests yet.").evaluate((message, shade) => {
      const reference = document.createElement("span");
      reference.style.color = `var(--color-slate-${shade})`;
      message.append(reference);
      const actual = getComputedStyle(message).color;
      const expected = getComputedStyle(reference).color;
      reference.remove();
      return { actual, expected };
    }, shade);
    expect(colors.actual, `empty-state text in ${colorScheme} mode`).toBe(colors.expected);
  }
  await expect(empty.getByRole("button")).toHaveCount(1);
  await empty.getByRole("button", { name: "Create request" }).click();
  await expect(actionResult(page)).toHaveText("Created request");
});

const MARK = '[data-place="mark"] label';
const PRIORITY = '[data-place="urgency"] button[aria-haspopup="dialog"]';

async function pressAreas(
  card: Locator,
  first: string,
  second: string,
  probe: "plain" | "widen" | "nudge" = "plain"
) {
  return card.locator("[data-card-head-line]").evaluate(
    (line, probe) => {
      const a = line.querySelector<HTMLElement>(probe.first);
      const b = line.querySelector<HTMLElement>(probe.second);
      if (a === null || b === null)
        return { first: 0, second: 0, both: 0, depth: 0, where: "no parts" };
      const style = document.createElement("style");
      style.textContent =
        "@layer theme { [data-probe-wide]::before { content: '' !important; position: absolute !important; top: -60px !important; right: -60px !important; bottom: -60px !important; left: -60px !important; width: auto !important; height: auto !important; min-width: 0 !important; min-height: 0 !important; translate: none !important; transform: none !important; } [data-probe-bare]::before { content: none !important; } [data-probe-nudge] { translate: -1px -1px !important; } }";
      document.head.append(style);
      if (probe.probe === "widen") a.setAttribute("data-probe-wide", "");
      if (probe.probe === "nudge") b.setAttribute("data-probe-nudge", "");
      const ra = a.getBoundingClientRect();
      const rb = b.getBoundingClientRect();
      const left = Math.floor(Math.min(ra.left, rb.left) - 70);
      const right = Math.ceil(Math.max(ra.right, rb.right) + 70);
      const top = Math.floor(Math.min(ra.top, rb.top) - 70);
      const bottom = Math.ceil(Math.max(ra.bottom, rb.bottom) + 70);
      const cover = (control: HTMLElement, bare: HTMLElement) => {
        bare.setAttribute("data-probe-bare", "");
        const points = new Set<string>();
        for (let x = left; x <= right; x += 1)
          for (let y = top; y <= bottom; y += 1) {
            const hit = document.elementFromPoint(x + 0.5, y + 0.5);
            if (hit !== null && control.contains(hit)) points.add(`${x},${y}`);
          }
        bare.removeAttribute("data-probe-bare");
        return points;
      };
      const ofFirst = cover(a, b);
      const ofSecond = cover(b, a);
      a.removeAttribute("data-probe-wide");
      b.removeAttribute("data-probe-nudge");
      style.remove();
      let both = 0;
      const shared: number[][] = [];
      for (const point of ofFirst)
        if (ofSecond.has(point)) {
          both += 1;
          shared.push(point.split(",").map(Number));
        }
      const span = (values: number[]) =>
        values.length === 0 ? "none" : `${Math.min(...values)}..${Math.max(...values)}`;
      const where = `shared x ${span(shared.map(([x]) => x ?? 0))} y ${span(shared.map(([, y]) => y ?? 0))}; first ${JSON.stringify(ra)}; second ${JSON.stringify(rb)}`;
      const xs = shared.map(([x]) => x ?? 0);
      const ys = shared.map(([, y]) => y ?? 0);
      const depth =
        shared.length === 0
          ? 0
          : Math.min(Math.max(...xs) - Math.min(...xs) + 1, Math.max(...ys) - Math.min(...ys) + 1);
      return { first: ofFirst.size, second: ofSecond.size, both, depth, where };
    },
    { first, second, probe }
  );
}

test("the priority after the mark stands 8 px from the mark, and from the urgency 8 px in a tight head and 4 px past its arrow outside it", async ({
  page,
}) => {
  for (const [width, after] of [
    [600, 4],
    [477, 8],
  ] as const) {
    const card = await open(page, 1440, `outside&cardWidth=${width}`);
    const mark = await box(place(card, "mark").getByRole("checkbox"));
    const faces = await place(card, "urgency")
      .getByRole("button", { name: /^Priority/ })
      .evaluate((node) =>
        [...node.children]
          .filter(
            (child) =>
              child.getClientRects().length > 0 && getComputedStyle(child).position !== "absolute"
          )
          .map((child) => {
            const { x, right } = child.getBoundingClientRect();
            return { x, right };
          })
      );
    const urgency = await box(place(card, "urgency").getByRole("img", { name: /^Urgency/ }));
    expect(
      (faces[0]?.x ?? 0) - mark.right,
      `${width} px: from the mark to the priority`
    ).toBeCloseTo(8, 0);
    expect(
      urgency.x - (faces[faces.length - 1]?.right ?? 0),
      `${width} px: from the priority's last part to the urgency`
    ).toBeCloseTo(after, 0);
  }
});

test.describe("the head's press areas with a finger", () => {
  test.use({ hasTouch: true });

  test("a tap on the priority puts the focus in the search box of its list", async ({ page }) => {
    const card = await open(page, 390, "closed");
    await card.getByRole("button", { name: /Priority level of CORE-1/ }).tap();
    await expect(searchPriorities(page)).toBeFocused();
  });

  for (const width of [1024, 390] as const) {
    test(`at ${width} px the mark's and the priority's press areas do not overlap`, async ({
      page,
    }) => {
      const card = await open(page, width, "outside");
      const areas = await pressAreas(card, MARK, PRIORITY);
      expect(areas.first, "the probe saw the mark's press area").toBeGreaterThan(0);
      expect(areas.second, "the probe saw the priority's press area").toBeGreaterThan(0);
      const widened = await pressAreas(card, MARK, PRIORITY, "widen");
      expect(
        widened.depth,
        "the probe sees an overlap once the mark's area is widened"
      ).toBeGreaterThan(1);
      const nudged = await pressAreas(card, MARK, PRIORITY, "nudge");
      expect(
        nudged.depth,
        `the probe sees a 1 px overlap once the priority moves 1 px toward the mark: ${nudged.where}`
      ).toBeGreaterThan(1);
      expect(
        areas.depth,
        `how deep both press areas cover the same points, past the one line where touching areas both take the hit: ${areas.where}`
      ).toBeLessThanOrEqual(1);
    });
  }

  test("a priority after the mark starts its press area at its own left edge, and a priority without a mark keeps it centred", async ({
    page,
  }) => {
    for (const [query, fromEdge] of [
      ["&cardWidth=1000", true],
      ["&cardWidth=477", true],
      ["&cardWidth=1000&host=pane", false],
    ] as const) {
      const card = await open(page, 1440, `outside${query}`);
      const area = await place(card, "urgency")
        .getByRole("button", { name: /^Priority/ })
        .evaluate((node) => {
          const before = getComputedStyle(node, "::before");
          return { left: before.left, translate: before.translate };
        });
      if (fromEdge) {
        expect(area.left, `${query}: the press area's left`).toBe("0px");
        expect(area.translate.split(" ")[0], `${query}: the press area's shift`).toMatch(
          /^0(px)?$/
        );
      } else {
        expect(area.left, `${query}: the press area's left`).not.toBe("0px");
      }
    }
  });

  test("More, Pin and Snooze are at least 44 px wide, and 36 px in a tight head", async ({
    page,
  }) => {
    for (const [width, names, exact] of [
      [600, ["Snooze", "Pin", "More"], false],
      [591, ["Snooze", "More"], true],
    ] as const) {
      const card = await open(page, 1440, `outside&host=conversation&cardWidth=${width}`);
      for (const name of names) {
        const drawn = (await box(place(card, "actions").getByRole("button", { name, exact: true })))
          .width;
        if (exact) expect(drawn, `${name} at ${width} px`).toBe(36);
        else expect(drawn, `${name} at ${width} px`).toBeGreaterThanOrEqual(44);
      }
    }
  });
});
