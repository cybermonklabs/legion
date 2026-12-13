import { setLiveSessions } from "./agents";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createNamedVersion,
  createProject,
  editArtifact,
  editComment,
  editMessage,
  getArtifact,
  getAsk,
  getIssue,
  listIssueArtifacts,
  listIssues,
  patchIssue,
  reviewArtifact,
  uploadAgentPicture,
} from "./api";
import { recordClipboard } from "./clipboard";
import { seedFakeGithub } from "./fake-github-helpers";
import { bindBoardPlacement, domainObject } from "./foundation-board-transition";
import { BOARD_TRANSITIONS } from "./foundation-transition-data";
import {
  type HeaderField,
  type HeaderReading,
  type HeaderScenario,
  type HeaderSurface,
  readHeaderSurface,
} from "./foundation-state-driver";
import { tabTo } from "./foundation-tooltip-driver";
import { originalClaimFields, seedOriginalClaim } from "./foundation-state-issue-records";
import { THREAD_SESSION } from "./inbox-threads";
import { conversationTurn, expandedComment } from "./reference-surfaces";
import { navigateInApp } from "./sends";
import { expect, type Locator, type Page } from "./test";

const WRITER = {
  actor: { id: "header-records-writer", kind: "session" as const },
  as: "agent" as const,
};
const QUESTION = "Which release keeps the record header stable?";
const OPTIONS = [{ label: "Keep" }, { label: "Change" }];
const DOCUMENT = "Header records.md";
const DOCUMENT_BODY = "The document keeps the original record.";
const NEXT_BODY = "The document keeps the revised record.";

async function projectIssue(title = "Record header owner", spec = "Record header fixture.") {
  await createProject({ key: "HREC", name: "Header records", default_assignee: "alice" });
  return createIssue({ project: "HREC", title, spec, assignee: "alice", priority: 1 });
}

async function freshClock(page: Page): Promise<void> {
  await page.clock.setFixedTime(new Date());
}

function rowHeader(root: Locator): Locator {
  return root.locator(".design-row").first();
}

function timeField(header: Locator, id = "updated-at"): HeaderField {
  return { id, place: "time", locator: header.locator("time"), expected: "just now" };
}

async function expectApprovalTooltip(page: Page, button: Locator, words: string): Promise<void> {
  const tooltip = page.locator('[role="tooltip"][data-open]');
  await expect(tooltip).toHaveText(words);
  const id = await tooltip.getAttribute("id");
  if (id === null) throw new Error("The approval tooltip has no description identity");
  await expect(button).toHaveAttribute("aria-describedby", id);
}

async function seededDocument() {
  const issue = await projectIssue();
  const made = await createIssueArtifact(issue.key, { name: DOCUMENT, content: DOCUMENT_BODY });
  await reviewArtifact(made.artifact.id, { state: "approved" });
  await editArtifact(made.artifact.id, {
    ops: [{ op: "replace", find: DOCUMENT_BODY, with: NEXT_BODY }],
    summary: "Revised record",
  }, WRITER);
  const artifact = await getArtifact(made.artifact.id);
  expect(artifact.approval?.state, "The fixture has a real stale approval").toBe("stale");
  return { issue, artifact };
}

async function previewSurface(
  page: Page,
  kind: "IssuePreview" | "AskPreview" | "CommentPreview" | "MessagePreview"
): Promise<HeaderSurface> {
  const target = await projectIssue("Preview record owner", "The preview keeps the full issue summary.");
  let reference = `dispatch://${target.key}`;
  let title = `${target.key} Preview record owner`;
  let body: string | undefined = "The preview keeps the full issue summary.";
  let askOptions: number | undefined;
  if (kind === "IssuePreview") {
    await createAsk(target.key, { question: QUESTION, options: OPTIONS }, WRITER);
    await patchIssue(target.key, { labels: ["record-label"] });
  } else if (kind === "AskPreview") {
    const ask = await createAsk(target.key, { question: QUESTION, options: OPTIONS }, WRITER);
    reference = `dispatch://${target.key}/ask/${ask.id}`;
    title = QUESTION;
    body = undefined;
    askOptions = 2;
  } else if (kind === "CommentPreview") {
    const comment = await createComment(target.key, { body: "The original comment words." }, { login: "bob" });
    await editComment(comment.id, { body: "The comment keeps its own words." }, { login: "bob" });
    reference = `dispatch://${target.key}/comment/${comment.id}`;
    title = "bob";
    body = "The comment keeps its own words.";
  } else {
    const message = await createMessage(target.key, { body: "The original message words." }, { login: "bob" });
    await editMessage(message.id, { body: "The message keeps its own words." }, { login: "bob" });
    reference = `dispatch://${target.key}/message/${message.id}`;
    title = "bob";
    body = "The message keeps its own words.";
  }
  const host = await createIssue({ project: "HREC", title: "Preview link host" });
  const comment = await createComment(host.key, { body: `Read this record: ${reference} beside these words.` });
  await freshClock(page);
  await page.goto(`/issues/${host.key}/conversation`);
  const turn = await expandedComment(page, comment.id);
  const trigger = turn.locator(`a[data-dispatch-ref="${reference}"]`);
  await expect(trigger, `${kind}: one actual Markdown reference`).toHaveCount(1);
  await tabTo(page, trigger, `${kind}: keyboard-opened reference`);
  const root = page.locator("#ref-preview");
  await expect(root).toBeVisible();
  await expect(trigger).toHaveAttribute("aria-describedby", /(?:^|\s)ref-preview(?:\s|$)/u);
  const header = rowHeader(root);
  const heading = header.locator(kind === "CommentPreview" || kind === "MessagePreview"
    ? '[data-row-part="attribution"] > span' : '[data-row-part="words"] > span').first();
  const fields: HeaderField[] = [
    { id: kind === "CommentPreview" || kind === "MessagePreview" ? "author" : "title", place: kind === "CommentPreview" || kind === "MessagePreview" ? "who" : "issue", locator: heading, expected: title },
  ];
  if (kind === "IssuePreview") {
    fields.push(
      { id: "state", place: "status", locator: header.getByText("Triage", { exact: true }), expected: "Triage" },
      { id: "priority", place: "content", locator: header.getByText("P1", { exact: true }), expected: "P1" },
      { id: "open-asks", place: "status", locator: header.getByText("open ask", { exact: false }).last(), text: "own", expected: "open ask" },
      { id: "open-asks-count", place: "status", locator: header.getByText("open ask", { exact: false }).last().locator(":scope > span"), expected: "1" },
      { id: "label", place: "kind", locator: header.getByText("record-label", { exact: true }), expected: "record-label" }
    );
  } else if (askOptions !== undefined) {
    fields.push({ id: "state-and-options", place: "status", locator: header.locator('[data-row-part="status"] > span'), expected: "open · 2 options" });
  } else if (kind === "CommentPreview" || kind === "MessagePreview") {
    fields.push({ id: "edited", place: "status", locator: header.locator('[data-row-part="status"] > span'), expected: "· edited" });
  }
  if (body !== undefined) {
    fields.push({ id: "body", place: "content", locator: root.locator('[data-row-part="body"] [data-markdown-preview]'), expected: body });
  }
  return { root, header, title: heading, firstControl: root.locator("a[href]").first(), fields };
}

export const scenarios: readonly HeaderScenario[] = [
  {
    key: "features/answers/AnswersPage.tsx::AnswerRow",
    completion: { mode: "mounted", anchor: "features/answers/AnswersPage.tsx::AnswerRow" },
    baseKeys: [],
    async mount(page) {
      const issue = await projectIssue("Answered record owner");
      const ask = await createAsk(issue.key, { question: QUESTION, options: OPTIONS }, WRITER);
      await answerAsk(ask.id, { expected_edited_at: null, selected: ["Keep"], text: "The original answer remains readable." });
      await freshClock(page);
      await page.goto("/answers");
      const rows = page.locator(`[data-answer-row="${ask.id}"]`);
      const root = rows.last();
      const header = rowHeader(root);
      await root.getByRole("button", { name: "Change answer", exact: true }).click();
      const card = page.locator(`[data-answer-card="${ask.id}"]`);
      await card.getByRole("radio", { name: "Change", exact: true }).check();
      await card.getByLabel("Your answer").fill("The revised answer keeps the header.");
      const save = card.getByRole("button", { name: /^(?:Save answer|Saving…)$/u });
      return {
        root, header,
        title: root.locator('[data-markdown-preview]').first(),
        firstControl: header.getByRole("link"),
        fields: [
          { id: "owner", place: "issue", locator: header.getByRole("link"), expected: `${issue.key} Answered record owner` },
          timeField(header, "answered-at"),
          { id: "record-state", place: "status", locator: header.locator('[data-row-part="status"]'), expected: /^(?:Changed since)?$/u },
          { id: "selected-option", place: "content", locator: root.locator(".dispatch-markdown").filter({ hasText: /^Keep$/u }), expected: "Keep" },
          { id: "question", place: "content", locator: root.locator('[data-markdown-preview]').first(), expected: QUESTION },
          { id: "answer", place: "content", locator: root.locator(".dispatch-markdown").filter({ hasText: "The original answer remains readable." }), expected: "The original answer remains readable." },
          { id: "open", place: "content", locator: root.getByRole("link", { name: "Open", exact: true }), expected: "Open" },
        ],
        write: {
          completion: "mounted",
          pattern: `**/api/v1/asks/${ask.id}/answer`, method: "POST",
          start: () => save.click(),
          pending: async () => { await expect(save).toHaveAttribute("aria-disabled", "true"); },
          failed: async () => { await expect(card.getByRole("alert")).toContainText("Could not save your answer."); },
          retry: () => card.getByRole("button", { name: "Retry", exact: true }).click(),
          done: async () => {
            await expect(rows).toHaveCount(2);
            await expect(root).toContainText("Changed since");
            const thread = await getAsk(ask.id);
            expect(thread.answers?.map((answer) => answer.selected)).toEqual([["Keep"], ["Change"]]);
            expect(thread.answers?.at(-1)?.text).toBe("The revised answer keeps the header.");
          },
        },
      };
    },
  },
  {
    key: "features/artifacts/ArtifactHeader.tsx::ArtifactHeader",
    completion: { mode: "mounted", anchor: "features/artifacts/ArtifactHeader.tsx::ArtifactHeader" },
    baseKeys: [],
    variantIds: ["agent-owned"],
    async mount(page, width, mode) {
      const variants: { id: string; reading: HeaderReading }[] = [];
      if (mode === "head") {
        await setLiveSessions([{ ...THREAD_SESSION, last_seen: Date.now() - 5_000 }]);
        const slug = await uploadAgentPicture(THREAD_SESSION.session_id, "Header agent picture.png");
        await page.goto(`/agents/${THREAD_SESSION.session_id}/artifacts/${slug}`);
        const root = page.getByTestId("artifact-header");
        const header = rowHeader(root);
        const title = root.getByRole("heading", { level: 2, name: "Header agent picture.png", exact: true });
        const copy = root.getByRole("button", { name: /^Copy reference dispatch:\/\//u });
        await expect(title).toBeVisible();
        const reading = await readHeaderSurface({
          root, header, title, firstControl: copy,
          fields: [
            { id: "title", place: "issue", locator: title, expected: "Header agent picture.png" },
            { id: "agent", place: "who", locator: header.locator('[data-row-fragment="agent"] p'), expected: "Agent Release bot" },
            { id: "copy", place: "actions", locator: copy, expected: "" },
            { id: "version", place: "actions", locator: root.getByRole("button", { name: "Version Current", exact: true }), expected: "Version Current" },
          ],
        }, `ArtifactHeader agent-owned ${width}px`);
        variants.push({ id: "agent-owned", reading });
      }
      const { issue, artifact } = await seededDocument();
      const copied = await recordClipboard(page);
      await freshClock(page);
      const route = `/issues/${issue.key}/artifacts/${artifact.slug}`;
      await page.goto(route);
      const root = page.getByTestId("artifact-header");
      const header = rowHeader(root);
      const copy = root.getByRole("button", { name: /^Copy reference dispatch:\/\//u, includeHidden: true });
      const approval = root.locator('[data-row-fragment="approval"] button[aria-haspopup="dialog"]');
      const version = root.getByRole("button", { name: /^Version /u, includeHidden: true });
      const approvedVersion = artifact.approval?.version;
      const latestVersion = artifact.approval?.latest_version;
      if (approvedVersion === undefined || approvedVersion === null || latestVersion === undefined) throw new Error("The stale fixture has no approval versions");
      const name = root.getByRole("button", { name: "Name version", exact: true, includeHidden: true });
      const naming = page.getByRole("dialog", { name: "Name this version", exact: true });
      const save = naming.getByRole("button", { name: /^(?:Save|Saving…)$/u });
      const changeDialog = page.getByRole("dialog", { name: "Request changes", exact: true });
      const changeSave = changeDialog.getByRole("button", { name: /^(?:Request changes|Submitting…)$/u });
      const requestChanges = root.getByRole("button", { name: "Request changes", exact: true, includeHidden: true });
      const surface: HeaderSurface = {
        root, header, title: root.locator("h2"), firstControl: copy,
        fields: [
          { id: "title", place: "issue", locator: root.locator("h2"), expected: DOCUMENT },
          { id: "copy", place: "actions", locator: copy, expected: "" },
          { id: "approval", place: "actions", locator: approval, expected: new RegExp(`^(?:Approved v${approvedVersion} · changed since|Changes requested)$`, "u") },
          { id: "approve", place: "actions", locator: root.getByRole("button", { name: /^Approve(?: v\d+)?$/u, includeHidden: true }), expected: new RegExp(`^Approve(?: v${latestVersion})?$`, "u") },
          { id: "request-changes", place: "actions", locator: root.getByRole("button", { name: "Request changes", exact: true, includeHidden: true }), expected: "Request changes" },
          { id: "version", place: "actions", locator: version, expected: "Version Current" },
          { id: "correct-title", place: "actions", locator: root.getByRole("button", { name: "Correct title", exact: true, includeHidden: true }), expected: "Correct title" },
          { id: "remove", place: "actions", locator: root.getByRole("button", { name: "Remove", exact: true, includeHidden: true }), expected: "Remove" },
          { id: "name-version", place: "actions", locator: name, expected: "Name version" },
          { id: "connection", place: "status", locator: root.getByRole("status", { name: "connected", exact: true, includeHidden: true }), expected: "connected" },
        ],
      };
      await expect(root).toBeVisible();
      await expect(approval).toHaveText(`Approved v${approvedVersion} · changed since`);
      const approvalNode = await approval.elementHandle();
      if (approvalNode === null) throw new Error("The real approval button is missing");
      const tooltipWords = `Approved at version ${approvedVersion}; the latest version is ${latestVersion}`;
      await tabTo(page, copy, `ArtifactHeader ${width}px Copy`);
      await page.keyboard.press("Tab");
      await expect(approval, "Copy precedes Approval in native Tab order").toBeFocused();
      await expectApprovalTooltip(page, approval, tooltipWords);
      await page.keyboard.press("Tab");
      await expect(root.getByRole("button", { name: `Approve v${latestVersion}`, exact: true })).toBeFocused();
      await page.keyboard.press("Tab");
      await expect(root.getByRole("button", { name: "Request changes", exact: true })).toBeFocused();
      await page.keyboard.press("Tab");
      await expect(version, "Approval actions precede the real version selector").toBeFocused();
      await approval.hover();
      await expectApprovalTooltip(page, approval, tooltipWords);
      await page.mouse.move(0, 0);
      return {
        ...surface,
        variants,
        write: {
          completion: "mounted",
          pattern: `**/api/v1/artifacts/${artifact.id}/reviews`, method: "POST",
          async start() {
            await requestChanges.click();
            await changeDialog.getByRole("textbox", { name: "Reason", exact: true }).fill("Keep the record header while requesting changes.");
            await changeSave.click();
          },
          pending: async () => { await expect(changeSave).toHaveAttribute("aria-disabled", "true"); await expect(requestChanges).toHaveAttribute("aria-disabled", "true"); },
          failed: async () => { await expect(changeDialog.getByRole("alert")).toHaveText("Could not request changes. Try again."); },
          retry: () => changeSave.click(),
          done: async () => {
            await expect(changeDialog).toHaveCount(0);
            await expect(requestChanges).toBeFocused();
            await expect(approval).toHaveText("Changes requested");
            expect((await getArtifact(artifact.id)).approval?.state).toBe("changes_requested");
          },
        },
        async exercise() {
          await copy.click();
          expect(await copied()).toEqual([`dispatch://${issue.key}/artifact/${artifact.slug}`]);
          const currentVersion = latestVersion;
          await root.getByRole("button", { name: "Approve", exact: true }).click();
          await expect(approval).toHaveText(`Approved v${currentVersion}`);
          expect((await getArtifact(artifact.id)).approval?.state).toBe("approved");
          expect(await approval.evaluate((node, original) => node === original, approvalNode), "Approval retains its native button when stale content disappears").toBe(true);
          await page.mouse.move(0, 0);
          await tabTo(page, approval, "ArtifactHeader current approval", "Shift+Tab");
          await expect(page.locator('[role="tooltip"][data-open]')).toHaveCount(0);
          await page.keyboard.press("Enter");
          const reviews = page.getByRole("dialog", { name: "Reviews", exact: true });
          await expect(reviews).toContainText(`approved v${currentVersion}`);
          await reviews.getByRole("button", { name: "Close", exact: true }).click();
          await expect(approval).toBeFocused();
          await createNamedVersion(artifact.id, "After approval");
          await expect(approval).toHaveText(`Approved v${currentVersion} · changed since`);
          expect(await approval.evaluate((node, original) => node === original, approvalNode), "Approval retains its native button when stale content returns").toBe(true);
          await page.keyboard.press("Shift+Tab");
          await page.keyboard.press("Tab");
          await expect(approval).toBeFocused();
          await expectApprovalTooltip(page, approval, `Approved at version ${currentVersion}; the latest version is ${currentVersion + 1}`);
          await name.click();
          await naming.getByRole("textbox", { name: "What changed?", exact: true }).fill("Header action named version");
          await save.click();
          await expect(naming).toHaveCount(0);
          await expect(page).toHaveURL(`${route}?v=${currentVersion + 2}`);
          expect((await getArtifact(artifact.id)).versions?.filter((item) => item.summary === "Header action named version")).toHaveLength(1);
          await expect(name).toBeFocused();
          await navigateInApp(page, route);
          await version.click();
          const search = page.getByRole("combobox", { name: "Search versions", exact: true });
          await search.fill("no version has these words");
          await expect(page.getByText("No version matches that.", { exact: true })).toBeVisible();
          await search.fill("Revised record");
          await page.getByRole("option", { name: `Version ${latestVersion} — Revised record`, exact: true }).click();
          await expect(page).toHaveURL(`${route}?v=${latestVersion}`);
          await expect(version).toBeFocused();
          await root.getByRole("button", { name: "Diff vs current", exact: true }).click();
          await expect(root.getByRole("button", { name: "Show version", exact: true })).toBeVisible();
          await root.getByRole("button", { name: "Show version", exact: true }).click();
          await page.goBack();
          await expect(page).toHaveURL(route);
          await version.click();
          await page.getByRole("option", { name: "Current", exact: true }).click();
          await expect(version).toBeFocused();
          const requestChanges = root.getByRole("button", { name: "Request changes", exact: true });
          await requestChanges.click();
          const dialog = page.getByRole("dialog", { name: "Request changes", exact: true });
          await dialog.getByRole("textbox", { name: "Reason", exact: true }).fill("Keep this unsent document-specific reason.");
          await dialog.getByRole("button", { name: "Cancel", exact: true }).click();
          await expect(requestChanges).toBeFocused();
          const correct = root.getByRole("button", { name: "Correct title", exact: true });
          const form = root.getByRole("form", { name: "Correct title", exact: true });
          for (const title of ["Corrected header record", DOCUMENT]) {
            await correct.click();
            await form.getByRole("textbox", { name: "Title", exact: true }).fill(title);
            await form.getByRole("button", { name: "Save", exact: true }).click();
            await expect(root.locator("h2")).toHaveText(title);
            await expect(correct).toBeFocused();
          }
          await root.getByRole("button", { name: "Remove", exact: true }).click();
          await expect(root.getByRole("alert")).toContainText("it holds writing");
          expect((await listIssueArtifacts(issue.key)).some((item) => item.id === artifact.id)).toBe(true);
          const other = await createIssueArtifact(issue.key, { name: "Other header record", content: "" });
          await navigateInApp(page, `/issues/${issue.key}/artifacts/${other.artifact.slug}`);
          await expect(root.locator("h2")).toHaveText("Other header record");
          await expect(root.getByRole("alert")).toHaveCount(0);
          await root.getByRole("button", { name: "Correct title", exact: true }).click();
          await expect(root.getByRole("textbox", { name: "Title", exact: true })).toHaveValue("Other header record");
          await root.getByRole("button", { name: "Cancel", exact: true }).click();
          await navigateInApp(page, route);
          await expect(root.locator("h2")).toHaveText(DOCUMENT);
          await expect(root.getByRole("alert")).toHaveCount(0);
          await approvalNode.dispose();
        },
      };
    },
  },
  {
    key: "features/artifacts/ArtifactsTab.tsx::ReferenceLinkRow",
    baseKeys: [],
    async mount(page) {
      const issue = await projectIssue();
      const target = await createIssue({ project: "HREC", title: "Referenced header record" });
      await createComment(issue.key, { body: `The record refers to dispatch://${target.key}.` });
      await freshClock(page);
      await page.goto(`/issues/${issue.key}/artifacts`);
      await page.getByText(/^References \(\d+\)$/u).click();
      const root = page.getByRole("region", { name: "References", exact: true }).getByRole("listitem").filter({ hasText: "Referenced header record" });
      const header = rowHeader(root);
      const title = root.getByRole("link", { name: "Referenced header record", exact: true });
      return {
        root, header, title, firstControl: title,
        fields: [
          { id: "title", place: "issue", locator: title, expected: "Referenced header record" },
          { id: "kind-and-relation", place: "kind", locator: header.locator('[data-row-part="attribution"]'), expected: "issue · via comment" },
        ],
      };
    },
  },
  {
    key: "features/artifacts/ArtifactsTab.tsx::ArtifactRow",
    completion: { mode: "removed", anchor: "features/artifacts/ArtifactsTab.tsx::ArtifactRow" },
    baseKeys: [],
    variantIds: ["primary"],
    async mount(page, width, mode) {
      const { issue, artifact: keeper } = await seededDocument();
      const made = await createIssueArtifact(issue.key, { name: "Untouched header record", content: "" });
      const artifact = await getArtifact(made.artifact.id);
      if (!issue.primary_artifact_id) throw new Error("The seeded issue has no primary artifact");
      const remainingIds = [issue.primary_artifact_id, keeper.id].sort();
      await freshClock(page);
      await page.goto(`/issues/${issue.key}/artifacts`);
      const root = page.getByTestId(`artifact-${artifact.slug}`);
      const header = rowHeader(root);
      const title = root.getByRole("link", { name: "Untouched header record", exact: true });
      const remove = root.getByRole("button", { name: /^(?:Remove|Removing…)$/u });
      const next = page.getByTestId(`artifact-${keeper.slug}`).getByRole("link", { name: DOCUMENT, exact: true });
      const variants: { id: string; reading: HeaderReading; aliases: Record<string, string> }[] = [];
      if (mode === "head") {
        const primary = await getArtifact(issue.primary_artifact_id);
        const version = primary.versions?.at(-1);
        if (version?.size === undefined) throw new Error("The primary document has no stored version size");
        const primaryRoot = page.getByTestId(`artifact-${primary.slug}`);
        const primaryHeader = rowHeader(primaryRoot);
        const primaryTitle = primaryRoot.getByRole("link", { name: primary.name, exact: true });
        await expect(primaryHeader.getByText("Primary", { exact: true })).toBeVisible();
        const reading = await readHeaderSurface({
          root: primaryRoot, header: primaryHeader, title: primaryTitle, firstControl: primaryTitle,
          fields: [
            { id: "title", place: "issue", locator: primaryTitle, expected: primary.name },
            { id: "kind", place: "kind", locator: primaryHeader.getByText("doc", { exact: true }), expected: "doc" },
            { id: "versions", place: "kind", locator: primaryHeader.getByText("1 version", { exact: true }), expected: "1 version" },
            { id: "size", place: "kind", locator: primaryHeader.getByText(`${version.size} B`, { exact: true }), expected: `${version.size} B` },
            timeField(primaryHeader),
            { id: "primary", place: "status", locator: primaryHeader.getByText("Primary", { exact: true }), expected: "Primary" },
            { id: "copy", place: "actions", locator: primaryHeader.getByRole("button", { name: /^Copy reference/u }), expected: "" },
            { id: "download", place: "actions", locator: primaryHeader.getByRole("link", { name: "Download version 1", exact: true }), expected: "Download version 1" },
          ],
        }, `ArtifactRow primary ${width}px`);
        variants.push({ id: "primary", reading, aliases: { [version.created_at]: "{primary-updated-at}" } });
      }
      return {
        root, header, title, firstControl: title,
        variants,
        fields: [
          { id: "title", place: "issue", locator: title, expected: "Untouched header record" },
          { id: "kind", place: "kind", locator: header.getByText("doc", { exact: true }), expected: "doc" },
          { id: "versions", place: "kind", locator: header.getByText("1 version", { exact: true }), expected: "1 version" },
          { id: "size", place: "kind", locator: header.getByText("0 B", { exact: true }), expected: "0 B" },
          timeField(header),
          { id: "copy", place: "actions", locator: header.getByRole("button", { name: /^Copy reference/u }), expected: "" },
          { id: "download", place: "actions", locator: header.getByRole("link", { name: "Download version 1", exact: true }), expected: "Download version 1" },
          { id: "remove", place: "actions", locator: remove, expected: /^(?:Remove|Removing…)$/u },
        ],
        write: {
          completion: "removed",
          subject: {
            id: artifact.id,
            surface: { id: `Issue ${issue.key}/Artifacts`, root: page.getByRole("main") },
            cards: page.getByRole("main").getByRole("listitem").filter({
              has: page.locator(`a[href="/issues/${issue.key}/artifacts/${artifact.slug}"]`),
            }),
            identity: { locator: title, attribute: "href", expected: `/issues/${issue.key}/artifacts/${artifact.slug}` },
          },
          request: { path: `/api/v1/artifacts/${artifact.id}`, route: /\/api\/v1\/artifacts\/[^/?]+(?:\?.*)?$/u, body: null },
          pattern: `**/api/v1/artifacts/${artifact.id}`, method: "DELETE",
          start: () => remove.click(),
          pending: async () => { await expect(remove).toHaveAttribute("aria-disabled", "true"); },
          failed: async () => {
            await expect(root.getByRole("alert")).toHaveText("foundation header write refused");
            expect((await listIssueArtifacts(issue.key)).map((item) => item.id).sort()).toEqual(
              [...remainingIds, artifact.id].sort()
            );
          },
          retry: () => remove.click(),
          readback: {
            path: `/api/v1/issues/${issue.key}/artifacts`,
            select: (body) => {
              if (!Array.isArray(body)) throw new Error("Artifact DELETE readback is not an artifact list");
              return body.map((item: unknown) => {
                if (item === null || typeof item !== "object" || !("id" in item) || typeof item.id !== "string") {
                  throw new Error("Artifact DELETE readback has no artifact ID");
                }
                return item.id;
              }).sort();
            },
            expected: remainingIds,
          },
          focus: {
            owned: { target: page.locator("body") },
            lost: { target: next, movedTarget: next, movePending: () => tabTo(page, next, "ArtifactRow: leave while DELETE retry is pending") },
          },
        },
        async exercise() {
          const retained = page.getByTestId(`artifact-${keeper.slug}`);
          const approval = retained.getByRole("button", { name: /^Approved v/u });
          await tabTo(page, approval, "ArtifactRow stale approval");
          await expectApprovalTooltip(page, approval, `Approved at version ${keeper.approval?.version}; the latest version is ${keeper.approval?.latest_version}`);
          const retainedVersion = keeper.versions?.at(-1);
          if (retainedVersion?.size === undefined) throw new Error("The retained document has no version size");
          await readHeaderSurface({
            root: retained, header: rowHeader(retained), title: next, firstControl: next,
            fields: [
              { id: "title", place: "issue", locator: next, expected: DOCUMENT },
              { id: "kind", place: "kind", locator: retained.getByText("doc", { exact: true }), expected: "doc" },
              { id: "versions", place: "kind", locator: retained.getByText(`${keeper.versions?.length} versions`, { exact: true }), expected: `${keeper.versions?.length} versions` },
              { id: "size", place: "kind", locator: retained.getByText(`${retainedVersion.size} B`, { exact: true }), expected: `${retainedVersion.size} B` },
              timeField(rowHeader(retained)),
              { id: "approval", place: "actions", locator: approval, expected: `Approved v${keeper.approval?.version} · changed since` },
              { id: "copy", place: "actions", locator: retained.getByRole("button", { name: /^Copy reference/u }), expected: "" },
              { id: "download", place: "actions", locator: retained.getByRole("link", { name: /^Download version/u }), expected: `Download version ${keeper.approval?.latest_version}` },
              { id: "remove", place: "actions", locator: retained.getByRole("button", { name: "Remove", exact: true }), expected: "Remove" },
            ],
          }, "ArtifactRow retained rich document");
        },
      };
    },
  },
  {
    key: "features/project/DocumentList.tsx::DocumentRow",
    baseKeys: [],
    async mount(page) {
      const { issue, artifact } = await seededDocument();
      const copied = await recordClipboard(page);
      await freshClock(page);
      await page.goto("/projects/HREC/documents");
      const root = page.getByRole("listitem", { name: DOCUMENT, exact: true });
      const header = rowHeader(root);
      const title = root.getByRole("link", { name: DOCUMENT, exact: true });
      const latest = artifact.versions?.at(-1);
      if (latest?.size === undefined) throw new Error("The document fixture has no stored size");
      return {
        root, header, title, firstControl: title,
        fields: [
          { id: "title", place: "issue", locator: title, expected: DOCUMENT },
          { id: "owner", place: "actions", locator: root.getByRole("link", { name: issue.key, exact: true }), expected: issue.key },
          { id: "kind-and-size", place: "kind", locator: header.locator('[data-row-part="attribution"] > span').first(), expected: `doc · ${latest.size} B` },
          timeField(header),
          { id: "copy", place: "actions", locator: header.getByRole("button", { name: /^Copy reference/u }), expected: "" },
          { id: "approval", place: "actions", locator: header.getByRole("button", { name: /^Approved v/u }), expected: `Approved v${artifact.approval?.version} · changed since` },
        ],
        async exercise() {
          const copy = root.getByRole("button", { name: /^Copy reference/u });
          const approval = root.getByRole("button", { name: /^Approved v/u });
          const owner = root.getByRole("link", { name: issue.key, exact: true });
          await tabTo(page, title, "DocumentRow document");
          await page.keyboard.press("Tab");
          await expect(copy).toBeFocused();
          await page.keyboard.press("Tab");
          await expect(approval).toBeFocused();
          await expectApprovalTooltip(page, approval, `Approved at version ${artifact.approval?.version}; the latest version is ${artifact.approval?.latest_version}`);
          await page.keyboard.press("Tab");
          await expect(owner).toBeFocused();
          await page.keyboard.press("Tab");
          await expect(header.locator("time")).toBeFocused();
          await approval.hover();
          await expectApprovalTooltip(page, approval, `Approved at version ${artifact.approval?.version}; the latest version is ${artifact.approval?.latest_version}`);
          await copy.click();
          expect(await copied()).toEqual([`dispatch://${issue.key}/artifact/${artifact.slug}`]);
          await approval.click();
          const reviews = page.getByRole("dialog", { name: "Reviews", exact: true });
          await expect(reviews).toContainText(`approved v${artifact.approval?.version}`);
          await reviews.getByRole("button", { name: "Close", exact: true }).click();
          await expect(approval).toBeFocused();
        },
      };
    },
  },
  {
    key: "features/project/IssueBoard.tsx::IssueCard",
    completion: { mode: "transition", anchor: "features/project/IssueBoard.tsx::IssueCard" },
    nativeCases: BOARD_TRANSITIONS.map((entry) => ({
      id: entry.tuple.host, widths: entry.widths,
      completion: { mode: "transition", anchor: "features/project/IssueBoard.tsx::IssueCard", transition: entry.tuple },
    })),
    baseKeys: [],
    async mount(page, _width, _mode, run) {
      const issue = await projectIssue("Board header record");
      await createAsk(issue.key, { question: QUESTION, options: OPTIONS }, WRITER);
      await patchIssue(issue.key, { status: "todo" });
      const claimSeed = await seedOriginalClaim(issue.key);
      const selected = BOARD_TRANSITIONS.find((entry) => entry.tuple.host === run?.caseId);
      if (selected === undefined) throw new Error("Board requires an explicit source-bound host case before mounting");
      const lanes = selected.tuple.host.includes("lanes");
      const expandedEdges = selected.tuple.host.endsWith("-expanded");
      const alpha = await createIssue({ project: "HREC", title: "Board Alpha", assignee: "alice", priority: 1 });
      const charlie = await createIssue({ project: "HREC", title: "Board Charlie", assignee: "alice", priority: 1 });
      const delta = await createIssue({ project: "HREC", title: "Board Delta", assignee: "alice", priority: 1 });
      const echo = await createIssue({ project: "HREC", title: "Board Echo", assignee: "alice", priority: 1 });
      await patchIssue(alpha.key, { status: "todo" });
      await patchIssue(charlie.key, { status: "todo" });
      await patchIssue(delta.key, { status: "in_progress" });
      await patchIssue(echo.key, { status: "in_progress" });
      await patchIssue(issue.key, { rank: { after: alpha.key, before: charlie.key } });
      const beforeIssue = await getIssue(issue.key);
      const beforeRows = await listIssues("HREC");
      await page.clock.setFixedTime(claimSeed.now);
      await page.goto("/projects/HREC/issues");
      await tabTo(page, page.getByRole("button", { name: "Board", exact: true }), "IssueCard Board view");
      await page.keyboard.press("Enter");
      await expect(page.getByRole("region", { name: "Project board" })).toBeVisible();
      if (expandedEdges) await page.getByRole("button", { name: "Show Icebox & Done", exact: true }).click();
      if (lanes) await page.getByRole("button", { name: "Show lanes", exact: true }).click();
      const root = page.locator(`[data-board-card="${issue.key}"]`);
      const header = rowHeader(root);
      const title = root.locator("[data-issue-link]");
      const priority = root.locator("[data-issue-priority]");
      const claim = root.getByTestId("issue-claim");
      const claimFields = await originalClaimFields(page, claim, claimSeed, false);
      const stateMark = claim.getByRole("img", { name: "Unresponsive", exact: true });
      const moveNext = async () => {
        await tabTo(page, title, "IssueCard move from its real title link");
        await page.keyboard.press("Shift+L");
      };
      const placement = await bindBoardPlacement(page, issue.key, lanes, expandedEdges);
      const outside = page.locator('#project-issues-panel [data-control="control-row"]').getByRole("searchbox", { name: "Search issues", exact: true });
      const surface = { root, header, title, firstControl: title };
      return {
        root, header, title, firstControl: title,
        fields: [
          { id: "title", place: "issue", locator: title, expected: `${issue.key} Board header record` },
          { id: "priority", place: "content", locator: priority, expected: "P1" },
          { id: "asks", place: "content", locator: root.locator("[data-open-asks-tooltip]"), expected: "1" },
          ...claimFields.map((field): HeaderField => ({
            id: `claim-${field.id}`,
            place: ["claimed-at", "last-seen", "takeable-at"].includes(field.id) ? "time" : "who",
            locator: field.locator,
            text: field.text,
            expected: field.expected,
          })),
        ],
        assertState: async () => {
          await expect(stateMark).toHaveAccessibleName("Unresponsive");
          await expect(stateMark).toHaveRole("img");
          const instants = [claimSeed.claim.at, claimSeed.lastSeen, claimSeed.takeableAt];
          for (const [index, at] of instants.entries()) {
            expect(Date.parse((await claim.locator("time").nth(index).getAttribute("datetime")) ?? ""),
              `Board claim instant ${index}`).toBe(new Date(at).getTime());
          }
        },
        exercise: async () => {
          await tabTo(page, title, "Claimed Board native title entry");
          await page.keyboard.press("Tab");
          await expect(priority).toBeFocused();
          await page.keyboard.press("Tab");
          await expect(stateMark).toBeFocused();
          await page.keyboard.press("Tab");
          await expect(claim.getByRole("link", { name: "Release bot", exact: true })).toBeFocused();
          for (const time of await claim.locator("time").all()) {
            await page.keyboard.press("Tab");
            await expect(time).toBeFocused();
          }
          await page.keyboard.press("Tab");
          await expect(root.locator("[data-open-asks-tooltip]")).toBeFocused();
        },
        write: {
          completion: "transition",
          tuple: selected.tuple,
          subject: {
            id: issue.key, surface: { id: "Project HREC/complete Board", root: page.getByRole("region", { name: "Project board", exact: true }) },
            cards: page.locator(`article[data-board-card="${issue.key}"]`),
            identity: { locator: root, attribute: "data-board-card", expected: issue.key },
            facts: { issue: beforeIssue, projectList: beforeRows, filters: [], lanes, expandedEdges, effectivePriority: 1, operation: "Shift+L", destinationIndex: 0 },
          },
          request: { path: `/api/v1/issues/${issue.key}`, route: /\/api\/v1\/issues\/[^/?]+(?:\?.*)?$/u, body: { status: "in_progress", rank: { before: delta.key } } },
          contents: [],
          placement,
          surface: () => ({ ...surface, fields: [
            { id: "title", place: "issue", locator: title, expected: `${issue.key} Board header record` },
            { id: "priority", place: "content", locator: priority, expected: "P1" },
            { id: "asks", place: "content", locator: root.locator("[data-open-asks-tooltip]"), expected: "1" },
            ...claimFields.map((field): HeaderField => ({
              id: `claim-${field.id}`, place: ["claimed-at", "last-seen", "takeable-at"].includes(field.id) ? "time" : "who",
              locator: field.locator, text: field.text, expected: field.expected,
            })),
          ] }),
          readback: {
            paths: [`/api/v1/issues/${issue.key}`, "/api/v1/issues?project=HREC"],
            verify: (bodies) => {
              const saved = domainObject(bodies[0], "Fresh Board issue");
              const rows = bodies[1];
              if (!Array.isArray(rows)) throw new Error("Fresh Board project read is not the whole unpaged list");
              const actualRows = rows.map((row) => domainObject(row, "Fresh Board project member"));
              expect(saved.key).toBe(issue.key);
              expect(saved.project).toBe("HREC");
              expect(saved.status).toBe("in_progress");
              expect(typeof saved.rank, "Saved Board rank is a scalar, not PATCH neighbour input").toBe("string");
              expect(String(saved.rank).length).toBeGreaterThan(0);
              for (const field of ["parent", "priority", "priority_from", "resolved_priority", "claim"] as const)
                expect(saved[field], `Board preserves ${field}`).toEqual(beforeIssue[field]);
              expect(actualRows.filter((row) => row.key === issue.key)).toHaveLength(1);
              expect(actualRows.find((row) => row.key === issue.key)?.rank).toBe(saved.rank);
              const statusOrder: Record<string, string[]> = {};
              const expectedStatusOrder: Record<string, string[]> = {};
              for (const status of new Set(beforeRows.map((row) => row.status))) {
                const expected = beforeRows.filter((row) => row.status === status && row.key !== issue.key).map((row) => row.key);
                if (status === "in_progress") expected.unshift(issue.key);
                expectedStatusOrder[status] = expected;
                const actual = actualRows.filter((row) => row.status === status).map((row) => row.key);
                expect(actual, `Board fresh complete ${status} cell order`).toEqual(expected);
                statusOrder[status] = actual as string[];
              }
              const firstNeighbour = actualRows.find((row) => row.key === delta.key);
              expect(firstNeighbour).toBeDefined();
              expect(typeof firstNeighbour?.rank).toBe("string");
              expect(String(saved.rank) < String(firstNeighbour?.rank), "Board scalar rank precedes its populated destination neighbour").toBe(true);
              expect(actualRows.map((row) => row.key).sort(), "Board complete project membership").toEqual(beforeRows.map((row) => row.key).sort());
              return {
                expected: { key: issue.key, project: "HREC", status: "in_progress", statusOrder: expectedStatusOrder },
                actual: { key: saved.key, project: saved.project, status: saved.status, statusOrder },
                facts: { scalarRank: saved.rank, firstNeighbour: { key: delta.key, rank: firstNeighbour?.rank }, issue: saved, projectList: actualRows },
              };
            },
          },
          focus: {
            owned: { target: root },
            lost: { target: outside, movedTarget: outside, movePending: () => outside.click() },
          },
          pattern: `**/api/v1/issues/${issue.key}`, method: "PATCH",
          start: moveNext,
          pending: async () => { await expect(root.locator('xpath=ancestor::*[@data-board-column][1]')).toHaveAttribute("data-board-column", "in_progress"); },
          failed: async () => {
            await expect(page.getByRole("alert")).toContainText("foundation header write refused");
            await expect(root.locator('xpath=ancestor::*[@data-board-column][1]')).toHaveAttribute("data-board-column", "todo");
            expect((await getIssue(issue.key)).status).toBe("todo");
          },
          retry: moveNext,
          done: async () => {
            await expect(root.locator('xpath=ancestor::*[@data-board-column][1]')).toHaveAttribute("data-board-column", "in_progress");
            expect((await getIssue(issue.key)).status).toBe("in_progress");
            if (run?.branch === "owned") await expect(root).toBeFocused();
          },
        },
      };
    },
  },
  ...(["IssuePreview", "AskPreview", "CommentPreview", "MessagePreview"] as const).map((kind): HeaderScenario => ({
    key: `features/refs/RefPreview.tsx::${kind}`,
    baseKeys: [],
    mount: (page) => previewSurface(page, kind),
  })),
  {
    key: "features/refs/Unfurl.tsx::DispatchUnfurl",
    baseKeys: [],
    async mount(page) {
      const target = await projectIssue("Unfurled record header", "The unfurled issue keeps its own summary.");
      const host = await createIssue({ project: "HREC", title: "Unfurl host" });
      const comment = await createComment(host.key, { body: `dispatch://${target.key}` });
      await page.goto(`/issues/${host.key}/conversation`);
      const turn = await expandedComment(page, comment.id);
      const root = turn.getByRole("region", { name: "References", exact: true }).getByRole("link");
      const header = rowHeader(root);
      const title = header.locator('[data-row-part="words"] > span');
      return {
        root, header, title, firstControl: root,
        fields: [
          { id: "title", place: "issue", locator: title, expected: "Unfurled record header" },
          { id: "state", place: "status", locator: root.locator('[data-row-part="status"] [data-markdown-preview]'), expected: "triage" },
        ],
      };
    },
  },
  {
    key: "features/refs/Unfurl.tsx::GitHubUnfurl",
    baseKeys: [],
    async mount(page) {
      await seedFakeGithub({ "acme/header-records": {
        contents: "read", installation_id: 1,
        pulls: { "17": { head_sha: "a".repeat(40), state: "open", title: "GitHub record header", body: "The GitHub card keeps its own body." } },
      } });
      const issue = await projectIssue();
      const href = "https://github.com/acme/header-records/pull/17";
      const message = await createMessage(issue.key, { body: href });
      await page.goto(`/issues/${issue.key}/conversation`);
      const root = conversationTurn(page, "message", message.id).getByRole("region", { name: "References", exact: true }).getByRole("link");
      const header = rowHeader(root);
      const title = header.locator('[data-row-part="words"] > span');
      await expect(root).toHaveAttribute("href", href);
      return {
        root, header, title, firstControl: root,
        fields: [
          { id: "title", place: "issue", locator: title, expected: "GitHub record header" },
          { id: "body", place: "content", locator: root.locator("[data-markdown-preview]"), expected: "The GitHub card keeps its own body." },
        ],
      };
    },
  },
];
