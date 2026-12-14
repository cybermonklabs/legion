/**
 * These Chromium rows read the live regions a reader meets in the Spec tab and its shared controls.
 * They open real documents and use browser controls to copy, review, name versions and upload files.
 * The rows change only the API answers needed to draw a state that the real stack cannot reliably produce.
 * @stack real the server serves the documents, versions, reviews and uploads whose answers these
 * regions speak
 */
import { IDEMPOTENCY_KEY_COMMITTED } from "@legion/contracts";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import {
  AGENT_LIST_REFILLING,
  COPIED_TEXT,
  COPY_FAILED_SELECT_TEXT,
  copyFailedText,
  RETRY_TEXT,
  suppliedMessage,
} from "../web/src/components/component-words";
import {
  ARTIFACT_UPLOADING_TEXT,
  FILE_UPLOADING_TEXT,
  STOPPED_UPLOAD_WORDS,
  UPLOAD_BASE_REFUSAL,
  UPLOAD_BASE_REQUIRED_REFUSAL,
  UPLOAD_BASE_UNREADABLE_REFUSAL,
  UPLOAD_CANCEL_LABEL,
  UPLOAD_DRAFT_INTO,
  UPLOAD_FAILED_TEXT,
  UPLOAD_LABEL,
  UPLOAD_STOPPED_ANEW,
  UPLOAD_SUMMARY_LABEL,
  uploadBaseUnreadableText,
  uploadReferenceNotAddedText,
  uploadWithoutAnswerSubject,
} from "../web/src/features/artifacts/upload-words";
import {
  CHANGED_TEXT_SENTENCE,
  DOC_NEWER_CONTENT,
  DOC_REBUILD,
  DOC_REBUILD_AGAIN,
  DOC_REBUILD_HINT,
  DOC_REBUILDING,
  DOC_REPAIR_HINT,
  documentChangedText,
  documentLoadFailed,
  NAME_VERSION_FAILED,
  NAME_VERSION_STOPPED,
  REF_SEARCH_UNREACHABLE,
  REQUEST_CHANGES_FAILED,
  REQUEST_CHANGES_STOPPED,
  REVIEW_WORDS,
  rebuildStoppedSubject,
  versionNameSubject,
  versionRenderFailed,
} from "../web/src/features/doc/doc-words";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { BOX_PICKER_LINES } from "../web/src/features/issue-page/page-words-l";
import { blockFragment } from "../web/src/features/refs/block-reference";
import { buildDispatchReference } from "../web/src/features/refs/routes";
import { SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import {
  expiredRetryNote,
  landedWithoutAnswerText,
  notConfirmedText,
  STOP_TRYING_LABEL,
  sameKeyRetryNote,
} from "../web/src/features/writes/write-words";
import { setLiveSessions } from "./agents";
import {
  createComment,
  createIssue,
  createNamedVersion,
  createProject,
  editArtifact,
  getArtifact,
  getArtifactBlocks,
  getArtifactVersion,
  patchIssue,
  putDocumentRead,
  requestApproval,
} from "./api";
import { holdUploads, pasteFiles } from "./document-files";
import {
  actionBar,
  documentEditor,
  openSpec,
  placeCaret,
  selectEditorQuote,
  selectEditorText,
} from "./editor";
import { withIssuePage } from "./issue-page-option";
import { pendingWrites, runClockUntil } from "./keyed-writes";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { openFresh } from "./ref-picker";
import { pasteFile, pastePicture, type Refusal, refusePosts, WRITE_REFUSED } from "./sends";
import {
  denyClipboard,
  documentedRegions,
  expectRegion,
  failReferenceSearch,
  region,
} from "./sr-contract";
import { expect, type Locator, type Page, type Route, test } from "./test";

const PROJECT = "SRSPEC";
const SPEC = "The mirror replays one window.";
const actor = { actor: { kind: "session", id: "e2e-spec-contract" }, as: "agent" } as const;
const reason = suppliedMessage(WRITE_REFUSED.error);
const fileInput = "Upload artifact";
const markdown = { buffer: Buffer.from("New text.\n"), mimeType: "text/markdown", name: "note.md" };
const picture = {
  buffer: Buffer.from(ONE_PIXEL_PNG, "base64"),
  mimeType: "image/png",
  name: "note.png",
};
const brokenBody = { code: "DOCUMENT_UNLOADABLE", error: "Stored document history is unreadable." };
const corruptBody = { code: "DOC_SCHEMA", error: "Stored document is outside the Proof schema." };
const knownRegions = documentedRegions();

const button = (scope: Page | Locator, name: string | RegExp) =>
  scope.getByRole("button", { exact: true, name });

async function sweepLiveRegions(page: Page): Promise<void> {
  // Agent pages are outside spec v6 R1's boundary; only their shared composer and reference
  // picker are covered here. MountedLiveViews' generated DndContext region is outside it too.
  const selector = new URL(page.url()).pathname.startsWith("/agents/")
    ? ':is([data-testid="agent-composer"], [role="listbox"][aria-label="References"]) :is([role="status"], [role="alert"], [aria-live], output)'
    : ':is([role="status"], [role="alert"], [aria-live], output):not(#main-content > [id^="DndLiveRegion-"][role="status"][aria-live="assertive"])';
  const regions = await page.locator(selector).evaluateAll((elements) =>
    elements.map((element) => ({
      id: element.getAttribute("data-sr"),
      element: element.tagName,
      text: element.textContent?.trim().slice(0, 100),
    }))
  );
  expect(regions, "live regions mounted on the page").not.toHaveLength(0);
  expect(
    regions.filter(({ id }) => id === null || !knownRegions.has(id)),
    "undocumented live regions"
  ).toEqual([]);
}

async function says(page: Page, id: string, role: "status" | "alert", text: string) {
  await expectRegion(page, id, role, text);
  await sweepLiveRegions(page);
}

async function refusedPost(
  page: Page,
  pattern: string,
  press: () => Promise<unknown>,
  refusal = WRITE_REFUSED
) {
  (await refusePosts(page, pattern, refusal))();
  try {
    const [answer] = await Promise.all([
      page.waitForResponse(
        (response) =>
          response.request().method() === "POST" && response.url().endsWith(pattern.slice(2))
      ),
      press(),
    ]);
    expect(answer.status()).toBe(refusal.status);
  } finally {
    await page.unroute(pattern);
  }
}

async function abortPosts(
  page: Page,
  pattern: string,
  press: () => Promise<unknown>
): Promise<() => Promise<void>> {
  const lost = page.waitForEvent(
    "requestfailed",
    (request) => request.method() === "POST" && request.url().endsWith(pattern.slice(2))
  );
  const abort = (route: Route) =>
    route.request().method() === "POST" ? route.abort("failed") : route.fallback();
  await page.route(pattern, abort);
  await press();
  await lost;
  return () => page.unroute(pattern, abort);
}

async function stopWrite(page: Page, scope: Page | Locator = pendingWrites(page)) {
  await page.clock.fastForward(SEND_DEADLINE_MS + 1_000);
  await button(scope, STOP_TRYING_LABEL).click();
}

async function searchFailures(
  page: Page,
  id: string,
  enter: (query: string) => Promise<unknown>,
  leave: () => Promise<unknown>
) {
  for (const outcome of ["unreachable", "refused"] as const) {
    const query = `contract-${outcome}`;
    const restore = await failReferenceSearch(page, query, outcome);
    await enter(query);
    await says(page, id, "status", outcome === "unreachable" ? REF_SEARCH_UNREACHABLE : reason);
    await leave();
    await expect(region(page, id)).toHaveCount(0);
    await restore();
  }
}

async function seedSpec(title: string, spec = `${SPEC}\n`) {
  return createIssue({ project: PROJECT, spec, title });
}

test.use({ viewport: { height: 900, width: 1280 } });
test.beforeEach(async () => {
  await createProject({ key: PROJECT, name: "Spec contract" });
});

// SLOW(>=2s): Opens a live editor and uses both copy controls with and without clipboard access.
test("Spec toolbar copies [sr-spec-toolbar-copy-reference] [sr-spec-toolbar-copy-link]", async ({
  context,
  page,
}) => {
  const issue = await seedSpec("Copy a Spec reference");
  const [block] = await getArtifactBlocks(issue.primary_artifact_id);
  if (block === undefined) throw new Error("Spec has no block to copy");
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await openSpec(page, issue.key, SPEC);
  await selectEditorText(page, SPEC);
  const reference = buildDispatchReference({ key: issue.key, kind: "spec" });
  const copies = [
    {
      id: "sr-spec-toolbar-copy-reference",
      control: button(page, `Copy reference ${reference}`),
      value: reference,
      failure: copyFailedText(reference),
    },
    {
      id: "sr-spec-toolbar-copy-link",
      control: button(page, "Copy link to block"),
      value: `${new URL(page.url()).origin}/issues/${issue.key}/spec${blockFragment(block.id)}`,
      failure: COPY_FAILED_SELECT_TEXT,
    },
  ];
  for (const { control, id, value } of copies) {
    await expect(region(page, id)).toHaveCount(0);
    await control.click();
    await says(page, id, "status", COPIED_TEXT);
    expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(value);
  }
  await denyClipboard(page);
  for (const { control, id, failure } of copies) {
    await control.click();
    await says(page, id, "status", failure);
  }
});

// SLOW(>=2s): Opens an approval and drives two search errors and four review outcomes.
test("Spec review search and refused writes [sr-spec-review-reference-search] [sr-spec-review-refused] [sr-spec-review-form-refused]", async ({
  page,
}) => {
  const issue = await seedSpec("Review a Spec");
  const id = issue.primary_artifact_id;
  await requestApproval(id, {}, actor);
  await page.clock.install();
  await openSpec(page, issue.key, SPEC);
  const pattern = `**/api/v1/artifacts/${id}/reviews`;
  const requestChanges = button(page, "Request changes");
  await requestChanges.click();
  const dialog = page.getByRole("dialog", { name: "Request changes" });
  const field = dialog.getByRole("textbox", { name: "Reason" });
  await searchFailures(
    page,
    "sr-spec-review-reference-search",
    (q) => openFresh(field, `[[${q}`),
    () => field.press("Escape")
  );
  await field.fill("Say which window to keep.");
  const submit = () => button(dialog, "Request changes").click();
  await refusedPost(page, pattern, submit);
  await says(page, "sr-spec-review-refused", "alert", REQUEST_CHANGES_FAILED);
  await expect(region(page, "sr-shell-pending-refused")).toHaveCount(0);
  const cap = { ...WRITE_REFUSED, code: "CAP_EXCEEDED", error: "The review reason is too long." };
  await refusedPost(page, pattern, submit, cap);
  await says(page, "sr-spec-review-refused", "alert", suppliedMessage(cap.error));
  await expect(region(page, "sr-shell-pending-refused")).toHaveCount(0);
  const restore = await abortPosts(page, pattern, submit);
  await stopWrite(page, dialog);
  await says(page, "sr-spec-review-refused", "alert", REQUEST_CHANGES_STOPPED);
  await expect(region(page, "sr-shell-pending-refused")).toHaveCount(0);
  await restore();
  await button(dialog, "Cancel").click();
  const form = {
    ...WRITE_REFUSED,
    code: "SPEC_FORM",
    error: "The Spec has no requirement.",
    status: 409,
  };
  await refusedPost(page, pattern, () => button(page, "Approve").click(), form);
  await says(page, "sr-spec-review-form-refused", "alert", suppliedMessage(form.error));
});

// SLOW(>=2s): Stops an Approve, reloads the page that kept it, and refuses its Retry.
test("Spec Approve stopped, then its kept Retry refused [sr-spec-approval-stopped] [sr-spec-approval-kept-refused]", async ({
  page,
}) => {
  const issue = await seedSpec("Stop a Spec approval");
  const id = issue.primary_artifact_id;
  await requestApproval(id, {}, actor);
  page.on("dialog", (dialog) => void dialog.accept());
  await page.clock.install();
  await openSpec(page, issue.key, SPEC);
  const pattern = `**/api/v1/artifacts/${id}/reviews`;
  const restore = await abortPosts(page, pattern, () => button(page, "Approve").click());
  await stopWrite(page);
  const { made, what } = REVIEW_WORDS;
  const unconfirmed = `${notConfirmedText(what, made)} ${sameKeyRetryNote(made)}`;
  const stopped = await expectRegion(page, "sr-spec-approval-stopped", "alert");
  await expect(stopped.locator("p")).toHaveText(unconfirmed);
  await expect(button(stopped, RETRY_TEXT)).toBeEnabled();
  await sweepLiveRegions(page);
  await restore();

  await page.reload();
  await expect(documentEditor(page)).toContainText(SPEC);
  const keptRetry = page
    .getByText(unconfirmed, { exact: true })
    .locator("xpath=following-sibling::button");
  await expect(keptRetry).toHaveText(RETRY_TEXT);
  await refusedPost(page, pattern, () => keptRetry.click());
  await says(page, "sr-spec-approval-kept-refused", "alert", reason);
});

// SLOW(>=2s): Opens the name dialog, refuses and expires a save, then loses the answer to a saved name.
test("Spec version name refusals and lost answer [sr-spec-name-version-refused] [sr-spec-landed-without-answer]", async ({
  page,
}) => {
  const issue = await seedSpec("Name a Spec version");
  const id = issue.primary_artifact_id;
  await page.clock.install();
  await openSpec(page, issue.key, SPEC);
  const pattern = `**/api/v1/artifacts/${id}/versions`;
  const dialog = page.getByRole("dialog", { name: "Name this version" });
  const summary = "Choose the replay window";
  await button(page, "Name version").click();
  await dialog.getByLabel("What changed?").fill(summary);
  const save = () => button(dialog, "Save").click();
  await refusedPost(page, pattern, save);
  await says(page, "sr-spec-name-version-refused", "alert", NAME_VERSION_FAILED);
  const restore = await abortPosts(page, pattern, save);
  // The dialog traps focus. Let the unconfirmed request's key expire while the dialog stays open.
  await page.clock.fastForward(IDEMPOTENCY_KEY_TTL_MS + 1_000);
  await runClockUntil(
    page,
    says(page, "sr-spec-name-version-refused", "alert", NAME_VERSION_STOPPED)
  );
  await restore();
  await page.route(pattern, async (route) => {
    if (route.request().method() !== "POST") return route.fallback();
    const stored = await route.fetch();
    expect(stored.ok()).toBe(true);
    await route.fulfill({
      json: { code: IDEMPOTENCY_KEY_COMMITTED, error: "Answer lost" },
      status: 409,
    });
  });
  await save();
  await expect(dialog).toHaveCount(0);
  await says(
    page,
    "sr-spec-landed-without-answer",
    "status",
    landedWithoutAnswerText(versionNameSubject(summary))
  );
});

// SLOW(>=2s): Opens a closed document and compares a quotable selection with a blank one.
test("Closed Spec offers no comment on a textless selection [sr-spec-quote-refused]", async ({
  page,
}) => {
  const issue = await seedSpec("Comment after a Spec closes");
  await patchIssue(issue.key, { status: "done" });
  await openSpec(page, issue.key, SPEC);
  const comment = button(actionBar(page), "Comment");
  await selectEditorQuote(page, "mirror");
  await expect(comment).toBeVisible();
  await sweepLiveRegions(page);
  await selectEditorQuote(page, " ");
  expect(await page.evaluate(() => window.getSelection()?.toString())).toBe(" ");
  await expect(comment).toBeHidden();
  await expect(region(page, "sr-spec-quote-refused")).toHaveCount(0);
  await sweepLiveRegions(page);
});

// SLOW(>=2s): Loads the live Spec with two distinct admission failures.
test("Spec admission errors [sr-spec-newer-content] [sr-spec-document-load-error]", async ({
  page,
}) => {
  const issue = await seedSpec("A Spec this build cannot read");
  const pattern = `**/api/v1/artifacts/${issue.primary_artifact_id}/text`;
  for (const [code, id, role, text] of [
    ["DOC_NEWER_CONTENT", "sr-spec-newer-content", "status", DOC_NEWER_CONTENT],
    ["INPUT_REFUSED", "sr-spec-document-load-error", "alert", documentLoadFailed(reason)],
  ] as const) {
    await page.route(pattern, (route) =>
      route.fulfill({ json: { code, error: WRITE_REFUSED.error }, status: 409 })
    );
    await page.goto(`/issues/${issue.key}/spec`);
    await says(page, id, role, text);
    await expect(documentEditor(page)).toHaveCount(0);
    await page.unroute(pattern);
  }
});

// SLOW(>=2s): Opens a repairable Spec, stages a file and holds the replacement write.
test("Spec repair offer and upload [sr-spec-repair-error] [sr-spec-repair-uploading]", async ({
  page,
}) => {
  const issue = await seedSpec("Replace a Spec outside its schema");
  const pattern = `**/api/v1/artifacts/${issue.primary_artifact_id}/text`;
  await page.route(pattern, (route) => route.fulfill({ json: corruptBody, status: 409 }));
  await page.goto(`/issues/${issue.key}/spec`);
  const offer = await expectRegion(page, "sr-spec-repair-error", "alert");
  await expect(offer.locator("p")).toHaveText([
    suppliedMessage(corruptBody.error),
    DOC_REPAIR_HINT,
  ]);
  await expect(button(offer, UPLOAD_LABEL)).toBeVisible();
  await sweepLiveRegions(page);

  const upload = await refusePosts(page, `**/api/v1/issues/${issue.key}/artifacts`);
  await offer.getByLabel(fileInput).setInputFiles(markdown);
  await expect(offer.getByRole("textbox", { name: UPLOAD_SUMMARY_LABEL })).toBeVisible();
  await expect(button(offer, UPLOAD_CANCEL_LABEL)).toBeVisible();
  await sweepLiveRegions(page);
  await button(offer, UPLOAD_LABEL).click();
  try {
    await says(page, "sr-spec-repair-uploading", "status", ARTIFACT_UPLOADING_TEXT);
  } finally {
    upload();
  }
  await says(page, "sr-spec-artifact-upload-refused", "alert", reason);
});

// SLOW(>=2s): Opens an unreadable Spec and confirms rebuild attempts with distinct outcomes.
test("Spec rebuild offer, busy state and errors [sr-spec-rebuild-error]", async ({ page }) => {
  const issue = await seedSpec("Rebuild an unreadable Spec");
  const id = issue.primary_artifact_id;
  const name = (await getArtifact(id)).name;
  await page.clock.install();
  await page.route(`**/api/v1/artifacts/${id}/text`, (route) =>
    route.fulfill({ json: brokenBody, status: 409 })
  );
  await page.goto(`/issues/${issue.key}/spec`);
  const offer = await expectRegion(page, "sr-spec-rebuild-error", "alert");
  const intro = [suppliedMessage(brokenBody.error), DOC_REBUILD_HINT];
  await expect(offer.locator("p")).toHaveText(intro);
  await sweepLiveRegions(page);
  const press = () => button(offer, DOC_REBUILD).click();
  page.on("dialog", (confirm) => confirm.accept());
  const pattern = `**/api/v1/artifacts/${id}/rebuild`;
  const release = await refusePosts(page, pattern);
  await press();
  try {
    await expect(button(offer, DOC_REBUILDING)).toBeVisible();
    await sweepLiveRegions(page);
  } finally {
    release();
  }
  await expect(offer.locator("p")).toHaveText([...intro, reason]);
  await sweepLiveRegions(page);
  await page.unroute(pattern);
  const restore = await abortPosts(page, pattern, press);
  await stopWrite(page);
  await expect(offer.locator("p")).toHaveText([
    ...intro,
    `${notConfirmedText(rebuildStoppedSubject(name), "made")} ${DOC_REBUILD_AGAIN}`,
  ]);
  await sweepLiveRegions(page);
  await restore();
});

// SLOW(>=2s): Edits a real document, opens it with a saved read mark, then follows a historical link.
test("Changed live Spec and missing historical range [sr-spec-changed-since-read] [sr-spec-version-range-changed] [sr-spec-version-render-error]", async ({
  page,
}) => {
  const issue = await seedSpec("Changes since a Spec was read", `# Replay\n\n${SPEC}\n`);
  const id = issue.primary_artifact_id;
  const next = "The mirror replays two windows.";
  await putDocumentRead(id, 1);
  await editArtifact(id, { ops: [{ find: SPEC, op: "replace", with: next }] }, actor);
  await createNamedVersion(id, "A second window");
  const comment = await createComment(
    issue.key,
    { anchor: { artifact: "spec", quote: next }, body: "Review the second window." },
    actor
  );
  expect(comment.anchor?.quote).toBe(next);
  await openSpec(page, issue.key, next);
  await says(page, "sr-spec-changed-since-read", "status", documentChangedText(1, "Replay"));
  const historical = `/issues/${issue.key}/artifact/spec?v=1&comment=${encodeURIComponent(comment.id)}`;
  await page.goto(historical);
  await expect(page.getByRole("region", { name: "Document version 1" })).toContainText(SPEC);
  await says(page, "sr-spec-version-range-changed", "status", CHANGED_TEXT_SENTENCE);
  const answer = await getArtifactVersion(id, 1);
  const nodeType = "unknown_test_node";
  await page.route(`**/api/v1/artifacts/${id}/versions/1`, (route) =>
    route.fulfill({
      json: {
        ...answer,
        markdown_tree: { type: "doc", content: [{ type: nodeType }] },
      },
    })
  );
  await page.reload();
  await says(
    page,
    "sr-spec-version-render-error",
    "alert",
    versionRenderFailed(`this editor has no node type "${nodeType}"`)
  );
});

// SLOW(>=2s): Types searches in the live editor and waits for the failed agent list to settle.
test("Spec document reference searches and refilling agents [sr-spec-document-reference-search] [sr-spec-reference-parties-refilling]", async ({
  page,
}) => {
  const issue = await seedSpec("Read Spec references");
  await page.clock.install();
  const agents = (url: URL) => url.pathname === "/api/v1/agents";
  await page.route(agents, (route) =>
    route.fulfill({ json: { code: "ENVOY_REFILLING", error: "Envoy is refilling." }, status: 503 })
  );
  await openSpec(page, issue.key, SPEC);
  const editor = documentEditor(page);
  await placeCaret(page, "after", SPEC);
  await page.keyboard.press("Enter");
  await page.keyboard.type("@");
  await runClockUntil(
    page,
    expect(region(page, "sr-spec-reference-parties-refilling")).toBeVisible()
  );
  await says(page, "sr-spec-reference-parties-refilling", "status", AGENT_LIST_REFILLING);
  await editor.press("Escape");
  await editor.press("Backspace");
  await searchFailures(
    page,
    "sr-spec-document-reference-search",
    (query) => editor.pressSequentially(`[[${query}`),
    async () => {
      await editor.press("Escape");
      await editor.press("Shift+Home");
      await editor.press("Backspace");
    }
  );
  await page.unroute(agents);
  await withIssuePage(page.context(), "alice");
  await page.route(agents, (route) =>
    route.fulfill({ json: { code: "ENVOY_REFILLING", error: "Envoy is refilling." }, status: 503 })
  );
  await page.goto(`/issues/${issue.key}/conversation`);
  await openFresh(
    page
      .getByTestId("issue-composer")
      .getByRole("textbox", { name: CONTROL_LABELS.composer_comment }),
    "@"
  );
  await runClockUntil(
    page,
    expect(region(page, "sr-spec-reference-parties-refilling")).toBeVisible()
  );
  await says(
    page,
    "sr-spec-reference-parties-refilling",
    "status",
    BOX_PICKER_LINES.agents.refilling
  );
});

// SLOW(>=2s): Opens the agent composer which draws the shared reference note and an attached file.
test("Shared reference failures and draft upload lost answer [sr-spec-reference-search-shared] [sr-spec-landed-without-answer]", async ({
  page,
}) => {
  const session = {
    capabilities: ["btw"],
    session_id: "sr-spec-live-agent",
    title: "Window reviewer",
  };
  await setLiveSessions([session]);
  await page.goto(`/agents/${session.session_id}/live`);
  const field = page.getByTestId("agent-composer").locator("textarea");
  await expect(field).toBeEditable();
  await searchFailures(
    page,
    "sr-spec-reference-search-shared",
    async (query) => {
      // Escape dismisses the previous trigger at its offset. Start this one at a different offset.
      const draft = `Read ${query} [[${query}`;
      await field.fill(draft);
      await expect(field).toHaveValue(draft);
      await expect(page.getByRole("listbox", { name: "References" })).toBeVisible();
    },
    () => field.press("Escape")
  );
  const pattern = `**/api/v1/agents/${session.session_id}/artifacts`;
  await page.route(pattern, async (route) => {
    if (route.request().method() !== "POST") return route.fallback();
    const stored = await route.fetch();
    expect(stored.ok()).toBe(true);
    await route.fulfill({
      json: { code: IDEMPOTENCY_KEY_COMMITTED, error: "Answer lost" },
      status: 409,
    });
  });
  await pastePicture(field, picture.name);
  await says(
    page,
    "sr-spec-landed-without-answer",
    "status",
    `${landedWithoutAnswerText(uploadWithoutAnswerSubject(picture.name))} ${uploadReferenceNotAddedText(UPLOAD_DRAFT_INTO)}`
  );
});

const uploadRefusals: readonly (readonly [Refusal, string])[] = [
  [WRITE_REFUSED, reason],
  [{ ...WRITE_REFUSED, code: "PRECONDITION_FAILED", status: 409 }, UPLOAD_BASE_REFUSAL],
  [{ ...WRITE_REFUSED, code: "PRECONDITION_REQUIRED" }, UPLOAD_BASE_REQUIRED_REFUSAL],
];

async function failFileBody(
  page: Page,
  press: () => Promise<unknown>,
  check: (text: string) => Promise<void>
) {
  // The browser can fail before it sends a request, so there is no response to intercept.
  await page.evaluate(() => {
    const set = FormData.prototype.set;
    FormData.prototype.set = function (name, value, filename?) {
      if (name === "file") {
        FormData.prototype.set = set;
        throw new DOMException("Cannot attach file", "InvalidStateError");
      }
      Reflect.apply(set, this, filename === undefined ? [name, value] : [name, value, filename]);
    };
  });
  await press();
  await check(UPLOAD_FAILED_TEXT);
}

async function unreadableBase(
  page: Page,
  base: string,
  press: () => Promise<unknown>,
  check: (text: string) => Promise<void>
) {
  for (const [intercept, text] of [
    [(route: Route) => route.abort("failed"), UPLOAD_BASE_UNREADABLE_REFUSAL],
    [
      (route: Route) => route.fulfill({ json: WRITE_REFUSED, status: WRITE_REFUSED.status }),
      uploadBaseUnreadableText(reason),
    ],
  ] as const) {
    await page.route(base, intercept);
    await press();
    await check(text);
    await page.unroute(base, intercept);
  }
}

// SLOW(>=2s): Pastes files into an issue draft and exercises refused, unreadable and stopped uploads.
test("Spec draft attachment refusals [sr-spec-draft-upload-refused]", async ({ page }) => {
  const issue = await seedSpec("Refuse a draft attachment");
  await page.clock.install();
  await page.goto(`/issues/${issue.key}/conversation`);
  const field = page.getByRole("form", { name: "Comment composer" }).getByLabel("Comment");
  const press = () => pasteFile(field, markdown.name, markdown.buffer.toString());
  const pattern = `**/api/v1/issues/${issue.key}/artifacts`;
  const check = async (text: string) => {
    const alert = await expectRegion(page, "sr-spec-draft-upload-refused", "alert");
    await expect(alert.locator("p")).toHaveText(text);
    await expect(button(alert, RETRY_TEXT)).toBeVisible();
    await sweepLiveRegions(page);
  };
  for (const [refusal, text] of uploadRefusals) {
    await refusedPost(page, pattern, press, refusal);
    await check(text);
  }
  await failFileBody(page, press, check);
  await unreadableBase(
    page,
    `**/api/v1/issues/${issue.key}/artifacts/${markdown.name}/text`,
    press,
    check
  );
  const restore = await abortPosts(page, pattern, press);
  await stopWrite(page);
  const { what, made } = STOPPED_UPLOAD_WORDS;
  await check(`${notConfirmedText(what, made)} ${sameKeyRetryNote(made)}`);
  await restore();
  const unroute = await abortPosts(page, pattern, press);
  await page.clock.fastForward(IDEMPOTENCY_KEY_TTL_MS + 1_000);
  await runClockUntil(page, check(`${notConfirmedText(what, made)} ${expiredRetryNote(made)}`));
  await unroute();
});

// SLOW(>=2s): Pastes a picture into a live Spec and holds its upload.
test("A picture pasted into the Spec says it is uploading [sr-spec-document-file-uploading]", async ({
  page,
}) => {
  const issue = await seedSpec("Paste a picture into the Spec");
  await openSpec(page, issue.key, SPEC);
  const uploads = await holdUploads(page, `/api/v1/issues/${issue.key}/artifacts`);
  await placeCaret(page, "after", SPEC);
  await pasteFiles(documentEditor(page), [
    { base64: ONE_PIXEL_PNG, mimeType: picture.mimeType, name: picture.name },
  ]);
  await expect.poll(uploads.posts).toBe(1);
  await says(page, "sr-spec-document-file-uploading", "status", FILE_UPLOADING_TEXT);
  uploads.release(1);
  await expect(region(page, "sr-spec-document-file-uploading")).toHaveCount(0);
});

// SLOW(>=2s): Uses the immediate project upload control and the staged issue upload controls.
test("Standalone artifact upload progress and refusals [sr-spec-artifact-uploading-standalone] [sr-spec-artifact-upload-refused]", async ({
  page,
}) => {
  const issue = await seedSpec("Upload an attachment");
  await page.clock.install();
  await page.goto(`/projects/${PROJECT}/documents`);
  const input = page.getByLabel(fileInput);
  const project = `**/api/v1/projects/${PROJECT}/artifacts`;
  const check = (text: string) => says(page, "sr-spec-artifact-upload-refused", "alert", text);
  const release = await refusePosts(page, project);
  await input.setInputFiles(picture);
  try {
    await says(page, "sr-spec-artifact-uploading-standalone", "status", ARTIFACT_UPLOADING_TEXT);
  } finally {
    release();
  }
  await check(reason);
  await page.unroute(project);
  for (const [refusal, text] of uploadRefusals.slice(1)) {
    await refusedPost(page, project, () => input.setInputFiles(markdown), refusal);
    await check(text);
  }
  await failFileBody(page, () => input.setInputFiles(picture), check);
  await unreadableBase(
    page,
    `${project}/${markdown.name}/text`,
    () => input.setInputFiles(markdown),
    check
  );

  const restore = await abortPosts(page, project, () => input.setInputFiles(picture));
  await stopWrite(page);
  const { what, made } = STOPPED_UPLOAD_WORDS;
  const unconfirmed = notConfirmedText(what, made);
  await check(`${unconfirmed} ${UPLOAD_STOPPED_ANEW}`);
  await restore();

  await page.goto(`/issues/${issue.key}/artifacts`);
  const pattern = `**/api/v1/issues/${issue.key}/artifacts`;
  const stage = async () => {
    await input.setInputFiles(picture);
    await button(page, UPLOAD_LABEL).click();
  };
  const unroute = await abortPosts(page, pattern, stage);
  await stopWrite(page);
  const again = `${unconfirmed} Pressing ${UPLOAD_LABEL} again retries it.`;
  await check(`${again} ${sameKeyRetryNote(made)}`);
  await unroute();
  const remove = await abortPosts(page, pattern, stage);
  await page.clock.fastForward(IDEMPOTENCY_KEY_TTL_MS + 1_000);
  await runClockUntil(page, check(`${again} ${expiredRetryNote(made)}`));
  await remove();
});
