/** @stack real every row reads what the server's agent process made of the fake writing model's
 *  turns: a short answer that wrote nothing, steps and links streamed as the run's frames, and a
 *  chart the server counts over its own read */
import { GOING_MODEL_CALL_MAX } from "@legion/contracts";

import { plannerSession, resetFakeEnvoy, setLiveSessions } from "./agents";
import {
  claimIssue,
  createIssue,
  createProject,
  getIssueEvents,
  mintAgentToken,
  patchIssue,
} from "./api";
import {
  callTool,
  chatCalls,
  decided,
  modelsLane,
  prose,
  releaseDecisions,
  runCalls,
  say,
  scriptChat,
  scriptDecision,
} from "./fake-models-helpers";
import {
  ANSWER_ENDS_MS,
  answerPanel,
  answerText,
  askAndWait,
  askTheAgent,
  bar,
  expectHandedToThePanel,
  lineOnTop,
  newestRun,
  openBarOver,
  RUN_STEPS_MS,
  searchBox,
  sidePanel,
} from "./going-locators";
import {
  countAskedRuns,
  countStartedRuns,
  plainWords,
  runFrames,
  STATUS_CHART_SPEC,
  seedCoreIssue,
  seedIssues,
} from "./going-panel";
import { expect, type Locator, type Page, test } from "./test";
import { withAlice } from "./users";

// Check c3 (spec R3): a pause streams a
// read-only preview into a card above the hits - for a brief reply and for a longer one, in
// separate rows - and the card opens no panel, starts no run and records no write until the person
// acts; Open in panel on the card and Enter on the line Ask, in separate rows, each start exactly
// one agent run, in the panel at the side and not as a conversation in the bar; each tool call is
// a step the run sends as it starts (its `call` frame, in the present tense) before it ends (its
// `tool` frame); the answer links each item the fake read; the full long answer is shown as the
// run ended it, with no turn to shorten it; and each number of a chart is the server's, from the
// chain the fake asks for over its read, never the number the fake writes in its text. Negative
// controls: a bar that opens the panel by the reply's length fails the long-reply card row; one
// that starts a second run, or rewrites the long reply, fails that row's run count or its final
// text; one that draws the numbers the model wrote shows the wrong number.
//
// The card is Ask's alone (R3): under the line Do no card shows, not even the answer the bar keeps
// on the screen for words the person typed past. Negative control: a bar that draws the card under
// Do as well keeps that answer under the line Do, which fails that row's card.
//
// An answer the card streamed is held to the server's check all the same (R3): to words that name
// an issue list, whose card streams, the first reply says Dispatch holds no answer after other
// words, before any read, and the card shows those words as they come; the check refuses it
// (noAnswerBeforeRead), the server sends a replace frame and asks again, and the model reads CORE's
// progress and answers from it. The card ends on that answer alone and says Dispatch replaced the
// first, and the short answer stays inside GOING_MODEL_CALL_MAX model calls. Negative controls: a
// check that passes a reply some of whose words streamed (`|| r.answered()` in `answerRun.check`)
// leaves the first answer on the card and no line saying it was replaced; a page that ignores the
// replace frame keeps the first answer's words beside the second's.
//
// A count answer rests on the read that returned its count (R3): to words that ask for a count,
// the model reads CORE's progress and answers with a count that read returned; the card links
// that read's page, CORE's progress, among its sources, and does not say the answer rests on no
// source. Negative control: a server that names no read's source (no `run.citeSources` in
// `Answerer.Run`) leaves the card no source and the line saying the answer rests on none.
//
// A link to an issue a read names is kept (R3): the roster's planner holds a claim on a CORE
// issue, the model reads the roster and links that issue; the card draws it as its chip and says
// nothing of a dropped link. Negative control: a run whose citations hold no issue a read's rows
// name (no loop over `keys` in `answerRun.readCall`) drops the link and says so.
//
// Every answer the card shows streams, a chart's too (R3): to words that ask for a chart of CORE's
// issues by status, the model reads CORE's progress and answers with a chart and words that come
// four characters a frame, a tenth of a second apart. The card shows the answer's first words
// before its later ones, then the whole answer and the chart with the server's counts over the
// seeded issues. Negative control: a server that holds such an answer until its reply is accepted
// (`call.OnPartial` set only `if !r.names(checkedKinds)` in `answerRun.attempt`) shows it whole
// at once, which fails the row's assertion that its first words came before its later ones.
//
// The person can stop the answer at any time (R3), in one row with the card's Stop and in another
// with Esc in the box: while a slow reply still streams, the stop leaves the card the words it
// showed, says "You stopped this answer." and offers Stop no more, keeps the bar open with the
// words in its box, and ends the run on the server, whose cancel ends the model call: the fake
// writing model records that the call's caller left before the reply was whole. Negative control:
// a stop that changes the card and sends no cancel (`useGoingAnswer`'s `stopAnswer` letting the
// stream go itself, not through `stop`, whose `cancelRun` calls `api.cancelGoingRequest`) leaves
// the model call running, which fails each row's server check.
//
// So the person can stop a question asked after an answer before any frame of its answer comes
// (R3), again in one row with the card's Stop and in another with Esc in the box: the words typed
// past an answer are asked on the pause, the fake decision model holds that run's decision and the
// fake writing model its first words, and the card still shows the earlier words' answer in the
// newer run's place. The hints say Esc Stop and that card offers Stop; the stop says "You stopped
// this answer.", keeps the bar open with the newer words in its box, and ends the newer run's
// model call on the server. Negative control: a bar that reads whether the answer can be stopped
// from the card it shows (`answerStoppable` from `shownAnswer` and `!stale`) offers no Stop on
// that card and says Esc Close, which fails each row's hint.

/** The value the chart draws for the point of `status`, whether the chart writes it as stored
 *  (`in_progress`) or in words (`In progress`). */
function chartValue(chart: Locator, status: string): Locator {
  return chart
    .getByTestId("going-block-chart-point")
    .filter({ hasText: new RegExp(status.replaceAll("_", "[_ ]"), "i") })
    .locator("td")
    .nth(1);
}

/** Seeds project CORE with two issues set in progress and a third that keeps the status a new
 *  issue is given, and answers that status: the counts every chart row reads are 2 and 1. */
async function seedStatusIssues(): Promise<string> {
  await createProject({ key: "CORE", name: "Core" });
  for (const title of ["Grind the lens", "Silver the mirror"]) {
    const made = await createIssue({ project: "CORE", title });
    await patchIssue(made.key, { status: "in_progress" });
  }
  return (await createIssue({ project: "CORE", title: "Align the finder" })).status;
}

/** Records, in the page, each text the answer card shows from here on, in order, so a row reads
 *  afterwards what the card showed while its answer streamed. */
async function recordCardTexts(page: Page): Promise<void> {
  await page.evaluate(() => {
    const shown: string[] = [];
    Reflect.set(window, "__cardTexts", shown);
    new MutationObserver(() => {
      const text = document.querySelector('[data-testid="going-answer-text"]')?.textContent ?? "";
      if (text !== "" && shown.at(-1) !== text) shown.push(text);
    }).observe(document.body, { characterData: true, childList: true, subtree: true });
  });
}

/** The texts `recordCardTexts` saw the card show, oldest first. */
function cardTexts(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const shown: unknown = Reflect.get(window, "__cardTexts");
    return Array.isArray(shown) ? shown.map(String) : [];
  });
}

/** The brief reply and the longer one the card previews: the card shows at most 3 lines of
 *  either, and no rule of length decides anything else about it. */
const PREVIEWS: readonly (readonly [string, string])[] = [
  ["a brief reply", "The craters are mapped in one place."],
  ["a longer reply of 150 words", plainWords("crater", 150)],
];

for (const [kind, reply] of PREVIEWS) {
  // SLOW(>=2s): a seeded issue and the pause's preview.
  test(`a pause streams ${kind} into a card above the hits, and nothing opens, starts or writes until the person acts`, async ({
    browser,
  }) => {
    modelsLane();
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Map the lunar craters" });
    const before = (await getIssueEvents(issue.key)).length;
    await scriptChat({ default: prose(reply) });
    await withAlice(browser, async (page) => {
      const started = countStartedRuns(page);
      await openBarOver(page, "/projects/CORE/issues");
      await askAndWait(page, "where are the lunar craters mapped");
      // The card sits above the hits, outside the list, at three lines whatever the reply's
      // length, and its button is in view.
      await expect(answerText(page)).toHaveClass(/line-clamp-3/);
      const card = await answerPanel(page).boundingBox();
      const list = await bar(page).getByRole("listbox").boundingBox();
      expect((card?.y ?? 0) + (card?.height ?? 0)).toBeLessThanOrEqual((list?.y ?? 0) + 1);
      await expect(
        answerPanel(page).getByRole("button", { name: "Open in panel" })
      ).toBeInViewport();
      // Neither reply opened a panel or started a run, and the store holds no write.
      await expect(sidePanel(page)).toHaveCount(0);
      await expect(bar(page)).toHaveAttribute("data-state", "search");
      expect(started.bodies).toHaveLength(0);
      expect((await getIssueEvents(issue.key)).length).toBe(before);
    });
  });
}

// SLOW(>=2s): two pauses, each with Jev's answer, and the first one's card.
test("under the line Do no answer card shows above the hits, not even the answer the card showed for the words before", async ({
  browser,
}) => {
  modelsLane();
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ project: "CORE", title: "Map the lunar craters" });
  const earlier = "where are the lunar craters mapped";
  const words = "mark the crater mapping as started";
  const reply = "The craters are mapped in one place.";
  // The fake writes the same short answer on every pause, so both words have one to show.
  await scriptChat({ default: prose(reply) });
  await scriptDecision({ default: decided("none", 0.99) });
  await withAlice(browser, async (page) => {
    const asked = countAskedRuns(page);
    await openBarOver(page, "/projects/CORE/issues");
    // Jev answers none: the line on top reads Ask, and the card above the hits shows the answer.
    await askAndWait(page, earlier);
    await expect(lineOnTop(page)).toHaveAttribute("data-line", "ask");
    await expect(answerText(page)).toContainText(reply);
    // Jev answers an action for the next words, so the line on top reads Do. The bar keeps the
    // earlier words' answer until the new words have one of their own, and lets the new words'
    // answer go as the line settles on Do, so the earlier answer is a card the bar still holds
    // under Do: only the rule that the card is Ask's keeps it off the screen.
    await scriptDecision({ default: decided("dispatch_issue_update", 0.99) });
    await searchBox(page).fill(words);
    await expect(lineOnTop(page)).toHaveAttribute("data-line", "do");
    await expect(answerPanel(page)).toHaveCount(0);
    // The pause asked a short answer for both words.
    expect(asked.words).toEqual([earlier, words]);
  });
});

// SLOW(>=2s): a run of two model calls and a read.
test("Enter starts a run: each tool call is a step sent as it starts and again as it ends, and the answer links each item it read", async ({
  browser,
}) => {
  modelsLane();
  test.setTimeout(90_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Map the lunar craters" });
  const words = "summarise the crater mapping";
  await scriptChat({
    default: prose("A short answer while the person pauses."),
    runs: [
      {
        turns: [
          callTool("dispatch_read", { issue: issue.key }),
          say(`The mapping is in [${issue.key}](/issues/${issue.key}).`),
        ],
        words,
      },
    ],
  });
  await withAlice(browser, async (page) => {
    const started = countStartedRuns(page);
    await openBarOver(page, "/projects/CORE/issues");
    await askTheAgent(page, words);
    // Enter on the line Ask handed the run to the panel at the side: one run, not a conversation
    // in the bar.
    await expectHandedToThePanel(page);
    const run = newestRun(page);
    await expect(run).toHaveAttribute("data-state", "done", { timeout: RUN_STEPS_MS });
    // Once the answer came, the steps fold into one line above it, which says what they did and
    // opens them on a click.
    const fold = run.getByTestId("going-steps-fold");
    await expect(fold).toHaveAccessibleName(/read 1 item$/i);
    await fold.click();
    await expect(run.getByTestId("going-step").first()).toHaveAttribute("data-tool", "call_tool");
    await expect(run.getByTestId("going-step").first()).toHaveAttribute("data-running", "false");
    // The ended step reads as words: the read's past form, never the tool's name or its JSON, and
    // its key is a plain link.
    await expect(run.getByTestId("going-step").first()).toHaveText(`Read ${issue.key}`);
    await expect(
      run.getByTestId("going-step").first().getByRole("link", { name: issue.key })
    ).toHaveAttribute("href", `/issues/${issue.key}`);
    // The answer's link to the item it read is the item's chip: its key, status and title.
    const answer = run.getByTestId("going-run-answer");
    await expect(answer.getByRole("link", { name: issue.key })).toHaveAttribute(
      "href",
      `/issues/${issue.key}`
    );
    await expect(answer.getByTestId("item-chip")).toContainText(issue.key);
    await expect(answer.getByTestId("item-chip")).toContainText("Map the lunar craters");
    await expect(run.getByTestId("going-run-state")).toHaveText("Done");
    // The run's stream, as the person reads it: the read's call frame, with its present words,
    // comes before the tool frame that ends the same step. Both can reach the page in one render,
    // so the running line itself is proven in `run-frames.test.ts` and `ConversationView.test.tsx`.
    const frames = await runFrames(page, (await run.getAttribute("data-run")) ?? "");
    const call = frames.findIndex((frame) => frame.name === "call");
    expect(frames[call]?.data).toMatchObject({
      kind: "read",
      label: `Reading ${issue.key}`,
      tool: "call_tool",
    });
    const step = frames[call]?.data.step;
    expect(typeof step).toBe("number");
    const ended = frames.findIndex((frame) => frame.name === "tool" && frame.data.step === step);
    expect(ended).toBeGreaterThan(call);
    expect(frames[ended]?.data).toMatchObject({ label: `Read ${issue.key}`, tool: "call_tool" });
    // Exactly one new agent run, of those words, as the line Ask.
    expect(started.bodies).toHaveLength(1);
    expect(started.bodies[0]).toMatchObject({ line: "ask", words });
  });
});

// SLOW(>=2s): a longer reply's card, the button, and one run whose answer is the full text.
test("Open in panel on the card of a long reply starts one run, and the panel shows its whole answer with no turn to shorten it", async ({
  browser,
}) => {
  modelsLane();
  test.setTimeout(90_000);
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ project: "CORE", title: "Map the lunar craters" });
  const words = "list every note on the crater mapping";
  // 150 words, past the 120 a short answer carries (`GOING_ANSWER_WORD_MAX`): the row reads that
  // the panel shows all of them, as the run ended its answer.
  const full = plainWords("note", 150);
  await scriptChat({
    default: prose(plainWords("preview", 150)),
    runs: [{ turns: [say(full)], words }],
  });
  await withAlice(browser, async (page) => {
    const started = countStartedRuns(page);
    await openBarOver(page, "/projects/CORE/issues");
    await askAndWait(page, words);
    await expect(sidePanel(page)).toHaveCount(0);
    await answerPanel(page).getByRole("button", { name: "Open in panel" }).click();
    await expectHandedToThePanel(page);
    // The whole answer, as the run ended it: its 150 words, none cut, none rewritten.
    await expect(newestRun(page).getByTestId("going-run-answer")).toHaveText(full, {
      timeout: RUN_STEPS_MS,
    });
    await expect(newestRun(page)).toHaveAttribute("data-state", "done", { timeout: RUN_STEPS_MS });
    expect(started.bodies).toHaveLength(1);
    expect(started.bodies[0]).toMatchObject({ line: "ask", words });
    await expect(sidePanel(page).getByTestId("going-run")).toHaveCount(1);
    expect(await runCalls(words)).toHaveLength(1);
  });
});

// SLOW(>=2s): three seeded issues, a run of a read, a chart and an answer.
test("each number of a chart is the server's count over the read, and the number the model wrote shows nowhere in it", async ({
  browser,
}) => {
  modelsLane();
  test.setTimeout(90_000);
  const unstarted = await seedStatusIssues();
  const words = "chart CORE's issues by status";
  await scriptChat({
    default: prose("A short answer while the person pauses."),
    runs: [
      {
        turns: [
          callTool("dispatch_issues", { project: "CORE" }),
          callTool("draw_block", {
            chain: [{ field: "status", op: "group" }, { op: "count" }],
            kind: "chart",
            steps: [{ call: 1, step: 2 }],
            title: "CORE's issues by status",
            x: "status",
            y: "count",
          }),
          // 83 is above 59, so no time or date on the page can hold it: the chart's caption shows
          // the time of its read ("as of 11:47 AM"), where a number up to 59 shows whenever the
          // clock's minute is that number.
          say("CORE holds 83 issues in progress."),
        ],
        words,
      },
    ],
  });
  await withAlice(browser, async (page) => {
    const started = countStartedRuns(page);
    await openBarOver(page, "/projects/CORE/issues");
    await askTheAgent(page, words);
    await expectHandedToThePanel(page);
    const run = newestRun(page);
    const chart = run.getByTestId("going-block");
    await expect(chart).toHaveAttribute("data-kind", "chart", { timeout: RUN_STEPS_MS });
    await expect(run).toHaveAttribute("data-state", "done", { timeout: RUN_STEPS_MS });
    // Two issues are in progress and one keeps a new issue's status, each count beside its own.
    await expect(chartValue(chart, "in_progress")).toHaveText("2");
    await expect(chartValue(chart, unstarted)).toHaveText("1");
    await expect(chart).not.toContainText("83");
    expect(started.bodies).toHaveLength(1);
  });
});

// SLOW(>=2s): three seeded issues, a read, and an answer with its chart paced over seconds.
test("a chart question's card streams its answer as the model writes it, then draws the chart with the server's counts", async ({
  browser,
}) => {
  modelsLane();
  test.setTimeout(90_000);
  const unstarted = await seedStatusIssues();
  const words = "chart the CORE issues by status";
  // Beside a chart, the check holds the answer to give a count the read returned, and every whole
  // number it writes to a count or a total a read returned: 2 and 1 are the counts of the two
  // statuses the read of CORE's progress returns.
  const answer = "2 CORE issues are in progress and 1 waits to be started.";
  await scriptChat({
    replies: [
      {
        // Four characters a frame, a tenth of a second apart, so the answer's first words reach
        // the card well before the reply ends.
        chunk: 4,
        delayMs: 100,
        final: {
          answer,
          block: { kind: "chart", spec: STATUS_CHART_SPEC, title: "CORE issues by status" },
        },
        toolCalls: [{ arguments: { project: "CORE" }, name: "read_progress" }],
      },
    ],
  });
  await withAlice(browser, async (page) => {
    await openBarOver(page, "/projects/CORE/issues");
    await recordCardTexts(page);
    await askAndWait(page, words);
    // The card showed the answer's first words without its middle ones: it streamed, and was not
    // held whole until the reply ended. A middle word, not the last: the server holds the last
    // word until a space or the reply's end completes it, so an answer fed whole still reaches
    // the card as everything but its last word, then that word.
    const shown = await cardTexts(page);
    expect(
      shown.some((text) => text.includes("2 CORE") && !text.includes("progress")),
      `the card showed ${JSON.stringify(shown)}`
    ).toBe(true);
    await expect(answerText(page)).toHaveText(answer);
    // Two issues are in progress and one keeps a new issue's status, each count beside its own.
    const chart = answerPanel(page).getByTestId("going-block");
    await expect(chart).toHaveAttribute("data-kind", "chart");
    await expect(chartValue(chart, "in_progress")).toHaveText("2");
    await expect(chartValue(chart, unstarted)).toHaveText("1");
  });
});

// SLOW(>=2s): three seeded issues, a first reply paced over seconds, a read and the answer from it.
test("an answer the card streamed and the server's check then refused gives way to the corrected answer, and the card says Dispatch replaced the first", async ({
  browser,
}) => {
  modelsLane();
  test.setTimeout(90_000);
  const keys = await seedIssues(["Grind the lens", "Silver the mirror", "Align the finder"]);
  // The words name an issue list, which the read of CORE's progress fills: the card streams their
  // answer as it comes, as it streams every answer.
  const words = "list the open issues of CORE";
  const corrected = "CORE holds three open issues.";
  await scriptChat({
    replies: [
      // Its first words are not the no-answer words, so they stream: four characters a frame, a
      // tenth of a second apart, so they reach the card well before the reply ends and is checked.
      prose("For CORE, Dispatch holds no answer.", { chunk: 4, delayMs: 100 }),
      // Asked again with the check's refusal, the model reads CORE's progress and answers from it.
      {
        final: { answer: corrected },
        toolCalls: [{ arguments: { project: "CORE" }, name: "read_progress" }],
      },
    ],
  });
  await withAlice(browser, async (page) => {
    const asked = countAskedRuns(page);
    await openBarOver(page, "/projects/CORE/issues");
    await recordCardTexts(page);
    await askAndWait(page, words);
    // The first reply's words were on the card before the check refused the reply: all but its
    // last word, which the server holds until a space completes it, drawn as Markdown or not yet.
    expect(await cardTexts(page)).toContainEqual(expect.stringContaining("Dispatch holds no"));
    // The card ends on the answer from the read alone, and says the first was replaced.
    await expect(answerText(page)).toHaveText(corrected);
    await expect(answerPanel(page).getByTestId("going-answer-replaced")).toHaveText(
      "Dispatch replaced the first answer."
    );
    await expect(answerPanel(page)).not.toContainText("no answer");
    // One question, whose short answer made its model calls inside the bound: the refused reply,
    // the read, and the answer, which the call carrying that read's result wrote.
    expect(asked.words).toEqual([words]);
    const calls = (await chatCalls()).received;
    expect(calls.length).toBeLessThanOrEqual(GOING_MODEL_CALL_MAX);
    const read = calls.at(-1)?.toolResults ?? [];
    expect(read).toHaveLength(1);
    for (const key of keys) expect(read[0]).toContain(key);
  });
});

/** The two ways the person stops the card's answer while it streams: the card's Stop, and Esc in
 *  the box. */
const STOPS: readonly (readonly [string, (page: Page) => Promise<void>])[] = [
  ["the card's Stop", (page) => answerPanel(page).getByTestId("going-answer-stop").click()],
  ["Esc in the box", (page) => searchBox(page).press("Escape")],
];

for (const [way, stop] of STOPS) {
  // SLOW(>=2s): a seeded issue, a reply paced over a minute, its first words on the card, and the
  // wait for the fake to see the call's caller leave.
  test(`${way} stops the card's answer while it streams: the card keeps its words and says so, and the server ends the model call`, async ({
    browser,
  }) => {
    modelsLane();
    await seedCoreIssue("Map the lunar craters");
    const words = "where are the lunar craters mapped";
    // 200 words, four characters a frame, a fifth of a second apart: a reply of over a minute,
    // so the card still streams when the row stops it.
    await scriptChat({ default: prose(plainWords("crater", 200), { chunk: 4, delayMs: 200 }) });
    await withAlice(browser, async (page) => {
      await openBarOver(page, "/projects/CORE/issues");
      await searchBox(page).fill(words);
      const card = answerPanel(page);
      await expect(answerText(page)).toContainText("crater0", { timeout: ANSWER_ENDS_MS });
      await expect(card).toHaveAttribute("data-state", "streaming");
      await expect(card.getByTestId("going-answer-stop")).toBeVisible();
      // The model call is out, and its caller has not left it.
      const out = (await chatCalls()).received;
      expect(out).toHaveLength(1);
      expect(out[0]?.left).toBeNull();

      await stop(page);
      await expect(card).toHaveAttribute("data-state", "stopped");
      await expect(card.getByTestId("going-answer-stopped")).toHaveText("You stopped this answer.");
      await expect(card.getByTestId("going-answer-stop")).toHaveCount(0);
      await expect(answerText(page)).toContainText("crater0");
      // The bar stays open, with the words in its box.
      await expect(bar(page)).toBeVisible();
      await expect(searchBox(page)).toHaveValue(words);
      // The stop ended the run on the server, whose cancel ended its model call within one step
      // of the stream: the fake saw the call's caller leave before the reply was whole.
      await expect
        .poll(async () => (await chatCalls()).received.map((call) => call.left !== null), {
          timeout: 5_000,
        })
        .toEqual([true]);
    });
  });
}

for (const [way, stop] of STOPS) {
  // SLOW(>=2s): a seeded issue, two pauses, the first one's answer, and the second one's decision
  // held past the server's one-second bound before its model call starts.
  test(`${way} stops the newer question of words typed past an answer before its first frame, and the bar keeps those words`, async ({
    browser,
  }) => {
    modelsLane();
    await seedCoreIssue("Map the lunar craters");
    const earlier = "where are the lunar craters mapped";
    const words = "where are the lunar craters mapped now";
    const reply = "The craters are mapped in one place.";
    // The first question's decision is answered at once, and every later one is held, so the
    // newer run sends no decision frame; its model call, made once the server stops waiting on the
    // decision, writes its first words a minute later, so the newer run has no frame when the row
    // stops it.
    await scriptDecision({
      default: { ...decided("none", 0.99), hold: true },
      replies: [decided("none", 0.99)],
    });
    await scriptChat({
      default: prose(plainWords("crater", 200), { chunk: 4, delayMs: 60_000 }),
      replies: [prose(reply)],
    });
    await withAlice(browser, async (page) => {
      try {
        const asked = countAskedRuns(page);
        const hints = bar(page).getByTestId("search-keyboard-hints");
        await openBarOver(page, "/projects/CORE/issues");
        await askAndWait(page, earlier);
        await expect(answerText(page)).toHaveText(reply);

        // Words typed past the answer, asked on the pause: until the newer run has something of
        // its own to draw, the card shows the earlier words' answer in its place.
        await searchBox(page).fill(words);
        await expect.poll(() => asked.words).toEqual([earlier, words]);
        const card = answerPanel(page);
        await expect(card).toHaveAttribute("data-state", "stale");
        await expect(hints).toContainText("Esc Stop");
        await expect(card.getByTestId("going-answer-stop")).toBeVisible();
        // The newer run's model call is out, and its caller has not left it.
        await expect
          .poll(async () => (await chatCalls()).received.map((call) => call.left !== null), {
            timeout: 5_000,
          })
          .toEqual([false, false]);
        await expect(card).toHaveAttribute("data-state", "stale");

        await stop(page);
        await expect(card).toHaveAttribute("data-state", "stopped");
        await expect(card.getByTestId("going-answer-stopped")).toHaveText(
          "You stopped this answer."
        );
        await expect(card.getByTestId("going-answer-stop")).toHaveCount(0);
        await expect(hints).toContainText("Esc Close");
        // The bar stays open, with the newer words in its box.
        await expect(bar(page)).toBeVisible();
        await expect(searchBox(page)).toHaveValue(words);
        // The stop ended the newer run on the server, whose cancel ended its model call: the fake
        // saw that call's caller leave, and the first call end whole.
        await expect
          .poll(async () => (await chatCalls()).received.map((call) => call.left !== null), {
            timeout: 5_000,
          })
          .toEqual([false, true]);
      } finally {
        await releaseDecisions();
      }
    });
  });
}

// SLOW(>=2s): three seeded issues, a read and the count from it.
test("a count answer rests on the read that returned its count: the card links that read's page and does not say it rests on no source", async ({
  browser,
}) => {
  modelsLane();
  await seedIssues(["Grind the lens", "Silver the mirror", "Align the finder"]);
  // The words ask for a count, which the server checks against the read of CORE's progress, whose
  // open issues are the three seeded.
  const words = "how many open issues does CORE hold";
  const answer = "CORE holds 3 open issues.";
  await scriptChat({
    replies: [
      {
        final: { answer },
        toolCalls: [{ arguments: { project: "CORE" }, name: "read_progress" }],
      },
    ],
  });
  await withAlice(browser, async (page) => {
    await openBarOver(page, "/projects/CORE/issues");
    await askAndWait(page, words);
    await expect(answerText(page)).toHaveText(answer);
    const source = answerPanel(page).getByTestId("going-answer-item");
    await expect(source).toHaveCount(1);
    await expect(source).toHaveText("CORE progress");
    await expect(source).toHaveAttribute("href", "/projects/CORE");
    await expect(answerPanel(page).getByTestId("going-answer-no-source")).toHaveCount(0);
  });
});

// SLOW(>=2s): a claimed issue, a live planner, a read of the roster and the answer from it.
test("an answer's link to an issue the roster's claims name is kept: the card draws the issue, and no line says a link was dropped", async ({
  browser,
}) => {
  modelsLane();
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Map the lunar craters" });
  const token = await mintAgentToken("answer-roster-link-e2e", "alice");
  await resetFakeEnvoy();
  await setLiveSessions([plannerSession]);
  await claimIssue(issue.key, {
    actor: { id: plannerSession.session_id, kind: "session" },
    as: "agent",
    token,
  });
  // The words name no issue, so the issue reaches the run through the roster's claims alone.
  const words = "what is the planner doing";
  await scriptChat({
    replies: [
      {
        final: { answer: `The planner holds the claim on [${issue.key}](/issues/${issue.key}).` },
        toolCalls: [{ arguments: {}, name: "read_roster" }],
      },
    ],
  });
  await withAlice(browser, async (page) => {
    await openBarOver(page, "/projects/CORE/issues");
    await askAndWait(page, words);
    await expect(answerText(page)).toContainText(issue.key);
    await expect(answerText(page).getByTestId("item-chip")).toHaveCount(1);
    await expect(answerPanel(page).getByTestId("going-answer-changed")).toHaveCount(0);
  });
});
