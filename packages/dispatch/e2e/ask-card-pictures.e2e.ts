/** @stack real It takes the design's pictures from the build against the server and the stand-in model,
 *  which make every rewrite and definition it shows, and the fake Envoy, whose session answers
 *  Define's side question. */

import { existsSync } from "node:fs";

import { setInterests, setLiveSessions } from "./agents";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  documentBase,
  editArtifact,
  getArtifact,
  getAsk,
  handAskOn,
  markThreadRead,
  patchIssue,
  replyToMessageDelivery,
  requestApproval,
  rewriteAsk,
} from "./api";
import {
  framesTo,
  openAskRecipients,
  REWRITE_DEFINE_MODEL,
  rewriteRule,
  rewriteText,
  selectWords,
} from "./ask-card";
import {
  ANSWERED,
  ANSWERED_QUOTE,
  APPEND_QUOTE,
  APPEND_TYPED,
  asSession,
  COLD_START_BLOCK,
  COLD_START_BLOCK_MARKDOWN,
  COLD_START_MARKDOWN,
  COLD_START_ORIGINAL,
  COLD_START_REWRITTEN,
  COMMENT_QUOTE,
  COMMENT_REWRITTEN,
  type DemoDefinition,
  type DemoSession,
  DRY_RUN_ORIGINAL,
  DRY_RUN_QUOTE,
  DRY_RUN_REWRITTEN,
  FLIP,
  FLIP_AUDIT,
  FLIP_REWRITTEN,
  HANDED_ON,
  HANDOVER_APPROVAL_SUMMARY,
  HANDOVER_MARKDOWN,
  ISSUES,
  LEDGER_APPROVAL_SUMMARY,
  LEDGER_ROLLOUT_VERSIONS,
  liveSession,
  MESSAGE_QUOTE,
  MIRROR,
  ORDER,
  ORDER_ASK,
  ORDER_BROKEN_REWRITE,
  ORDER_MESSAGE,
  PEOPLE,
  PICTURES,
  type Picture,
  PROJECT,
  PROJECT_NAME,
  plainSpec,
  READER,
  REFUSED_LEASE,
  REVIEWER,
  SPEC_MARKDOWN,
  TOOL,
  type Wording,
} from "./ask-card-fixtures";
import { comparePictures } from "./ask-card-pictures-diff";
import { askCardPicturesVariable } from "./configurations";
import { connectedDot, documentEditor, indexedBlockAsk, selectTextIn } from "./editor";
import type { FakeModelRule } from "./fake-model";
import { setModelRules } from "./fake-model-helpers";
import { inboxPane } from "./inbox-pane";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

test.skip(
  process.env[askCardPicturesVariable] !== "1",
  "the ask card's pictures run only where the command names their project: " +
    "`bun run e2e -- --project=ask-card-pictures`"
);
test.skip(
  !!process.env.PLAYWRIGHT_BASE_URL,
  "it writes each age into the stack's Postgres, which a deployed run has none of"
);

const DESKTOP = { height: 900, width: 1440 };
const PHONE = { height: 844, width: 390 };

interface Seeded {
  readonly flip: string;
  readonly order: string;
  readonly approval: string;
  readonly checked: string;
  readonly coldStart: string;
  readonly handedOn: string;
  readonly comment: string;
  readonly message: string;
  readonly seededAt: number;
}

function optionsOf(wording: Wording) {
  return wording.options.map((option) => ({
    description: option.description ?? "",
    label: option.label,
  }));
}

function definitionRule(words: string, definition: DemoDefinition): FakeModelRule {
  return {
    contains: `<words>\n- ${words}\n</words>`,
    model: REWRITE_DEFINE_MODEL,
    reply: {
      text: JSON.stringify({
        definitions: [
          {
            links: [`dispatch://PANE-5/spec#b-${definition.requirement}`],
            meaning: definition.meaning,
            words,
          },
        ],
      }),
    },
  };
}

function rewriteRuleOf(question: string, rewrite: Wording, delayMs = 0): FakeModelRule {
  return rewriteRule(rewriteText(rewrite.question, optionsOf(rewrite)), {
    contains: question,
    delayMs,
  });
}

function modelRules(): FakeModelRule[] {
  return [
    definitionRule("flip audit", FLIP_AUDIT),
    definitionRule("Flip audit", FLIP_AUDIT),
    definitionRule("refused lease", REFUSED_LEASE),
    rewriteRuleOf(FLIP.question, FLIP_REWRITTEN, 6_000),
    rewriteRuleOf(ORDER_ASK.question, ORDER_BROKEN_REWRITE),
    rewriteRuleOf(COLD_START_ORIGINAL.question, COLD_START_REWRITTEN),
    rewriteRuleOf(DRY_RUN_ORIGINAL.question, DRY_RUN_REWRITTEN),
  ];
}

async function writtenAgo(table: string, key: string, id: string, minutes: number): Promise<void> {
  await sql(
    `UPDATE ${table} SET created_at = now() - interval '${minutes} minutes' WHERE ${key} = ${sqlLiteral(id)}`
  );
}

async function liveSessions(sideQuestions: DemoSession | undefined): Promise<void> {
  await setLiveSessions(
    [MIRROR, TOOL, ORDER, REVIEWER].map((session) =>
      liveSession(session, session === sideQuestions)
    )
  );
}

async function seedDemo(splitButton: (flip: string) => Promise<void>): Promise<Seeded> {
  await sql(
    `INSERT INTO people (email) VALUES ${PEOPLE.map((login) => `(${sqlLiteral(login)})`).join(", ")} ON CONFLICT DO NOTHING`
  );
  await setLiveSessions([]);
  await setModelRules(modelRules());
  await createProject({ default_assignee: READER, key: PROJECT, name: PROJECT_NAME });

  const specs: Record<string, string> = {
    "PANE-1": LEDGER_ROLLOUT_VERSIONS[0]?.markdown ?? "",
    "PANE-2": plainSpec("Lease tool: dry-run flag"),
    "PANE-3": plainSpec("Rollout order"),
    "PANE-4": HANDOVER_MARKDOWN,
    "PANE-5": SPEC_MARKDOWN,
    "PANE-6": COLD_START_MARKDOWN,
  };
  const specOf = new Map<string, string>();
  for (const issue of ISSUES) {
    const created = await createIssue({
      assignee: READER,
      force: true,
      priority: issue.priority,
      project: PROJECT,
      spec: specs[issue.key] ?? "",
      title: issue.title,
    });
    expect(created.key).toBe(issue.key);
    await patchIssue(created.key, { status: issue.status });
    specOf.set(issue.key, created.primary_artifact_id);
  }
  const spec = (key: string) => specOf.get(key) ?? "";

  const ledgerName = (await getArtifact(spec("PANE-1"))).name;
  for (const version of LEDGER_ROLLOUT_VERSIONS.slice(1)) {
    await createIssueArtifact("PANE-1", {
      content: version.markdown,
      name: ledgerName,
      precondition: await documentBase(spec("PANE-1")),
      summary: version.summary,
    });
  }
  await expect
    .poll(async () => ((await getArtifact(spec("PANE-1"))).versions ?? []).length)
    .toBe(LEDGER_ROLLOUT_VERSIONS.length);

  const order = await createAsk(
    "PANE-3",
    { options: optionsOf(ORDER_ASK), question: ORDER_ASK.question, urgency: "med" },
    asSession(ORDER)
  );
  const approval = await requestApproval(
    spec("PANE-1"),
    { summary: LEDGER_APPROVAL_SUMMARY },
    asSession(ORDER)
  );
  const handoverApproval = await requestApproval(
    spec("PANE-4"),
    { summary: HANDOVER_APPROVAL_SUMMARY },
    asSession(ORDER)
  );
  const flip = await createAsk(
    "PANE-5",
    { options: optionsOf(FLIP), question: FLIP.question, urgency: "high" },
    asSession(MIRROR)
  );
  const handedOn = await createAsk(
    "PANE-4",
    { options: optionsOf(HANDED_ON), question: HANDED_ON.question, urgency: "med" },
    asSession(ORDER)
  );
  await handAskOn(handedOn.id, "bruno", { login: "dana" });
  const message = await createMessage("PANE-3", { body: ORDER_MESSAGE.body }, asSession(ORDER));
  const comment = await createComment("PANE-5", { body: COMMENT_REWRITTEN }, asSession(MIRROR));
  const checked = await createAsk(
    "PANE-2",
    { options: optionsOf(DRY_RUN_ORIGINAL), question: DRY_RUN_ORIGINAL.question, urgency: "med" },
    asSession(TOOL)
  );

  await editArtifact(
    spec("PANE-6"),
    { ops: [{ after: "end", markdown: COLD_START_BLOCK_MARKDOWN, op: "insert" }] },
    asSession(MIRROR)
  );
  const coldStart = (await indexedBlockAsk("PANE-6", COLD_START_BLOCK)).id;
  await splitButton(flip.id);

  for (const id of [coldStart, checked.id]) {
    await rewriteAsk(id, { login: READER });
    await expect
      .poll(async () => (await getAsk(id)).ask.rewrite?.state, { timeout: 60_000 })
      .toBe("rewritten");
  }

  const hours = (count: number) => count * 60;
  for (const [id, minutes] of [
    [order.id, hours(23)],
    [approval.ask?.id ?? "", hours(23)],
    [handoverApproval.ask?.id ?? "", hours(23)],
    [flip.id, FLIP.minutesAgo],
    [handedOn.id, hours(5)],
    [coldStart, hours(23)],
    [checked.id, 7],
  ] as const) {
    await writtenAgo("asks", "id", id, minutes);
  }
  await sql(
    `UPDATE asks SET asked_of_at = now() - interval '20 minutes' WHERE id = ${sqlLiteral(handedOn.id)}`
  );
  await writtenAgo("comments", "id", comment.id, 40);
  await writtenAgo("messages", "id", message.id, ORDER_MESSAGE.minutesAgo);
  for (const issue of ISSUES) await writtenAgo("issues", "key", issue.key, issue.openedMinutesAgo);
  await sql(
    `UPDATE artifact_versions SET created_at = now() - interval '1 day' * (${LEDGER_ROLLOUT_VERSIONS.length + 1} - number) WHERE artifact_id = ${sqlLiteral(spec("PANE-1"))}::uuid`
  );

  await liveSessions(undefined);
  await setInterests([
    { session_id: REVIEWER.id, topics: ["notifications.dispatch.issue.PANE-5.>"] },
  ]);
  return {
    approval: approval.ask?.id ?? "",
    checked: checked.id,
    coldStart,
    comment: comment.id,
    flip: flip.id,
    handedOn: handedOn.id,
    message: message.id,
    order: order.id,
    seededAt: Date.now(),
  };
}

const cardOf = (page: Page | Locator, id: string) => page.locator(`[data-ask-card="${id}"]`);
const BLOCK = '[data-proof-block-type="ask"]';

const rest = (page: Page) => page.mouse.move(1, 1);

async function open(page: Page, path: string, ready: Locator): Promise<void> {
  await page.goto(path);
  await expect(ready.first()).toBeVisible({ timeout: 30_000 });
  // The demo's pictures were taken 900 ms after their state was drawn, which lets fonts, late
  // reads and transitions settle; the build's are taken the same way.
  await page.waitForTimeout(900);
}

async function inbox(page: Page, id: string, query = ""): Promise<Locator> {
  const card = cardOf(inboxPane(page), id);
  await open(page, `/?${query}item=${id}`, card);
  await expect(card.locator("[data-ask-menu-button]")).toBeVisible();
  return card;
}

async function pressOnCard(page: Page, card: Locator, key: string, state: string): Promise<void> {
  await page.keyboard.press(key);
  await expect(card.locator(`[data-ask-rewrite="${state}"]`)).toBeVisible({ timeout: 30_000 });
}

async function openMenu(page: Page, card: Locator): Promise<void> {
  await card.locator("[data-ask-menu-button]").click();
  await expect(page.locator("[data-ask-menu]")).toBeVisible();
  // The chevron turns as the menu opens; the picture waits for it to stand pointing up.
  await page.waitForTimeout(400);
}

async function define(page: Page, scope: Locator, words: string): Promise<string> {
  const defined = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === "/api/v1/definitions"
  );
  await selectWords(scope, words);
  await page.keyboard.press("d");
  const body: unknown = await (await defined).json();
  return typeof body === "object" && body !== null && "id" in body ? String(body.id) : "";
}

async function openComment(page: Page, id: string): Promise<Locator> {
  const turn = page.locator(`[data-turn="comment:${id}"]`);
  await open(page, "/issues/PANE-5/conversation", turn);
  await turn.getByRole("button", { name: "Expand thread" }).click();
  const comment = turn.locator(`[data-margin-item="${id}"]`);
  await expect(comment).toContainText(COMMENT_REWRITTEN);
  await page.evaluate(() => window.scrollTo(0, 0));
  await rest(page);
  // The thread's expansion animates; the picture waits for it to stand still.
  await page.waitForTimeout(400);
  return comment;
}

async function openBlock(page: Page): Promise<Locator> {
  const block = page.locator(BLOCK).first();
  await open(page, "/issues/PANE-6/spec", block.locator('[data-ask-rewrite="rewritten"]'));
  await block.evaluate((element) => element.scrollIntoView({ block: "center" }));
  // The scroll lands over a frame or two; the picture waits for the page to stand still.
  await page.waitForTimeout(400);
  return block;
}

async function phoneCard(page: Page, id: string): Promise<Locator> {
  const card = cardOf(inboxPane(page), id);
  await open(page, `/?item=${id}`, card.locator("[data-ask-question]"));
  await expect(card.locator("[data-ask-menu-button]")).toBeVisible();
  await rest(page);
  return card;
}

const BAR = "[data-selection-bar]";

async function barActions(page: Page): Promise<string[]> {
  await expect(page.locator(BAR)).toBeVisible();
  return page
    .locator(`${BAR} [data-selection-action]`)
    .evaluateAll((actions) => actions.map((action) => action.textContent ?? ""));
}

async function drag(page: Page, scope: Locator, from: string, to: string): Promise<void> {
  const ends = await scope.evaluate(
    (root, words) => {
      const textHolding = (wanted: string) => {
        const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          const at = node.textContent?.indexOf(wanted) ?? -1;
          if (at >= 0) return { at, node };
        }
        throw new Error(`no text holds ${JSON.stringify(wanted)}`);
      };
      const point = (wanted: string, start: boolean) => {
        const { at, node } = textHolding(wanted);
        const range = document.createRange();
        range.setStart(node, start ? at : at + wanted.length - 1);
        range.setEnd(node, start ? at + 1 : at + wanted.length);
        const box = range.getBoundingClientRect();
        return { x: start ? box.left + 1 : box.right - 1, y: box.top + box.height / 2 };
      };
      textHolding(words.to).node.parentElement?.scrollIntoView({ block: "nearest" });
      return { from: point(words.from, true), to: point(words.to, false) };
    },
    { from, to }
  );
  await page.mouse.move(ends.from.x, ends.from.y);
  await page.mouse.down();
  await page.mouse.move(ends.to.x, ends.to.y, { steps: 8 });
  await page.mouse.up();
  await expect(page.locator(BAR)).toBeVisible();
  // The demo's pictures were taken 400 ms after its bar stood over the words; so are these.
  await page.waitForTimeout(400);
}

async function expectQuoted(box: Locator, value: string): Promise<void> {
  await expect(box).toHaveValue(value);
  await expect(box).toBeFocused();
  await expect
    .poll(() =>
      box.evaluate((field) => {
        const area = field as HTMLTextAreaElement;
        return area.selectionStart === area.value.length && area.selectionEnd === area.value.length;
      })
    )
    .toBe(true);
}

async function seedAnsweredThread(seededAt: number): Promise<string> {
  const answered = await createAsk(
    "PANE-2",
    { options: [], question: ANSWERED.question, urgency: "low" },
    asSession(TOOL)
  );
  await answerAsk(answered.id, { expected_edited_at: null, selected: [], text: ANSWERED.answer });
  const reply = await createComment(
    "PANE-2",
    { ask_id: answered.id, body: ANSWERED.reply },
    asSession(TOOL)
  );
  const before = (minutes: number) =>
    `to_timestamp(${seededAt / 1000}) - interval '${minutes} minutes'`;
  await sql(
    `UPDATE asks SET created_at = ${before(ANSWERED.askedMinutesAgo)}, answer = jsonb_set(answer, '{at}', to_jsonb(${before(ANSWERED.answeredMinutesAgo)})) WHERE id = ${sqlLiteral(answered.id)}`
  );
  await sql(
    `UPDATE comments SET created_at = ${before(ANSWERED.repliedMinutesAgo)} WHERE id = ${sqlLiteral(reply.id)}`
  );
  await markThreadRead(answered.id, new Date().toISOString());
  return answered.id;
}

// SLOW(>=2s): seeds a project of six issues through the server, waits for two rewrites, then
test("the design's 25 pictures, taken from the build beside the demo's", async ({
  browser,
}, testInfo) => {
  test.setTimeout(20 * 60_000);
  const seeded = await seedDemo(async (flip) => {
    const context = await asUser(browser, READER, { viewport: DESKTOP });
    try {
      await inbox(await context.newPage(), flip);
    } finally {
      await context.close();
    }
  });
  const out = testInfo.outputPath("ask-card-pictures");
  const taken = new Set<Picture>();

  async function picture(
    viewport: { height: number; width: number },
    take: (
      page: Page,
      shoot: (name: Picture, options?: { caret?: boolean }) => Promise<void>
    ) => Promise<void>
  ): Promise<void> {
    const context = await asUser(browser, READER, { viewport });
    try {
      const page = await context.newPage();
      await page.clock.install({ time: seeded.seededAt });
      await take(page, async (name, { caret = false } = {}) => {
        if (caret) {
          await page.addStyleTag({ content: "textarea { caret-animation: manual; }" });
          // The style applies on the next frame; a tenth of a second is several frames.
          await page.waitForTimeout(100);
        }
        await page.screenshot({
          animations: "disabled",
          caret: caret ? "initial" : "hide",
          path: `${out}/${name}.png`,
        });
        taken.add(name);
      });
    } finally {
      await context.close();
    }
  }

  await test.step("ask-card-01-closed-inbox", () =>
    picture(DESKTOP, async (page, shoot) => {
      await inbox(page, seeded.flip);
      await shoot("ask-card-01-closed-inbox");
    }));
  await test.step("ask-card-02-menu-open", () =>
    picture(DESKTOP, async (page, shoot) => {
      const card = await inbox(page, seeded.flip);
      await card.locator("[data-ask-option]").first().check();
      await openMenu(page, card);
      await rest(page);
      await shoot("ask-card-02-menu-open");
    }));
  await test.step("ask-card-14-phone-card", () =>
    picture(PHONE, async (page, shoot) => {
      await phoneCard(page, seeded.flip);
      await shoot("ask-card-14-phone-card");
    }));
  await test.step("ask-card-15-phone-menu", () =>
    picture(PHONE, async (page, shoot) => {
      const card = await phoneCard(page, seeded.flip);
      await openMenu(page, card);
      await shoot("ask-card-15-phone-menu");
    }));
  await test.step("ask-card-17-reaches", () =>
    picture(DESKTOP, async (page, shoot) => {
      const card = await inbox(page, seeded.flip);
      const recipients = await openAskRecipients(card);
      await expect(recipients.getByText(REVIEWER.title)).toBeVisible();
      await expect(recipients.getByRole("button", { name: "Unfollow" })).toHaveCount(1);
      await expect(recipients.getByRole("button", { name: "Unsubscribe" })).toHaveCount(1);
      await rest(page);
      // The popover opens with a short transition; the picture waits for it to stand still.
      await page.waitForTimeout(300);
      await shoot("ask-card-17-reaches");
    }));
  await test.step("ask-card-08 and 09: Define on the flip audit, then its agent's words", async () => {
    await liveSessions(MIRROR);
    try {
      await picture(DESKTOP, async (page, shoot) => {
        const card = await inbox(page, seeded.flip);
        const id = await define(page, card.locator("[data-ask-question]"), FLIP_AUDIT.words);
        const popover = page.locator("[data-define-popover]");
        await expect(popover).toContainText(FLIP_AUDIT.meaning);
        await expect(popover.locator('[data-define-agent="waiting"]')).toBeVisible();
        // The popover's agent line pulses while it waits; the picture is taken once it is drawn.
        await page.waitForTimeout(200);
        await shoot("ask-card-08-define-ask-from-record");
        await expect
          .poll(async () => (await framesTo(MIRROR.id)).some((frame) => frame.id === id))
          .toBe(true);
        await replyToMessageDelivery(
          id,
          { attempt: 1, body: FLIP_AUDIT.agent ?? "" },
          asSession(MIRROR).actor
        );
        await expect(popover.locator('[data-define-agent="answered"]')).toContainText(
          FLIP_AUDIT.agent ?? ""
        );
        await expect(popover.getByRole("link")).toHaveText("PANE-5 spec · R3 →");
        // The agent's words arrive with a short transition; the picture waits for it to end.
        await page.waitForTimeout(200);
        await shoot("ask-card-09-define-ask-with-agent");
      });
    } finally {
      await liveSessions(undefined);
    }
  });
  await test.step("ask-card-10-define-document-read-view", () =>
    picture(DESKTOP, async (page, shoot) => {
      const document = inboxPane(page).locator(".ProseMirror");
      await open(page, `/?item=${seeded.approval}`, document);
      await expect(document).toContainText(REFUSED_LEASE.words);
      await define(page, document, REFUSED_LEASE.words);
      await expect(page.locator("[data-define-popover]")).toContainText(REFUSED_LEASE.meaning);
      // The popover opens with a short transition; the picture waits for it to stand still.
      await page.waitForTimeout(300);
      await shoot("ask-card-10-define-document-read-view");
    }));
  for (const name of [
    "ask-card-11-define-document-edit-bar",
    "ask-card-12-define-document-edit-view",
  ] as const) {
    await test.step(name, () =>
      picture(DESKTOP, async (page, shoot) => {
        await open(page, "/issues/PANE-5/spec", documentEditor(page));
        await expect(connectedDot(page)).toBeVisible();
        if (name === "ask-card-11-define-document-edit-bar") {
          const words = documentEditor(page).getByText("Flip audit").first();
          await words.evaluate((element) => element.scrollIntoView({ block: "center" }));
        }
        await selectTextIn(page, documentEditor(page), "Flip audit");
        if (name === "ask-card-11-define-document-edit-bar") {
          const bar = page.locator(".dispatch-action-bar").filter({ visible: true });
          await expect(bar.getByRole("button", { exact: true, name: "Define" })).toBeVisible();
          const barAboveWords = () =>
            expect(async () => {
              const box = await bar.boundingBox();
              const wordsTop = await page.evaluate(
                () => window.getSelection()?.getRangeAt(0).getBoundingClientRect().top ?? null
              );
              expect(box).not.toBeNull();
              expect(wordsTop).not.toBeNull();
              const gap = (wordsTop ?? 0) - ((box?.y ?? 0) + (box?.height ?? 0));
              expect(gap).toBeGreaterThanOrEqual(0);
              expect(gap).toBeLessThanOrEqual(40);
            }).toPass({ timeout: 10_000 });
          await barAboveWords();
          await shoot(name);
          await barAboveWords();
          return;
        }
        await page.keyboard.press("Control+Alt+y");
        const popover = page.locator("[data-define-popover]");
        await expect(popover).toContainText(FLIP_AUDIT.meaning);
        // The popover opens with a short transition; the picture waits for it to stand still.
        await page.waitForTimeout(300);
        await shoot(name);
        await expect(popover).toContainText(FLIP_AUDIT.meaning);
      })
    );
  }
  await test.step("ask-card-16-approval-menu", () =>
    picture(DESKTOP, async (page, shoot) => {
      const card = cardOf(page.locator("main"), seeded.approval);
      await open(page, "/issues/PANE-1/conversation", card);
      await card.evaluate((element) => element.scrollIntoView({ block: "start" }));
      // The scroll lands over a frame or two; the menu is opened once the page stands still.
      await page.waitForTimeout(300);
      await openMenu(page, card);
      const items = await page
        .locator("[data-ask-menu-item]")
        .evaluateAll((all) => all.map((item) => item.getAttribute("data-ask-menu-item")));
      expect(items).toEqual(["hand-on", "define"]);
      await rest(page);
      await shoot("ask-card-16-approval-menu");
    }));
  await test.step("ask-card-18-block-rewritten", () =>
    picture(DESKTOP, async (page, shoot) => {
      await openBlock(page);
      await expect(
        cardOf(page.locator("[data-margin-item]"), seeded.coldStart).locator(
          "[data-ask-question] strong"
        )
      ).toHaveText("Recommended: from the snapshot.");
      await shoot("ask-card-18-block-rewritten");
    }));
  await test.step("ask-card-19-block-original", () =>
    picture(DESKTOP, async (page, shoot) => {
      const block = await openBlock(page);
      await block.locator('[data-ask-rewrite="rewritten"]').click();
      await expect(block.locator('[data-ask-rewrite="original"]')).toBeVisible();
      await expect(cardOf(block, seeded.coldStart).locator("[data-ask-question]")).toContainText(
        COLD_START_ORIGINAL.question
      );
      await rest(page);
      // The block swaps its text for the agent's; the picture waits for the swap to settle.
      await page.waitForTimeout(300);
      await shoot("ask-card-19-block-original");
    }));
  await test.step("ask-card-20-handed-on", () =>
    picture(DESKTOP, async (page, shoot) => {
      const card = await inbox(page, seeded.handedOn, "assignee=everyone&");
      await expect(card.locator("[data-ask-handed-on]")).toContainText("handed on by dana");
      await shoot("ask-card-20-handed-on");
    }));
  await test.step("ask-card-24-quote-select", () =>
    picture(DESKTOP, async (page, shoot) => {
      const card = await inbox(page, seeded.checked);
      await expect(card.locator('[data-ask-rewrite="rewritten"]')).toBeVisible();
      await drag(
        page,
        card.locator("[data-ask-question]"),
        "The R3 audit decides",
        "only out of date for a week."
      );
      expect(await barActions(page)).toEqual(["Quote replyq", "Defined"]);
      await rest(page);
      await shoot("ask-card-24-quote-select");
    }));
  await test.step("ask-card-25-quote-ask", () =>
    picture(DESKTOP, async (page, shoot) => {
      const card = await inbox(page, seeded.checked);
      await drag(
        page,
        card.locator("[data-ask-question]"),
        "The R3 audit decides",
        "only out of date for a week."
      );
      await page.keyboard.press("q");
      await expectQuoted(card.locator("[data-ask-answer]"), DRY_RUN_QUOTE);
      await expect(page.locator(BAR)).toHaveCount(0);
      await rest(page);
      await shoot("ask-card-25-quote-ask", { caret: true });
    }));
  await test.step("ask-card-26-quote-comment", () =>
    picture(DESKTOP, async (page, shoot) => {
      const comment = await openComment(page, seeded.comment);
      await drag(
        page,
        comment.locator(".dispatch-markdown").first(),
        "Of last week's 412 refused leases",
        "so a retry wins back very little."
      );
      await page.keyboard.press("q");
      await expectQuoted(comment.getByRole("textbox", { name: "Reply" }), COMMENT_QUOTE);
      await rest(page);
      await shoot("ask-card-26-quote-comment", { caret: true });
    }));
  await test.step("ask-card-27-quote-append", () =>
    picture(DESKTOP, async (page, shoot) => {
      const card = await inbox(page, seeded.flip);
      const answer = card.locator("[data-ask-answer]");
      const action = card.locator("[data-ask-action]");
      await answer.fill(APPEND_TYPED);
      await expect(action).toHaveText("Ask back");
      await expect(action).toBeEnabled();
      await drag(
        page,
        card.locator("[data-ask-question]"),
        "go with B per the train?",
        "go with B per the train?"
      );
      await page.keyboard.press("q");
      await expectQuoted(answer, APPEND_QUOTE);
      await expect(action).toHaveText("Ask back");
      await expect(action).toBeEnabled();
      await rest(page);
      await shoot("ask-card-27-quote-append", { caret: true });
    }));
  await test.step("ask-card-28-quote-message", () =>
    picture(DESKTOP, async (page, shoot) => {
      const message = page.locator(`[data-turn="message:${seeded.message}"] .dispatch-markdown`);
      await open(page, "/issues/PANE-3/conversation", message);
      await page.evaluate(() => window.scrollTo(0, 0));
      // The scroll lands over a frame or two; the drag waits for the page to stand still.
      await page.waitForTimeout(400);
      await drag(page, message.first(), "The mirror can move", "on Thursday.");
      await page.locator(`${BAR} [data-selection-action="Quote reply"]`).click();
      const composer = page
        .getByRole("form", { name: "Comment composer" })
        .filter({ has: page.getByRole("textbox", { exact: true, name: "Comment" }) });
      await expectQuoted(
        composer.getByRole("textbox", { exact: true, name: "Comment" }),
        MESSAGE_QUOTE
      );
      await expect(composer).toContainText(ORDER.title);
      await rest(page);
      await shoot("ask-card-28-quote-message", { caret: true });
    }));
  await test.step("ask-card-06-rewrite-failed", () =>
    picture(DESKTOP, async (page, shoot) => {
      const card = await inbox(page, seeded.order);
      await pressOnCard(page, card, "r", "failed");
      const reason = await card.locator('[data-ask-rewrite="failed"]').getAttribute("title");
      expect(reason).toContain("label");
      await rest(page);
      // The badge turns from Rewriting to Rewrite failed; the picture waits for it to settle.
      await page.waitForTimeout(400);
      await shoot("ask-card-06-rewrite-failed");
    }));
  await test.step("ask-card-03, 04 and 05: the flip audit's rewrite, running, done, and its original", () =>
    picture(DESKTOP, async (page, shoot) => {
      const card = await inbox(page, seeded.flip);
      await pressOnCard(page, card, "r", "rewriting");
      // The badge's dots move; the picture is taken once the badge reads Rewriting.
      await page.waitForTimeout(300);
      await shoot("ask-card-03-rewriting");
      await expect(card.locator('[data-ask-rewrite="rewritten"]')).toBeVisible({ timeout: 30_000 });
      await expect(card.locator("[data-ask-question]")).toContainText("When the ledger refuses");
      // The rewritten wording swaps in; the picture waits for the swap to settle.
      await page.waitForTimeout(400);
      await shoot("ask-card-04-rewritten");
      await pressOnCard(page, card, "w", "original");
      await expect(card.locator("[data-ask-question]")).toContainText(FLIP.question);
      // The original wording swaps in; the picture waits for the swap to settle.
      await page.waitForTimeout(300);
      await shoot("ask-card-05-original-shown");
    }));
  await test.step("ask-card-13-shortcut-help", () =>
    picture(DESKTOP, async (page, shoot) => {
      const card = await inbox(page, seeded.flip);
      await selectWords(card.locator("[data-ask-question]"), "ledger");
      await page.locator(`[data-inbox-row="${seeded.flip}"]`).focus();
      await page.keyboard.press("Shift+Slash");
      await expect(page.getByRole("dialog", { name: "Keyboard shortcuts" })).toBeVisible();
      // The help opens with a short transition; the picture waits for it to stand still.
      await page.waitForTimeout(300);
      await shoot("ask-card-13-shortcut-help");
    }));

  const answered = await seedAnsweredThread(seeded.seededAt);
  await test.step("ask-card-29-quote-answered-thread", () =>
    picture(DESKTOP, async (page, shoot) => {
      const record = page.locator(`main [data-testid="ask-${answered}"]`).first();
      const thread = page.locator(`main [data-testid="thread-${answered}"]`).first();
      await open(page, "/issues/PANE-2/conversation", thread.locator(".dispatch-markdown"));
      await record.evaluate((element) => element.scrollIntoView({ block: "start" }));
      // The scroll lands over a frame or two; the drag waits for the page to stand still.
      await page.waitForTimeout(400);
      await drag(page, thread, "skip", "the skipped leases too.");
      expect(await barActions(page)).toEqual(["Quote replyq"]);
      await page.keyboard.press("q");
      await expectQuoted(
        page.locator(`main [data-turn="ask:${answered}"]`).getByRole("textbox", { name: "Reply" }),
        ANSWERED_QUOTE
      );
      await page.evaluate(() => window.scrollBy(0, 36));
      // The scroll lands over a frame or two; the picture waits for the page to stand still.
      await page.waitForTimeout(300);
      await rest(page);
      await shoot("ask-card-29-quote-answered-thread", { caret: true });
    }));

  expect([...taken].sort()).toEqual([...PICTURES].sort());
  const demo = process.env.DISPATCH_E2E_ASK_CARD_DEMO;
  if (demo !== undefined && demo !== "") {
    expect(existsSync(demo), `DISPATCH_E2E_ASK_CARD_DEMO names ${demo}, which does not exist`).toBe(
      true
    );
    const comparisons = comparePictures(PICTURES, out, demo, out);
    await testInfo.attach("ask-card-pictures", {
      body: JSON.stringify(comparisons, null, 2),
      contentType: "application/json",
    });
  }
  console.log(`ask-card-pictures: ${taken.size} pictures in ${out}`);
});
