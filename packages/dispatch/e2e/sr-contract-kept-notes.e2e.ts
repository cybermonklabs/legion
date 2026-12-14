/**
 * These rows read, in Chromium, the note each surface draws of a write a reload kept: plain words
 * after the reload, and the surface's alert once its own Retry of the write lost its answer and the
 * reader stopped it in Pending changes.
 * @stack real Dispatch's records and reads draw each surface for the ask, approval, thread,
 * decision or document its write is about, and Dispatch records the answer a Retry's request
 * reaches
 */
import { RETRY_TEXT } from "../web/src/components/component-words";
import {
  ASK_FORM_WORDS,
  ASK_RECORD_WORDS,
  HAND_ON_STOPPED_WORDS,
} from "../web/src/features/ask-body/ask-body-words";
import {
  DECISION_ACT_WORDS,
  DECISION_CHANGE_STOPPED,
} from "../web/src/features/decision-card/decision-card-words";
import { REVIEW_WORDS } from "../web/src/features/doc/doc-words";
import {
  APPROVAL_REQUEST_WORDS,
  DISMISS_MADE,
  dismissalSubject,
  REPLY_WORDS,
  SNOOZE_STOPPED_WORDS,
} from "../web/src/features/inbox/inbox-words";
import { KEPT_SEND_RESUME_MS } from "../web/src/features/writes/write-storage";
import {
  notConfirmedText,
  notSentText,
  sameKeyRetryNote,
  UNKEYED_RETRY_NOTE,
} from "../web/src/features/writes/write-words";
import {
  createAsk,
  createIssue,
  createProject,
  editArtifact,
  requestApproval,
  userHeaders,
  withOpenedAsk,
} from "./api";
import { askBack } from "./ask-card";
import { blockId } from "./editor";
import { listTrigger, pickFromList } from "./filters";
import { handTo } from "./hand-on";
import { askCard, askControls, inboxPane, selectRow } from "./inbox-pane";
import { asSession, replyRowId, seedAskThread, seedCommentThread } from "./inbox-threads";
import { dropFirstAnswer, keptAges, outage, pressLost, stopLateWrite } from "./keyed-writes";
import { READING_PANE_WIDTH } from "./reading-pane";
import { expectRegion, region } from "./sr-contract";
import { expect, type Locator, type Page, type Route, test } from "./test";

const PROJECT = "SRKEPT";
const SPEC = "Keep each write through a reload.";

function issue(title: string) {
  return createIssue({ project: PROJECT, spec: `${SPEC}\n`, title });
}

function button(scope: Page | Locator, name: string): Locator {
  return scope.getByRole("button", { exact: true, name });
}

/** One surface's write that a reload keeps, and the note the surface draws of it. */
interface KeptSurface {
  /** The contract id the note carries while it is an alert. */
  readonly id: string;
  readonly method: "POST" | "PUT";
  readonly path: string;
  /** The reader's press, before the reload. */
  readonly press: () => Promise<unknown>;
  /** Where the surface draws the note, once the page shows that surface after the reload. */
  readonly scope: () => Promise<Page | Locator>;
  /** `keptNote`'s `what` and `made`: what the surface calls the write, and what it may have done. */
  readonly what: string;
  readonly made: string;
}

/** What `keptNote` says of a write whose request went out and that ended without Dispatch's
 *  verdict: Dispatch has not confirmed it, and what a Retry does, which differs between a `POST`,
 *  sent again under its key, and a `PUT`, which sends none. */
function keptWords({ made, method, what }: KeptSurface): string {
  const retry = method === "POST" ? sameKeyRetryNote(made) : UNKEYED_RETRY_NOTE;
  return `${notConfirmedText(what, made)} ${retry}`;
}

/** Presses each surface's write while every attempt of it is lost, runs the page's clock past
 *  `KEPT_SEND_RESUME_MS`, and reloads. Pressed that long ago, the reloaded page makes no write
 *  again on its own, and takes each up as a kept write for its surface to say. */
async function keepThroughReload(page: Page, surfaces: readonly KeptSurface[]): Promise<void> {
  for (const { method, path, press } of surfaces) {
    await outage(page, `**${path}`, method);
    await pressLost(page, method, path, press);
  }
  await page.clock.fastForward(KEPT_SEND_RESUME_MS + 1_000);
  await expect
    .poll(async () =>
      (await keptAges(page)).map(({ age, status }) => ({
        pastResume: age > KEPT_SEND_RESUME_MS,
        status,
      }))
    )
    .toEqual(surfaces.map(() => ({ pastResume: true, status: "late" })));
  // The page asks to confirm leaving while it holds a write Dispatch has not confirmed.
  page.on("dialog", (dialog) => void dialog.accept());
  await page.reload();
}

/** The surface's note of its kept write is plain words after the reload. The surface's own Retry
 *  of it is lost, and Stop trying in Pending changes ends that Retry: the note is then the
 *  surface's alert, under its id, in the same words and with its Retry. Answers the alert. */
async function stopOwnRetry(page: Page, surface: KeptSurface): Promise<Locator> {
  const scope = await surface.scope();
  const words = keptWords(surface);
  const note = scope.getByText(words, { exact: true }).locator("..");
  await expect(note).toBeVisible();
  await expect(note).not.toHaveAttribute("role");
  await expect(note).not.toHaveAttribute("data-sr");
  await expect(region(scope, surface.id)).toHaveCount(0);
  await pressLost(page, surface.method, surface.path, () => button(note, RETRY_TEXT).click());
  await stopLateWrite(page);
  const alert = await expectRegion(scope, surface.id, "alert");
  await expect(alert.locator("p")).toHaveText(words);
  await expect(button(alert, RETRY_TEXT)).toBeEnabled();
  return alert;
}

test.use({ viewport: { height: 900, width: READING_PANE_WIDTH } });

test.beforeEach(async () => {
  await createProject({ key: PROJECT, name: "Kept notes" });
});

// SLOW(>=2s): Two writes are lost, the page's clock passes the resume window, then the reload,
// three lost Retries and Dispatch's record of the answer.
test("[sr-ask-answer-kept] [sr-ask-clarification-kept] an answer and a question back a reload kept are plain notes until the card's own Retry of each is lost and stopped, on the open card and on the closed one", async ({
  page,
}) => {
  const asked = await issue("Keep an answer and a question back");
  const [answered, clarified] = await Promise.all([
    createAsk(
      asked.key,
      { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
      asSession()
    ),
    createAsk(asked.key, { question: "Which window?" }, asSession()),
  ]);
  const card = (id: string) =>
    page.getByRole("region", { name: "Conversation" }).getByTestId(`ask-${id}`);
  await page.clock.install();
  await page.goto(`/issues/${asked.key}/conversation`);
  const answer: KeptSurface = {
    id: "sr-ask-answer-kept",
    made: ASK_FORM_WORDS.stopped.answer_done,
    method: "POST",
    path: `/api/v1/asks/${answered.id}/answer`,
    press: async () => {
      await card(answered.id).getByRole("radio", { name: "Ship" }).check();
      await button(card(answered.id), "Answer").click();
    },
    scope: async () => card(answered.id),
    what: ASK_FORM_WORDS.stopped.answer,
  };
  const clarification: KeptSurface = {
    id: "sr-ask-clarification-kept",
    made: ASK_FORM_WORDS.stopped.clarification_done,
    method: "POST",
    path: `/api/v1/issues/${asked.key}/comments`,
    press: () => askBack(card(clarified.id), "Which window should we use?"),
    scope: async () => card(clarified.id),
    what: ASK_FORM_WORDS.stopped.clarification,
  };
  await keepThroughReload(page, [answer, clarification]);
  await stopOwnRetry(page, clarification);
  const stopped = await stopOwnRetry(page, answer);

  // The answer's next Retry reaches Dispatch, which records it, and its answer is lost; every
  // later attempt fails before Dispatch. The card closes into its record, and once that Retry is
  // stopped its note says the closed question's words in place of a Retry.
  const reached = dropFirstAnswer(page, `**${answer.path}`, "POST");
  await button(stopped, RETRY_TEXT).click();
  expect(await reached).toBe(200);
  await expect(card(answered.id)).toContainText(ASK_RECORD_WORDS.answered_by);
  await stopLateWrite(page);
  const closed = await expectRegion(page, answer.id, "alert");
  await expect(closed.locator("p")).toHaveText(
    `${notConfirmedText(answer.what, answer.made)} ${ASK_FORM_WORDS.stopped.closed}`
  );
  await expect(button(closed, RETRY_TEXT)).toHaveCount(0);
});

// SLOW(>=2s): Two Inbox writes are lost, the page's clock passes the resume window, then the
// reload and two lost Retries.
test("[sr-ask-hand-on-kept] [sr-inbox-snooze-kept] a hand-on and a snooze a reload kept are plain notes until each control's own Retry is lost and stopped", async ({
  page,
}) => {
  const target = await issue("Keep a hand-on and a snooze");
  const [handed, snoozed] = await Promise.all([
    createAsk(target.key, { question: "Who owns the mirror?" }, asSession()),
    createAsk(target.key, { question: "When does the window open?" }, asSession()),
  ]);
  await userHeaders("bob");
  await page.clock.install();
  await page.goto("/");
  const handOn: KeptSurface = {
    id: "sr-ask-hand-on-kept",
    made: HAND_ON_STOPPED_WORDS.made,
    method: "PUT",
    path: `/api/v1/asks/${handed.id}/asked-of`,
    press: async () => handTo(await askCard(page, handed.id), "bob"),
    scope: () => askCard(page, handed.id),
    what: HAND_ON_STOPPED_WORDS.what,
  };
  const snooze: KeptSurface = {
    id: "sr-inbox-snooze-kept",
    made: SNOOZE_STOPPED_WORDS.made,
    method: "PUT",
    path: `/api/v1/me/asks/${snoozed.id}/snooze`,
    press: async () =>
      pickFromList(
        listTrigger(
          await askControls(page, snoozed.id),
          `Snooze ${target.key}: ${snoozed.question}`
        ),
        "Tomorrow"
      ),
    scope: async () => {
      await selectRow(page, snoozed.id);
      return inboxPane(page);
    },
    what: SNOOZE_STOPPED_WORDS.snooze,
  };
  await keepThroughReload(page, [handOn, snooze]);
  await stopOwnRetry(page, handOn);
  await stopOwnRetry(page, snooze);
});

// SLOW(>=2s): Two Inbox writes are lost, the page's clock passes the resume window, then the
// reload and two lost Retries.
test("[sr-inbox-approval-kept] [sr-inbox-ask-reply-kept] an Inbox Approve and an ask reply a reload kept are plain notes until each one's own Retry is lost and stopped", async ({
  page,
}) => {
  const target = await issue("Keep an approval and a reply");
  const { ask: approval } = withOpenedAsk(
    await requestApproval(target.primary_artifact_id, {}, asSession())
  );
  const replied = replyRowId(await seedAskThread(target.key, "Open the window?", "Which one?"));
  await page.clock.install();
  await page.goto("/");
  const pane = async (row: string) => {
    await selectRow(page, row);
    return inboxPane(page);
  };
  const approve: KeptSurface = {
    id: "sr-inbox-approval-kept",
    made: APPROVAL_REQUEST_WORDS.made,
    method: "POST",
    path: `/api/v1/asks/${approval.id}/answer`,
    press: async () =>
      button(await askControls(page, approval.id), APPROVAL_REQUEST_WORDS.approve).click(),
    scope: () => pane(approval.id),
    what: APPROVAL_REQUEST_WORDS.what,
  };
  const reply: KeptSurface = {
    id: "sr-inbox-ask-reply-kept",
    made: REPLY_WORDS.made,
    method: "POST",
    path: `/api/v1/issues/${target.key}/comments`,
    press: async () => {
      const thread = await pane(replied);
      await thread.getByLabel("Reply", { exact: true }).fill("The newest window.");
      await button(thread, "Reply").click();
    },
    scope: () => pane(replied),
    what: REPLY_WORDS.what,
  };
  await keepThroughReload(page, [approve, reply]);
  await stopOwnRetry(page, approve);
  await stopOwnRetry(page, reply);
});

// SLOW(>=2s): A dismissal is lost, the page's clock passes the resume window, then the reload and
// a lost Retry.
test("[sr-inbox-dismiss-kept] a dismissal a reload kept is a plain note until the Inbox's own Retry is lost and stopped", async ({
  page,
}) => {
  const target = await issue("Keep a dismissal");
  const root = await seedCommentThread(target.key, "Dismiss this thread", "Read before dismiss.");
  await page.clock.install();
  await page.goto("/?group=none");
  const dismiss: KeptSurface = {
    id: "sr-inbox-dismiss-kept",
    made: DISMISS_MADE,
    method: "POST",
    path: "/api/v1/me/inbox/dismiss",
    press: () =>
      page
        .locator(`[data-inbox-dismiss="${replyRowId(root)}"]`)
        .first()
        .click(),
    scope: async () => page,
    what: dismissalSubject(1, false),
  };
  await keepThroughReload(page, [dismiss]);
  await stopOwnRetry(page, dismiss);
});

// SLOW(>=2s): An Approve is lost, the page's clock passes the resume window, then the reload and a
// lost Retry.
test("[sr-spec-approval-kept] an Approve a reload kept is a plain note in the Spec tab until the chip's own Retry is lost and stopped", async ({
  page,
}) => {
  const target = await issue("Keep an approval in the Spec tab");
  await requestApproval(target.primary_artifact_id, {}, asSession());
  await page.clock.install();
  await page.goto(`/issues/${target.key}/spec`);
  const approve: KeptSurface = {
    id: "sr-spec-approval-kept",
    made: REVIEW_WORDS.made,
    method: "POST",
    path: `/api/v1/artifacts/${target.primary_artifact_id}/reviews`,
    press: () => button(page, "Approve").click(),
    scope: async () => page,
    what: REVIEW_WORDS.what,
  };
  await keepThroughReload(page, [approve]);
  await stopOwnRetry(page, approve);
});

// SLOW(>=2s): A held sign-out holds the Change back, the page's clock passes the resume window,
// then the reload and a lost Retry.
test("[sr-spec-decision-change-refused] a Change a reload ended before it went out is a plain note until the card's own Retry is lost and stopped, then an alert that it may have been posted", async ({
  page,
}) => {
  const target = await issue("Keep a decision's Change");
  const spec = target.primary_artifact_id;
  const title = "Where to store notices";
  const shaped = await blockId(spec, SPEC);
  await editArtifact(
    spec,
    {
      ops: [
        {
          after: "end",
          markdown: `## Decisions\n\n:::decision{#d1 shaped="dispatch://${target.key}/spec#b-${shaped}"}\n### ${title}\n\nChoose the simpler store.\n:::\n`,
          op: "insert",
        },
      ],
      summary: "decided",
    },
    asSession()
  );
  const comments = `/api/v1/issues/${target.key}/comments`;
  await outage(page, `**${comments}`, "POST");
  // Every sign-out request stays held, unanswered, so the session outlives the row.
  const signOuts: Route[] = [];
  await page.route("**/auth/logout", (route) =>
    route.request().method() === "POST" ? void signOuts.push(route) : route.fallback()
  );
  // The page asks to confirm a sign-out, and leaving while it holds a write Dispatch has not
  // confirmed.
  page.on("dialog", (dialog) => void dialog.accept());
  await page.clock.install();
  await page.goto(`/issues/${target.key}/decisions`);
  const decision = page.getByRole("region", { name: "Waiting for your review" });
  await button(decision, DECISION_ACT_WORDS.change).click();
  const form = page.getByRole("form", { name: `Change ${title}` });
  await form.getByRole("textbox").fill("Measure the file store first.");
  // The card offers its own Retry only for a Change a reload ended before any request of it went
  // out. A sign-out that is out holds every other write of its person, so the Change pressed
  // meanwhile waits and sends nothing.
  await button(page, "Sign out").click();
  await expect.poll(() => signOuts.length).toBeGreaterThan(0);
  await button(form, DECISION_ACT_WORDS.send_change).click();
  // The Change is made once its anchor is read, and from then it waits behind the sign-out.
  await expect
    .poll(async () => (await keptAges(page)).map(({ status }) => status))
    .toContain("queued");
  await page.clock.fastForward(KEPT_SEND_RESUME_MS + 1_000);
  // The sign-out is kept as well, out past its deadline.
  await expect
    .poll(async () =>
      (await keptAges(page))
        .map(({ age, status }) => ({ pastResume: age > KEPT_SEND_RESUME_MS, status }))
        .sort((a, b) => a.status.localeCompare(b.status))
    )
    .toEqual([
      { pastResume: true, status: "late" },
      { pastResume: true, status: "queued" },
    ]);
  await page.reload();
  await Promise.all(signOuts.map((route) => route.abort("failed").catch(() => {})));

  const { stopped } = DECISION_ACT_WORDS;
  const words = `${notSentText(stopped.change)} ${sameKeyRetryNote(stopped.change_done)}`;
  const note = decision.getByText(words, { exact: true }).locator("..");
  await expect(note).toBeVisible();
  await expect(note).not.toHaveAttribute("role");
  await expect(note).not.toHaveAttribute("data-sr");
  await expect(region(decision, "sr-spec-decision-change-refused")).toHaveCount(0);
  await pressLost(page, "POST", comments, () => button(note, RETRY_TEXT).click());
  await stopLateWrite(page);
  // Its Retry went out, so the Change may have been posted: the note says so in place of Retry,
  // and its Send change is a new comment.
  const alert = await expectRegion(decision, "sr-spec-decision-change-refused", "alert");
  await expect(alert.locator("p")).toHaveText(DECISION_CHANGE_STOPPED);
  await expect(button(alert, RETRY_TEXT)).toHaveCount(0);
  await expect(button(alert.locator(".."), DECISION_ACT_WORDS.send_change)).toBeEnabled();
});
