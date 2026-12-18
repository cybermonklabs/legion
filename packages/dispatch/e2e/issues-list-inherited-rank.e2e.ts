/** c-effective, Verification v31: real API seed, real rank answers and a real completed stack
 *  pass. No SQL, unit fixture, browser-computed rank, fabricated pass or fabricated verdict is
 *  evidence. Each oracle inspects every row of a finite held-page snapshot with prefetch intact.
 *  The stack driver stops and waits for its second Dispatch before this page opens.
 *  @stack real the server answers each list page and its exact-key delivery rank, inherited
 *  along `blocked_by` chains, and holds back every issue of a project the reader may not see;
 *  its live socket delivers each write's event, and a second Dispatch stores the stack lending
 *  from the fixture's external GitHub facts */
import { execFile } from "node:child_process";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import type { DispatchEvent, LiveServerFrame } from "../web/src/api/types";
import { compareTimestamps } from "../web/src/lib/timestamps";
import { createIssue, patchIssue, putProjectDefaultRepository } from "./api";
import {
  expectHeldRankPages,
  expectRankMarks,
  expectRankReadPages,
  type RankPageOracle,
  type RankRead,
  rankListIdentity,
  readRank,
  setRankTabVisibility,
  watchRankReads,
} from "./issues-list-rank";
import {
  entriesOf,
  LIST_LABEL,
  LIST_PAGE,
  LIST_PROJECTS,
  LIST_READER,
  LIST_WRITER,
  type ListShape,
  listQuery,
  listRow,
  pickListControl,
  readAllPages,
  readList,
  rowKeys,
  scrollListToTop,
  seedIssuesList,
  watchListReads,
} from "./issues-list-seed";
import { isLiveSocket, watchLiveSockets } from "./live-socket-watch";
import { settledValue } from "./settled";
import { expect, test } from "./test";
import { watchApiRequests } from "./traffic";
import { asUser } from "./users";

const exec = promisify(execFile);
test.use({ signedIn: LIST_READER });

/** Every added issue is written through the normal create and patch paths, like the shared seed. */
async function file(project: string, title: string, labels: string[] = []) {
  const issue = await createIssue({ project, title, labels, priority: 2 });
  await patchIssue(issue.key, { status: "todo" });
  return issue.key;
}

function expectReadWindow(
  sent: readonly RankRead[],
  pages: readonly (readonly string[])[],
  exactly = false
) {
  for (const read of sent) {
    expect(
      pages,
      "a rank request names exactly the ordered keys of an allowed loaded page"
    ).toContainEqual(read.keys);
  }
  for (const keys of pages) {
    const count = sent.filter((read) => JSON.stringify(read.keys) === JSON.stringify(keys)).length;
    if (exactly) expect(count, `one rank request of ${keys[0]}'s page`).toBe(1);
    else expect(count, `at most one rank request of ${keys[0]}'s page`).toBeLessThanOrEqual(1);
  }
}

// SLOW(>=2s): API seed, real git/CI/window pass, finite held-page walks and live-event
// observation windows. The second Dispatch exits before any browser measurement starts.
test("c-effective: own board places, complete inherited sources and chains, dated stack lending, visibility and page-scoped event reads", async ({
  page,
  browser,
}, testInfo) => {
  test.setTimeout(10 * 60_000);
  const seed = await seedIssuesList();
  const v = await file(LIST_PROJECTS.a, "v: off-page mover");
  const v2 = await file(LIST_PROJECTS.a, "v2: off-page prerequisite");
  const r = page.context().request;
  const fullBefore = await readAllPages(listQuery({}), r);
  const last = fullBefore.items.filter((issue) => issue.key !== v && issue.key !== v2).at(-1)!.key;
  await patchIssue(v2, { rank: { after: last } });
  await patchIssue(v, { rank: { after: v2 } });
  // c-effective fixes the 300 labelled rows, not the total. Neutral API-created rows reserve
  // twelve more pages for inspection prefetch. Their writes also keep v/v2 below the updated
  // project-A pages in step 2. No prefetch is disabled, and every actual GET is checked below.
  for (let index = 0; index < 12 * LIST_PAGE; index += 1) {
    const filler = await createIssue({
      project: LIST_PROJECTS.a,
      title: `rank inspection filler ${index}`,
      priority: 2,
    });
    await patchIssue(filler.key, { rank: { before: v2 } });
  }
  const h = await file(LIST_PROJECTS.a, "h: high source");
  const m = await file(LIST_PROJECTS.b, "m: middle prerequisite");
  const l = await file(LIST_PROJECTS.a, "l: lower prerequisite");
  const s = await file(LIST_PROJECTS.c, "s: private high source");
  const t = await file(LIST_PROJECTS.a, "t: public prerequisite of a private issue");
  const u = await file(LIST_PROJECTS.b, "u: unrelated issue");
  const d = await file(LIST_PROJECTS.b, "d: done boundary", [LIST_LABEL]);
  const w1 = await file(LIST_PROJECTS.a, "w1: lower stack layer");
  const w2 = await file(LIST_PROJECTS.b, "w2: upper stack layer");
  await patchIssue(h, { blocked_by: [m] });
  await patchIssue(m, { blocked_by: [l] });
  await patchIssue(s, { blocked_by: [t] });
  await patchIssue(d, { blocked_by: [h], status: "done" });
  let before = seed.a1;
  for (const key of [s, d, h, w2, m, l, t, u, w1].reverse()) {
    await patchIssue(key, { rank: { before } });
    before = key;
  }
  for (const project of [LIST_PROJECTS.a, LIST_PROJECTS.b]) {
    await putProjectDefaultRepository(project, "acme/widgets");
  }
  await patchIssue(w1, { external_links: [{ url: "https://github.com/acme/widgets/pull/1" }] });
  await patchIssue(w2, { external_links: [{ url: "https://github.com/acme/widgets/pull/2" }] });
  const fixtureOutput = testInfo.outputPath("stack-pass");
  await exec(
    "bun",
    [fileURLToPath(new URL("./issues-list-stack-pass.ts", import.meta.url)), w1, w2, fixtureOutput],
    {
      cwd: fileURLToPath(new URL("../", import.meta.url)),
      env: process.env,
      timeout: 5 * 60_000,
      killSignal: "SIGTERM",
      maxBuffer: 16 * 1024 * 1024,
    }
  );
  const pass = JSON.parse(readFileSync(`${fixtureOutput}/stack-pass.json`, "utf8")) as {
    pid: number;
    started_at: string;
    pass_at: string;
    stopped_at: string;
    exit_code: number | null;
  };
  expect(pass.pid).toBeGreaterThan(0);
  expect(pass.exit_code, "the second Dispatch drained and exited before browser work").toBe(0);
  expect(compareTimestamps(pass.pass_at, pass.started_at)).toBeGreaterThanOrEqual(0);
  expect(compareTimestamps(pass.pass_at, pass.stopped_at)).toBeLessThanOrEqual(0);
  await testInfo.attach("second-dispatch-start-pass-stop", {
    path: `${fixtureOutput}/stack-pass.json`,
    contentType: "application/json",
  });

  const traffic = watchApiRequests(page);
  const lists = watchListReads(page);
  const ranks = watchRankReads(page, lists);
  const sockets = watchLiveSockets(page);
  const events: DispatchEvent[] = [];
  page.on("websocket", (socket) => {
    if (!isLiveSocket(socket)) return;
    socket.on("framereceived", ({ payload }) => {
      const frame = JSON.parse(String(payload)) as LiveServerFrame;
      if (frame.type === "event") events.push(frame.event);
    });
  });
  const oracles: { step: string; pages: RankPageOracle[] }[] = [];
  const steps: { step: string; reads: readonly RankRead[] }[] = [];
  let shape: ListShape = {};
  let label = "step 1";
  let rankStart = 0;
  let rankEnd: number | undefined;
  const quiet = async () => {
    await expect
      .poll(() => traffic.quietFor(2 * MIN_REFETCH_INTERVAL_MS), { timeout: 30_000 })
      .toBe(true);
    await lists.settled();
    await ranks.settled();
  };
  const begin = async (next: string) => {
    await quiet();
    expectOffPage();
    if (label === "step 8 hidden") {
      expect(
        window(),
        "step 8 hidden request row: no rank read through the transition to shown"
      ).toHaveLength(0);
      steps.push({ step: label, reads: window() });
    }
    label = next;
    rankStart = ranks.all.length;
    rankEnd = undefined;
    ranks.step(next);
  };
  const window = () => ranks.all.slice(rankStart, rankEnd);
  const held = async () => {
    const identity = rankListIdentity(page.url());
    // The table counts held data, not mounted rows. Address changes reset its page count,
    // even when returning to answers already in the cache without another GET.
    const count = await settledValue("the current list's held row count", () =>
      page
        .locator("table:has([data-issue-key])")
        .evaluate(
          (table) =>
            Number(table.getAttribute("aria-rowcount")) - table.querySelectorAll("thead tr").length
        )
    );
    expect(Number.isSafeInteger(count) && count > 0, "the current list holds rows").toBe(true);
    const pages: string[][] = [];
    for (let place = 0; place * LIST_PAGE < count; place += 1) {
      const read = lists.newest(identity, place);
      if (!read?.page) {
        throw new Error(`the current list's loaded page at place ${place} never answered`);
      }
      // The page's own rows: a later page's answer begins with the row it overlaps.
      const keys = (read.page.items ?? []).map((issue) => issue.key);
      expect(keys.length, "the table and exact held page sizes agree").toBe(
        Math.min(LIST_PAGE, count - place * LIST_PAGE)
      );
      pages.push(keys);
    }
    return pages;
  };
  const expectOffPage = () => {
    const violations: {
      readIndex: number;
      list: string;
      place?: number;
      step?: string;
      issue: string;
      field: "keys" | "rank_inputs" | "done_boundary";
      prohibitedKey: string;
    }[] = [];
    for (const [readIndex, read] of lists.all.entries()) {
      if (!read.page) continue;
      // Every row the answer held: its own rows and the row a later page overlaps.
      const keys = [
        ...(read.page.overlap === null ? [] : [read.page.overlap]),
        ...(read.page.items ?? []),
      ].map((issue) => issue.key);
      for (const key of [v, v2]) {
        if (keys.includes(key))
          violations.push({
            readIndex,
            list: read.list,
            place: read.place,
            issue: key,
            field: "keys",
            prohibitedKey: key,
          });
      }
    }
    for (const [readIndex, read] of ranks.all.entries()) {
      if (!read.answer || !("order" in read.answer)) continue;
      for (const entry of read.answer.order) {
        for (const key of [v, v2]) {
          for (const field of ["rank_inputs", "done_boundary"] as const) {
            if (entry[field].includes(key))
              violations.push({
                readIndex,
                list: read.list,
                step: read.step,
                issue: entry.issue,
                field,
                prohibitedKey: key,
              });
          }
        }
      }
    }
    expect(
      violations,
      `${label}: v/v2 stay beyond EVERY browser-loaded page and supply no rank input or done boundary`
    ).toEqual([]);
  };
  const oracle = async (named = [h, m, l, t, u, w1]) => {
    await quiet();
    // End the event observation BEFORE scrolling. Inspect only this captured page set, while
    // recording ordinary prefetch as oracle/setup traffic rather than enlarging the snapshot.
    const snapshot = await held();
    rankEnd = ranks.all.length;
    steps.push({ step: label, reads: window() });
    ranks.step(`${label} oracle/setup`);
    const identity = rankListIdentity(page.url());
    const pages: RankPageOracle[] = [];
    for (const [at, keys] of snapshot.entries()) {
      pages.push({
        list: identity,
        place: at,
        keys,
        answer: await readRank(r, keys),
        comparedKeys: [],
        comparedCount: 0,
      });
    }
    oracles.push({ step: label, pages });
    expectOffPage();
    // Read only as many fresh pages as the snapshot holds rows: the rest are never compared.
    const heldRows = snapshot.flat();
    const freshList = await readAllPages(listQuery(shape), r, heldRows.length);
    expect(heldRows, `${label}: every held row keeps its own fresh server place`).toEqual(
      freshList.items.slice(0, heldRows.length).map((issue) => issue.key)
    );
    for (const key of named)
      expect(snapshot[0], `${label}: the required row ${key} is on the first page`).toContain(key);
    const violations: {
      pageIndex: number;
      list: string;
      place: number;
      issue: string | null;
      field: "answer" | "rank_inputs" | "done_boundary";
      prohibitedKey: string;
    }[] = [];
    for (const [pageIndex, { list, place, answer }] of pages.entries()) {
      if (JSON.stringify(answer).includes(s))
        violations.push({
          pageIndex,
          list,
          place,
          issue: null,
          field: "answer",
          prohibitedKey: s,
        });
      for (const entry of answer.order) {
        for (const key of [v, v2]) {
          for (const field of ["rank_inputs", "done_boundary"] as const) {
            if (entry[field].includes(key))
              violations.push({
                pageIndex,
                list,
                place,
                issue: entry.issue,
                field,
                prohibitedKey: key,
              });
          }
        }
      }
    }
    expect(
      violations,
      `${label}: no hidden project leaks through any rank answer and off-page writes affect no captured input or boundary`
    ).toEqual([]);
    await expectHeldRankPages(page, pages, async () => {
      await lists.settled();
      await ranks.settled();
    });
    await quiet();
    expectOffPage();
    return pages;
  };
  const write = async (key: string, change: Parameters<typeof patchIssue>[1]) => {
    const lastId = events.at(-1)?.id ?? 0;
    await patchIssue(key, change, { login: LIST_WRITER });
    await expect
      .poll(() => events.some((event) => event.issue_key === key && event.id > lastId))
      .toBe(true);
  };
  const barrier = async () => {
    await write(v2, { title: `v2 delivery barrier ${label}` });
    await quiet();
  };

  try {
    ranks.step(label);
    await page.goto("/issues");
    const read = await readList(page, lists, LIST_PAGE + 1);
    await quiet();
    await expect.poll(() => sockets.received.includes("events_start")).toBe(true);
    const full = await readAllPages(listQuery({}), r);
    expect(full.items.some((issue) => issue.key.startsWith(`${LIST_PROJECTS.c}-`))).toBe(false);
    expect(
      rowKeys(read),
      "step 1 order row: the browser uses own board order, not effective order"
    ).toEqual(rowKeys(entriesOf(full.items)).slice(0, rowKeys(read).length));
    const initialPages = await held();
    expect(
      initialPages.map((keys) => keys.length),
      "exactly two complete pages are loaded"
    ).toEqual([LIST_PAGE, LIST_PAGE]);
    for (const key of [h, m, l, w1, w2, t, u]) expect(initialPages[0]).toContain(key);
    for (const key of [v, v2]) expect(initialPages.flat()).not.toContain(key);
    const firstAnswers = await Promise.all(initialPages.map((keys) => readRank(r, keys)));
    for (const answer of firstAnswers) {
      for (const entry of answer.order) {
        for (const key of [v, v2]) {
          expect(entry.rank_inputs).not.toContain(key);
          expect(entry.done_boundary).not.toContain(key);
        }
      }
    }
    for (const entry of firstAnswers[0]!.order) {
      for (const input of [...entry.rank_inputs, ...entry.done_boundary])
        expect(initialPages[1]).not.toContain(input);
    }
    expectReadWindow(window(), initialPages, true);
    const first = firstAnswers[0]!;
    const entryOf = (key: string) => first.order.find((entry) => entry.issue === key)!;
    const own = initialPages[0]!;
    const effective = first.order.map((entry) => entry.issue);
    for (const key of [m, l, w2]) {
      expect(
        own.indexOf(key),
        "the own-order comparison has every conflicting key"
      ).toBeGreaterThanOrEqual(0);
      expect(
        effective.indexOf(key),
        "the effective-order comparison has every conflicting key"
      ).toBeGreaterThanOrEqual(0);
    }
    for (const key of [m, l]) {
      expect(own.indexOf(key), "own board order puts w2 before m/l").toBeGreaterThan(
        own.indexOf(w2)
      );
      expect(
        effective.indexOf(key),
        "effective order puts m/l before w2, so control c changes row order"
      ).toBeLessThan(effective.indexOf(w2));
    }
    expect(effective, "the effective-order control is non-vacuous").not.toEqual(own);
    expect(entryOf(m)).toMatchObject({
      inherits: true,
      rank_source: h,
      rank_chain: [{ issue: h, blocked_by: m }],
    });
    expect(entryOf(l)).toMatchObject({
      inherits: true,
      rank_source: h,
      rank_chain: [
        { issue: h, blocked_by: m },
        { issue: m, blocked_by: l },
      ],
    });
    for (const key of [h, t, u, w1])
      expect(entryOf(key)).toMatchObject({ inherits: false, rank_chain: [] });
    expect(entryOf(h).done_boundary).toContain(d);
    expect(first.stack_lending.filter((loan) => loan.issue === w1)).toEqual([
      {
        issue: w1,
        pull_request: { repository: "acme/widgets", number: 1 },
        lender: w2,
        lender_pull_request: { repository: "acme/widgets", number: 2 },
        stack: { repository: "acme/widgets", number: 1, trunk: "main" },
        pass_at: pass.pass_at,
      },
    ]);
    const owner = await asUser(browser, LIST_WRITER);
    try {
      const control = await readRank(owner.request, [t]);
      expect(
        control.order[0],
        "the privileged control actually reaches the hidden lender"
      ).toMatchObject({ inherits: true, rank_source: s });
    } finally {
      await owner.close();
    }
    await oracle();
    await expect(listRow(page, t)).not.toContainText(s);

    await begin("step 2");
    await pickListControl(page, "Sort by", "Last updated");
    await pickListControl(page, "Project", LIST_PROJECTS.a);
    shape = { project: [LIST_PROJECTS.a], sort: "-updated" };
    await quiet();
    for (const key of [m, u])
      expect((await held()).flat(), "the filtered server pages exclude m/u").not.toContain(key);
    await expect(listRow(page, m)).toHaveCount(0);
    await expect(listRow(page, u)).toHaveCount(0);
    const filtered = await oracle([h, l, t, w1]);
    for (const key of [h, l, t, w1]) {
      expect(filtered[0]!.answer.order.find((entry) => entry.issue === key)).toEqual(
        first.order.find((entry) => entry.issue === key)
      );
    }
    expect(filtered[0]!.answer.stack_lending.filter((loan) => loan.issue === w1)).toEqual(
      first.stack_lending.filter((loan) => loan.issue === w1)
    );
    await pickListControl(page, "Project", LIST_PROJECTS.a);
    await pickListControl(page, "Sort by", "Board order");
    shape = {};
    await readList(page, lists, LIST_PAGE + 1);
    await scrollListToTop(page);
    await quiet();

    await begin("step 3");
    await write(h, { title: "h: retitled from another session" });
    await barrier();
    await expect(listRow(page, h)).toContainText("h: retitled from another session");
    expect(window(), "step 3 request row: a title edit reads no ranks").toHaveLength(0);
    await oracle();

    await begin("step 4");
    await write(v, { rank: { before: v2 } });
    await barrier();
    const offPage = await readAllPages(listQuery({}), r);
    expect(offPage.items.findIndex((issue) => issue.key === v)).toBeGreaterThanOrEqual(
      2 * LIST_PAGE
    );
    expect(offPage.items.findIndex((issue) => issue.key === v2)).toBeGreaterThanOrEqual(
      2 * LIST_PAGE
    );
    expect(window(), "step 4 request row: an unaffected off-page move reads no ranks").toHaveLength(
      0
    );
    await oracle();

    for (const [name, blocked_by] of [
      ["add", [v2]],
      ["remove", []],
    ] as const) {
      await begin(`step 5 ${name}`);
      await write(v, { blocked_by: [...blocked_by] });
      await barrier();
      expect(window(), `step 5 ${name} request row: an off-page link reads no ranks`).toHaveLength(
        0
      );
      await oracle();
    }

    await begin("step 6");
    const beforeMove = await held();
    // Keep h above m: removing h's link in step 7 must change the visible source/chain.
    await write(h, { rank: { after: w2, before: m } });
    await barrier();
    const moved = await oracle();
    expect(moved[0]!.keys, "step 6 actually changes h's own first-page position").not.toEqual(
      beforeMove[0]
    );
    for (const key of [m, l]) {
      expect(
        moved[0]!.answer.order.find((entry) => entry.issue === key),
        "h still supplies the inherited rank before step 7 removes its link"
      ).toMatchObject({
        inherits: true,
        rank_source: h,
      });
    }
    const firstVariants = [beforeMove[0]!, moved[0]!.keys];
    expect(
      window().length,
      "step 6 request row: at most one rank read in total"
    ).toBeLessThanOrEqual(1);
    expectReadWindow(window(), firstVariants);
    expect(
      window().some((read) => JSON.stringify(read.keys) === JSON.stringify(beforeMove[1])),
      "step 6 never rereads the second page"
    ).toBe(false);

    await begin("step 7");
    await write(h, { blocked_by: [] });
    await barrier();
    const unlinked = await oracle();
    expect(window().length, "step 7 request row: at most one first-page read").toBeLessThanOrEqual(
      1
    );
    expectReadWindow(window(), [unlinked[0]!.keys]);
    expect(unlinked[0]!.answer.order.find((entry) => entry.issue === m)).toMatchObject({
      inherits: false,
      rank_chain: [],
    });
    expect(unlinked[0]!.answer.order.find((entry) => entry.issue === l)).toMatchObject({
      inherits: true,
      rank_source: m,
      rank_chain: [{ issue: m, blocked_by: l }],
    });

    await begin("step 8 hidden");
    await setRankTabVisibility(page, "hidden");
    await write(h, { rank: { after: d, before: w2 } });
    await barrier();
    expect(window(), "step 8 hidden request row: no rank read while hidden").toHaveLength(0);
    // Do not scroll while hidden: inspection must not cause prefetch outside the no-read window.
    // Keep the named mounted-row checks, then inspect every captured row after showing the tab.
    const hiddenPages: RankPageOracle[] = await Promise.all(
      (await held()).map(async (keys, at) => ({
        list: rankListIdentity(page.url()),
        place: at,
        keys,
        answer: await readRank(r, keys),
        comparedKeys: [],
        comparedCount: 0,
      }))
    );
    oracles.push({ step: label, pages: hiddenPages });
    for (const one of hiddenPages) {
      const named = [h, m, l, t, u, w1].filter((key) => one.keys.includes(key));
      await expectRankMarks(page, one.answer, named);
      one.comparedKeys.push(...named);
      one.comparedCount = named.length;
      expect(
        JSON.stringify(one.answer),
        `${label}: no hidden project leaks through the rank answer`
      ).not.toContain(s);
    }
    await begin("step 8 shown");
    await setRankTabVisibility(page, "visible");
    await barrier();
    const shown = await oracle();
    expect(window(), "step 8 shown request row: exactly one read of the first page").toHaveLength(
      1
    );
    expectReadWindow(window(), [shown[0]!.keys], true);

    await begin("step 9 filter");
    await pickListControl(page, "Does not have label", LIST_LABEL);
    shape = { nolabel: [LIST_LABEL] };
    await quiet();
    expect((await held()).flat()).not.toContain(d);
    await expect(listRow(page, d)).toHaveCount(0);
    const excluded = await oracle();
    expect(excluded[0]!.answer.order.find((entry) => entry.issue === h)!.done_boundary).toContain(
      d
    );
    expect(excluded[0]!.keys).not.toContain(d);
    for (const [status, inherited] of [
      ["todo", true],
      ["done", false],
    ] as const) {
      await begin(`step 9 ${status}`);
      await write(d, { status });
      await barrier();
      const reopened = await oracle();
      expect(
        window().length,
        `step 9 ${status} request row: at most one first-page read`
      ).toBeLessThanOrEqual(1);
      expectReadWindow(window(), [reopened[0]!.keys]);
      expect(reopened[0]!.keys).not.toContain(d);
      const hEntry = reopened[0]!.answer.order.find((entry) => entry.issue === h)!;
      expect(hEntry).toMatchObject(
        inherited
          ? { inherits: true, rank_source: d, rank_chain: [{ issue: d, blocked_by: h }] }
          : { inherits: false, rank_chain: [] }
      );
    }

    await quiet();
    expectOffPage();
    expectRankReadPages(ranks);
  } finally {
    await testInfo.attach("rank-requests-queries-oracles", {
      body: JSON.stringify(
        {
          steps,
          requests: ranks.all,
          listQueries: ranks.listQueries,
          listReads: lists.all,
          queryRequests: ranks.queryRequests,
          otherApiRequests: traffic.requests,
          events,
          oracles,
        },
        null,
        2
      ),
      contentType: "application/json",
    });
  }
});
