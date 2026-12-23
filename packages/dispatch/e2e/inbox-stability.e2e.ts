/** @stack real rows move because writes land elsewhere and arrive live under the reader's hand */
import type { Ask, Issue } from "../web/src/api/types";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  getAsk,
  patchIssue,
} from "./api";
import { askCard, centreRow, inboxRow, listScrollTop, selectedRow } from "./inbox-pane";
import { inboxAnswerAsks, inboxRead } from "./pick-writes";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const session = {
  actor: {
    kind: "session" as const,
    id: "e2e-session",
    origin: { session_title: "e2e-session-title", tmux: "dispatch:1.2" },
  },
  as: "agent" as const,
};

const TITLES = [
  "Anchor",
  "Bridge",
  "Cedar",
  "Dune",
  "Ember",
  "Fjord",
  "Glass",
  "Harbor",
  "Island",
  "Jetty",
  "Kelp",
  "Lantern",
  "Marsh",
  "Nectar",
  "Obsidian",
  "Prairie",
  "Quartz",
  "Ridge",
  "Summit",
  "Thicket",
];

interface SeededAsk {
  ask: Ask;
  issue: Issue;
}

async function seedAsks(prefix: string, count: number, from = 0): Promise<SeededAsk[]> {
  const issues = await Promise.all(
    Array.from({ length: count }, (_value, index) => {
      const title = TITLES[from + index];
      if (title === undefined) throw new Error("out of issue titles");
      return createIssue({ project: "CORE", title });
    })
  );
  const asks: SeededAsk[] = [];
  for (const [index, issue] of issues.entries()) {
    asks.push({
      ask: await createAsk(
        issue.key,
        {
          options: [{ label: "Ship" }, { label: "Hold" }],
          question: `${prefix} ask ${index + 1}`,
        },
        session
      ),
      issue,
    });
  }
  return asks;
}

function askAtRow(asks: SeededAsk[], fromTop: number): SeededAsk {
  const ask = asks[asks.length - 1 - fromTop];
  if (ask === undefined) throw new Error("ask missing");
  return ask;
}

async function topOf(locator: Locator): Promise<number> {
  await expect(locator).toBeVisible();
  // The wait above drew the row, and a drawn element has a box, so the box is there.
  const box = await locator.boundingBox();
  if (box === null) throw new Error("row has no box");
  return box.y;
}

async function nextFrame(page: Page): Promise<void> {
  await page.evaluate(async () => {
    const frame = Promise.withResolvers<void>();
    requestAnimationFrame(() => frame.resolve());
    await frame.promise;
  });
}

async function rowAtCentre(page: Page): Promise<string | null> {
  return page.evaluate(() => {
    const list = document.querySelector<HTMLElement>('[data-testid="inbox-list"]');
    const root = list?.firstElementChild;
    if (list === null || !(root instanceof HTMLElement)) return null;
    const rect = root.getBoundingClientRect();
    const box = list.scrollHeight > list.clientHeight ? list.getBoundingClientRect() : null;
    const top = Math.max(rect.top, box === null ? 0 : box.top);
    const bottom = Math.min(rect.bottom, box === null ? window.innerHeight : box.bottom);
    return (
      document
        .elementFromPoint(rect.left + rect.width / 2, (top + bottom) / 2)
        ?.closest("[data-inbox-row]")
        ?.getAttribute("data-inbox-row") ?? null
    );
  });
}

const BOTH_SECTIONS_ROWS = 16;
async function seedBothSections() {
  await createProject({ key: "CORE", name: "Core" });
  const waiting = await seedAsks("Yours", 12);
  const target = waiting[2];
  if (target === undefined) throw new Error("target ask missing");
  await Promise.all(
    (await seedAsks("Theirs", 4, 12)).map(({ ask, issue }) =>
      createComment(issue.key, { ask_id: ask.id, body: "Clarify first." })
    )
  );
  return target;
}

async function leaveRow(page: Page): Promise<void> {
  await page.keyboard.press("Escape");
  await page.keyboard.press("j");
}

const WAITING_ON_INBOX = "/?group=waiting-on";

test("a row being typed into keeps its draft when an agent's progress note flips its turn, and holds its place only while the reader's hand is on it", async ({
  browser,
}) => {
  const target = await seedBothSections();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(WAITING_ON_INBOX);
    await expect(page.locator("[data-inbox-row]")).toHaveCount(BOTH_SECTIONS_ROWS);
    const row = inboxRow(page, target.ask.id);
    await expect(row).toHaveAttribute("data-inbox-section", "human");
    await centreRow(row);
    const field = (await askCard(page, target.ask.id)).getByLabel("Ask a question back");
    await field.click();
    await field.fill("Ship it once the audit lands");
    const scrolled = await listScrollTop(page);

    await createComment(
      target.issue.key,
      { ask_id: target.ask.id, body: "Checking the audit now.", turn: "agent" },
      session
    );

    await expect(page.getByTestId(`turn-${target.ask.id}`)).toHaveText(
      "Waiting on e2e-session-title"
    );
    await expect(field).toHaveValue("Ship it once the audit lands");
    await expect(field).toBeFocused();
    await expect(row).toHaveAttribute("data-inbox-section", "agent");
    expect(Math.abs((await listScrollTop(page)) - scrolled)).toBeLessThanOrEqual(2);
  } finally {
    await alice.close();
  }
});

test("the reader's own Ask back leaves the view still and holds the row only where their hand is", async ({
  browser,
}) => {
  const target = await seedBothSections();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(WAITING_ON_INBOX);
    await expect(page.locator("[data-inbox-row]")).toHaveCount(BOTH_SECTIONS_ROWS);
    const row = inboxRow(page, target.ask.id);
    await expect(row).toHaveAttribute("data-inbox-section", "human");
    await centreRow(row);
    const card = await askCard(page, target.ask.id);
    const field = card.getByLabel("Ask a question back");
    await field.click();
    await field.fill("Ship what, exactly?");
    const askBack = card.locator("[data-ask-action]");
    await expect(askBack).toHaveText("Ask back");
    await askBack.hover();
    const scrolled = await listScrollTop(page);
    expect(scrolled).toBeGreaterThan(0);

    await askBack.click();
    await expect(
      card.getByTestId(`thread-${target.ask.id}`).getByText("Ship what, exactly?")
    ).toBeVisible();
    await expect.poll(() => getAsk(target.ask.id)).toMatchObject({ ask: { waiting_on: "agent" } });
    await expect(page.getByTestId(`turn-${target.ask.id}`)).toHaveText(
      "Waiting on e2e-session-title"
    );

    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", target.ask.id);
    await expect(row).toHaveAttribute("data-inbox-section", "agent");
    expect(Math.abs((await listScrollTop(page)) - scrolled)).toBeLessThanOrEqual(2);
  } finally {
    await alice.close();
  }
});

test("the row at the viewport centre stays put when a P0 ask arrives above it", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const asks = await seedAsks("Queue", 16);
  const sixth = asks[5];
  if (sixth === undefined) throw new Error("sixth ask missing");

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(16);
    const row = inboxRow(page, sixth.ask.id);
    await centreRow(row);
    const before = await topOf(row);
    expect(before).toBeGreaterThan(0);

    const urgent = await createIssue({ project: "CORE", title: "Meridian" });
    await patchIssue(urgent.key, { priority: 0 });
    const p0 = await createAsk(urgent.key, { question: "Urgent ask" }, session);

    const arrived = inboxRow(page, p0.id);
    await expect(arrived).toBeAttached();
    await expect(page.locator("[data-inbox-row]")).toHaveCount(17);
    expect(await topOf(arrived)).toBeLessThan(before);
    expect(Math.abs((await topOf(row)) - before)).toBeLessThanOrEqual(2);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a twenty-row Inbox seeded ask by ask, two answers and two scroll-and-measure
test("the row under the pointer stays put when a row above it is answered elsewhere, and is let go once the pointer leaves the list", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const asks = await seedAsks("Queue", 20);
  const above = askAtRow(asks, 4);
  const centreAsk = askAtRow(asks, 9);
  const between = askAtRow(asks, 10);
  const held = askAtRow(asks, 11);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(20);
    const row = inboxRow(page, held.ask.id);
    await centreRow(row);
    await expect(row).toBeVisible();
    // The wait above drew the row, and a drawn element has a box, so the box is there.
    const box = await row.boundingBox();
    if (box === null) throw new Error("row has no box");
    await page.mouse.move(box.x + box.width / 2, box.y + 8);
    const before = box.y;

    await answerAsk(
      above.ask.id,
      { expected_edited_at: null, selected: ["Ship"], text: "" },
      { login: "bob" }
    );

    await expect(inboxRow(page, above.ask.id)).toHaveCount(0);
    expect(Math.abs((await topOf(row)) - before)).toBeLessThanOrEqual(2);

    await page.mouse.move(0, 0);
    const centred = inboxRow(page, centreAsk.ask.id);
    await centreRow(centred);
    await expect.poll(() => rowAtCentre(page)).toBe(centreAsk.ask.id);
    const leftTop = await topOf(row);
    const centreTop = await topOf(centred);
    await answerAsk(
      between.ask.id,
      { expected_edited_at: null, selected: ["Ship"], text: "" },
      { login: "bob" }
    );
    await expect(inboxRow(page, between.ask.id)).toHaveCount(0);
    expect(Math.abs((await topOf(centred)) - centreTop)).toBeLessThanOrEqual(2);
    expect(leftTop - (await topOf(row))).toBeGreaterThan(2);
  } finally {
    await alice.close();
  }
});

test("a band's header stays with its pointer-held row while a P0 ask arrives", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await seedAsks("Below", 14);
  const banded = await createIssue({ project: "CORE", title: "Banded stability" });
  await patchIssue(banded.key, { priority: 1 });
  await createAsk(banded.key, { question: "Banded first" }, session);
  const held = await createAsk(banded.key, { question: "Banded held" }, session);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    const row = inboxRow(page, held.id);
    const header = page.getByRole("button", { name: "P1 (2)" });
    await expect(row).toBeVisible();
    await expect(header).toBeVisible();
    // The wait above drew the held row, and a drawn element has a box, so the box is there.
    const box = await row.boundingBox();
    if (box === null) throw new Error("held row has no box");
    await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
    const rowBefore = await topOf(row);
    const headerBefore = await topOf(header);

    const urgent = await createIssue({ project: "CORE", title: "Ungrouped P0 arrival" });
    await patchIssue(urgent.key, { priority: 0 });
    const p0 = await createAsk(urgent.key, { question: "Urgent arrival" }, session);

    await expect(inboxRow(page, p0.id)).toBeAttached();
    expect(Math.abs((await topOf(row)) - rowBefore)).toBeLessThanOrEqual(2);
    expect(Math.abs((await topOf(header)) - headerBefore)).toBeLessThanOrEqual(2);

    await leaveRow(page);
  } finally {
    await alice.close();
  }
});

async function seedTravellingPointerBand() {
  await createProject({ key: "CORE", name: "Core" });
  const banded = await createIssue({ project: "CORE", title: "Banded travelling pointer asks" });
  await patchIssue(banded.key, { priority: 1 });
  await createAsk(banded.key, { question: "Travelling pointer banded first" }, session);
  await createAsk(banded.key, { question: "Travelling pointer banded second" }, session);
  await seedAsks("Travelling pointer", 6);
}

declare global {
  interface Window {
    __travellingPointer?: {
      arrived: number;
      dispatched: number;
      headFor: (y: number) => void;
      stop: () => void;
    };
    __leftTheHeldRow?: boolean[];
  }
}

const TRAVEL_STEP_PX = 4;
const TRAVEL_EVERY_MS = 16;

async function startTravelling(page: Page, x: number, from: number, to: number): Promise<void> {
  await page.evaluate(
    ({ every, from, step, to, x }) => {
      const root = document.querySelector('[data-testid="inbox-list"]')?.firstElementChild;
      if (!(root instanceof HTMLElement)) throw new Error("the Inbox list has no motion-hold root");
      let y = from;
      let aim = to;
      let origin = from;
      const travel = {
        arrived: 0,
        dispatched: 0,
        headFor: (next: number) => {
          origin = y;
          aim = next;
        },
        stop: () => {
          window.clearInterval(timer);
          root.removeEventListener("pointermove", count);
        },
      };
      const count = (event: Event) => {
        if (!event.isTrusted) travel.arrived += 1;
      };
      root.addEventListener("pointermove", count);
      const timer = window.setInterval(() => {
        const left = aim - y;
        if (Math.abs(left) <= step) {
          y = aim;
          [aim, origin] = [origin, aim];
        } else {
          y += Math.sign(left) * step;
        }
        const under = document.elementFromPoint(x, y) ?? root;
        under.dispatchEvent(
          new PointerEvent("pointermove", {
            bubbles: true,
            clientX: x,
            clientY: y,
            isPrimary: true,
            pointerId: 1,
            pointerType: "mouse",
            view: window,
          })
        );
        travel.dispatched += 1;
      }, every);
      window.__travellingPointer = travel;
    },
    { every: TRAVEL_EVERY_MS, from, step: TRAVEL_STEP_PX, to, x }
  );
}

async function travelTowards(page: Page, to: number): Promise<void> {
  await page.evaluate((y) => {
    const travel = window.__travellingPointer;
    if (travel === undefined) throw new Error("no travel to point anywhere");
    travel.headFor(y);
  }, to);
}

async function stopTravelling(page: Page): Promise<{ arrived: number; dispatched: number }> {
  return page.evaluate(() => {
    const travel = window.__travellingPointer;
    if (travel === undefined) return { arrived: 0, dispatched: 0 };
    travel.stop();
    window.__travellingPointer = undefined;
    return { arrived: travel.arrived, dispatched: travel.dispatched };
  });
}

async function inboxAnswersRead(page: Page): Promise<number> {
  return page.evaluate(
    () =>
      performance.getEntriesByType("resource").filter((entry) => {
        const url = new URL(entry.name);
        return url.pathname === "/api/v2/me/inbox" && url.searchParams.get("shape") !== "counts";
      }).length
  );
}

async function columnWithoutACard(
  page: Page,
  { from, rowID, to, x }: { from: number; rowID: string; to: number; x: number }
): Promise<{ x: number; y: number }> {
  // The caller waited for the rows and took their boxes just before this, so the column is
  // found in the same layout the journey it plans then crosses.
  const column = await page.evaluate(
    ({ from, rowID, to, x }) => {
      const root = document.querySelector('[data-testid="inbox-list"]')?.firstElementChild;
      if (!(root instanceof HTMLElement)) throw new Error("the Inbox list has no motion-hold root");
      const clear = (at: number, y: number, row?: string) => {
        const under = document.elementFromPoint(at, y);
        if (under === null || !root.contains(under)) return false;
        if (under.closest("[data-dispatch-ref],[data-dispatch-href]") !== null) return false;
        const inRow = under.closest("[data-inbox-row]")?.getAttribute("data-inbox-row");
        return row === undefined || inRow === row;
      };
      const line: number[] = [];
      for (let y = Math.min(from, to); y <= Math.max(from, to); y += 4) line.push(y);
      for (let out = 0; out * 12 < window.innerWidth; out += 1)
        for (const at of out === 0 ? [x] : [x + out * 12, x - out * 12])
          if (line.every((y) => clear(at, y)) && clear(at, to, rowID)) return at;
      return null;
    },
    { from, rowID, to, x }
  );
  if (column === null) throw new Error("the journey has no column free of reference triggers");
  return { x: column, y: to };
}

async function travelPointerAcrossIncomingRow(page: Page): Promise<void> {
  const rows = page.locator("[data-inbox-row]");
  await expect(rows).toHaveCount(8);
  expect(await listScrollTop(page)).toBe(0);
  const sixth = rows.nth(5);
  await expect(sixth).toBeVisible();
  // The wait above drew the sixth row, and a drawn element has a box, so the box is there.
  const initialSixthBox = await sixth.boundingBox();
  const viewport = page.viewportSize();
  if (initialSixthBox === null || viewport === null) throw new Error("sixth row has no box");
  await page.setViewportSize({
    height: Math.ceil(initialSixthBox.y + initialSixthBox.height + 40),
    width: viewport.width,
  });
  for (const index of [2, 3, 4, 5]) await expect(rows.nth(index)).toBeVisible();
  // The waits above drew the third to the sixth rows at this size, so each has a box.
  const third = await rows.nth(2).boundingBox();
  // The fourth row was waited for above too, so its box is there as the third one's is.
  const fourth = await rows.nth(3).boundingBox();
  // The fifth row was waited for above too, so its box is there as the third one's is.
  const fifth = await rows.nth(4).boundingBox();
  // The sixth row was waited for above too, so its box is there as the third one's is.
  const sixthBox = await sixth.boundingBox();
  if (third === null || fourth === null || fifth === null || sixthBox === null)
    throw new Error("Inbox row has no box");
  // `rows` matches only elements that carry `data-inbox-row`, so this read is never null and
  // the check below only narrows the type.
  const sixthID = await sixth.getAttribute("data-inbox-row");
  if (sixthID === null) throw new Error("sixth row has no id");
  const destination = page.locator(`[data-inbox-row="${sixthID}"]`);
  const sixthBefore = await topOf(destination);
  const x = sixthBox.x + sixthBox.width / 2;
  const gapAbove = (third.y + third.height + fourth.y) / 2;
  const gap = (fourth.y + fourth.height + fifth.y) / 2;
  const rest = await columnWithoutACard(page, {
    from: gapAbove,
    rowID: sixthID,
    to: sixthBox.y + sixthBox.height / 2,
    x,
  });
  const column = rest.x;
  const requested = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const delivered = Promise.withResolvers<void>();
  let hold = true;
  await page.route(inboxRead, async (route) => {
    const response = await route.fetch();
    const listed: unknown = await response.json();
    if (
      !hold ||
      !inboxAnswerAsks(listed).some((row) => row.question === "Travelling pointer arrival")
    ) {
      await route.fulfill({ json: listed, response });
      return;
    }
    hold = false;
    requested.resolve();
    await release.promise;
    await route.fulfill({ json: listed, response });
    delivered.resolve();
  });

  try {
    await page.mouse.move(column, gapAbove);
    await startTravelling(page, column, gapAbove, gap);
    const answersBefore = await inboxAnswersRead(page);

    const urgent = await createIssue({ project: "CORE", title: "Travelling pointer P0" });
    await patchIssue(urgent.key, { priority: 0 });
    const p0 = await createAsk(urgent.key, { question: "Travelling pointer arrival" }, session);
    await requested.promise;
    await page.mouse.move(column, gap, { steps: 16 });
    release.resolve();
    await delivered.promise;

    await expect.poll(() => inboxAnswersRead(page)).toBeGreaterThan(answersBefore);
    await nextFrame(page);
    expect(await rows.count()).toBe(8);

    await travelTowards(page, rest.y);
    await page.mouse.move(rest.x, rest.y, { steps: 24 });
    const travel = await stopTravelling(page);
    expect(travel.dispatched).toBeGreaterThan(0);
    expect(travel.arrived).toBe(travel.dispatched);

    await expect(page.locator(`[data-inbox-row="${p0.id}"]`)).toBeAttached();
    await expect(rows).toHaveCount(9);
    const underPointer = await page.evaluate(
      ({ x, y }) =>
        document
          .elementFromPoint(x, y)
          ?.closest("[data-inbox-row]")
          ?.getAttribute("data-inbox-row"),
      rest
    );
    expect(underPointer).toBe(sixthID);
    expect(Math.abs((await topOf(destination)) - sixthBefore)).toBeLessThanOrEqual(2);
  } finally {
    await stopTravelling(page);
    release.resolve();
    await page.unroute(inboxRead);
  }
}

// SLOW(>=2s): nine seeded writes, a viewport resize and ~19 pointer-to-frame round trips.
test("a travelling pointer keeps its destination when a P0 row arrives", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  await seedAsks("Travelling pointer", 8);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await travelPointerAcrossIncomingRow(page);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seventeen seeded writes - the project, the banded issue with its priority and two
test("a travelling pointer crosses a band of its own without losing its destination", async ({
  browser,
}) => {
  await seedTravellingPointerBand();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await travelPointerAcrossIncomingRow(page);
  } finally {
    await alice.close();
  }
});

test("the row whose reference card the pointer moved onto stays put when a row above it is answered elsewhere", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const asks = await seedAsks("Carded", 20);
  const centreAsk = askAtRow(asks, 9);
  const between = askAtRow(asks, 10);
  const held = askAtRow(asks, 11);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(20);
    const centred = inboxRow(page, centreAsk.ask.id);
    await centreRow(centred);
    await expect.poll(() => rowAtCentre(page)).toBe(centreAsk.ask.id);

    const row = inboxRow(page, held.ask.id);
    const reference = row.locator("[data-dispatch-ref]").first();
    await reference.hover();
    const card = page.getByRole("tooltip");
    await expect(card).toBeVisible();
    await expect(reference).toHaveAttribute("aria-describedby", "ref-preview");
    await card.hover();
    const heldBefore = await topOf(row);
    const centreBefore = await topOf(centred);

    await answerAsk(
      between.ask.id,
      { expected_edited_at: null, selected: ["Ship"], text: "" },
      { login: "bob" }
    );

    await expect(inboxRow(page, between.ask.id)).toHaveCount(0);
    expect(Math.abs((await topOf(row)) - heldBefore)).toBeLessThanOrEqual(2);
    expect((await topOf(centred)) - centreBefore).toBeGreaterThan(2);
  } finally {
    await alice.close();
  }
});

test("a held row stays drawn when the pointer moves onto the card its own reference opened", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const asks = await seedAsks("Holding", 8);
  const held = askAtRow(asks, 3);
  const other = askAtRow(asks, 6);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(8);
    const inboxCount = page
      .getByRole("navigation", { name: "Navigation" })
      .getByRole("link", { name: "Inbox" });
    await expect(inboxCount).toContainText("8");

    const row = inboxRow(page, held.ask.id);
    const reference = row.locator("[data-dispatch-ref]").first();
    await reference.hover();
    const card = page.getByRole("tooltip");
    await expect(card).toBeVisible();
    await expect(reference).toHaveAttribute("aria-describedby", "ref-preview");
    const before = await topOf(row);

    await answerAsk(
      held.ask.id,
      { expected_edited_at: null, selected: ["Ship"], text: "" },
      { login: "bob" }
    );
    await expect(inboxCount).toContainText("7");
    await expect(row).toBeVisible();
    await expect(page.locator("[data-inbox-row]")).toHaveCount(8);

    await page.evaluate((id) => {
      const node = document.querySelector<HTMLElement>(`[data-inbox-row="${id}"]`);
      if (node === null) throw new Error("held row missing");
      const left: boolean[] = [];
      window.__leftTheHeldRow = left;
      node.addEventListener("pointerleave", (event) => {
        const related = event.relatedTarget;
        left.push(related instanceof Element && related.closest("#ref-preview") !== null);
      });
    }, held.ask.id);

    await card.hover();
    await nextFrame(page);
    expect(await page.evaluate(() => window.__leftTheHeldRow)).toEqual([true]);
    await expect(reference).toHaveAttribute("aria-describedby", "ref-preview");
    await expect(row).toBeVisible();
    expect(Math.abs((await topOf(row)) - before)).toBeLessThanOrEqual(2);
    await expect(page.locator("[data-inbox-row]")).toHaveCount(8);

    await page.mouse.move(0, 0);
    await expect(card).toHaveCount(0);
    await answerAsk(
      other.ask.id,
      { expected_edited_at: null, selected: ["Ship"], text: "" },
      { login: "bob" }
    );
    await expect(inboxRow(page, other.ask.id)).toHaveCount(0);
    await expect(row).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("the Inbox drawer holds the row the hand rests on when a row above it is answered", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const asks = await seedAsks("Drawered", 20);
  const held = askAtRow(asks, 11);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/agents");
    await expect(page.getByRole("heading", { name: "Agents" })).toBeVisible();
    await page.locator("body").click({ position: { x: 5, y: 400 } });
    await page.keyboard.press("i");
    const drawer = page.getByRole("dialog", { name: "Inbox" });
    await expect(drawer).toBeVisible();
    await expect(drawer.locator("[data-inbox-row]")).toHaveCount(20);

    const row = drawer.locator(`[data-inbox-row="${held.ask.id}"]`);
    await row.scrollIntoViewIfNeeded();

    await row.hover();
    const before = await topOf(row);
    const above = askAtRow(asks, 10);
    await answerAsk(
      above.ask.id,
      { expected_edited_at: null, selected: ["Ship"], text: "" },
      { login: "bob" }
    );
    await expect(drawer.locator(`[data-inbox-row="${above.ask.id}"]`)).toHaveCount(0, {
      timeout: 20_000,
    });
    expect(Math.abs((await topOf(row)) - before)).toBeLessThanOrEqual(2);
  } finally {
    await alice.close();
  }
});
