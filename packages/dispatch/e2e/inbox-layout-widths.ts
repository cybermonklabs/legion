/**
 * The seeds and readings the Inbox layout rows share: the measured rows of
 * `inbox-layout-widths.stub.e2e.ts` and the key and swipe rows of `inbox-layout-widths.e2e.ts`.
 */
import { setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, requestApproval, seedAskWithQuestion } from "./api";
import { asSession, replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { expect, type Locator, type Page, type TestInfo } from "./test";

/** The window height the layouts are read at, a laptop's. */
export const HEIGHT = 900;

/** Writes a row's measured numbers into its results and its log, also when a limit fails, so a
 *  failure says by how much: logged as `<kind> numbers` and attached as `<kind>-numbers`. */
export async function recordNumbers(
  testInfo: TestInfo,
  numbers: Record<string, number>,
  kind = "layout"
): Promise<void> {
  const body = JSON.stringify(numbers);
  console.log(`${kind} numbers: ${testInfo.title}: ${body}`);
  await testInfo.attach(`${kind}-numbers`, { body, contentType: "application/json" });
}

/** Nine questions as a person reads them in an Inbox: whole sentences, each on its own issue,
 *  40 to 54 characters, about 280 to 370 px on a row's first line. A band in the list column
 *  depends on how long its rows' words are: these fill a list column of 520 px, and leave more
 *  than 64 px empty in one that takes 40 % of a window of 1920 px. */
const QUESTIONS = [
  ["Mirror retries", "Should the mirror retry a failed replay three times?"],
  ["Ledger rollout", "Do we roll the ledger out to the eastern region first?"],
  ["Clock drift", "Is a drift of four seconds an hour too much?"],
  ["Lease handover", "Can the lease move before the old write ends?"],
  ["Retry budget", "Which team owns the retry budget next quarter?"],
  ["Window size", "Should the replay window grow to two hours?"],
  ["Audit export", "Do we export the audit trail once a day?"],
  ["Build cache", "May the build cache keep artefacts for a month?"],
  ["Pager rota", "Who takes the pager while the team is away?"],
] as const;

/** Forty paragraphs, so the document runs far below the reading pane. */
const LONG_SPEC = [
  "# Replay window",
  ...Array.from(
    { length: 40 },
    (_, index) =>
      `Paragraph ${index + 1}: the replay reads the ledger, then the mirror, and each keeps a clock of its own that drifts by a few seconds an hour, so the window is read twice before it is trusted.`
  ),
].join("\n\n");

/** A question three sentences long, as rows 9 and 27 of c-fixes seed it. */
export const THREE_SENTENCES =
  "The mirror has drifted from the ledger twice this month. A replay would cost the eastern region a whole day of its writes. Do we replay it now, or wait for the next freeze?";

/** The twelve items c-two-layouts and c-no-empty-band read, by id. */
export interface TwelveItems {
  readonly doc: string;
  readonly reply: string;
  readonly short: string;
}

/** The twelve items the side-by-side rows read: a short ask, a reply and a long document among
 *  nine questions written as sentences. */
export async function seedTwelve(): Promise<TwelveItems> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const shortIssue = await createIssue({ project: "CORE", title: "Release day" });
  const short = await createAsk(shortIssue.key, { question: "Ship it today?" }, asSession());
  for (const [title, question] of QUESTIONS) {
    const issue = await createIssue({ project: "CORE", title });
    await createAsk(issue.key, { question }, asSession());
  }
  const docIssue = await createIssue({ project: "CORE", spec: LONG_SPEC, title: "Replay window" });
  const approval = await requestApproval(
    docIssue.primary_artifact_id,
    { summary: "The replay draft." },
    asSession()
  );
  if (approval.ask === null) throw new Error("the approval request recorded no ask");
  const replyIssue = await createIssue({ project: "CORE", title: "Audit clock" });
  const reply = replyRowId(
    await seedCommentThread(
      replyIssue.key,
      "Please fix the flaky clock test before the freeze.",
      "Done: the clock test is green, and it now waits for the mirror's clock before it reads."
    )
  );
  return { doc: approval.ask.id, reply, short: short.id };
}

/** The rows the layout rows read: the twelve items, then two questions on issues of their own. */
export const LAYOUT_ITEMS = 14;

/** The twelve items, and two questions after them: the first three sentences long (the card's
 *  rows, the divider's and row 27 open it), the second naming the twelve's first issue by its
 *  reference (row 30 hovers it). */
export interface LayoutItems extends TwelveItems {
  readonly asks: readonly [string, string];
}

/** Every layout row's seed, so the rows of one pointer run as one row of the pull-request lane:
 *  the twelve items, then the two questions, each on an issue whose title shares no word with the
 *  twelve's (the server refuses a title too like another's as a possible duplicate). The twelve's
 *  first issue, CORE-1, is "Release day". */
export async function seedLayouts(): Promise<LayoutItems> {
  const twelve = await seedTwelve();
  const long = await createIssue({ project: "CORE", title: "Eastern freeze" });
  const named = await createIssue({ project: "CORE", title: "Region order" });
  const asks = [
    (await createAsk(long.key, { question: THREE_SENTENCES }, asSession())).id,
    (
      await createAsk(
        named.key,
        { question: "Should the replay follow dispatch://CORE-1 before tonight's freeze?" },
        asSession()
      )
    ).id,
  ] as const;
  return { ...twelve, asks };
}

/** Questions seeded on issues of their own, by id, and the issue of the first. */
export interface SeededQuestions {
  readonly asks: readonly string[];
  readonly firstIssue: string;
}

/** `count` questions, at most nine, on issues of their own, each asked as `question` says, three
 *  sentences long unless it says otherwise. Each issue takes one of `QUESTIONS`' titles: the
 *  server refuses an issue whose title shares most of its words with another's as a possible
 *  duplicate. */
export async function seedQuestions(
  count: number,
  question: (index: number) => string = () => THREE_SENTENCES
): Promise<SeededQuestions> {
  if (count > QUESTIONS.length) throw new Error(`at most ${QUESTIONS.length} questions`);
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const asks: string[] = [];
  let firstIssue = "";
  for (const [index, [title]] of QUESTIONS.slice(0, count).entries()) {
    const issue = await createIssue({ project: "CORE", title });
    if (index === 0) firstIssue = issue.key;
    asks.push(
      (await seedAskWithQuestion(issue.key, { question: question(index) }, asSession())).id
    );
  }
  return { asks, firstIssue };
}

/** The page of alice's Inbox at `width`, once its list draws `rows` rows. */
export async function openInbox(page: Page, width: number, rows: number): Promise<void> {
  await page.setViewportSize({ height: HEIGHT, width });
  await page.goto("/");
  await expect(page.locator("[data-inbox-row]")).toHaveCount(rows);
}

/** The box of `part`, which the caller waited to be drawn. */
export async function boxOf(part: Locator, named: string) {
  // The caller waited for this part to be drawn, and a drawn element has a box to read.
  const box = await part.boundingBox();
  if (box === null) throw new Error(`${named} is not drawn`);
  return box;
}
