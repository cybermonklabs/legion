import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createHandoff,
  createIssue,
  createMessage,
  createProject,
  editComment,
  editMessage,
  getComment,
  getIssue,
  getMessage,
  getMyState,
  listComments,
  putIssueState,
  resolveComment,
} from "./api";
import { recordClipboard } from "./clipboard";
import { domainObject } from "./foundation-board-transition";
import { bindThreadPlacement, type BoundThreadRoot, verifyThreadReadback } from "./foundation-thread-transition";
import { THREAD_TRANSITIONS } from "./foundation-transition-data";
import { openSpec, setSheet } from "./editor";
import { readHeaderSurface, type HeaderField, type HeaderReading, type HeaderScenario, type HeaderSurface, type HeaderWrite } from "./foundation-state-driver";
import { tabTo } from "./foundation-tooltip-driver";
import { asSession, seedCommentThread, sessionActor, THREAD_SESSION } from "./inbox-threads";
import { gotoIssue } from "./issue-page";
import { nodeRow, rowWords } from "./issue-page-g";
import { composer, composerField } from "./issue-page-l";
import { withIssuePage } from "./issue-page-option";
import { loadThreads, openedRecord, recordBox, recordEntry, threadRow } from "./issue-page-threads";
import { pendingWrites } from "./keyed-writes";
import { commentWithBody } from "./margin-helpers";
import { conversationTurn, openMarginThread } from "./reference-surfaces";
import { expect, type Locator, type Page } from "./test";

const MESSAGE_KEY = "features/conversation/ConversationCards.tsx::MessageByline";
const HANDOFF_KEY = "features/conversation/HandoffTurn.tsx::HandoffTurn";
const REPLY_KEY = "features/conversation/ReplyTurn.tsx::ReplyTurn";
const ENTRY_KEY = "features/dashboard/ThreadItem.tsx::EntryView";
const NODE_KEY = "features/issue-page/NodeRow.tsx::NodeRow";
const RECORD_ENTRY_KEY = "features/issue-page/threads/RecordEntry.tsx::RecordEntry";
const OPENED_KEY = "features/issue-page/threads/ThreadRecord.tsx::OpenedRecord";
const ROW_KEY = "features/issue-page/threads/ThreadRow.tsx::ThreadRow";
const PINNED_KEY = "features/margin/PinnedTab.tsx::PinnedConversation";
const BASE_PINNED_KEY = "features/margin/PinnedTab.tsx::PinnedTab";
const COMMENT_KEY = "features/margin/ThreadCard.tsx::CommentBody";
const CARD_KEY = "features/margin/ThreadCard.tsx::ThreadCard";
const SPEC = "The reading header anchor stays here.";
const REFUSED = "foundation header write refused";
const OUTLINE_REFUSED = "Dispatch refused this message or did not answer, and your words are kept.";
const CONTROLS = 'a[href], button, [tabindex="0"]';

async function seedIssue(title: string) {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "STAT", name: "Reading header states", default_assignee: "alice" });
  return createIssue({ project: "STAT", title, assignee: "alice", priority: 1, spec: SPEC });
}

async function markIssueRead(key: string): Promise<void> {
  await putIssueState(key, { last_read_seq: (await getIssue(key)).last_seq });
}

function authorField(header: Locator): HeaderField {
  return {
    id: "author",
    place: "who",
    locator: header.getByRole("link", { name: THREAD_SESSION.title, exact: true }),
    expected: THREAD_SESSION.title,
  };
}

function pinWrite(page: Page, root: Locator, key: string, item: string): HeaderWrite {
  const pin = root.getByRole("button", { name: /^(?:Pin|Unpin)$/u });
  const changes = pendingWrites(page);
  return {
    completion: "mounted",
    pattern: `**/api/v1/me/issues/${key}/state`,
    method: "PUT",
    start: () => pin.click(),
    pending: async () => {
      await expect(pin).toHaveAttribute("aria-pressed", "true");
      await expect(changes).toContainText("Saving 1 change…");
    },
    failed: async () => {
      await expect(changes).toContainText(REFUSED);
      await expect(changes.getByRole("button", { name: "Retry", exact: true })).toBeVisible();
      expect((await getMyState())[key]?.dismissed ?? []).not.toContain(`pinned_items:${item}`);
    },
    retry: () => changes.getByRole("button", { name: "Retry", exact: true }).click(),
    done: async () => {
      await expect(changes).toHaveCount(0);
      await expect(pin).toHaveAttribute("aria-pressed", "true");
      await expect.poll(async () => (await getMyState())[key]?.dismissed ?? []).toContain(`pinned_items:${item}`);
    },
  };
}

function commentWrite(
  form: Locator,
  key: string,
  body: string,
  parent: string
): HeaderWrite {
  const field = form.getByRole("textbox");
  const send = form.getByRole("button", { name: /^(?:Send|Sending…)$/u });
  return {
    completion: "mounted",
    pattern: `**/api/v1/issues/${key}/comments`,
    method: "POST",
    start: () => send.click(),
    pending: async () => {
      await expect(field).toBeDisabled();
      await expect(field).toHaveValue(body);
    },
    failed: async () => {
      await expect(form.getByRole("alert")).toContainText(REFUSED);
      await expect(field).toHaveValue(body);
      await expect(field).toBeEnabled();
    },
    retry: () => form.getByRole("button", { name: "Retry", exact: true }).click(),
    done: async () => {
      await expect(form.getByRole("alert")).toHaveCount(0);
      await expect(field).toHaveValue("");
      const saved = await commentWithBody(key, undefined, body);
      expect(saved.reply_to).toBe(parent);
      expect((await listComments(key)).filter((comment) => comment.body === body)).toHaveLength(1);
    },
  };
}

async function openMargin(page: Page, width: number, key: string, id: string): Promise<Locator> {
  await page.clock.setFixedTime(Date.now());
  await openSpec(page, key, SPEC);
  await setSheet(page, width < 1280 ? "iphone" : "chromium", true);
  return openMarginThread(page, width < 768 ? "iphone" : "chromium", id);
}

export const scenarios: readonly HeaderScenario[] = [
  {
    key: MESSAGE_KEY,
    completion: { mode: "mounted", anchor: MESSAGE_KEY },
    baseKeys: [MESSAGE_KEY],
    variantIds: ["targeted"],
    async mount(page, width, mode) {
      const issue = await seedIssue("Message byline state");
      const message = await createMessage(issue.key, { body: mode === "head" ? "The message before its author's correction." : "The message header keeps its place." }, asSession());
      if (mode === "head") {
        await editMessage(message.id, { body: "The message header keeps its place." }, asSession());
      }
      await markIssueRead(issue.key);
      const targeted = mode === "base" ? undefined : await createMessage(issue.key, {
        body: "The targeted message owns its header copy.",
        delivery: "btw",
        target: `session:${THREAD_SESSION.session_id}`,
      });
      await page.clock.setFixedTime(Date.now());
      await page.goto(`/issues/${issue.key}/conversation`);
      const root = conversationTurn(page, "message", message.id);
      const title = root.locator('.dispatch-markdown:not([data-markdown-preview]) p').first();
      await expect(title, `${MESSAGE_KEY} idle ${width}px: seeded message`).toHaveText("The message header keeps its place.");
      const legacy = root.locator(":scope > div > div > p").first();
      const base: HeaderSurface = {
        root, header: legacy, title,
        firstControl: legacy.locator(CONTROLS).first(),
        fields: [
          authorField(legacy),
          { id: "created-at", place: "time", locator: legacy.locator("time") },
        ],
      };
      const aliases = { [message.created_at]: "{message-created-at}" };
      if (mode === "base") return { ...base, base, aliases };
      const header = root.locator(":scope > div > div > .design-card-header-frame > .design-card-header");
      if (targeted === undefined) throw new Error("The targeted message was not seeded");
      const target = conversationTurn(page, "message", targeted.id);
      const targetHeader = target.locator(".design-card-header");
      const copy = targetHeader.locator('[data-place="actions"] [data-copy-ref] button');
      const copied = await recordClipboard(page);
      await expect(target).toBeVisible();
      await expect(targetHeader.locator("time")).toHaveAttribute("datetime", targeted.created_at);
      await expect(targetHeader.locator('[data-status-subplace="record"]')).toHaveText("New");
      const targetedReading = await readHeaderSurface({
        root: target,
        header: targetHeader,
        title: target.getByText("The targeted message owns its header copy.", { exact: true }),
        firstControl: targetHeader.locator(CONTROLS).first(),
        fields: [
          { id: "author", place: "who", locator: targetHeader.locator('[data-place="who"]').getByText("alice", { exact: true }), expected: "alice" },
          { id: "created-at", place: "time", locator: targetHeader.locator("time") },
          { id: "record-state", place: "status", locator: targetHeader.locator('[data-status-subplace="record"]'), expected: "New" },
          { id: "copy-ref", place: "actions", locator: copy, expected: "" },
        ],
      }, `${MESSAGE_KEY} targeted ${width}px`);
      await markIssueRead(issue.key);
      await page.goto(`/issues/${issue.key}/conversation`);
      return {
        root, header, title, base, aliases,
        variants: [{ id: "targeted", reading: targetedReading, aliases: { [targeted.created_at]: "{targeted-created-at}" } }],
        firstControl: header.locator(CONTROLS).first(),
        fields: [
          authorField(header),
          { id: "created-at", place: "time", locator: header.locator('[data-place="time"] time') },
          { id: "edited", place: "status", locator: header.locator('[data-status-subplace="wording"]'), expected: "· edited" },
          { id: "copy-ref", place: "content", locator: root.locator(":scope > div > div:last-child [data-copy-ref] button"), expected: "" },
        ],
        write: pinWrite(page, root, issue.key, `message:${message.id}`),
        exercise: async () => {
          await tabTo(page, copy, "Targeted message header copy");
          await page.keyboard.press("Enter");
          await expect.poll(copied).toContain(`dispatch://${issue.key}/message/${targeted.id}`);
        },
      };
    },
  },
  {
    key: HANDOFF_KEY,
    completion: { mode: "mounted", anchor: HANDOFF_KEY },
    baseKeys: [HANDOFF_KEY],
    variantIds: ["unread"],
    async mount(page, width, mode) {
      const issue = await seedIssue("Handoff header state");
      const handoff = await createHandoff(issue.key, "implement", { summary: "The handoff fields remain readable." }, sessionActor());
      await markIssueRead(issue.key);
      const unread = mode === "base" ? undefined : await createHandoff(
        issue.key,
        "implement",
        { summary: "An unread handoff owns its New mark." },
        sessionActor()
      );
      await page.clock.setFixedTime(Date.now());
      await page.goto(`/issues/${issue.key}/conversation`);
      const root = page.locator(`[data-turn="handoff:${handoff.id}"]`);
      await expect(root, `${HANDOFF_KEY} idle ${width}px: seeded handoff`).toBeVisible();
      const legacy = root.locator(":scope > div > div > p").first();
      const base: HeaderSurface = {
        root, header: legacy,
        title: root.getByText("implement handoff, version 1", { exact: true }),
        firstControl: legacy.locator(CONTROLS).first(),
        fields: [
          authorField(legacy),
          { id: "created-at", place: "time", locator: legacy.locator("time") },
          { id: "phase-version", place: "issue", locator: root.getByText("implement handoff, version 1", { exact: true }) },
        ],
      };
      const aliases = { [handoff.created_at]: "{handoff-created-at}" };
      if (mode === "base") return { ...base, base, aliases };
      const header = root.locator(".design-card-header");
      if (unread === undefined) throw new Error("The unread handoff was not seeded");
      const unreadRoot = page.locator(`[data-turn="handoff:${unread.id}"]`);
      const unreadHeader = unreadRoot.locator(".design-card-header");
      await expect(unreadHeader.locator('[data-status-subplace="record"]')).toHaveText("New");
      await expect(unreadHeader.locator("time")).toHaveAttribute("datetime", unread.created_at);
      const unreadReading = await readHeaderSurface({
        root: unreadRoot,
        header: unreadHeader,
        title: unreadHeader.getByText("implement handoff, version 2", { exact: true }),
        firstControl: unreadHeader.locator(CONTROLS).first(),
        fields: [
          { id: "phase-version", place: "issue", locator: unreadHeader.getByText("implement handoff, version 2", { exact: true }), expected: "implement handoff, version 2" },
          authorField(unreadHeader),
          { id: "created-at", place: "time", locator: unreadHeader.locator('[data-place="time"] time') },
          { id: "record-state", place: "status", locator: unreadHeader.locator('[data-status-subplace="record"]'), expected: "New" },
        ],
      }, `${HANDOFF_KEY} unread ${width}px`);
      await markIssueRead(issue.key);
      await page.goto(`/issues/${issue.key}/conversation`);
      return {
        root, header, base, aliases,
        variants: [{ id: "unread", reading: unreadReading, aliases: { [unread.created_at]: "{unread-handoff-created-at}" } }],
        title: header.getByText("implement handoff, version 1", { exact: true }),
        firstControl: header.locator(CONTROLS).first(),
        fields: [
          { id: "phase-version", place: "issue", locator: header.getByText("implement handoff, version 1", { exact: true }), expected: "implement handoff, version 1" },
          authorField(header),
          { id: "created-at", place: "time", locator: header.locator('[data-place="time"] time') },
          { id: "fields-control", place: "content", locator: root.getByRole("button", { name: /^(?:Show fields|Hide fields)$/u }), expected: /^(?:Show fields|Hide fields)$/u },
        ],
        write: pinWrite(page, root, issue.key, `handoff:${handoff.id}`),
        exercise: async () => {
          const disclosure = root.getByRole("button", { name: "Show fields", exact: true });
          await tabTo(page, disclosure, "Handoff field disclosure");
          await page.keyboard.press("Enter");
          await expect(root.locator('[data-handoff-field="summary"]')).toContainText("The handoff fields remain readable.");
          await expect(root.getByRole("button", { name: "Hide fields", exact: true })).toHaveAttribute("aria-expanded", "true");
        },
      };
    },
  },
  {
    key: REPLY_KEY,
    completion: { mode: "mounted", anchor: REPLY_KEY },
    baseKeys: [REPLY_KEY],
    async mount(page, width, mode) {
      const issue = await seedIssue("Reply turn header state");
      const message = await createMessage(issue.key, { body: "The message that starts the thread." });
      const reply = await createMessage(issue.key, { body: mode === "head" ? "The reply before its author's correction." : "The reply header keeps its place.", in_reply_to: message.id }, asSession());
      if (mode === "head") {
        await editMessage(reply.id, { body: "The reply header keeps its place." }, asSession());
      }
      await markIssueRead(issue.key);
      await page.clock.setFixedTime(Date.now());
      await page.goto(`/issues/${issue.key}/conversation`);
      const root = conversationTurn(page, "message", reply.id);
      const title = root.locator('.dispatch-markdown:not([data-markdown-preview]) p').last();
      await expect(title, `${REPLY_KEY} idle ${width}px: seeded reply`).toHaveText("The reply header keeps its place.");
      const legacy = root.locator(":scope > div > p").first();
      const base: HeaderSurface = {
        root, header: legacy, title,
        firstControl: legacy.locator(CONTROLS).first(),
        fields: [
          authorField(legacy),
          { id: "created-at", place: "time", locator: legacy.locator("time") },
        ],
      };
      const aliases = { [reply.created_at]: "{reply-created-at}" };
      if (mode === "base") return { ...base, base, aliases };
      const header = root.locator(":scope > div > .design-card-header-frame > .design-card-header");
      const body = "A real reply to the measured reply.";
      const replyButton = root.getByRole("button", { name: "Reply", exact: true });
      await replyButton.click();
      const form = page.getByRole("form", { name: "Comment composer" }).filter({ visible: true });
      await form.getByRole("textbox").fill(body);
      return {
        root, header, title, base, aliases,
        firstControl: header.locator(CONTROLS).first(),
        fields: [
          authorField(header),
          { id: "created-at", place: "time", locator: header.locator('[data-place="time"] time') },
          { id: "edited", place: "status", locator: header.locator('[data-status-subplace="wording"]'), expected: "· edited" },
        ],
        write: {
          completion: "mounted",
          pattern: `**/api/v1/issues/${issue.key}/messages`,
          method: "POST",
          start: () => form.getByRole("button", { name: "Send", exact: true }).click(),
          pending: async () => {
            await expect(form.getByRole("textbox")).toBeDisabled();
            await expect(replyButton).toBeDisabled();
          },
          failed: async () => {
            await expect(form.getByRole("alert")).toContainText(REFUSED);
            await expect(form.getByRole("textbox")).toHaveValue(body);
          },
          retry: () => form.getByRole("button", { name: "Retry", exact: true }).click(),
          done: async () => {
            const saved = (await getMessage(issue.key, message.id)).replies ?? [];
            expect(saved.filter((post) => post.body === body)).toHaveLength(1);
            expect(saved.find((post) => post.body === body)?.in_reply_to).toBe(reply.id);
            await expect(conversationTurn(page, "message", message.id).getByText(body, { exact: true })).toBeVisible();
          },
        },
      };
    },
  },
  {
    key: ENTRY_KEY,
    baseKeys: [],
    async mount(page, width) {
      const issue = await seedIssue("Dashboard entry header state");
      const thread = await seedCommentThread(issue.key, "The dashboard root remains readable.", "An unread dashboard reply.");
      await withIssuePage(page.context(), "alice");
      await page.clock.setFixedTime(Date.now());
      await gotoIssue(page, `/issues/${issue.key}/dashboard`);
      const root = page.getByTestId(`dashboard-item-thread-${thread}`).locator(`[data-thread-entry="${thread}"]`);
      const title = root.locator(".dispatch-markdown p").first();
      await expect(title, `${ENTRY_KEY} idle ${width}px: seeded root entry`).toHaveText("The dashboard root remains readable.");
      const header = root.locator(":scope > .design-row-frame > .design-row");
      return {
        root, header, title, firstControl: null,
        fields: [
          { id: "author", place: "who", locator: header.locator("p > span[data-author-text]"), expected: "alice" },
          { id: "created-at", place: "time", locator: header.locator("time") },
          { id: "body", place: "content", locator: title, expected: "The dashboard root remains readable." },
        ],
      };
    },
  },
  {
    key: NODE_KEY,
    completion: { mode: "mounted", anchor: NODE_KEY },
    baseKeys: [],
    variantIds: ["typed-open"],
    async mount(page, width) {
      const issue = await seedIssue("Outline row header state");
      const comment = await createComment(issue.key, { body: "The outline comment keeps its place." });
      const ask = await createAsk(issue.key, { question: "Does the typed outline row retain its state?" }, asSession());
      await withIssuePage(page.context(), "alice");
      await page.clock.setFixedTime(Date.now());
      await gotoIssue(page, `/issues/${issue.key}/conversation`);
      const typed = nodeRow(page, ask.id).first();
      await expect(typed).toBeVisible();
      await expect(typed.locator("[data-node-time]")).toHaveAttribute("datetime", ask.created_at);
      const typedReading = await readHeaderSurface({
        root: typed,
        header: typed.locator(":scope > .design-row"),
        title: rowWords(typed),
        firstControl: typed,
        fields: [
          { id: "words", place: "issue", locator: rowWords(typed), expected: "Does the typed outline row retain its state?" },
          { id: "kind", place: "kind", locator: typed.locator("[data-node-tag]"), expected: "question" },
          { id: "author", place: "who", locator: typed.locator("[data-node-author]"), expected: "Release bot" },
          { id: "created-at", place: "time", locator: typed.locator("[data-node-time]") },
          { id: "record-state", place: "status", locator: typed.locator('[data-node-state="open"]'), expected: "Open" },
        ],
      }, `${NODE_KEY} typed ${width}px`);
      const root = nodeRow(page, comment.id).first();
      await expect(root, `${NODE_KEY} idle ${width}px: seeded outline row`).toBeVisible();
      await root.getByText("The outline comment keeps its place.", { exact: true }).click();
      await expect(root).toBeFocused();
      await page.keyboard.press("o");
      await expect(root.getByRole("button", { name: "Let it close", exact: true })).toBeVisible();
      await page.keyboard.press("r");
      const box = composer(page);
      const field = composerField(page);
      await expect(field).toBeFocused();
      const body = "The outline reply reached its comment.";
      await field.fill(body);
      const header = root.locator(":scope > .design-row");
      return {
        root, header, title: rowWords(root), firstControl: root,
        variants: [{ id: "typed-open", reading: typedReading, aliases: { [ask.created_at]: "{outline-ask-created-at}" } }],
        aliases: { [comment.created_at]: "{outline-created-at}" },
        fields: [
          { id: "words", place: "issue", locator: rowWords(root), expected: "The outline comment keeps its place." },
          { id: "author", place: "who", locator: root.locator("[data-node-author]"), expected: "alice" },
          { id: "created-at", place: "time", locator: root.locator("[data-node-time]") },
        ],
        write: {
          completion: "mounted",
          pattern: `**/api/v1/issues/${issue.key}/comments`,
          method: "POST",
          start: () => field.press("Enter"),
          pending: async () => {
            await expect(box.getByRole("button", { name: "Sending…", exact: true })).toBeVisible();
          },
          failed: async () => {
            await expect(box.getByRole("alert")).toContainText(OUTLINE_REFUSED);
            await expect(field).toHaveValue(body);
          },
          retry: () => box.getByRole("button", { name: "Retry", exact: true }).click(),
          done: async () => {
            await expect(box.getByRole("alert")).toHaveCount(0);
            const saved = await commentWithBody(issue.key, undefined, body);
            expect(saved.reply_to).toBe(comment.id);
            expect((await listComments(issue.key)).filter((post) => post.body === body)).toHaveLength(1);
            await expect(root).toBeVisible();
          },
        },
      };
    },
  },
  {
    key: RECORD_ENTRY_KEY,
    completion: { mode: "mounted", anchor: RECORD_ENTRY_KEY },
    baseKeys: [],
    async mount(page, width) {
      const issue = await seedIssue("Opened entry header state");
      const comment = await createComment(issue.key, { body: "The opened entry keeps its place." });
      await withIssuePage(page.context(), "alice");
      await page.clock.setFixedTime(Date.now());
      await loadThreads(page, issue.key, comment.id);
      const root = recordEntry(page, comment.id);
      const title = root.locator(".dispatch-markdown p").first();
      await expect(title, `${RECORD_ENTRY_KEY} idle ${width}px: seeded entry`).toHaveText("The opened entry keeps its place.");
      const reply = root.getByRole("button", { name: "Reply", exact: true });
      await reply.click();
      const form = recordBox(page, comment.id).getByRole("form", { name: "Comment composer" });
      const body = "The opened entry received one reply.";
      await form.getByRole("textbox").fill(body);
      const header = root.locator(":scope > .design-row-frame > .design-row");
      const fullTime = await page.evaluate((at) => new Date(at).toLocaleString(), comment.created_at);
      return {
        root, header, title, firstControl: reply,
        aliases: { [comment.created_at]: "{entry-created-at}" },
        fields: [
          { id: "author", place: "who", locator: header.locator("[data-author-text]").first(), expected: "alice" },
          { id: "created-at", place: "time", locator: header.locator("p time") },
          { id: "full-time", place: "content", locator: root.locator("[data-timestamp-fact] dd time"), expected: fullTime },
        ],
        write: {
          ...commentWrite(form, issue.key, body, comment.id),
          done: async () => {
            const saved = await commentWithBody(issue.key, undefined, body);
            expect(saved.reply_to).toBe(comment.id);
            expect((await getComment(comment.id)).replies?.filter((post) => post.body === body)).toHaveLength(1);
            await expect(recordBox(page, comment.id)).toHaveCount(0);
            await expect(recordEntry(page, saved.id)).toBeVisible();
          },
        },
      };
    },
  },
  {
    key: OPENED_KEY,
    baseKeys: [],
    async mount(page, width) {
      const issue = await seedIssue("Opened record header state");
      const comment = await createComment(issue.key, { body: "A record with a persistent heading." });
      await withIssuePage(page.context(), "alice");
      await page.clock.setFixedTime(Date.now());
      await loadThreads(page, issue.key, comment.id);
      const root = openedRecord(page);
      const title = root.getByRole("heading", { name: "Comment", level: 2, exact: true });
      await expect(title, `${OPENED_KEY} idle ${width}px: seeded record heading`).toBeVisible();
      const header = root.locator(":scope > .design-row-frame > .design-row");
      const link = root.locator("[data-thread-node-link]");
      return {
        root, header, title, firstControl: link,
        fields: [
          { id: "kind", place: "kind", locator: title, expected: "Comment" },
          { id: "conversation-link", place: "content", locator: link, expected: "Open in Conversation" },
        ],
        exercise: async () => {
          await tabTo(page, link, "Opened record conversation link");
          await page.keyboard.press("Enter");
          await expect(nodeRow(page, comment.id).first()).toBeVisible();
          await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}/comments/${comment.id}$`, "u"));
        },
      };
    },
  },
  {
    key: ROW_KEY,
    baseKeys: [],
    async mount(page, width) {
      const issue = await seedIssue("Thread list row header state");
      const comment = await createComment(issue.key, { body: "The thread row keeps its live summary." });
      const reply = await createComment(issue.key, { body: "A second person joins.", reply_to: comment.id }, { login: "bob" });
      await withIssuePage(page.context(), "alice");
      await page.clock.setFixedTime(Date.now());
      await loadThreads(page, issue.key);
      const root = threadRow(page, comment.id);
      const title = root.locator("[data-thread-first-line]");
      await expect(title, `${ROW_KEY} idle ${width}px: seeded list row`).toHaveText("The thread row keeps its live summary.");
      const header = root.locator(".design-row");
      const link = root.getByRole("link");
      const fullTime = await page.evaluate((at) => new Date(at).toLocaleString(), reply.created_at);
      return {
        root, header, title, firstControl: link,
        aliases: { [reply.created_at]: "{thread-activity-at}" },
        fields: [
          { id: "kind", place: "kind", locator: root.locator("[data-thread-kind]"), expected: "Comment" },
          { id: "last-activity", place: "time", locator: root.locator("[data-thread-activity] time") },
          { id: "unread", place: "status", locator: root.locator("[data-thread-mark]"), expected: "1" },
          { id: "summary", place: "issue", locator: title, expected: "The thread row keeps its live summary." },
          { id: "reader", place: "who", locator: root.locator("[data-thread-person]").filter({ hasText: /^alice$/u }), expected: "alice" },
          { id: "other-person", place: "who", locator: root.locator("[data-thread-person]").filter({ hasText: /^bob$/u }), expected: "bob" },
          { id: "full-time", place: "content", locator: root.locator("[data-timestamp-fact] dd time"), expected: fullTime },
        ],
        exercise: async () => {
          await expect(link).toHaveAccessibleName(/Comment .*The thread row keeps its live summary\. .*alice.*bob/u);
          expect(await link.getAttribute("aria-labelledby")).toBeTruthy();
          const fact = root.locator("[data-timestamp-fact]");
          const factId = await fact.getAttribute("id");
          if (factId === null) throw new Error("Thread row full-time fact has no id");
          await expect(link).toHaveAttribute("aria-describedby", factId);
          await expect(link).not.toHaveAccessibleName(new RegExp(fullTime.replace(/[.*+?^${}()|[\]\\]/gu, "\\$&"), "u"));
          await tabTo(page, link, "Thread list row link");
          await page.keyboard.press("Enter");
          await expect(openedRecord(page)).toHaveAttribute("data-thread-record", comment.id);
          await expect(recordEntry(page, reply.id)).toBeVisible();
        },
      };
    },
  },
  {
    key: PINNED_KEY,
    baseKeys: [BASE_PINNED_KEY],
    async mount(page, width, mode) {
      const issue = await seedIssue("Pinned conversation header state");
      const comment = await createComment(issue.key, { body: mode === "head" ? "The pinned conversation before its author's correction." : "The pinned conversation remains readable." }, asSession());
      if (mode === "head") {
        await editComment(comment.id, { body: "The pinned conversation remains readable." }, asSession());
      }
      await putIssueState(issue.key, { dismissed: [`pinned_items:comment:${comment.id}`] });
      await page.clock.setFixedTime(Date.now());
      await openSpec(page, issue.key, SPEC);
      await setSheet(page, width < 1280 ? "iphone" : "chromium", true);
      const margin = page.getByTestId("margin-sheet");
      await margin.getByRole("tab", { name: "Pinned", exact: true }).click();
      const root = margin.getByRole("article").filter({ hasText: "The pinned conversation remains readable." });
      const title = root.locator('.dispatch-markdown:not([data-markdown-preview]) p').first();
      await expect(title, `${PINNED_KEY} idle ${width}px: seeded pinned record`).toHaveText("The pinned conversation remains readable.");
      const legacy = root.locator(":scope > div > div > p");
      const base: HeaderSurface = {
        root, header: legacy, title,
        firstControl: legacy.locator(CONTROLS).first(),
        fields: [
          authorField(legacy),
          { id: "created-at", place: "time", locator: legacy.locator("time") },
        ],
      };
      const aliases = { [comment.created_at]: "{pinned-created-at}" };
      if (mode === "base") return { ...base, base, baseSurfaces: { [BASE_PINNED_KEY]: base }, aliases };
      const header = root.locator(".design-card-header");
      return {
        root, header, title, base, baseSurfaces: { [BASE_PINNED_KEY]: base }, aliases,
        firstControl: header.locator(CONTROLS).first(),
        fields: [
          authorField(header),
          { id: "created-at", place: "time", locator: header.locator('[data-place="time"] time') },
          { id: "edited", place: "status", locator: header.locator('[data-status-subplace="wording"]'), expected: "· edited" },
        ],
        exercise: async () => {
          const unpin = root.getByRole("button", { name: "Unpin", exact: true });
          await tabTo(page, unpin, "Pinned conversation Unpin");
          await page.keyboard.press("Enter");
          await expect(root).toHaveCount(0);
          await expect.poll(async () => (await getMyState())[issue.key]?.dismissed ?? []).not.toContain(`pinned_items:comment:${comment.id}`);
          await expect(margin.getByText("No pinned items.", { exact: true })).toBeVisible();
        },
      };
    },
  },
  {
    key: COMMENT_KEY,
    baseKeys: [COMMENT_KEY],
    async mount(page, width, mode) {
      const issue = await seedIssue("Margin reply header state");
      const comment = await createComment(issue.key, { body: "The anchored margin root.", anchor: { artifact: "spec", quote: SPEC } });
      const reply = await createComment(issue.key, { body: mode === "head" ? "The margin reply before its author's correction." : "The margin reply remains readable.", reply_to: comment.id }, asSession());
      if (mode === "head") {
        await editComment(reply.id, { body: "The margin reply remains readable." }, asSession());
      }
      const copied = await recordClipboard(page);
      const card = await openMargin(page, width, issue.key, comment.id);
      const root = card.locator("[data-reply]").filter({ has: page.getByText("The margin reply remains readable.", { exact: true }) });
      const title = root.locator('.dispatch-markdown:not([data-markdown-preview]) p').first();
      await expect(title, `${COMMENT_KEY} idle ${width}px: seeded margin reply`).toHaveText("The margin reply remains readable.");
      const legacy = root.locator(":scope > p").last();
      const copy = root.locator("[data-copy-ref] button");
      const base: HeaderSurface = {
        root, header: legacy, title,
        firstControl: legacy.locator(CONTROLS).first(),
        fields: [
          authorField(legacy),
          { id: "created-at", place: "time", locator: legacy.locator("time") },
          { id: "copy-ref", place: "actions", locator: copy },
        ],
      };
      const aliases = { [reply.created_at]: "{margin-reply-created-at}" };
      if (mode === "base") return { ...base, base, aliases };
      const header = root.locator(".design-card-header");
      return {
        root, header, title, base, aliases,
        firstControl: header.locator(CONTROLS).first(),
        fields: [
          authorField(header),
          { id: "created-at", place: "time", locator: header.locator('[data-place="time"] time') },
          { id: "edited", place: "status", locator: header.locator('[data-status-subplace="wording"]'), expected: "· edited" },
          { id: "copy-ref", place: "actions", locator: copy },
        ],
        exercise: async () => {
          await expect(copy).toHaveAccessibleName(/Copy reference/iu);
          await tabTo(page, copy, "Margin reply copy reference");
          await page.keyboard.press("Enter");
          await expect.poll(copied).toContain(`dispatch://${issue.key}/comment/${reply.id}`);
        },
      };
    },
  },
  {
    key: CARD_KEY,
    completion: { mode: "transition", anchor: CARD_KEY },
    nativeCases: THREAD_TRANSITIONS.map((entry) => ({
      id: `${entry.tuple.host}-${entry.tuple.disclosure}`, widths: entry.widths,
      completion: { mode: "transition", anchor: CARD_KEY, transition: entry.tuple },
    })),
    baseKeys: [CARD_KEY],
    variantIds: ["suggestion"],
    async mount(page, width, mode, run) {
      const issue = await seedIssue("Margin card header state");
      const comment = await createComment(issue.key, { body: mode === "head" ? "The margin card before its author's correction." : "The margin card keeps its place.", anchor: { artifact: "spec", quote: SPEC } });
      if (mode === "head") {
        await editComment(comment.id, { body: "The margin card keeps its place." });
      }
      const settled = await createComment(issue.key, { body: "A previously resolved margin thread.", anchor: { artifact: "spec", quote: SPEC } });
      const suggestion = mode === "base" ? undefined : await createComment(issue.key, {
        body: "The suggested reading preserves its header fields.",
        anchor: { artifact: "spec", quote: SPEC },
        suggestion: { replace_with: "The reading header anchor stays in place." },
      });
      await resolveComment(settled.id);
      const copied = await recordClipboard(page);
      let suggestionReading: HeaderReading | undefined;
      if (suggestion !== undefined) {
        const suggested = await openMargin(page, width, issue.key, suggestion.id);
        const suggestedHeader = suggested.locator(":scope > .design-card-header-frame > .design-card-header");
        await expect(suggestedHeader.locator("time")).toHaveAttribute("datetime", suggestion.created_at);
        suggestionReading = await readHeaderSurface({
          root: suggested,
          header: suggestedHeader,
          title: suggested.getByText("The suggested reading preserves its header fields.", { exact: true }),
          firstControl: suggestedHeader.locator(CONTROLS).first(),
          fields: [
            { id: "kind", place: "kind", locator: suggestedHeader.locator('[data-place="kind"]'), expected: "Suggestion" },
            { id: "author", place: "who", locator: suggestedHeader.locator('[data-place="who"] [data-person-part="name"]'), expected: "alice" },
            { id: "author-separator", place: "who", locator: suggestedHeader.locator('[data-place="who"] [data-person-part="inline-suffix"]'), expected: "·" },
            { id: "created-at", place: "time", locator: suggestedHeader.locator("time") },
            { id: "copy-ref", place: "actions", locator: suggestedHeader.locator("[data-copy-ref] button"), expected: "" },
            { id: "accept", place: "actions", locator: suggestedHeader.getByRole("button", { name: "Accept suggestion", exact: true }), expected: "Accept" },
            { id: "reject", place: "actions", locator: suggestedHeader.getByRole("button", { name: "Reject suggestion", exact: true }), expected: "Reject" },
          ],
        }, `${CARD_KEY} suggestion ${width}px`);
      }
      const root = await openMargin(page, width, issue.key, comment.id);
      const selected = mode === "base" ? undefined : THREAD_TRANSITIONS.find((entry) => `${entry.tuple.host}-${entry.tuple.disclosure}` === run?.caseId);
      if (mode === "head" && selected === undefined) throw new Error("Thread requires an explicit host/disclosure/operation before mounting");
      const resolvedOpen = mode === "base" || selected?.tuple.disclosure === "resolved-open";
      if (width >= 768 && resolvedOpen) {
        await page.getByTestId("margin-sheet").getByRole("button", { name: "Resolved (1)", exact: true }).click();
        await expect(page.getByRole("region", { name: "Resolved", exact: true })).toBeVisible();
      }
      const title = root.locator('.dispatch-markdown:not([data-markdown-preview]) p').first();
      await expect(title, `${CARD_KEY} idle ${width}px: seeded margin card`).toHaveText("The margin card keeps its place.");
      const legacy = root.locator(":scope > p").filter({ has: page.locator("time") }).first();
      const base: HeaderSurface = {
        root, header: legacy, title,
        firstControl: legacy.locator(CONTROLS).first(),
        fields: [
          { id: "author", place: "who", locator: legacy.locator(":scope > span").filter({ has: page.locator("time") }), text: { ownRange: { raw: "alice · ", start: 0, end: 5 } }, expected: "alice" },
          { id: "author-separator", place: "who", locator: legacy.locator(":scope > span").filter({ has: page.locator("time") }), text: { ownRange: { raw: "alice · ", start: 5, end: 8 } }, expected: "·" },
          { id: "created-at", place: "time", locator: legacy.locator("time") },
          { id: "copy-ref", place: "actions", locator: legacy.locator("[data-copy-ref] button") },
        ],
      };
      const aliases = { [comment.created_at]: "{margin-root-created-at}" };
      if (mode === "base") return { ...base, base, aliases };
      const header = root.locator(":scope > .design-card-header-frame > .design-card-header");
      const resolve = root.getByRole("button", { name: "Resolve", exact: true });
      if (selected === undefined) throw new Error("Thread has no source-bound head tuple");
      const originalRoot = (await getComment(comment.id)).comment;
      const originalList = await listComments(issue.key);
      const roots: BoundThreadRoot[] = originalList.flatMap((entry) => {
        if (entry.reply_to !== null || entry.anchor?.artifact_id !== issue.primary_artifact_id) return [];
        return [{ id: entry.id, resolved: entry.resolved, anchor: entry.anchor }];
      });
      expect(roots.some((entry) => entry.id === settled.id && entry.resolved), "Thread genuine resolved member belongs to the visible artifact").toBe(true);
      const bound = await bindThreadPlacement(page, comment.id, roots, width, resolvedOpen);
      const cards = page.locator(`article[data-margin-item="${comment.id}"]`).filter({ visible: true });
      const outside = width === 390
        ? page.getByRole("dialog", { name: "Thread", exact: true }).getByRole("button", { name: "Back", exact: true })
        : page.getByTestId("margin-sheet").getByRole("tab", { name: "Comments", exact: true });
      const surface = (): HeaderSurface => ({
        root, header, title, firstControl: header.locator(CONTROLS).first(),
        fields: [
          { id: "author", place: "who", locator: header.locator('[data-place="who"] [data-person-part="name"]'), expected: "alice" },
          { id: "author-separator", place: "who", locator: header.locator('[data-place="who"] [data-person-part="inline-suffix"]'), expected: "·" },
          { id: "created-at", place: "time", locator: header.locator('[data-place="time"] time') },
          { id: "state", place: "status", locator: header.locator('[data-place="status"]'), expected: /· edited/u },
          { id: "copy-ref", place: "actions", locator: header.locator("[data-copy-ref] button") },
        ],
      });
      let savedRoot: Record<string, unknown> | undefined;
      return {
        root, header, title, base, aliases,
        variants: suggestionReading === undefined || suggestion === undefined ? [] : [{
          id: "suggestion",
          reading: suggestionReading,
          aliases: { [suggestion.created_at]: "{suggestion-created-at}" },
        }],
        firstControl: header.locator(CONTROLS).first(),
        fields: [
          { id: "author", place: "who", locator: header.locator('[data-place="who"] [data-person-part="name"]'), expected: "alice" },
          { id: "author-separator", place: "who", locator: header.locator('[data-place="who"] [data-person-part="inline-suffix"]'), expected: "·" },
          { id: "created-at", place: "time", locator: header.locator('[data-place="time"] time') },
          { id: "state", place: "status", locator: header.locator('[data-place="status"]'), expected: /· edited/u },
          { id: "copy-ref", place: "actions", locator: header.locator("[data-copy-ref] button") },
        ],
        exercise: async () => {
          const copy = header.locator("[data-copy-ref] button");
          await tabTo(page, copy, "Margin root copy reference");
          await page.keyboard.press("Enter");
          await expect.poll(copied).toContain(`dispatch://${issue.key}/comment/${comment.id}`);
        },
        write: {
          completion: "transition",
          tuple: selected.tuple,
          subject: {
            id: comment.id, surface: { id: `Issue ${issue.key}/complete review and Thread modal`, root: page.locator("body") },
            cards, identity: { locator: root, attribute: "data-margin-item", expected: comment.id },
            facts: { root: originalRoot, owner: issue.key, visibleArtifact: issue.primary_artifact_id, anchor: comment.anchor, selected: comment.id, expanded: comment.id, resolvedOpen, heldReply: false, ownerComments: originalList },
          },
          request: { path: `/api/v1/comments/${comment.id}/resolve`, route: /\/api\/v1\/comments\/[^/]+\/(?:resolve|reopen)(?:\?.*)?$/u, body: {} },
          placement: bound.placement,
          surface,
          contents: [
            { id: "resolve", place: "body-action", node: root.getByRole("button", { name: /^(?:Resolve|Reopen)$/u }), room: root.getByRole("button", { name: /^(?:Resolve|Reopen)$/u }).locator("xpath=.."), present: { idle: true, pending: true, failed: true, rollback: true, retry: true, done: true }, persistentBox: true },
            { id: "saving", place: "status/write", node: header.locator('[data-status-subplace="write"] > span'), room: header.locator('[data-place="status"]'), present: { idle: false, pending: true, failed: false, rollback: false, retry: true, done: false } },
            { id: "resolved", place: "status/record", node: header.locator('[data-status-subplace="record"] > span'), room: header.locator('[data-place="status"]'), present: { idle: false, pending: false, failed: false, rollback: false, retry: false, done: true } },
            { id: "refusal", place: "action-error", node: root.getByRole("alert"), room: { unresolved: "The real trailing QueryError has no source-approved fixed readable reservation. Its unbounded multiline message and Retry cannot gain an invented height, clipping, scroll container or trailing-geometry exemption." }, present: { idle: false, pending: false, failed: true, rollback: true, retry: false, done: false } },
          ],
          readback: {
            paths: [`/api/v1/comments/${comment.id}`, `/api/v1/issues/${issue.key}/comments`],
            verify: (bodies) => {
              savedRoot = domainObject(domainObject(bodies[0], "Fresh Thread response").comment, "Fresh Thread root");
              return verifyThreadReadback(bodies, domainObject(originalRoot, "Bound original Thread"), originalList.map((entry) => domainObject(entry, "Bound owner comment")), bound.expectedOrder);
            },
          },
          focus: {
            owned: width === 390 || !resolvedOpen ? {} : { target: root.getByRole("textbox", { name: "Reply", exact: true }) },
            lost: { target: outside, movedTarget: outside, movePending: () => outside.click() },
          },
          pattern: `**/api/v1/comments/${comment.id}/resolve`,
          method: "POST",
          start: () => resolve.click(),
          pending: async () => {
            await expect(root).toHaveAttribute("aria-busy", "true");
            await expect(header.locator('[data-status-subplace="write"]')).toHaveText("Saving…");
            await expect(root.getByRole("button", { name: "Reopen", exact: true })).toBeVisible();
            await expect(header.locator('[data-status-subplace="record"] > span')).toHaveCount(0);
            if (width >= 768) await expect(root.getByRole("textbox", { name: "Reply", exact: true }), "Expanded list remount keeps the source reply-prefill landing").toBeFocused();
          },
          failed: async () => {
            await expect(root.getByRole("alert")).toContainText(REFUSED);
            await expect(root).not.toHaveAttribute("aria-busy", "true");
            if (width >= 768) await expect(root.getByRole("textbox", { name: "Reply", exact: true }), "Failure remount restores the source reply-prefill landing").toBeFocused();
          },
          retry: () => root.getByRole("button", { name: "Retry", exact: true }).click(),
          done: async () => {
            if (width >= 768 && !resolvedOpen) {
              await expect(cards).toHaveCount(0);
              return;
            }
            await expect(root.getByRole("alert")).toHaveCount(0);
            await expect(root.getByRole("button", { name: "Reopen", exact: true })).toBeVisible();
            await expect(header.locator('[data-status-subplace="record"]')).toContainText("Resolved by alice");
            if (savedRoot === undefined) throw new Error("Thread done has no fresh saved resolver/time");
            await expect(header.locator('[data-status-subplace="record"] time')).toHaveAttribute("datetime", String(savedRoot.resolved_at));
          },
        },
      };
    },
  },
];
