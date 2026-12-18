/** The map of an issue tree on today's Children tab: the server decides
 *  everything these rows read on it - which children are lanes and which cards stand in the lane
 *  with no head, each card's column by the blocked-by links of its lane, the arrows it lifts from
 *  the links of the whole subtree to the drawn cards above their two ends, the loop it draws as one
 *  group in one column, the outside issue a card waits on and each card's count of its subtree -
 *  and which writes of the tree reach an open map as events, and whether a page with no list of
 *  children asks it anything. A recording would answer each of those with one answer it was given
 *  once.
 * @stack real the server computes the issue map and sends live updates after tree writes. */

// The DOM contract these rows read, which `web/src/features/issue-map/IssueMap.tsx` draws:
//
// - The map is `[data-testid="issue-map"]` inside `#issue-children-panel`, before the list of
//   children (`#issue-children-panel > ul`).
// - Each lane is `[data-map-lane]`. Each card is a link `[data-map-card="<key>"]`, and a lane's head
//   carries `data-map-head` and no `data-map-column`; every other card carries `data-map-column`,
//   the step of its lane the answer gives it. A card's look is `data-map-state`: `bright`, `dim` or
//   `done`. A marked card carries `data-map-marked`.
// - Each arrow, drawn from 1024 px up, is a `path[data-map-arrow]` with `data-from` and `data-to`,
//   and `data-map-marked` while the card it joins is marked.
// - A card's words: "After <keys>", "Unblocks <keys>", "In a loop with <keys>", and
//   "Waits on <key> <title> · <status>" for each issue outside the tree it waits on.

import { claimIssue, createIssue, patchIssue } from "./api";
import { nextFrames } from "./frames";
import { type MapSeed, type SeededIssue, seedLoop, seedMap } from "./issue-map-seed";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, test } from "./test";
import { type ApiRequests, expectQueriesSettled, watchApiRequests } from "./traffic";

const WIDE = { height: 900, width: 1440 };

/** The map's own chunk, which the browser fetches only when a list of children draws it. */
const MAP_CHUNK = /^\/assets\/IssueMap-[\w-]+\.js$/;

function childrenPanel(page: Page): Locator {
  return page.locator("#issue-children-panel");
}

function issueMap(page: Page): Locator {
  return childrenPanel(page).getByTestId("issue-map");
}

function mapCard(page: Page, issue: SeededIssue): Locator {
  return issueMap(page).locator(`[data-map-card="${issue.key}"]`);
}

function arrow(from: SeededIssue, to: SeededIssue): string {
  return `${from.key}->${to.key}`;
}

async function boxOf(
  locator: Locator
): Promise<{ x: number; y: number; width: number; height: number }> {
  await expect(locator).toBeVisible();
  const box = await settledValue(`the drawn box of ${locator}`, () => locator.boundingBox());
  if (box === null) throw new Error(`${locator} has no box: it is not drawn`);
  return box;
}

/** Each lane in the order the map draws it: its head's key, or "-" for the lane with none, then
 *  the keys of its other cards in the order it draws them. */
function drawnLanes(page: Page): Promise<string[][]> {
  return issueMap(page)
    .locator("[data-map-lane]")
    .evaluateAll((lanes) =>
      lanes.map((lane) => [
        lane.querySelector("[data-map-head]")?.getAttribute("data-map-card") ?? "-",
        ...[...lane.querySelectorAll("[data-map-card]:not([data-map-head])")].map(
          (card) => card.getAttribute("data-map-card") ?? ""
        ),
      ])
    );
}

/** Each arrow must be drawn ink with a real head and endpoints on its cards, not just metadata. */
function drawnArrows(page: Page, only: "all" | "marked" = "all"): Promise<string[]> {
  return issueMap(page)
    .locator(only === "marked" ? "[data-map-arrow][data-map-marked]" : "[data-map-arrow]")
    .evaluateAll((paths) =>
      paths
        .map((path) => {
          const name = `${path.getAttribute("data-from")}->${path.getAttribute("data-to")}`;
          const fail = (why: string): never => {
            throw new Error(`${name}: ${why}`);
          };
          if (!(path instanceof SVGPathElement)) return fail("not an SVG path");
          if (!path.getAttribute("d")?.trim() || !(path.getTotalLength() > 0))
            fail("no drawn path");
          const ink = getComputedStyle(path);
          if (
            ink.stroke === "none" ||
            ink.stroke === "transparent" ||
            ink.stroke === "rgba(0, 0, 0, 0)" ||
            !(Number.parseFloat(ink.strokeWidth) > 0) ||
            !(Number.parseFloat(ink.strokeOpacity) > 0) ||
            !(Number.parseFloat(ink.opacity) > 0)
          )
            fail("no visible stroke");
          const markerId = /#([^)"']+)/.exec(ink.markerEnd)?.[1];
          const marker = markerId && document.getElementById(decodeURIComponent(markerId));
          if (!(marker instanceof SVGMarkerElement)) return fail("no resolving arrowhead");
          if (!["auto", "auto-start-reverse"].includes(marker.getAttribute("orient") ?? ""))
            fail("arrowhead does not orient automatically");
          const head = marker.querySelector("path");
          if (
            !(head instanceof SVGPathElement) ||
            !head.getAttribute("d")?.trim() ||
            !(marker.markerWidth.baseVal.value > 0) ||
            !(marker.markerHeight.baseVal.value > 0)
          )
            return fail("no visible arrowhead geometry");
          const headInk = getComputedStyle(head);
          const headBox = head.getBBox();
          const headLength = head.getTotalLength();
          if (
            !(headLength > 0 && headBox.width > 0 && headBox.height > 0) ||
            ["none", "transparent", "rgba(0, 0, 0, 0)"].includes(headInk.fill) ||
            !(Number.parseFloat(headInk.fillOpacity) > 0) ||
            !(Number.parseFloat(headInk.opacity) > 0)
          )
            fail("no visible arrowhead geometry");
          // In the marker's automatic orientation, +x follows the final segment. Its tip must
          // narrow towards +x, not towards the tail. Include the head's transform in that check.
          const headFrame = head.getCTM();
          if (headFrame === null) return fail("no arrowhead coordinate frame");
          const contour = Array.from({ length: 65 }, (_, index) =>
            head.getPointAtLength((headLength * index) / 64).matrixTransform(headFrame)
          );
          const left = Math.min(...contour.map((point) => point.x));
          const right = Math.max(...contour.map((point) => point.x));
          const rear = contour.filter((point) => point.x < left + (right - left) / 5);
          const front = contour.filter((point) => point.x > right - (right - left) / 5);
          const rearSpan =
            Math.max(...rear.map((point) => point.y)) - Math.min(...rear.map((point) => point.y));
          const frontSpan =
            Math.max(...front.map((point) => point.y)) - Math.min(...front.map((point) => point.y));
          if (!(rearSpan > frontSpan && frontSpan >= 0)) fail("arrowhead points backwards");
          const map = path.closest('[data-testid="issue-map"]');
          const from = map?.querySelector(`[data-map-card="${path.getAttribute("data-from")}"]`);
          const to = map?.querySelector(`[data-map-card="${path.getAttribute("data-to")}"]`);
          const matrix = path.getScreenCTM();
          if (!from || !to || !matrix) return fail("no card or coordinate frame");
          const start = path.getPointAtLength(0).matrixTransform(matrix);
          const end = path.getPointAtLength(path.getTotalLength()).matrixTransform(matrix);
          const fromBox = from.getBoundingClientRect();
          const toBox = to.getBoundingClientRect();
          const loop =
            from.closest("[data-map-lane]") === to.closest("[data-map-lane]") &&
            from.getAttribute("data-map-column") === to.getAttribute("data-map-column");
          if (
            Math.abs(start.x - fromBox.right) > 1 ||
            start.y < fromBox.top ||
            start.y > fromBox.bottom
          ) {
            fail("start misses the from card's right edge");
          }
          if (
            Math.abs(end.x - (loop ? toBox.right : toBox.left)) > 1 ||
            end.y < toBox.top ||
            end.y > toBox.bottom
          ) {
            fail("end misses the to card's edge");
          }
          const beforeEnd = path
            .getPointAtLength(Math.max(0, path.getTotalLength() - 1))
            .matrixTransform(matrix);
          if ((end.x - beforeEnd.x) * (loop ? -1 : 1) <= 0 || Math.abs(end.y - beforeEnd.y) > 0.1)
            fail("last segment points away from the to card");
          return name;
        })
        .sort()
    );
}

/** Computed paint before and after a mark, including cards and arrows unrelated to that mark. */
function mapPaint(page: Page) {
  return issueMap(page).evaluate((map) => ({
    cards: Object.fromEntries(
      [...map.querySelectorAll("[data-map-card]")].map((card) => [
        card.getAttribute("data-map-card"),
        getComputedStyle(card).boxShadow,
      ])
    ),
    arrows: Object.fromEntries(
      [...map.querySelectorAll("[data-map-arrow]")].map((path) => [
        `${path.getAttribute("data-from")}->${path.getAttribute("data-to")}`,
        getComputedStyle(path).strokeWidth,
      ])
    ),
  }));
}

/** The keys of the marked cards, sorted. */
function markedCards(page: Page): Promise<string[]> {
  return issueMap(page)
    .locator("[data-map-card][data-map-marked]")
    .evaluateAll((cards) => cards.map((card) => card.getAttribute("data-map-card") ?? "").sort());
}

/** The words a card says of its links to other cards, in the order it says them. */
function linkWords(card: Locator): Promise<string[]> {
  return card.evaluate((element) =>
    [...element.querySelectorAll("span")]
      .filter((span) => span.childElementCount === 0)
      .map((span) => span.textContent ?? "")
      .filter((text) => /^(After|Unblocks|In a loop with) /.test(text))
  );
}

/** What each card of the seed says of its links: what it waits on and what waits on it. A says
 *  none, since X, what it waits on, is no card. */
function seedLinkWords({
  a,
  b,
  b1,
  b2,
  c,
  c1,
}: MapSeed): readonly (readonly [SeededIssue, string[]])[] {
  return [
    [a, []],
    [b, []],
    [b1, [`Unblocks ${b2.key}`]],
    [b2, [`After ${b1.key}`, `Unblocks ${c1.key}`]],
    [c, []],
    [c1, [`After ${b2.key}`]],
  ];
}

/** The requests `traffic` counted to `issue`'s map. */
function mapReads(traffic: ApiRequests, issue: SeededIssue): number {
  return traffic.requests.filter(
    (request) => request.method === "GET" && request.path === `/api/v1/issues/${issue.key}/map`
  ).length;
}

/** The seed's lanes: A in the lane with no head, B's lane with B1 and B2, C's
 *  with C1. */
function seedLanes({ a, b, b1, b2, c, c1 }: MapSeed): string[][] {
  return [
    ["-", a.key],
    [b.key, b1.key, b2.key],
    [c.key, c1.key],
  ];
}

// SLOW(>=2s): nine issues written through the API and read back, and two pages drawn.
test("R's Children tab draws the map of its tree above its list of children: the lanes, the columns, the lifted arrows, the outside issue and each card's state and links", async ({
  page,
}) => {
  const seeded = await seedMap();
  const { a, b, b1, b2, c, c1, r, x } = seeded;
  await page.setViewportSize(WIDE);
  await page.goto(`/issues/${r.key}/children`);

  // (1) The map stands above the list of children, and the list stays.
  await expect(mapCard(page, a)).toBeVisible();
  const list = page.locator("#issue-children-panel > ul");
  await expect(list.locator(":scope > li")).toHaveCount(3);
  for (const child of [a, b, c]) {
    await expect(
      list.locator(":scope > li").filter({ hasText: `${child.key} · ${child.title}` })
    ).toHaveCount(1);
  }
  const mapBox = await boxOf(issueMap(page));
  const listBox = await boxOf(list);
  expect(mapBox.y + mapBox.height, "the map's foot against the list's top").toBeLessThanOrEqual(
    listBox.y
  );

  // (2) The lane with no head first, then B's and C's by the board rank of their heads.
  await expect.poll(() => drawnLanes(page)).toEqual(seedLanes(seeded));

  // (3) B1 in the first column of B's lane, B2 in the second, which stands to its right.
  await expect(mapCard(page, b1)).toHaveAttribute("data-map-column", "0");
  await expect(mapCard(page, b2)).toHaveAttribute("data-map-column", "1");
  const b1Box = await boxOf(mapCard(page, b1));
  const b2Box = await boxOf(mapCard(page, b2));
  expect(b2Box.x, "B2's left edge against B1's right edge").toBeGreaterThanOrEqual(
    b1Box.x + b1Box.width
  );

  // (4) Two arrows, B1 to B2 in B's lane and B2 to C1 across lanes, lifted from C1's wait on B2a.
  // Exactly these two, so no arrow names B2a, which is no card, or X, which is outside the tree.
  await expect.poll(() => drawnArrows(page)).toEqual([arrow(b1, b2), arrow(b2, c1)].sort());

  // (5) A names X, the issue outside the tree it waits on, by its key, its title and its status.
  await expect(
    mapCard(page, a).getByText(`Waits on ${x.key} ${x.title} · Todo`, { exact: true })
  ).toBeVisible();

  // (6) B's count of its subtree: B, B1, B2 and B2a, of which B1 is done.
  await expect(mapCard(page, b).getByText("1 of 4 done", { exact: true })).toBeVisible();
  for (const [issue, state] of [
    [a, "dim"],
    [b, "bright"],
    [c, "dim"],
    [b1, "done"],
    [b2, "bright"],
    [c1, "dim"],
  ] as const) {
    await expect(mapCard(page, issue), `${issue.key}'s look`).toHaveAttribute(
      "data-map-state",
      state
    );
  }
  await expect(mapCard(page, b1).getByText(b1.title, { exact: true })).toHaveCSS(
    "text-decoration-line",
    "line-through"
  );
  await expect(mapCard(page, b2).getByText(b2.title, { exact: true })).toHaveCSS(
    "text-decoration-line",
    "none"
  );
  // A bright card is drawn on another ground than a dim one, so the state is a look, not only an
  // attribute.
  const ground = (issue: SeededIssue) =>
    mapCard(page, issue).evaluate((card) => getComputedStyle(card).backgroundColor);
  expect(await ground(b2), "B2's ground against B's").toBe(await ground(b));
  expect(await ground(c), "C's ground against A's").toBe(await ground(a));
  expect(await ground(c1), "C1's ground against A's").toBe(await ground(a));
  expect(await ground(b), "B's ground against A's").not.toBe(await ground(a));
  for (const [issue, words] of seedLinkWords(seeded)) {
    expect(await linkWords(mapCard(page, issue)), `${issue.key}'s words of its links`).toEqual(
      words
    );
  }

  // (1) X has no child, so its Children tab draws no map.
  await page.goto(`/issues/${x.key}/children`);
  await expect(childrenPanel(page).getByText("No child issues")).toBeVisible();
  await expect(page.getByTestId("issue-map")).toHaveCount(0);
});

// happy-dom cannot measure text. The desktop columns and phone stack must both contain the login.
test("a 51-character person login wraps inside its map card @phone", async ({ page }) => {
  const holder = "a".repeat(51);
  const { b, r } = await seedMap();
  await claimIssue(b.key, { as: "user", login: holder });
  await page.goto(`/issues/${r.key}/children`);
  const card = mapCard(page, b);
  await expect(card).toContainText(holder);
  await expect
    .poll(() => card.evaluate((drawn) => drawn.scrollWidth - drawn.clientWidth), {
      message: "the claim holder's facts fit inside its map card",
    })
    .toBeLessThanOrEqual(0);
});

for (const fault of ["empty", "reversed"] as const) {
  test(`the arrow check rejects the ${fault} arrowhead`, async ({ page }) => {
    const { b1, b2, c1, r } = await seedMap();
    await page.setViewportSize(WIDE);
    await page.goto(`/issues/${r.key}/children`);
    await expect.poll(() => drawnArrows(page)).toEqual([arrow(b1, b2), arrow(b2, c1)].sort());
    await issueMap(page)
      .locator("marker")
      .evaluateAll((markers, fault) => {
        for (const marker of markers) {
          if (fault === "empty") marker.replaceChildren();
          else marker.querySelector("path")?.setAttribute("d", "M6,0 L0,3 L6,6 z");
        }
      }, fault);
    await expect(drawnArrows(page)).rejects.toThrow(
      fault === "empty" ? "no visible arrowhead geometry" : "arrowhead points backwards"
    );
  });
}

test("pointing at B2 marks its arrows, from B1 and to C1, and the cards B1 and C1", async ({
  page,
}) => {
  const { a, b, b1, b2, c, c1, r, x } = await seedMap();
  await patchIssue(a.key, { blocked_by: [x.key, c.key] });
  await page.setViewportSize(WIDE);
  await page.goto(`/issues/${r.key}/children`);
  await expect
    .poll(() => drawnArrows(page))
    .toEqual([arrow(b1, b2), arrow(b2, c1), arrow(c, a)].sort());
  const before = await mapPaint(page);
  expect(await markedCards(page), "the marked cards before the pointer reaches the map").toEqual(
    []
  );

  await mapCard(page, b2).hover();
  await expect.poll(() => markedCards(page)).toEqual([b1.key, b2.key, c1.key].sort());
  expect(await drawnArrows(page, "marked")).toEqual([arrow(b1, b2), arrow(b2, c1)].sort());
  const after = await mapPaint(page);
  for (const issue of [b1, b2, c1])
    expect(after.cards[issue.key]).not.toBe(before.cards[issue.key]);
  for (const issue of [a, b, c]) expect(after.cards[issue.key]).toBe(before.cards[issue.key]);
  for (const key of [arrow(b1, b2), arrow(b2, c1)]) {
    expect(Number.parseFloat(after.arrows[key] ?? "0")).toBeGreaterThan(
      Number.parseFloat(before.arrows[key] ?? "0")
    );
  }
  expect(after.arrows[arrow(c, a)]).toBe(before.arrows[arrow(c, a)]);
});

test("focusing B2 from the keyboard marks its arrows, from B1 and to C1, and the cards B1 and C1", async ({
  page,
}) => {
  const { a, b, b1, b2, c, c1, r, x } = await seedMap();
  await patchIssue(a.key, { blocked_by: [x.key, c.key] });
  await page.setViewportSize(WIDE);
  await page.goto(`/issues/${r.key}/children`);
  await expect
    .poll(() => drawnArrows(page))
    .toEqual([arrow(b1, b2), arrow(b2, c1), arrow(c, a)].sort());
  const before = await mapPaint(page);

  // B1 is the card before B2 in the order of the page, so Tab moves the focus from one to the other.
  await mapCard(page, b1).focus();
  await page.keyboard.press("Tab");
  await expect(mapCard(page, b2)).toBeFocused();
  await expect.poll(() => markedCards(page)).toEqual([b1.key, b2.key, c1.key].sort());
  expect(await drawnArrows(page, "marked")).toEqual([arrow(b1, b2), arrow(b2, c1)].sort());
  const after = await mapPaint(page);
  for (const issue of [b1, b2, c1])
    expect(after.cards[issue.key]).not.toBe(before.cards[issue.key]);
  for (const issue of [a, b, c]) expect(after.cards[issue.key]).toBe(before.cards[issue.key]);
  for (const key of [arrow(b1, b2), arrow(b2, c1)]) {
    expect(Number.parseFloat(after.arrows[key] ?? "0")).toBeGreaterThan(
      Number.parseFloat(before.arrows[key] ?? "0")
    );
  }
  expect(after.arrows[arrow(c, a)]).toBe(before.arrows[arrow(c, a)]);
});

// SLOW(>=2s): nine issues written through the API and read back, and three pages drawn and waited
// out to a second and a half with nothing in flight.
test("opening R's Children tab reads its map once and lists no project, and a page that draws no list of children reads no map and fetches no map chunk", async ({
  page,
}) => {
  const { a, b, b1, b2, c, c1, r, x } = await seedMap();
  await page.setViewportSize(WIDE);
  const traffic = watchApiRequests(page);
  const chunks: string[] = [];
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (MAP_CHUNK.test(path)) chunks.push(path);
  });

  // X's Children tab draws no list of children, only the line that says it has none.
  await page.goto(`/issues/${x.key}/children`);
  await expectQueriesSettled(page, traffic, () =>
    expect(childrenPanel(page).getByText("No child issues")).toBeVisible()
  );
  expect(mapReads(traffic, x), "reads of X's map").toBe(0);
  expect(chunks, "map chunks fetched for X's Children tab").toEqual([]);

  // R's Activity tab draws no list of children either, though R has children.
  await page.goto(`/issues/${r.key}/activity`);
  await expectQueriesSettled(page, traffic, () =>
    expect(page.getByRole("list", { name: "Issue activity" })).toBeVisible()
  );
  expect(mapReads(traffic, r), "reads of R's map on its Activity tab").toBe(0);
  expect(chunks, "map chunks fetched for R's Activity tab").toEqual([]);

  traffic.reset();
  await page.getByRole("tab", { name: "Children" }).click();
  await expectQueriesSettled(page, traffic, () =>
    expect(issueMap(page).locator("[data-map-card]").first()).toBeVisible()
  );
  expect(mapReads(traffic, r), "reads of R's map once its Children tab opened").toBe(1);
  expect(
    traffic.requests
      .filter((request) => /^\/api\/v1\/issues\?(.*&)?project=/.test(request.path))
      .map((request) => request.path),
    "listings of a project's issues once R's Children tab opened"
  ).toEqual([]);
  const perCardReads = new Set([a, b, b1, b2, c, c1].map((card) => `/api/v1/issues/${card.key}`));
  expect(
    traffic.requests.filter(
      (request) => request.method === "GET" && perCardReads.has(request.path.split("?")[0] ?? "")
    ),
    "per-card issue reads while the map loads"
  ).toEqual([]);
  expect(chunks, "map chunks fetched once R's Children tab opened").toHaveLength(1);
});

test("R2's Children tab draws the loop P, Q and S in one column of L's lane, with every arrow of the loop and each card naming the other two", async ({
  page,
}) => {
  const { l, p, q, r2, s } = await seedLoop();
  await page.setViewportSize(WIDE);
  await page.goto(`/issues/${r2.key}/children`);

  // L, R2's one child, has children of its own, so there is no lane with no head.
  await expect.poll(() => drawnLanes(page)).toEqual([[l.key, p.key, q.key, s.key]]);
  const column = await mapCard(page, p).getAttribute("data-map-column");
  expect(column, "P's column").not.toBeNull();
  for (const member of [q, s]) {
    await expect(mapCard(page, member), `${member.key}'s column`).toHaveAttribute(
      "data-map-column",
      column ?? ""
    );
  }
  const [pBox, qBox, sBox] = await Promise.all(
    [p, q, s].map((member) => boxOf(mapCard(page, member)))
  );
  expect([qBox.x, sBox.x], "Q's and S's left edges against P's").toEqual([pBox.x, pBox.x]);

  // Each arrow as it is: P and Q wait on each other, so one arrow runs each way.
  await expect
    .poll(() => drawnArrows(page))
    .toEqual([arrow(q, p), arrow(p, q), arrow(s, q), arrow(p, s)].sort());

  // A group names the others by their keys in order, which is the order they were written in.
  for (const [member, others] of [
    [p, [q, s]],
    [q, [p, s]],
    [s, [p, q]],
  ] as const) {
    await expect(
      mapCard(page, member).getByText(`In a loop with ${others[0].key}, ${others[1].key}`, {
        exact: true,
      }),
      `${member.key}'s loop`
    ).toBeVisible();
  }
});

// SLOW(>=2s): nine issues written through the API and read back, and a page drawn.
test("on a phone R's Children tab draws no arrow, and lists the lanes one under another and each lane's cards in column order, each card naming its links in words @phone @phone-only", async ({
  page,
}) => {
  const seeded = await seedMap();
  const { b, b1, b2, c, c1, r } = seeded;
  await page.goto(`/issues/${r.key}/children`);
  await expect(mapCard(page, c1)).toBeVisible();
  for (const [issue, words] of seedLinkWords(seeded)) {
    expect(await linkWords(mapCard(page, issue)), `${issue.key}'s words of its links`).toEqual(
      words
    );
  }

  // The arrow layer measures the cards as the map mounts and again on the frame after a resize, so
  // two frames after the cards are drawn an arrow drawn at this width would be there.
  await nextFrames(page);
  await expect(issueMap(page).locator("[data-map-arrow]")).toHaveCount(0);

  await expect.poll(() => drawnLanes(page)).toEqual(seedLanes(seeded));
  const lanes = issueMap(page).locator("[data-map-lane]");
  const laneBoxes = await Promise.all([0, 1, 2].map((index) => boxOf(lanes.nth(index))));
  for (const index of [1, 2]) {
    const above = laneBoxes[index - 1];
    expect(
      laneBoxes[index]?.y,
      `lane ${index + 1}'s top against the foot of the lane above`
    ).toBeGreaterThanOrEqual((above?.y ?? 0) + (above?.height ?? 0));
  }
  // Each lane's cards one under another: its head, then its cards in column order.
  for (const lane of [
    [b, b1, b2],
    [c, c1],
  ]) {
    const boxes = await Promise.all(lane.map((issue) => boxOf(mapCard(page, issue))));
    for (let index = 1; index < lane.length; index += 1) {
      const above = boxes[index - 1];
      expect(
        boxes[index]?.y,
        `${lane[index]?.key}'s top against the foot of ${lane[index - 1]?.key}`
      ).toBeGreaterThanOrEqual((above?.y ?? 0) + (above?.height ?? 0));
    }
  }
});

// The 60 s with no write runs on the page's own clock: installed before the page loads, so every
// timer the page sets is on it, and run for a minute at the end, so a read on a timer would still
// be sent while the row stays inside the suite's test time.
// SLOW(>=2s): nine issues written through the API and read back, a page drawn, two writes waited
// for on it, and its traffic read twice once the page had nothing left to do.
test("a status write and a new wait reach R's open map live, with no reload, and a minute with no write reads no map", async ({
  page,
}) => {
  const { a, c1, r, x } = await seedMap();
  await page.setViewportSize(WIDE);
  const traffic = watchApiRequests(page);
  await page.clock.install();
  await page.goto(`/issues/${r.key}/children`);
  await expect(mapCard(page, c1)).toHaveAttribute("data-map-state", "dim");
  await expect.poll(() => drawnArrows(page)).not.toEqual([]);
  expect(await drawnArrows(page), "the arrows before A waits on C1").not.toContain(arrow(c1, a));

  await patchIssue(c1.key, { status: "in_progress" });
  await expect(mapCard(page, c1)).toHaveAttribute("data-map-state", "bright");
  await patchIssue(a.key, { blocked_by: [x.key, c1.key] });
  await expectQueriesSettled(page, traffic, () =>
    expect.poll(() => drawnArrows(page)).toContain(arrow(c1, a))
  );
  const before = mapReads(traffic, r);
  await page.clock.runFor(60_000);
  await expectQueriesSettled(page, traffic, () =>
    expect(mapCard(page, c1)).toHaveAttribute("data-map-state", "bright")
  );
  expect(mapReads(traffic, r) - before, "reads of R's map in a minute with no write").toBe(0);
});

test("a first child arriving while Children is hidden loads no map read or chunk until Children opens", async ({
  page,
}) => {
  const { x } = await seedMap();
  const traffic = watchApiRequests(page);
  const chunks: string[] = [];
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (MAP_CHUNK.test(path)) chunks.push(path);
  });
  await page.goto(`/issues/${x.key}/children`);
  await expect(childrenPanel(page).getByText("No child issues")).toBeVisible();
  await page.getByRole("tab", { name: "Activity", exact: true }).click();
  await expect(page.getByRole("list", { name: "Issue activity" })).toBeVisible();
  const child = await createIssue({
    force: true,
    parent: x.key,
    project: "MAP",
    title: "First child",
  });
  // The hidden list proves the event refreshed the issue before the absence of a map is checked.
  await expectQueriesSettled(page, traffic, () =>
    expect(childrenPanel(page)).toContainText(child.key)
  );
  expect(mapReads(traffic, x), "hidden map requests after the first child arrives").toBe(0);
  expect(chunks, "hidden map chunks after the first child arrives").toEqual([]);
  await page.getByRole("tab", { name: "Children", exact: true }).click();
  await expectQueriesSettled(page, traffic, () => expect(mapCard(page, child)).toBeVisible());
  expect(mapReads(traffic, x)).toBe(1);
  expect(chunks).toHaveLength(1);
});

test("reparenting a drawn subtree updates the old open map's cards, arrows and counts live without a reload", async ({
  page,
}) => {
  const { b, b1, b2, c1, r, x } = await seedMap();
  await page.setViewportSize(WIDE);
  await page.goto(`/issues/${r.key}/children`);
  await expect.poll(() => drawnArrows(page)).toEqual([arrow(b1, b2), arrow(b2, c1)].sort());
  await expect(mapCard(page, b).getByText("1 of 4 done", { exact: true })).toBeVisible();
  await page.evaluate(() => {
    Object.assign(window, { mapPageSentinel: "same document" });
  });
  await patchIssue(b2.key, { parent: x.key });
  await expect(mapCard(page, b2)).toHaveCount(0);
  await expect(issueMap(page).locator("[data-map-card]")).toHaveCount(5);
  await expect.poll(() => drawnArrows(page)).toEqual([]);
  await expect(mapCard(page, b).getByText("1 of 2 done", { exact: true })).toBeVisible();
  expect(await page.evaluate(() => Reflect.get(window, "mapPageSentinel"))).toBe("same document");
});

test("one open map switches its arrows and stacked or column geometry across 1023 and 1024 px", async ({
  page,
}) => {
  const { b, b1, b2, c1, r } = await seedMap();
  await page.setViewportSize({ height: 900, width: 1024 });
  await page.goto(`/issues/${r.key}/children`);
  for (const width of [1024, 1023, 1024]) {
    await page.setViewportSize({ height: 900, width });
    await nextFrames(page);
    if (width === 1023) {
      await expect(issueMap(page).locator("[data-map-arrow]")).toHaveCount(0);
      const boxes = await Promise.all([b, b1, b2].map((card) => boxOf(mapCard(page, card))));
      for (let i = 1; i < boxes.length; i += 1) {
        const above = boxes[i - 1];
        const below = boxes[i];
        if (above === undefined || below === undefined) throw new Error("a lane card has no box");
        expect(below.y).toBeGreaterThanOrEqual(above.y + above.height);
        expect(below.x).toBe(above.x);
      }
    } else {
      await expect.poll(() => drawnArrows(page)).toEqual([arrow(b1, b2), arrow(b2, c1)].sort());
      const left = await boxOf(mapCard(page, b1));
      const right = await boxOf(mapCard(page, b2));
      expect(right.x).toBeGreaterThan(left.x + left.width);
      expect(right.y).toBe(left.y);
    }
  }
});
