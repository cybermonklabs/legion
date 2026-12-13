import { setLiveSessions } from "./agents";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  editComment,
  getAsk,
  getIssue,
  listComments,
  listMyReplies,
  markThreadRead,
} from "./api";
import { expiredCredentialRequest, setPendingCredentialRequests } from "./fake-broker-helpers";
import { controlRow } from "./filters";
import { readHeaderSurface, type HeaderField, type HeaderScenario, type HeaderSurface } from "./foundation-state-driver";
import { tabTo } from "./foundation-tooltip-driver";
import { usesFakeBroker } from "./harness-broker";
import { drawer, peekTrigger } from "./inbox-drawer";
import { hidePhoneOptions, showPhoneOptions } from "./inbox-filter";
import { headControls, inboxRow, readingView, selectRow } from "./inbox-pane";
import {
  asSession,
  holdReadMarks,
  openThread,
  replyRowId,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { isPhone } from "./reading-pane";
import { conversationTurn } from "./reference-surfaces";
import { setExpanded } from "./settled";
import { expect, type Page } from "./test";

const REQUEST_SUMMARY_KEY = "features/credentials/CredentialRequestsSection.tsx::RequestSummary";
const PENDING_ROW_KEY = "features/credentials/CredentialRequestsSection.tsx::PendingRowLine";
const EXPIRED_ROW_KEY = "features/credentials/CredentialRequestsSection.tsx::ExpiredRowLines";
const ASK_REPLY_KEY = "features/inbox/AskThread.tsx::AskReply";
const SHORT_ROW_KEY = "features/inbox/Inbox.tsx::ShortRowFrame";
const BASE_THREAD_SHORT_ROW_KEY = "features/inbox/Inbox.tsx::ThreadShortRow";
const INBOX_CARD_ROW_KEY = "features/inbox/Inbox.tsx::InboxCardRow";
const READING_PANE_HEAD_KEY = "features/inbox/ReadingPaneHead.tsx::ReadingPaneHead";
const THREAD_PANE_HEAD_KEY = "features/inbox/ReadingPaneHead.tsx::ThreadPaneHead";
const THREAD_TURN_KEY = "features/inbox/ThreadBody.tsx::ThreadTurnView";
const THREAD_ROW_CARD_KEY = "features/inbox/ThreadRowCard.tsx::ThreadRowCard";

function requireFakeBroker(caller: string): void {
  if (!usesFakeBroker) {
    throw new Error(`${caller}: c-states requires the fake secrets broker (usesFakeBroker)`);
  }
}

async function openInboxDrawer(page: Page): Promise<void> {
  await page.goto("/agents");
  await peekTrigger(page).click();
  await expect(drawer(page)).toBeVisible();
}

async function clickMarkAllRead(page: Page): Promise<void> {
  if (isPhone(page)) {
    await showPhoneOptions(page);
    await page
      .getByRole("dialog", { name: "Inbox options" })
      .getByRole("button", { exact: true, name: "Mark all read" })
      .click();
    await hidePhoneOptions(page);
    return;
  }
  await controlRow(page).getByRole("button", { exact: true, name: "More" }).click();
  await page
    .getByRole("menu", { name: "More" })
    .getByRole("menuitem", { exact: true, name: "Mark all read" })
    .click();
}

async function shutPhoneMore(page: Page): Promise<void> {
  if (!isPhone(page)) return;
  const more = readingView(page).getByRole("button", { exact: true, name: "More" });
  await setExpanded("the reading view's More", more, "shut");
}

export const scenarios: readonly HeaderScenario[] = [
  {
    key: REQUEST_SUMMARY_KEY,
    baseKeys: [],
    async mount(page, width) {
      requireFakeBroker(REQUEST_SUMMARY_KEY);
      const requestedAt = new Date(Date.now() - 5_000).toISOString();
      await setPendingCredentialRequests([
        {
          approver: "alice",
          dispatch_scopes: ["person"],
          identifiers: ["worker-7.internal.example"],
          kind: "launcher_credential",
          reason: "Sign in for the release check",
          record_id: "cred-summary-1",
          requested_at: requestedAt,
          session: { enrollment: null, request: null },
        },
      ]);
      await page.goto("/");
      const region = page.getByRole("region", { name: "Credential requests" });
      const root = region.getByRole("listitem").filter({ hasText: "worker-7.internal.example" });
      await expect(root, `${REQUEST_SUMMARY_KEY} idle ${width}px seeded sign-in`).toBeVisible();
      const header = root.locator("[data-credential-summary] > .design-row");
      const link = root.getByRole("link", {
        name: /Dispatch sign-in.*worker-7\.internal\.example.*asks for Act as you/s,
      });
      const title = header.getByText("worker-7.internal.example", { exact: true });
      return {
        root,
        header,
        title,
        firstControl: link,
        aliases: { [requestedAt]: "{credential-requested-at}" },
        fields: [
          {
            id: "kind",
            place: "kind",
            locator: header.getByText("Dispatch sign-in", { exact: true }),
            expected: "Dispatch sign-in",
          },
          {
            id: "identifiers",
            place: "issue",
            locator: title,
            expected: "worker-7.internal.example",
          },
          {
            id: "scopes",
            place: "issue",
            locator: header.getByText("asks for Act as you", { exact: true }),
            expected: "asks for Act as you",
          },
          {
            id: "requested-at",
            place: "time",
            locator: header.locator("time"),
          },
          {
            id: "reason",
            place: "content",
            locator: root.getByText("Sign in for the release check", { exact: true }),
            expected: "Sign in for the release check",
          },
        ],
        exercise: async () => {
          await expect(link).toHaveAttribute("href", "/credentials/machine");
        },
      };
    },
  },
  {
    key: PENDING_ROW_KEY,
    baseKeys: [],
    async mount(page, width) {
      requireFakeBroker(PENDING_ROW_KEY);
      const requestedAt = new Date(Date.now() - 5_000).toISOString();
      const approveUrl = "https://secrets.internal.example/approve/cred-pending-1";
      await setPendingCredentialRequests([
        {
          approve_url: approveUrl,
          approver: "alice",
          dispatch_scopes: null,
          identifiers: ["LEDGER_API_KEY"],
          kind: "agent_secret",
          reason: "",
          record_id: "cred-pending-1",
          requested_at: requestedAt,
          session: { enrollment: null, request: null },
        },
        {
          approver: "alice",
          dispatch_scopes: null,
          identifiers: ["FALLBACK_SECRET_KEY"],
          kind: "agent_secret",
          reason: "",
          record_id: "cred-pending-plain",
          requested_at: requestedAt,
          session: { enrollment: null, request: null },
        },
      ]);
      await page.goto("/");
      const region = page.getByRole("region", { name: "Credential requests" });
      const root = region.getByRole("listitem").filter({ hasText: "LEDGER_API_KEY" });
      await expect(root, `${PENDING_ROW_KEY} idle ${width}px seeded secret row`).toBeVisible();
      const link = root.getByRole("link", { name: /Secret request.*LEDGER_API_KEY/s });
      const title = root.getByText("LEDGER_API_KEY", { exact: true });
      const plainRow = region.getByRole("listitem").filter({ hasText: "FALLBACK_SECRET_KEY" });
      return {
        root,
        headerless: true,
        title,
        firstControl: link,
        aliases: { [requestedAt]: "{pending-requested-at}" },
        fields: [
          {
            id: "kind",
            place: "content",
            locator: root.getByText("Secret request", { exact: true }),
            expected: "Secret request",
          },
          {
            id: "identifiers",
            place: "content",
            locator: title,
            expected: "LEDGER_API_KEY",
          },
          {
            id: "requested-at",
            place: "content",
            locator: root.locator("time"),
            expected: /\S/u,
          },
          {
            id: "session",
            place: "content",
            locator: root.getByText("No session named.", { exact: true }),
            expected: "No session named.",
          },
        ],
        exercise: async () => {
          await expect(link).toHaveAttribute("href", approveUrl);
          await expect(root.getByText("Expired", { exact: true })).toHaveCount(0);
          await expect(root.getByRole("button", { name: /^Dismiss/u })).toHaveCount(0);
          await expect(plainRow).toBeVisible();
          await expect(plainRow.locator("a")).toHaveCount(0);
        },
      };
    },
  },
  {
    key: EXPIRED_ROW_KEY,
    completion: { mode: "removed", anchor: EXPIRED_ROW_KEY },
    baseKeys: [],
    async mount(page, width) {
      requireFakeBroker(EXPIRED_ROW_KEY);
      const requestedAt = new Date(Date.now() - 120_000).toISOString();
      const deadline = new Date(Date.now() - 60_000).toISOString();
      const recordId = "cred-expired-1";
      await setPendingCredentialRequests([
        expiredCredentialRequest(
          {
            approve_url: "https://secrets.internal.example/approve/cred-expired-1",
            approver: "alice",
            dispatch_scopes: null,
            identifiers: ["RETIRED_API_KEY"],
            kind: "agent_secret",
            reason: "",
            record_id: recordId,
            requested_at: requestedAt,
            session: { enrollment: null, request: null },
          },
          deadline
        ),
      ]);
      await page.goto("/");
      const region = page.getByRole("region", { name: "Credential requests" });
      const root = region.getByRole("listitem").filter({ hasText: "RETIRED_API_KEY" });
      await expect(root, `${EXPIRED_ROW_KEY} idle ${width}px seeded expired row`).toBeVisible();
      const header = root.locator("[data-credential-expired] > .design-row");
      const title = header.getByText("RETIRED_API_KEY", { exact: true });
      const dismissButton = header.getByRole("button", {
        exact: true,
        name: "Dismiss expired secret request RETIRED_API_KEY",
      });
      const outside = isPhone(page)
        ? page.getByRole("button", { name: "Inbox options", exact: true })
        : page.getByRole("searchbox", { name: "Search asks", exact: true });
      const response = await page.request.get("/api/v1/credential-requests?approver=me");
      expect(response.ok(), "ExpiredRowLines: fresh original credential list").toBe(true);
      const before: unknown = await response.json();
      if (before === null || typeof before !== "object" || !("pending" in before) || !Array.isArray(before.pending)) {
        throw new Error("ExpiredRowLines: original authoritative read has no pending list");
      }
      expect(before.pending.filter((row) => row.record_id === recordId).map((row) => ({
        record_id: row.record_id, identifiers: row.identifiers, requested_at: row.requested_at,
      })), "ExpiredRowLines: unique original record/summary identity").toEqual([{
        record_id: recordId, identifiers: ["RETIRED_API_KEY"], requested_at: requestedAt,
      }]);
      return {
        root,
        header,
        title,
        firstControl: dismissButton,
        aliases: {
          [requestedAt]: "{expired-requested-at}",
          [deadline]: "{expired-deadline}",
        },
        fields: [
          {
            id: "kind",
            place: "kind",
            locator: header.getByText("Secret request", { exact: true }),
            expected: "Secret request",
          },
          {
            id: "identifiers",
            place: "issue",
            locator: title,
            expected: "RETIRED_API_KEY",
          },
          {
            id: "requested-at",
            place: "time",
            locator: header.locator("time"),
          },
          {
            id: "state",
            place: "status",
            locator: header.getByText("Expired", { exact: true }),
            expected: "Expired",
          },
          {
            id: "dismiss",
            place: "actions",
            locator: dismissButton,
            expected: "Dismiss",
          },
          {
            id: "deadline",
            place: "content",
            locator: root.getByText(/^Its deadline passed/u),
            expected: /^Its deadline passed \S/u,
          },
        ],
        write: {
          completion: "removed",
          subject: {
            id: recordId,
            surface: { id: "Inbox/Credential requests", root: page.getByRole("main") },
            cards: page.getByRole("main").getByRole("listitem").filter({ has: page.getByText("RETIRED_API_KEY", { exact: true }) }),
            identity: { locator: dismissButton, attribute: "aria-label", expected: "Dismiss expired secret request RETIRED_API_KEY" },
          },
          request: { path: `/api/v1/credential-requests/${recordId}/dismiss`, route: /\/api\/v1\/credential-requests\/[^/]+\/dismiss(?:\?.*)?$/u, body: null },
          pattern: `**/api/v1/credential-requests/${recordId}/dismiss`,
          method: "POST",
          start: () => dismissButton.click(),
          pending: async () => {
            await expect(dismissButton).toHaveAttribute("aria-disabled", "true");
          },
          failed: async () => {
            await expect(root).toContainText("foundation header write refused");
            await expect(dismissButton).not.toHaveAttribute("aria-disabled", "true");
          },
          retry: async () => {
            await dismissButton.click();
          },
          readback: {
            path: "/api/v1/credential-requests?approver=me",
            select: (body) => {
              if (body === null || typeof body !== "object" || !("pending" in body) || !Array.isArray(body.pending)) {
                throw new Error("ExpiredRowLines: fresh authoritative read has no pending list");
              }
              return body.pending;
            },
            expected: [],
          },
          focus: {
            owned: { target: page.locator("body") },
            lost: { target: outside, movedTarget: outside, movePending: () => tabTo(page, outside, "ExpiredRowLines: leave while retry is pending") },
          },
        },
        exercise: async () => {
          await page.reload();
          await expect(region).toHaveCount(0);
        },
      };
    },
  },
  {
    key: ASK_REPLY_KEY,
    baseKeys: [ASK_REPLY_KEY],
    async mount(page, width, mode) {
      await setLiveSessions([THREAD_SESSION]);
      await createProject({ key: "STAT", name: "Header states", default_assignee: "alice" });
      const issue = await createIssue({
        project: "STAT",
        title: "Ask reply header",
        priority: 1,
        assignee: "alice",
      });
      const ask = await createAsk(
        issue.key,
        {
          question: "Keep the reply header steady?",
          options: [{ label: "Keep" }, { label: "Change" }],
        },
        asSession()
      );
      await answerAsk(ask.id, { expected_edited_at: null, selected: ["Keep"] });
      const reply = await createComment(
        issue.key,
        { ask_id: ask.id, body: mode === "head" ? "The reply before its author's correction." : "Confirmed on the real conversation." },
        asSession()
      );
      if (mode === "head") {
        await editComment(reply.id, { body: "Confirmed on the real conversation." }, asSession());
      }
      await page.goto(`/issues/${issue.key}/conversation`);
      // A settled ask's record draws its thread under the record, inside the turn but outside the card.
      const root = conversationTurn(page, "ask", ask.id)
        .locator("[data-reply]")
        .filter({ hasText: "Confirmed on the real conversation." });
      await expect(root, `${ASK_REPLY_KEY} idle ${width}px seeded reply`).toHaveCount(1);
      await expect(root).toBeVisible();
      const title = root.locator(".dispatch-markdown p").first();
      const legacy = root.locator(":scope > p").last();
      const base: HeaderSurface = {
        root,
        header: legacy,
        title,
        firstControl: legacy.locator(`[data-agent-name="${THREAD_SESSION.session_id}"] a`),
        fields: [
          {
            id: "author",
            place: "who",
            locator: legacy.locator(`[data-agent-name="${THREAD_SESSION.session_id}"] a`),
            expected: THREAD_SESSION.title,
          },
          { id: "created-at", place: "time", locator: legacy.locator("time") },
          {
            id: "copy-ref",
            place: "actions",
            locator: legacy.locator("[data-copy-ref] button"),
          },
        ],
      };
      const aliases = { [reply.created_at]: "{ask-reply-created-at}" };
      if (mode === "base") return { ...base, base, aliases };
      const header = root.locator("[data-reply-head] .design-card-header");
      return {
        root,
        header,
        title,
        firstControl: header.locator(`[data-agent-name="${THREAD_SESSION.session_id}"] a`),
        base,
        aliases,
        fields: [
          {
            id: "author",
            place: "who",
            locator: header.locator(`[data-agent-name="${THREAD_SESSION.session_id}"] a`),
            expected: THREAD_SESSION.title,
          },
          { id: "created-at", place: "time", locator: header.locator('[data-place="time"] time') },
          { id: "edited", place: "status", locator: header.locator('[data-status-subplace="wording"]'), expected: "· edited" },
          {
            id: "copy-ref",
            place: "actions",
            locator: header.locator('[data-place="actions"] [data-copy-ref] button'),
          },
        ],
      };
    },
  },
  {
    key: SHORT_ROW_KEY,
    completion: { mode: "mounted", anchor: SHORT_ROW_KEY },
    baseKeys: [BASE_THREAD_SHORT_ROW_KEY],
    async mount(page, width, mode) {
      await setLiveSessions([THREAD_SESSION]);
      await createProject({ key: "STAT", name: "Header states", default_assignee: "alice" });
      const issue = await createIssue({
        project: "STAT",
        title: "Short row header",
        priority: 1,
        assignee: "alice",
      });
      // Mark the measured row read before opening so Mark all read leaves its title weight and
      // width unchanged while clearing the sibling unread thread on the real server.
      const root1 = await createComment(issue.key, { body: "Keep the short row steady." });
      const reply1 = await createComment(
        issue.key,
        { body: "Short row reply confirmed.", reply_to: root1.id },
        asSession()
      );
      await markThreadRead(root1.id, reply1.created_at);
      const root2 = await seedCommentThread(
        issue.key,
        "Second unread short row.",
        "Unread reply for mark-all."
      );
      await holdReadMarks(page);
      await page.goto("/");
      const root = inboxRow(page, replyRowId(root1.id));
      await expect(root, `${SHORT_ROW_KEY} idle ${width}px seeded short row`).toBeVisible();
      const title = root.locator("a[data-inbox-owner]").first();
      const firstControl = root.locator("[data-inbox-mark]");
      await expect(root.locator("[data-inbox-kind]")).toHaveAttribute("aria-label", "Comment");
      const sharedFields: HeaderField[] = [
        { id: "title", place: "issue", locator: title, expected: "Keep the short row steady." },
        { id: "activity-at", place: "time", locator: root.locator("time").first() },
        {
          id: "priority",
          place: "content",
          locator: root.locator("[data-inbox-priority]"),
          expected: "P1",
        },
        {
          id: "owner",
          place: "content",
          locator: root.locator("[data-inbox-row-context]").getByRole("link"),
          expected: `${issue.key} Short row header`,
        },
        {
          id: "copy-ref",
          place: "actions",
          locator: root.locator("[data-inbox-row-actions] [data-copy-ref] button"),
        },
        {
          id: "dismiss",
          place: "actions",
          locator: root.locator("[data-inbox-row-actions] [data-inbox-dismiss]"),
          expected: "Dismiss",
        },
      ];
      // Legacy RowKindIcon drew an aria-hidden Unicode glyph ("❝"), while head draws an SVG
      // via Kind markOnly ("" innerText); keep the icon place verified on head and aria-label
      // asserted on both.
      const base: HeaderSurface = {
        root,
        header: root.locator(":scope > div").first(),
        title,
        firstControl: root.locator('input[type="checkbox"]'),
        fields: sharedFields,
      };
      const aliases = { [reply1.created_at]: "{short-row-activity-at}" };
      if (mode === "base") {
        return {
          ...base,
          base,
          baseSurfaces: { [BASE_THREAD_SHORT_ROW_KEY]: base },
          aliases,
        };
      }
      const unreadDot = inboxRow(page, replyRowId(root2)).locator('[aria-label="Unread"]');
      await expect(unreadDot).toHaveCount(1);
      return {
        root,
        header: root.locator(".design-row").first(),
        title,
        firstControl,
        base,
        baseSurfaces: { [BASE_THREAD_SHORT_ROW_KEY]: base },
        aliases,
        fields: [
          { id: "kind", place: "kind", locator: root.locator("[data-inbox-kind]") },
          ...sharedFields,
        ],
        write: {
          completion: "mounted",
          pattern: "**/api/v1/me/inbox/read",
          method: "POST",
          start: () => clickMarkAllRead(page),
          pending: async () => {
            await expect(unreadDot).toHaveCount(0);
          },
          failed: async () => {
            await expect(page.locator("[data-inbox-mark-all-refused]")).toHaveText(
              "Nothing was marked read."
            );
            await expect(unreadDot).toHaveCount(1);
          },
          retry: () => clickMarkAllRead(page),
          done: async () => {
            await expect(page.locator("[data-inbox-mark-all-refused]")).toHaveCount(0);
            await expect(unreadDot).toHaveCount(0);
            await expect
              .poll(async () => ((await listMyReplies({ state: "unread" })).rows ?? []).length)
              .toBe(0);
          },
        },
      };
    },
  },
  {
    key: INBOX_CARD_ROW_KEY,
    completion: { mode: "mounted", anchor: INBOX_CARD_ROW_KEY },
    baseKeys: [],
    async mount(page, width) {
      await setLiveSessions([THREAD_SESSION]);
      await createProject({ key: "STAT", name: "Header states", default_assignee: "alice" });
      const issue = await createIssue({
        project: "STAT",
        title: "Drawer card header",
        priority: 1,
        assignee: "alice",
      });
      const ask = await createAsk(
        issue.key,
        {
          question: "Does the drawer card header stay put?",
          options: [{ label: "Keep" }, { label: "Change" }],
          urgency: "high",
        },
        asSession()
      );
      await createComment(
        issue.key,
        { ask_id: ask.id, body: "Agent note before your answer." },
        asSession()
      );
      await openInboxDrawer(page);
      const root = drawer(page).locator(`[data-inbox-row="${ask.id}"]`);
      await expect(root, `${INBOX_CARD_ROW_KEY} idle ${width}px seeded drawer card`).toBeVisible();
      const header = root.locator(":scope > .design-row-frame > .design-row");
      const title = header.locator("[data-inbox-owner]");
      const firstControl = header.locator("[data-inbox-mark]");
      const form = root.locator(`[data-ask-answer-form="${ask.id}"]`);
      const box = form.getByRole("textbox");
      const questionBack = "Which part of the drawer header should stay put?";
      await box.fill(questionBack);
      const send = form.getByRole("button", { name: /^(?:Ask back|Sending…)$/u });
      await expect(header.locator("[data-inbox-reply-chip]")).toHaveText(
        `${THREAD_SESSION.title} replied`
      );
      return {
        root,
        header,
        title,
        firstControl,
        fields: [
          { id: "kind", place: "kind", locator: header.locator("[data-inbox-kind]") },
          {
            id: "owner",
            place: "issue",
            locator: title,
            expected: `${issue.key} Drawer card header`,
          },
          {
            id: "reply-chip",
            place: "status",
            locator: header.locator('[data-row-part="status"]'),
          },
          {
            id: "priority",
            place: "actions",
            locator: header.locator("[data-issue-priority]"),
            expected: "P1",
          },
          {
            id: "snooze",
            place: "actions",
            locator: header.locator("[data-inbox-snooze]"),
            expected: "Snooze",
          },
        ],
        write: {
          completion: "mounted",
          pattern: `**/issues/${issue.key}/comments`,
          method: "POST",
          start: () => send.click(),
          pending: async () => {
            await expect(send).toHaveAttribute("aria-disabled", "true");
          },
          failed: async () => {
            await expect(form.getByRole("alert")).toContainText(
              /Could not send your clarification|foundation header write refused/u
            );
          },
          retry: () => form.getByRole("button", { exact: true, name: "Retry" }).click(),
          done: async () => {
            await expect(form.getByRole("alert")).toHaveCount(0);
            await expect(box).toHaveValue("");
            const read = await getAsk(ask.id);
            expect(read.ask.state).toBe("open");
            expect(read.replies?.map((reply) => reply.body)).toEqual([
              "Agent note before your answer.",
              questionBack,
            ]);
          },
        },
      };
    },
  },
  {
    key: READING_PANE_HEAD_KEY,
    completion: { mode: "mounted", anchor: READING_PANE_HEAD_KEY },
    baseKeys: [],
    variantIds: ["priority-content"],
    async mount(page, width) {
      await setLiveSessions([THREAD_SESSION]);
      await createProject({ key: "STAT", name: "Header states", default_assignee: "alice" });
      const issue = await createIssue({
        project: "STAT",
        title: "Reading pane head issue",
        priority: 1,
        assignee: "alice",
      });
      const ask = await createAsk(
        issue.key,
        {
          question: "Does the reading pane head stay put?",
          options: [{ label: "Yes" }, { label: "No" }],
          urgency: "high",
        },
        asSession()
      );
      await page.goto("/");
      await selectRow(page, ask.id);
      const root = (await headControls(page)).first();
      await expect(root, `${READING_PANE_HEAD_KEY} idle ${width}px pane head`).toBeVisible();
      const header = root.locator(".design-card-header");
      const title = root.locator("[data-inbox-owner]");
      const copyRef = header.locator('[data-place="actions"] [data-copy-ref] button');
      const priorityTrigger = root.locator("[data-issue-priority]");
      const priorityReading = await readHeaderSurface({
        root,
        header,
        title,
        firstControl: copyRef,
        fields: [{ id: "priority", place: "content", locator: priorityTrigger, expected: "P1" }],
      }, `${READING_PANE_HEAD_KEY} idle ${width}px priority content`);
      return {
        root,
        header,
        title,
        firstControl: copyRef,
        variants: [{ id: "priority-content", reading: priorityReading }],
        fields: [
          {
            id: "record-state",
            place: "status",
            locator: header.locator('[data-place="status"] [data-status-subplace="record"]'),
            expected: "Open",
          },
          { id: "copy-ref", place: "actions", locator: copyRef },
          {
            id: "owner",
            place: "content",
            locator: title,
            expected: `${issue.key} Reading pane head issue`,
          },
          {
            id: "open-page",
            place: "content",
            locator: root.getByRole("link", { exact: true, name: "Open page" }),
            expected: "Open page",
          },
        ],
        assertState: async (state) => {
          await readHeaderSurface({
            root,
            header,
            title,
            firstControl: copyRef,
            fields: [{
              id: "priority",
              place: "content",
              locator: priorityTrigger,
              expected: state === "pending" || state === "done" ? "P2" : "P1",
            }],
          }, `${READING_PANE_HEAD_KEY} ${state} ${width}px priority content`);
        },
        write: {
          completion: "mounted",
          pattern: `**/api/v1/issues/${issue.key}`,
          method: "PATCH",
          start: async () => {
            await priorityTrigger.click();
            await page
              .getByRole("listbox", { name: `Priority of ${issue.key} options` })
              .getByRole("option", { exact: true, name: "P2" })
              .click();
          },
          pending: async () => {
            await expect(priorityTrigger).toContainText("P2");
          },
          failed: async () => {
            await expect(root.getByRole("alert")).toContainText(
              `Could not update the priority of ${issue.key}.`
            );
            await expect(priorityTrigger).toContainText("P1");
          },
          retry: () => root.getByRole("button", { exact: true, name: "Retry" }).click(),
          done: async () => {
            await expect(root.getByRole("alert")).toHaveCount(0);
            await expect(priorityTrigger).toContainText("P2");
            await expect.poll(async () => (await getIssue(issue.key)).priority).toBe(2);
          },
        },
      };
    },
  },
  {
    key: THREAD_PANE_HEAD_KEY,
    completion: { mode: "mounted", anchor: THREAD_PANE_HEAD_KEY },
    baseKeys: [],
    async mount(page, width) {
      await setLiveSessions([THREAD_SESSION]);
      await createProject({ key: "STAT", name: "Header states", default_assignee: "alice" });
      const issue = await createIssue({
        project: "STAT",
        title: "Thread pane head issue",
        priority: 1,
        assignee: "alice",
      });
      const rootComment = await createComment(issue.key, { body: "Thread pane head root." });
      const reply = await createComment(
        issue.key,
        { body: "Thread pane head reply.", reply_to: rootComment.id },
        asSession()
      );
      const pane = await openThread(page, rootComment.id);
      const root = (await headControls(page)).first();
      await expect(root, `${THREAD_PANE_HEAD_KEY} idle ${width}px thread head`).toBeVisible();
      const header = root.locator(".design-card-header");
      const title = root.getByRole("link", {
        exact: true,
        name: `${issue.key} Thread pane head issue`,
      });
      const copyRef = header.locator('[data-place="actions"] [data-copy-ref] button');
      const sentBody = "Thread pane head write check.";
      return {
        root,
        header,
        title,
        firstControl: copyRef,
        aliases: { [reply.created_at]: "{thread-pane-reply-at}" },
        fields: [
          {
            id: "reply-time",
            place: "time",
            locator: header.locator('[data-place="time"] time'),
          },
          { id: "copy-ref", place: "actions", locator: copyRef },
          {
            id: "open-page",
            place: "content",
            locator: root.getByRole("link", { exact: true, name: "Open page" }),
            expected: "Open page",
          },
          {
            id: "dismiss",
            place: "content",
            locator: root.locator("[data-inbox-dismiss]"),
            expected: "Dismiss",
          },
        ],
        write: {
          completion: "mounted",
          pattern: `**/api/v1/issues/${issue.key}/comments`,
          method: "POST",
          start: async () => {
            await shutPhoneMore(page);
            await pane.getByRole("textbox", { name: "Reply" }).fill(sentBody);
            await pane.getByRole("button", { exact: true, name: "Send" }).click();
          },
          pending: async () => {
            await expect(
              pane.getByRole("button", { exact: true, name: "Sending…" })
            ).toHaveAttribute("aria-disabled", "true");
            if (isPhone(page)) await headControls(page);
          },
          failed: async () => {
            await expect(pane.getByRole("alert")).toContainText("foundation header write refused");
            if (isPhone(page)) await headControls(page);
          },
          retry: async () => {
            await shutPhoneMore(page);
            await pane.getByRole("button", { exact: true, name: "Retry" }).click();
          },
          done: async () => {
            await expect(pane.getByRole("alert")).toHaveCount(0);
            await expect
              .poll(async () =>
                (await listComments(issue.key)).some((comment) => comment.body === sentBody)
              )
              .toBe(true);
            if (isPhone(page)) await headControls(page);
          },
        },
      };
    },
  },
  {
    key: THREAD_TURN_KEY,
    baseKeys: [THREAD_TURN_KEY],
    variantIds: ["unread"],
    async mount(page, width, mode) {
      await setLiveSessions([THREAD_SESSION]);
      await createProject({ key: "STAT", name: "Header states", default_assignee: "alice" });
      const issue = await createIssue({
        project: "STAT",
        title: "Thread turn header",
        priority: 1,
        assignee: "alice",
      });
      const rootComment = await createComment(
        issue.key,
        { body: mode === "head" ? "The root before its author's correction." : "Root turn written by the session." },
        asSession()
      );
      if (mode === "head") {
        await editComment(rootComment.id, { body: "Root turn written by the session." }, asSession());
      }
      await createComment(issue.key, {
        body: "Alice joins the thread.",
        reply_to: rootComment.id,
      });
      const unread = await createComment(
        issue.key,
        { body: "Unread follow-up turn.", reply_to: rootComment.id },
        asSession()
      );
      const pane = await openThread(page, rootComment.id);
      const root = pane.locator(`[data-inbox-thread-turn="${rootComment.id}"]`);
      await expect(root, `${THREAD_TURN_KEY} idle ${width}px seeded turn`).toBeVisible();
      const title = root.locator(".dispatch-markdown p").first();
      const legacy = root.locator(":scope > p").first();
      const base: HeaderSurface = {
        root,
        header: legacy,
        title,
        firstControl: legacy.locator(`[data-agent-name="${THREAD_SESSION.session_id}"] a`),
        fields: [
          {
            id: "author",
            place: "who",
            locator: legacy.locator(`[data-agent-name="${THREAD_SESSION.session_id}"] a`),
            expected: THREAD_SESSION.title,
          },
          { id: "created-at", place: "time", locator: legacy.locator("time") },
          {
            id: "thread-on",
            place: "content",
            locator: legacy.getByRole("link", {
              exact: true,
              name: `${issue.key} Thread turn header`,
            }),
            expected: issue.key,
          },
        ],
      };
      const aliases = { [rootComment.created_at]: "{thread-turn-created-at}" };
      if (mode === "base") return { ...base, base, aliases };
      const header = root.locator(".design-card-header");
      const unreadTurn = pane.locator(`[data-inbox-thread-turn="${unread.id}"]`);
      const unreadHeader = unreadTurn.locator(".design-card-header");
      await expect(pane.locator("[data-inbox-thread-unread]")).toHaveCount(1);
      await expect(unreadTurn).toHaveAttribute("data-inbox-thread-unread", "");
      await expect(unreadHeader.locator("time")).toHaveAttribute("datetime", unread.created_at);
      const unreadReading = await readHeaderSurface({
        root: unreadTurn,
        header: unreadHeader,
        title: unreadTurn.locator(".dispatch-markdown p").first(),
        firstControl: unreadHeader.locator(`[data-agent-name="${THREAD_SESSION.session_id}"] a`),
        fields: [
          { id: "author", place: "who", locator: unreadHeader.locator(`[data-agent-name="${THREAD_SESSION.session_id}"] a`), expected: THREAD_SESSION.title },
          { id: "created-at", place: "time", locator: unreadHeader.locator('[data-place="time"] time') },
          { id: "record-state", place: "status", locator: unreadHeader.locator('[data-status-subplace="record"]'), expected: "New" },
          { id: "body", place: "content", locator: unreadTurn.locator(".dispatch-markdown p").first(), expected: "Unread follow-up turn." },
          { id: "thread-on", place: "content", locator: unreadTurn.getByRole("link", { exact: true, name: `${issue.key} Thread turn header` }), expected: issue.key },
        ],
      }, `${THREAD_TURN_KEY} unread ${width}px`);
      return {
        root,
        header,
        title,
        firstControl: header.locator(`[data-agent-name="${THREAD_SESSION.session_id}"] a`),
        base,
        aliases,
        variants: [{ id: "unread", reading: unreadReading, aliases: { [unread.created_at]: "{unread-turn-created-at}" } }],
        fields: [
          {
            id: "author",
            place: "who",
            locator: header.locator(`[data-agent-name="${THREAD_SESSION.session_id}"] a`),
            expected: THREAD_SESSION.title,
          },
          { id: "created-at", place: "time", locator: header.locator('[data-place="time"] time') },
          { id: "edited", place: "status", locator: header.locator('[data-status-subplace="wording"]'), expected: "· edited" },
          {
            id: "thread-on",
            place: "content",
            locator: root.getByRole("link", {
              exact: true,
              name: `${issue.key} Thread turn header`,
            }),
            expected: issue.key,
          },
        ],
        exercise: async () => {
          await expect(pane.locator("[data-inbox-thread-unread]")).toHaveCount(1);
          await expect(unreadTurn).toHaveAttribute("data-inbox-thread-unread", "");
          await expect(unreadHeader.locator('[data-status-subplace="record"]')).toHaveText("New");
        },
      };
    },
  },
  {
    key: THREAD_ROW_CARD_KEY,
    completion: { mode: "mounted", anchor: THREAD_ROW_CARD_KEY },
    baseKeys: [],
    async mount(page, width) {
      await setLiveSessions([THREAD_SESSION]);
      await createProject({ key: "STAT", name: "Header states", default_assignee: "alice" });
      const issue = await createIssue({
        project: "STAT",
        title: "Thread card header",
        priority: 1,
        assignee: "alice",
      });
      // Mark the thread read beforehand so the subject line keeps its weight and width across
      // Mark read while still exercising ThreadRowCard's real PUT /me/threads/:id/read lifecycle.
      const rootComment = await createComment(issue.key, {
        body: "Keep the thread card header steady.",
      });
      const reply = await createComment(
        issue.key,
        { body: "Thread card reply body.", reply_to: rootComment.id },
        asSession()
      );
      await markThreadRead(rootComment.id, reply.created_at);
      await openInboxDrawer(page);
      const root = drawer(page).locator(
        `[data-inbox-row="${replyRowId(rootComment.id)}"] [data-inbox-thread-card]`
      );
      await expect(root, `${THREAD_ROW_CARD_KEY} idle ${width}px drawer thread card`).toBeVisible();
      const header = root.locator(":scope > .design-card-header-frame > .design-card-header");
      const title = root.locator("[data-markdown-preview]").first();
      const openLink = root.getByRole("link", { exact: true, name: "Open" });
      const markReadButton = root.getByRole("button", { name: /^(?:Mark read|Marking read…)$/u });
      await expect(root.locator("[data-inbox-kind]")).toHaveAttribute("aria-label", "Comment");
      return {
        root,
        header,
        title,
        firstControl: openLink,
        aliases: { [reply.created_at]: "{thread-card-reply-at}" },
        fields: [
          {
            id: "priority",
            place: "urgency",
            locator: header.locator('[data-place="urgency"]'),
            expected: "P1",
          },
          {
            id: "reply-time",
            place: "time",
            locator: header.locator('[data-place="time"] time'),
          },
          {
            id: "subject",
            place: "content",
            locator: title,
            expected: "Keep the thread card header steady.",
          },
          {
            id: "owner",
            place: "content",
            locator: root.locator(`a[data-dispatch-ref="dispatch://${issue.key}"]`),
            expected: `${issue.key} Thread card header`,
          },
          {
            id: "open",
            place: "content",
            locator: openLink,
            expected: "Open",
          },
        ],
        write: {
          completion: "mounted",
          pattern: `**/api/v1/me/threads/${rootComment.id}/read`,
          method: "PUT",
          start: () => markReadButton.click(),
          pending: async () => {
            await expect(markReadButton).toHaveAttribute("aria-disabled", "true");
            await expect(markReadButton).toHaveText("Marking read…");
          },
          failed: async () => {
            await expect(root.getByRole("alert")).toContainText("foundation header write refused");
            await expect(markReadButton).toHaveText("Mark read");
          },
          retry: () => root.getByRole("button", { exact: true, name: "Retry" }).click(),
          done: async () => {
            await expect(root.getByRole("alert")).toHaveCount(0);
            await expect(markReadButton).toHaveText("Mark read");
            await expect(markReadButton).not.toHaveAttribute("aria-disabled", "true");
            const rows = (await listMyReplies({ state: "inbox" })).rows ?? [];
            const saved = rows.find((row) => row.thread_id === rootComment.id);
            expect(saved?.unread).toBe(false);
          },
        },
      };
    },
  },
];
