/**
 * These rows use Chromium to read the actual Inbox and Ask card live regions after a reader acts.
 * Dispatch supplies the records and reads. The rows control only the outcomes they need to see.
 * @stack real the server's records, reads and keyed writes decide what each Inbox and Ask card
 * region says
 */
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";

import {
  NETWORK_ERROR_MESSAGE,
  REQUEST_DEADLINE_MS,
  requestTimeoutMessage,
} from "../web/src/api/client";
import type { InboxRow } from "../web/src/api/types";
import {
  AGENT_LIST_REFILLING,
  COPIED_TEXT,
  COPY_FAILED_SELECT_TEXT,
  copyFailedText,
  RETRY_TEXT,
  suppliedMessage,
} from "../web/src/components/component-words";
import { CONTROL } from "../web/src/components/control-names";
import { FILE_UPLOADING_TEXT } from "../web/src/features/artifacts/upload-words";
import {
  ASK_CARD_WORDS,
  ASK_DECLINE_WORDS,
  ASK_FORM_WORDS,
  ASK_HAND_ON_WORDS,
} from "../web/src/features/ask-body/ask-body-words";
import {
  composerRefusedText,
  MESSAGE_SENT_TEXT,
} from "../web/src/features/conversation/composer-words";
import { ADDRESS_WORDS, MOVED_SEND_WORDS } from "../web/src/features/conversation/send-words";
import { REF_SEARCH_UNREACHABLE } from "../web/src/features/doc/doc-words";
import {
  APPROVAL_REQUEST_WORDS,
  ASK_REPLY_SUBJECT,
  assignToMeFailed,
  CONVERSATION_LOADING_LABEL,
  composeOutcomesUnreadText,
  DEFINE_ASKING_AGENT,
  definingText,
  INBOX_LOADING_LABEL,
  inboxNotRefreshedText,
  openingText,
  PEOPLE_LIST_FAILED,
  REPLY_FAILED,
  REWRITING_TEXT,
  recipientsReadUnsettled,
  SUBSCRIBERS_FAILED,
  selectionCountText,
  snoozeFailed,
  snoozePendingText,
  THREAD_LOADING_LABEL,
  THREADS_REFUSED_TEXT,
  UNFOLLOW_FAILED,
  UNSUBSCRIBE_FAILED,
} from "../web/src/features/inbox/inbox-words";
import { INBOX_FILTER_FIELDS } from "../web/src/features/refs/page-routes";
import { KEYED_SEND_ATTEMPT_MS, SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import {
  expiredRetryNote,
  KEYED_SEND_LATE_TEXT,
  notConfirmedText,
  pendingRefusedText,
  SAME_ADDRESS_SEND_WORDS,
  SEND_KIND_WORDS,
  STOP_TRYING_LABEL,
  sameKeyRetryNote,
  UNKEYED_RETRY_NOTE,
} from "../web/src/features/writes/write-words";
import { setInterests, setListsState, setLiveSessions } from "./agents";
import {
  createArtifactComment,
  createAsk,
  createIssue,
  createProject,
  createProjectDocument,
  followAsk,
  getArtifact,
  getAsk,
  patchIssue,
  requestApproval,
  userHeaders,
  withOpenedAsk,
} from "./api";
import {
  defineRule,
  definingBlockLink,
  openAskRecipients,
  openSurface,
  pressMenuItem,
  seedProject,
  seedSurface,
  selectWords,
  sendAskBack,
  TESTER,
} from "./ask-card";
import { setModelRules } from "./fake-model-helpers";
import { control, controlRow, listTrigger, pickFromList } from "./filters";
import { handTo } from "./hand-on";
import { drawer, peekTrigger } from "./inbox-drawer";
import { askCard, askControls, inboxPane, inboxRow, selectRow } from "./inbox-pane";
import {
  agentRowId,
  asSession,
  holdReadMarks,
  OTHER_SESSION,
  replyRowId,
  seedAgentThread,
  seedAskThread,
  seedCommentThread,
  sessionActor,
  THREAD_SESSION,
} from "./inbox-threads";
import { openField } from "./inbox-view";
import { answerTo, pendingWrites, runClockUntil } from "./keyed-writes";
import { READING_PANE_WIDTH } from "./reading-pane";
import { openFresh, refPicker } from "./ref-picker";
import { holdPosts, pasteFile, refusePosts, WRITE_REFUSED } from "./sends";
import { setExpanded } from "./settled";
import {
  denyClipboard,
  documentedRegions,
  expectRegion,
  failReferenceSearch,
  region,
} from "./sr-contract";
import { expect, type Locator, type Page, type Route, test } from "./test";

const PROJECT = "SRINBOX";
const SPEC = "The mirror replays one window.";
const tmuxTarget = "dev:4.7";
const session = {
  ...asSession(),
  actor: { ...sessionActor(), origin: { session_title: THREAD_SESSION.title, tmux: tmuxTarget } },
};

const knownRegions = documentedRegions();
type Role = "status" | "alert";

const button = (scope: Page | Locator, name: string | RegExp) =>
  scope.getByRole("button", { exact: true, name });
const reason = suppliedMessage(WRITE_REFUSED.error);

async function sweepLiveRegions(page: Page, state: string, id: string): Promise<void> {
  const regions = await page
    // MountedLiveViews is outside spec v6 R1's source boundary; its DndContext's generated
    // accessibility node is nevertheless a direct child of main.
    .locator(
      ':is([role="status"], [role="alert"], [aria-live], output):not(#main-content > [id^="DndLiveRegion-"][role="status"][aria-live="assertive"])'
    )
    .evaluateAll((elements) =>
      elements.map((element) => ({
        id: element.getAttribute("data-sr"),
        tag: element.tagName,
        inArea:
          element.closest(
            `${location.pathname === "/" ? "#main-content, [data-anchored-panel], " : ""}[data-testid="inbox-drawer"]`
          ) !== null,
        text: element.textContent?.trim().slice(0, 80),
      }))
    );
  expect(
    regions.map((region) => region.id),
    state
  ).toContain(id);
  expect(
    regions.filter(
      ({ id, inArea }) => (inArea || id !== null) && (id === null || !knownRegions.has(id))
    ),
    `${state}: undocumented live regions`
  ).toEqual([]);
}

async function says(page: Page, id: string, text: string, role: Role) {
  await expectRegion(page, id, role, text);
  await sweepLiveRegions(page, `${id}: ${text}`, id);
}

async function loading(page: Page, id: string, label: string) {
  await expect(await expectRegion(page, id, "status")).toHaveAttribute("aria-label", label);
  await sweepLiveRegions(page, `${id}: ${label}`, id);
}

async function alertWithRetry(page: Page, id: string, text: string) {
  const alert = await expectRegion(page, id, "alert");
  await expect(alert.locator("p")).toHaveText(text);
  const retry = button(alert, RETRY_TEXT);
  await expect(retry).toHaveText(RETRY_TEXT);
  await expect(retry).toBeEnabled();
  await sweepLiveRegions(page, `${id}: ${text}`, id);
  return retry;
}

/** A refusal of a write that Pending changes lists: its row there speaks it as the one alert
 *  (`sr-shell-pending-refused`), naming the write `label`, so the surface's own line in `scope`
 *  is plain words - `text` and its Retry, with no role and no `data-sr`. Answers that Retry. */
async function refusalSpokenByPendingChanges(scope: Locator, text: string, label: string) {
  const page = scope.page();
  const line = scope.getByText(text, { exact: true }).locator("..");
  await expect(line).toBeVisible();
  await expect(line).not.toHaveAttribute("role");
  await expect(line).not.toHaveAttribute("data-sr");
  const words = pendingRefusedText(label, WRITE_REFUSED.error);
  // Pending changes keeps a refused write's row after the surface's own Retry of it, so an
  // earlier refusal on the same surface can stand beside this one there.
  const row = region(pendingWrites(page), "sr-shell-pending-refused").filter({ hasText: words });
  await expect(row).toBeVisible();
  await expect(row).toHaveAttribute("role", "alert");
  await expect(row).toHaveText(words);
  await sweepLiveRegions(page, `${label}: ${text}`, "sr-shell-pending-refused");
  const retry = button(line, RETRY_TEXT);
  await expect(retry).toBeEnabled();
  return retry;
}

async function seedIssue(title: string) {
  return createIssue({ project: PROJECT, spec: `${SPEC}\n`, title });
}

async function seedAsk(title: string) {
  const issue = await seedIssue(title);
  const ask = await createAsk(issue.key, { question: `${title}?` }, session);
  return { ask, issue };
}

async function holdGet(page: Page, url: string | RegExp) {
  const held = Promise.withResolvers<void>();
  const received = Promise.withResolvers<void>();
  await page.route(url, async (route) => {
    if (route.request().method() !== "GET") return route.fallback();
    received.resolve();
    await held.promise;
    await route.fallback();
  });
  return { received: received.promise, release: held.resolve };
}

async function refuseWrite(page: Page, method: string, path: string, refusal = WRITE_REFUSED) {
  const pattern = `**${path}`;
  const handler = (route: Route) =>
    route.request().method() === method
      ? route.fulfill({
          json: { code: refusal.code, error: refusal.error },
          status: refusal.status,
        })
      : route.fallback();
  await page.route(pattern, handler);
  return () => page.unroute(pattern, handler);
}

const reasonlessRefusal = { ...WRITE_REFUSED, error: "" };

async function refusedPress(
  page: Page,
  method: string,
  path: string,
  press: () => Promise<unknown>,
  refusal = WRITE_REFUSED
) {
  const restore = await refuseWrite(page, method, path, refusal);
  try {
    const [response] = await Promise.all([answerTo(page, method, path), press()]);
    expect(response.status()).toBe(refusal.status);
  } finally {
    await restore();
  }
}

/** Loses a sent request's answer until the reader stops it from Pending changes, or its key
 *  expires where `end` is what the expiry ends in. The reader stops it with a pointer, or with a
 *  key (`key`) where a pointer press outside the surface would shut it and take its line. */
async function loseWrite(
  page: Page,
  method: string,
  path: string,
  press: () => Promise<void>,
  end: "pointer" | "key" | (() => Promise<unknown>) = "pointer"
) {
  const pattern = `**${path}`;
  const lose = (route: Route) =>
    route.request().method() === method ? route.abort("failed") : route.fallback();
  await page.route(pattern, lose);
  const lost = page.waitForEvent(
    "requestfailed",
    (request) => request.method() === method && new URL(request.url()).pathname === path
  );
  await press();
  await lost;
  if (typeof end === "function") {
    await page.clock.fastForward(IDEMPOTENCY_KEY_TTL_MS + 1_000);
    await runClockUntil(page, end());
  } else {
    await page.clock.fastForward(SEND_DEADLINE_MS + 1_000);
    const stop = button(pendingWrites(page), STOP_TRYING_LABEL);
    await (end === "key" ? stop.press("Enter") : stop.click());
  }
  await page.unroute(pattern, lose);
}

async function inboxAndFilters(page: Page) {
  const { ask } = await seedAsk("Filter by a local value");
  const held = await holdGet(page, /\/api\/v1\/inbox(?:\?|$)/u);
  try {
    await page.goto("/");
    await held.received;
    await loading(page, "sr-inbox-loading", INBOX_LOADING_LABEL);
  } finally {
    held.release();
  }
  await expect(inboxRow(page, ask.id)).toBeVisible();
  await expect(region(page, "sr-inbox-loading")).toHaveCount(0);

  // The field choices are local. An empty search is not a failed read and announces no error.
  for (const field of INBOX_FILTER_FIELDS) {
    const options = await openField(page, field);
    const panel = page.locator("[data-anchored-panel]").filter({ has: options });
    await expect(options.getByRole("option").first()).toBeVisible();
    await panel.getByRole("combobox").fill("zz-no-such-option");
    await expect(panel.getByText(`No matching ${field}.`, { exact: true })).toBeVisible();
    await expect(panel.getByRole("alert")).toHaveCount(0);
    await expect(region(page, "sr-inbox-field-filter-error")).toHaveCount(0);
    await sweepLiveRegions(
      page,
      `local ${field} filter without a matching option`,
      "sr-inbox-held"
    );
    await panel.getByRole("combobox").press("Escape");
    await expect(options).toHaveCount(0);
  }

  await page.route("**/api/v1/users", (route) =>
    route.fulfill({ json: WRITE_REFUSED, status: WRITE_REFUSED.status })
  );
  await openField(page, "assignee");
  await says(page, "sr-inbox-assignee-filter-error", PEOPLE_LIST_FAILED, "alert");
  await page.unroute("**/api/v1/users");
}

async function documentAndApproval(page: Page) {
  await page.clock.install();
  const issue = await seedIssue("Review an Inbox document");
  const artifact = await getArtifact(issue.primary_artifact_id);
  const { ask } = withOpenedAsk(await requestApproval(artifact.id, {}, session));
  const { artifact: document } = await createProjectDocument(PROJECT, {
    content: `${SPEC}\n`,
    name: "Replay notes",
  });
  const root = await createArtifactComment(document.id, {
    anchor: { artifact: document.slug, quote: SPEC },
    body: "Which window?",
  });
  await createArtifactComment(document.id, { body: "The newest one.", reply_to: root.id }, session);

  const documentPath = `**/api/v1/artifacts/${document.id}/text`;
  const approvalPath = `**/api/v1/artifacts/${artifact.id}`;
  const documentRead = await holdGet(page, documentPath);
  const approvalRead = await holdGet(page, approvalPath);
  await holdReadMarks(page);
  await page.goto("/");
  try {
    await selectRow(page, replyRowId(root.id));
    await documentRead.received;
    await loading(page, "sr-inbox-document-loading", openingText(document.name));
  } finally {
    documentRead.release();
  }
  await expect(inboxPane(page).getByText("The newest one.", { exact: true })).toBeVisible();
  try {
    await selectRow(page, ask.id);
    await approvalRead.received;
    await loading(page, "sr-inbox-approval-loading", openingText(artifact.name));
  } finally {
    approvalRead.release();
  }
  const approve = button(inboxPane(page), "Approve");
  const id = "sr-inbox-approval-refused";
  const path = `/api/v1/asks/${ask.id}/answer`;
  const pattern = `**${path}`;
  for (const [refusal, text] of [
    [WRITE_REFUSED, reason],
    [{ ...WRITE_REFUSED, code: "ASK_EDITED", status: 409 }, APPROVAL_REQUEST_WORDS.edited],
  ] as const) {
    (await refusePosts(page, pattern, refusal))();
    const answered = answerTo(page, "POST", path);
    await approve.click();
    expect((await answered).status()).toBe(refusal.status);
    await says(page, id, text, "alert");
    await page.unroute(pattern);
  }
  await refusedPress(page, "POST", path, () => approve.click(), reasonlessRefusal);
  await says(page, id, APPROVAL_REQUEST_WORDS.failed, "alert");
  const keys: (string | undefined)[] = [];
  page.on("request", (request) => {
    if (request.method() === "POST" && new URL(request.url()).pathname === path) {
      keys.push(request.headers()["idempotency-key"]);
    }
  });
  await loseWrite(page, "POST", path, () => approve.click());
  const { made, what } = APPROVAL_REQUEST_WORDS;
  const retry = await alertWithRetry(
    page,
    id,
    `${notConfirmedText(what, made)} ${sameKeyRetryNote(made)}`
  );
  const stoppedKey = keys.at(-1);
  expect(stoppedKey).toEqual(expect.any(String));
  const retried = answerTo(page, "POST", path);
  await retry.click();
  expect((await retried).ok()).toBe(true);
  expect(keys.at(-1), "Retry asks again under the stopped Approve's key").toBe(stoppedKey);
}

/** Uses the real clipboard on success, and refuses both of the clipboard's APIs on failure.
 *  `open` shows a control that a press elsewhere hides, before each press of it. */
async function copies(
  page: Page,
  controls: readonly {
    copy: Locator;
    id: string;
    value: string;
    failed?: string;
    open?: () => Promise<void>;
  }[]
) {
  for (const { copy, id, open, value } of controls) {
    await expect(region(page, id)).toHaveCount(0);
    await open?.();
    await copy.click();
    await says(page, id, COPIED_TEXT, "status");
    expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(value);
  }
  await denyClipboard(page);
  for (const { copy, id, open, value, failed = copyFailedText(value) } of controls) {
    await open?.();
    await copy.click();
    await says(page, id, failed, "status");
  }
}

async function askCopies(page: Page) {
  const { ask, issue } = await seedAsk("Copy an Inbox question");
  const questionRef = `dispatch://${issue.key}/ask/${ask.id}`;
  // This session's details match the labels already drawn on its copy buttons.
  const shown = {
    ...THREAD_SESSION,
    session_id: ASK_CARD_WORDS.copy_id,
    title: ASK_CARD_WORDS.copy_title,
  };
  const sameLabels = await createAsk(
    issue.key,
    { question: "Copy a value the button already shows?" },
    {
      ...asSession(shown),
      actor: { ...sessionActor(shown), origin: { session_title: shown.title } },
    }
  );
  await setLiveSessions([THREAD_SESSION, shown]);
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.goto("/");
  const card = await askCard(page, ask.id);
  const head = await askControls(page, ask.id);
  // The session's copy handles stand in the popover the asker's name opens, portalled out of the
  // card, and a press outside the popover shuts it.
  const popover = page.getByRole("dialog");
  const openAsker = () =>
    setExpanded("the asker's popover", control(card, CONTROL.panelTrigger), "open");
  await copies(page, [
    {
      copy: button(head, `Copy reference ${questionRef}`),
      id: "sr-inbox-reading-ask-copy-reference",
      value: questionRef,
    },
    {
      copy: button(card, `Copy reference ${questionRef}`),
      id: "sr-ask-copy-reference",
      value: questionRef,
    },
    {
      copy: button(popover, `Copy ${ASK_CARD_WORDS.copy_id_what} ${THREAD_SESSION.session_id}`),
      id: "sr-inbox-ask-copy-session-id",
      open: openAsker,
      value: THREAD_SESSION.session_id,
    },
    {
      copy: button(popover, `Copy ${ASK_CARD_WORDS.copy_title_what} ${THREAD_SESSION.title}`),
      id: "sr-inbox-ask-copy-session-title",
      open: openAsker,
      value: THREAD_SESSION.title,
    },
    {
      copy: button(popover, `Copy ${ASK_CARD_WORDS.copy_tmux_what} ${tmuxTarget}`),
      id: "sr-inbox-ask-copy-tmux-target",
      open: openAsker,
      value: tmuxTarget,
      failed: COPY_FAILED_SELECT_TEXT,
    },
  ]);

  const shownCard = await askCard(page, sameLabels.id);
  await shownCard.getByRole("button", { expanded: false, name: shown.title, exact: true }).click();
  for (const [id, label] of [
    ["sr-inbox-ask-copy-session-id", `Copy ${ASK_CARD_WORDS.copy_id_what} ${shown.session_id}`],
    ["sr-inbox-ask-copy-session-title", `Copy ${ASK_CARD_WORDS.copy_title_what} ${shown.title}`],
  ] as const) {
    await button(popover, label).click();
    await says(page, id, COPY_FAILED_SELECT_TEXT, "status");
  }
}

async function threadLoadingAndCopies(page: Page) {
  const issue = await seedIssue("Open a comment thread");
  await setLiveSessions([THREAD_SESSION]);
  const root = await seedCommentThread(issue.key, "Check the window.", "The window is open.");
  const agent = await seedAgentThread({
    body: "Read the mirror.",
    replies: ["The mirror is ready."],
  });
  const commentRef = `dispatch://${issue.key}/comment/${root}`;
  const comments = await holdGet(page, `**/api/v1/issues/${issue.key}/comments`);
  const messages = await holdGet(page, `**/api/v1/agents/${THREAD_SESSION.session_id}/messages`);
  await holdReadMarks(page);
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.goto("/");
  try {
    await selectRow(page, agentRowId(agent));
    await messages.received;
    await loading(page, "sr-inbox-thread-loading", CONVERSATION_LOADING_LABEL);
  } finally {
    messages.release();
  }
  await expect(inboxPane(page).getByText("The mirror is ready.", { exact: true })).toBeVisible();
  try {
    await selectRow(page, replyRowId(root));
    await comments.received;
    await loading(page, "sr-inbox-thread-loading", THREAD_LOADING_LABEL);
  } finally {
    comments.release();
  }
  await expect(inboxPane(page).getByText("The window is open.", { exact: true })).toBeVisible();
  await copies(page, [
    {
      copy: button(inboxRow(page, replyRowId(root)), `Copy reference ${commentRef}`),
      id: "sr-inbox-row-copy-reference",
      value: commentRef,
    },
    {
      copy: button(inboxPane(page), `Copy reference ${commentRef}`),
      id: "sr-inbox-reading-thread-copy-reference",
      value: commentRef,
    },
  ]);
}

async function fileUpload(page: Page) {
  const { ask, issue } = await seedAsk("Attach the rollout notes");
  const upload = await holdPosts(page, `**/api/v1/issues/${issue.key}/artifacts`);
  await page.goto("/");
  const field = (await askCard(page, ask.id)).getByLabel("Your answer");
  await field.fill("See");
  try {
    await pasteFile(field, "window.txt", SPEC);
    await expect.poll(upload.posts).toBe(1);
    await says(page, "sr-inbox-answer-file-uploading", FILE_UPLOADING_TEXT, "status");
  } finally {
    upload.release();
  }
  await expect(field).toHaveValue(`See dispatch://${issue.key}/artifact/window-txt`);
  await expect(region(page, "sr-inbox-answer-file-uploading")).toHaveCount(0);
}

async function subscriberReads(page: Page) {
  const { ask, issue } = await seedAsk("Read the subscribers");
  await setListsState("refilling", { retryAfterSeconds: 1 });
  try {
    await page.goto("/");
    await openAskRecipients(await askCard(page, ask.id));
    await says(page, "sr-ask-agent-list-refilling", AGENT_LIST_REFILLING, "status");
    await expect(region(page, "sr-inbox-subscribers-error")).toHaveCount(0);
  } finally {
    await setListsState("ok");
  }

  await page.route(`**/api/v1/issues/${issue.key}/subscribers`, (route) =>
    route.fulfill({
      json: { code: "ENVOY_UNAVAILABLE", error: "Listener unreachable" },
      status: 503,
    })
  );
  await page.reload();
  await openAskRecipients(await askCard(page, ask.id));
  await alertWithRetry(page, "sr-inbox-subscribers-error", SUBSCRIBERS_FAILED);
  await expect(region(page, "sr-ask-agent-list-refilling")).toHaveCount(0);
}

async function recipientWrites(page: Page) {
  const { ask, issue } = await seedAsk("Remove recipients");
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  await followAsk(ask.id, THREAD_SESSION.session_id, sessionActor());
  await setInterests([
    {
      session_id: OTHER_SESSION.session_id,
      topics: [`notifications.dispatch.issue.${issue.key}.>`],
    },
  ]);
  await page.clock.install();
  await page.goto("/");
  const recipients = await openAskRecipients(await askCard(page, ask.id));
  await expect(recipients.getByRole("heading", { name: /^Reaches 2/ })).toBeVisible();
  for (const { act, list, path, id, failed, what, label } of [
    {
      act: "Unfollow",
      list: "Followers",
      path: `/api/v1/asks/${ask.id}/followers/${THREAD_SESSION.session_id}`,
      id: "sr-inbox-unfollow-refused",
      failed: UNFOLLOW_FAILED,
      what: "the unfollow",
      label: `${THREAD_SESSION.title} taken off this ask`,
    },
    {
      act: "Unsubscribe",
      list: "Via issue subscription",
      path: `/api/v1/issues/${issue.key}/subscribers/${OTHER_SESSION.session_id}`,
      id: "sr-inbox-unsubscribe-refused",
      failed: UNSUBSCRIBE_FAILED,
      what: "the unsubscribe",
      label: `${OTHER_SESSION.title} unsubscribed from ${issue.key}`,
    },
  ]) {
    const removeRefusal = await refuseWrite(page, "DELETE", path);
    await button(recipients.getByRole("list", { name: list }), act).click();
    const response = answerTo(page, "DELETE", path);
    await button(page.getByRole("dialog", { name: act }), "Confirm").click();
    expect((await response).status()).toBe(WRITE_REFUSED.status);
    const retry = await refusalSpokenByPendingChanges(recipients, failed, label);
    await expect(region(page, id)).toHaveCount(0);
    await removeRefusal();
    await loseWrite(page, "DELETE", path, () => retry.click(), "key");
    await alertWithRetry(page, id, `${notConfirmedText(what, "made")} ${UNKEYED_RETRY_NOTE}`);
  }
}

async function referenceFailures(field: Locator, id: string) {
  const page = field.page();
  for (const [outcome, text] of [
    ["unreachable", REF_SEARCH_UNREACHABLE],
    ["refused", reason],
  ] as const) {
    const query = `${id}-${outcome}`;
    const restore = await failReferenceSearch(page, query, outcome);
    await openFresh(field, `[[${query}`);
    await says(page, id, text, "status");
    await field.press("Escape");
    await expect(refPicker(page)).toHaveCount(0);
    await restore();
  }
}

async function replyStates(page: Page) {
  const issue = await seedIssue("Reply to an answered ask");
  const id = await seedAskThread(issue.key, "Open the window?", "Which window?");
  const read = await getAsk(id);
  await page.clock.install();
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.goto("/");
  await selectRow(page, replyRowId(id));
  const pane = inboxPane(page);
  const reply = pane.locator("li[data-reply]").filter({ hasText: "Which window?" });
  const ref = `dispatch://${issue.key}/comment/${read.replies?.[0]?.id}`;
  await copies(page, [
    {
      copy: button(reply, `Copy reference ${ref}`),
      id: "sr-inbox-ask-reply-copy-reference",
      value: ref,
    },
  ]);
  const field = pane.getByLabel("Reply", { exact: true });
  await referenceFailures(field, "sr-inbox-ask-reply-reference-search");
  const path = `/api/v1/issues/${issue.key}/comments`;
  (await refusePosts(page, `**${path}`))();
  await field.fill("The newest window.");
  const response = answerTo(page, "POST", path);
  await button(pane, "Reply").click();
  expect((await response).status()).toBe(WRITE_REFUSED.status);
  const refused = "sr-inbox-ask-reply-refused";
  const retry = await alertWithRetry(page, refused, REPLY_FAILED);
  await page.unroute(`**${path}`);
  const unconfirmed = notConfirmedText(ASK_REPLY_SUBJECT, "posted");
  await loseWrite(page, "POST", path, () => retry.click());
  const stoppedRetry = await alertWithRetry(
    page,
    refused,
    `${unconfirmed} ${sameKeyRetryNote("posted")}`
  );
  await loseWrite(
    page,
    "POST",
    path,
    () => stoppedRetry.click(),
    () => alertWithRetry(page, refused, `${unconfirmed} ${expiredRetryNote("posted")}`)
  );
}

async function assignToMe(page: Page) {
  const { ask, issue } = await seedAsk("Take an unassigned question");
  expect(await patchIssue(issue.key, { assignee: null })).toMatchObject({ assignee: null });

  // The current server resolves every ask to a person. During a rolling deploy an older
  // server can omit waiting_on_person. Preserve the real Inbox read apart from that field.
  await page.route(/\/api\/v1\/inbox(?:\?|$)/u, async (route) => {
    const response = await route.fetch();
    const rows = (await response.json()) as InboxRow[];
    expect(rows.find((row) => row.id === ask.id)).toMatchObject({ waiting_on_person: "alice" });
    await route.fulfill({
      response,
      json: rows.map((row) => (row.id === ask.id ? { ...row, waiting_on_person: undefined } : row)),
    });
  });

  await page.goto("/?assignee=everyone");
  const head = await askControls(page, ask.id);
  const assign = button(head, `Assign ${issue.key} to me`);
  const path = `/api/v1/issues/${issue.key}`;
  const id = "sr-inbox-assign-to-me-refused";
  await refusedPress(page, "PATCH", path, () => assign.click());
  const retry = await alertWithRetry(page, id, reason);
  await refusedPress(page, "PATCH", path, () => retry.click(), reasonlessRefusal);
  await alertWithRetry(page, id, assignToMeFailed(issue.key));
}

async function askWrites(page: Page) {
  const { ask, issue } = await seedAsk("Move this rollout question");
  await userHeaders("bob");
  await page.clock.install();
  await page.goto("/");
  const card = await askCard(page, ask.id);
  const head = await askControls(page, ask.id);
  const snoozeLabel = `${issue.key}: ${ask.question}`;
  const snooze = listTrigger(head, `Snooze ${snoozeLabel}`);

  for (const { method, path, press, id, fallback } of [
    {
      method: "PUT",
      path: `/api/v1/me/asks/${ask.id}/snooze`,
      press: () => pickFromList(snooze, "Tomorrow"),
      id: "sr-inbox-snooze-refused",
      fallback: snoozeFailed(snoozeLabel),
    },
    {
      method: "PUT",
      path: `/api/v1/asks/${ask.id}/asked-of`,
      press: () => handTo(card, "bob"),
      id: "sr-ask-hand-on-refused",
      fallback: ASK_HAND_ON_WORDS.failed,
    },
  ]) {
    await refusedPress(page, method, path, press);
    const retry = await alertWithRetry(page, id, reason);
    await refusedPress(page, method, path, () => retry.click(), reasonlessRefusal);
    await alertWithRetry(page, id, fallback);
  }

  const field = card.getByLabel("Your answer");
  await referenceFailures(field, "sr-ask-answer-reference-search");
  const clarificationPath = `/api/v1/issues/${issue.key}/comments`;
  (await refusePosts(page, `**${clarificationPath}`))();
  await field.fill("Which window should we use?");
  const clarified = answerTo(page, "POST", clarificationPath);
  await sendAskBack(card);
  expect((await clarified).status()).toBe(WRITE_REFUSED.status);
  const clarification = "sr-ask-clarification-refused";
  const retry = await alertWithRetry(page, clarification, ASK_FORM_WORDS.clarification_failed);
  await page.unroute(`**${clarificationPath}`);
  const unconfirmed = notConfirmedText("your clarification", "sent");
  await loseWrite(page, "POST", clarificationPath, () => retry.click());
  const stoppedRetry = await alertWithRetry(
    page,
    clarification,
    `${unconfirmed} ${sameKeyRetryNote("sent")}`
  );
  await loseWrite(
    page,
    "POST",
    clarificationPath,
    () => stoppedRetry.click(),
    () => alertWithRetry(page, clarification, `${unconfirmed} ${expiredRetryNote("sent")}`)
  );

  const decline = ASK_DECLINE_WORDS.decline;
  await pressMenuItem(card, "decline");
  const dialog = page.getByRole("dialog", { name: decline });
  const note = dialog.getByLabel(ASK_DECLINE_WORDS.note);
  await referenceFailures(note, "sr-ask-decline-reference-search");
  const declinePath = `/api/v1/asks/${ask.id}/decline`;
  (await refusePosts(page, `**${declinePath}`))();
  await note.fill("I did not read the rollout notes.");
  const declined = answerTo(page, "POST", declinePath);
  await button(dialog, decline).click();
  expect((await declined).status()).toBe(WRITE_REFUSED.status);
  const refusal = "sr-ask-decline-refused";
  await says(page, refusal, reason, "alert");
  await page.unroute(`**${declinePath}`);
  await refusedPress(
    page,
    "POST",
    declinePath,
    () => button(dialog, decline).click(),
    reasonlessRefusal
  );
  await says(page, refusal, ASK_DECLINE_WORDS.failed, "alert");
  await loseWrite(page, "POST", declinePath, () => button(dialog, decline).click());
  const { what, done } = ASK_DECLINE_WORDS.stopped;
  await says(page, refusal, `${notConfirmedText(what, done)} ${ASK_DECLINE_WORDS.again}`, "alert");
}

async function threadReadWrite(page: Page) {
  const issue = await seedIssue("Mark a thread read");
  const root = await seedCommentThread(issue.key, "Check the lease.", "The lease is active.");
  await page.clock.install();
  await page.goto("/agents");
  await peekTrigger(page).click();
  const row = drawer(page).locator(`[data-inbox-row="${replyRowId(root)}"]`);
  const path = `/api/v1/me/threads/${root}/read`;
  const unroute = await refuseWrite(page, "PUT", path);
  const marked = answerTo(page, "PUT", path);
  await button(row, "Mark read").click();
  expect((await marked).status()).toBe(WRITE_REFUSED.status);
  const id = "sr-inbox-thread-read-refused";
  const retry = await refusalSpokenByPendingChanges(row, reason, "Thread marked read");
  await expect(region(page, id)).toHaveCount(0);
  await unroute();
  await loseWrite(page, "PUT", path, () => retry.click());
  await alertWithRetry(
    page,
    id,
    `${notConfirmedText("this thread's read mark", "saved")} ${UNKEYED_RETRY_NOTE}`
  );
}

test.use({ viewport: { height: 900, width: READING_PANE_WIDTH } });

test.beforeEach(async () => {
  await createProject({ key: PROJECT, name: "Inbox contract" });
});

// SLOW(>=2s): Opens five filter panels and waits out the failed people read's retries.
test("Inbox loading and filters [sr-inbox-loading] [sr-inbox-field-filter-error] [sr-inbox-assignee-filter-error]", async ({
  page,
}) => {
  await inboxAndFilters(page);
});

// SLOW(>=2s): Seeds two documents, opens both, then refuses and stops approval writes.
test("Inbox document and approval reads and refusals [sr-inbox-document-loading] [sr-inbox-approval-loading] [sr-inbox-approval-refused]", async ({
  page,
}) => {
  await documentAndApproval(page);
});

// SLOW(>=2s): Opens the author disclosure and presses five copy controls twice.
test("Ask reference and session copies [sr-inbox-reading-ask-copy-reference] [sr-ask-copy-reference] [sr-inbox-ask-copy-session-id] [sr-inbox-ask-copy-session-title] [sr-inbox-ask-copy-tmux-target]", async ({
  page,
}) => {
  await askCopies(page);
});

// SLOW(>=2s): Seeds two types of thread, opens both, then copies from the list and pane.
test("Inbox thread loading and copies [sr-inbox-thread-loading] [sr-inbox-row-copy-reference] [sr-inbox-reading-thread-copy-reference]", async ({
  page,
}) => {
  await threadLoadingAndCopies(page);
});

// SLOW(>=2s): Opens a question and uploads an answer attachment through Dispatch.
test("Inbox answer file upload [sr-inbox-answer-file-uploading]", async ({ page }) => {
  await fileUpload(page);
});

// SLOW(>=2s): The refilling response asks the client to wait before each retry.
test("Ask recipients read refuses or refills [sr-inbox-subscribers-error] [sr-ask-agent-list-refilling]", async ({
  page,
}) => {
  await subscriberReads(page);
});

// SLOW(>=2s): Opens both confirmation dialogs and refuses and stops their writes.
test("Ask recipient removals are refused [sr-inbox-unfollow-refused] [sr-inbox-unsubscribe-refused]", async ({
  page,
}) => {
  await recipientWrites(page);
});

// SLOW(>=2s): Unfollow on the real stack, then wait for the paused refresh's hold to expire.
test("[sr-inbox-recipients-unsettled] a paused read after Unfollow explains why recipients are not current", async ({
  context,
  page,
}) => {
  const { ask } = await seedAsk("Refresh the recipients");
  await setLiveSessions([THREAD_SESSION]);
  await followAsk(ask.id, THREAD_SESSION.session_id, sessionActor());
  await page.clock.install();
  await page.goto("/");
  const recipients = await openAskRecipients(await askCard(page, ask.id));
  await button(recipients.getByRole("list", { name: "Followers" }), "Unfollow").click();
  const path = `/api/v1/asks/${ask.id}/followers/${THREAD_SESSION.session_id}`;
  await page.route(`**${path}`, async (route) => {
    if (route.request().method() !== "DELETE") return route.fallback();
    const response = await route.fetch();
    await context.setOffline(true);
    await route.fulfill({ response });
  });
  try {
    const answer = answerTo(page, "DELETE", path);
    await button(page.getByRole("dialog", { name: "Unfollow" }), "Confirm").click();
    const response = await answer;
    expect(response.ok()).toBe(true);
    await response.finished();
    await page.clock.fastForward(REQUEST_DEADLINE_MS + 1_000);
    await runClockUntil(
      page,
      says(
        page,
        "sr-inbox-recipients-unsettled",
        recipientsReadUnsettled(NETWORK_ERROR_MESSAGE),
        "alert"
      )
    );
  } finally {
    await context.setOffline(false);
  }
});

// SLOW(>=2s): Seeds an answered ask and a reply, then exercises reference search and reply writes.
test("Inbox reply copy, search and refusal [sr-inbox-ask-reply-copy-reference] [sr-inbox-ask-reply-reference-search] [sr-inbox-ask-reply-refused]", async ({
  page,
}) => {
  await replyStates(page);
});

test("Inbox Assign to me refusal on an older read [sr-inbox-assign-to-me-refused]", async ({
  page,
}) => {
  await assignToMe(page);
});

// SLOW(>=2s): Exercises two reference pickers and four types of write from one Ask card.
test("Ask card searches and refused writes [sr-inbox-snooze-refused] [sr-ask-hand-on-refused] [sr-ask-answer-reference-search] [sr-ask-clarification-refused] [sr-ask-decline-reference-search] [sr-ask-decline-refused]", async ({
  page,
}) => {
  await askWrites(page);
});

// SLOW(>=2s): Open an Inbox ask and wait for the menu's people list to report a refused read.
test("[sr-ask-hand-on-people-error] a failed people read speaks in the card menu's people list", async ({
  page,
}) => {
  const { ask } = await seedAsk("Hand on this question");
  await page.route("**/api/v1/users", (route) =>
    route.fulfill({ json: WRITE_REFUSED, status: WRITE_REFUSED.status })
  );
  await page.goto("/");
  const card = await askCard(page, ask.id);
  await pressMenuItem(card, "hand-on");
  const picker = page.getByRole("dialog", { name: ASK_HAND_ON_WORDS.hand_to });
  await expectRegion(picker, "sr-ask-hand-on-people-error", "alert", PEOPLE_LIST_FAILED);
  await sweepLiveRegions(page, `card menu: ${PEOPLE_LIST_FAILED}`, "sr-ask-hand-on-people-error");
});

// SLOW(>=2s): Open an Inbox ask, hold a snooze request, and wait for its decision to clear the status.
test("[sr-inbox-snooze-pending] the row speaks while Snooze is out and clears after the answer", async ({
  page,
}) => {
  const { ask, issue } = await seedAsk("Snooze this question");
  await page.goto("/");
  const head = await askControls(page, ask.id);
  const label = `${issue.key}: ${ask.question}`;
  const snooze = listTrigger(head, `Snooze ${label}`);
  const path = `/api/v1/me/asks/${ask.id}/snooze`;
  const held = Promise.withResolvers<void>();
  const received = Promise.withResolvers<void>();
  const refuse = async (route: Route) => {
    if (route.request().method() !== "PUT") return route.fallback();
    received.resolve();
    await held.promise;
    return route.fulfill({ json: WRITE_REFUSED, status: WRITE_REFUSED.status });
  };
  await page.route(`**${path}`, refuse);
  const pending = region(head, "sr-inbox-snooze-pending");
  await expect(pending).toBeEmpty();
  try {
    await pickFromList(snooze, "Tomorrow");
    await received.promise;
    await expect(pending).toHaveAttribute("role", "status");
    await expect(pending).toHaveText(snoozePendingText("Snoozing", label));
    held.resolve();
    await expectRegion(head, "sr-inbox-snooze-refused", "alert");
    await expect(pending).toBeEmpty();
  } finally {
    held.resolve();
    await page.unroute(`**${path}`, refuse);
  }
});

// SLOW(>=2s): Opens the Inbox drawer, refuses a mark and stops its retry.
test("Inbox thread read-mark refusal [sr-inbox-thread-read-refused]", async ({ page }) => {
  await threadReadWrite(page);
});

// SLOW(>=2s): Marks two rows, then waits out the refused thread read's retries.
test("Inbox selection count and refused thread read [sr-inbox-selection-count] [sr-inbox-threads-refused]", async ({
  page,
}) => {
  const { ask: first } = await seedAsk("Check the database");
  const { ask: second } = await seedAsk("Review the API");
  await page.goto("/");
  const count = region(page, "sr-inbox-selection-count");
  await expect(count).toHaveAttribute("role", "status");
  await expect(count).toBeEmpty();
  await inboxRow(page, first.id).getByRole("checkbox").check();
  await says(page, "sr-inbox-selection-count", selectionCountText(1), "status");
  await inboxRow(page, second.id).getByRole("checkbox").check();
  await says(page, "sr-inbox-selection-count", selectionCountText(2), "status");

  await page.route(
    (url) => url.pathname === "/api/v1/me/replies",
    (route) => route.fulfill({ json: { code: "TEST_REFUSED", error: "test refusal" }, status: 500 })
  );
  await page.reload();
  await says(page, "sr-inbox-threads-refused", THREADS_REFUSED_TEXT, "alert");
});

const DEFINED_WORDS = "flip audit";

// SLOW(>=2s): Holds a definition and a rewrite of an Inbox ask while each says it is running.
test("Ask card Define and Rewrite say they are running [sr-inbox-define-defining] [sr-inbox-define-asking-agent] [sr-inbox-ask-rewriting]", async ({
  page,
}) => {
  await seedProject();
  const seeded = await seedSurface("reading pane");
  await setLiveSessions([TESTER]);
  const { link } = await definingBlockLink(seeded);
  await setModelRules([
    defineRule(DEFINED_WORDS, "The check of each ledger row against its mirror.", [link]),
  ]);
  const hand = await openSurface(page, "reading pane", seeded);
  const defining = await holdPosts(page, "**/api/v1/definitions");
  try {
    await hand.grab();
    await selectWords(hand.question, DEFINED_WORDS);
    await page.keyboard.press("d");
    await expect.poll(defining.posts).toBe(1);
    await loading(page, "sr-inbox-define-defining", definingText(DEFINED_WORDS));
    await expect(region(page, "sr-inbox-define-defining")).toHaveText(definingText(DEFINED_WORDS));
  } finally {
    defining.release();
  }
  await loading(page, "sr-inbox-define-asking-agent", DEFINE_ASKING_AGENT);
  await page.keyboard.press("Escape");
  await expect(region(page, "sr-inbox-define-asking-agent")).toHaveCount(0);

  const rewriting = await holdPosts(page, `**/api/v1/asks/${seeded.askId}/rewrites`);
  try {
    await hand.grab();
    await page.keyboard.press("r");
    await expect.poll(rewriting.posts).toBe(1);
    await says(page, "sr-inbox-ask-rewriting", REWRITING_TEXT, "status");
  } finally {
    rewriting.release();
  }
});

/** Holds every read of the Inbox's lists from here on, until the answer this hands back is
 *  called: what a send waits on after it lands. */
async function holdInboxReads(page: Page): Promise<() => Promise<void>> {
  const held = Promise.withResolvers<void>();
  const lists = (url: URL) =>
    url.pathname === "/api/v1/inbox" || url.pathname === "/api/v1/me/replies";
  const hold = async (route: Route) => {
    if (route.request().method() !== "GET") return route.fallback();
    await held.promise;
    await route.fallback().catch(() => undefined);
  };
  await page.route(lists, hold);
  return async () => {
    held.resolve();
    await page.unroute(lists, hold);
  };
}

/** Runs the page's clock past the bound of the Inbox's read after a send, and reads `id`'s
 *  alert that the Inbox has not refreshed. */
async function notRefreshed(page: Page, id: string) {
  await page.clock.fastForward(REQUEST_DEADLINE_MS + 1_000);
  await runClockUntil(
    page,
    says(page, id, inboxNotRefreshedText(requestTimeoutMessage(REQUEST_DEADLINE_MS)), "alert")
  );
}

// SLOW(>=2s): Sends a thread reply, an ask reply and an answer, each while the Inbox's read is held.
test("Inbox sends say when the Inbox has not refreshed [sr-inbox-thread-reply-sent] [sr-inbox-thread-reply-not-refreshed] [sr-inbox-ask-reply-not-refreshed] [sr-inbox-answer-not-refreshed]", async ({
  page,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  const agent = await seedAgentThread({
    body: "Is the mirror caught up?",
    replies: ["Caught up."],
  });
  const issue = await seedIssue("Reply while the Inbox read is held");
  const thread = await seedAskThread(issue.key, "Open the window?", "Which window?");
  const { ask } = await seedAsk("Check the rollout policy");
  await holdReadMarks(page);
  await page.clock.install();
  await page.goto("/");
  const pane = inboxPane(page);

  await selectRow(page, agentRowId(agent));
  await expect(pane.getByText("Caught up.", { exact: true })).toBeVisible();
  let release = await holdInboxReads(page);
  await pane.getByRole("textbox", { name: "Comment" }).fill("Hold the mirror for an hour.");
  await button(pane, "Send").click();
  await says(page, "sr-inbox-thread-reply-sent", MESSAGE_SENT_TEXT, "status");
  await notRefreshed(page, "sr-inbox-thread-reply-not-refreshed");
  await release();

  await selectRow(page, replyRowId(thread));
  await expect(pane.getByText("Which window?", { exact: true })).toBeVisible();
  release = await holdInboxReads(page);
  await pane.getByLabel("Reply", { exact: true }).fill("The east window.");
  await button(pane, "Reply").click();
  await notRefreshed(page, "sr-inbox-ask-reply-not-refreshed");
  await release();

  const card = await askCard(page, ask.id);
  release = await holdInboxReads(page);
  await card.getByLabel("Your answer").fill("Ship it.");
  await button(card, "Answer").click();
  await notRefreshed(page, "sr-inbox-answer-not-refreshed");
  await release();
});

/** Opens Compose from the Inbox's control row and picks `titles` as its recipients. */
async function openCompose(page: Page, titles: readonly string[]): Promise<Locator> {
  await controlRow(page).getByRole("button", { exact: true, name: "New message" }).click();
  const dialog = page.getByRole("dialog", { name: "New message" });
  await dialog.getByRole("button", { name: /^Recipients/ }).click();
  const list = page.getByRole("listbox", { name: "Recipients options" });
  for (const title of titles) {
    const option = list.getByRole("option", { exact: true, name: title });
    await expect(option).toBeVisible({ timeout: 30_000 });
    await option.click();
  }
  await page.keyboard.press("Escape");
  await expect(list).toHaveCount(0);
  return dialog;
}

/** Presses `send` in Compose while a hold keeps its request (`posts`, the hold's count of the
 *  requests it holds), and stops it past the deadline, so the send ends without Dispatch's
 *  verdict. */
async function stopComposeSend(dialog: Locator, send: Locator, posts: () => number) {
  const page = dialog.page();
  const before = posts();
  await send.click();
  await expect.poll(posts).toBeGreaterThan(before);
  await page.clock.fastForward(SEND_DEADLINE_MS + 1_000);
  await button(dialog, STOP_TRYING_LABEL).click();
  // Stop trying lets an attempt that may already have reached Dispatch finish or time out.
  await page.clock.fastForward(KEYED_SEND_ATTEMPT_MS);
}

// SLOW(>=2s): Holds, stops, refuses and lands a send to two agents, then refuses the outcomes' read.
test("Compose speaks for a send to two agents [sr-inbox-compose-late] [sr-inbox-compose-refused] [sr-inbox-compose-outcomes-unread]", async ({
  page,
}) => {
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  await page.clock.install();
  await page.goto("/");
  const dialog = await openCompose(page, [THREAD_SESSION.title, OTHER_SESSION.title]);
  await dialog.getByRole("textbox", { name: "Broadcast message" }).fill("Release at noon.");
  const send = dialog.getByRole("button", { name: "Send to 2" });
  const pattern = "**/api/v1/broadcasts";
  const held = await holdPosts(page, pattern);
  await send.click();
  await expect.poll(held.posts).toBe(1);
  await page.clock.fastForward(SEND_DEADLINE_MS + 1_000);
  await expectRegion(dialog, "sr-inbox-compose-late", "status", KEYED_SEND_LATE_TEXT);
  await button(dialog, STOP_TRYING_LABEL).click();
  await page.clock.fastForward(KEYED_SEND_ATTEMPT_MS);
  const { made, what } = SEND_KIND_WORDS.message;
  await expectRegion(
    dialog,
    "sr-inbox-compose-refused",
    "alert",
    `${notConfirmedText(what, made)} ${sameKeyRetryNote(made)}`
  );
  await held.settled();
  held.release();
  await page.unroute(pattern);

  (await refusePosts(page, pattern))();
  await send.click();
  await expectRegion(
    dialog,
    "sr-inbox-compose-refused",
    "alert",
    composerRefusedText(WRITE_REFUSED.error)
  );
  await page.unroute(pattern);

  await page.route("**/api/v1/broadcasts/*", (route) =>
    route.request().method() === "GET"
      ? route.fulfill({ json: WRITE_REFUSED, status: WRITE_REFUSED.status })
      : route.fallback()
  );
  await send.click();
  const unread = await runClockUntil(
    page,
    expectRegion(dialog, "sr-inbox-compose-outcomes-unread", "alert")
  );
  await expect(unread.locator("p")).toHaveText(composeOutcomesUnreadText(WRITE_REFUSED.error));
  await expect(button(unread, RETRY_TEXT)).toBeEnabled();
});

// SLOW(>=2s): Stops two sends to one agent, then carries the draft to an issue.
test("Compose names the earlier sends it has not confirmed [sr-inbox-compose-earlier-send] [sr-inbox-compose-moved-send]", async ({
  page,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  const issue = await seedIssue("Carry a stopped message to an issue");
  await page.clock.install();
  await page.goto("/");
  const dialog = await openCompose(page, [THREAD_SESSION.title]);
  const field = dialog.getByRole("textbox", { name: "Comment" });
  const send = dialog.getByRole("button", { exact: true, name: "Send" });
  const held = await holdPosts(page, `**/api/v1/agents/${THREAD_SESSION.session_id}/messages`);
  const first = "Rebuild the cache before noon.";
  try {
    await field.fill(first);
    await stopComposeSend(dialog, send, held.posts);
    await expectRegion(dialog, "sr-spec-composer-send-refused", "alert");
    await field.fill("Rebuild the cache after noon.");
    await stopComposeSend(dialog, send, held.posts);
    const { noun, made } = SEND_KIND_WORDS.message;
    const { expired, lead, recovery, twice, underKey } = SAME_ADDRESS_SEND_WORDS;
    const earlier = await expectRegion(dialog, "sr-inbox-compose-earlier-send", "status");
    await expect(earlier.locator("p")).toHaveText([
      lead,
      first,
      `${underKey(noun)} ${twice.message} ${recovery.before}${recovery.session}.`,
    ]);
    await expect(earlier).not.toContainText(expired(noun));

    await dialog.getByRole("button", { name: /^Choose issue/ }).click();
    await page
      .getByRole("listbox", { name: "Issue options" })
      .getByRole("option", { exact: true, name: `${issue.key} · ${issue.title}` })
      .click();
    await expectRegion(
      dialog,
      "sr-inbox-compose-moved-send",
      "status",
      `${notConfirmedText(`${MOVED_SEND_WORDS.what(noun)}${ADDRESS_WORDS.direct}`, MOVED_SEND_WORDS.made(made))} ${MOVED_SEND_WORDS.anew}`
    );
  } finally {
    held.release();
  }
});
