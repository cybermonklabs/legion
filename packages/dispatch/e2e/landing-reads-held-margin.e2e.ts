/**
 * Two rows over one cold landing of a project's document page holding an ask, a comment and
 * Referenced by rows, each with the margin's chunk held. The first holds the chunk 400 ms after
 * the landing has answered and requires the page to draw in at most two waves of reads. The
 * second holds the landing's answer and the chunk's answer each 3 s after the page asks for it,
 * and requires the page's content on screen within 1,400 ms of the landing's answer. Both measure
 * a cold landing against the real server, whose answers decide when each read can start, which a
 * recording cannot answer for.
 *
 * Why the first row exists. R9 of dispatch://INFRA-6276 binds every chunk the page draws with: a
 * late chunk delays a wave and adds none. The margin's cards read what they show as they mount:
 * an open ask's card its thread (`GET /api/v1/asks/{id}`), and each card the names of what its
 * words cite. Nothing else on this page reads the ask's thread, so while the cards' reads waited
 * for the margin's code to draw the cards, a margin chunk that came after the page's own reads had
 * answered put them in a third wave
 * (dispatch://INFRA-6276/comment/3cd17bf8-98db-45b7-832e-507fd4471200, item 3). The shell now
 * starts the reads the cards make in the margin's place until its code arrives
 * (`web/src/features/margin/MarginCardReads.tsx`), so they go out beside the page's own reads.
 * The names are no read of the cards at all: the landing carries the summary of each issue the
 * page's texts cite (`page.document.cited`,
 * `packages/envoy/internal/dispatch/api/landing_names.go`), and the page's one name lookup takes
 * it from there, so the cited issue's summary (`GET /api/v1/issues/{key}/summary`) is carried, not
 * read. The row holds its claim - no read a margin card makes waits for the margin's code - over
 * the requests the page now sends: the ask's thread is a card read it requires sent, the cited
 * issue's summary one it requires not sent, and the ask and the comment each drawn with the
 * issue's name show that the carried summary named them. Holding the margin's chunk makes the
 * order certain, so this row fails on every run where the shell's start of the thread read is
 * taken out. The page is the hub `e2e/landing-reads-held-engine.e2e.ts` seeds first, whose comment
 * there also cites an ask of another issue and here cites the issue alone: an ask and a comment on
 * it that cite an issue, and a plan of another issue citing it and two spoke documents, which its
 * Referenced by panel draws.
 *
 * Why the second row exists. The entry starts the margin's chunk beside the landing read, before
 * React renders anything (`preloadRouteChunk` in `web/src/app.tsx`), so the chunk comes down while
 * the landing read is out; without that start the margin asks for its chunk only once the landing
 * has answered and the page has drawn, and its cards, which draw the page's content here, wait for
 * it. Check `3376056c` of Verification v26 keeps a chunk preload only where every run without it
 * puts the page's content on screen later than every run with it, and asks of each kept one a row
 * that makes its order certain
 * (dispatch://INFRA-6276/comment/c46c44ae-b423-47e5-8c90-6c288fa8e369). Holding both answers the
 * same time after they are asked for makes it so. Started beside the landing read, the chunk has
 * arrived by the time the landing answers, and the content follows the landing's answer as it does
 * with nothing held. Asked for only after the landing has answered, the chunk answers
 * `ANSWER_HOLD_MS` after that, and the content comes no sooner, more than twice
 * `CONTENT_AFTER_LANDING_MS` after the landing's answer. So the row fails on every run where the
 * margin's chunk is taken out of the entry's start, and it prints when the page asked for the
 * landing and for the chunk, when each was let go and when the content came, so a run says which
 * way it went.
 *
 * What a READ and a WAVE are is what `e2e/landing-reads.e2e.ts` says they are
 * (`e2e/landing-waves.ts`). The first row's window runs from the navigation until the ask and the
 * comment are each drawn in the margin with the name of the issue they cite, beside the
 * document's first block, and the Referenced by row's links to both spokes are drawn with their
 * filenames. The row prints the ask card's thread read with its start after the landing's answer
 * - the gap the race control of check `3376056c` records - and the cited issue's summary as
 * carried by the landing. The second row's content is the ask and the comment each drawn in the
 * margin with the name of the issue they cite, beside a block of the document's editor
 * (`namedInMargin`), timed on the page's own clock from the landing's answer (the `responseEnd` of
 * its resource timing) to the first frame that draws both.
 *
 * @stack real it holds the margin's chunk and the real server's landing and times the reads and
 * the content against the server's answers, which a recording cannot answer for
 */
import {
  createArtifactAsk,
  createArtifactComment,
  createIssue,
  createIssueArtifact,
  createProject,
  createProjectDocument,
} from "./api";
import { asSession } from "./inbox-threads";
import { isLanding } from "./landing";
import {
  landingAnsweredAt,
  namedInMargin,
  type Read,
  recordReads,
  stamp,
  WAVE_BOUND,
  waterfall,
  wavesOf,
} from "./landing-waves";
import { issueReferenceName } from "./reference-surfaces";
import { expect, type Route, test } from "./test";
import { asUser } from "./users";

/** How long after the landing's answer the first row holds the margin's chunk. */
const MARGIN_HOLD_MS = 400;

/** How long the second row holds the landing's answer and the margin chunk's answer, each after
 *  the page asks for it. Started beside the landing read, the chunk is asked for as the landing
 *  is, so the two holds end together; asked for only once the landing has answered, the chunk
 *  answers this long after it. */
const ANSWER_HOLD_MS = 3_000;

/** The longest the second row lets the page's content come after the landing's answer, under half
 *  of `ANSWER_HOLD_MS`. In one run of CI's browser lane, under its load, this row's page drew its
 *  content 702.7 ms after that answer (run 47529072966, at `cbccbb53`), and this bound is about
 *  twice that. It is also about four times the slowest of 20 runs each of two other document
 *  pages, each with one margin item, not this row's page: with the margin's chunk started beside
 *  the landing read and nothing held, the one holding an open ask drew its content 231.3 to
 *  346.7 ms after the landing's answer and the one holding a comment that cites an issue 214.6 to
 *  308.9 ms (Builds Job `infra-6276-browser-tdl2s`, at `55c4807a`). A chunk asked for only once
 *  the landing has answered puts the content at least `ANSWER_HOLD_MS` after that answer. */
const CONTENT_AFTER_LANDING_MS = 1_400;

/** The page both rows drive. */
const PAGE = "document page holding an ask, a comment and Referenced by rows";

/** The project the rows seed their page in. */
const PROJECT = "LATE";

/** What `seedHub` seeded: the page's address and what it draws. */
interface Hub {
  /** The hub document's page. */
  readonly address: string;
  /** The open ask on the hub, whose question cites `cited`. */
  readonly ask: string;
  /** The issue the ask and the comment cite: its key, and the name a reference to it is drawn by. */
  readonly cited: { readonly key: string; readonly name: string };
  /** The comment on the hub, whose body cites `cited`. */
  readonly comment: string;
  /** The slug of each spoke document the other issue's plan cites beside the hub. */
  readonly spokes: readonly string[];
}

/** Seeds the page both rows drive: a hub document holding an open ask and a comment that each cite
 *  an issue, and the plan of another issue citing the hub and two spoke documents, which the
 *  hub's Referenced by panel draws. */
async function seedHub(): Promise<Hub> {
  await createProject({ key: PROJECT, name: "Late margin" });
  const cited = await createIssue({ project: PROJECT, title: "The issue the margin cites" });
  const hub = await createProjectDocument(PROJECT, {
    content: "# Hub\n\nThe document the others cite.\n",
    name: "hub.md",
  });
  const spokes = await Promise.all(
    ["spoke-a", "spoke-b"].map((name) =>
      createProjectDocument(PROJECT, {
        content: `# ${name}\n\nCited beside the hub.\n`,
        name: `${name}.md`,
      })
    )
  );
  const citer = await createIssue({ project: PROJECT, title: "The issue that cites the hub" });
  await createIssueArtifact(citer.key, {
    content:
      `:::plan_task{#h1}\nStart from dispatch://${PROJECT}/artifact/${hub.artifact.slug}, then ` +
      `read ${spokes
        .map((spoke) => `dispatch://${PROJECT}/artifact/${spoke.artifact.slug}`)
        .join(" and ")}.\n:::\n`,
    name: "plan.md",
  });
  const hubAsk = await createArtifactAsk(
    hub.artifact.id,
    { question: `Does the hub need dispatch://${cited.key}?` },
    asSession()
  );
  const hubComment = await createArtifactComment(
    hub.artifact.id,
    { body: `The hub cites dispatch://${cited.key}.` },
    asSession()
  );
  return {
    address: `/projects/${PROJECT}/documents/${hub.artifact.slug}`,
    ask: hubAsk.id,
    cited: {
      key: cited.key,
      name: issueReferenceName({ key: cited.key, status: cited.status, title: cited.title }),
    },
    comment: hubComment.id,
    spokes: spokes.map((spoke) => spoke.artifact.slug),
  };
}

/** A time or a span as the rows print it (`stamp`), or "never" where it never came. */
function when(ms: number | undefined): string {
  return ms === undefined ? "never" : stamp(ms);
}

// SLOW(>=2s): a cold landing in a Chromium context of its own, whose margin's chunk is held
// 400 ms after the landing has answered. The cost is the measurement: a warm context would answer
// reads from its query cache and count waves that a person opening the page never pays.
test("a document page whose margin's chunk comes after the landing draws in at most two waves", async ({
  browser,
}) => {
  const hub = await seedHub();
  // The read the margin's cards make as they mount: the open ask's thread.
  const cardReads = [`/api/v1/asks/${hub.ask}`];
  // The summary of the issue the ask's question and the comment's body cite, which names it in
  // both: the landing carries it (`page.document.cited`) and the page's one name lookup takes it
  // from there, so no card reads it.
  const carriedReads = [`/api/v1/issues/${hub.cited.key}/summary`];

  const context = await asUser(browser, "alice");
  const faults: string[] = [];
  let printed = "";
  try {
    let from = 0;
    const landed = Promise.withResolvers<number>();
    // When the margin's chunk was asked for and when the hold let it go, from the navigation.
    const margin: { asked?: number; released?: number } = {};
    await context.route("**/assets/Margin-*.js", async (route) => {
      margin.asked ??= performance.now() - from;
      await landed.promise;
      const held = Promise.withResolvers<void>();
      setTimeout(held.resolve, MARGIN_HOLD_MS);
      await held.promise;
      margin.released ??= performance.now() - from;
      await route.continue();
    });
    const page = await context.newPage();
    page.on("response", (response) => {
      if (isLanding(new URL(response.url()))) {
        landed.resolve(performance.now() - from);
      }
    });
    from = performance.now();
    const reads = recordReads(page, from);
    await page.goto(hub.address);
    // The ask and the comment each named in the margin, by the summary the landing carried, and
    // the Referenced by row's links to both spokes drawn with their filenames, which the names read
    // gives the addresses the row's words cite; until it answers each link stands as the address
    // written.
    for (const shown of [
      namedInMargin(page, hub.ask, hub.cited.name),
      namedInMargin(page, hub.comment, hub.cited.name),
      ...hub.spokes.map((slug) =>
        page.locator(`a[data-dispatch-ref="dispatch://${PROJECT}/artifact/${slug}"]`, {
          hasText: new RegExp(`^${slug.replace(/-md$/, "")}\\.md$`),
        })
      ),
    ]) {
      await expect(shown, `the ${PAGE} never drew its own content`).toBeVisible();
    }
    const until = performance.now() - from;
    const measured = reads.filter((read) => read.startedAt <= until);
    const waves = wavesOf(measured);
    const landingAnswered = await landed.promise;
    const cardLines = cardReads.map((path) => {
      const read: Read | undefined = measured.find((candidate) => candidate.pathname === path);
      if (read === undefined) {
        faults.push(`the ${PAGE} sent no GET ${path} before it drew its content`);
        return `  card read  GET ${path}  never sent`;
      }
      return (
        `  card read  GET ${path}  started ${stamp(read.startedAt - landingAnswered)} ` +
        "after the landing answered"
      );
    });
    const carriedLines = carriedReads.map((path) => {
      const read: Read | undefined = measured.find((candidate) => candidate.pathname === path);
      if (read === undefined) {
        return `  carried    GET ${path}  by the landing (page.document.cited), never sent`;
      }
      faults.push(
        `the ${PAGE} sent GET ${path} before it drew its content, a summary its landing carries ` +
          "(page.document.cited)"
      );
      return (
        `  carried    GET ${path}  by the landing (page.document.cited), yet sent ` +
        `${stamp(read.startedAt - landingAnswered)} after the landing answered`
      );
    });
    if (margin.asked === undefined) {
      faults.push(`the ${PAGE} never asked for the margin's chunk, so nothing held it`);
    }
    printed =
      `${PAGE} (${hub.address}), margin chunk held ${MARGIN_HOLD_MS} ms after the landing ` +
      `answered: ${measured.length} reads in ${waves.length} wave(s)\n` +
      `  landing answered ${stamp(landingAnswered)}; margin chunk asked ` +
      `${when(margin.asked)}, released ${when(margin.released)}\n` +
      `${[...cardLines, ...carriedLines].join("\n")}\n${waterfall(waves)}`;
    if (waves.length > WAVE_BOUND) {
      faults.push(`the ${PAGE} took ${waves.length} waves, over the ${WAVE_BOUND}`);
    }
  } finally {
    await context.close();
  }
  console.log(`LANDING-READS-HELD-MARGIN\n${printed}`);
  expect(faults, printed).toEqual([]);
});

// SLOW(>=2s): a cold landing in a Chromium context of its own, whose landing and margin's chunk
// each answer 3 s after the page asks for them, so the page draws nothing of its own for that
// long. The hold is the measurement: it is what puts the chunk the entry did not start a whole
// hold after the landing's answer.
test("a document page draws its margin's content within 1,400 ms of the landing's answer when the landing and the margin's chunk each answer 3 s after they are asked for", async ({
  browser,
}) => {
  const hub = await seedHub();
  const context = await asUser(browser, "alice");
  const faults: string[] = [];
  let printed = "";
  try {
    // The first frame that draws the page's content - the ask and the comment each named in the
    // margin, as `namedInMargin` finds them: a link whose name is the cited issue's in the item's
    // card, visible as Playwright reads visible, beside a block of the document's editor - on the
    // page's own clock, kept in the root element's `data-content-shown-at`. A frame is the
    // finest a person sees a draw by, and it is checked on every one until it comes.
    await context.addInitScript(
      ({ items, name }) => {
        const named = (item: string): boolean => {
          const card = document.querySelector(
            `[data-testid="margin-sheet"] [data-margin-item="${CSS.escape(item)}"]`
          );
          const link = [...(card?.querySelectorAll("a") ?? [])].find(
            (anchor) => anchor.getAttribute("aria-label") === name
          );
          if (link === undefined) return false;
          const box = link.getBoundingClientRect();
          return box.width > 0 && box.height > 0 && getComputedStyle(link).visibility !== "hidden";
        };
        const check = (): void => {
          const block = document.querySelector(
            '[role="textbox"][aria-label="Document editor"] [data-block-id]'
          );
          if (block !== null && items.every(named)) {
            document.documentElement.dataset.contentShownAt = String(performance.now());
            return;
          }
          requestAnimationFrame(check);
        };
        requestAnimationFrame(check);
      },
      { items: [hub.ask, hub.comment], name: hub.cited.name }
    );
    const page = await context.newPage();
    let from = 0;
    // When the page asked for the landing and for the margin's chunk, and when the hold let each
    // go, from the navigation, on the row's clock.
    const asked: { landing?: number; margin?: number } = {};
    const released: { landing?: number; margin?: number } = {};
    const hold =
      (part: "landing" | "margin") =>
      async (route: Route): Promise<void> => {
        asked[part] ??= performance.now() - from;
        const held = Promise.withResolvers<void>();
        setTimeout(held.resolve, ANSWER_HOLD_MS);
        await held.promise;
        released[part] ??= performance.now() - from;
        await route.continue();
      };
    await page.route(isLanding, hold("landing"));
    await page.route("**/assets/Margin-*.js", hold("margin"));
    from = performance.now();
    await page.goto(hub.address);
    for (const item of [hub.ask, hub.comment]) {
      await expect(
        namedInMargin(page, item, hub.cited.name),
        `the ${PAGE} never drew its own content`
      ).toBeVisible();
    }
    // Read once both are drawn, so the landing has answered and its resource timing is kept.
    const landedAt = await landingAnsweredAt(page);
    // Read once both are drawn, a frame later: the loop above marks the content only in the first
    // frame after the cards are drawn, and Playwright's polls are no frames, so the read waits for
    // the next frame, in which the loop's callback runs before the read's own.
    const contentAt = await page.evaluate(async () => {
      const frame = Promise.withResolvers<void>();
      requestAnimationFrame(() => frame.resolve());
      await frame.promise;
      const shown = document.documentElement.dataset.contentShownAt;
      return shown === undefined ? undefined : Number(shown);
    });
    if (landedAt === undefined) throw new Error(`the ${PAGE} read no landing`);
    const after = contentAt === undefined ? undefined : contentAt - landedAt;
    printed =
      `${PAGE} (${hub.address}), the landing and the margin's chunk each answered ` +
      `${ANSWER_HOLD_MS} ms after the page asked for them\n` +
      `  from the navigation, the row's clock: landing asked ${when(asked.landing)}, let go ` +
      `${when(released.landing)}; margin chunk asked ${when(asked.margin)}, let go ` +
      `${when(released.margin)}\n` +
      `  the page's clock: landing answered ${stamp(landedAt)}, content on screen ` +
      `${when(contentAt)}, ${when(after)} after the landing's answer (bound ` +
      `${CONTENT_AFTER_LANDING_MS} ms)`;
    if (asked.margin === undefined) {
      faults.push(`the ${PAGE} never asked for the margin's chunk, so nothing held it`);
    }
    if (after === undefined) {
      faults.push(
        `the ${PAGE}'s own clock saw no frame draw its content, though the row found it drawn`
      );
    } else if (after > CONTENT_AFTER_LANDING_MS) {
      faults.push(
        `the ${PAGE} drew its content ${stamp(after)} after the landing answered, over the ` +
          `${CONTENT_AFTER_LANDING_MS} ms bound`
      );
    }
  } finally {
    await context.close();
  }
  console.log(`LANDING-READS-MARGIN-PRELOAD\n${printed}`);
  expect(faults, printed).toEqual([]);
});
