/** Check c-hidden-order of the Issues list at /issues (Verification v31): a move in a filtered
 *  list names only the rows the list shows as its neighbours, and every issue the filter hides
 *  keeps its place in the one board order. On the seed of `e2e/issues-list-seed.ts`, the API
 *  writes five issues in this one board order between b1 and b2:
 *  r0 of A, h1 of B (r0's child), ra of B, x of A (ra's child) and rb of A. In Roots only, R
 *  (bob) moves rb between r0 and ra by Shift+K; a drag in the unfiltered list puts rb back after
 *  x; then R makes the same move by a drag. Each move in Roots only must send r0 and ra as rb's
 *  neighbours, and a second session of R's own, signed in apart from the page's, must read rb
 *  between them in the whole list, with every other issue, h1 and x included, in the order R
 *  read before the move. Step 2's neighbour rows are soft: a list that writes nothing still
 *  reaches step 3's server order, the row that names that fault.
 *  @stack real the server places a move between the neighbours a filtered list sends, keeps the
 *  board place of every issue the filter hides, and answers every session the whole list in that
 *  one board order */
import { createIssue, dashboardOrigin, devSignInPath, patchIssue } from "./api";
import { centerInView, viewAtRest } from "./board-drag";
import { openFilterPanel } from "./filters";
import {
  addressOf,
  drawnEntries,
  LIST_PROJECTS,
  LIST_READER,
  type ListReads,
  listQuery,
  listRow,
  projectOf,
  readAllPages,
  rowKeys,
  seedIssuesList,
  watchListReads,
} from "./issues-list-seed";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, type Request, test } from "./test";

test.use({ signedIn: LIST_READER });

/** One PATCH of an issue the page sent, with the server's answer once it came. */
interface IssueWrite {
  readonly path: string;
  readonly body: unknown;
  /** The answer's status, `0` for a request that failed; unset while the answer is out. */
  status?: number;
  /** The answer's body, as the server sent it. */
  answer?: string;
}

/** Records every PATCH of an issue the page sends, in the order it sends them, each with the
 *  server's status and answer once the answer has come. */
function recordIssueWrites(page: Page): IssueWrite[] {
  const writes: IssueWrite[] = [];
  const out = new Map<Request, IssueWrite>();
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (request.method() !== "PATCH" || !path.startsWith("/api/v1/issues/")) return;
    const write: IssueWrite = { body: request.postDataJSON(), path };
    writes.push(write);
    out.set(request, write);
  });
  const end = async (request: Request, answered: boolean) => {
    const write = out.get(request);
    if (write === undefined) return;
    out.delete(request);
    let status = 0;
    try {
      const response = answered ? await request.response() : null;
      status = response?.status() ?? 0;
      write.answer = await response?.text();
    } catch {
      // The document that sent it is gone, and the answer's body with it.
    } finally {
      write.status = status;
    }
  };
  page.on("requestfinished", (request) => void end(request, true));
  page.on("requestfailed", (request) => void end(request, false));
  return writes;
}

/** The first PATCH of `key` the page sent at or after `writes[from]`, once the server has
 *  answered it. A move that sends nothing, or one the server refuses, fails these soft rows and
 *  goes on to the server order of step 3. */
async function answeredWrite(
  writes: readonly IssueWrite[],
  from: number,
  key: string,
  what: string
): Promise<IssueWrite | undefined> {
  const path = `/api/v1/issues/${key}`;
  const sent = () => writes.slice(from).find((write) => write.path === path);
  await expect.soft
    .poll(() => sent()?.status !== undefined, {
      message: `${what}: the page sent ${key}'s PATCH and the server answered it`,
    })
    .toBe(true);
  const write = sent();
  expect.soft(write?.status, `${what}: the server took the move: ${write?.answer}`).toBe(200);
  return write;
}

/** Holds that the list's first drawn rows are `keys`, top to bottom, and have come to rest. */
async function expectShown(page: Page, keys: readonly string[], what: string): Promise<void> {
  const shown = async () => rowKeys(await drawnEntries(page)).slice(0, keys.length);
  await expect.poll(shown, { message: what }).toEqual(keys);
  expect(await settledValue(what, shown), what).toEqual(keys);
}

/** Holds that the newest answered first page of the list the page read, with Roots only on or
 *  off as `roots` says, asked for the board order and answered the start of `keys`: the page
 *  reads the same route and the same order as this row's server reads. */
function expectPageRead(
  reads: ListReads,
  roots: boolean,
  keys: readonly string[],
  what: string
): void {
  const read = [...reads.all]
    .reverse()
    .find(
      (sent) =>
        sent.page !== undefined &&
        sent.place === 0 &&
        (sent.url.searchParams.get("roots") === "true") === roots
    );
  expect(read?.url.searchParams.get("sort"), `${what}: the page reads the board order`).toBe(
    "rank"
  );
  const answered = read?.page?.items?.map((issue) => issue.key) ?? [];
  expect(answered.length, `${what}: the page's first page holds rows`).toBeGreaterThan(0);
  expect(answered, `${what}: the page's own read answered these keys`).toEqual(
    keys.slice(0, answered.length)
  );
}

/** Turns Roots only on in the list's filter panel, as a reader does, and shuts the panel. */
async function setRoots(page: Page): Promise<void> {
  const panel = await openFilterPanel(page);
  const roots = panel.getByRole("button", { exact: true, name: "Roots only" });
  await roots.click();
  await expect(roots).toHaveAttribute("aria-pressed", "true");
  await page.keyboard.press("Escape");
  await expect(panel).toHaveCount(0);
}

/**
 * Drags `source` onto `target` with the mouse, as the list's `MouseSensor` takes a drag (distance
 * 8), the way `issues-list-move.e2e.ts` drags a row: the target is centred in every scroller
 * around it and the source's age, a `<time>` outside every link, is hovered, so nothing needs to
 * scroll while the row is carried. The row is pressed on its age, moved 10 px to lift it, carried
 * in 24 steps until the lifted row's middle is on the target's middle, and released only if the
 * view has not scrolled since the aim.
 */
async function dragRow(page: Page, source: Locator, target: Locator): Promise<void> {
  const grip = source.locator("time[datetime]").last();
  await centerInView(target);
  await grip.hover();
  // viewAtRest waits until the offsets hold still; the release is compared with these.
  const aimedAt = await viewAtRest(target);
  // Hover already waited for the age to be visible and still.
  const from = await grip.boundingBox();
  if (from === null) throw new Error("the dragged row's age is not drawn");
  // The view is at rest above, so the target's box read now is where the drop lands.
  const to = await target.boundingBox();
  if (to === null) throw new Error("the row dragged onto is not drawn");
  const x = from.x + from.width / 2 + 10;
  await page.mouse.down();
  await page.mouse.move(x, from.y + from.height / 2);
  await page.mouse.move(x, to.y + to.height / 2, { steps: 24 });
  // viewAtRest already waits for stable offsets; compare these with the settled aim.
  const releasedAt = await viewAtRest(target, aimedAt);
  if (releasedAt !== aimedAt) {
    throw new Error(
      `the view scrolled under the drop: aimed at ${aimedAt}, released at ${releasedAt}`
    );
  }
  await page.mouse.up();
}

/** Holds what a move of `moved` between `after` and `before` leaves in `order`, another
 *  session's read of the whole list: the issues of `baseline`, `moved` after `after` and before
 *  `before`, and every other issue, the children Roots only hides included, in `baseline`'s
 *  order. */
function expectMovedAlone(
  baseline: readonly string[],
  order: readonly string[],
  { after, before, moved }: { after: string; before: string; moved: string },
  what: string
): void {
  expect([...order].sort(), `${what}: the other session reads the same issues`).toEqual(
    [...baseline].sort()
  );
  expect(order.indexOf(after), `${what}: ${moved} is after ${after}`).toBeLessThan(
    order.indexOf(moved)
  );
  expect(order.indexOf(moved), `${what}: ${moved} is before ${before}`).toBeLessThan(
    order.indexOf(before)
  );
  expect(
    order.filter((key) => key !== moved),
    `${what}: every other issue keeps its order`
  ).toEqual(baseline.filter((key) => key !== moved));
}

// SLOW(>=2s): the API writes the seed and five placed issues; the list is opened, filtered and
// moved three times, and the whole list is read from the server around each move.
test("c-hidden-order: in Roots only, Shift+K and a drag put rb between r0 and ra naming only them, and another session's whole board order keeps h1, x and every other issue where it was", async ({
  page,
  browser,
}, testInfo) => {
  test.setTimeout(4 * 60_000);
  const { a1, b1, b2 } = await seedIssuesList();
  const create = async (project: string, title: string, parent: string | null) => {
    const created = await createIssue({ project, title, ...(parent === null ? {} : { parent }) });
    expect(
      { parent: created.parent, project: created.project },
      `${title}: the project and parent the server created`
    ).toEqual({ parent, project });
    return created.key;
  };
  const r0 = await create(LIST_PROJECTS.a, "r0: a root of A", null);
  const h1 = await create(LIST_PROJECTS.b, "h1: r0's child in B", r0);
  const ra = await create(LIST_PROJECTS.b, "ra: a root of B", null);
  const x = await create(LIST_PROJECTS.a, "x: ra's child in A", ra);
  const rb = await create(LIST_PROJECTS.a, "rb: the root of A that moves", null);
  // The one board order b1, r0, h1, ra, x, rb, b2: each of the five directly after the one before.
  let after = b1;
  for (const key of [r0, h1, ra, x, rb]) {
    await patchIssue(key, { rank: { after, before: b2 } });
    after = key;
  }
  // The seed starts the one board order with a1, b1 and b2, so these eight lead the whole list.
  const seededTop = [a1, b1, r0, h1, ra, x, rb, b2];
  const tree = [
    [r0, LIST_PROJECTS.a, null],
    [h1, LIST_PROJECTS.b, r0],
    [ra, LIST_PROJECTS.b, null],
    [x, LIST_PROJECTS.a, ra],
    [rb, LIST_PROJECTS.a, null],
  ] as const;
  const writes = recordIssueWrites(page);
  const reads = watchListReads(page);
  const mine = page.context().request;
  // R signs in again in a separate browser context. Its request client reads the server,
  // independently of the moving page's cache and filtered rows.
  const other = await browser.newContext({ baseURL: dashboardOrigin });
  const signedIn = await other.request.get(devSignInPath(LIST_READER), { maxRedirects: 0 });
  expect(signedIn.status(), "R signs in to a second session").toBe(302);
  const steps: Record<string, unknown>[] = [];
  const rbWrite = `/api/v1/issues/${rb}`;
  const head = (order: readonly string[]) => order.slice(0, order.indexOf(b2) + 1);

  /** The other session's read of the whole unfiltered list in the board order, once the server
   *  has answered every PATCH the page sent, so the read holds what each of them wrote. */
  const otherOrder = async () => {
    await expect
      .poll(() => writes.every((write) => write.status !== undefined), {
        message: "every PATCH the page sent has its answer",
      })
      .toBe(true);
    return (await readAllPages(listQuery({}), other.request)).items.map((issue) => issue.key);
  };

  /** Steps 1 to 3 of the check for one way of moving, `move` making the move on rb's row; answers
   *  the other session's whole board order after it. */
  const repetition = async (
    how: string,
    baseline: readonly string[] | undefined,
    move: (row: Locator) => Promise<void>
  ) => {
    const start = await test.step(`step 1 (${how}): R reads the whole board order`, async () => {
      const full = await readAllPages(listQuery({}), mine);
      const order = full.items.map((issue) => issue.key);
      // What decides this row's scope: the five stand together after b1, and r0 and ra are the
      // roots around rb's place in Roots only.
      expect(head(order), "R's whole list in the board order starts with the five").toEqual(
        seededTop
      );
      expect(new Set(order).size, "R's whole list names each issue once").toBe(order.length);
      if (baseline !== undefined) {
        expect(order, "the drag back left R's whole list in its first order").toEqual(baseline);
      }
      for (const [key, project, parent] of tree) {
        const listed = full.items.find((issue) => issue.key === key);
        expect(
          { parent: listed?.parent, project: projectOf(key) },
          `${key}'s project and parent in R's list`
        ).toEqual({ parent, project });
      }
      const roots = (await readAllPages(listQuery({ roots: true }), mine)).items.map(
        (issue) => issue.key
      );
      for (const key of [r0, ra, rb]) {
        expect(roots, `Roots only holds the root ${key}`).toContain(key);
      }
      for (const key of [h1, x]) {
        expect(roots, `Roots only leaves out the child ${key}`).not.toContain(key);
      }
      expect(roots, "Roots only is the board order without the two children").toEqual(
        order.filter((key) => key !== h1 && key !== x)
      );
      steps.push({
        head: head(order),
        issues: order.length,
        rootsHead: head(roots),
        step: `1 (${how})`,
      });
      return { order, roots };
    });

    const from = await test.step(`step 2 (${how}): Roots only, rb between r0 and ra`, async () => {
      await page.goto("/issues");
      await expectShown(page, head(start.order), "the list shows R's board order");
      await setRoots(page);
      await expectShown(page, head(start.roots), "Roots only shows the roots in the board order");
      expect(addressOf(page).get("roots"), "Roots only is in the address").toBe("true");
      await reads.settled();
      expectPageRead(reads, true, start.roots, `Roots only before the ${how} move`);
      const sentFrom = writes.length;
      await move(listRow(page, rb));
      const write = await answeredWrite(writes, sentFrom, rb, `${how} in Roots only`);
      expect
        .soft(write?.body, `${how}: the move names r0 and ra, rb's shown neighbours`)
        .toEqual({ rank: { after: r0, before: ra } });
      const movedRoots = start.roots.filter((key) => key !== rb);
      movedRoots.splice(movedRoots.indexOf(ra), 0, rb);
      await expectShown(page, head(movedRoots), `${how}: Roots only shows rb between r0 and ra`);
      steps.push({ step: `2 (${how})`, write: write ?? null });
      return sentFrom;
    });

    return await test.step(`step 3 (${how}): another session reads the whole order`, async () => {
      const order = await otherOrder();
      steps.push({ head: head(order), issues: order.length, step: `3 (${how})` });
      expectMovedAlone(start.order, order, { after: r0, before: ra, moved: rb }, how);
      expect(
        writes.slice(from).map((write) => write.path),
        `${how}: the move wrote rb alone`
      ).toEqual([rbWrite]);
      return { before: start.order, order };
    });
  };

  try {
    const keys = await repetition("Shift+K", undefined, async (row) => {
      await row.focus();
      await expect(row, "rb's row holds the focus").toBeFocused();
      await page.keyboard.press("Shift+K");
    });

    await test.step("step 4: a drag in the unfiltered list puts rb back after x", async () => {
      await page.goto("/issues");
      await expectShown(page, head(keys.order), "the unfiltered list shows the moved board order");
      await reads.settled();
      expectPageRead(reads, false, keys.order, "the unfiltered list before the drag back");
      const from = writes.length;
      await dragRow(page, listRow(page, rb), listRow(page, x));
      const write = await answeredWrite(writes, from, rb, "the drag back");
      expect(write?.body, "the drag back names x and b2, its neighbours in the whole list").toEqual(
        { rank: { after: x, before: b2 } }
      );
      await expectShown(page, seededTop, "the unfiltered list shows rb after x again");
      const order = await otherOrder();
      steps.push({ head: head(order), issues: order.length, step: "4", write: write ?? null });
      expect(order, "another session reads rb back after x, in the first board order").toEqual(
        keys.before
      );
      expect(
        writes.slice(from).map((sent) => sent.path),
        "the drag back wrote rb alone"
      ).toEqual([rbWrite]);
    });

    await repetition("drag", keys.before, (row) => dragRow(page, row, listRow(page, ra)));
  } finally {
    await testInfo.attach("hidden-order requests and server orders", {
      body: JSON.stringify(
        {
          reads: reads.all.map((read) => ({
            after: read.after ?? null,
            keys: read.page?.items?.map((issue) => issue.key),
            place: read.place ?? null,
            search: read.url.search,
            status: read.status,
            total: read.page?.total,
          })),
          seeded: { head: seededTop, tree },
          steps,
          writes,
        },
        null,
        2
      ),
      contentType: "application/json",
    });
    await other.close();
  }
});
