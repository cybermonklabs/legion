/**
 * Two cold landings of a project's document page, whose route chunk has arrived before the
 * landing answers, draw the page from the landing without its skeleton: the page renders in the
 * commit the landing's answer starts, so its reads and the margin's go out in one draw.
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
 * answer until the page's route chunk has arrived makes the skeleton certain where the page
 * suspends, so this row fails on every run where the landing row fails only when its timing falls
 * that way. The margin's chunk is not held for: the entry starts only the page's route chunk
 * beside the landing read of a project's document page (`preloadRouteChunk` in `web/src/app.tsx`),
 * so the page asks for the margin's chunk only once it draws, and the margin's cards start their
 * reads in the margin's place whether or not that chunk has arrived (`MarginCardReads`).
 *
 * What a READ and a WAVE are is what `e2e/landing-reads.e2e.ts` says they are
 * (`e2e/landing-waves.ts`). The skeleton is the route's fallback (`IssuePageFallback` in
 * `web/src/app.tsx`), the `aria-busy` block that stands in `#main-content` while a page's code
 * loads.
 *
 * @stack real it holds the real server's landing until the page's route chunk has arrived and
 * reads what the page draws from that answer, which a recording cannot time
 */
import type { Page, Request } from "@playwright/test";

import {
  createArtifactAsk,
  createArtifactComment,
  createIssue,
  createProject,
  createProjectDocument,
} from "./api";
import { asSession } from "./inbox-threads";
import {
  landingAnsweredAt,
  namedInMargin,
  recordReads,
  stamp,
  WAVE_BOUND,
  wavesOf,
} from "./landing-waves";
import { issueReferenceName } from "./reference-surfaces";
import { expect, test } from "./test";
import { asUser } from "./users";

/** The chunk the landing's answer is held for: the document page's route chunk, the one chunk the
 *  entry starts beside the landing read of a project's document page. */
const HELD_FOR = [/^\/assets\/DocumentPage-[^/]+\.js$/] as const;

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
        namedInMargin(page, landing.item, citedName),
        `${landing.name} never drew its own content`
      ).toBeVisible();
      const until = performance.now() - from;
      const waves = wavesOf(reads.filter((read) => read.startedAt <= until));
      // Read once, at the window's close: the content shows, so the landing has answered.
      const landedAt = await landingAnsweredAt(page);
      // Read once, at the window's close: every skeleton committed before that moment is already
      // recorded.
      const skeletons = await page.evaluate(() => {
        const kept = document.documentElement.dataset.skeletonShownAt;
        return kept === undefined ? [] : kept.split(",").map(Number);
      });
      if (landedAt === undefined) throw new Error(`${landing.name}: the page read no landing`);
      const after = skeletons.filter((at) => at >= landedAt).map((at) => at - landedAt);
      printed.push(
        `${landing.name} (${landing.address}): ${waves.flat().length} reads in ${waves.length} ` +
          `wave(s); skeleton shown ${after.length} time(s) after the landing answered` +
          (after.length > 0 ? `, ${after.map((ms) => stamp(ms)).join(", ")} after it` : "")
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
