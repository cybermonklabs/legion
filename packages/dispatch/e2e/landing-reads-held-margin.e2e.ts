/**
 * A row over one cold landing of a project's document page holding an ask, a comment and
 * Referenced by rows, with the margin's chunk held 400 ms after the page asks for it, which a
 * document page does only once the landing has answered and the page has drawn. It requires the
 * page to draw in at most two waves of reads.
 *
 * Why the row exists. R9 of dispatch://INFRA-6276 binds every chunk the page draws with: a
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
 * What a READ and a WAVE are is what `e2e/landing-reads.e2e.ts` says they are
 * (`e2e/landing-waves.ts`). The row's window runs from the navigation until the ask and the
 * comment are each drawn in the margin with the name of the issue they cite, beside the
 * document's first block, and the Referenced by row's links to both spokes are drawn with their
 * filenames. The row prints the ask card's thread read with its start after the landing's answer
 * - the gap the race control of check `3376056c` records - and the cited issue's summary as
 * carried by the landing.
 *
 * @stack real it holds the margin's chunk and measures the reads and waves of a cold landing
 * against the real server, whose answers decide when each read can start, which a recording
 * cannot answer for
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
  namedInMargin,
  type Read,
  recordReads,
  stamp,
  WAVE_BOUND,
  waterfall,
  wavesOf,
} from "./landing-waves";
import { issueReferenceName } from "./reference-surfaces";
import { expect, test } from "./test";
import { asUser } from "./users";

/** How long the row holds the margin's chunk once the page has asked for it and the landing has
 *  answered. */
const MARGIN_HOLD_MS = 400;

/** The page the row drives. */
const PAGE = "document page holding an ask, a comment and Referenced by rows";

/** The project the row seeds its page in. */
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

/** Seeds the page the row drives: a hub document holding an open ask and a comment that each cite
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

/** A time or a span as the row prints it (`stamp`), or "never" where it never came. */
function when(ms: number | undefined): string {
  return ms === undefined ? "never" : stamp(ms);
}

// SLOW(>=2s): a cold landing in a Chromium context of its own, whose margin's chunk is held
// 400 ms after the page asks for it. The cost is the measurement: a warm context would answer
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
      `${PAGE} (${hub.address}), margin chunk held ${MARGIN_HOLD_MS} ms once the page asked for ` +
      `it and the landing answered: ${measured.length} reads in ${waves.length} wave(s)\n` +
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
