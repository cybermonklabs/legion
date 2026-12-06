/**
 * Five cold landings draw in at most two waves of reads even when the Markdown engine's chunk
 * arrives after the landing has answered: the Inbox opened on an unread comment thread, on an
 * unread issue message thread and on an agent's reply, each whose reply cites an issue's spec; a
 * document page whose comment cites an issue; and a document page with an ask, a comment and
 * Referenced by rows.
 *
 * Why this row exists. Spec v12's R9 of dispatch://INFRA-6276 says that a read that needs no other
 * read's answer goes out in the same draw as the reads beside it, so a late chunk delays a wave and
 * adds none. The tester measured, on cold loads of the Inbox opened on an unread comment thread
 * whose newest reply cites an issue's spec by its `dispatch://` address, three waves in 3 of 8
 * loads (an issue message thread: 1 of 8), with nothing held. The pane draws the thread's frame and
 * sends the reader's unread set (`GET /api/v1/me/replies?issue=<KEY>&limit=200`,
 * `useMarkThreadRead`) before the Markdown engine (`@legion/proof-editor/headless`, the
 * `lib-headless` chunk) can draw the reply's body; the read that names the issue the reply cites
 * starts only once the body is drawn, after the unread set has answered. With the engine's chunk
 * held, the two document pages draw the same way: the document's text read goes out, then the
 * read that names what the margin cites. Holding the chunk makes that order certain, so this row
 * shows on every run what the landing row (`e2e/landing-reads.e2e.ts`) shows only when its timing
 * happens to fall that way: a chunk that arrives after the landing's answer is an ordinary cold
 * load on a slow link. A reply that writes the bare key (`It is CORE-1.`, as the landing row's
 * do) drew in two waves in the same pod with the chunk held, so the replies here cite the spec.
 *
 * The landing now carries the names of the issues and project documents its texts cite
 * (`page.<page>.cited`), so those names need no read at all. A body also cites what no landing
 * part carries: a block of a document (`…#b-…`) and an ask. Their names are read from the body's
 * own text before the engine draws it (`earlyNameReads` in
 * `web/src/features/refs/useRenderedMarkdown.tsx`), so the comment thread's reply cites a task
 * block of a plan, and the message thread's reply and the hub's comment cite an ask of another
 * issue. With those early reads taken out, each of those names is read only once the engine has
 * drawn the body, after the page's other reads have answered, and the page draws a third wave.
 *
 * The engine's chunk is held until no read of the page has been in flight, and none has started,
 * for `QUIET_MS` after the landing answered (`holdEngine`), the rule of the structural row
 * (`e2e/landing-reads-held-chunks.e2e.ts`), rather than for a fixed time. A read that waits on
 * the engine then starts only after every other read of the page's second wave has answered, on
 * every run; with a fixed hold it did so only where the second wave answered before the hold
 * ended, so a put-back of a read that waits on the engine failed the row in some runs alone.
 *
 * What a READ and a WAVE are is what `e2e/landing-reads.e2e.ts` says they are
 * (`e2e/landing-waves.ts`): a GET whose path begins `/api/` or `/auth/`; a wave is a group of
 * reads none of which starts after the first response of that group arrives. Each landing's
 * window runs from the navigation until every locator its `content` names is visible: the reply's
 * link to the cited spec drawn with the issue's title, each link to a block or an ask drawn with
 * its name rather than the address written, or the document's first block beside each margin
 * item drawn with the names the names read gives it.
 *
 * @stack real it holds the Markdown engine's chunk and measures the reads and waves of cold
 * landings against the real server, which a recording cannot answer for
 */
import type { Locator, Page } from "@playwright/test";

import type { Message } from "../web/src/api/types";
import { setLiveSessions } from "./agents";
import {
  createAgentMessage,
  createArtifactAsk,
  createArtifactComment,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  createProjectDocument,
  replyToMessageDelivery,
} from "./api";
import { expectTimeout } from "./expect-timeout";
import { inboxPane } from "./inbox-pane";
import { asSession, sessionActor, THREAD_SESSION } from "./inbox-threads";
import { isLanding } from "./landing";
import {
  isServerPath,
  namedInMargin,
  type Read,
  recordReads,
  WAVE_BOUND,
  wavesOf,
} from "./landing-waves";
import { issueReferenceName } from "./reference-surfaces";
import { type BrowserContext, expect, type Request, test } from "./test";
import { asUser } from "./users";

/** How long the page's reads must stay quiet after the landing answered before the Markdown
 *  engine's chunk is let go: no read in flight and none started for that long. The structural row
 *  waits a second for the whole page to settle (`QUIET_MS` of
 *  `e2e/landing-reads-held-chunks.e2e.ts`); a page's second wave answers in tens of
 *  milliseconds here, so 400 ms is far past it and keeps each landing short. */
const QUIET_MS = 400;

/**
 * Holds the Markdown engine's chunk (`lib-headless`) that `context`'s page asks for until no read
 * of the page has been in flight, and none has started, for `QUIET_MS` after the landing answered,
 * or until `expectTimeout` has passed, whichever comes first. Answers whether the reads went
 * quiet, read once the landing's content shows: a page that never did let the chunk go at the
 * bound, and the row fails it, since what it sent before the chunk came is then not known.
 */
async function holdEngine(context: BrowserContext): Promise<() => boolean> {
  const inFlight = new Set<Request>();
  const release = Promise.withResolvers<void>();
  let landed = false;
  let quiet = false;
  let timer: Timer | undefined;
  // Each read that starts or ends counts the quiet from its start again, and the count runs only
  // once the landing has answered and nothing is in flight.
  const settle = (): void => {
    clearTimeout(timer);
    timer =
      landed && inFlight.size === 0
        ? setTimeout(() => {
            quiet = true;
            release.resolve();
          }, QUIET_MS)
        : undefined;
  };
  const isRead = (request: Request): boolean =>
    request.method() === "GET" && isServerPath(new URL(request.url()).pathname);
  const ended = (request: Request): void => {
    if (inFlight.delete(request)) settle();
  };
  context.on("request", (request) => {
    if (!isRead(request)) return;
    inFlight.add(request);
    settle();
  });
  context.on("requestfinished", ended);
  context.on("requestfailed", ended);
  context.on("response", (response) => {
    if (!isLanding(new URL(response.url()))) return;
    landed = true;
    settle();
  });
  setTimeout(release.resolve, expectTimeout);
  await context.route("**/assets/lib-headless-*.js", async (route) => {
    await release.promise;
    // A chunk the context's close overtakes has nowhere left to go.
    await route.continue().catch(() => undefined);
  });
  return () => quiet;
}

/** The pages this row drives, in its order. The assertion names the same list, so a landing
 *  dropped from the row fails it rather than quietly shrinking what it covers. */
const PAGES = [
  "inbox opened on an unread comment thread",
  "inbox opened on an unread issue message thread",
  "inbox opened on an agent's reply",
  "document page holding a comment that cites an issue",
  "document page holding an ask, a comment and Referenced by rows",
] as const;

interface Landing {
  readonly address: string;
  /** What must be on the screen before the window closes; the window closes once all are. */
  readonly content: (page: Page) => readonly Locator[];
  readonly name: (typeof PAGES)[number];
  readonly reader: string;
}

function waterfall(waves: readonly Read[][]): string {
  return waves
    .flatMap((wave, index) =>
      wave.map(
        (read) =>
          `  wave ${index + 1}  started ${read.startedAt.toFixed(1)} ms  answered ` +
          `${read.respondedAt.toFixed(1)} ms  GET ${read.path}`
      )
    )
    .join("\n");
}

test("five cold landings draw in at most two waves when the Markdown engine's chunk comes after the landing", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "HELD", name: "Held engine" });
  const cited = await createIssue({ project: "HELD", title: "The issue the reply cites" });
  const host = await createIssue({ project: "HELD", title: "Where the threads are" });
  const spec = `/issues/${cited.key}/spec`;
  const citedName = issueReferenceName({
    key: cited.key,
    status: cited.status,
    title: cited.title,
  });
  // A reply's link to the cited issue's spec, drawn with the issue's title once the names read
  // has answered; until then it stands as the address written.
  const specLink = (page: Page, reply: string): Locator =>
    inboxPane(page)
      .locator(`[data-inbox-thread-turn="${reply}"]`)
      .locator(`a[href="${spec}"]`, { hasText: cited.title });
  // A link in `scope` to `address`, a block or an ask, drawn with its name: until the read that
  // names it has answered it stands as the address written.
  const namedLink = (scope: Locator, address: string): Locator =>
    scope.locator(`a[data-dispatch-ref="${address}"]`).filter({ hasNotText: "dispatch://" });
  const turn = (page: Page, reply: string): Locator =>
    inboxPane(page).locator(`[data-inbox-thread-turn="${reply}"]`);
  const inMargin = (page: Page, item: string): Locator =>
    page.getByTestId("margin-sheet").locator(`[data-margin-item="${item}"]`);

  // What the replies and the hub's comment cite that no landing part carries: a task block of
  // a plan, and an ask of another issue than the page's.
  const hub = await createProjectDocument("HELD", {
    content: "# Hub\n\nThe document the others cite.\n",
    name: "hub.md",
  });
  const spokes = await Promise.all(
    ["spoke-a", "spoke-b"].map((name) =>
      createProjectDocument("HELD", {
        content: `# ${name}\n\nCited beside the hub.\n`,
        name: `${name}.md`,
      })
    )
  );
  const citer = await createIssue({ project: "HELD", title: "The issue that cites the hub" });
  await createIssueArtifact(citer.key, {
    content:
      `:::plan_task{#h1}\nStart from dispatch://HELD/artifact/${hub.artifact.slug}, then read ` +
      spokes.map((spoke) => `dispatch://HELD/artifact/${spoke.artifact.slug}`).join(" and ") +
      ".\n:::\n",
    name: "plan.md",
  });
  const task = `dispatch://${citer.key}/artifact/plan-md#b-h1`;
  const elsewhere = await createAsk(
    cited.key,
    { question: "Which wave reads the name of a question?" },
    asSession()
  );
  const question = `dispatch://${cited.key}/ask/${elsewhere.id}`;

  const commentRoot = await createComment(
    host.key,
    { body: "Which issue counts it?" },
    { login: "hattie" }
  );
  const commentReply = await createComment(
    host.key,
    {
      body: `Answered, see dispatch://${cited.key}/spec and the task ${task}.`,
      reply_to: commentRoot.id,
    },
    asSession()
  );
  const messageRoot = await createMessage(
    host.key,
    { body: "Where is it measured?" },
    { login: "milo" }
  );
  const messageReply = await createMessage(
    host.key,
    {
      body: `Answered, see dispatch://${cited.key}/spec and the question ${question}.`,
      in_reply_to: messageRoot.id,
    },
    asSession()
  );
  const sent = await createAgentMessage(
    THREAD_SESSION.session_id,
    { body: "Which issue holds it?", delivery: "btw" },
    { login: "nell" }
  );
  const agentReply = (await replyToMessageDelivery(
    sent.id,
    { attempt: 1, body: `Answered, see dispatch://${cited.key}/spec.` },
    sessionActor()
  )) as Message;

  const remarks = await createProjectDocument("HELD", {
    content: "# Remarks\n\nWhat the readers remarked on.\n",
    name: "remarks.md",
  });
  const remark = await createArtifactComment(
    remarks.artifact.id,
    { body: `Measured where dispatch://${cited.key} counts it.` },
    asSession()
  );
  const hubAsk = await createArtifactAsk(
    hub.artifact.id,
    { question: `Does the hub need dispatch://${cited.key}?` },
    asSession()
  );
  const hubComment = await createArtifactComment(
    hub.artifact.id,
    { body: `The hub cites dispatch://${cited.key} and the question ${question}.` },
    asSession()
  );

  const landings: readonly Landing[] = [
    {
      address: "/",
      content: (page) => [
        specLink(page, commentReply.id),
        namedLink(turn(page, commentReply.id), task),
      ],
      name: "inbox opened on an unread comment thread",
      reader: "hattie",
    },
    {
      address: "/",
      content: (page) => [
        specLink(page, messageReply.id),
        namedLink(turn(page, messageReply.id), question),
      ],
      name: "inbox opened on an unread issue message thread",
      reader: "milo",
    },
    {
      address: "/",
      content: (page) => [specLink(page, agentReply.id)],
      name: "inbox opened on an agent's reply",
      reader: "nell",
    },
    {
      address: `/projects/HELD/documents/${remarks.artifact.slug}`,
      content: (page) => [namedInMargin(page, remark.id, citedName)],
      name: "document page holding a comment that cites an issue",
      reader: "alice",
    },
    {
      address: `/projects/HELD/documents/${hub.artifact.slug}`,
      // The ask and the comment each named in the margin, the question the comment cites drawn
      // with its name, and the Referenced by row's links to both spokes drawn with their
      // filenames, which the names read gives the addresses the row's words cite; until it
      // answers each link stands as the address written.
      content: (page) => [
        namedInMargin(page, hubAsk.id, citedName),
        namedInMargin(page, hubComment.id, citedName),
        namedLink(inMargin(page, hubComment.id), question),
        ...spokes.map((spoke) =>
          page.locator(`a[data-dispatch-ref="dispatch://HELD/artifact/${spoke.artifact.slug}"]`, {
            hasText: new RegExp(`^${spoke.artifact.slug.replace(/-md$/, "")}\\.md$`),
          })
        ),
      ],
      name: "document page holding an ask, a comment and Referenced by rows",
      reader: "alice",
    },
  ];

  const faults: string[] = [];
  const printed: string[] = [];
  for (const landing of landings) {
    const context = await asUser(browser, landing.reader);
    try {
      const wentQuiet = await holdEngine(context);
      const page = await context.newPage();
      const from = performance.now();
      const reads = recordReads(page, from);
      await page.goto(landing.address);
      for (const shown of landing.content(page)) {
        await expect(shown, `${landing.name} never drew its own content`).toBeVisible();
      }
      const until = performance.now() - from;
      const waves = wavesOf(reads.filter((read) => read.startedAt <= until));
      printed.push(
        `${landing.name} (${landing.address}), engine chunk held until the page's reads were ` +
          `quiet for ${QUIET_MS} ms: ${waves.flat().length} reads in ${waves.length} wave(s)\n` +
          waterfall(waves)
      );
      if (!wentQuiet()) {
        faults.push(
          `the ${landing.name}'s reads were not quiet for ${QUIET_MS} ms within ` +
            `${expectTimeout} ms of its navigation, so its engine chunk was let go at that bound`
        );
      }
      if (waves.length > WAVE_BOUND) {
        faults.push(`the ${landing.name} took ${waves.length} waves, over the ${WAVE_BOUND}`);
      }
    } finally {
      await context.close();
    }
  }
  console.log(`LANDING-READS-HELD-ENGINE\n${printed.join("\n\n")}`);
  expect(
    landings.map(({ name }) => name),
    "the pages this row drives"
  ).toEqual([...PAGES]);
  expect(faults, printed.join("\n\n")).toEqual([]);
});
