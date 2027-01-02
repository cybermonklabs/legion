import { expect, type Locator, type Page, test } from "@playwright/test";

async function open(page: Page, width: number, query = "") {
  await page.setViewportSize({ width, height: 900 });
  await page.goto(`/?${query}#card-header`);
  const card = page.getByRole("article", { name: "Example ask" });
  await expect(
    card.locator("[data-card-head]"),
    "the consumer draws the package CardHeader"
  ).toBeVisible({ timeout: 1500 });
  await page.evaluate(() => document.fonts.ready);
  return card;
}

interface Box {
  readonly x: number;
  readonly y: number;
  readonly width: number;
  readonly height: number;
  readonly right: number;
  readonly bottom: number;
}

async function box(locator: Locator): Promise<Box> {
  await expect(locator).toBeVisible();
  return locator.evaluate((node) => {
    const { x, y, width, height, right, bottom } = node.getBoundingClientRect();
    return { x, y, width, height, right, bottom };
  });
}

const place = (card: Locator, name: string) => card.locator(`[data-place="${name}"]`);
const headOf = (card: Locator) => card.locator("[data-card-head]");
const issueName =
  "CORE-1 Review the plan and validate its evidence before opening the pull request";
const actionResult = (page: Page) => page.getByTestId("card-action-result");
const priorityOf = (card: Locator) => place(card, "priority").getByRole("button");
const snoozeOf = (card: Locator) => place(card, "snooze").getByRole("button");
const moreOf = (card: Locator) => place(card, "more").getByRole("button", { name: "More" });

const HEAD_ORDER = [
  "mark",
  "priority",
  "urgency",
  "status",
  "replied",
  "issue",
  "assign",
  "snooze",
  "dismiss",
  "pin",
  "more",
  "kind",
];
const IN_PANE = "&place=pane&unmarked";
const IN_READING_VIEW = "place=reading&issue=none&unmarked";

async function drawnParts(card: Locator) {
  return headOf(card).evaluate((head, order) => {
    const of = (node: Element | null | undefined) => {
      if (node == null || node.getClientRects().length === 0) return [];
      const { x, y, width, height, right, bottom } = node.getBoundingClientRect();
      return [{ x, y, width, height, right, bottom }];
    };
    return order.flatMap((name) => {
      const part = head.querySelector(`[data-place="${name}"]`);
      const own =
        part !== null && getComputedStyle(part).display === "contents"
          ? part.firstElementChild
          : part;
      return of(own).map((rect) => ({ name, ...rect }));
    });
  }, HEAD_ORDER);
}

for (const [width, query, what] of [
  [1440, "", "the card's head"],
  [1440, "&cardWidth=703", "a 703 px card's head"],
  [1024, "", "the card's head"],
  [768, "", "the card's head"],
  [1440, "&flow=line&dismiss", "a comment thread's head"],
  [1440, IN_PANE, "the reading pane's head"],
] as const) {
  test(`at ${width} px ${what} is one 44 px line in the card's order, its controls 28 px high`, async ({
    page,
  }) => {
    const card = await open(page, width, query);
    const line = await box(headOf(card));
    expect(line.height).toBe(44);
    const parts = await drawnParts(card);
    const widths = JSON.stringify(parts.map(({ name, x, width }) => ({ name, x, width })));
    expect(parts.map(({ name }) => name)).toEqual(
      expect.arrayContaining(["priority", "urgency", "status", "issue", "snooze", "more", "kind"])
    );
    let bottom = line.y;
    let right = line.x;
    for (const part of parts) {
      expect(part.y, `${part.name} is on the head's line`).toBeGreaterThanOrEqual(line.y);
      expect(part.bottom, `${part.name} is on the head's line`).toBeLessThanOrEqual(line.bottom);
      expect(part.x, `${part.name} follows the part before it: ${widths}`).toBeGreaterThanOrEqual(
        right - (part.name === "priority" || part.name === "urgency" ? 0.5 : 0)
      );
      right = part.right;
      bottom = Math.max(bottom, part.bottom);
    }
    expect(line.right - right, "the kind ends the line").toBeCloseTo(16, 0);
    for (const name of ["priority", "assign", "snooze", "dismiss", "pin", "more"]) {
      for (const button of await place(card, name).getByRole("button").all())
        await expect(button).toHaveCSS("height", "28px");
    }
    await expect(place(card, "issue").getByRole("link")).toHaveCSS("height", "28px");
  });
}

const LIMITS: readonly {
  readonly rule: string;
  readonly rem: number;
  readonly query?: string;
  readonly drawn: (card: Locator, full: boolean) => Promise<void>;
}[] = [
  {
    rule: "the replied chip keeps its words, and is the agent's mark below",
    rem: 72,
    drawn: async (card, full) => {
      const chip = place(card, "replied");
      await expect(chip.getByText("Rae replied", { exact: true })).toHaveCSS(
        "position",
        full ? "static" : "absolute"
      );
      await expect(chip.locator('[data-sign="agent"]')).toBeVisible({ visible: !full });
    },
  },
  {
    rule: "Assign to me stands in the head",
    rem: 64,
    drawn: async (card, full) => {
      await expect(place(card, "assign")).toBeVisible({ visible: full });
    },
  },
  {
    rule: "the kind keeps its word, and is its mark alone below",
    rem: 51,
    drawn: async (card, full) => {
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
    drawn: async (card, full) => {
      await expect(snoozeOf(card)).toHaveAccessibleName("Snooze Ship it?");
      await expect(snoozeOf(card).getByText("Snooze", { exact: true })).toHaveCSS(
        "position",
        full ? "static" : "absolute"
      );
      await expect(snoozeOf(card).locator('[data-icon="clock"]')).toBeVisible();
    },
  },
  {
    rule: "a snoozed head keeps the snooze's date, and drops it below",
    rem: 36,
    query: "&snooze=cleared",
    drawn: async (card, full) => {
      await expect(
        place(card, "snooze").getByText("Snoozed until you clear it", { exact: true })
      ).toHaveCSS("position", full ? "static" : "absolute");
    },
  },
  {
    rule: "Pin stands in the head",
    rem: 37,
    drawn: async (card, full) => {
      await expect(place(card, "pin")).toBeVisible({ visible: full });
    },
  },
  {
    rule: "the head keeps 8 px gaps and the arrows of its lists, and goes tight below",
    rem: 37,
    drawn: async (card, full) => {
      const gap = full ? "8px" : "4px";
      for (const name of ["controls", "status", "kind"])
        await expect(place(card, name)).toHaveCSS("column-gap", gap);
      for (const list of [priorityOf(card), snoozeOf(card)])
        await expect(list.locator('[data-icon="chevron-down"]')).toBeVisible({ visible: full });
      if (!full) {
        await expect(snoozeOf(card)).toHaveCSS("width", "28px");
        await expect(moreOf(card)).toHaveCSS("width", "28px");
      }
    },
  },
];

for (const { rule, rem, query = "", drawn } of LIMITS) {
  test(`from ${rem} rem of head ${rule}`, async ({ page }) => {
    for (const [width, full] of [
      [rem * 16, true],
      [rem * 16 - 1, false],
    ] as const) {
      const card = await open(page, 1440, `cardWidth=${width}${query}`);
      expect((await box(headOf(card))).width).toBe(width);
      await drawn(card, full);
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
  ["in the reading pane", IN_PANE, 0.3],
] as const;

for (const [head, query, share, host] of WIDEST_HEADS.flatMap(([head, query]) =>
  HEAD_HOSTS.map(([host, hostQuery, share]) => [head, `${query}${hostQuery}`, share, host] as const)
)) {
  test(`at 477 px ${head} ${host} is one line inside the head, its parts apart, its key whole and the issue ${share * 100}% of the head`, async ({
    page,
  }) => {
    const width = 477;
    const card = await open(page, 1440, `cardWidth=${width}${query}`);
    const line = await box(headOf(card));
    const parts = await drawnParts(card);
    const widths = JSON.stringify(
      parts.map(({ name, x, width }) => ({ name, x, width: Math.round(width * 10) / 10 }))
    );
    let right = line.x;
    for (const part of parts) {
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
      .toBeLessThanOrEqual(line.right - 15.5);
    const issue = parts.find((part) => part.name === "issue");
    expect
      .soft(issue?.width ?? 0, `the issue's key and title: ${widths}`)
      .toBeGreaterThanOrEqual(width * share);
    const key = await box(place(card, "issue").locator("[data-card-issue-key]"));
    expect
      .soft(key.right, `the issue's key is never cut: ${widths}`)
      .toBeLessThanOrEqual((issue?.right ?? 0) + 0.5);
  });
}

test("on a phone the mark and the issue have a line of their own, the kind at its end, and the controls follow below in the card's order", async ({
  page,
}) => {
  const card = await open(page, 390);
  const line = await box(headOf(card));
  const issue = await box(place(card, "issue"));
  const mark = await box(place(card, "mark").getByRole("checkbox"));
  const link = await box(place(card, "issue").getByRole("link", { name: issueName }));
  const kind = await box(place(card, "kind"));
  expect(mark.y).toBeGreaterThanOrEqual(issue.y);
  expect(mark.bottom).toBeLessThanOrEqual(issue.bottom);
  expect(mark.right, "the mark comes before the issue").toBeLessThanOrEqual(link.x);
  expect(kind.x, "the kind ends the issue's line").toBeGreaterThanOrEqual(issue.right);
  expect(kind.y + kind.height / 2).toBeCloseTo(issue.y + issue.height / 2, 0);
  let previous: Box | undefined;
  for (const name of ["priority", "urgency", "status", "replied", "snooze", "more"]) {
    const part = await box(place(card, name));
    expect(part.y, `${name} is below the issue`).toBeGreaterThanOrEqual(issue.bottom);
    if (previous !== undefined)
      expect(
        part.x >= previous.right - 0.5 || part.y >= previous.bottom,
        `${name} follows the part before it in reading order`
      ).toBe(true);
    previous = part;
  }
  for (const name of ["assign", "pin"]) await expect(place(card, name)).toBeHidden();
  const controls = await box(place(card, "controls"));
  expect(issue.y - line.y, "the room over the two lines").toBe(4);
  expect(line.bottom - controls.bottom, "the room under the two lines").toBe(0);
});

test("under the strip of a phone's reading view the head is one 36 px line with its controls before the kind", async ({
  page,
}) => {
  const card = await open(page, 390, IN_READING_VIEW);
  const line = await box(headOf(card));
  expect(line.height).toBe(36);
  let right = line.x;
  for (const part of await drawnParts(card)) {
    expect(part.y, `${part.name} is on the line`).toBeGreaterThanOrEqual(line.y);
    expect(part.bottom, `${part.name} is on the line`).toBeLessThanOrEqual(line.bottom);
    expect(part.x, `${part.name} clears the part before it`).toBeGreaterThanOrEqual(right - 0.5);
    right = part.right;
  }
  await expect(card.getByRole("link", { name: issueName })).toHaveCount(0);
  const snoozed = place(card, "snooze").getByText("Snoozed: Until you clear it", { exact: true });
  await expect(snoozed).toHaveCount(0);
  const kind = await box(place(card, "kind"));
  await snoozeOf(card).click();
  await expect(snoozed).toBeVisible();
  expect(await box(place(card, "kind"))).toEqual(kind);
  expect((await box(headOf(card))).height).toBe(36);
});

for (const [width, moves] of [
  [1440, false],
  [390, true],
] as const) {
  test(`at ${width} px the first line of the pane's head stays in view while the page scrolls${moves ? ", and the line of controls leaves with the card" : ""}`, async ({
    page,
  }) => {
    const card = await open(page, width, IN_PANE);
    await card.evaluate((node) => {
      node.style.height = "3000px";
    });
    const kind = place(card, "kind");
    const beside = (await box(kind)).y - (await box(card)).y;
    await card.evaluate((node) => scrollBy(0, node.getBoundingClientRect().y + 600));
    await expect.poll(async () => (await box(card)).y).toBeLessThan(0);
    expect((await box(kind)).y).toBe(beside);
    await expect(place(card, "issue").getByRole("link")).toBeInViewport();
    if (moves) await expect(moreOf(card)).not.toBeInViewport();
    else await expect(moreOf(card)).toBeInViewport({ ratio: 1 });
  });
}

test("issue title only cuts at a whole word, with its full accessible and hover name", async ({
  page,
}) => {
  const card = await open(page, 390);
  const link = place(card, "issue").getByRole("link", { name: issueName });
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
});

test("the issue glyph is beside the record word and the head reserves no extra status width", async ({
  page,
}) => {
  const card = await open(page, 1440, "head=settled");
  const status = place(card, "status");
  const glyph = status.getByRole("img", { name: "Todo" });
  const word = status.getByText("Answered", { exact: true });
  await expect(place(card, "issue").getByRole("img")).toHaveCount(0);
  const [room, mark, text] = await Promise.all([box(status), box(glyph), box(word)]);
  expect(text.x - mark.right).toBe(8);
  expect(room.width, "record status uses its content width").toBeCloseTo(
    mark.width + text.width + 8,
    0
  );
});

test("the priority is a list's button on an open and on a settled card, and the urgency is the open card's named word", async ({
  page,
}) => {
  let card = await open(page, 1440);
  await expect(priorityOf(card)).toHaveAccessibleName("Priority of CORE-1 P1");
  await expect(priorityOf(card)).toHaveAttribute("aria-haspopup", "listbox");
  await expect(place(card, "urgency")).toHaveAccessibleName("Urgency: High");
  await priorityOf(card).press("Enter");
  await expect(actionResult(page)).toHaveText("Priority list");
  card = await open(page, 1440, "head=settled&level=none");
  await expect(place(card, "urgency")).toHaveCount(0);
  await expect(priorityOf(card).locator('[data-icon="chevron-down"]')).toHaveCount(0);
  await expect(priorityOf(card)).toHaveAccessibleName("Priority of CORE-1 No priority");
  await priorityOf(card).press("Enter");
  await expect(actionResult(page)).toHaveText("Priority list");
});

test("an inherited priority names its source beside it, and the source is the next stop of the keyboard", async ({
  page,
}) => {
  const card = await open(page, 1440, "level=0&inherited");
  const source = place(card, "priority").getByRole("link", { name: "CORE-2" });
  await expect(place(card, "priority")).toHaveText(/P0 · from CORE-2$/u);
  await expect(source).toHaveAttribute("href", "#core-parent");
  await priorityOf(card).focus();
  await page.keyboard.press("Tab");
  await expect(source).toBeFocused();
});

test("a head without an issue keeps its controls and ends with the kind's mark and word, and a head without a kind draws no empty frame", async ({
  page,
}) => {
  const card = await open(page, 1440, "issue=none&unmarked");
  const kind = place(card, "kind");
  await expect(kind.locator('[data-kind-mark] [data-sign="question"]')).toBeVisible();
  const glyph = await box(kind.locator("[data-kind-mark]"));
  const word = await box(kind.getByText("Question"));
  expect(word.x - glyph.right).toBe(8);
  expect((await box(headOf(card))).right).toBeCloseTo(word.right + 16, 0);
  await expect(moreOf(card)).toBeVisible();
  const bare = await open(page, 1440, "issue=none&unmarked&kind=none");
  await expect(priorityOf(bare)).toBeVisible();
  await expect(bare.locator("[data-kind-mark]")).toHaveCount(0);
});

for (const [what, query, keyed] of [
  ["a marked card's", "", true],
  ["an unmarked card's", "&unmarked", true],
  ["a document's", "&issue=document", false],
] as const) {
  test(`on a phone the kind keeps its word only where half the head stays for the title: ${what} approval`, async ({
    page,
  }) => {
    const card = await open(page, 767, `kind=approval&cardWidth=600${query}`);
    const kind = place(card, "kind");
    const word = kind.getByText("Approval request", { exact: true });
    await expect(word).toHaveCSS("position", "static");
    const issue = place(card, "issue");
    const beside = keyed
      ? (await box(issue.locator("[data-card-issue-title]"))).x - (await box(issue)).x
      : 0;
    await card.evaluate((node) => {
      node.style.width = "591px";
    });
    const kindWidth = (await box(kind)).width;
    const sides = 24;
    const minimum = Math.ceil(keyed ? 2 * (kindWidth + beside + 8 + sides) : 2 * kindWidth + sides);
    for (const [offset, position] of [
      [-4, "absolute"],
      [4, "static"],
    ] as const) {
      const width = minimum + offset;
      await card.evaluate((node, width) => {
        node.style.width = `${width}px`;
      }, width);
      expect((await box(headOf(card))).width).toBe(width);
      await expect
        .soft(word, `kind word at ${width} px (boundary ${minimum} px)`)
        .toHaveCSS("position", position);
    }
  });
}

for (const width of [1440, 390]) {
  test(`at ${width} px the note of a refused write lies over the card: nothing in the card moves when it goes, and its buttons act`, async ({
    page,
  }) => {
    const card = await open(page, width, "refused");
    const note = place(card, "note");
    await expect(note.getByRole("alert")).toContainText("Could not snooze Ship it?");
    const question = card.getByTestId("card-question");
    const parts = () =>
      Promise.all([headOf(card), place(card, "controls"), moreOf(card), question].map(box));
    const before = await parts();
    const frame = await box(card);
    const over = await box(note);
    expect(over.width, "the note is drawn").toBeGreaterThan(100);
    expect(over.x).toBeGreaterThanOrEqual(frame.x);
    expect(over.right).toBeLessThanOrEqual(frame.right);
    expect(over.y).toBeGreaterThanOrEqual(frame.y);
    expect(over.bottom).toBeLessThanOrEqual(frame.bottom);
    await note.getByRole("button", { name: "Retry" }).click();
    await expect(actionResult(page)).toHaveText("Retried");
    await note.getByRole("button", { name: "Discard" }).click();
    await expect(note).toBeHidden();
    expect(await parts()).toEqual(before);
  });
}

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

const MARK = '[data-place="mark"] button';
const PRIORITY = '[data-place="priority"] button[aria-haspopup="listbox"]';

async function pressAreas(
  card: Locator,
  first: string,
  second: string,
  probe: "plain" | "widen" | "nudge" = "plain"
) {
  return headOf(card).evaluate(
    (line, probe) => {
      const a = line.querySelector<HTMLElement>(probe.first);
      const b = line.querySelector<HTMLElement>(probe.second);
      if (a === null || b === null)
        return { first: 0, second: 0, both: 0, depth: 0, where: "no parts" };
      const style = document.createElement("style");
      style.textContent =
        "@layer theme { [data-probe-wide]::before { content: '' !important; position: absolute !important; top: -60px !important; right: -60px !important; bottom: -60px !important; left: -60px !important; width: auto !important; height: auto !important; min-width: 0 !important; min-height: 0 !important; translate: none !important; transform: none !important; } [data-probe-bare], [data-probe-bare] * { pointer-events: none !important; } [data-probe-nudge] { translate: -24px -24px !important; } }";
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

test.describe("the head's press areas with a finger", () => {
  test.use({ hasTouch: true });

  test("a phone card keeps four pixels above and none below its two lines", async ({ page }) => {
    const card = await open(page, 390);
    expect(await page.evaluate(() => matchMedia("(pointer: coarse)").matches)).toBe(true);
    const line = await box(headOf(card));
    expect((await box(place(card, "issue"))).y - line.y).toBe(4);
    expect(line.bottom - (await box(place(card, "controls"))).bottom).toBe(0);
  });

  for (const [width, line, controls] of [
    [1280, 44, 28],
    [1024, 44, 28],
    [820, 44, 28],
    [390, 124, 36],
  ] as const) {
    test(`at ${width} px by finger the head is ${line} px high and its controls ${controls} px`, async ({
      page,
    }) => {
      const card = await open(page, width);
      expect((await box(headOf(card))).height).toBe(line);
      for (const name of ["priority", "assign", "snooze", "pin", "more"]) {
        for (const button of await place(card, name).getByRole("button").all())
          await expect(button, name).toHaveCSS("height", `${controls}px`);
      }
      await expect(place(card, "issue").getByRole("link")).toHaveCSS("height", `${controls}px`);
    });
  }

  for (const [width, query] of [
    [1280, ""],
    [1024, ""],
    [820, ""],
    [390, ""],
    [1024, IN_PANE],
    [390, IN_PANE],
    [390, IN_READING_VIEW],
  ] as const) {
    test(`at ${width} px${query === "" ? "" : ` with ${query}`} a finger presses each control of the head over 44 by 44 px, clear of the others`, async ({
      page,
    }) => {
      const card = await open(page, width, query);
      const { count, misses, bare } = await headOf(card).evaluate((line) => {
        const phone = matchMedia("(width < 48rem)").matches;
        const controls = [...line.querySelectorAll<HTMLElement>("button, a[href]")].filter(
          (control) =>
            control.closest('[data-place="mark"]') === null && control.getClientRects().length > 0
        );
        const probe = (control: HTMLElement) => {
          const missed: string[] = [];
          const face = control.getBoundingClientRect();
          const across = Math.max(face.width, 44) / 2 - 2;
          const down = Math.max(face.height, 44) / 2 - 2;
          const top = Number.parseFloat(getComputedStyle(control, "::before").top);
          const x = face.x + face.width / 2;
          const y = face.y + (Number.isNaN(top) ? face.height / 2 : top);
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
        const mark = phone ? null : line.querySelector('[data-place="mark"] button');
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
        const more = line.querySelector<HTMLElement>('[data-place="more"] button');
        const style = document.createElement("style");
        style.textContent = "[data-probe-bare]::before { content: none !important; }";
        document.head.append(style);
        more?.setAttribute("data-probe-bare", "");
        const bareMisses = more === null ? [] : probe(more);
        more?.removeAttribute("data-probe-bare");
        style.remove();
        return { bare: bareMisses.length, count: controls.length, misses: missed };
      });
      expect(count, "the head's controls").toBeGreaterThanOrEqual(3);
      expect(bare, "the probe misses a button without its press area").toBeGreaterThan(0);
      expect(misses).toEqual([]);
    });
  }

  for (const width of [1024, 390] as const) {
    test(`at ${width} px the mark's and the priority's press areas do not overlap`, async ({
      page,
    }) => {
      const card = await open(page, width);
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
        `the probe sees an overlap once the priority moves 24 px toward the mark: ${nudged.where}`
      ).toBeGreaterThan(1);
      expect(
        areas.depth,
        `how deep both press areas cover the same points, past the one line where touching areas both take the hit: ${areas.where}`
      ).toBeLessThanOrEqual(1);
    });
  }

  test("More, Pin and Snooze are at least 44 px wide, and 36 px in a tight head", async ({
    page,
  }) => {
    for (const [width, names, exact] of [
      [600, ["snooze", "pin", "more"], false],
      [591, ["snooze", "more"], true],
    ] as const) {
      const card = await open(page, 1440, `cardWidth=${width}`);
      for (const name of names) {
        const drawn = (await box(place(card, name).getByRole("button"))).width;
        if (exact) expect(drawn, `${name} at ${width} px`).toBe(36);
        else expect(drawn, `${name} at ${width} px`).toBeGreaterThanOrEqual(44);
      }
    }
  });
});

const SNOOZES = ["Snoozing", "Snoozed", "Un-snoozing"];
const CHANGES = [
  ["Rewriting", "Rewriting…"],
  ["Rewritten", "Rewritten"],
  ["Original", "Original"],
  ["Rewrite failed", "Rewrite failed"],
  ["Snoozing", "Snoozing…"],
  ["Snoozed", "Un-snooze"],
  ["Un-snoozing", "Un-snoozing…"],
  ["Not snoozed", "Could not snooze Ship it?"],
  ["Saved", "Snooze"],
] as const;
const PLACES_OF_CARD = [
  "issue",
  "urgency",
  "kind",
  "who",
  "time",
  "status",
  "actions",
  "priority",
  "replied",
  "assign",
  "snooze",
  "dismiss",
  "pin",
  "more",
] as const;

type Edges = Readonly<Record<"bottom" | "left" | "right" | "top", number>>;

async function placesOf(card: Locator): Promise<Readonly<Record<string, Edges>>> {
  return card.evaluate((root, names) => {
    const from = root.getBoundingClientRect();
    const parts: [string, Element | null][] = [
      ...names.map((name): [string, Element | null] => [
        name,
        root.querySelector(`[data-place="${name}"]`),
      ]),
      ["the badge's room", root.querySelector("[data-card-badge-room]")],
      ["the question", root.querySelector('[data-testid="card-question"]')],
    ];
    return Object.fromEntries(
      parts.flatMap(([name, part]) => {
        if (part === null || part.getClientRects().length === 0) return [];
        const { bottom, left, right, top } = part.getBoundingClientRect();
        const edges = {
          bottom: bottom - from.top,
          left: left - from.left,
          right: right - from.left,
          top: top - from.top,
        };
        return [[name, edges]];
      })
    );
  }, PLACES_OF_CARD);
}

function movedEdges(
  before: Readonly<Record<string, Edges>>,
  after: Readonly<Record<string, Edges>>
): readonly string[] {
  return [...new Set([...Object.keys(before), ...Object.keys(after)])].flatMap((name) => {
    const [was, is] = [before[name], after[name]];
    if (was === undefined || is === undefined) return [`${name} drawn`];
    return (["bottom", "left", "right", "top"] as const)
      .filter((edge) => Math.abs(was[edge] - is[edge]) > 1)
      .map((edge) => `${name} ${edge}`);
  });
}

for (const { grows, width } of [
  {
    grows: ["issue right", "actions left", "assign left", "assign right", "snooze left"],
    width: 1440,
  },
  { grows: ["issue right", "actions left", "snooze left"], width: 1024 },
  { grows: [], width: 390 },
]) {
  test(`a change of state moves no other place of the card at ${width} px`, async ({ page }) => {
    const card = await open(page, width, "dismiss");
    await expect(place(card, "assign")).toBeVisible({ visible: width === 1440 });
    const before = await placesOf(card);
    expect(Object.keys(before)).toEqual(
      expect.arrayContaining(["issue", "urgency", "kind", "who", "time", "status", "actions"])
    );
    const moved: Record<string, readonly string[]> = {};
    for (const [change, words] of CHANGES) {
      await page.getByRole("button", { name: "Next change" }).click();
      await expect(page.getByRole("status", { name: "Change" })).toHaveText(change);
      await expect(
        card.getByText(words, { exact: words !== CHANGES[7][1] }).first()
      ).toBeAttached();
      moved[change] = movedEdges(before, await placesOf(card));
    }
    expect(moved).toEqual(
      Object.fromEntries(CHANGES.map(([change]) => [change, SNOOZES.includes(change) ? grows : []]))
    );
  });
}
