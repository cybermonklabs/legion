/** @stack real
 *  Dashboard on the new issue page, with the reader's setting on: what the server decides for
 *  each of its parts and for the header's count is what these rows read - which open asks wait on
 *  the person and whose turn each is, which decisions wait for a review, which approval a later
 *  version made stale, which threads hold a write the person has not read, the issue's Legion
 *  phase, rounds and claims, and how each check stands at the pull request's head - with the
 *  addresses that open Dashboard and Conversation, the reads Dashboard and Details send, and what
 *  each act in place writes. */

import { existsSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { URGENCY_LABELS } from "../web/src/components/list/urgency-words";
import {
  ASK_APPROVAL_WORDS,
  ASK_FORM_WORDS,
  ASK_LINE_WORDS,
} from "../web/src/features/ask-body/ask-body-words";
import {
  DECISION_ACT_WORDS,
  DECISION_LINE_WORDS,
  DECISION_STATE_WORDS,
} from "../web/src/features/decision-card/decision-card-words";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import {
  AUTHOR_TEXT_ATTRIBUTE,
  PAGE_CHROME_ATTRIBUTE,
} from "../web/src/features/issue-page/page-structure";
import {
  CONTROL_LABELS,
  DASHBOARD_WORDS,
  DECLARED_WORDS,
  NODE_TYPE_NAMES,
  PHASE_WORDS,
  PRESET_NAMES,
  type Preset,
  THREADS_WORDS,
  wordsIn,
} from "../web/src/features/issue-page/page-words";
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { PAGE_COLORS } from "../web/src/theme/classes";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  deleteComment,
  getComment,
  getIssue,
  getMessage,
  patchIssue,
} from "./api";
import { expectReadable } from "./contrast";
import {
  ASK_TODAY,
  awaitDashboardCheckEvents,
  type DashboardSeed,
  type ItemKind,
  READER,
  type RoundIds,
  SEEDED_LEGION,
  seedDashboard,
  seedDashboardThreadIssue,
  seedPhaseIssue,
  type WaitingItem,
  writeRounds,
} from "./dashboard-seed";
import {
  beyondShell,
  countOf,
  drawEveryItem,
  drawnItems,
  expectLinkedSteps,
  itemOf,
  itemsOf,
  LINKED_STEPS,
  literal,
  namedByR8,
  newestOf,
  nextFive,
  olderOf,
  phaseLink,
  ROLE_WORDS,
  roleWordsOf,
  roundsTrack,
  STEP_ROWS,
  shellPollsOf,
  shellRoutesOf,
  TILES,
  testIdOf,
  trackBeforePress,
  waitingOf,
} from "./dashboard-support";
import { PRESS_SQUARE } from "./design-audits";
import { afterPress, holdEnter } from "./held-press";
import { asSession } from "./inbox-threads";
import {
  contentsPane,
  detailsClose,
  gotoIssue,
  issuePage,
  marginShell,
  openDetails,
  openMenu,
  PRESET_CHOOSER,
  phase,
  presetChooser,
  presetMenu,
  presetMenuItem,
  presetRow,
  presetToggle,
  presetToggles,
  viewportAt,
} from "./issue-page";
import { blockNode, expectOpeningLanded, focusThePage, nodeRow, tree } from "./issue-page-g";
import { childrenSection, focusedNodeId, identityBlockBottom } from "./issue-page-i";
import { planView } from "./issue-page-k";
import { expectHandoffLanded, historyPanel } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { expectHeaderDrawn, waitingCount } from "./issue-page-p";
import { decisionsBody } from "./issue-page-q";
import {
  expectThreadsDrawn,
  openedRecord,
  SHOW_NEXT_NAME,
  showNextControl,
  threadRows,
  threadsPath,
} from "./issue-page-threads";
import { pressChord } from "./keyboard";
import { expect, type Locator, type Page, test } from "./test";
import { type ApiRequests, expectNothingLater, watchLoad } from "./traffic";
import { asUser } from "./users";

const PART_M_DETAILS = existsSync(
  fileURLToPath(new URL("../web/src/features/issue-page/FocusedNodeFacts.tsx", import.meta.url))
);

const PART_L_FOOT = existsSync(
  fileURLToPath(new URL("../web/src/features/issue-page/IssueComposer.tsx", import.meta.url))
);

const DESKTOP_WIDTH = 1440;
const PHONE_WIDTH = 390;
const TOOLBAR_FROM = 1280;

const COLD_LOAD_AT_MOST = 40;

function seeded(): Promise<DashboardSeed> {
  return seedDashboard();
}

async function seededRounds(): Promise<{ readonly key: string; readonly rounds: RoundIds }> {
  const key = await seedPhaseIssue(SEEDED_LEGION);
  return { key, rounds: await writeRounds(key) };
}

function viewOn(page: Page): Locator {
  return presetRow(page).locator(
    `button[aria-pressed="true"] [data-preset-name], ${PRESET_CHOOSER} [data-preset-name]`
  );
}

async function expectDashboard(page: Page, where: string): Promise<void> {
  await expect(viewOn(page), `${where} does not have Dashboard on`).toHaveText(
    PRESET_NAMES.dashboard
  );
  await expect(waitingOf(issuePage(page)), `${where} draws no Dashboard`).toBeVisible();
  await expect(tree(page), `${where} draws the outline with Dashboard`).toHaveCount(0);
}

async function expectConversation(page: Page, where: string): Promise<void> {
  await expect(viewOn(page), `${where} does not have Conversation on`).toHaveText(
    PRESET_NAMES.conversation
  );
  await expect(tree(page), `${where} draws no outline`).toHaveCount(1);
  await expect(waitingOf(issuePage(page)), `${where} draws Dashboard`).toHaveCount(0);
}

async function expectDashboardFirst(page: Page, width: number): Promise<void> {
  if (width >= TOOLBAR_FROM) {
    await expect(
      presetToggles(page).first().locator("[data-preset-name]"),
      `the view row's first control is not Dashboard at ${width} px`
    ).toHaveText(PRESET_NAMES.dashboard);
    return;
  }
  await expect(presetChooser(page), `the view row draws no one control at ${width} px`).toHaveCount(
    1
  );
  await presetChooser(page).click();
  await expect(
    presetMenu(page).getByRole("radio").first(),
    `the view row's first item is not Dashboard at ${width} px`
  ).toHaveAccessibleName(new RegExp(`^${PRESET_NAMES.dashboard}( |$)`));
  await page.keyboard.press("Escape");
  await expect(openMenu(page)).toHaveCount(0);
}

async function pressView(page: Page, preset: Preset, width: number): Promise<void> {
  const name = PRESET_NAMES[preset];
  if (width >= TOOLBAR_FROM) {
    const toggle = presetToggle(page, preset);
    await expect(toggle, `the view row draws no ${name} control at ${width} px`).toHaveCount(1);
    await toggle.click();
    return;
  }
  await expect(presetChooser(page), `the view row draws no one control at ${width} px`).toHaveCount(
    1
  );
  await presetChooser(page).click();
  const item = presetMenuItem(page, preset);
  await expect(item, `the view row's menu holds no ${name} at ${width} px`).toHaveCount(1);
  await item.click();
}

async function chord(page: Page, second: "c" | "w"): Promise<void> {
  await focusThePage(page);
  await pressChord(page, "t", second);
}

async function slugsOf(key: string): Promise<ReadonlyMap<string, string>> {
  return new Map(
    ((await getIssue(key)).artifacts ?? []).map((artifact) => [artifact.id, artifact.slug])
  );
}

function wordsBeside(
  scope: Locator,
  first: string,
  second: string
): Promise<{ beside: boolean; drawn: boolean[]; sameLine: boolean }> {
  return scope.evaluate(
    (root, words) => {
      const boxes = words.map((word) => {
        const pattern = new RegExp(`(^|[^\\p{L}\\p{N}])(${word})(?![\\p{L}\\p{N}])`, "iu");
        const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          const parent = node.parentElement;
          const match = pattern.exec(node.textContent ?? "");
          if (parent === null || match === null || !parent.checkVisibility()) continue;
          const start = match.index + (match[1] ?? "").length;
          const range = document.createRange();
          range.setStart(node, start);
          range.setEnd(node, start + word.length);
          return range.getBoundingClientRect();
        }
        return null;
      });
      const [one, two] = boxes;
      const drawn = boxes.map((box) => box !== null);
      if (one == null || two == null) return { beside: false, drawn, sameLine: false };
      const gap = Math.max(one.left, two.left) - Math.min(one.right, two.right);
      return { beside: gap <= 24, drawn, sameLine: one.top < two.bottom && two.top < one.bottom };
    },
    [first, second]
  );
}

// SLOW(>=2s): the whole Dashboard seed - an issue with seven children, six handoffs, five checks
test("Dashboard is the first tab and each of its numbers is the seed's", async ({ browser }) => {
  await phase(browser, seeded, async (page, seed) => {
    await gotoIssue(page, `/issues/${seed.key}`);
    await expectDashboardFirst(page, DESKTOP_WIDTH);
    await expectDashboard(page, "the bare address");

    const waiting = waitingOf(issuePage(page));
    await expect(countOf(waiting)).toHaveText(String(seed.items.length));
    await expect
      .poll(() => drawnItems(waiting), { message: "the first five are not the newest five" })
      .toEqual(seed.items.slice(0, 5).map(testIdOf));
    await expect(nextFive(waiting)).toContainText(String(seed.items.length - 5));
    await nextFive(waiting).click();
    await expect
      .poll(() => drawnItems(waiting), { message: "the list is not each item once, newest first" })
      .toEqual(seed.items.map(testIdOf));
    await expect(nextFive(waiting)).toHaveCount(0);

    await expect(itemOf(waiting, { id: seed.threads.daemon, kind: "thread" })).toHaveCount(0);
    await expect(itemOf(waiting, { id: seed.asks.replied, kind: "thread" })).toHaveCount(0);
    await expect(itemOf(waiting, { id: seed.specArtifactId, kind: "stale" })).toHaveCount(0);
    await expect(itemOf(waiting, { id: seed.verificationArtifactId, kind: "stale" })).toHaveCount(
      1
    );
    const request = itemOf(waiting, { id: seed.asks.approval.id, kind: "approval" });
    await expect(request.locator("[data-ask-body]")).toHaveCount(1);
    await expect(request).toContainText(new RegExp(`\\b${seed.asks.approval.version}\\b`));
    for (const item of seed.items.filter((one) => one.kind === "question")) {
      await expect(itemOf(waiting, item).locator("[data-ask-body]")).toHaveCount(1);
    }
    for (const item of seed.items.filter((one) => one.kind === "decision")) {
      const card = itemOf(waiting, item).locator("[data-decision-card]");
      await expect(card).toHaveCount(1);
      await expect(card).toContainText(seed.decisions.author);
    }

    const urgent = itemOf(waiting, { id: seed.asks.urgent, kind: "question" }).locator(
      "[data-ask-body]"
    );
    await expect(urgent).toContainText(URGENCY_LABELS.high);
    expect(
      await wordsBeside(urgent, NODE_TYPE_NAMES.ask, URGENCY_LABELS.high),
      `the urgent question does not draw "${URGENCY_LABELS.high}" beside its kind`
    ).toEqual({ beside: true, drawn: [true, true], sameLine: true });

    const track = await roundsTrack(issuePage(page));
    await expect(track.locator('[aria-current="step"]')).toHaveText(/^Planning\b/);
    await expect(track.getByRole("button")).toHaveCount(0);

    const progress = issuePage(page).getByRole("region", { exact: true, name: "Progress" });
    await expect(progress, "Dashboard draws no tiles").toBeVisible();
    for (const [tile, name] of Object.entries(TILES) as [keyof typeof TILES, string][]) {
      const meter = progress
        .getByRole("button", { name: new RegExp(`^${name}`) })
        .getByRole("meter");
      await expect(meter, `the ${name} tile`).toHaveAttribute(
        "aria-valuenow",
        String(seed.tiles[tile].ids.length)
      );
      await expect(meter, `the ${name} tile`).toHaveAttribute(
        "aria-valuemax",
        String(seed.tiles[tile].whole)
      );
    }

    const agents = issuePage(page).getByRole("region", { exact: true, name: "Agents at work" });
    await expect(agents, "Dashboard draws no agents at work").toBeVisible();
    await expect(agents.getByRole("listitem")).toHaveText(
      SEEDED_LEGION.roles
        .filter((role) => role.state !== "retired")
        .map(
          (role) =>
            new RegExp(
              `^${literal(role.role)}\\b[\\s\\S]*\\b${roleWordsOf({ state: role.state, in_turn: role.inTurn })}$`,
              "i"
            )
        )
    );

    await expect(tree(page), "Dashboard draws the outline").toHaveCount(0);
    await expect(contentsPane(page), "Dashboard draws the Contents pane").toHaveCount(0);
    for (const label of [
      CONTROL_LABELS.in_short,
      CONTROL_LABELS.in_short_what,
      CONTROL_LABELS.in_short_why,
      CONTROL_LABELS.in_short_done,
    ]) {
      await expect(
        issuePage(page).getByText(label, { exact: true }),
        `Dashboard draws the three sentences' "${label}"`
      ).toHaveCount(0);
    }
    await expect(childrenSection(page), "Dashboard draws a children's section").toHaveCount(0);
    await expect(
      issuePage(page).locator('[data-node-type="child_issue"]'),
      "Dashboard draws the children as rows"
    ).toHaveCount(0);
  });
});

// SLOW(>=2s): the whole Dashboard seed, then at each width four loads of Dashboard's and
test("the bare address opens Dashboard, and a bare address naming a node opens Conversation at it @phone", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seeded, async (page, seed) => {
    const key = seed.key;
    const widths =
      test.info().project.name === "iphone" ? [PHONE_WIDTH] : [DESKTOP_WIDTH, PHONE_WIDTH];
    for (const width of widths) {
      await page.setViewportSize(viewportAt(width));
      const at = `at ${width} px`;

      await gotoIssue(page, `/issues/${key}`);
      await expectDashboard(page, `the bare address ${at}`);
      await expectDashboardFirst(page, width);
      await gotoIssue(page, presetPath(key, "dashboard"));
      await expectDashboard(page, `/dashboard ${at}`);

      await gotoIssue(page, presetPath(key, "conversation"));
      await expectConversation(page, `/conversation ${at}`);
      await expectOpeningLanded(page);
      await pressView(page, "dashboard", width);
      await expect(page).toHaveURL(new RegExp(`${presetPath(key, "dashboard")}$`));
      await expectDashboard(page, `the Dashboard control ${at}`);

      if (width >= TOOLBAR_FROM) await pressView(page, "dashboard", width);
      else await pressView(page, "conversation", width);
      await expect(page).toHaveURL(new RegExp(`${presetPath(key, "conversation")}$`));
      await expectConversation(page, `the press that leaves Dashboard ${at}`);

      if (width >= TOOLBAR_FROM) await expectOpeningLanded(page);
      await chord(page, "w");
      await expect(page, `t w did not open Dashboard ${at}`).toHaveURL(
        new RegExp(`${presetPath(key, "dashboard")}$`)
      );
      await expectDashboard(page, `t w ${at}`);
      await chord(page, "c");
      await expect(page, `t c did not open Conversation ${at}`).toHaveURL(
        new RegExp(`${presetPath(key, "conversation")}$`)
      );
      await expectConversation(page, `t c ${at}`);

      await pressView(page, "dashboard", width);
      await expectDashboard(page, `the Dashboard control ${at}`);
      await pressView(page, "conversation", width);
      await expect(page).toHaveURL(new RegExp(`${presetPath(key, "conversation")}$`));
      await expectConversation(page, `the Conversation control ${at}`);

      if (width !== widths[0]) continue;
      const slugs = await slugsOf(key);

      for (const named of [
        {
          address: `/issues/${key}#b-r1`,
          node: blockNode(slugs.get(seed.specArtifactId) ?? "", "r1"),
          what: "#b-r1",
        },
        {
          address: `/issues/${key}?ask=${seed.asks.byOption.id}`,
          node: seed.asks.byOption.id,
          what: "?ask=",
        },
        {
          address: `/issues/${key}?comment=${seed.threads.comment}`,
          node: seed.threads.comment,
          what: "?comment=",
        },
      ]) {
        await gotoIssue(page, named.address);
        await expectConversation(page, `the bare address with ${named.what}`);
        await expectOpeningLanded(page);
        await expect
          .poll(() => focusedNodeId(page), {
            message: `the bare address with ${named.what} does not focus the row it names`,
          })
          .toBe(named.node);
      }

      const words = (await getComment(seed.threads.comment)).comment.body;
      await gotoIssue(page, `/issues/${key}?q=${encodeURIComponent(words)}`);
      await expectConversation(page, "the bare address with ?q=");
      await expect(
        nodeRow(page, seed.threads.comment).first(),
        "?q= draws no row of the comment its words are from"
      ).toBeVisible();
      await expect(
        nodeRow(page, seed.threads.message),
        "?q= draws a row whose words do not hold it"
      ).toHaveCount(0);

      const decision = blockNode(
        slugs.get(seed.decisionsDocumentId) ?? "",
        seed.decisions.first.id
      );
      await gotoIssue(page, presetPath(key, "decisions"));
      const link = decisionsBody(page)
        .locator(`[data-node-row][data-node-id="${decision}"] a[data-entry-link]`)
        .first();
      await expect(
        link,
        "the decision's link in the conversation is not /conversation's"
      ).toHaveAttribute("href", `${presetPath(key, "conversation")}#b-${seed.decisions.first.id}`);
      await link.click();
      await expect(page).toHaveURL(
        new RegExp(`${presetPath(key, "conversation")}#b-${literal(seed.decisions.first.id)}$`)
      );
      await expectConversation(page, "the Decisions view's link in the conversation");
      await expect
        .poll(() => focusedNodeId(page), {
          message: "the Decisions view's link in the conversation does not focus the decision",
        })
        .toBe(decision);
    }
  });
});

// SLOW(>=2s): the page is held busy for 1.5 s, longer than a shortcut waits for its second key.
test("t then w pressed within a second opens Dashboard, also when the page is too busy to hear the w within that second @webkit", async ({
  browser,
}) => {
  const seed = async () => {
    await createProject({ key: "BUSY", name: "Busy page" });
    const title = "Two keys on a busy page";
    const { key } = await createIssue({ force: true, project: "BUSY", title });
    await createComment(key, { body: "A row for the focus to land on." });
    return key;
  };
  await phase(browser, seed, async (page, key) => {
    await gotoIssue(page, presetPath(key, "conversation"));
    await expectOpeningLanded(page);
    const keys = await page.evaluateHandle((busyFor) => {
      const heard: { at: number; pressed: number }[] = [];
      window.addEventListener("keydown", (event) => {
        let now = performance.now();
        heard.push({ at: now, pressed: event.timeStamp });
        const until = now + (heard.length === 1 ? busyFor : 0);
        while (now < until) now = performance.now();
      });
      return heard;
    }, 1_500);
    await chord(page, "w");
    await expect(page).toHaveURL(new RegExp(`${presetPath(key, "dashboard")}$`));
    const [t, w] = await keys.jsonValue();
    if (t === undefined || w === undefined) throw new Error("the page heard fewer than two keys");
    expect(w.pressed - t.pressed, "w was not pressed within a second of t").toBeLessThan(1_000);
    expect(w.at - t.at, "the page was not busy past that second").toBeGreaterThan(1_000);
  });
});

// SLOW(>=2s): the whole Dashboard seed, then seven loads - each view of the row and a document -
test("the header counts Dashboard's items on every view and drops one per act", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seeded, async (page, seed) => {
    const key = seed.key;
    const waiting = waitingOf(issuePage(page));
    const counted = (items: number) => `Waiting on you · ${items}`;

    await gotoIssue(page, presetPath(key, "dashboard"));
    await expectDashboard(page, "/dashboard");
    await expect(countOf(waiting)).toHaveText(String(seed.items.length));
    await expectHeaderDrawn(page);
    await expect(
      waitingCount(page),
      "the header's count on Dashboard is not its list's"
    ).toHaveText(counted(seed.items.length));

    for (const view of ["conversation", "spec", "verification", "plan", "decisions"] as const) {
      await gotoIssue(page, presetPath(key, view));
      await expectHeaderDrawn(page);
      await expect(
        waitingCount(page),
        `the header's count on ${view} is not the number of Dashboard's items`
      ).toHaveText(counted(seed.items.length));
    }
    const slug = (await slugsOf(key)).get(seed.verificationArtifactId) ?? "";
    await gotoIssue(page, buildIssuePath({ key, kind: "artifact", slug }));
    await expectHeaderDrawn(page);
    await expect(
      waitingCount(page),
      "the header's count on a document is not the number of Dashboard's items"
    ).toHaveText(counted(seed.items.length));

    await gotoIssue(page, presetPath(key, "dashboard"));
    await expectDashboard(page, "/dashboard");
    let left = seed.items.length;
    const gone = async (item: WaitingItem) => {
      left -= 1;
      await expect(itemOf(waiting, item), `${testIdOf(item)} stays in the list`).toHaveCount(0);
      await expect(countOf(waiting)).toHaveText(String(left));
      await expect(
        waitingCount(page),
        `the header does not read one less once ${testIdOf(item)} left`
      ).toHaveText(counted(left));
    };

    const request: WaitingItem = { id: seed.asks.approval.id, kind: "approval" };
    await itemOf(waiting, request)
      .getByRole("radio", { name: /^Approve/ })
      .check();
    await itemOf(waiting, request).getByRole("button", { exact: true, name: "Answer" }).click();
    await gone(request);

    const stale: WaitingItem = { id: seed.verificationArtifactId, kind: "stale" };
    await itemOf(waiting, stale)
      .getByRole("button", { name: /^Approve v\d+$/ })
      .click();
    await gone(stale);

    const changed: WaitingItem = { id: seed.decisions.second.node, kind: "decision" };
    const changedCard = itemOf(waiting, changed).locator("[data-decision-card]");
    await changedCard.getByRole("button", { exact: true, name: "Change" }).click();
    await changedCard
      .getByRole("textbox", { name: "Your change" })
      .fill("Count the threads apart.");
    await changedCard.getByRole("button", { exact: true, name: "Send change" }).click();
    await gone(changed);

    const kept: WaitingItem = { id: seed.decisions.first.node, kind: "decision" };
    await itemOf(waiting, kept)
      .locator("[data-decision-card]")
      .getByRole("button", { exact: true, name: "Keep" })
      .click();
    await gone(kept);

    const byOption: WaitingItem = { id: seed.asks.byOption.id, kind: "question" };
    await itemOf(waiting, byOption).getByRole("radio", { name: seed.asks.byOption.option }).check();
    await itemOf(waiting, byOption).getByRole("button", { exact: true, name: "Answer" }).click();
    await gone(byOption);

    const inWords: WaitingItem = { id: seed.asks.inWords, kind: "question" };
    await itemOf(waiting, inWords)
      .locator("[data-ask-answer]")
      .pressSequentially("Nothing waits on you.");
    await itemOf(waiting, inWords).getByRole("button", { exact: true, name: "Answer" }).click();
    await gone(inWords);

    const thread: WaitingItem = { id: seed.threads.comment, kind: "thread" };
    await itemOf(waiting, thread).getByRole("textbox", { name: "Reply" }).fill("Thank you.");
    await itemOf(waiting, thread).getByRole("button", { exact: true, name: "Send" }).click();
    await gone(thread);
  });
});

// SLOW(>=2s): two loads of Dashboard, each followed by opening an unread thread.
test("a thread item's link opens the thread", async ({ browser }) => {
  const seed = await seedDashboardThreadIssue();
  const utc = "2026-03-08T06:30:00Z";
  const body = `The window opens at ${utc}.`;
  const { message } = await getMessage(seed.key, seed.threads.message);
  const sessionReply = await createMessage(
    seed.key,
    { body, in_reply_to: message.id },
    { actor: message.author, as: "agent" }
  );
  const humanReply = await createMessage(
    seed.key,
    { body, in_reply_to: message.id },
    { login: "bob" }
  );

  const context = await asUser(browser, READER, {
    locale: "en-US",
    timezoneId: "America/New_York",
  });
  try {
    await withIssuePage(context, READER);
    const page = await context.newPage();
    await page.setViewportSize(viewportAt(DESKTOP_WIDTH));
    for (const id of [seed.threads.message, seed.threads.comment]) {
      const thread = {
        address: buildIssuePath({ key: seed.key, kind: "threads", record: id }),
        id,
      };
      await gotoIssue(page, presetPath(seed.key, "dashboard"));
      await expectDashboard(page, "/dashboard");
      const item = itemOf(waitingOf(issuePage(page)), { id: thread.id, kind: "thread" });
      if (id === message.id) {
        const sessionBody = item.locator(
          `[data-thread-entry="${sessionReply.id}"] .dispatch-markdown`
        );
        await expect(sessionBody).toBeVisible();
        await expect(sessionBody).toHaveText("The window opens at 3/8/2026, 1:30:00 AM EST.");
        await expect(sessionBody.locator("time")).toHaveAttribute("datetime", utc);
        const humanBody = item.locator(`[data-thread-entry="${humanReply.id}"] .dispatch-markdown`);
        await expect(humanBody).toBeVisible();
        await expect(humanBody).toHaveText(body);
      }
      const link = item.locator(`a[href$="${thread.address}"]`);
      await expect(link, `the thread item draws no link to ${thread.address}`).not.toHaveCount(0);
      await link.first().click();
      await expect(page).toHaveURL(new RegExp(`${literal(thread.address)}$`));
      await expectThreadsDrawn(page, thread.address);
      await expect(
        openedRecord(page),
        `${thread.address}, followed from Dashboard, does not open the thread's record`
      ).toHaveAttribute("data-thread-record", thread.id);
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the whole Dashboard seed before one load of Dashboard, every item drawn, and Details
test("Details on a focused ask reads that ask and its references", async ({ browser }) => {
  test.skip(
    !PART_M_DETAILS,
    "Details draws a focused node's facts only with part M's FocusedNodeFacts.tsx, " +
      "which this head does not hold; part M's branch runs this row"
  );
  await phase(browser, seeded, async (page, seed) => {
    const ask = seed.asks.byOption.id;
    const reference = `dispatch://${seed.key}/ask/${ask}`;
    const reads = await watchLoad(page);
    const askReads = () =>
      reads.requests.filter((sent) => sent.method === "GET" && sent.path === `/api/v1/asks/${ask}`)
        .length;
    const referenceReads = () =>
      reads.requests.filter((sent) => {
        const url = new URL(sent.path, "http://dashboard");
        return (
          sent.method === "GET" &&
          url.pathname === "/api/v1/references" &&
          url.searchParams.get("to") === reference
        );
      }).length;

    await gotoIssue(page, presetPath(seed.key, "dashboard"));
    await expectDashboard(page, "/dashboard");
    const waiting = waitingOf(issuePage(page));
    await drawEveryItem(waiting, seed);

    const answer = itemOf(waiting, { id: ask, kind: "question" }).locator("[data-ask-answer]");
    await expect(answer, "the question's item draws no answer box").toHaveCount(1);
    await answer.focus();
    await expectNothingLater(page, reads, () => expect(answer).toBeFocused());
    expect(askReads(), "Dashboard read the focused question before Details opened").toBe(0);

    const control = page.getByTestId("issue-details-control");
    await expect(control, "the page draws no Details control").toHaveCount(1);
    await control.click();
    await expect(marginShell(page), "the Details control opened no Details").toBeVisible();
    await expect(answer, "opening Details took the focus off the question").toBeFocused();
    await expect
      .poll(askReads, {
        message: `opening Details on the focused question sent no GET /api/v1/asks/${ask}`,
      })
      .toBeGreaterThan(0);
    const facts = marginShell(page).getByTestId("focused-node-facts");
    await expect(facts, "Details draws no facts of the focused question").toHaveAttribute(
      "data-focused-node",
      ask
    );
    await expect(facts).toContainText(new RegExp(`\\b${NODE_TYPE_NAMES.ask}\\b`, "i"));

    const references = facts.locator("section[data-node-references] > button[aria-expanded]");
    await expect(references, "the question's facts draw no control for its references").toHaveCount(
      1
    );
    expect(referenceReads(), "Details read the question's references before they opened").toBe(0);
    await references.click();
    await expect(references).toHaveAttribute("aria-expanded", "true");
    await expect
      .poll(referenceReads, {
        message: `opening the question's references sent no GET /api/v1/references?to=${reference}`,
      })
      .toBeGreaterThan(0);
  });
});

// SLOW(>=2s): the whole Dashboard seed, then at each width one load of the bare address and one
test("Dashboard at rest draws neither the writing box nor the read mark, and Conversation draws both @phone", async ({
  browser,
}) => {
  test.skip(
    !PART_L_FOOT,
    "The foot draws a writing box and a read mark only with part L's IssueComposer.tsx, " +
      "which this head does not hold; the row runs once this branch holds part L"
  );
  test.setTimeout(120_000);
  await phase(browser, seeded, async (page, seed) => {
    const key = seed.key;
    const box = page.getByTestId("issue-composer");
    const mark = page.locator("[data-outline-end]");
    const widths =
      test.info().project.name === "iphone" ? [PHONE_WIDTH] : [DESKTOP_WIDTH, PHONE_WIDTH];
    for (const width of widths) {
      await page.setViewportSize(viewportAt(width));
      const at = `at ${width} px`;

      await gotoIssue(page, `/issues/${key}`);
      await expectDashboard(page, `the bare address ${at}`);
      await expect(box, `Dashboard at rest draws the writing box ${at}`).toBeHidden();
      await expect(mark, `Dashboard at rest draws the read mark ${at}`).toHaveCount(0);

      await pressView(page, "conversation", width);
      await expect(page).toHaveURL(new RegExp(`${presetPath(key, "conversation")}$`));
      await expectConversation(page, `the Conversation control ${at}`);
      await expect(box, `Conversation at rest draws no writing box ${at}`).toBeVisible();
      await expect(mark, `Conversation at rest draws no read mark ${at}`).toHaveCount(1);
    }
  });
});

// SLOW(>=2s): the whole Dashboard seed, two loads of Spec and one cold load of Dashboard, each read
test("pressing Dashboard from Spec sends only R8's reads, and a cold load stays under 40", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seeded, async (page, seed) => {
    await awaitDashboardCheckEvents(page, seed.key);
    const issuePath = `/api/v1/issues/${seed.key}`;
    const issueReads = (traffic: ApiRequests) =>
      traffic.requests
        .filter((sent) => sent.method === "GET" && sent.path.split("?")[0] === issuePath)
        .map((sent) => sent.path);
    const reads = await watchLoad(page);
    await expectNothingLater(page, reads, () => gotoIssue(page, presetPath(seed.key, "spec")));
    const specIssueReads = issueReads(reads);
    expect(specIssueReads, "Spec reads the issue once").toHaveLength(1);
    const control = await page.context().newPage();
    await control.setViewportSize(viewportAt(DESKTOP_WIDTH));
    const shell = await watchLoad(control);
    await expectNothingLater(control, shell, () =>
      gotoIssue(control, presetPath(seed.key, "spec"))
    );
    const shellPolls = shellPollsOf(shell);

    const dashboard = presetToggle(page, "dashboard");
    await expect(dashboard, "Spec's view row draws no Dashboard control").toHaveCount(1);
    reads.reset();
    shell.reset();
    await dashboard.click();
    await expectDashboard(page, "the Dashboard control on Spec");
    await expectNothingLater(page, reads, () =>
      expect(itemsOf(waitingOf(issuePage(page)))).toHaveCount(5)
    );
    expect(issueReads(reads), "Dashboard reuses the issue read from Spec").toEqual([]);
    expect(
      reads.requests
        .filter((sent) => sent.method === "GET")
        .map((sent) => new URL(sent.path, "http://dashboard"))
        .filter(
          (sent) =>
            sent.pathname === `/api/v1/issues/${seed.key}/comments` &&
            !sent.searchParams.has("artifact")
        )
        .map((sent) => `${sent.pathname}${sent.search}`),
      "the press on Dashboard read the issue's whole comments list"
    ).toEqual([]);
    expect(
      beyondShell(reads.requests, shellRoutesOf(shell), shellPolls)
        .filter((sent) => !namedByR8(seed, sent.method, new URL(sent.path, "http://dashboard")))
        .map((sent) => `${sent.method} ${sent.path}`),
      "the press on Dashboard sent reads R8 does not name"
    ).toEqual([]);
    await control.close();

    const cold = await page.context().newPage();
    await cold.setViewportSize(viewportAt(DESKTOP_WIDTH));
    const coldReads = await watchLoad(cold);
    await gotoIssue(cold, presetPath(seed.key, "dashboard"));
    await expectDashboard(cold, "a cold load of /dashboard");
    await expectNothingLater(cold, coldReads, () =>
      expect(itemsOf(waitingOf(issuePage(cold)))).toHaveCount(5)
    );
    expect(issueReads(coldReads), "cold Dashboard uses the same issue read as Spec").toEqual(
      specIssueReads
    );
    expect(
      coldReads.total(),
      `a cold load of /dashboard sent more than ${COLD_LOAD_AT_MOST} requests under /api/: ${JSON.stringify(coldReads.byRoute())}`
    ).toBeLessThanOrEqual(COLD_LOAD_AT_MOST);
    await cold.close();
  });
});

type TextMark = "author" | "both" | "chrome" | "none";

interface MarkedText {
  readonly mark: TextMark;
  readonly text: string;
}

const TEXT_MARKS: readonly TextMark[] = ["author", "both", "chrome", "none"];

const ITEM_PARTS: Readonly<Record<ItemKind, string>> = {
  approval: "[data-ask-body]",
  decision: "[data-decision-card]",
  question: "[data-ask-body]",
  stale: "[data-approval-artifact]",
  thread: "[data-thread-entry]",
};

function dashboardTexts(page: Page): Promise<MarkedText[]> {
  const region = issuePage(page).locator("[data-dashboard]");
  return region.evaluate(
    (root, attributes) => {
      const markOf = (element: Element): TextMark => {
        for (let at: Element | null = element; at !== null && at !== root; at = at.parentElement) {
          const chrome = at.hasAttribute(attributes.chrome);
          const author = at.hasAttribute(attributes.author);
          if (chrome && author) return "both";
          if (chrome) return "chrome";
          if (author) return "author";
        }
        return "none";
      };
      const found: MarkedText[] = [];
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        const text = (node.textContent ?? "").replace(/\s+/g, " ").trim();
        const parent = node.parentElement;
        if (text === "" || parent === null || parent.getClientRects().length === 0) continue;
        found.push({ mark: markOf(parent), text });
      }
      return found;
    },
    { author: AUTHOR_TEXT_ATTRIBUTE, chrome: PAGE_CHROME_ATTRIBUTE }
  );
}

function chromeTexts(page: Page): Promise<string[]> {
  const region = issuePage(page).locator("[data-dashboard]");
  return region.evaluate(
    (root, attributes) =>
      [...root.querySelectorAll(`[${attributes.chrome}]`)].map((element) => {
        const copy = element.cloneNode(true) as Element;
        for (const authored of copy.querySelectorAll(`[${attributes.author}]`)) authored.remove();
        return (copy.textContent ?? "").replace(/\s+/g, " ").trim();
      }),
    { author: AUTHOR_TEXT_ATTRIBUTE, chrome: PAGE_CHROME_ATTRIBUTE }
  );
}

function marksOf(
  drawn: readonly MarkedText[],
  texts: readonly string[]
): Record<string, TextMark[]> {
  return Object.fromEntries(
    texts.map((text): [string, TextMark[]] => [
      text,
      TEXT_MARKS.filter((mark) => drawn.some((one) => one.text === text && one.mark === mark)),
    ])
  );
}

function described(one: MarkedText): string {
  return `${one.mark}: ${one.text}`;
}

async function expectItemsDrawn(
  waiting: Locator,
  items: readonly WaitingItem[],
  where: string
): Promise<void> {
  await expect
    .poll(() => drawnItems(waiting), { message: `${where} are not the items drawn, in order` })
    .toEqual(items.map(testIdOf));
  for (const item of items) {
    await expect(
      itemOf(waiting, item).locator(ITEM_PARTS[item.kind]).first(),
      `${where} draws ${testIdOf(item)} with nothing in it`
    ).toBeVisible();
  }
}

async function expectMarked(
  page: Page,
  seed: DashboardSeed,
  where: string,
  texts: { readonly author: readonly string[]; readonly chrome: readonly string[] }
): Promise<void> {
  const wanted = [...texts.chrome, ...texts.author];
  const marked = Object.fromEntries([
    ...texts.chrome.map((text): [string, TextMark[]] => [text, ["chrome"]]),
    ...texts.author.map((text): [string, TextMark[]] => [text, ["author"]]),
  ]);
  await expect
    .poll(async () => marksOf(await dashboardTexts(page), wanted), {
      message: `${where} draws a label outside the page's mark, or a value outside an author's`,
    })
    .toEqual(marked);
  const drawn = await dashboardTexts(page);
  expect(
    drawn.filter((one) => one.mark === "none" || one.mark === "both").map(described),
    `${where} draws text that is neither the page's own words nor an author's`
  ).toEqual([]);
  expect(
    drawn.filter((one) => /^\d+$/.test(one.text) && one.mark !== "author").map(described),
    `${where} draws a number outside an author's mark`
  ).toEqual([]);
  const names = new Set(seed.names);
  expect(
    drawn.filter((one) => names.has(one.text) && one.mark !== "author").map(described),
    `${where} draws a name the seed wrote outside an author's mark`
  ).toEqual([]);
  expect(
    (await chromeTexts(page)).flatMap((text) => {
      const undeclared = wordsIn(text).filter((word) => !DECLARED_WORDS.includes(word));
      return undeclared.length === 0 ? [] : [`"${text}": ${undeclared.join(" ")}`];
    }),
    `${where} marks as the page's own words a text whose words the page's list does not declare`
  ).toEqual([]);
}

// SLOW(>=2s): the whole Dashboard seed, then at each width one load of the bare address and one
test("every text Dashboard draws carries one mark, the page's on its labels and an author's on its values", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seeded, async (page, seed) => {
    const waiting = waitingOf(issuePage(page));
    const roles = SEEDED_LEGION.roles.filter((role) => role.state !== "retired");
    const labels = [
      DASHBOARD_WORDS.parts.phase,
      DASHBOARD_WORDS.parts.waiting,
      DASHBOARD_WORDS.parts.progress,
      DASHBOARD_WORDS.parts.agents,
      ...Object.values(DASHBOARD_WORDS.tiles),
      PHASE_WORDS.steps.planning,
      ...roles.map((role) => ROLE_WORDS[role.state] ?? ""),
      DASHBOARD_WORDS.thread_link,
      PRESET_NAMES.verification,
      ASK_APPROVAL_WORDS.requested,
      ASK_LINE_WORDS.kind,
      ASK_FORM_WORDS.ask_back,
      DECISION_STATE_WORDS.waiting_review,
      DECISION_ACT_WORDS.keep,
    ];
    const values = [String(seed.items.length), READER, ...roles.map((role) => role.role)];
    const author = seed.decisions.author;
    const authorWord = author === DECISION_LINE_WORDS.author_unknown;
    const authorLine = { author: authorWord ? [] : [author], chrome: authorWord ? [author] : [] };
    for (const width of [DESKTOP_WIDTH, PHONE_WIDTH]) {
      const at = `at ${width} px`;
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${seed.key}`);
      await expectDashboard(page, `the bare address ${at}`);
      await expect(countOf(waiting)).toHaveText(String(seed.items.length));
      await expectItemsDrawn(waiting, seed.items.slice(0, 5), `the first five ${at}`);
      await expect(nextFive(waiting)).toBeVisible();
      await expectMarked(page, seed, `the first five ${at}`, {
        author: [...values, String(seed.items.length - 5), ...authorLine.author],
        chrome: [...labels, DASHBOARD_WORDS.next_five, ...authorLine.chrome],
      });

      await nextFive(waiting).click();
      await expectItemsDrawn(waiting, seed.items, `every item ${at}`);
      await expectMarked(page, seed, `every item ${at}`, {
        author: [...values, seed.asks.byOption.option, ...authorLine.author],
        chrome: [
          ...labels,
          ASK_FORM_WORDS.answer,
          ASK_LINE_WORDS.urgency.high,
          ...authorLine.chrome,
        ],
      });
    }
  });
});

function offPalette(region: Locator): Promise<{ items: string[]; off: string[] }> {
  return region.evaluate((root, tokens) => {
    const probe = document.createElement("i");
    root.append(probe);
    const palette = new Set(
      tokens.map((token) => {
        probe.style.color = `var(--color-${token})`;
        return getComputedStyle(probe).color;
      })
    );
    probe.remove();
    const items = [...root.querySelectorAll('[data-testid^="dashboard-item-"]')];
    const off: string[] = [];
    for (const element of [root, ...root.querySelectorAll("*")]) {
      if (element.getClientRects().length === 0) continue;
      const style = getComputedStyle(element);
      const words = (element.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 40);
      const item = element.closest('[data-testid^="dashboard-item-"]');
      const colours = {
        text: style.color,
        ground: style.backgroundColor,
        "top border": style.borderTopColor,
        "right border": style.borderRightColor,
        "bottom border": style.borderBottomColor,
        "left border": style.borderLeftColor,
      };
      for (const [what, value] of Object.entries(colours)) {
        if (palette.has(value) || /^rgba\(\d+, \d+, \d+, 0\)$|\/ 0\)$/.test(value)) continue;
        off.push(
          `${item?.getAttribute("data-testid") ?? "outside an item"} <${element.localName}> "${words}": ${what} ${value}`
        );
      }
    }
    return { items: items.map((item) => item.getAttribute("data-testid") ?? ""), off };
  }, Object.keys(PAGE_COLORS));
}

async function expectPageColours(
  region: Locator,
  where: string,
  items: readonly string[] = []
): Promise<void> {
  for (const colorScheme of ["light", "dark"] as const) {
    await region.page().emulateMedia({ colorScheme });
    await expect
      .poll(() => offPalette(region), {
        message: `in ${colorScheme} ${where} draws a colour off the page's palette`,
      })
      .toEqual({ items, off: [] });
  }
}

// SLOW(>=2s): the whole Dashboard seed, then one load of the bare address, one press of the
test("Dashboard draws only the page's colours, in light and in dark", async ({ browser }) => {
  await phase(browser, seeded, async (page, seed) => {
    await page.emulateMedia({ colorScheme: "light" });
    await gotoIssue(page, `/issues/${seed.key}`);
    await expectDashboard(page, "the bare address");
    const dashboard = issuePage(page).locator("[data-dashboard]");
    const waiting = waitingOf(issuePage(page));
    const items = seed.items.map(testIdOf);
    await expectItemsDrawn(waiting, seed.items.slice(0, 5), "the first five");
    await expect(nextFive(waiting)).toBeVisible();
    await expectPageColours(dashboard, "Dashboard with items left", items.slice(0, 5));
    await drawEveryItem(waiting, seed);
    await expectItemsDrawn(waiting, seed.items, "every item");

    const card = itemOf(waiting, { id: seed.decisions.first.node, kind: "decision" }).locator(
      "[data-decision-card]"
    );
    const ask = itemOf(waiting, { id: seed.asks.byOption.id, kind: "question" }).locator(
      "[data-ask-body]"
    );
    for (const drawn of [
      card.getByRole("heading", { exact: true, level: 3, name: seed.decisions.first.heading }),
      card.locator("[data-decision-statements]").getByRole("link").first(),
      card.getByRole("button", { exact: true, name: DECISION_ACT_WORDS.keep }),
      card.getByRole("button", { exact: true, name: DECISION_ACT_WORDS.change }),
      card.getByText(DECISION_STATE_WORDS.waiting_review, { exact: true }),
      card.getByText(seed.decisions.author, { exact: true }),
      card.getByText("·", { exact: true }).first(),
      card.locator("time").first(),
      ...ASK_TODAY.options.flatMap(({ description, label }) => [
        ask.getByRole("radio", { exact: true, name: `${label} ${description}` }),
        ask.getByText(description, { exact: true }).first(),
      ]),
      ask.locator("[data-ask-action]"),
      ask.getByRole("button", { exact: true, name: "More actions" }),
    ]) {
      await expect(drawn).toBeVisible();
    }

    await expectPageColours(dashboard, "Dashboard", items);
  });
});

async function seedLongLists(): Promise<string> {
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({
    project: "CORE",
    spec: "The words the threads are about.",
    title: "Lists longer than one page",
  });
  await createIssueArtifact(key, {
    content: ":::plan_task{#t1}\nDraw the bars\n:::\n",
    name: "plan.md",
  });
  for (let index = 0; index <= 20; index += 1) {
    const child = await createIssue({ parent: key, project: "CORE", title: `Part ${index}` });
    await patchIssue(child.key, { status: "done" });
    await createComment(key, {
      anchor: { artifact: "spec", quote: "words" },
      body: `Thread ${index}`,
    });
  }
  return key;
}

async function seedEveryLongList(): Promise<string> {
  const key = await seedLongLists();
  for (let index = 1; index <= 6; index += 1) {
    await createAsk(key, { question: `Question ${index}?` }, asSession());
  }
  return key;
}

// SLOW(>=2s): 21 children and 21 threads seeded, then one load of each of three views.
test("the buttons that show more rows, New thread, Close in Details and the switch of the Plan view draw only the page's colours, in light and in dark", async ({
  browser,
}) => {
  await phase(browser, seedLongLists, async (page, key) => {
    const view = issuePage(page);
    const showMore = view.getByRole("button", { name: /^Show the next 20 · 1 left$/ });
    await gotoIssue(page, presetPath(key, "dashboard"));
    await view.getByRole("button", { name: new RegExp(`^${TILES.children}`) }).click();
    await expectPageColours(showMore, "the button for more entries of a tile");
    await openDetails(page);
    await expectPageColours(detailsClose(page), "Close in Details");

    await gotoIssue(page, threadsPath(key));
    await expectPageColours(showMore, "the button for more threads");
    const newThread = view.getByRole("button", { exact: true, name: THREADS_WORDS.new_thread });
    await expectPageColours(newThread, "New thread");

    await gotoIssue(page, presetPath(key, "plan"));
    for (const pressed of ["chart", "steps"] as const) {
      await planView(page, pressed).click();
      await expect(planView(page, pressed)).toHaveAttribute("aria-pressed", "true");
      for (const button of ["chart", "steps"] as const) {
        await expectPageColours(planView(page, button), `${button} of Plan with ${pressed} on`);
      }
    }
  });
});

async function seedQuestions(
  count: number
): Promise<{ readonly key: string; readonly oldest: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({ project: "CORE", title: "More questions than one page" });
  const { id: oldest } = await createAsk(key, { question: "Question 1?" }, asSession());
  for (let index = 2; index <= count; index += 1) {
    await createAsk(key, { question: `Question ${index}?` }, asSession());
  }
  return { key, oldest };
}

async function expectLastRowsHandTheFocusOn(
  page: Page,
  more: Locator,
  rows: Locator,
  by: "key" | "pointer"
) {
  const firstNew = rows.nth(await rows.count());
  if (by === "pointer") await more.click();
  else await holdEnter(page, more);
  await expect(more, `${by}: the last rows take their button away`).toHaveCount(0);
  await afterPress(page);
  await expect(firstNew).toBeVisible();
  const read = await firstNew.evaluate((row) => {
    const box = row.getBoundingClientRect();
    const drawnAt = (y: number) =>
      row.contains(document.elementFromPoint(box.x + box.width / 2, y));
    return {
      focused: row.contains(document.activeElement),
      uncovered: [box.top + 2, box.bottom - 2].map(drawnAt),
    };
  });
  expect(read, `${by}: the first new row has the focus and nothing covers it`).toEqual({
    focused: true,
    uncovered: [true, true],
  });
}

// SLOW(>=2s): 11 questions seeded, then one load of Dashboard.
test("Show the next five pressed by key keeps the focus while items are left, and gives it to the first new item once none is", async ({
  browser,
}) => {
  await phase(
    browser,
    () => seedQuestions(11),
    async (page, { key }) => {
      await gotoIssue(page, presetPath(key, "dashboard"));
      const waiting = waitingOf(issuePage(page));
      const more = nextFive(waiting);
      await more.press("Enter");
      await expect(itemsOf(waiting)).toHaveCount(10);
      await afterPress(page);
      await expect(more, "one item is left, so the button keeps the focus").toBeFocused();
      await expectLastRowsHandTheFocusOn(page, more, itemsOf(waiting), "key");
      await expect(itemsOf(waiting)).toHaveCount(11);
      await expect(
        itemsOf(waiting).last(),
        "the item itself has the focus, not a control in it"
      ).toBeFocused();
    }
  );
});

// SLOW(>=2s): 6 questions seeded, one load of Dashboard, then a live answer from another person.
test("when another person answers the last question left, the page of a reader who scrolled away from Show the next five stays where it is", async ({
  browser,
}) => {
  await phase(
    browser,
    () => seedQuestions(6),
    async (page, { key, oldest }) => {
      await page.setViewportSize({ height: 500, width: 1280 });
      await gotoIssue(page, presetPath(key, "dashboard"));
      const waiting = waitingOf(issuePage(page));
      const more = nextFive(waiting);
      await expect(itemsOf(waiting)).toHaveCount(5);
      await expect(itemOf(waiting, { id: oldest, kind: "question" })).toHaveCount(0);
      await more.focus();
      await expect(more).toBeInViewport();
      const top = () => page.evaluate(() => window.scrollY);
      expect(await top(), "the button stands below the first window").toBeGreaterThan(0);
      await page.mouse.move(640, 250);
      await page.mouse.wheel(0, -5000);
      await expect.poll(top).toBe(0);
      await expect(more, "the reader scrolled away from the button").not.toBeInViewport();
      await afterPress(page);
      await answerAsk(
        oldest,
        { expected_edited_at: null, selected: [], text: "Yes." },
        { login: "bob" }
      );
      await expect(more, "no item is left").toHaveCount(0);
      await afterPress(page);
      await expect(itemsOf(waiting)).toHaveCount(5);
      await expect(itemsOf(waiting).last(), "the last item has the focus").toBeFocused();
      expect(await top(), "the page moved under the reader").toBe(0);
    }
  );
});

// SLOW(>=2s): 6 questions and 14 children seeded, one load of Dashboard, then a live answer from another person.
test("when another person answers the last question left, the page of a reader who left Show the next five behind the title stays where it is", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      const seed = await seedQuestions(6);
      for (let index = 1; index <= 14; index += 1) {
        const child = await createIssue({
          parent: seed.key,
          project: "CORE",
          title: `Part ${index}`,
        });
        await patchIssue(child.key, { status: "done" });
      }
      return seed;
    },
    async (page, { key, oldest }) => {
      await page.setViewportSize({ height: 500, width: 1280 });
      await gotoIssue(page, presetPath(key, "dashboard"));
      const view = issuePage(page);
      const waiting = waitingOf(view);
      const more = nextFive(waiting);
      await expect(itemsOf(waiting)).toHaveCount(5);
      await view.getByRole("button", { name: new RegExp(`^${TILES.children}`) }).click();
      const read = view.getByRole("link", { name: /Part 7$/ });
      await expect(read).toBeVisible();
      await more.focus();
      const edge = async (part: Locator, side: "bottom" | "top") =>
        part.evaluate((element, at) => element.getBoundingClientRect()[at], side);
      const underTitle = async () =>
        (await edge(more, "bottom")) - ((await identityBlockBottom(page)) ?? Number.NaN);
      await page.mouse.move(640, 250);
      await page.mouse.wheel(0, Math.ceil(await underTitle()) + 4);
      await expect.poll(underTitle, "the title hides the button").toBeLessThanOrEqual(0);
      await afterPress(page);
      await expect(more, "the button stands in the window, behind the title").toBeInViewport();
      const before = await edge(read, "top");
      await answerAsk(
        oldest,
        { expected_edited_at: null, selected: [], text: "Yes." },
        { login: "bob" }
      );
      await expect(more, "no item is left").toHaveCount(0);
      await afterPress(page);
      await expect(itemsOf(waiting).last(), "the last item has the focus").toBeFocused();
      const moved = Math.abs((await edge(read, "top")) - before);
      expect(moved, "pixels that the page moved under the reader").toBeLessThan(2);
    }
  );
});

// SLOW(>=2s): 21 children and 21 threads seeded, then two loads of Dashboard and two of Threads.
test("Show the next 20 of a tile and of Threads gives the focus to the first new row, by key and by pointer", async ({
  browser,
}) => {
  await phase(browser, seedLongLists, async (page, key) => {
    const view = issuePage(page);
    for (const by of ["key", "pointer"] as const) {
      await gotoIssue(page, presetPath(key, "dashboard"));
      await view.getByRole("button", { name: new RegExp(`^${TILES.children}`) }).click();
      const entries = view.getByRole("list", { name: TILES.children }).getByRole("listitem");
      await expect(entries).toHaveCount(20);
      const more = view.getByRole("button", { name: SHOW_NEXT_NAME });
      await expectLastRowsHandTheFocusOn(page, more, entries, by);
      await expect(entries).toHaveCount(21);

      await gotoIssue(page, threadsPath(key));
      await expect(threadRows(page)).toHaveCount(20);
      await expectLastRowsHandTheFocusOn(page, showNextControl(page), threadRows(page), by);
      await expect(threadRows(page)).toHaveCount(21);
    }
  });
});

// SLOW(>=2s): 21 children and 21 threads seeded, one load of Dashboard, then a live change of a child.
test("when the last entry of a long tile goes away, the tile's own button has the focus and is in the window", async ({
  browser,
}) => {
  await phase(browser, seedLongLists, async (page, key) => {
    await page.setViewportSize({ height: 500, width: 1280 });
    const view = issuePage(page);
    await gotoIssue(page, presetPath(key, "dashboard"));
    const toggle = view.getByRole("button", { name: new RegExp(`^${TILES.children}`) });
    await toggle.click();
    const more = view.getByRole("button", { name: SHOW_NEXT_NAME });
    await more.focus();
    await expect(toggle, "the tile's button stands above the window").not.toBeInViewport();
    const entries = view.getByRole("list", { name: TILES.children }).getByRole("listitem");
    await expect(entries).toHaveCount(20);
    const drawn = await entries.allTextContents();
    const { children } = await getIssue(key);
    const undrawn = (children ?? []).filter(
      (child) => !drawn.some((entry) => entry.startsWith(`${child.key} `))
    );
    expect(undrawn, "one child is not drawn in the tile").toHaveLength(1);
    for (const child of undrawn) await patchIssue(child.key, { status: "todo" });
    await expect(more, "no entry is left").toHaveCount(0);
    await afterPress(page);
    await expect(toggle, "the tile's button has the focus").toBeFocused();
    await expect(toggle, "the tile's button is whole in the window").toBeInViewport({ ratio: 1 });
  });
});

async function pressedArea(control: Locator) {
  await control.scrollIntoViewIfNeeded();
  return control.evaluate((element) => {
    const areaOf = (one: Element) => {
      const box = one.getBoundingClientRect();
      const before = getComputedStyle(one, "::before");
      const width = Number.parseFloat(before.width);
      const height = Number.parseFloat(before.height);
      if (before.position !== "absolute" || !(width > 0) || !(height > 0)) return box;
      const left = box.x + (box.width - width) / 2;
      return new DOMRect(left, box.y + (box.height - height) / 2, width, height);
    };
    const own = areaOf(element);
    const line = element.parentElement?.getBoundingClientRect() ?? own;
    const others = [...document.querySelectorAll("a[href], button")].filter(
      (other) => other !== element && other.checkVisibility()
    );
    const over = others.filter((other) => {
      const near = areaOf(other);
      const across = Math.min(own.right, near.right) - Math.max(own.left, near.left);
      const down = Math.min(own.bottom, near.bottom) - Math.max(own.top, near.top);
      return across > 0.5 && down > 0.5 && getComputedStyle(other).position !== "fixed";
    });
    return {
      high: Math.round(own.height),
      others: others.length,
      over: over.map((other) => other.textContent?.trim() ?? other.tagName),
      past: Math.max(0, Math.round(line.top - own.top), Math.round(own.bottom - line.bottom)),
    };
  });
}

// SLOW(>=2s): 21 children, 21 threads and 6 questions seeded, then one load of each of two views.
test("on a wide touch screen the press areas of the buttons that show more rows and of New thread stay in their own lines and cover no neighbour", async ({
  browser,
}) => {
  const key = await seedEveryLongList();
  const alice = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 1280 },
  });
  await withIssuePage(alice, "alice");
  try {
    const page = await alice.newPage();
    const view = issuePage(page);
    await gotoIssue(page, presetPath(key, "dashboard"));
    expect(
      await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches),
      "the window has a coarse pointer, so the press areas stand"
    ).toBe(true);
    const expectOwnArea = async (control: Locator, name: string) => {
      const read = await pressedArea(control);
      expect(read.others, `${name}: the page drew controls to read against`).toBeGreaterThan(1);
      expect(
        { over: read.over, past: read.past },
        `${name}: its press area covers a neighbour or leaves its line`
      ).toEqual({ over: [], past: 0 });
      expect(read.high, `${name}: its press area`).toBe(PRESS_SQUARE);
    };
    await expectOwnArea(nextFive(waitingOf(view)), "Show the next five");
    await view.getByRole("button", { name: new RegExp(`^${TILES.children}`) }).click();
    await expectOwnArea(
      view.getByRole("button", { name: SHOW_NEXT_NAME }),
      "Show the next 20 of a tile"
    );

    await gotoIssue(page, threadsPath(key));
    await expectOwnArea(showNextControl(page), "Show the next 20 in Threads");
    const newThread = view.getByRole("button", { exact: true, name: THREADS_WORDS.new_thread });
    await expectOwnArea(newThread, "New thread");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): 21 children, 21 threads and 6 questions seeded, then three loads of Dashboard and four of Threads.
test("on a narrow phone the buttons that show more rows and New thread break their words and stay inside their places, also in a font of 32 px", async ({
  browser,
}) => {
  await phase(browser, seedEveryLongList, async (page, key) => {
    const view = issuePage(page);
    const pastPlace = async (control: Locator, place: Locator) =>
      place.evaluate(
        (around, button) => {
          if (!(button instanceof Element)) throw new Error("the button is not on the page");
          const inner =
            around.getBoundingClientRect().right -
            Number.parseFloat(getComputedStyle(around).paddingRight);
          const box = button.getBoundingClientRect();
          const drawn = document.createRange();
          drawn.selectNodeContents(button);
          const words = drawn.getBoundingClientRect();
          const past = [box.right - inner, words.right - box.right, box.left - words.left];
          return Math.max(0, Math.round(Math.max(...past)));
        },
        await control.elementHandle()
      );
    const open = async (path: string, width: number, font: number) => {
      await page.setViewportSize({ height: 800, width });
      await gotoIssue(page, path);
      await page.addStyleTag({ content: `html { font-size: ${font}px; }` });
    };
    const readDashboard = async (width: number, font: number) => {
      await open(presetPath(key, "dashboard"), width, font);
      const waiting = waitingOf(view);
      const tile = view.getByRole("button", { name: new RegExp(`^${TILES.children}`) });
      await tile.click();
      return {
        tile: await pastPlace(
          view.getByRole("button", { name: SHOW_NEXT_NAME }),
          tile.locator("..")
        ),
        waiting: await pastPlace(nextFive(waiting), waiting),
      };
    };
    const readThreads = async (width: number, font: number) => {
      await open(threadsPath(key), width, font);
      const more = showNextControl(page);
      const list = more.locator("xpath=ancestor::*[@data-thread-list]");
      const newThread = view.getByRole("button", { exact: true, name: THREADS_WORDS.new_thread });
      return { newThread: await pastPlace(newThread, list), threads: await pastPlace(more, list) };
    };
    const outAt = (width: number, font: number) =>
      `px a button is past its place, or its words past it, at ${width} px in a font of ${font} px`;
    for (const [width, font] of [
      [360, 16],
      [360, 32],
      [280, 32],
    ] as const) {
      expect(await readDashboard(width, font), outAt(width, font)).toEqual({ tile: 0, waiting: 0 });
      expect(await readThreads(width, font), outAt(width, font)).toEqual({
        newThread: 0,
        threads: 0,
      });
    }
    expect(await readThreads(240, 32), outAt(240, 32)).toEqual({ newThread: 0, threads: 0 });
  });
});

// SLOW(>=2s): an issue with every kind of waiting item seeded, then one load of Dashboard.
test("Cancel of a decision's Change pressed by key gives the focus back to Change, and Discard my draft gives it to a control of its item", async ({
  browser,
}) => {
  await phase(
    browser,
    () => seedDashboard(),
    async (page, seed) => {
      await gotoIssue(page, presetPath(seed.key, "dashboard"));
      const waiting = waitingOf(issuePage(page));
      await drawEveryItem(waiting, seed);
      const decision = itemOf(waiting, { id: seed.decisions.second.node, kind: "decision" });
      const change = decision.getByRole("button", { exact: true, name: DECISION_ACT_WORDS.change });
      const cancel = decision.getByRole("button", { exact: true, name: DECISION_ACT_WORDS.cancel });
      for (const words of ["", "Half a change"]) {
        await change.press("Enter");
        if (words !== "") await decision.getByRole("textbox").fill(words);
        await holdEnter(page, cancel);
        await expect(cancel, "Cancel closes the change").toHaveCount(0);
        await afterPress(page);
        await expect(change, `Change has the focus again, with "${words}" typed`).toBeFocused();
      }

      const thread = itemOf(waiting, { id: seed.threads.comment, kind: "thread" });
      await thread.getByRole("textbox", { name: "Reply" }).fill("Half a reply");
      await deleteComment(seed.threads.comment, { login: "alice" });
      const discard = thread.getByRole("button", { exact: true, name: "Discard my draft" });
      await holdEnter(page, discard);
      await expect(discard, "the kept reply goes with its button").toHaveCount(0);
      await afterPress(page);
      await expect(
        thread.locator(":focus"),
        "a control of the thread's item has the focus once the kept reply is gone"
      ).toHaveCount(1);
    }
  );
});

// SLOW(>=2s): six handoffs written, one load of Dashboard read until nothing has been in flight
test("pressing a counted phase opens its newest handoff in Details @phone", async ({ browser }) => {
  await phase(browser, seededRounds, async (page, { key, rounds }) => {
    const width = test.info().project.name === "iphone" ? PHONE_WIDTH : DESKTOP_WIDTH;
    const at = `at ${width} px`;
    await page.setViewportSize(viewportAt(width));
    const reads = await watchLoad(page);
    await gotoIssue(page, presetPath(key, "dashboard"));
    const view = issuePage(page).locator("[data-dashboard]");
    const track = await trackBeforePress(view, reads, key, rounds);

    const implementing = newestOf(rounds, "Implementing");
    await phaseLink(track, "Implementing").click();
    await expect(
      page,
      `pressing Implementing ${at} did not open its newest handoff's address`
    ).toHaveURL(
      new RegExp(`${literal(buildIssuePath({ handoffId: implementing, key, kind: "handoff" }))}$`)
    );
    await expectHandoffLanded(
      page,
      `handoff:${implementing}`,
      implementing,
      `pressing Implementing ${at}`
    );
    for (const id of olderOf(rounds, "Implementing")) {
      const entry = historyPanel(page).locator(`[data-history-entry="handoff:${id}"]`);
      await expect(entry, `Details draws no entry of the older ${id} ${at}`).toHaveCount(1);
      await expect(entry, `pressing Implementing ${at} marked the older ${id}`).not.toHaveAttribute(
        "aria-current"
      );
    }
  });
});

// SLOW(>=2s): six handoffs written, one load of Dashboard read until nothing has been in flight
test("with the setting off, a press from ?issue_page=new keeps the new page", async ({
  browser,
}) => {
  const { key, rounds } = await seededRounds();
  const context = await asUser(browser, READER);
  try {
    const page = await context.newPage();
    await page.setViewportSize(viewportAt(DESKTOP_WIDTH));
    const reads = await watchLoad(page);
    await gotoIssue(page, `${presetPath(key, "dashboard")}?issue_page=new`);
    const view = issuePage(page).locator("[data-dashboard]");
    const track = await trackBeforePress(view, reads, key, rounds, "?issue_page=new");

    const implementing = newestOf(rounds, "Implementing");
    const address = buildIssuePath({ handoffId: implementing, key, kind: "handoff" });
    await phaseLink(track, "Implementing").click();
    await expect(page, "the press from ?issue_page=new does not keep ?issue_page=new").toHaveURL(
      new RegExp(`${literal(`${address}?issue_page=new`)}$`)
    );
    await expectHandoffLanded(
      page,
      `handoff:${implementing}`,
      implementing,
      "the press from ?issue_page=new"
    );
    await expect(
      page.locator("#issue-dashboard-panel"),
      "the press from ?issue_page=new opened today's Dashboard"
    ).toHaveCount(0);
    await expect(
      page.getByRole("tablist", { name: "Issue detail" }),
      "the press from ?issue_page=new opened today's page"
    ).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): six handoffs written, a sign-in, and one load of Dashboard.
test("a phase link takes the application's control floor and no floor of its own @phone", async ({
  browser,
}, testInfo) => {
  const { key } = await seededRounds();
  const touch = testInfo.project.name === "iphone";
  const viewport = touch ? viewportAt(PHONE_WIDTH) : { height: 800, width: 1024 };
  const at = `at ${viewport.width} px`;
  const context = await asUser(browser, READER, { hasTouch: touch });
  try {
    await withIssuePage(context, READER);
    const page = await context.newPage();
    await page.setViewportSize(viewport);
    await gotoIssue(page, presetPath(key, "dashboard"));
    const track = await roundsTrack(issuePage(page).locator("[data-dashboard]"));
    await expectLinkedSteps(track);

    for (const width of touch ? [PHONE_WIDTH, 820, 1024] : [viewport.width]) {
      await page.setViewportSize({ ...viewport, width });
      const steps = await track.getByRole("listitem").evaluateAll((items) =>
        items.map((item) => {
          const label = item.querySelector("[data-chip]");
          if (label === null) throw new Error(`no label in ${item.textContent}`);
          const box = item.getBoundingClientRect();
          const face = label.getBoundingClientRect();
          const offCentre = Math.abs(face.top + face.height / 2 - (box.top + box.height / 2));
          return [item.textContent, face.height, offCentre < 1 ? "centred" : offCentre];
        })
      );
      expect(steps, `the labels of the phase track at ${width} px`).toEqual(
        STEP_ROWS.map((words) => [expect.stringMatching(words), 24, "centred"])
      );
    }
    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme });
      await expectReadable(track, `in the phase track in ${colorScheme}`);
    }
    await page.emulateMedia({ colorScheme: null });
    await page.setViewportSize(viewport);

    const bare = await phaseLink(track, "Planning").evaluate((link) => {
      const item = link.closest("li");
      if (item === null) throw new Error("Planning's link stands in no list item");
      const probe = document.createElement("a");
      probe.href = "#";
      item.append(probe);
      const style = getComputedStyle(probe);
      const floor = { minHeight: style.minHeight, minWidth: style.minWidth };
      probe.remove();
      return floor;
    });
    for (const step of LINKED_STEPS) {
      const read = await phaseLink(track, step).evaluate((link) => {
        const box = link.getBoundingClientRect();
        const range = document.createRange();
        range.selectNodeContents(link);
        const words = range.getBoundingClientRect();
        const style = getComputedStyle(link);
        return {
          height: box.height,
          minHeight: style.minHeight,
          minWidth: style.minWidth,
          offCentre: Math.abs(words.top + words.height / 2 - (box.top + box.height / 2)),
          width: box.width,
        };
      });
      if (touch) {
        expect(
          read.height,
          `${step}'s link is under 44 px tall with touch ${at}`
        ).toBeGreaterThanOrEqual(44);
        expect(
          read.width,
          `${step}'s link is under 44 px wide with touch ${at}`
        ).toBeGreaterThanOrEqual(44);
        expect(
          { minHeight: read.minHeight, minWidth: read.minWidth },
          `${step}'s link takes a floor other than a bare link's with touch ${at}`
        ).toEqual(bare);
      } else {
        expect(read.minHeight, `${step}'s link has a 44 px floor with a mouse ${at}`).not.toBe(
          "44px"
        );
        expect(read.minWidth, `${step}'s link has a 44 px floor with a mouse ${at}`).not.toBe(
          "44px"
        );
        expect(read.height, `${step}'s link is 44 px tall or more with a mouse ${at}`).toBeLessThan(
          44
        );
      }
      expect(
        read.offCentre,
        `${step}'s words stand off the vertical centre of its link's box ${at}`
      ).toBeLessThanOrEqual(1);
    }
  } finally {
    await context.close();
  }
});
