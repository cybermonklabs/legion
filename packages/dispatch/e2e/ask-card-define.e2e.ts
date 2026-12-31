/** @stack real A definition is the server's model call through the stand-in, its side question goes through
 *  the fake Envoy, and the asking agent's answer, the reader's definitions and the words she
 *  asked about are the server's to keep and to keep from everyone else. */

import { writeFile } from "node:fs/promises";

import type { Definition } from "../web/src/api/types";
import { agentRow, openAgents, setLiveSessions, setSessionState } from "./agents";
import {
  createAgentMessage,
  createProjectDocument,
  editArtifact,
  getArtifactText,
  getEventLog,
  getIssueEvents,
  getReaderWords,
  listAgentMessages,
  listMyDefinitions,
  replyToMessageDelivery,
} from "./api";
import {
  askNow,
  asTester,
  badgeOf,
  callsOf,
  DEFINE_PROMPT,
  DEFINING_PARAGRAPH,
  defineRule,
  definingBlockLink,
  editsOf,
  framesTo,
  type Hand,
  keptRewrite,
  openSurface,
  PROJECT,
  QUESTION,
  REF_LINE,
  REWRITE_DEFINE_MODEL,
  rewriteRule,
  type Seeded,
  SURFACES,
  type Surface,
  seedProject,
  seedSurface,
  selectJoinedWords,
  selectWords,
  TESTER,
  tapWords,
  tester,
} from "./ask-card";
import { setDefaultFont } from "./default-font";
import { connectedDot, documentEditor, selectTextIn } from "./editor";
import { modelRequests, releaseModelCalls, setModelRules } from "./fake-model-helpers";
import { drawer } from "./inbox-drawer";
import { besideTouchTest, onHover, pressedOf44 } from "./mouse-beside-touch";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const WORDS = "flip audit";
const MEANING = "The check that compares each ledger row with its mirror before the ledger moves.";
const AGENT_MEANING = "I meant the nightly flip audit, the one the tester runs against the mirror.";
const NOTE = "Which mirror does the nightly run read?";
const SIDE_QUESTION = "They selected these words in it and asked what they mean";

function popover(page: Page): Locator {
  return page.locator("[data-define-popover]");
}

function stillDefining(page: Page): Locator {
  return popover(page).getByRole("status", { exact: true, name: `Defining “${WORDS}”…` });
}

async function define(page: Page, surface: Surface, hand: Hand): Promise<string> {
  const defined = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === "/api/v2/definitions"
  );
  if (surface === "decision block") {
    await selectTextIn(page, hand.question, WORDS);
    await page.keyboard.press("Control+Alt+y");
  } else {
    await hand.grab();
    await selectWords(hand.question, WORDS);
    await page.keyboard.press("d");
  }
  const response = await defined;
  expect(response.status()).toBe(201);
  const body: unknown = await response.json();
  expect(body).toMatchObject({ id: expect.any(String) });
  return typeof body === "object" && body !== null && "id" in body ? String(body.id) : "";
}

async function defineOn(page: Page, surface: Surface): Promise<void> {
  await seedProject();
  const seeded = await seedSurface(surface);
  await setLiveSessions([TESTER]);
  await createAgentMessage(TESTER.session_id, { body: NOTE, delivery: "btw" });
  const { block, link } = await definingBlockLink(seeded);
  await setModelRules([defineRule(WORDS, MEANING, [link])]);
  const eventsBefore = (await getEventLog()).at(-1)?.id ?? 0;
  const editsBefore = editsOf(await getIssueEvents(seeded.issueKey), seeded.askId).length;
  const hand = await openSurface(page, surface, seeded);
  const id = await define(page, surface, hand);

  await expect(popover(page)).toContainText(MEANING);
  await expect(popover(page).getByRole("link")).toHaveAttribute("href", new RegExp(block));
  if (surface === "decision block") {
    await expect(hand.question).toContainText(QUESTION);
  }

  const asked = await sideQuestions();
  expect(asked).toHaveLength(1);
  expect(asked[0]).toMatchObject({ actor: { kind: "system" }, id, mode: "btw" });
  expect(asked[0]?.body).toContain(WORDS);
  expect(asked[0]?.body).toContain(SIDE_QUESTION);
  const messages = JSON.stringify(await listAgentMessages(TESTER.session_id));
  expect(messages).toContain(NOTE);
  expect(messages).not.toContain(id);
  expect(messages).not.toContain(SIDE_QUESTION);

  const reread = await page.waitForResponse(
    (response) =>
      response.request().method() === "GET" &&
      new URL(response.url()).pathname === `/api/v2/definitions/${id}`
  );
  expect(
    await reread.json(),
    "the popover read the definition again while the side question waited"
  ).toMatchObject({ agent: { state: "waiting" } });
  await sql(
    `UPDATE definitions SET created_at = created_at - interval '5 seconds' WHERE id = ${sqlLiteral(id)}`
  );
  await replyToMessageDelivery(id, { attempt: 1, body: AGENT_MEANING }, tester);
  const agent = popover(page).locator('[data-define-agent="answered"]');
  await expect(agent).toContainText(AGENT_MEANING);

  await page.keyboard.press("Escape");
  await expect(popover(page)).toHaveCount(0);

  const ask = await askNow(seeded.askId);
  expect(ask.question).toContain(WORDS);
  expect(ask.rewrite).toBeUndefined();
  expect(await callsOf(DEFINE_PROMPT)).toBe(1);
  const appended = JSON.stringify(await getEventLog({ after: eventsBefore }));
  for (const text of [WORDS, MEANING, AGENT_MEANING]) expect(appended).not.toContain(text);
  const issueEvents = await getIssueEvents(seeded.issueKey);
  expect(editsOf(issueEvents, seeded.askId)).toHaveLength(editsBefore);
  const issueAppended = JSON.stringify(issueEvents.filter((event) => event.id > eventsBefore));
  for (const text of [WORDS, MEANING, AGENT_MEANING]) expect(issueAppended).not.toContain(text);

  await openAgents(page);
  const row = agentRow(page, TESTER.session_id);
  await row.locator("[data-agent-toggle]").click();
  await expect(row).toContainText(NOTE);
  await expect(row).not.toContainText(SIDE_QUESTION);
  await expect(row).not.toContainText(AGENT_MEANING);
}

async function sideQuestions() {
  return (await framesTo(TESTER.session_id)).filter((frame) => frame.actor.kind === "system");
}

for (const surface of SURFACES) {
  // SLOW(>=2s): a seed, a page, a definition, the popover's next read of it, the tester's answer,
  test(`Define on the ${surface} answers beside the words, and the asking agent's answer comes beside it`, async ({
    browser,
  }) => {
    const alice = await asUser(browser, "alice");
    try {
      await defineOn(await alice.newPage(), surface);
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): a seed, a page, the drawer and a definition.
test("Define of words in the Inbox drawer stands over the drawer, takes a press, and closes alone on Escape @webkit @firefox", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("inbox row");
  const { link } = await definingBlockLink(seeded);
  await setModelRules([defineRule(WORDS, MEANING, [link])]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openSurface(page, "inbox row", seeded);
    await define(page, "inbox row", hand);
    const cited = popover(page).getByRole("link");
    await expect(cited).toBeVisible();

    await popover(page).getByText(MEANING).click();
    await cited.click({ trial: true });
    await expect(popover(page)).toHaveCount(1);
    await expect(drawer(page)).toBeVisible();

    await page.keyboard.press("Escape");
    await expect(popover(page)).toHaveCount(0);
    await expect(drawer(page)).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(drawer(page)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the picture needs a real popover with only part of its meaning.
test("Define draws the model's draft before its citations", async ({ browser }, testInfo) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  const { link } = await definingBlockLink(seeded);
  const rule = defineRule(WORDS, MEANING, [link]);
  await setModelRules([{ ...rule, reply: { ...rule.reply, chunkMs: 450 } }]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openSurface(page, "reading pane", seeded);
    await define(page, "reading pane", hand);
    const panel = popover(page);
    const draft = panel.getByRole("status", { name: `Defining “${WORDS}”…` });
    const partial = draft.locator("[data-definition-meaning]");
    await expect(partial).toBeVisible();
    expect(await partial.textContent()).not.toBe(MEANING);
    await expect(panel.getByRole("link")).toHaveCount(0);
    const picture = testInfo.outputPath("define-meaning-as-it-is-written.png");
    await panel.screenshot({ path: picture });
    await testInfo.attach("define-meaning-as-it-is-written", {
      path: picture,
      contentType: "image/png",
    });
    await expect(panel.getByRole("link")).toHaveCount(1);
    await expect(panel.locator("[data-definition-meaning]")).toHaveText(MEANING);
  } finally {
    await alice.close();
  }
});

const ORIGINAL_WORDS = "run before the ledger moves";
const ORIGINAL_MEANING = "The order the agent asked about: the audit first, the ledger move after.";

// SLOW(>=2s): a seed, a rewrite, and a definition.
test("Define answers beside words of a rewritten question's original wording, which the badge shows in place", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  await setModelRules([
    rewriteRule(await keptRewrite(seeded.askId)),
    defineRule(ORIGINAL_WORDS, ORIGINAL_MEANING, []),
  ]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openSurface(page, "reading pane", seeded);
    await hand.grab();
    await page.keyboard.press("r");
    const badge = badgeOf(hand.frame);
    await expect(badge).toHaveText("Rewritten", { timeout: 20_000 });
    expect(QUESTION).toContain(ORIGINAL_WORDS);
    await expect(hand.question).not.toContainText(ORIGINAL_WORDS);

    await badge.click();
    await expect(badge).toHaveText("Original");
    await expect(hand.question).toContainText(ORIGINAL_WORDS);
    const defined = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === "/api/v2/definitions"
    );
    await hand.grab();
    await selectWords(hand.question, ORIGINAL_WORDS);
    await page.keyboard.press("d");
    const response = await defined;
    expect(response.status(), await response.text()).toBe(201);
    await expect(popover(page)).toContainText(ORIGINAL_MEANING);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two definitions, and an answer past the side question's wait.
test("an unresponsive asking session gets no side question, and an answer past the wait is not shown", async ({
  browser,
}) => {
  await seedProject();
  const seeded: Seeded = await seedSurface("reading pane");
  await setLiveSessions([TESTER]);
  const { link } = await definingBlockLink(seeded);
  const rule = defineRule(WORDS, MEANING, [link]);
  const meaningFirst = { ...rule.reply, pauseAfter: rule.reply.text?.indexOf(',"words"') };
  await setModelRules([{ ...rule, once: true, reply: meaningFirst }, rule]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openSurface(page, "reading pane", seeded);

    await setSessionState(TESTER.session_id, "unresponsive");
    await define(page, "reading pane", hand);
    await expect(popover(page)).toContainText(MEANING);
    await expect(stillDefining(page)).toHaveCount(1);
    expect(await releaseModelCalls()).toBe(1);
    await expect(stillDefining(page)).toHaveCount(0);
    await expect(popover(page).locator("[data-define-agent]")).toHaveCount(0);
    expect(await sideQuestions()).toHaveLength(0);
    await page.keyboard.press("Escape");
    await expect(popover(page)).toHaveCount(0);

    await setSessionState(TESTER.session_id, "live");
    const id = await define(page, "reading pane", hand);
    await expect(popover(page).locator('[data-define-agent="waiting"]')).toHaveCount(1);
    await sql(
      `UPDATE definitions SET created_at = created_at - interval '61 seconds' WHERE id = ${sqlLiteral(id)}`
    );
    const late = await replyToMessageDelivery(id, { attempt: 1, body: AGENT_MEANING }, tester).then(
      () => "accepted",
      (error: unknown) => String(error)
    );
    expect(late).toContain("409");
    expect(late).toContain("DEFINITION_ANSWER_LATE");
    await expect(popover(page).locator("[data-define-agent]")).toHaveCount(0, { timeout: 10_000 });
    await expect(popover(page)).not.toContainText(AGENT_MEANING);
  } finally {
    await alice.close();
  }
});

async function openReadView(page: Page, path: string, text: string): Promise<Locator> {
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(path);
  const view = page.getByTestId("version-view");
  await expect(view).toContainText(text);
  return view;
}

// SLOW(>=2s): three documents opened, four definitions made in them.
test("a spec's read and edit views and a project document's read view define words and change nothing", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("conversation");
  const document = await createProjectDocument(PROJECT, {
    content: "# Mirror runbook\n\nThe mirror replays the ledger after a cold start.\n",
    name: "Mirror runbook",
  });
  await setModelRules([defineRule(WORDS, MEANING, [])]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();

    const view = await openReadView(
      page,
      `/issues/${seeded.issueKey}/artifacts/spec?v=1`,
      DEFINING_PARAGRAPH
    );
    await selectWords(view.locator('[role="textbox"]'), WORDS);
    await page.keyboard.press("d");
    await expect(popover(page)).toContainText(MEANING);
    await page.keyboard.press("Escape");
    await expect(popover(page)).toHaveCount(0);
    await selectWords(view.locator('[role="textbox"]'), "ledger row");
    const bar = view.locator(".dispatch-action-bar");
    await expect(bar).toBeVisible();
    await bar.getByRole("button", { exact: true, name: "Define" }).click();
    await expect(popover(page)).toContainText(MEANING);
    await page.keyboard.press("Escape");

    await page.goto(`/issues/${seeded.issueKey}/spec`);
    await expect(documentEditor(page)).toContainText(DEFINING_PARAGRAPH);
    await expect(connectedDot(page)).toHaveText("connected");
    const before = await getArtifactText(seeded.artifactId);
    await selectTextIn(page, documentEditor(page), "ledger row");
    await page.keyboard.press("Control+Alt+y");
    await expect(popover(page)).toContainText(MEANING);
    await expect(documentEditor(page)).toContainText(DEFINING_PARAGRAPH);
    await page.keyboard.press("Escape");
    await expect(popover(page)).toHaveCount(0);

    const projectView = await openReadView(
      page,
      `/projects/${PROJECT}/documents/${document.artifact.slug}?version=1`,
      "The mirror replays the ledger"
    );
    await selectWords(projectView.locator('[role="textbox"]'), "cold start");
    await page.keyboard.press("d");
    await expect(popover(page)).toContainText(MEANING);
    await page.keyboard.press("Escape");

    const after = await getArtifactText(seeded.artifactId);
    expect(after.version).toBe(before.version);
    expect(after.markdown).toBe(before.markdown);
    expect((await getArtifactText(document.artifact.id)).version).toBe(1);
    expect(await callsOf(DEFINE_PROMPT)).toBe(4);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two definitions, then the reads of what they recorded for alice and for bob.
test("a definition is its reader's alone, and its words are her words", async ({ browser }) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  const document = await createProjectDocument(PROJECT, {
    content: "# Mirror runbook\n\nThe mirror replays the ledger after a cold start.\n",
    name: "Mirror runbook",
  });
  await setModelRules([defineRule(WORDS, MEANING, [])]);
  const alice = await asUser(browser, "alice");
  const ids: string[] = [];
  try {
    const page = await alice.newPage();
    const hand = await openSurface(page, "reading pane", seeded);
    ids.push(await define(page, "reading pane", hand));
    await expect(popover(page)).toContainText(MEANING);
    await page.keyboard.press("Escape");
    const view = await openReadView(
      page,
      `/projects/${PROJECT}/documents/${document.artifact.slug}?version=1`,
      "The mirror replays the ledger"
    );
    const defined = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === "/api/v2/definitions"
    );
    await selectWords(view.locator('[role="textbox"]'), "cold start");
    await page.keyboard.press("d");
    const body: unknown = await (await defined).json();
    expect(body).toMatchObject({ id: expect.any(String) });
    if (typeof body === "object" && body !== null && "id" in body) ids.push(String(body.id));
    await expect(popover(page)).toContainText(MEANING);
  } finally {
    await alice.close();
  }

  const mine = await listMyDefinitions({}, { login: "alice" });
  expect((mine.items ?? []).map((definition) => definition.id).sort()).toEqual([...ids].sort());
  expect(mine.total).toBe(ids.length);
  expect((await listMyDefinitions({}, { login: "bob" })).items ?? []).toHaveLength(0);

  const words = ((await getReaderWords("alice")).items ?? []).map((entry) => entry.word);
  expect(words).toEqual(expect.arrayContaining([WORDS, "cold start"]));
  const bobs = ((await getReaderWords("bob")).items ?? []).map((entry) => entry.word);
  expect(bobs).not.toContain(WORDS);
  expect(bobs).not.toContain("cold start");
  const refused = await getReaderWords("alice", {}, { login: "bob" }).then(
    () => "read",
    (error: unknown) => String(error)
  );
  expect(refused).toContain("403");
  expect(refused).toContain("READER_WORDS_FORBIDDEN");
});

function nextDefinition(page: Page) {
  return page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === "/api/v2/definitions"
  );
}

test.describe("blank Define replies", () => {
  test.describe.configure({ retries: 0 });

  // SLOW(>=2s): a real-stack seed, browser Define, and read of its saved failure.
  test("a blank model reply ends Define with its saved failure", async ({ browser }, testInfo) => {
    await seedProject();
    const seeded = await seedSurface("reading pane");
    await setLiveSessions([]);
    await setModelRules([defineRule("", "", [])]);
    const alice = await asUser(browser, "alice");
    const page = await alice.newPage();
    const evidence: Record<string, unknown> = { askId: seeded.askId, words: [WORDS] };
    try {
      const hand = await openSurface(page, "reading pane", seeded);
      await expect(hand.question).toContainText(WORDS);
      await hand.grab();
      await selectWords(hand.question, WORDS);
      expect(await page.evaluate(() => window.getSelection()?.toString())).toBe(WORDS);
      const defined = nextDefinition(page);
      const pressedAt = Date.now();
      await page.keyboard.press("d");
      const response = await defined;
      const posted = (await response.json()) as Definition;
      evidence.post = {
        body: posted,
        request: response.request().postDataJSON(),
        status: response.status(),
      };
      expect(response.status()).toBe(201);
      expect(posted.id).toEqual(expect.any(String));
      expect(posted.id).not.toBe("");

      let saved: Definition | undefined;
      await expect
        .poll(async () => {
          const read = await alice.request.get(`/api/v2/definitions/${posted.id}`);
          if (!read.ok()) return read.status();
          saved = (await read.json()) as Definition;
          return saved.state;
        })
        .toBe("failed");
      if (saved === undefined) throw new Error("the completed Define was not read");
      evidence.get = { body: saved, status: 200 };
      expect(response.request().postDataJSON()).toEqual({
        ask_id: seeded.askId,
        words: [WORDS],
      });
      expect(posted.words).toEqual([WORDS]);
      expect(posted.state).toBe("defining");
      expect(posted.calls).toEqual([]);
      const failure = saved.failure;
      if (failure === undefined || failure.trim() === "") {
        throw new Error("the saved Define has no failure text");
      }
      expect(saved.definitions).toEqual([]);
      expect(saved.calls).toEqual([
        expect.objectContaining({
          deployment: REWRITE_DEFINE_MODEL,
          fault: "malformed",
          purpose: "define",
          served: REWRITE_DEFINE_MODEL,
        }),
      ]);
      expect(saved.calls?.[0]).not.toHaveProperty("attempts");

      const panel = popover(page);
      await expect(panel).toBeVisible();
      await expect(panel).toHaveAccessibleName(`What “${WORDS}” means`);
      await expect(panel).toContainText("Dispatch could not define these words.");
      await expect(panel.getByText(failure, { exact: true })).toBeVisible();
      await expect(panel.getByRole("status")).toHaveCount(0);
      await expect(hand.question).toContainText(WORDS);
      const answerAfterMs = Date.now() - pressedAt;
      evidence.answerAfterMs = answerAfterMs;
      expect(answerAfterMs).toBeLessThanOrEqual(150_000);
      expect(await callsOf(DEFINE_PROMPT)).toBe(1);
      expect(await modelRequests()).toHaveLength(1);
    } finally {
      const evidencePath = testInfo.outputPath("blank-define-answers.json");
      const screenshotPath = testInfo.outputPath("blank-define-result.png");
      try {
        evidence.modelRequests = await modelRequests();
        await writeFile(evidencePath, `${JSON.stringify(evidence, null, 2)}\n`);
        await testInfo.attach("blank-define-answers", {
          contentType: "application/json",
          path: evidencePath,
        });
        await page.screenshot({ path: screenshotPath });
        await testInfo.attach("blank-define-result", {
          contentType: "image/png",
          path: screenshotPath,
        });
      } finally {
        await alice.close();
      }
    }
  });
});

function barActions(page: Page): Locator {
  return page.locator("[data-selection-bar] [data-selection-action]");
}

// SLOW(>=2s): a seed, a page, the quote selected and pressed, then the question's words defined.
test("an anchored ask's quote offers no Define and d over it sends no definition, while Quote reply takes it", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("margin");
  await setModelRules([defineRule(WORDS, MEANING, [])]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const posted: unknown[] = [];
    page.on("request", (request) => {
      if (
        request.method() === "POST" &&
        new URL(request.url()).pathname === "/api/v2/definitions"
      ) {
        posted.push(request.postDataJSON());
      }
    });
    const hand = await openSurface(page, "reading pane", seeded);
    const quote = hand.card.locator("[data-ask-anchor] blockquote");
    await expect(quote).toHaveText("mirror");

    await hand.grab();
    await selectWords(quote, "mirror");
    await expect(barActions(page)).toHaveText(["Quote replyq"]);
    await hand.card.locator("[data-ask-menu-button]").click();
    await expect(page.locator('[data-ask-menu] [data-ask-menu-item="define"]')).toHaveAttribute(
      "aria-disabled",
      "true"
    );
    await page.keyboard.press("Escape");
    await expect(page.locator("[data-ask-menu]")).toHaveCount(0);
    await page.keyboard.press("d");
    await expect(popover(page)).toHaveCount(0);

    await page.keyboard.press("q");
    await expect(hand.card.locator("[data-ask-answer]")).toHaveValue("> mirror\n\n");

    await hand.grab();
    await selectWords(hand.question, WORDS);
    await expect(barActions(page)).toHaveText(["Quote replyq", "Defined"]);
    const defined = nextDefinition(page);
    await page.keyboard.press("d");
    const response = await defined;
    expect(response.status(), await response.text()).toBe(201);
    await expect(popover(page)).toContainText(MEANING);
    expect(posted).toEqual([{ ask_id: seeded.askId, words: [WORDS] }]);
  } finally {
    await alice.close();
  }
});

function overTheEdge(page: Page): Promise<string[]> {
  return page.locator("[data-selection-bar]").evaluate((bar) => {
    const box = bar.getBoundingClientRect();
    const over: string[] = [];
    const check = (name: string, part: DOMRect, left: number, right: number) => {
      if (part.left >= left && part.right <= right) return;
      const [from, to, least, most] = [part.left, part.right, left, right].map((x) => x.toFixed(1));
      over.push(`${name}: ${from}-${to} in ${least}-${most}`);
    };
    check("the bar", box, 0, window.innerWidth);
    const walker = document.createTreeWalker(bar, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const range = document.createRange();
      range.selectNodeContents(node);
      for (const line of range.getClientRects()) {
        check(node.textContent ?? "", line, box.left, box.right);
      }
    }
    return over;
  });
}

for (const pointer of ["mouse", "touch"] as const) {
  // SLOW(>=2s): a seed and a page.
  test(`a narrow window with a default font of 32 px holds the whole bar over words selected by ${pointer}`, async ({
    browser,
  }) => {
    await seedProject();
    const seeded = await seedSurface("reading pane");
    const alice = await asUser(browser, "alice", {
      hasTouch: pointer === "touch",
      viewport: { height: 900, width: 280 },
    });
    try {
      const page = await alice.newPage();
      await setDefaultFont(page, 32);
      const hand = await openSurface(page, "reading pane", seeded, "phone");
      if (pointer === "touch") await tapWords(hand.question, WORDS);
      await selectWords(hand.question, WORDS);
      await expect(barActions(page)).toHaveText(["Quote replyq", "Defined"]);
      expect(await overTheEdge(page)).toEqual([]);
    } finally {
      await alice.close();
    }
  });
}

function pressesOutsideTheBar(page: Page): Promise<string[]> {
  return page.locator("[data-selection-bar]").evaluate((bar) => {
    const { bottom, height, left, right, top } = bar.getBoundingClientRect();
    const corner = height / 2;
    const outside: string[] = [];
    for (let x = left - 12.5; x < right + 13; x += 1) {
      for (let y = top - 12.5; y < bottom + 13; y += 1) {
        const across = Math.max(left + corner - x, x - right + corner, 0);
        if (Math.hypot(across, y - top - corner) <= corner) continue;
        const action = document.elementFromPoint(x, y)?.closest("[data-selection-action]");
        if (action) outside.push(`${action.textContent} at ${x - left}, ${y - top}`);
      }
    }
    return outside;
  });
}

// SLOW(>=2s): a seed and a page.
besideTouchTest(
  "beside a touch screen each button of the bar over words selected by mouse takes a press over 44 px of height, none outside the bar, and has its fill under the mouse",
  async ({ baseURL, besideTouch }) => {
    await seedProject();
    const seeded = await seedSurface("reading pane");
    const alice = await asUser(besideTouch, "alice", {
      baseURL,
      viewport: { height: 900, width: 1440 },
    });
    try {
      const page = await alice.newPage();
      const hand = await openSurface(page, "reading pane", seeded);
      await selectWords(hand.question, WORDS);
      await expect(barActions(page)).toHaveText(["Quote replyq", "Defined"]);
      const read = [];
      for (const button of await barActions(page).all()) {
        read.push({ ...(await onHover(button)), pressed: await pressedOf44(button) });
      }
      const whole = { fills: true, pressed: 44, title: null };
      expect(read).toEqual([whole, whole]);
      expect(await pressesOutsideTheBar(page)).toEqual([]);
    } finally {
      await alice.close();
    }
  }
);

// SLOW(>=2s): a seed and a page.
test("the bar over words selected by mouse stays on one row above them when the window gets narrower", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openSurface(page, "reading pane", seeded);
    await selectWords(hand.question, WORDS);
    await expect(barActions(page)).toHaveText(["Quote replyq", "Defined"]);
    const stands = async () => ({
      ...(await page.locator("[data-selection-bar]").evaluate((bar) => {
        const { bottom, height } = bar.getBoundingClientRect();
        const line = window.getSelection()?.getRangeAt(0).getClientRects()[0];
        return { height, overTheWords: Math.round((line?.top ?? Number.NaN) - bottom) };
      })),
      overTheEdge: await overTheEdge(page),
    });
    const before = await stands();
    expect(before).toMatchObject({ overTheEdge: [], overTheWords: 4 });
    const box = await page.locator("[data-selection-bar]").boundingBox();
    if (box === null) throw new Error("the bar is not drawn");
    const width = Math.floor(box.x + box.width / 2);
    await page.setViewportSize({ height: 900, width });
    await expect.poll(stands, { message: `the bar in a window of ${width} px` }).toEqual(before);
  } finally {
    await alice.close();
  }
});

for (const close of ["Escape", "open"] as const) {
  for (const offset of [-1, 1]) {
    // SLOW(>=2s): a seed, a page and a definition.
    test(`scratch drag after Define, ${close}, ${offset} px @webkit @firefox`, async ({ browser }) => {
      await seedProject();
      const seeded = await seedSurface("reading pane");
      const { link } = await definingBlockLink(seeded);
      await setModelRules([defineRule(WORDS, MEANING, [link])]);
      const alice = await asUser(browser, "alice");
      const told: Record<string, unknown> = {};
      try {
        const page = await alice.newPage();
        const hand = await openSurface(page, "reading pane", seeded);
        await expect(hand.question).toContainText(WORDS);
        const note = async (when: string) => {
          await page.waitForTimeout(400);
          told[when] = [
            await page.locator("[data-selection-bar]").count(),
            await popover(page).count(),
            await page.evaluate(() => document.getSelection()?.toString()),
          ];
        };
        const drag = async (name: string, by: number) => {
          const ends = await hand.question.evaluate((root, wanted) => {
            const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
            for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
              const at = node.textContent?.indexOf(wanted) ?? -1;
              if (at < 0) continue;
              const range = document.createRange();
              range.setStart(node, at);
              range.setEnd(node, at + wanted.length);
              const [line] = range.getClientRects();
              if (line !== undefined) return { left: line.left, right: line.right, y: line.top + line.height / 2 };
            }
            throw new Error("no words");
          }, WORDS);
          await page.mouse.move(ends.left + by, ends.y);
          await page.mouse.down();
          await note(`${name} pressed`);
          await page.mouse.move(ends.right, ends.y, { steps: 8 });
          await note(`${name} moved`);
          await page.mouse.up();
          await note(`${name} let go`);
        };
        await drag("first", -1);
        await barActions(page).filter({ hasText: "Define" }).click();
        await expect(popover(page)).toContainText(MEANING);
        await note("defined");
        if (close === "Escape") {
          await page.keyboard.press("Escape");
          await expect(popover(page)).toHaveCount(0);
          await note("closed");
        }
        await drag("again", offset);
      } catch (error) {
        told["stopped"] = String(error).slice(0, 300);
      } finally {
        await alice.close();
      }
      throw new Error(`TOLD ${close} ${offset} ${JSON.stringify(told)}`);
    });
  }
}

const REFERENCED_TITLE = "Mirror cutover";

// SLOW(>=2s): a seed, a page and a definition.
test("Define of words across a question's reference, which the card draws as the issue's key with no title, answers beside the words, and the asking agent gets them", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("reading pane", { title: REFERENCED_TITLE });
  expect(REF_LINE).toBe(`Ref: dispatch://${seeded.issueKey}`);
  const drawn = `Ref: ${seeded.issueKey}`;
  await setLiveSessions([TESTER]);
  await setModelRules([defineRule(drawn, MEANING, [])]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const hand = await openSurface(page, "reading pane", seeded);
    await expect(hand.question).toContainText(drawn);
    await expect(hand.question).not.toContainText(REFERENCED_TITLE);
    const defined = nextDefinition(page);
    await hand.grab();
    await selectJoinedWords(hand.question, drawn);
    await page.keyboard.press("d");
    const response = await defined;
    expect(response.status(), await response.text()).toBe(201);
    expect(response.request().postDataJSON()).toEqual({
      ask_id: seeded.askId,
      words: [drawn],
    });
    const { id } = (await response.json()) as { id: string };
    await expect(popover(page)).toContainText(MEANING);

    const asked = await sideQuestions();
    expect(asked).toHaveLength(1);
    expect(asked[0]).toMatchObject({ actor: { kind: "system" }, id, mode: "btw" });
    expect(asked[0]?.body).toContain(drawn);
    expect(asked[0]?.body).toContain(SIDE_QUESTION);
  } finally {
    await alice.close();
  }
});

const LATER_QUESTION = "Should the mirror check go first?";
const EARLIER_WORDS = "ledger moves";

// SLOW(>=2s): a seed, a second version, a page and a definition.
test("Define in a decision block of a past version names that version, and the asking agent gets the block's words as it asks them there", async ({
  browser,
}) => {
  await seedProject();
  const seeded = await seedSurface("decision block");
  expect(QUESTION).toContain(EARLIER_WORDS);
  expect(LATER_QUESTION).not.toContain(EARLIER_WORDS);
  await editArtifact(
    seeded.artifactId,
    { ops: [{ find: QUESTION, op: "replace", with: LATER_QUESTION }] },
    asTester
  );
  const latest = await getArtifactText(seeded.artifactId);
  expect(latest.version).toBe(2);
  expect(latest.markdown).toContain(LATER_QUESTION);
  await setLiveSessions([TESTER]);
  await setModelRules([defineRule(EARLIER_WORDS, MEANING, [])]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const view = await openReadView(
      page,
      `/issues/${seeded.issueKey}/artifacts/spec?v=1`,
      QUESTION
    );
    const block = view.locator('[data-proof-block-type="ask"]');
    await expect(block.locator("[data-dispatch-ask-asked]")).toBeVisible();
    const defined = nextDefinition(page);
    await selectWords(block.locator("[data-proof-block-content]"), EARLIER_WORDS);
    await page.keyboard.press("d");
    const response = await defined;
    expect(response.status(), await response.text()).toBe(201);
    expect(response.request().postDataJSON()).toEqual({
      ask_id: seeded.askId,
      version: 1,
      words: [EARLIER_WORDS],
    });
    const { id } = (await response.json()) as { id: string };
    await expect(popover(page)).toContainText(MEANING);

    const asked = await sideQuestions();
    expect(asked).toHaveLength(1);
    expect(asked[0]).toMatchObject({ actor: { kind: "system" }, id, mode: "btw" });
    expect(asked[0]?.body).toContain(EARLIER_WORDS);
    expect(asked[0]?.body).toContain(SIDE_QUESTION);
  } finally {
    await alice.close();
  }
});
