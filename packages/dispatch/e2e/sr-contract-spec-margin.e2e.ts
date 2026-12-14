/**
 * The server keeps the document marks, thread changes, decision reviews and keyed writes that
 * drive these live regions. A row controls only an answer it needs to delay, refuse or lose.
 * @stack real the server keeps the document marks, thread changes, decision reviews and keyed
 * writes these regions speak of
 */
import { IDEMPOTENCY_KEY_COMMITTED } from "@legion/contracts";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import {
  COPIED_TEXT,
  copyFailedText,
  RETRY_TEXT,
  suppliedMessage,
} from "../web/src/components/component-words";
import { FILE_UPLOADING_TEXT } from "../web/src/features/artifacts/upload-words";
import {
  CHANGED_EDIT_LEAD,
  COMPOSER_WORDS,
  composerRefusedText,
  DISCARD_DRAFT_WORDS,
  EDIT_READ_FAILED,
  GONE_REPLY_WORDS,
  KEPT_EDIT_WORDS,
  KEPT_MESSAGE_WORDS,
  KEPT_REPLY_STOPPED,
  KEPT_REPLY_WORDS,
  keptDraftLead,
  OFFER_LABELS,
  REPLACEMENT_LEAD,
  uploadLandedElsewhereText,
  uploadPastedElsewhereText,
} from "../web/src/features/conversation/composer-words";
import { ADDRESS_WORDS } from "../web/src/features/conversation/send-words";
import {
  DECISION_CHANGE_STOPPED,
  decisionKeepStopped,
} from "../web/src/features/decision-card/decision-card-words";
import { REF_SEARCH_UNREACHABLE } from "../web/src/features/doc/doc-words";
import { ANSWER_LINES, CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { COMPOSER_ANSWER_WORDS as OUTLINE } from "../web/src/features/issue-page/page-words-l";
import {
  DELETED_EDIT_WORDS,
  KIND_SWITCH_REFUSALS,
  MARGIN_ASKS_FAILED,
  MARGIN_COMMENTS_FAILED,
  MARGIN_LOAD_FAILED,
  MARGIN_SAVING,
  marginKeptDraftLead,
  SELECT_AFTER_SENDING,
} from "../web/src/features/margin/margin-words";
import { buildDispatchReference } from "../web/src/features/refs/routes";
import { SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import { KEPT_SEND_RESUME_MS } from "../web/src/features/writes/write-storage";
import {
  expiredRetryNote,
  KEY_HOURS,
  notConfirmedText,
  SEND_KIND_WORDS,
  STOP_TRYING_LABEL,
  sameKeyRetryNote,
} from "../web/src/features/writes/write-words";
import { agentRow, openAgents, plannerSession, seedAgents } from "./agents";
import {
  createAgentMessage,
  createComment,
  createIssue,
  createMessage,
  createProject,
  deleteComment,
  deleteMessage,
  editArtifact,
  editComment,
} from "./api";
import {
  barAction,
  blockId,
  composer,
  deleteEditorText,
  documentEditor,
  marginCard,
  openSpec,
  selectEditorText,
} from "./editor";
import { asSession } from "./inbox-threads";
import { gotoIssue, openDetails } from "./issue-page";
import { blockNode, focusRow } from "./issue-page-g";
import {
  composerField,
  composerForm,
  composerKind,
  composer as outlineBox,
  STATEMENT_BLOCKS,
  seedStatements,
} from "./issue-page-l";
import { focusedNodeFacts } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { pendingWrites, runClockUntil, tabEntries } from "./keyed-writes";
import { openFresh } from "./ref-picker";
import { holdPosts, pastePicture, refusePosts, WRITE_REFUSED } from "./sends";
import {
  denyClipboard,
  documentedRegions,
  expectRegion,
  failReferenceSearch,
  region,
} from "./sr-contract";
import { expect, type Locator, type Page, type Route, test } from "./test";
import { asUser } from "./users";

const PROJECT = "SRMARGIN";
const SPEC = "The quick brown fox.";
const TITLE = "Store notices in a table";
const REASON = suppliedMessage(WRITE_REFUSED.error);
// MountedLiveViews is outside spec v6 R1's source boundary, though its DndContext's generated
// accessibility node is a direct child of main.
const REGION_SELECTOR =
  ':is([role="status"], [role="alert"], [aria-live], output):not(#main-content > [id^="DndLiveRegion-"][role="status"][aria-live="assertive"])';
const knownRegions = documentedRegions();
const button = (scope: Page | Locator, name: string) =>
  scope.getByRole("button", { exact: true, name });
const routeFor = (issue: string, collection: string) => `**/api/v1/issues/${issue}/${collection}`;
const refusal = (route: Route) =>
  route.fulfill({ json: WRITE_REFUSED, status: WRITE_REFUSED.status });

async function sweepLiveRegions(scope: Page | Locator): Promise<void> {
  const regions = await scope.locator(REGION_SELECTOR).evaluateAll((elements) =>
    elements.map((element) => ({
      id: element.getAttribute("data-sr"),
      element: element.tagName,
      text: element.textContent?.trim().slice(0, 100),
    }))
  );
  expect(regions, "mounted live regions").not.toHaveLength(0);
  expect(
    regions.filter(({ id }) => id === null || !knownRegions.has(id)),
    "undocumented live regions"
  ).toEqual([]);
}

function live(scope: Page | Locator, id: string, role: "status" | "alert") {
  return expectRegion(scope, `sr-spec-${id}`, role);
}

// Only the shared composer, not the rest of the opt-in outline or Agents page, is in the contract.
async function says(scope: Page | Locator, id: string, role: "status" | "alert", words: string) {
  await expectRegion(scope, `sr-spec-${id}`, role, words);
  await sweepLiveRegions(scope);
}

async function queryError(scope: Page | Locator, id: string, words: string, retry = true) {
  const alert = await live(scope, id, "alert");
  await expect(alert.locator("p")).toHaveText(words);
  if (retry) await expect(button(alert, RETRY_TEXT)).toBeVisible();
  else await expect(alert.getByRole("button")).toHaveCount(0);
  await sweepLiveRegions(scope);
}

async function seed(title: string, spec = SPEC) {
  await createProject({ key: PROJECT, name: "Spec margin contract" });
  return createIssue({ project: PROJECT, spec, title });
}

async function seedThread(title: string) {
  const issue = await seed(title);
  const root = await createComment(
    issue.key,
    { anchor: { artifact: "spec", quote: "brown" }, body: "Read this note." },
    { login: "alice" }
  );
  return { issue, root };
}

async function openThread(page: Page, id: string) {
  const card = marginCard(page, id);
  await card.getByRole("button", { expanded: false }).click();
  await expect(card).toHaveAttribute("aria-expanded", "true");
  return card;
}

async function composeOn(
  page: Page,
  text: string,
  kind: "Comment" | "Suggest" | "Ask" = "Comment"
) {
  await selectEditorText(page, text);
  await barAction(page, kind);
  const form = composer(page);
  await expect(form.locator("fieldset > blockquote")).toHaveText(text);
  return form;
}

async function stop(page: Page) {
  await page.clock.fastForward(SEND_DEADLINE_MS + 1_000);
  await button(pendingWrites(page), STOP_TRYING_LABEL).click();
}

async function losePost(page: Page, path: RegExp, press: () => Promise<unknown>) {
  await page.route(path, (route) =>
    route.request().method() === "POST" ? route.abort("failed") : route.fallback()
  );
  await Promise.all([
    page.waitForEvent(
      "requestfailed",
      (request) => request.method() === "POST" && path.test(new URL(request.url()).pathname)
    ),
    press(),
  ]);
}

async function failSearch(
  scope: Page | Locator,
  field: Locator,
  id: string,
  fallback = REF_SEARCH_UNREACHABLE
) {
  const page = field.page();
  for (const [suffix, expected] of [
    ["down", fallback],
    ["refused", REASON],
  ] as const) {
    const query = `contract-${id}-${suffix}`;
    const restore = await failReferenceSearch(
      page,
      query,
      suffix === "down" ? "unreachable" : "refused"
    );
    await openFresh(field, `[[${query}`);
    await runClockUntil(page, says(scope, id, "status", expected));
    await field.press("Escape");
    await expect(region(scope, `sr-spec-${id}`)).toHaveCount(0);
    await field.fill("");
    await restore();
  }
}

async function openOutline(page: Page, key: string) {
  await withIssuePage(page.context(), "alice");
  await gotoIssue(page, `/issues/${key}/conversation`);
  await expect(composerField(page)).toBeEditable();
  return outlineBox(page);
}

test.use({ viewport: { height: 900, width: 1440 } });

// SLOW(>=2s): Opens a connected document, starts a held send and makes a second selection.
test("A second selection waits for the margin send [sr-spec-margin-send-pending] [sr-spec-composer-send-refused] [sr-spec-composer-send-late]", async ({
  page,
}) => {
  const issue = await seed("Hold a margin send");
  await page.clock.install();
  await openSpec(page, issue.key, SPEC);
  const path = routeFor(issue.key, "comments");
  const release = await refusePosts(page, path);
  const form = await composeOn(page, "quick");
  await form.getByLabel("Comment").fill("About the first selection.");
  await button(form, "Send").click();
  try {
    await expect(form.getByLabel("Comment")).toBeDisabled();
    await selectEditorText(page, "fox");
    await barAction(page, "Comment");
    await says(page, "margin-send-pending", "status", SELECT_AFTER_SENDING);
    await expect(form.locator("blockquote")).toHaveText("quick");
    await page.clock.fastForward(SEND_DEADLINE_MS + 1_000);
    await says(page, "composer-send-late", "status", COMPOSER_WORDS.late.comment);
  } finally {
    release();
  }
  await queryError(page, "composer-send-refused", composerRefusedText(REASON));
});

// SLOW(>=2s): Fails both reads of an open document's margin, then the issue read on a fresh page.
test("Margin read refusals [sr-spec-margin-asks-error] [sr-spec-margin-comments-error] [sr-spec-margin-load-error]", async ({
  page,
}) => {
  const issue = await seed("Refuse margin reads");
  const issuePath = `/api/v1/issues/${issue.key}`;
  await page.route(
    (url) => url.pathname === `${issuePath}/asks` && url.searchParams.get("state") === "all",
    refusal
  );
  await page.route(`**${issuePath}/comments`, refusal);
  await openSpec(page, issue.key, SPEC);
  await queryError(page, "margin-asks-error", MARGIN_ASKS_FAILED);
  await queryError(page, "margin-comments-error", MARGIN_COMMENTS_FAILED);
  await page.route(`**${issuePath}`, refusal);
  await page.reload();
  // This failed issue read removes the Spec tab. Its parent frame has a separate error outside
  // the contract; the margin remains mounted and must announce its own failure.
  await queryError(page.getByTestId("margin-sheet"), "margin-load-error", MARGIN_LOAD_FAILED);
});

// SLOW(>=2s): Opens an anchored thread, copies its reference, and reads an edit after a change and a deletion.
test("A margin thread copies its reference and keeps an edit [sr-spec-margin-copy-reference] [sr-spec-margin-deleted-edit-kept] [sr-spec-draft-offer]", async ({
  page,
  context,
}) => {
  const { issue, root } = await seedThread("Copy from a margin thread");
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await openSpec(page, issue.key, SPEC);
  const card = await openThread(page, root.id);
  const reference = buildDispatchReference({ key: issue.key, id: root.id, kind: "comment" });
  const copy = button(card, `Copy reference ${reference}`);
  await copy.click();
  await says(page, "margin-copy-reference", "status", COPIED_TEXT);
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(reference);
  await button(card, "Edit").click();
  const draft = "Keep the words I edited.";
  const field = card.getByRole("textbox", { name: "Edit comment" });
  await field.fill(draft);
  const newer = "The thread's text changed elsewhere.";
  await editComment(root.id, { body: newer }, { login: "alice" });
  const offer = await live(card, "draft-offer", "status");
  await expect(offer.locator("p")).toHaveText(CHANGED_EDIT_LEAD);
  await expect(offer.locator("blockquote")).toHaveText(draft);
  await expect(field).toHaveValue(newer);
  await sweepLiveRegions(page);
  await button(card, OFFER_LABELS.takeEdit).click();
  await expect(field).toHaveValue(draft);
  await deleteComment(root.id, { login: "alice" });
  const checkEdit = async (text?: string) => {
    const notice = await live(page, "margin-deleted-edit-kept", "status");
    await expect(notice.locator("p")).toHaveText(
      text === undefined ? [DELETED_EDIT_WORDS.kept] : [DELETED_EDIT_WORDS.kept, text]
    );
    await sweepLiveRegions(page);
  };
  await checkEdit();
  await button(card, "Copy my edit").click();
  await checkEdit(DELETED_EDIT_WORDS.copied);
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(draft);
  await denyClipboard(page);
  await button(card, "Copy my edit").click();
  await checkEdit(DELETED_EDIT_WORDS.copyFailed);
  await copy.click();
  await says(page, "margin-copy-reference", "status", copyFailedText(reference));
});

// SLOW(>=2s): Refuses a margin edit's read of its comment, then fails the check of an edit an
// earlier version of the page kept, across a reload.
test("A margin edit says when it cannot read its comment [sr-spec-composer-edit-read-refused] [sr-spec-composer-kept-edit-check-refused]", async ({
  page,
}) => {
  const { issue, root } = await seedThread("Edit a comment whose read fails");
  page.on("dialog", (dialog) => void dialog.accept());
  const bodyPath = `**/api/v2/comments/${root.id}/body`;
  const refuseRead = (route: Route) =>
    route.request().method() === "GET" ? refusal(route) : route.fallback();
  await openSpec(page, issue.key, SPEC);
  const card = await openThread(page, root.id);
  await page.route(bodyPath, refuseRead);
  await button(card, "Edit").click();
  const field = card.getByRole("textbox", { name: "Edit comment" });
  await field.fill("Read the note twice.");
  await button(card, "Save").click();
  await queryError(card, "composer-edit-read-refused", `${EDIT_READ_FAILED} ${REASON}`);
  await page.unroute(bodyPath, refuseRead);

  // The save goes out and is never answered, so the tab keeps it for a reload.
  const neverAnswered = Promise.withResolvers<void>();
  const holdSave = async (route: Route) => {
    if (route.request().method() !== "PUT") return route.fallback();
    await neverAnswered.promise;
  };
  await page.route(bodyPath, holdSave);
  const readRefusal = await live(card, "composer-edit-read-refused", "alert");
  await button(readRefusal, RETRY_TEXT).click();
  await expect(region(card, "sr-spec-composer-edit-read-refused")).toHaveCount(0);
  const saved = page.waitForRequest(
    (request) => request.method() === "PUT" && request.url().endsWith(bodyPath.slice(2))
  );
  await button(card, "Save").click();
  await saved;
  let kept = "";
  await expect
    .poll(async () => {
      const entries = await tabEntries(page, "dispatch.write:");
      kept =
        Object.entries(entries).find(([, json]) => json.includes('"comment-body-save"'))?.[0] ?? "";
      return kept;
    })
    .not.toBe("");
  // An earlier version of the page kept its edit under the composer's own name, with no save
  // beside it, which this page never sends again and checks by reading the comment instead.
  await page.addInitScript((name) => {
    const json = window.sessionStorage.getItem(name);
    if (json === null) return;
    const record = JSON.parse(json);
    if (record.detail?.mutationKey?.[0] !== "comment-body-save") return;
    record.detail.mutationKey = record.detail.mutationKey.slice(1);
    delete record.detail.request.editSave;
    delete record.request?.ifMatch;
    window.sessionStorage.setItem(name, JSON.stringify(record));
  }, kept);
  await page.route(bodyPath, refuseRead);
  await page.reload();
  neverAnswered.resolve();
  const reopened = await openThread(page, root.id);
  const check = await live(reopened, "composer-kept-edit-check-refused", "alert");
  await expect(check.locator("p")).toHaveText(`${KEPT_EDIT_WORDS.readFailed} ${REASON}`);
  await expect(button(check, KEPT_EDIT_WORDS.checkAgain)).toBeVisible();
  await sweepLiveRegions(page);
});

// SLOW(>=2s): Opens an anchored thread, closes a draft, then refuses and stops Resolve.
test("The thread keeps its reply and reports Resolve [sr-spec-margin-kept-reply] [sr-spec-margin-action-saving] [sr-spec-margin-action-refused]", async ({
  page,
}) => {
  const { issue, root } = await seedThread("Resolve a margin thread");
  await page.clock.install();
  await openSpec(page, issue.key, SPEC);
  const card = await openThread(page, root.id);
  await card.getByRole("textbox", { name: "Reply" }).fill("Keep my reply to Alice.");
  // A refused reply keeps the card among the open ones during the optimistic Resolve.
  (await refusePosts(page, routeFor(issue.key, "comments")))();
  await button(card, "Send").click();
  await queryError(page, "composer-send-refused", composerRefusedText(REASON));
  await button(card, "Cancel reply").click();
  const { before, after, end } = KEPT_REPLY_WORDS;
  await says(
    page,
    "margin-kept-reply",
    "status",
    `${before.comment}${suppliedMessage("alice")}${after}${suppliedMessage("Reply")}${end}`
  );
  await button(card, "Reply").click();
  const path = `**/api/v1/comments/${root.id}/resolve`;
  const resolve = button(card, "Resolve");
  const release = await refusePosts(page, path);
  await resolve.click();
  try {
    await says(page, "margin-action-saving", "status", MARGIN_SAVING);
  } finally {
    release();
  }
  await queryError(page, "margin-action-refused", REASON);
  await page.unroute(path);
  const resolvePost = new RegExp(`/api/v1/comments/${root.id}/resolve$`);
  await losePost(page, resolvePost, () => resolve.click());
  await stop(page);
  await queryError(
    page,
    "margin-action-refused",
    `${notConfirmedText("this action", "saved")} ${sameKeyRetryNote("saved")}`
  );
  await page.unroute(resolvePost);
  await losePost(page, resolvePost, () => resolve.click());
  await page.clock.fastForward(IDEMPOTENCY_KEY_TTL_MS + 1_000);
  await queryError(
    page,
    "margin-action-refused",
    `${notConfirmedText("this action", "saved")} ${expiredRetryNote("saved")}`
  );
});

// SLOW(>=2s): Opens a thread, stops a held reply and deletes its parent on Dispatch.
test("A stopped reply stays visible after its parent is deleted [sr-spec-draft-offer]", async ({
  page,
}) => {
  const { issue, root } = await seedThread("Keep a stopped margin reply");
  await page.clock.install();
  await openSpec(page, issue.key, SPEC);
  const card = await openThread(page, root.id);
  const reply = "This reply has no confirmed answer.";
  await card.getByRole("textbox", { name: "Reply" }).fill(reply);
  const post = new RegExp(`/api/v1/issues/${issue.key}/comments$`);
  await losePost(page, post, () => button(card, "Send").click());
  await page.clock.fastForward(SEND_DEADLINE_MS + 1_000);
  await says(page, "composer-send-late", "status", COMPOSER_WORDS.late.comment);
  await button(card, STOP_TRYING_LABEL).click();
  // A margin reply answers a comment, so its composer says the stop in a comment's words.
  const { made, what } = SEND_KIND_WORDS.comment;
  await queryError(
    page,
    "composer-send-refused",
    `${notConfirmedText(what, made)} ${sameKeyRetryNote(made)}`
  );
  await deleteComment(root.id, { login: "alice" });
  const offer = await live(card, "draft-offer", "status");
  const { before, answered, became, kept, end } = GONE_REPLY_WORDS;
  await expect(offer.locator("p")).toHaveText([
    `${before.comment}${suppliedMessage("alice")}${answered}${became.deleted}${kept}${end}`,
    KEPT_REPLY_STOPPED,
  ]);
  await expect(offer.locator("blockquote")).toHaveText(reply);
  await sweepLiveRegions(page);
});

// SLOW(>=2s): Opens the decision at its spec block, refuses two writes and stops them under a test clock.
test("Decision Keep and Change report refused writes and searches [sr-spec-decision-keep-refused] [sr-spec-decision-change-reference-search] [sr-spec-decision-change-refused]", async ({
  page,
}) => {
  const issue = await seed("Review a margin decision");
  const spec = issue.primary_artifact_id;
  const shaped = await blockId(spec, SPEC);
  // A decision is a `decision` block in the spec's `## Decisions` part. The agent writes it, so it
  // waits for the reader's review.
  await editArtifact(
    spec,
    {
      ops: [
        {
          after: "end",
          markdown: `## Decisions\n\n:::decision{#d1 shaped="dispatch://${issue.key}/spec#b-${shaped}"}\n### ${TITLE}\n\nA simpler store.\n:::\n`,
          op: "insert",
        },
      ],
      summary: "decided",
    },
    asSession()
  );
  await page.clock.install();
  await openSpec(page, issue.key, SPEC);
  const decision = page.getByRole("article", { name: `Decision: ${TITLE}` });
  const keep = button(decision, "Keep");
  const keepPath = new RegExp(`/api/v1/artifacts/${spec}/blocks/[^/]+/keep$`);
  await page.route(keepPath, refusal);
  await keep.click();
  await says(page, "decision-keep-refused", "alert", REASON);
  await page.unroute(keepPath);
  await losePost(page, keepPath, () => keep.click());
  await stop(page);
  await says(page, "decision-keep-refused", "alert", decisionKeepStopped(TITLE));
  await button(decision, "Change").click();
  const change = page.getByRole("form", { name: `Change ${TITLE}` });
  const field = change.getByRole("textbox");
  await failSearch(page, field, "decision-change-reference-search");
  await field.fill("Measure the file store first.");
  const path = routeFor(issue.key, "comments");
  const send = button(change, "Send change");
  (await refusePosts(page, path))();
  await send.click();
  await says(page, "decision-change-refused", "alert", REASON);
  await page.unroute(path);
  await losePost(page, new RegExp(`/api/v1/issues/${issue.key}/comments$`), () => send.click());
  await stop(page);
  await says(page, "decision-change-refused", "alert", DECISION_CHANGE_STOPPED);
});

// SLOW(>=2s): Selects and replaces several document anchors, then keeps and offers a draft.
test("A margin draft can be kept or discarded [sr-spec-composer-discard] [sr-spec-composer-kind-refused] [sr-spec-draft-offer]", async ({
  page,
  browser,
}) => {
  const issue = await seed("Keep a margin draft");
  await openSpec(page, issue.key, SPEC);
  const form = await composeOn(page, "ick");
  await button(form, "Suggest").click();
  await says(page, "composer-kind-refused", "status", KIND_SWITCH_REFUSALS.unmarkable);
  const bob = await asUser(browser, "bob");
  try {
    const other = await bob.newPage();
    await openSpec(other, issue.key, SPEC);
    await deleteEditorText(other, "ick");
    await expect(documentEditor(page)).not.toContainText("ick");
    await button(form, "Ask").click();
    await says(page, "composer-kind-refused", "status", KIND_SWITCH_REFUSALS.missing);
  } finally {
    await bob.close();
  }
  const field = form.getByLabel("Comment");
  await field.fill("Hold these words.");
  await field.press("Escape");
  const discard = await live(page, "composer-discard", "alert");
  await expect(discard.locator("span")).toHaveText(DISCARD_DRAFT_WORDS.prompt);
  for (const name of [DISCARD_DRAFT_WORDS.discard, DISCARD_DRAFT_WORDS.keep])
    await expect(button(discard, name)).toBeVisible();
  await sweepLiveRegions(page);
  await button(discard, DISCARD_DRAFT_WORDS.keep).click();
  await composeOn(page, "brown");
  const offer = await live(page, "draft-offer", "status");
  await expect(offer.locator("p").first()).toHaveText(keptDraftLead("ick"));
  await expect(offer).toContainText("Hold these words.");
  await sweepLiveRegions(page);
  await page.reload();
  const kept = await live(page, "draft-offer", "status");
  await expect(kept.locator("p")).toHaveText(marginKeptDraftLead("ick"));
  await expect(kept.locator("blockquote")).toHaveText("Hold these words.");
  await sweepLiveRegions(page);
  await composeOn(page, "brown");

  await button(form, OFFER_LABELS.dropDraft).click();
  await expect(offer).toHaveCount(0);
  await button(form, "Suggest").click();
  const replacement = "red";
  const reason = "Use a different colour.";
  await form.getByLabel("Replacement").fill(replacement);
  await form.getByLabel("Reason").fill(reason);
  await composeOn(page, "fox");
  await expect((await live(form, "draft-offer", "status")).locator("p")).toHaveText([
    keptDraftLead("brown", "a suggestion"),
    REPLACEMENT_LEAD,
  ]);
  await expect(region(form, "sr-spec-draft-offer").locator("blockquote")).toHaveText([
    reason,
    replacement,
  ]);
  await sweepLiveRegions(page);
  await page.reload();
  const idleOffer = await live(page, "draft-offer", "status");
  await expect(idleOffer.locator("p")).toHaveText([
    marginKeptDraftLead("brown", "a suggestion"),
    REPLACEMENT_LEAD,
  ]);
  await expect(idleOffer.locator("blockquote")).toHaveText([reason, replacement]);
  await sweepLiveRegions(page);
});

// SLOW(>=2s): A connected margin selection and all four text fields make two failed reads each.
test("Each margin composer field speaks its reference search [sr-spec-composer-replacement-reference-search] [sr-spec-composer-body-reference-search] [sr-spec-composer-option-label-reference-search] [sr-spec-composer-option-description-reference-search]", async ({
  page,
}) => {
  const issue = await seed("Search from the margin");
  await page.clock.install();
  await openSpec(page, issue.key, SPEC);
  const form = await composeOn(page, "brown", "Suggest");
  await failSearch(page, form.getByLabel("Replacement"), "composer-replacement-reference-search");
  await button(form, "Comment").click();
  await failSearch(page, form.getByLabel("Comment"), "composer-body-reference-search");
  await button(form, "Ask").click();
  await button(form, "Add option").click();
  await failSearch(
    page,
    form.getByLabel("Option 1 label"),
    "composer-option-label-reference-search"
  );
  await failSearch(
    page,
    form.getByLabel("Option 1 description"),
    "composer-option-description-reference-search"
  );
});

// SLOW(>=2s): Opens the preview composer and makes both failed reference reads and both empty presses.
test("The outline composer reports empty presses and reference failures [sr-spec-composer-outline-press-refused] [sr-spec-composer-outline-reference-search]", async ({
  page,
}) => {
  const issue = await seed("Search from the outline");
  await page.clock.install();
  const box = await openOutline(page, issue.key);
  await expect(region(box, "sr-spec-composer-outline-press-refused")).toHaveText("");
  await composerField(page).press("Enter");
  await says(box, "composer-outline-press-refused", "status", COMPOSER_WORDS.refusals.empty);
  await composerKind(page, "ask").click();
  await composerField(page).press("Enter");
  await says(
    box,
    "composer-outline-press-refused",
    "status",
    COMPOSER_WORDS.refusals.emptyQuestion
  );
  await composerKind(page, "comment").click();
  await failSearch(
    box,
    composerField(page),
    "composer-outline-reference-search",
    ANSWER_LINES.references_unreadable
  );
});

// SLOW(>=2s): Moves off an outline edit and reopens it after another tab changes the comment.
test("The outline reports why a changed edit cannot save [sr-spec-composer-outline-press-refused] [sr-spec-draft-offer]", async ({
  page,
}) => {
  const issue = await seed("Keep an outline edit");
  const original = await createComment(
    issue.key,
    { body: "Original outline comment." },
    { login: "alice" }
  );
  const other = await createComment(issue.key, { body: "Another comment to reply to." });
  const box = await openOutline(page, issue.key);
  const edit = button(focusedNodeFacts(page), CONTROL_LABELS.edit);
  await focusRow(page, original.id);
  await openDetails(page);
  await edit.click();
  const field = composerField(page);
  const draft = "Edit written over the original.";
  await field.fill(draft);
  await focusRow(page, other.id);
  await page.keyboard.press("r");
  const newer = "Updated outline comment.";
  await editComment(original.id, { body: newer }, { login: "alice" });
  const row = await focusRow(page, original.id);
  await expect(row).toContainText(newer);
  await openDetails(page);
  await edit.click();
  const offer = await live(box, "draft-offer", "status");
  await expect(offer.locator("p")).toHaveText(OUTLINE.changed_edit);
  await expect(offer.locator("blockquote")).toHaveText(draft);
  await expect(field).toHaveValue(newer);
  await sweepLiveRegions(box);
  await field.press("Enter");
  await says(
    composerForm(page),
    "composer-outline-press-refused",
    "status",
    COMPOSER_WORDS.refusals.editChanged
  );
});

// SLOW(>=2s): The outline sends the draft against each refusal and a deliberately held answer.
test("The outline reports refused and unconfirmed sends [sr-spec-composer-outline-refused] [sr-spec-composer-send-late]", async ({
  page,
}) => {
  const issue = await seed("Refuse an outline send");
  await page.clock.install();
  const box = await openOutline(page, issue.key);
  const field = composerField(page);
  const path = routeFor(issue.key, "comments");
  for (const [code, words] of Object.entries(OUTLINE.refused)) {
    const intercept = (route: Route) =>
      route.request().method() === "POST"
        ? route.fulfill({
            json: {
              code: code === "other" ? WRITE_REFUSED.code : code,
              error: WRITE_REFUSED.error,
            },
            status: 409,
          })
        : route.fallback();
    await page.route(path, intercept);
    await field.fill(`Draft for the ${code} refusal.`);
    await field.press("Enter");
    const alert = await live(box, "composer-outline-refused", "alert");
    await expect(alert.locator("p")).toHaveText(words);
    await sweepLiveRegions(box);
    await page.unroute(path, intercept);
  }
  await field.fill("The server does not answer this comment.");
  const post = new RegExp(`/api/v1/issues/${issue.key}/comments$`);
  await losePost(page, post, () => field.press("Enter"));
  await page.clock.fastForward(SEND_DEADLINE_MS + 1_000);
  await says(box, "composer-send-late", "status", OUTLINE.late.comment);
  await button(box, STOP_TRYING_LABEL).click();
  const { before, after } = OUTLINE.stopped.unconfirmed.comment;
  const alert = await live(box, "composer-outline-refused", "alert");
  await expect(alert.locator("p")).toHaveText(`${before}${KEY_HOURS}${after}`);
  await expect(button(alert, RETRY_TEXT)).toBeVisible();
  await sweepLiveRegions(box);
  await page.unroute(post);
  await field.fill("The key for this comment will expire.");
  await losePost(page, post, () => field.press("Enter"));
  await page.clock.fastForward(IDEMPOTENCY_KEY_TTL_MS + 1_000);
  await queryError(box, "composer-outline-refused", OUTLINE.stopped.expired.comment);
  await page.unroute(post);
  await field.fill("Keep this comment after the page closes.");
  await losePost(page, post, () => field.press("Enter"));
  await page.clock.fastForward(KEPT_SEND_RESUME_MS + 1_000);
  page.on("dialog", (dialog) => void dialog.accept());
  await page.reload();
  // The lost post's request went out, so after the reload Dispatch has not confirmed it.
  const unconfirmed = OUTLINE.stopped.unconfirmed.comment;
  await queryError(
    box,
    "composer-outline-refused",
    `${unconfirmed.before}${KEY_HOURS}${unconfirmed.after}`
  );
});

// SLOW(>=2s): Seeds a spec with two statements and sends a reply on the one whose words repeat.
test("The outline keeps a statement draft and refuses an ambiguous anchor [sr-spec-composer-kept-draft] [sr-spec-composer-outline-refused]", async ({
  page,
}) => {
  const { key, specSlug } = await seedStatements();
  const box = await openOutline(page, key);
  await focusRow(page, blockNode(specSlug, STATEMENT_BLOCKS.two));
  await page.keyboard.press("r");
  await composerField(page).fill("Keep this on the first statement.");
  await focusRow(page, blockNode(specSlug, STATEMENT_BLOCKS.twice));
  await page.keyboard.press("r");
  await says(box, "composer-kept-draft", "status", ANSWER_LINES.kept_on_statement);
  const field = composerField(page);
  await field.fill("Try to place these words.");
  await field.press("Enter");
  await queryError(box, "composer-outline-refused", ANSWER_LINES.statement_twice, false);
});

// SLOW(>=2s): Times out a message reply, moves its draft and deletes the reply's original target.
test("The outline reports an unconfirmed reply and its address [sr-spec-composer-send-late] [sr-spec-composer-outline-refused] [sr-spec-composer-outline-send-unavailable]", async ({
  page,
}) => {
  const key = await seedAgents();
  const message = await createMessage(key, {
    body: "The pending message has a reply.",
    delivery: "btw",
    target: `session:${plannerSession.session_id}`,
  });
  await page.clock.install();
  const box = await openOutline(page, key);
  await focusRow(page, message.id);
  await page.keyboard.press("r");
  const field = composerField(page);
  await field.fill("Do not lose the reply.");
  const post = new RegExp(`/api/v1/issues/${key}/messages$`);
  await losePost(page, post, () => field.press("Enter"));
  await page.clock.fastForward(SEND_DEADLINE_MS + 1_000);
  await says(box, "composer-send-late", "status", OUTLINE.late.message);
  await button(box, STOP_TRYING_LABEL).click();
  const { before, after } = OUTLINE.stopped.unconfirmed.message;
  await queryError(box, "composer-outline-refused", `${before}${KEY_HOURS}${after}`);
  await page.unroute(post);
  await field.fill("This reply will wait past the key's lifetime.");
  await losePost(page, post, () => field.press("Enter"));
  await page.clock.fastForward(IDEMPOTENCY_KEY_TTL_MS + 1_000);
  await queryError(box, "composer-outline-refused", OUTLINE.stopped.expired.message);
  await button(box, CONTROL_LABELS.write_on_issue).click();
  const moved = OUTLINE.stopped.moved;
  await queryError(
    box,
    "composer-outline-refused",
    `${moved.message.before}${ADDRESS_WORDS.reply}${moved.message.after}`
  );
  await focusRow(page, message.id);
  await page.keyboard.press("r");
  const { address } = OUTLINE.elsewhere;
  await says(
    box,
    "composer-outline-send-unavailable",
    "status",
    `${address.before}for ${key}${address.after}`
  );
  await button(box, CONTROL_LABELS.discard_draft).click();
  await focusRow(page, message.id);
  await page.keyboard.press("r");
  await deleteMessage(message.id, { login: "alice" });
  await says(box, "composer-outline-send-unavailable", "status", OUTLINE.deleted_reply.message);
});

// SLOW(>=2s): Opens two outline reply addresses and deletes one parent while its reply is open.
test("The outline keeps drafts and tells the reader when a reply cannot send [sr-spec-composer-kept-draft] [sr-spec-composer-outline-send-unavailable]", async ({
  page,
}) => {
  const issue = await seed("Keep an outline reply");
  const root = await createComment(
    issue.key,
    { body: "Reply to this comment." },
    { login: "alice" }
  );
  const box = await openOutline(page, issue.key);
  await composerField(page).fill("Words for the issue.");
  await focusRow(page, root.id);
  await page.keyboard.press("r");
  await says(box, "composer-kept-draft", "status", ANSWER_LINES.kept_on_issue);
  await composerField(page).fill("Words for the comment.");
  await button(box, CONTROL_LABELS.write_on_issue).click();
  const { before, after } = OUTLINE.kept_reply.comment;
  await says(box, "composer-kept-draft", "status", `${before}${suppliedMessage("alice")}${after}`);
  await focusRow(page, root.id);
  await page.keyboard.press("r");
  await deleteComment(root.id, { login: "alice" });
  await says(box, "composer-outline-send-unavailable", "status", OUTLINE.deleted_reply.comment);
});

// SLOW(>=2s): Moves off a refused reply, then deletes its original target on the server.
test("A refused outline reply cannot send from another address [sr-spec-composer-outline-send-unavailable]", async ({
  page,
}) => {
  const issue = await seed("Keep a refused outline reply at its address");
  const first = await createComment(issue.key, { body: "The reply's own target." });
  const box = await openOutline(page, issue.key);
  await composerField(page).fill("An unsent draft for the issue itself.");
  const path = routeFor(issue.key, "comments");
  (await refusePosts(page, path))();
  await focusRow(page, first.id);
  await page.keyboard.press("r");
  const field = composerField(page);
  await field.fill("This reply was for the first comment.");
  await field.press("Enter");
  await queryError(box, "composer-outline-refused", OUTLINE.refused.other);
  // The issue already has a draft, so ending the reply cannot carry the refused send over it.
  await button(box, CONTROL_LABELS.write_on_issue).click();
  await says(box, "composer-outline-send-unavailable", "status", OUTLINE.elsewhere.reply);
  await deleteComment(first.id, { login: "alice" });
  await says(
    box,
    "composer-outline-send-unavailable",
    "status",
    OUTLINE.elsewhere.gone.comment.deleted
  );
});

// SLOW(>=2s): Holds a real upload, replaces its answer, then refuses and stops later uploads.
test("The outline reports upload progress, lost answers and refusals [sr-spec-composer-outline-uploading] [sr-spec-composer-outline-upload-landed] [sr-spec-composer-outline-refused]", async ({
  page,
}) => {
  const issue = await seed("Lose an outline upload answer");
  await page.clock.install();
  const box = await openOutline(page, issue.key);
  const path = routeFor(issue.key, "artifacts");
  const release = Promise.withResolvers<void>();
  await page.route(path, async (route) => {
    if (route.request().method() !== "POST") return route.fallback();
    await release.promise;
    const stored = await route.fetch();
    expect(stored.ok()).toBe(true);
    await route.fulfill({
      json: { code: IDEMPOTENCY_KEY_COMMITTED, error: "Answer lost" },
      status: 409,
    });
  });
  await pastePicture(composerField(page), "window.png");
  try {
    await says(box, "composer-outline-uploading", "status", ANSWER_LINES.uploading);
  } finally {
    release.resolve();
  }
  await says(box, "composer-outline-upload-landed", "status", ANSWER_LINES.uploaded_unanswered);
  await page.unroute(path);
  const field = composerField(page);
  for (const [code, words] of [
    ...Object.entries(OUTLINE.upload.refused),
    [WRITE_REFUSED.code, OUTLINE.upload.other],
  ]) {
    (await refusePosts(page, path, { ...WRITE_REFUSED, code }))();
    await pastePicture(field, "refused.png");
    await queryError(box, "composer-outline-refused", words);
    await page.unroute(path);
  }
  const post = new RegExp(`/api/v1/issues/${issue.key}/artifacts$`);
  await losePost(page, post, () => pastePicture(field, "stopped.png"));
  await stop(page);
  const { before, after } = OUTLINE.upload.stopped.unconfirmed;
  await queryError(box, "composer-outline-refused", `${before}${KEY_HOURS}${after}`);
  await page.unroute(post);
  await losePost(page, post, () => pastePicture(field, "expired.png"));
  await page.clock.fastForward(IDEMPOTENCY_KEY_TTL_MS + 1_000);
  await queryError(box, "composer-outline-refused", OUTLINE.upload.stopped.expired);
});

// SLOW(>=2s): Opens two reply targets and holds uploads over changes of their destination.
test("A shared composer keeps drafts and uploads at their address [sr-spec-composer-file-uploading] [sr-spec-composer-upload-elsewhere-refused] [sr-spec-composer-upload-landed-elsewhere] [sr-spec-composer-kept-draft]", async ({
  page,
}) => {
  const key = await seedAgents();
  const directText = "Review the direct draft.";
  const issueText = "Review the issue draft.";
  const direct = await createAgentMessage(plannerSession.session_id, {
    body: directText,
    delivery: "btw",
  });
  const attached = await createMessage(key, {
    body: issueText,
    delivery: "btw",
    target: `session:${plannerSession.session_id}`,
  });
  await openAgents(page);
  const row = agentRow(page, plannerSession.session_id);
  const reply = (id: string) => button(row.locator(`[data-turn="message:${id}"]`), "Reply");
  await page.keyboard.press("j");
  await page.keyboard.press("Enter");
  const field = row.getByRole("textbox", { name: "Comment" });
  await expect(field).toBeFocused();
  await button(row, "Show 1 older").click();
  const messageDraft = "A message for Planner, not a reply.";
  await field.fill(messageDraft);
  await reply(direct.id).click();
  const kept = KEPT_MESSAGE_WORDS;
  await says(
    row,
    "composer-kept-draft",
    "status",
    `${kept.before}${ADDRESS_WORDS.direct}${kept.after}`
  );
  await button(row, "Cancel reply").click();
  await expect(field).toHaveValue(messageDraft);
  await field.fill("");
  await reply(direct.id).click();
  await expect(button(row, "Cancel reply")).toBeVisible();
  const path = `**/api/v1/agents/${plannerSession.session_id}/artifacts`;
  const release = await refusePosts(page, path);
  try {
    await pastePicture(field, "refused.png");
    await says(row, "composer-file-uploading", "status", FILE_UPLOADING_TEXT);
    await reply(attached.id).click();
    await expect(row.getByRole("form").getByRole("link", { name: `— ${issueText}` })).toBeVisible();
  } finally {
    release();
  }
  await says(
    row,
    "composer-upload-elsewhere-refused",
    "alert",
    uploadPastedElsewhereText(ADDRESS_WORDS.direct)
  );
  await page.unroute(path);
  const uploadElsewhere = async (files: readonly string[]) => {
    await reply(direct.id).click();
    await expect(region(row, "sr-spec-composer-upload-landed-elsewhere")).toHaveCount(0);
    const upload = await holdPosts(page, path);
    try {
      for (const name of files) await pastePicture(field, name);
      await expect.poll(upload.posts).toBe(files.length);
      await reply(attached.id).click();
    } finally {
      upload.release();
    }
    await says(
      row,
      "composer-upload-landed-elsewhere",
      "status",
      uploadLandedElsewhereText(files.length, ADDRESS_WORDS.direct)
    );
    await upload.settled();
    await page.unroute(path);
  };
  await uploadElsewhere(["landed-first.png"]);
  await uploadElsewhere(["landed-second.png", "landed-third.png"]);
  await reply(direct.id).click();
  await expect(field).toHaveValue(/landed-second-png/u);
  await expect(field).toHaveValue(/landed-third-png/u);
  await reply(attached.id).click();
  const { before, after, control, end } = KEPT_REPLY_WORDS;
  await says(
    row,
    "composer-kept-draft",
    "status",
    `${before.message}${suppliedMessage("alice")}${after}${control.message}${end}`
  );
});
