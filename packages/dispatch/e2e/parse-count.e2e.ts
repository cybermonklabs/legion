/**
 * Every page that draws stored text draws the reading Go sent with it, and parses no markdown in
 * either of the browser's engines or in the stored-text reader.
 *
 * Each row here opens every page of the inventory (`e2e/stored-text-pages.ts`), each in a page of
 * its own, waits for the stored texts the walk seeded to be on it - a body formatted, so the row
 * is never a count of a page that drew nothing - and reads the counters `e2e/parse-counting.ts`
 * installs, which say how that count reaches a built page. The second row is the control: the
 * same pages, served with every tree stripped from their answers, draw the same words by parsing
 * the markdown themselves, and the counter sees those parses. The last row holds the counter's
 * record of the scripts each page asks for, which the first row reads.
 *
 * @stack real every row that walks the pages counts what the browser parsed while the page drew a
 * text the live server stored, which is the whole claim: a recording would answer the trees a
 * recording holds rather than the trees this server sends, and its first row seeds the texts the
 * rest of the file counts over, which only a live server does
 */
import { type BrowserContext, expect, test } from "@playwright/test";

import {
  countParses,
  type ParseCounts,
  readParseCounts,
  readScriptRequests,
  rewrittenParseCallSites,
  rewrittenStoredReaderCallSites,
  storedReaderRequests,
} from "./parse-counting";
import { resetDatabase } from "./reset";
import {
  newIssuePageViews,
  type PageEntry,
  type StoredTextSurface,
  storedTextRoutes,
  storedTextSurfaces,
  todayIssuePageViews,
} from "./stored-text-pages";
import { seedStoredTexts } from "./stored-text-seed";
import { type Surface, surfaces } from "./stored-text-surfaces";
import { serveWithoutDisplayTrees } from "./strip-trees";
import { asUser } from "./users";

/** One surface's counts, under its own name: a walk compares whole objects, so the page that
 *  parsed is named in the comparison rather than found by its place in the list. A surface whose
 *  showing failed carries what it failed with beside the counts its page made. */
interface SurfaceParses extends ParseCounts {
  readonly failure?: string;
  /** How many times the page asked for the stored-text reader's chunk. */
  readonly storedReaderRequests: number;
  readonly surface: StoredTextSurface;
}

/** What one surface's page made and drew. */
interface SurfaceWalk {
  readonly parses: SurfaceParses;
  /** How many `/assets/*.js` requests the counter recorded for the page. */
  readonly scripts: number;
  readonly words: readonly string[];
}

/**
 * Opens a page of `context`, shows `surface` on it and answers what it parsed and drew.
 *
 * The surface names itself in whatever showing it fails with, and the walk goes on past it: each
 * walk below is one test over every surface, so the surface that drew nothing has to be in the
 * failure itself and not only in the line number under it, and a page that drew nothing must not
 * hide what the pages after it did. And the stored text has to stand in place of the document
 * rather than beside an apology for it: a view that gave up and drew its error can still leave the
 * word the walk waits for somewhere else on the page. Both readings hold wherever a surface is
 * opened, with the trees served or stripped, so both are read here.
 */
async function parsesOf(context: BrowserContext, surface: Surface): Promise<SurfaceWalk> {
  const page = await context.newPage();
  try {
    let failure: string | undefined;
    let words: readonly string[] = [];
    try {
      await surface.show(page);
      await expect(
        page.getByText(/Could not load/),
        `${surface.name} drew an error in place of its document`
      ).toHaveCount(0);
      words = await surface.words(page);
    } catch (cause) {
      failure = `drew no stored text: ${cause instanceof Error ? cause.message : String(cause)}`;
    }
    return {
      parses: {
        ...(await readParseCounts(page)),
        ...(failure === undefined ? {} : { failure }),
        storedReaderRequests: storedReaderRequests(page),
        surface: surface.name,
      },
      scripts: readScriptRequests(page).length,
      words,
    };
  } finally {
    await page.close();
  }
}

/** Every surface of `pages`, in order, each in a page of `context` of its own. */
async function walk(context: BrowserContext, pages: readonly Surface[]): Promise<SurfaceWalk[]> {
  const walked: SurfaceWalk[] = [];
  for (const surface of pages) walked.push(await parsesOf(context, surface));
  return walked;
}

/** How long one page of a walk may take on a two-core box: its load, its reads and its waits. */
const PAGE_DEADLINE_MS = 20_000;

/** How long the seed may take: fifty-seven writes, and five waits on the server's indexing among
 *  them (the coverage read, the two ask blocks and the two search hits). */
const SEED_DEADLINE_MS = 60_000;

/** How many surfaces both walks pin (`surfaces`, named as the inventory's `storedTextSurfaces`
 *  names them): the count the claim rests on, which moves only deliberately. */
const PINNED_SURFACES = 52;

/** The surfaces whose inventory entry draws no stored text (`drawsNoStoredText`): the walks open
 *  them all the same, and with no tree they have nothing to parse. */
const drawsNoStoredText: ReadonlySet<StoredTextSurface> = new Set(
  [storedTextRoutes, todayIssuePageViews, newIssuePageViews].flatMap((views) =>
    Object.values<PageEntry>(views).flatMap((entry) =>
      entry.drawsNoStoredText === true ? entry.surfaces : []
    )
  )
);

/** The deadline of a row that seeds once and walks every surface `walks` times. */
function walkDeadline(walks: number): number {
  return SEED_DEADLINE_MS + walks * storedTextSurfaces.length * PAGE_DEADLINE_MS;
}

test.beforeEach(async () => {
  await resetDatabase();
});

// SLOW(>=2s): the seed's fifty-seven writes and a page load for each surface, each waiting for
// what it draws.
test("no page that draws stored text parses markdown in either browser engine", async ({
  browser,
}, testInfo) => {
  test.skip(testInfo.project.name !== "chromium", "one engine proves what the pages parse");
  test.setTimeout(walkDeadline(1));
  const seeded = await seedStoredTexts();
  const alice = await asUser(browser, "alice");
  await countParses(alice);
  try {
    const pages = surfaces(seeded);
    // Every surface is walked, not merely the ones still in the list: a row that stops reaching
    // its page, or a surface dropped from `surfaces`, leaves the comparison below green over
    // what remains, so the count the claim rests on is pinned here and moves only deliberately,
    // and the names are the inventory's, which holds every route and view to a surface.
    expect(pages).toHaveLength(PINNED_SURFACES);
    expect(pages.map((surface) => surface.name)).toEqual([...storedTextSurfaces]);
    const walked = await walk(alice, pages);
    // One comparison over every surface, so a page that parses, or that drew nothing, is named
    // beside the others that do not rather than stopping the walk at the first.
    expect(walked.map((one) => one.parses)).toEqual(
      pages.map((surface) => ({
        display: 0,
        editor: 0,
        stored: 0,
        storedReaderRequests: 0,
        surface: surface.name,
        workerRequests: 0,
      }))
    );
    // The recording saw each page: a page whose scripts the counter never saw is one whose
    // zeros say nothing.
    expect(
      walked.filter((one) => one.scripts === 0).map((one) => one.parses.surface),
      "pages the counter recorded no script of"
    ).toEqual([]);
    // The counter is in the build these pages ran: a rename that left it counting nothing would
    // pass every row above.
    expect(rewrittenParseCallSites(alice)).toBeGreaterThan(0);
    expect(rewrittenStoredReaderCallSites(alice)).toBeGreaterThan(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the seed's fifty-seven writes and two walks of a page load for each surface, one of
// them parsing every stored text it draws.
test("the counter sees the parse a text served with no reading costs", async ({
  browser,
}, testInfo) => {
  test.skip(testInfo.project.name !== "chromium", "the control runs where the rows run");
  test.setTimeout(walkDeadline(2));
  const seeded = await seedStoredTexts();
  const pages = surfaces(seeded);
  // The same list the row above walks, pinned the same way: the control is what says each of
  // those pages falls back to the markdown, so a surface missing from one list is missing from
  // both.
  expect(pages).toHaveLength(PINNED_SURFACES);
  expect(pages.map((surface) => surface.name)).toEqual([...storedTextSurfaces]);
  const servedContext = await asUser(browser, "alice");
  await countParses(servedContext);
  let served: SurfaceWalk[];
  try {
    served = await walk(servedContext, pages);
  } finally {
    await servedContext.close();
  }
  const strippedContext = await asUser(browser, "alice");
  await countParses(strippedContext);
  // Every tree out of the answer, as a server that sends none would: the page then has the
  // markdown alone, which it parses itself.
  await serveWithoutDisplayTrees(strippedContext);
  let stripped: SurfaceWalk[];
  try {
    // The same walk, so a view that refuses an answer carrying no tree, or draws nothing from
    // one, fails under its own surface's name here too: the fallback is a rule of the whole list
    // rather than of the views someone has fixed so far.
    stripped = await walk(strippedContext, pages);
  } finally {
    await strippedContext.close();
  }

  const parsed = (surface: StoredTextSurface): SurfaceParses => {
    const found = stripped.find((one) => one.parses.surface === surface);
    if (found === undefined) throw new Error(`the stripped walk has no ${surface}`);
    return found.parses;
  };
  const failed = (walked: readonly SurfaceWalk[], trees: boolean) =>
    walked.flatMap(({ parses }) =>
      parses.failure === undefined
        ? []
        : [`${parses.surface}, trees ${trees ? "served" : "stripped"}: ${parses.failure}`]
    );
  const words = pages.flatMap((surface, at) => {
    const drawn = served[at]?.words ?? [];
    const read = stripped[at]?.words ?? [];
    return [
      ...(drawn.length === surface.seeds.length
        ? []
        : [`${surface.name}: drew ${drawn.length} passages of the ${surface.seeds.length} seeded`]),
      ...surface.seeds.flatMap((seed, passage) =>
        (drawn[passage] ?? "").includes(seed)
          ? []
          : [`${surface.name}: “${drawn[passage]}”, trees served, holds no “${seed}”`]
      ),
      ...drawn.flatMap((drawnWords, passage) =>
        read[passage] === drawnWords
          ? []
          : [`${surface.name}: “${read[passage]}”, trees stripped, is not “${drawnWords}”`]
      ),
    ];
  });
  // Printed so a run's log shows each page's counts in both walks: display, editor, stored, the
  // stored-text reader's chunk asked for, and bodies posted to the worker.
  const countsOf = (walked: SurfaceWalk | undefined) =>
    walked === undefined
      ? "-"
      : [
          walked.parses.display,
          walked.parses.editor,
          walked.parses.stored,
          walked.parses.storedReaderRequests,
          walked.parses.workerRequests,
        ].join(" ");
  console.log(
    [
      "surface | trees served: display editor stored reader worker | trees stripped: the same",
      ...pages.map(
        (surface, at) => `${surface.name} | ${countsOf(served[at])} | ${countsOf(stripped[at])}`
      ),
    ].join("\n")
  );
  // One comparison, so every page that drew nothing, drew other words with no tree, or parsed
  // nothing where it must have is named at once. Every surface whose inventory entry draws stored
  // text (each one not marked `drawsNoStoredText`) parsed with no tree, by one reader or another:
  // a display or editor parse, a stored-text reader's parse, or a body posted to the worker
  // (`unparsed` names each that did not). So the zeros the row above counts on each such page are
  // a page that could have parsed and did not, and a reader whose parse the counter misses leaves
  // its page here. Five counts are each one reader's own: the issue page's spec and gate reason,
  // which it reads either way, and the stored-text reader's chunk, which it loads for the words
  // it reads with no tree; the Inbox's open question, which the renderer parses; the new page's
  // rows, whose Contents lines the stored-text reader reads from its own chunk; the long comment,
  // which goes to the parse worker; and the past version, which the read-only editor takes in as
  // markdown.
  expect({
    counted: {
      "a block reference's card": parsed("a block reference's card").workerRequests > 0,
      "a past version": parsed("a past version").editor > 0,
      "the Inbox": parsed("the Inbox").display > 0,
      "the issue page":
        parsed("the issue page").display + parsed("the issue page").stored > 0 &&
        parsed("the issue page").storedReaderRequests > 0,
      "the new issue page's tree rows":
        parsed("the new issue page's tree rows").stored > 0 &&
        parsed("the new issue page's tree rows").storedReaderRequests > 0,
    },
    failed: [...failed(served, true), ...failed(stripped, false)],
    unparsed: pages
      .map((surface) => surface.name)
      .filter((surface) => !drawsNoStoredText.has(surface))
      .filter((surface) => {
        const { display, editor, stored, workerRequests } = parsed(surface);
        return display + editor + stored + workerRequests === 0;
      }),
    words,
  }).toEqual({
    counted: {
      "a block reference's card": true,
      "a past version": true,
      "the Inbox": true,
      "the issue page": true,
      "the new issue page's tree rows": true,
    },
    failed: [],
    unparsed: [],
    words: [],
  });
});

/** The two pages of the recording row, by the scripts each asks for: one each of its own and one
 *  both ask for, so each page's record holds that one apart from the other's. */
const probes: Readonly<Record<string, readonly string[]>> = {
  "/parse-count-probe/one": ["/assets/probe-one.js", "/assets/probe-shared.js"],
  "/parse-count-probe/two": ["/assets/probe-shared.js", "/assets/probe-two.js"],
};

test("each page records every script it requests", async ({ browser }, testInfo) => {
  test.skip(testInfo.project.name !== "chromium", "the recording runs where the rows run");
  const context = await browser.newContext();
  try {
    await countParses(context);
    // Two documents of the harness origin and their three scripts, answered here: these routes
    // are added after the counter's own, so they answer first, and the counter records each
    // request as it records the built app's.
    await context.route(/\/parse-count-probe\/(one|two)$/, (route) =>
      route.fulfill({
        body: `<!doctype html><title>probe</title>${(
          probes[new URL(route.request().url()).pathname] ?? []
        )
          .map((script) => `<script src="${script}"></script>`)
          .join("")}`,
        contentType: "text/html",
      })
    );
    await context.route(/\/assets\/probe-(one|shared|two)\.js$/, (route) =>
      route.fulfill({ body: "void 0;\n", contentType: "text/javascript" })
    );
    // Both at once, so each script request is the page's own whichever page asked first.
    const opened = await Promise.all(
      Object.keys(probes).map(async (path) => {
        const page = await context.newPage();
        const asked: string[] = [];
        page.on("request", (request) => {
          const { pathname } = new URL(request.url());
          if (/^\/assets\/[^/]+\.js$/.test(pathname)) asked.push(pathname);
        });
        await page.goto(path);
        return { asked, page, path };
      })
    );
    for (const { asked, page, path } of opened) {
      // What decides the comparison's scope: the page asked for its own two scripts.
      expect(asked, `${path} asked for its scripts`).toEqual(probes[path]);
      expect(readScriptRequests(page), `the scripts recorded for ${path}`).toEqual(asked);
    }
  } finally {
    await context.close();
  }
});
