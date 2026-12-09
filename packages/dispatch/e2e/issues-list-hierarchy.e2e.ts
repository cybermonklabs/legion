/** Check c-hierarchy: Roots only and Parent's Direct children / Whole subtree filters,
 *  their addresses and bounded page requests, and reader-cut hierarchy on pages and events.
 *  Steps 1–6 share one API-written tree; step 7 uses that tree's real live events, listings
 *  and reconnect replay. The phone runs the control/address row because its filter panel
 *  wraps the Parent field, scope and submit control into separate lines.
 *  @stack real the server decides hierarchy membership, visibility, counts, ordering and
 *  the parent and ancestors carried by live events, event listings and replay */
import type { APIRequestContext, WebSocketRoute } from "@playwright/test";

import { routeUrl } from "../web/src/api/paths";
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import type { DispatchEvent, LiveClientFrame, LiveServerFrame } from "../web/src/api/types";
import {
  createComment,
  getIssue,
  type IssueListV2Page,
  listIssuesV2,
  patchIssue,
  putProjectDefaultRepository,
} from "./api";
import { openFilterPanel } from "./filters";
import {
  addressOf,
  drawnEntries,
  entriesOf,
  expectedEntries,
  type IssuesListHierarchySeed,
  LIST_LABEL,
  LIST_PAGE,
  LIST_PROJECTS,
  LIST_READER,
  LIST_WRITER,
  type ListRead,
  type ListReads,
  type ListShape,
  listQuery,
  pickListControl,
  readAllPages,
  readList,
  referenceIssues,
  rowKeys,
  scrollListToTop,
  seedIssuesListHierarchy,
  watchListReads,
} from "./issues-list-seed";
import { isLiveSocketUrl } from "./live-socket-watch";
import { expect, type Page, test } from "./test";
import { type ApiRequests, watchApiRequests } from "./traffic";
import { asUser } from "./users";

test.use({ signedIn: LIST_READER });

/** The filter's controls are the same shared panel at desktop and phone widths. */
async function setRoots(page: Page): Promise<void> {
  const panel = await openFilterPanel(page);
  await panel.getByRole("button", { exact: true, name: "Roots only" }).click();
  await page.keyboard.press("Escape");
  await expect(panel).toHaveCount(0);
}

async function setParent(
  page: Page,
  key: string,
  scope: "Direct children" | "Whole subtree"
): Promise<void> {
  const panel = await openFilterPanel(page);
  const form = panel.getByRole("form", { exact: true, name: "Parent" });
  const field = form.getByRole("searchbox", { exact: true, name: "Parent" });
  await field.fill(key);
  await form.getByRole("button", { exact: true, name: "Parent scope" }).click();
  const choices = page.getByRole("dialog", { exact: true, name: "Parent scope" });
  await choices.getByRole("radio", { exact: true, name: scope }).click();
  await expect(choices).toHaveCount(0);
  await form.getByRole("button", { exact: true, name: "Set parent" }).click();
  await page.keyboard.press("Escape");
  await expect(panel).toHaveCount(0);
}

/** Reads the restored controls, not just the restored query string. */
async function expectControls(page: Page, shape: ListShape): Promise<void> {
  const panel = await openFilterPanel(page);
  const roots = panel.getByRole("button", { exact: true, name: "Roots only" });
  await expect(roots).toHaveAttribute("aria-pressed", shape.roots ? "true" : "false");
  const form = panel.getByRole("form", { exact: true, name: "Parent" });
  await expect(form.getByRole("searchbox", { exact: true, name: "Parent" })).toHaveValue(
    shape.parent ?? shape.ancestor ?? ""
  );
  // The Parent row is the panel's last row, below the 20rem cap of the shared panel frame
  // (`PANEL_FRAME`), so the panel scrolls to it as a reader does; a row cut off sideways, or
  // drawn nowhere, still fails.
  const submit = form.getByRole("button", { name: "Set parent", exact: true });
  await submit.scrollIntoViewIfNeeded();
  await expect(submit).toBeInViewport();
  expect(
    await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth),
    "the hierarchy controls do not widen the page"
  ).toBe(true);
  if (shape.parent || shape.ancestor) {
    await form.getByRole("button", { exact: true, name: "Parent scope" }).click();
    const choices = page.getByRole("dialog", { exact: true, name: "Parent scope" });
    await expect(
      choices.getByRole("radio", {
        exact: true,
        name: shape.ancestor ? "Whole subtree" : "Direct children",
      })
    ).toBeChecked();
    await page.keyboard.press("Escape");
    await expect(choices).toHaveCount(0);
  }
  await page.keyboard.press("Escape");
  await expect(panel).toHaveCount(0);
}

/** Every page sent in a measured control window has the hierarchy in its request and the
 *  complete filtered total, and asks for a page's rows, one more after a position for a later
 *  page's overlap row. Joining the final answer at each place must hold every key once. */
function expectPageWindow(
  sent: readonly ListRead[],
  shape: ListShape,
  expected: readonly string[]
): void {
  expect(sent.length, "the browser sent a bounded hierarchy read").toBeGreaterThan(0);
  const pages = new Map<number, IssueListV2Page>();
  for (const read of sent) {
    expect(read.status, read.url.search).toBe(200);
    expect(read.url.searchParams.get("limit"), "a later page reads its overlap row too").toBe(
      String(read.after === undefined ? LIST_PAGE : LIST_PAGE + 1)
    );
    expect(read.place, `${read.url.search} follows the page before it`).toBeDefined();
    for (const name of ["roots", "parent", "ancestor"] as const) {
      const value = shape[name];
      expect(read.url.searchParams.get(name), `${name} is sent only when selected`).toBe(
        value ? String(value) : null
      );
    }
    expect(read.url.searchParams.getAll("without_label")).toEqual(shape.nolabel ?? []);
    expect(read.url.searchParams.get("sort")).toBe(shape.sort ?? "rank");
    expect(read.page?.total, "each count is the full filtered count").toBe(expected.length);
    expect(read.page?.items?.length ?? 0).toBeLessThanOrEqual(LIST_PAGE);
    if (read.page !== undefined && read.place !== undefined) pages.set(read.place, read.page);
  }
  const joined = [...pages]
    .sort(([a], [b]) => a - b)
    .flatMap(([, page]) => page.items ?? [])
    .map((row) => row.key);
  expect(joined).toEqual(expected);
  expect(new Set(joined).size).toBe(expected.length);
}

// SLOW(>=2s): the API writes the cross-project tree and its interleaved board positions;
// four lists are scrolled through their pages and restored through navigation and new pages.
test("c-hierarchy steps 1–6: the hierarchy controls, addresses and every page show exactly the reader's tree in its own board order @phone", async ({
  page,
}, testInfo) => {
  test.setTimeout(10 * 60_000);
  const tree = await seedIssuesListHierarchy();
  const reference = await referenceIssues(tree.base);
  const reads = watchListReads(page);
  const traffic = watchApiRequests(page);
  const saved: { address: string; shape: ListShape; expected: string[] }[] = [];
  const roots: ListShape = { roots: true };
  const direct: ListShape = { parent: tree.p };
  const subtree: ListShape = { ancestor: tree.p };
  const withoutL: ListShape = { ancestor: tree.p, nolabel: [LIST_LABEL], sort: "rank" };
  const expectedSubtree = rowKeys(
    entriesOf(
      reference.filter((issue) =>
        [tree.c1, tree.c2, tree.g1, tree.k, ...tree.children].includes(issue.key)
      )
    )
  );
  expect(expectedSubtree).toHaveLength(304);
  expect((await getIssue(tree.p)).labels ?? []).not.toContain("epic");
  expect((await getIssue(tree.k)).priority).toBe(2);
  await page.goto("/issues");
  await expect(page.locator("[data-issue-key]").first()).toBeVisible();
  await reads.settled();

  const record = async (shape: ListShape, from: number) => {
    const expected = expectedEntries(reference, shape, tree.base);
    expect(await readList(page, reads)).toEqual(expected);
    expectPageWindow(reads.all.slice(from), shape, rowKeys(expected));
    await expectControls(page, shape);
    saved.push({ address: page.url(), expected, shape });
    return rowKeys(expected);
  };
  try {
    await test.step("step 1: Roots only includes the child whose parent is private", async () => {
      const from = reads.all.length;
      await setRoots(page);
      expect(await record(roots, from)).toContain(tree.g2);
      expect(addressOf(page).get("roots")).toBe("true");
    });
    await test.step("step 2: a non-epic Parent's direct children and whole subtree over every page", async () => {
      let from = reads.all.length;
      await setParent(page, tree.p, "Direct children");
      expect(await record(direct, from)).toEqual(
        rowKeys(entriesOf(reference.filter((issue) => [tree.c1, tree.c2].includes(issue.key))))
      );
      from = reads.all.length;
      await setParent(page, tree.p, "Whole subtree");
      const shown = await record(subtree, from);
      expect(shown).toEqual(expectedSubtree);
      for (const key of [tree.p, tree.c3, tree.g2]) expect(shown).not.toContain(key);
      expect(new Set(reads.all.slice(from).map((read) => read.place)).size).toBeGreaterThanOrEqual(
        2
      );
    });
    await test.step("step 3: setting either hierarchy clears its alternatives", async () => {
      await setRoots(page);
      expect(
        [...addressOf(page)].filter(([name]) => ["roots", "parent", "ancestor"].includes(name))
      ).toEqual([["roots", "true"]]);
      await expectControls(page, roots);
      await setParent(page, tree.p, "Whole subtree");
      expect(
        [...addressOf(page)].filter(([name]) => ["roots", "parent", "ancestor"].includes(name))
      ).toEqual([["ancestor", tree.p]]);
      await expectControls(page, subtree);
    });
    await test.step("step 4: label exclusion keeps each issue's own board position", async () => {
      await pickListControl(page, "Sort by", "Board order");
      await reads.settled();
      // The list holds only its first page after an address change, as step 3's last one, and
      // offers as label choices the labels of the rows it holds: the reader reads the subtree on
      // through its pages to g1, L's row, beyond that page, before excluding L. That read is
      // outside the window the exclusion is measured over.
      expect(rowKeys(await readList(page, reads))).toEqual(expectedSubtree);
      await reads.settled();
      const from = reads.all.length;
      await pickListControl(page, "Does not have label", LIST_LABEL);
      const shown = await record(withoutL, from);
      expect(shown).toEqual(expectedSubtree.filter((key) => key !== tree.g1));
      expect(shown[0]).toBe(tree.k);
      expect(shown.indexOf(tree.c2)).toBe(1);
      expect(shown.at(-1)).toBe(tree.c1);
    });
    await test.step("step 5: direct opens, reload, Back and Forward restore rows and controls", async () => {
      for (const savedList of saved) {
        const directPage = await page.context().newPage();
        try {
          const directReads = watchListReads(directPage);
          await directPage.goto(savedList.address);
          expect(await readList(directPage, directReads)).toEqual(savedList.expected);
          await expectControls(directPage, savedList.shape);
          const from = directReads.all.length;
          await directPage.reload();
          expect(await readList(directPage, directReads)).toEqual(savedList.expected);
          expectPageWindow(
            directReads.all.slice(from),
            savedList.shape,
            rowKeys(savedList.expected)
          );
          await expectControls(directPage, savedList.shape);
        } finally {
          await directPage.close();
        }
      }
      await page.goBack();
      expect(await readList(page, reads)).toEqual(expectedEntries(reference, subtree, tree.base));
      await expectControls(page, subtree);
      await page.goBack();
      expect(await readList(page, reads)).toEqual(expectedEntries(reference, roots, tree.base));
      await expectControls(page, roots);
      await page.goForward();
      expect(await readList(page, reads)).toEqual(expectedEntries(reference, subtree, tree.base));
      await expectControls(page, subtree);
      await page.goForward();
      expect(await readList(page, reads)).toEqual(expectedEntries(reference, withoutL, tree.base));
      await expectControls(page, withoutL);
    });
    await test.step("step 6: each joined API list equals the independently computed unrestricted reference", async () => {
      for (const { shape, expected } of saved) {
        const answer = await readAllPages(listQuery(shape), page.context().request);
        const keys = answer.items.map((issue) => issue.key);
        expect(keys).toEqual(rowKeys(expected));
        expect(new Set(keys).size).toBe(keys.length);
        for (const answerPage of answer.pages) expect(answerPage.total).toBe(keys.length);
      }
    });
  } finally {
    await testInfo.attach("hierarchy browser requests", {
      body: JSON.stringify({ requests: traffic.requests, pages: reads.all }, null, 2),
      contentType: "application/json",
    });
  }
});

interface ReceivedEvent {
  readonly generation: number;
  readonly event: DispatchEvent;
}

interface HierarchyEvents {
  readonly received: readonly ReceivedEvent[];
  ready(): Promise<void>;
  event(
    predicate: (event: DispatchEvent) => boolean,
    afterGeneration?: number
  ): Promise<DispatchEvent>;
  replay(event: DispatchEvent): Promise<DispatchEvent>;
}

/** Passes actual server frames unchanged, except that one reconnect explicitly resumes from
 *  before the event under test. Recording is before the application can discard a duplicate. */
async function watchHierarchyEvents(page: Page): Promise<HierarchyEvents> {
  const received: ReceivedEvent[] = [];
  let generation = 0;
  let started = 0;
  let active: WebSocketRoute | undefined;
  let resumeFrom: string | undefined;
  await page.routeWebSocket(isLiveSocketUrl, (route) => {
    active = route;
    generation += 1;
    const current = generation;
    const server = route.connectToServer();
    route.onMessage((message) => {
      const frame = JSON.parse(String(message)) as LiveClientFrame;
      if (frame.type === "subscribe" && frame.view.kind === "events" && resumeFrom !== undefined) {
        server.send(JSON.stringify({ ...frame, resume: { since: resumeFrom } }));
        resumeFrom = undefined;
      } else server.send(message);
    });
    server.onMessage((message) => {
      const frame = JSON.parse(String(message)) as LiveServerFrame;
      if (frame.type === "events_start") started = current;
      if (frame.type === "event") received.push({ event: frame.event, generation: current });
      route.send(message);
    });
    server.onClose((code, reason) =>
      route.close({
        ...(code === undefined ? {} : { code }),
        ...(reason === undefined ? {} : { reason }),
      })
    );
  });
  const waitForEvent = async (
    predicate: (event: DispatchEvent) => boolean,
    afterGeneration = 0
  ) => {
    await expect
      .poll(
        () => received.some((row) => row.generation >= afterGeneration && predicate(row.event)),
        {
          message: "the page receives the real hierarchy event",
        }
      )
      .toBe(true);
    return received.find((row) => row.generation >= afterGeneration && predicate(row.event))!.event;
  };
  return {
    received,
    ready: () => expect.poll(() => started > 0).toBe(true),
    event: waitForEvent,
    replay: async (event: DispatchEvent) => {
      const next = generation + 1;
      resumeFrom = String(event.id - 1);
      if (active === undefined) throw new Error("the page opened no live socket");
      await active.close({ code: 1012, reason: "Reconnect to replay the hierarchy event" });
      return waitForEvent((candidate) => candidate.id === event.id, next);
    },
  };
}

function expectHierarchy(
  value: { readonly parent?: string | null; readonly ancestors?: readonly string[] },
  parent: string | null,
  ancestors: readonly string[]
): void {
  expect(value.parent).toBe(parent);
  expect(value.ancestors).toEqual(ancestors);
}

/** `GET /api/v1/issues/{key}/events` through `via`, a signed-in context's own request client:
 *  the listing is cut for that context's person, as a read the page itself makes would be. */
async function readIssueEvents(key: string, via: APIRequestContext): Promise<DispatchEvent[]> {
  const answer = await via.get(routeUrl("/api/v1/issues/{key}/events", { key }));
  await expect(answer).toBeOK();
  return (await answer.json()) as DispatchEvent[];
}

/** A later project event is a delivery barrier, and changes no issue-list page. The real quiet
 *  window outlasts the scheduler's deferred refresh, not a guessed delay before an assertion. */
async function eventBarrier(
  traffic: ApiRequests,
  events: HierarchyEvents,
  number: number
): Promise<void> {
  const before = events.received.at(-1)?.event.id ?? 0;
  await putProjectDefaultRepository(LIST_PROJECTS.a, `acme/hierarchy-barrier-${number}`);
  await events.event(
    (event) =>
      event.type === "project.updated" && event.project === LIST_PROJECTS.a && event.id > before
  );
  await expect
    .poll(() => traffic.quietFor(2 * MIN_REFETCH_INTERVAL_MS), { timeout: 30_000 })
    .toBe(true);
}

/** No event may read an unheld page, or a held page more than once in its delivery window. Each
 *  page is named by its place in the list's chain of pages. */
function expectRefreshWindow(
  sent: readonly ListRead[],
  places: readonly number[],
  unchanged = false
): void {
  if (unchanged) expect(sent).toHaveLength(0);
  for (const read of sent) expect(places).toContain(read.place);
  for (const place of places) {
    expect(
      sent.filter((read) => read.place === place).length,
      `the page at place ${place} reads at most once`
    ).toBeLessThanOrEqual(1);
  }
}

/** Holds that each held page at `places` has the rows of a fresh server read of that page, by
 *  offset (page p holds the rows from offset p * `LIST_PAGE`), its own rows without the row it
 *  overlaps, and that the drawn rows are the server's first rows. */
async function expectHeldPages(
  page: Page,
  reads: ListReads,
  shape: ListShape,
  identity: string,
  places: readonly number[]
): Promise<void> {
  for (const place of places) {
    const fresh = await listIssuesV2(
      { ...listQuery(shape), offset: place * LIST_PAGE },
      { via: page.context().request }
    );
    expect((reads.newest(identity, place)?.page?.items ?? []).map((row) => row.key)).toEqual(
      (fresh.items ?? []).map((row) => row.key)
    );
  }
  await scrollListToTop(page);
  const drawn = rowKeys(await drawnEntries(page));
  const fresh = await listIssuesV2(listQuery(shape), { via: page.context().request });
  expect(drawn).toEqual((fresh.items ?? []).slice(0, drawn.length).map((row) => row.key));
}

/** Makes k's update time older than exactly 120 descendants before the live measurement,
 *  through API writes only, so the second loaded page, not an unobserved page, contains k. */
async function putKOnSecondPage(tree: IssuesListHierarchySeed): Promise<void> {
  await createComment(tree.k, { body: "Place the deep child before the newer branch rows." });
  for (let first = 0; first < 120; first += 8) {
    await Promise.all(
      tree.children
        .slice(first, first + 8)
        .map((key, index) => patchIssue(key, { title: `Newer branch row ${first + index}` }))
    );
  }
}

// SLOW(>=2s): real event delivery and reconnect replay for two readers, followed by the
// scheduler's quiet window after each comment and parent change.
test("c-hierarchy step 7: only changed hierarchy pages refresh, and live, listed, replayed and page ancestry is cut for each reader", async ({
  page,
  browser,
}, testInfo) => {
  test.setTimeout(10 * 60_000);
  const tree = await seedIssuesListHierarchy();
  await putKOnSecondPage(tree);
  const shape: ListShape = { ancestor: tree.p, sort: "-updated" };
  const events = await watchHierarchyEvents(page);
  const reads = watchListReads(page);
  const traffic = watchApiRequests(page);
  const manager = await asUser(browser, LIST_WRITER, {
    baseURL: new URL(testInfo.project.use.baseURL!).origin,
  });
  const managerPage = await manager.newPage();
  const managerEvents = await watchHierarchyEvents(managerPage);
  let barrier = 0;
  try {
    await page.goto(`/issues?ancestor=${tree.p}&sort=-updated`);
    await managerPage.goto("/");
    await Promise.all([events.ready(), managerEvents.ready()]);
    await readList(page, reads, LIST_PAGE + 1);
    await reads.settled();
    const identity = reads.all.at(-1)!.list;
    expect(
      [...new Set(reads.all.map((read) => read.place))].sort((a, b) => (a ?? -1) - (b ?? -1))
    ).toEqual([0, 1]);
    expect(reads.newest(identity, 1)?.page?.items?.map((row) => row.key)).toContain(tree.k);

    await test.step("step 7a: an outside comment cannot change p's subtree", async () => {
      const from = reads.all.length;
      const comment = await createComment(tree.base.a1, { body: "Outside the hierarchy." });
      await events.event(
        (event) => event.type === "comment.created" && event.payload.id === comment.id
      );
      await eventBarrier(traffic, events, ++barrier);
      expectRefreshWindow(reads.all.slice(from), [0, 1], true);
      await expectHeldPages(page, reads, shape, identity, [0, 1]);
    });
    await test.step("step 7b: g2's live, listed, replayed and page hierarchy is reader-cut", async () => {
      const from = reads.all.length;
      const comment = await createComment(tree.g2, { body: "Below the private parent." });
      const isComment = (event: DispatchEvent) =>
        event.type === "comment.created" && event.payload.id === comment.id;
      const [readerEvent, managerEvent] = await Promise.all([
        events.event(isComment),
        managerEvents.event(isComment),
      ]);
      expectHierarchy(readerEvent.issue_list!, null, []);
      expectHierarchy(managerEvent.issue_list!, tree.c3, [tree.c3, tree.p]);
      for (const [who, live, watcher, via] of [
        ["R", readerEvent, events, page.context().request],
        ["M", managerEvent, managerEvents, manager.request],
      ] as const) {
        const listed = (await readIssueEvents(tree.g2, via)).find((event) => event.id === live.id);
        expect(listed, `${who}'s listing includes the same comment`).toBeDefined();
        const replayed = await watcher.replay(live);
        const parent = who === "R" ? null : tree.c3;
        const ancestors = who === "R" ? [] : [tree.c3, tree.p];
        expectHierarchy(listed!.issue_list!, parent, ancestors);
        expectHierarchy(replayed.issue_list!, parent, ancestors);
        const query = who === "R" ? { roots: true } : { ancestor: tree.p };
        const answer = await readAllPages({ ...query, sort: "rank", limit: LIST_PAGE }, via);
        const row = answer.items.find((issue) => issue.key === tree.g2);
        expect(row, `${who}'s page includes g2`).toBeDefined();
        expectHierarchy(row!, parent, ancestors);
      }
      await eventBarrier(traffic, events, ++barrier);
      expectRefreshWindow(reads.all.slice(from), [0, 1], true);
      await expectHeldPages(page, reads, shape, identity, [0, 1]);
    });
    await test.step("step 7c: k's complete chain moves it from page two to page one", async () => {
      const before = reads.newest(identity, 1)?.page?.items?.find((issue) => issue.key === tree.k);
      expectHierarchy(before!, tree.g1, [tree.g1, tree.c1, tree.p]);
      const from = reads.all.length;
      const comment = await createComment(tree.k, {
        body: "The deep child moves to the first page.",
      });
      const event = await events.event(
        (event) => event.type === "comment.created" && event.payload.id === comment.id
      );
      expectHierarchy(event.issue_list!, tree.g1, [tree.g1, tree.c1, tree.p]);
      await eventBarrier(traffic, events, ++barrier);
      expectRefreshWindow(reads.all.slice(from), [0, 1]);
      expect(reads.newest(identity, 0)?.page?.items?.[0]?.key).toBe(tree.k);
      expectHierarchy(reads.newest(identity, 0)!.page!.items![0]!, tree.g1, [
        tree.g1,
        tree.c1,
        tree.p,
      ]);
      await expectHeldPages(page, reads, shape, identity, [0, 1]);
    });
    await test.step("step 7d: reparenting c2 removes and restores the entire branch", async () => {
      for (const parent of [tree.q, tree.p]) {
        const from = reads.all.length;
        const start = events.received.length;
        await patchIssue(tree.c2, { parent });
        await expect
          .poll(() =>
            events.received
              .slice(start)
              .some(({ event }) => event.issue_key === tree.c2 && event.type === "issue.updated")
          )
          .toBe(true);
        await eventBarrier(traffic, events, ++barrier);
        expectRefreshWindow(reads.all.slice(from), [0, 1]);
        await expectHeldPages(page, reads, shape, identity, [0, 1]);
        const keys = rowKeys(await readList(page, reads));
        const answer = await readAllPages(listQuery(shape), page.context().request);
        expect(keys).toEqual(answer.items.map((row) => row.key));
        for (const key of [tree.c2, ...tree.children]) {
          expect(keys.includes(key), `${key} follows its moved branch`).toBe(parent === tree.p);
        }
      }
    });
    await test.step("step 7e: p leaves Roots only and returns when its parent is cleared", async () => {
      await page.goto("/issues?roots=true");
      await readList(page, reads);
      const rootsIdentity = reads.all.at(-1)!.list;
      const rootsReads = reads.all.filter((read) => read.list === rootsIdentity);
      expect(
        rootsReads.map((read) => read.place),
        "each read of Roots only follows the page before it"
      ).not.toContain(undefined);
      const held = [
        ...new Set(rootsReads.flatMap((read) => (read.place === undefined ? [] : [read.place]))),
      ];
      for (const parent of [tree.q, null]) {
        const from = reads.all.length;
        const start = events.received.length;
        await patchIssue(tree.p, { parent });
        await expect
          .poll(() =>
            events.received
              .slice(start)
              .some(({ event }) => event.issue_key === tree.p && event.type === "issue.updated")
          )
          .toBe(true);
        await eventBarrier(traffic, events, ++barrier);
        expectRefreshWindow(reads.all.slice(from), held);
        const keys = rowKeys(await readList(page, reads));
        const answer = await readAllPages(listQuery({ roots: true }), page.context().request);
        expect(keys).toEqual(answer.items.map((row) => row.key));
        expect(keys.includes(tree.p)).toBe(parent === null);
      }
    });
  } finally {
    await testInfo.attach("hierarchy event requests and frames", {
      body: JSON.stringify(
        {
          requests: traffic.requests,
          pages: reads.all,
          readerEvents: events.received,
          managerEvents: managerEvents.received,
        },
        null,
        2
      ),
      contentType: "application/json",
    });
    await manager.close();
  }
});
