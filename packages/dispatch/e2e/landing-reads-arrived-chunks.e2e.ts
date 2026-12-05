/**
 * Two cold landings of a project's document page, whose route chunk and margin chunk have both
 * arrived before the landing answers, draw the page from the landing without its skeleton: the
 * page and the margin render in the commit the landing's answer starts, so the page's reads and
 * the margin's go out in one draw. It measures cold landings against the real server, whose
 * answer the row holds until the chunks have arrived, which a recording cannot answer for.
 *
 * Why this row exists. Check `3376056c` of dispatch://INFRA-6276 holds every page the landing row
 * drives to two waves of reads (R9). The tester of dispatch://INFRA-6276 measured, at `2baf5533`,
 * which loads the page and the margin through React's plain `lazy`, the two document pages of the
 * landing row (`e2e/landing-reads.e2e.ts`) and the two of `e2e/landing-reads-held-engine.e2e.ts`
 * draw in three waves in 3 of 34 cold loads with nothing held, and the page's first read after the
 * landing start 314 to 580 ms after the landing answered in every one of them. At `323e0ffb`,
 * whose dashboard rendered a chunk that had arrived without suspending (`heldLazy`), the same
 * loads drew in two waves in 12 of 12, that read starting 107 to 284 ms after the landing. A
 * `lazy` suspends once on its first render even when its module has arrived, so the page commits
 * its skeleton after the landing has answered, and React holds the next reveal up to 300 ms after
 * that commit (its fallback throttle). In the loads that drew three waves, the margin's reads went
 * out at one reveal and the document's text read 298 ms later, at the next. Holding the landing's
 * answer until both chunks have arrived makes the skeleton certain where the page suspends, so this
 * row fails on every run where the landing row fails only when its timing falls that way.
 *
 * What a READ and a WAVE are is what `e2e/landing-reads.e2e.ts` says they are. The skeleton is the
 * route's fallback (`IssuePageFallback` in `web/src/app.tsx`), the `aria-busy` block that stands in
 * `#main-content` while a page's code loads.
 */
import type { Locator, Page, Request } from "@playwright/test";

import {
  createArtifactAsk,
  createArtifactComment,
  createIssue,
  createProject,
  createProjectDocument,
} from "./api";
import { documentEditor } from "./editor";
import { asSession } from "./inbox-threads";
import { issueReferenceName } from "./reference-surfaces";
import { expect, test } from "./test";
import { asUser } from "./users";

/** The bound R9 of dispatch://INFRA-6276 sets on every landing. */
const WAVE_BOUND = 2;

/** The chunks the landing's answer is held for: the document page's route chunk and the margin's. */
const HELD_FOR = [/^\/assets\/DocumentPage-[^/]+\.js$/, /^\/assets\/Margin-[^/]+\.js$/] as const;

interface Read {
  readonly path: string;
  respondedAt: number;
  readonly startedAt: number;
}

/** Every read the page sends, timed from `from`, as `e2e/landing-reads.e2e.ts` records them. */
function recordReads(page: Page, from: number): Read[] {
  const reads: Read[] = [];
  const pending = new Map<Request, Read>();
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (request.method() !== "GET") return;
    if (!url.pathname.startsWith("/api/") && !url.pathname.startsWith("/auth/")) return;
    const read = {
      path: url.pathname + url.search,
      respondedAt: Number.POSITIVE_INFINITY,
      startedAt: performance.now() - from,
    };
    reads.push(read);
    pending.set(request, read);
  });
  page.on("response", (response) => {
    const read = pending.get(response.request());
    if (read === undefined) return;
    read.respondedAt = performance.now() - from;
    pending.delete(response.request());
  });
  return reads;
}

/** The waves of `reads`, by the rule of `wavesOf` in `e2e/landing-reads.e2e.ts`. */
function wavesOf(reads: readonly Read[]): Read[][] {
  const ordered = [...reads].sort((left, right) => left.startedAt - right.startedAt);
  const waves: Read[][] = [];
  let wave: Read[] = [];
  let firstAnswer = Number.POSITIVE_INFINITY;
  for (const read of ordered) {
    if (wave.length > 0 && read.startedAt >= firstAnswer) {
      waves.push(wave);
      wave = [];
      firstAnswer = Number.POSITIVE_INFINITY;
    }
    wave.push(read);
    firstAnswer = Math.min(firstAnswer, read.respondedAt);
  }
  if (wave.length > 0) waves.push(wave);
  return waves;
}

/** Resolves once every chunk of `HELD_FOR` has arrived and no script the page asked for is still
 *  on its way, so each chunk's `import()` has what it needs before the landing answers. */
function chunksArrived(page: Page): Promise<void> {
  const arrived = new Set<number>();
  const loading = new Set<Request>();
  const done = Promise.withResolvers<void>();
  const settle = (): void => {
    if (arrived.size === HELD_FOR.length && loading.size === 0) done.resolve();
  };
  page.on("request", (request) => {
    if (new URL(request.url()).pathname.endsWith(".js")) loading.add(request);
  });
  page.on("requestfinished", (request) => {
    const path = new URL(request.url()).pathname;
    HELD_FOR.forEach((chunk, index) => {
      if (chunk.test(path)) arrived.add(index);
    });
    loading.delete(request);
    settle();
  });
  return done.promise;
}

test("a document page whose chunks arrived before the landing draws from it without its skeleton", async ({
  browser,
}) => {
  await createProject({ key: "CHUNK", name: "Arrived chunks" });
  const cited = await createIssue({ project: "CHUNK", title: "The issue the margin cites" });
  const citedName = issueReferenceName({
    key: cited.key,
    status: cited.status,
    title: cited.title,
  });
  // A margin item of the document page, beside the document's first block, with the cited issue
  // named in it (the landing row's `documentWith` and `namedIssue`).
  const namedInMargin = (page: Page, item: string): Locator =>
    page
      .locator("body")
      .filter({ has: documentEditor(page).locator("[data-block-id]") })
      .getByTestId("margin-sheet")
      .locator(`[data-margin-item="${item}"]`)
      .getByRole("link", { exact: true, name: citedName });

  const remarks = await createProjectDocument("CHUNK", {
    content: "# Remarks\n\nWhat the readers remarked on.\n",
    name: "remarks.md",
  });
  const remark = await createArtifactComment(
    remarks.artifact.id,
    { body: `Measured where dispatch://${cited.key} counts it.` },
    asSession()
  );
  const pending = await createProjectDocument("CHUNK", {
    content: "# Pending\n\nWhat the landing still asks of its reader.\n",
    name: "pending.md",
  });
  const ask = await createArtifactAsk(
    pending.artifact.id,
    { question: `Does it need dispatch://${cited.key}?` },
    asSession()
  );

  const landings = [
    {
      address: `/projects/CHUNK/documents/${remarks.artifact.slug}`,
      item: remark.id,
      name: "document page holding a comment that cites an issue",
    },
    {
      address: `/projects/CHUNK/documents/${pending.artifact.slug}`,
      item: ask.id,
      name: "document page holding an open ask",
    },
  ] as const;

  const faults: string[] = [];
  const printed: string[] = [];
  for (const landing of landings) {
    const context = await asUser(browser, "alice");
    try {
      // Each time the route's skeleton comes onto the screen, on the page's own clock, kept as a
      // list of times in the root element's `data-skeleton-shown-at`.
      await context.addInitScript(() => {
        let showing = false;
        new MutationObserver(() => {
          const now = document.querySelector('#main-content [aria-busy="true"]') !== null;
          if (now && !showing) {
            const root = document.documentElement;
            const kept = root.dataset.skeletonShownAt;
            const at = String(performance.now());
            root.dataset.skeletonShownAt = kept === undefined ? at : `${kept},${at}`;
          }
          showing = now;
        }).observe(document, { attributes: false, childList: true, subtree: true });
      });
      const page = await context.newPage();
      const arrived = chunksArrived(page);
      await page.route("**/api/v1/landing?*", async (route) => {
        await arrived;
        await route.continue();
      });
      const from = performance.now();
      const reads = recordReads(page, from);
      await page.goto(landing.address);
      await expect(
        namedInMargin(page, landing.item),
        `${landing.name} never drew its own content`
      ).toBeVisible();
      const until = performance.now() - from;
      const waves = wavesOf(reads.filter((read) => read.startedAt <= until));
      // Read once, at the window's close: the content shows, so the landing has answered and
      // every skeleton committed before that moment is already recorded.
      const { landedAt, skeletons } = await page.evaluate(() => {
        const entry = performance
          .getEntriesByType("resource")
          .find((resource) => new URL(resource.name).pathname === "/api/v1/landing");
        const kept = document.documentElement.dataset.skeletonShownAt;
        return {
          landedAt: entry instanceof PerformanceResourceTiming ? entry.responseEnd : undefined,
          skeletons: kept === undefined ? [] : kept.split(",").map(Number),
        };
      });
      if (landedAt === undefined) throw new Error(`${landing.name}: the page read no landing`);
      const after = skeletons.filter((at) => at >= landedAt).map((at) => at - landedAt);
      printed.push(
        `${landing.name} (${landing.address}): ${waves.flat().length} reads in ${waves.length} ` +
          `wave(s); skeleton shown ${after.length} time(s) after the landing answered` +
          (after.length > 0
            ? `, ${after.map((ms) => `${ms.toFixed(1)} ms`).join(", ")} after it`
            : "")
      );
      if (after.length > 0) {
        faults.push(`the ${landing.name} drew its skeleton after the landing had answered`);
      }
      if (waves.length > WAVE_BOUND) {
        faults.push(`the ${landing.name} took ${waves.length} waves, over the ${WAVE_BOUND}`);
      }
    } finally {
      await context.close();
    }
  }
  console.log(`LANDING-READS-ARRIVED-CHUNKS\n${printed.join("\n")}`);
  expect(faults, printed.join("\n")).toEqual([]);
});
