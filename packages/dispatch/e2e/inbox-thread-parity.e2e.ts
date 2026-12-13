/** @stack real scoped reads, reader authorization, stored delivery, live changes and visibility dwell need Dispatch and PostgreSQL rather than recorded answers. */
import { randomUUID } from "node:crypto";
import { writeFile } from "node:fs/promises";
import { setTimeout as pause } from "node:timers/promises";
import type { LiveServerFrame } from "../web/src/api/types";
import { DWELL_MS } from "../web/src/features/shell/useDwell";
import type {
  ConversationStage,
  Json,
  ParityRecord,
} from "./acceptance/inbox-thread-parity-compare";
import { pollAgentListEvery, setLiveSessions } from "./agents";
import {
  baseUrl,
  createAgentMessage,
  createArtifactComment,
  createComment,
  createMessage,
  deleteComment,
  deleteMessage,
  editComment,
  editMessage,
  getComment,
  getEventLog,
  listAgentMessages,
  listMyReplies,
  patchIssue,
  putAgentState,
  replyToMessageDelivery,
} from "./api";
import { PRESS_KINDS } from "./inbox-open-press-seed";
import { inboxPane, selectRow } from "./inbox-pane";
import { focusedThread, type ParityThread, seedThreadParity } from "./inbox-thread-parity-seed";
import {
  expandThread,
  normalizedJson,
  openParityThread,
  readAskMenu,
  readThreadSurface,
  recordConversationStage,
  showReplyBox,
  threadSelector,
  updateDelay,
  watchReplyView,
  watchThreadSurface,
  watchUpdate,
  writeParity,
} from "./inbox-thread-parity-snapshot";
import { asSession, holdReadMarks, THREAD_SESSION } from "./inbox-threads";
import { isLiveSocketUrl } from "./live-socket-watch";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { navigateInApp } from "./sends";
import { settledValue } from "./settled";
import { expect, type Page, test } from "./test";
import { asUser, signIn } from "./users";

test.setTimeout(180_000);
test.use({ trace: "off" });

async function writeReply(thread: ParityThread, body: string) {
  if (thread.kind === "agent") {
    await replyToMessageDelivery(
      thread.id,
      { attempt: 1, body },
      { id: THREAD_SESSION.session_id, kind: "session" },
      { followUp: true }
    );
    const read = (await listAgentMessages(THREAD_SESSION.session_id)).find(
      (entry) => entry.message.id === thread.id
    );
    const reply = read?.replies?.find((reply) => reply.body === body);
    if (reply === undefined) throw new Error("the agent's delivery callback stored no reply");
    return reply;
  }
  if (thread.storage === "message") {
    if (thread.issue === null) throw new Error("an issue message has no issue owner");
    return createMessage(thread.issue, { body, in_reply_to: thread.id }, { login: "bob" });
  }
  const input =
    thread.storage === "ask" ? { ask_id: thread.id, body } : { body, reply_to: thread.id };
  if (thread.artifact !== null)
    return createArtifactComment(thread.artifact, input, { login: "bob" });
  if (thread.issue === null) throw new Error("a comment thread has no owner");
  return createComment(thread.issue, input, { login: "bob" });
}

async function expectBody(page: Page, body: string): Promise<void> {
  await expect(
    inboxPane(page)
      .locator("[data-inbox-thread-turn], [data-reply]")
      .getByText(body, { exact: true })
  ).toBeVisible();
}

for (const kind of PRESS_KINDS) {
  // SLOW(>=2s): ten real thread kinds are seeded; each selected thread is read, expanded and opened under a closed owner too.
  test(`${kind}: the first completed stage retains the base's content and actions`, async ({
    page,
    context,
  }, info) => {
    const seed = await seedThreadParity(context, baseUrl);
    const thread = seed.threads[kind];
    await holdReadMarks(page);
    await page.goto("/?assignee=everyone");
    const surface = await openParityThread(page, seed, thread);
    const records: ParityRecord[] = [{ key: `${kind}/first`, surface }];
    await expandThread(page);
    const expanded = await readThreadSurface(page);
    records.push({ key: `${kind}/open`, surface: expanded });
    if (thread.storage === "ask") {
      records.push({ key: `${kind}/open-menu`, evidence: { items: await readAskMenu(page) } });
    }
    expect(
      expanded.turns.length,
      "the expanded thread cannot be an empty loading stage"
    ).toBeGreaterThan(1);
    const expected = thread.members.filter((id) => id !== thread.members[5]);
    if (thread.storage !== "ask") {
      const shown = expanded.turns.map((turn) => turn.id);
      for (const id of expected) expect(shown).toContain(seed.aliases[id]);
      expect(expanded.turns.some((turn) => /deleted/i.test(turn.text))).toBe(true);
      expect(expanded.turns.some((turn) => /edited/i.test(turn.text))).toBe(true);
    }
    if (thread.legacyRow !== undefined) {
      await sql(
        `update user_threads set read_through = '2026-01-01T00:00:00Z' where login = 'alice' and thread_id = ${sqlLiteral(thread.id)}::uuid`
      );
      await page.reload();
      await openParityThread(page, seed, thread);
      await expandThread(page);
      records.push({ key: `${kind}/legacy-source`, surface: await readThreadSurface(page) });
      await watchThreadSurface(page, seed, threadSelector(thread, thread.selected));
      await selectRow(page, thread.legacyRow);
      await expect(
        inboxPane(page).locator(`[data-inbox-thread="${thread.selected}"]`)
      ).toBeVisible();
      await expandThread(page);
      records.push({
        key: `${kind}/legacy`,
        surface: await readThreadSurface(page),
        legacy: {
          source: `${kind}/legacy-source`,
          members: thread.subtree.map((id) => seed.aliases[id]),
        },
      });
      const focused = await getComment(thread.selected);
      expect((focused.replies ?? []).map((reply) => reply.id).sort()).toEqual(
        thread.subtree.slice(1).sort()
      );
    }
    if (thread.issue !== null) {
      await patchIssue(thread.issue, { status: "done" });
      await page.reload();
      const listed = (await listMyReplies({ state: "inbox" })).rows ?? [];
      const stillListed = listed.some((row) => row.thread_id === thread.id);
      if (thread.row.startsWith("reply:") && stillListed) {
        await openParityThread(page, seed, thread);
        records.push({ key: `${kind}/closed`, surface: await readThreadSurface(page) });
      } else {
        await expect(page.locator(`[data-inbox-row="${thread.row}"]`)).toHaveCount(0);
        records.push({
          key: `${kind}/closed`,
          evidence: { listed: stillListed },
          surface: { turns: [], actions: [], folds: [], quotes: [] },
        });
      }
    } else if (kind === "agent") {
      await setLiveSessions([]);
      await page.reload();
      await openParityThread(page, seed, thread);
      await expect(page.getByTestId("agent-session-ended")).toBeVisible();
      records.push({ key: `${kind}/closed`, surface: await readThreadSurface(page) });
    } else {
      const table = thread.storage === "message" ? "messages" : "comments";
      await sql(
        `update ${table} set deleted_at = now(), deleted_by = author, body = '' where id = ${sqlLiteral(thread.id)}::uuid`
      );
      await page.reload();
      await openParityThread(page, seed, thread);
      records.push({ key: `${kind}/closed`, surface: await readThreadSurface(page) });
    }
    if (thread.storage !== "ask") {
      const table = thread.storage === "message" ? "messages" : "comments";
      await sql(
        `update ${table} set deleted_at = '2026-01-01T02:00:00Z', deleted_by = author, body = '' where id = ${sqlLiteral(thread.id)}::uuid`
      );
      await page.reload();
      await openParityThread(page, seed, thread);
      await expect(inboxPane(page).getByRole("textbox", { name: /^(Reply|Comment)$/ })).toHaveCount(
        0
      );
      records.push({ key: `${kind}/deleted-root`, surface: await readThreadSurface(page) });
    }
    await writeParity(info, records);
  });
}

for (const kind of [
  "issue-comment",
  "unanchored-document-comment",
  "answered-ask",
  "issue-message",
  "agent",
] as const) {
  // SLOW(>=2s): a second client changes the open thread three times, then an own send is checked with every incoming live frame held.
  test(`${kind}: stored replies, drafts and live updates remain current without a reload`, async ({
    browser,
    page,
    context,
  }, info) => {
    const seed = await seedThreadParity(context, baseUrl);
    const thread = seed.threads[kind];
    let hold = false;
    let heldFrames = 0;
    await page.routeWebSocket(isLiveSocketUrl, (route) => {
      const server = route.connectToServer();
      server.onMessage((frame) => {
        if (hold) heldFrames += 1;
        else route.send(frame);
      });
    });
    await holdReadMarks(page);
    await page.goto("/?assignee=everyone");
    await openParityThread(page, seed, thread);
    const draft = `Draft for ${kind}`;
    const field = await showReplyBox(page);
    await field.fill(draft);
    const other =
      kind === "issue-comment" ? seed.threads["issue-message"] : seed.threads["issue-comment"];
    await openParityThread(page, seed, other);
    await openParityThread(page, seed, thread);
    await expect(await showReplyBox(page)).toHaveValue(draft);
    await (await showReplyBox(page)).fill("");
    let navigations = 0;
    page.on("framenavigated", (frame) => {
      if (frame === page.mainFrame()) navigations += 1;
    });
    const updates: { key: string; milliseconds: number }[] = [];
    const records: ParityRecord[] = [];
    {
      const client = await asUser(browser, "bob");
      try {
        await watchUpdate(page, `Live ${kind} added`);
        const added = await writeReply(thread, `Live ${kind} added`);
        let answered = Date.now();
        seed.aliases[added.id] = `${kind}/live`;
        await expectBody(page, `Live ${kind} added`);
        updates.push({ key: `${kind}/add`, milliseconds: await updateDelay(page, answered) });
        if (kind === "agent") {
          const before = await focusedThread(thread);
          await expect(
            editMessage(added.id, { body: `Live ${kind} edited` }, asSession())
          ).rejects.toThrow(/409.*NOT_AN_ISSUE_MESSAGE/);
          await expect(deleteMessage(added.id, asSession())).rejects.toThrow(
            /409.*NOT_AN_ISSUE_MESSAGE/
          );
          expect(await focusedThread(thread)).toEqual(before);
          await expectBody(page, `Live ${kind} added`);
          records.push({
            key: "agent/correction-refusals",
            evidence: {
              edit: "409 NOT_AN_ISSUE_MESSAGE",
              delete: "409 NOT_AN_ISSUE_MESSAGE",
              unchanged: true,
            },
          });
        } else {
          const writer = { login: "bob" };
          await watchUpdate(page, `Live ${kind} edited`);
          if (thread.storage === "message")
            await editMessage(added.id, { body: `Live ${kind} edited` }, writer);
          else await editComment(added.id, { body: `Live ${kind} edited` }, writer);
          answered = Date.now();
          await expectBody(page, `Live ${kind} edited`);
          updates.push({ key: `${kind}/edit`, milliseconds: await updateDelay(page, answered) });
          await watchUpdate(page, `Live ${kind} edited`, false);
          if (thread.storage === "message") await deleteMessage(added.id, writer);
          else await deleteComment(added.id, writer);
          answered = Date.now();
          await expect(
            inboxPane(page)
              .locator("[data-inbox-thread-turn], [data-reply]")
              .getByText(`Live ${kind} edited`, { exact: true })
          ).toHaveCount(0);
          updates.push({ key: `${kind}/delete`, milliseconds: await updateDelay(page, answered) });
        }
      } finally {
        await client.close();
      }
    }
    hold = true;
    const sent = `Own ${kind} with event held`;
    await (await showReplyBox(page)).fill(sent);
    const answer = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        /\/(comments|messages)$/.test(new URL(response.url()).pathname)
    );
    await inboxPane(page)
      .getByRole("button", { name: thread.storage === "ask" ? "Reply" : "Send", exact: true })
      .click();
    const response = await answer;
    expect(response.ok()).toBe(true);
    await expectBody(page, sent);
    const stored = await focusedThread(thread);
    const text = JSON.stringify(stored);
    expect(text).toContain(sent);
    const posts = (stored.replies ?? []) as {
      body: string;
      issue_key: string | null;
      artifact_id?: string | null;
      in_reply_to?: string | null;
      reply_to?: string | null;
      ask_id?: string | null;
      target?: string | null;
      deliveries?: { delivery: string }[];
    }[];
    const post = posts.find((reply) => reply.body === sent);
    if (post === undefined) throw new Error("the focused API read did not return the sent reply");
    const actual = {
      issue: post.issue_key,
      artifact: post.artifact_id ?? null,
      parent: post.ask_id ?? post.reply_to ?? post.in_reply_to ?? null,
      target: post.target ?? null,
      delivery: post.deliveries?.at(-1)?.delivery ?? null,
    };
    expect(actual.issue).toBe(thread.issue);
    expect(actual.artifact).toBe(thread.artifact);
    if (kind !== "agent") expect(actual.parent).toBe(thread.id);
    else {
      expect(actual.target).toBe(`session:${THREAD_SESSION.session_id}`);
      expect(actual.delivery).toBe("aside");
    }
    expect(navigations).toBe(0);
    await expect.poll(() => heldFrames).toBeGreaterThan(0);
    await writeParity(
      info,
      [
        ...records,
        {
          key: `${kind}/own-send`,
          evidence: {
            draft,
            heldFrames: true,
            refreshed: true,
            stored: true,
            owner: normalizedJson(actual, seed.aliases),
            reloads: navigations,
          },
        },
      ],
      updates
    );
  });
}

for (const kind of [
  "issue-comment",
  "answered-ask",
  "issue-message",
  "agent",
  "open-ask",
] as const) {
  // SLOW(>=2s): actual short, interrupted and sustained exposure exercise the base's 1,000 ms visibility dwell.
  test(`${kind}: only visible content completing its dwell is marked read`, async ({
    page,
    context,
  }, info) => {
    const seed = await seedThreadParity(context, baseUrl);
    const thread = seed.threads[kind];
    const agentRow =
      kind === "agent"
        ? ((await listMyReplies({ kind: ["agent"], state: "unread" })).rows ?? []).find(
            (row) => row.thread_id === thread.id
          )
        : undefined;
    const expectedAgent =
      agentRow?.kind === "agent" ? [...(agentRow.unread_reply_ids ?? [])].sort() : [];
    if (kind === "agent") expect(expectedAgent).toEqual(thread.members.slice(6).sort());
    await page.addInitScript(() => {
      document.addEventListener("DOMContentLoaded", () => {
        const style = document.createElement("style");
        style.id = "parity-unseen";
        style.textContent = "#inbox-pane { display: none !important; }";
        document.head.append(style);
      });
    });
    const marks: Json[] = [];
    page.on("request", (request) => {
      const path = new URL(request.url()).pathname;
      if (
        request.method() === "PUT" &&
        (path === `/api/v1/me/threads/${thread.id}/read` ||
          path === `/api/v1/me/agents/${THREAD_SESSION.session_id}/state`)
      ) {
        marks.push(normalizedJson(request.postDataJSON(), seed.aliases));
      }
    });
    await page.goto(`/?assignee=everyone&item=${encodeURIComponent(thread.row)}`);
    await expect(inboxPane(page).locator(threadSelector(thread)).first()).toBeAttached();
    // A mount alone must send no read mark: one dwell and 150 ms more would have sent it.
    await pause(DWELL_MS + 150);
    const mount = structuredClone(marks);
    expect(mount).toEqual([]);
    const expose = (visible: boolean) =>
      page.evaluate((visible) => {
        const style = document.querySelector<HTMLStyleElement>("#parity-unseen");
        if (style === null) throw new Error("the hidden-stage control was not installed");
        style.disabled = visible;
      }, visible);
    await expose(true);
    const newest = inboxPane(page).locator("[data-inbox-thread-turn], [data-reply]").last();
    await newest.scrollIntoViewIfNeeded();
    // A third of the dwell is too short to mark: a mark sent by its end would be early.
    await pause(Math.floor(DWELL_MS / 3));
    const short = structuredClone(marks);
    expect(short).toEqual([]);
    await expose(false);
    // Hidden content must not complete its dwell: one dwell and 150 ms would have marked it.
    await pause(DWELL_MS + 150);
    const hidden = structuredClone(marks);
    expect(hidden).toEqual([]);
    await expose(true);
    await newest.scrollIntoViewIfNeeded();
    if (kind !== "open-ask")
      await expect.poll(() => marks.length, { timeout: 10_000 }).toBeGreaterThan(0);
    else {
      // An open ask's thread holds nothing to mark: one dwell and 150 ms shows none is sent.
      await pause(DWELL_MS + 150);
    }
    const sustained = structuredClone(marks);
    if (kind === "agent") {
      const requested = sustained
        .flatMap((mark) =>
          typeof mark === "object" &&
          mark !== null &&
          !Array.isArray(mark) &&
          Array.isArray(mark.read_replies)
            ? mark.read_replies
            : []
        )
        .map(String)
        .sort();
      const wanted = expectedAgent.map((id) => seed.aliases[id] ?? id).sort();
      expect(wanted.length).toBeGreaterThan(0);
      expect(requested).toEqual(wanted);
    } else if (kind !== "open-ask") {
      expect(sustained).toContainEqual({ read_through: "2026-01-01T00:10:00Z" });
    }
    await writeParity(info, [
      { key: `${kind}/read`, evidence: { mount, short, hidden, sustained } },
    ]);
  });
}

for (const readerKind of ["issue-comment", "unanchored-document-comment"] as const) {
  // SLOW(>=2s): two isolated readers and the sign-in switch reuse the same owner reads before the project turns private.
  test(`${readerKind}: two readers keep focused excerpts in their own view, and a reader who loses the project is answered as the base answers`, async ({
    browser,
    page,
    context,
  }, info) => {
    const seed = await seedThreadParity(context, baseUrl);
    const thread = seed.threads[readerKind];
    const blockReply = thread.blocks[0];
    const reserved = await sql(
      `with reserved as (update graph_nodes set visibility = 'author', made_by = '{"kind":"user","id":"alice"}'::jsonb where kind = 'comment' and id = ${sqlLiteral(thread.id)} returning id) select id from reserved`
    );
    expect(reserved, "the reader-boundary fixture must reserve an existing parent node").toBe(
      thread.id
    );
    const records: ParityRecord[] = [];
    for (const reader of ["alice", "bob"] as const) {
      const isolated = await asUser(browser, reader);
      try {
        const tab = await isolated.newPage();
        const used = watchReplyView(tab, blockReply, seed.aliases);
        await holdReadMarks(tab);
        // A participation row is stored for each reader; it does not grant access to its owner.
        await sql(`insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id, read_through, replied_at, last_reply_id)
        select ${sqlLiteral(reader)}, thread_id, kind, project_key, issue_key, artifact_id, read_through, replied_at, last_reply_id from user_threads where login = 'alice' and thread_id = ${sqlLiteral(thread.id)}::uuid on conflict do nothing`);
        const focused = await getComment(blockReply, { login: reader });
        const own = focused.comment.reply_block;
        if (reader === "alice") expect(own?.text).toContain(`PARITY_${readerKind}_root`);
        else expect(own).toBeNull();
        await tab.goto("/?assignee=everyone");
        await openParityThread(tab, seed, thread);
        await expandThread(tab);
        await Promise.all(used.pending);
        expect(
          used.seen,
          "the UI must have read the reply whose authorized excerpt is checked"
        ).toBe(true);
        if (reader === "bob") expect(used.block).toBeNull();
        records.push({
          key: `reader/${readerKind}/${reader}/isolated`,
          evidence: { focused: normalizedJson(own, seed.aliases), used: used.block },
          surface: await readThreadSurface(tab),
        });
      } finally {
        await isolated.close();
      }
    }
    await holdReadMarks(page);
    await page.goto("/?assignee=everyone");
    await openParityThread(page, seed, thread);
    await signIn(context, "bob");
    const reusedView = watchReplyView(page, blockReply, seed.aliases);
    const refresh = await writeReply(thread, "Reader-switch refresh");
    seed.aliases[refresh.id] = "reader-switch/reply";
    await navigateInApp(page, `/issues/${seed.press.issue}`);
    await navigateInApp(page, "/?assignee=everyone");
    await openParityThread(page, seed, thread);
    await Promise.all(reusedView.pending);
    expect(reusedView.seen).toBe(true);
    expect(reusedView.block).toBeNull();
    records.push({
      key: `reader/${readerKind}/bob/reused-context`,
      evidence: {
        focused: normalizedJson(
          (await getComment(blockReply, { login: "bob" })).comment.reply_block,
          seed.aliases
        ),
        used: reusedView.block,
      },
      surface: await readThreadSurface(page),
    });
    await sql("update projects set visibility = 'private' where key = 'PRESS'");
    const paths = [
      `/api/v1/issues/${seed.press.issue}/comments`,
      `/api/v1/artifacts/${seed.press.documentId}/comments`,
      `/api/v1/comments/${thread.id}`,
      `/api/v1/issues/${seed.press.issue}/messages/${seed.threads["issue-message"].id}`,
      "/api/v1/me/replies?state=inbox",
    ];
    const sanitize = (value: unknown, root = false): Json => {
      if (typeof value === "string") return "[redacted]";
      if (value === null || typeof value !== "object") return value as Json;
      if (Array.isArray(value)) return value.map((item) => sanitize(item));
      return Object.fromEntries(
        Object.entries(value).map(([key, item]) => [
          key,
          root && (key === "code" || key === "error") && typeof item === "string"
            ? item
            : sanitize(item),
        ])
      );
    };
    const access = await Promise.all(
      paths.map(async (path) => {
        const response = await context.request.get(path);
        const body = await response.json();
        return { path, status: response.status(), body };
      })
    );
    const responsesPath = info.outputPath("owner-access-responses.json");
    await writeFile(
      responsesPath,
      JSON.stringify(
        access.map(({ path, status, body }) => ({ path, status, body: sanitize(body, true) })),
        null,
        2
      )
    );
    await info.attach("owner-access-responses", {
      path: responsesPath,
      contentType: "application/json",
    });
    const listed = (access[4].body.rows ?? []).some(
      (row: { thread_id?: string }) => row.thread_id === thread.id
    );
    const inboxRead = page.waitForResponse((response) => {
      const url = new URL(response.url());
      return url.pathname === "/api/v1/me/replies" && url.searchParams.get("state") === "inbox";
    });
    await page.reload();
    await (await inboxRead).finished();
    const opened = listed && access[readerKind === "issue-comment" ? 0 : 1].status === 200;
    if (opened) await openParityThread(page, seed, thread);
    const threadDrawn = await settledValue("the thread after the owner-access refresh", () =>
      inboxPane(page).locator(threadSelector(thread)).first().isVisible()
    );
    const inboxPath = info.outputPath("owner-access-inbox.json");
    await writeFile(inboxPath, JSON.stringify({ listed, threadDrawn }));
    await info.attach("owner-access-inbox", { path: inboxPath, contentType: "application/json" });
    // The comparison holds the candidate to what the base answers this reader, whatever that is:
    // which seeded objects each read hands over and what the Inbox draws, not a rule of its own.
    const seeded = (value: unknown): string[] => {
      const text = JSON.stringify(value);
      return Object.entries(seed.aliases)
        .filter(([id]) => text.includes(id))
        .map(([, alias]) => alias)
        .sort();
    };
    const excerpts = (value: unknown): Json[] => {
      if (value === null || typeof value !== "object") return [];
      if (Array.isArray(value)) return value.flatMap(excerpts);
      const row = value as Record<string, unknown>;
      const own =
        typeof row.id === "string" && "reply_block" in row
          ? [normalizedJson({ id: row.id, reply_block: row.reply_block }, seed.aliases)]
          : [];
      return [...own, ...Object.values(row).flatMap(excerpts)];
    };
    records.push({
      key: `reader/${readerKind}/bob/access`,
      evidence: {
        responses: access.map(({ path, status, body }) => ({
          route: normalizedJson(path, seed.aliases),
          status,
          code: typeof body?.code === "string" ? body.code : null,
          seeded: seeded(body),
        })),
        listed,
        focusedExcerpts: excerpts(access[2].body),
        threadDrawn,
      },
      surface: opened && threadDrawn ? await readThreadSurface(page) : undefined,
    });
    await writeParity(info, records);
  });
}

// SLOW(>=2s): the browser keeps a real agent thread open while normal interrupts commit withdrawals and publish their events.
test("a stopped turn withdraws exactly its reported messages live; no-answer and non-stopped turns withdraw none", async ({
  page,
  context,
}, info) => {
  const seed = await seedThreadParity(context, baseUrl);
  const thread = seed.threads.agent;
  const reply = thread.blocks[0];
  if (reply === undefined) throw new Error("the withdrawal fixture needs a delivered reply");
  const ids = [reply, thread.id];
  const wanted = ids.map((id) => seed.aliases[id]);
  const live = new Map<string, { type: string; payload: Json }>();
  page.on("websocket", (socket) => {
    if (!isLiveSocketUrl(new URL(socket.url()))) return;
    socket.on("framereceived", ({ payload }) => {
      const frame = JSON.parse(payload.toString()) as LiveServerFrame;
      if (frame.type === "event" && frame.event.type === "message.withdrawn") {
        live.set(frame.id, { type: frame.event.type, payload: frame.event.payload as Json });
      }
    });
  });
  await holdReadMarks(page);
  await page.goto("/?assignee=everyone");
  await openParityThread(page, seed, thread);
  await expandThread(page);
  let reloads = 0;
  page.on("framenavigated", (frame) => {
    if (frame === page.mainFrame()) reloads += 1;
  });
  const stop = (turn: string) =>
    context.request.post(`/api/v2/agents/${THREAD_SESSION.session_id}/interrupts`, {
      headers: { Origin: new URL(baseUrl).origin, "Idempotency-Key": randomUUID() },
      data: { turn_id: turn },
    });
  const answer = async (body: Json) => {
    const response = await context.request.post(
      `/api/v1/agents/${THREAD_SESSION.session_id}/stream/_test/publish?as=interrupt`,
      {
        headers: { Origin: new URL(baseUrl).origin, "Idempotency-Key": randomUUID() },
        data: body,
      }
    );
    expect(response.ok()).toBe(true);
  };
  const states = async () => {
    const read = await focusedThread(thread);
    if (!("message" in read)) throw new Error("the withdrawal fixture needs a message thread");
    return [read.message, ...(read.replies ?? [])]
      .map((message) => ({
        id: seed.aliases[message.id] ?? message.id,
        withdrawn: (message.deliveries ?? []).some(
          (attempt) => attempt.session_id === THREAD_SESSION.session_id && attempt.withdrawn_at
        ),
      }))
      .sort((left, right) => left.id.localeCompare(right.id));
  };
  const withdrawals = async () =>
    (await getEventLog())
      .filter((event) => event.type === "message.withdrawn")
      .map((event) => ({ type: event.type, payload: event.payload }));
  const before = await states();
  expect(before.every((message) => !message.withdrawn)).toBe(true);
  const absent = await stop("parity/no-answer");
  expect(absent.status()).toBe(409);
  const noAnswer = await absent.json();
  expect(noAnswer).toMatchObject({ code: "AGENT_NO_ANSWER", cause: "no_responder" });
  expect(await states()).toEqual(before);
  expect(await withdrawals()).toEqual([]);
  await answer({ v: 1, outcome: "nothing_to_stop" });
  const nothing = await stop("parity/nothing-to-stop");
  expect(nothing.status()).toBe(200);
  expect(await nothing.json()).toMatchObject({
    turn_id: "parity/nothing-to-stop",
    outcome: "nothing_to_stop",
  });
  expect(await states()).toEqual(before);
  expect(await withdrawals()).toEqual([]);
  await expect(inboxPane(page).getByTestId("agent-reply-withdrawn")).toHaveCount(0);
  await answer({ v: 1, outcome: "stopped", withdrawn: ids });
  const stopped = await stop("parity/withdraw");
  expect(stopped.status()).toBe(200);
  expect(await stopped.json()).toMatchObject({
    turn_id: "parity/withdraw",
    outcome: "stopped",
    withdrawn: ids,
  });
  const after = before.map((message) => ({
    ...message,
    withdrawn: wanted.includes(message.id),
  }));
  expect(await states()).toEqual(after);
  const events = ids.map((message_id) => ({
    type: "message.withdrawn",
    payload: {
      message_id,
      attempt: 1,
      session_id: THREAD_SESSION.session_id,
      target: `session:${THREAD_SESSION.session_id}`,
      turn_id: "parity/withdraw",
    },
  }));
  expect(await withdrawals()).toEqual(events);
  await expect.poll(() => [...live.values()]).toEqual(events);
  for (const id of ids) {
    await expect(
      inboxPane(page)
        .locator(`[data-inbox-thread-turn="${id}"]`)
        .getByTestId("agent-reply-withdrawn")
    ).toHaveText("A stop withdrew this message before it ran.");
  }
  await expect(inboxPane(page).getByTestId("agent-reply-withdrawn")).toHaveCount(ids.length);
  expect(reloads).toBe(0);
  await writeParity(info, [
    {
      key: "agent/withdrawal",
      surface: await readThreadSurface(page),
      evidence: {
        noAnswer: { code: noAnswer.code, cause: noAnswer.cause },
        nonStoppedUnchanged: true,
        states: after,
        events: normalizedJson(events, seed.aliases),
        live: normalizedJson([...live.values()], seed.aliases),
        reloads,
      },
    },
  ]);
});

// SLOW(>=2s): fifty newer conversations push the unread root past the conversation read's newest fifty before its real dwell, withdrawal refresh, registry poll and a second reader's open.
test("an unread agent root outside the newest fifty: read, withdrawal refresh and registry change while selected", async ({
  page,
  context,
}, info) => {
  await pollAgentListEvery(context, 1_000);
  const seed = await seedThreadParity(context, baseUrl);
  const thread = seed.threads.agent;
  // The rail must keep polling even when the selected root leaves the read window.
  await putAgentState(THREAD_SESSION.session_id, { pinned: true });
  for (let start = 0; start < 50; start += 10) {
    await Promise.all(
      Array.from({ length: 10 }, (_, offset) =>
        createAgentMessage(THREAD_SESSION.session_id, {
          body: `Newer conversation ${start + offset + 1}.`,
          delivery: "aside",
        })
      )
    );
  }
  const conversationWindow = async () => {
    const conversations = await listAgentMessages(THREAD_SESSION.session_id);
    const position = conversations.findIndex((read) => read.message.id === thread.id);
    return {
      count: conversations.length,
      position,
      unread: position < 0 ? null : conversations[position]?.unread === true,
    };
  };
  const initial = await conversationWindow();
  expect(initial.position).toBeGreaterThanOrEqual(50);
  expect(initial.unread).toBe(true);
  const withdrawnLive = new Set<string>();
  page.on("websocket", (socket) => {
    if (!isLiveSocketUrl(new URL(socket.url()))) return;
    socket.on("framereceived", ({ payload }) => {
      const frame = JSON.parse(payload.toString()) as LiveServerFrame;
      if (frame.type === "event" && frame.event.type === "message.withdrawn") {
        const withdrawn = frame.event.payload.message_id;
        if (typeof withdrawn === "string") withdrawnLive.add(withdrawn);
      }
    });
  });
  const transitions: Json[] = [];
  const stages: ConversationStage[] = [];
  const agreement: [string, boolean][] = [];
  const correct = async (key: string, reader = "alice") => {
    const { stage, agreed } = await recordConversationStage(
      key,
      page,
      context,
      reader,
      thread,
      seed.aliases
    );
    stages.push(stage);
    agreement.push([key, agreed]);
  };
  const record = async (key: string, surface = readThreadSurface(page)) => {
    await expect(page.locator(`[data-inbox-row="${thread.row}"]`)).toHaveAttribute(
      "data-inbox-selected",
      "true"
    );
    transitions.push({
      key,
      conversationWindow: await conversationWindow(),
      drawn: await inboxPane(page).locator(threadSelector(thread)).count(),
      surface: normalizedJson(await surface, seed.aliases),
    });
  };
  const marked = page.waitForResponse(
    (response) =>
      response.request().method() === "PUT" &&
      new URL(response.url()).pathname === `/api/v1/me/agents/${THREAD_SESSION.session_id}/state`
  );
  await page.goto("/?assignee=everyone");
  const first = openParityThread(page, seed, thread);
  await record("selected", first);
  await correct("selected");
  await inboxPane(page)
    .locator("[data-inbox-thread-turn], [data-reply]")
    .last()
    .scrollIntoViewIfNeeded();
  const mark = await marked;
  expect(mark.ok()).toBe(true);
  const marks = normalizedJson(mark.request().postDataJSON(), seed.aliases);
  expect([...mark.request().postDataJSON().read_replies].sort()).toEqual(
    thread.members.slice(6).sort()
  );
  await record("read");
  await correct("read");
  const edited = await context.request.patch(`/api/v1/messages/${thread.id}`, {
    headers: { Origin: new URL(baseUrl).origin, "Idempotency-Key": randomUUID() },
    data: { body: "An attempted edit of the selected old conversation." },
  });
  expect(edited.status()).toBe(409);
  const editRefusal = await edited.json();
  expect(editRefusal.code).toBe("NOT_AN_ISSUE_MESSAGE");
  await record("edit-refused");
  await correct("edit-refused");
  // Direct messages take no delete through the API, so SQL deletes one: only a refresh that reads
  // the conversation again can show it, which a pane kept from before the refresh cannot.
  await sql(
    `update messages set deleted_at = now(), deleted_by = author, body = '' where id = ${sqlLiteral(thread.members[7])}::uuid`
  );
  const origin = new URL(baseUrl).origin;
  const answer = await context.request.post(
    `/api/v1/agents/${THREAD_SESSION.session_id}/stream/_test/publish?as=interrupt`,
    {
      headers: { Origin: origin, "Idempotency-Key": randomUUID() },
      data: { v: 1, outcome: "stopped", withdrawn: [thread.id] },
    }
  );
  expect(answer.ok()).toBe(true);
  const stopped = await context.request.post(
    `/api/v2/agents/${THREAD_SESSION.session_id}/interrupts`,
    {
      headers: { Origin: origin, "Idempotency-Key": randomUUID() },
      data: { turn_id: "parity/old-window" },
    }
  );
  expect(stopped.status()).toBe(200);
  expect(await stopped.json()).toMatchObject({ outcome: "stopped", withdrawn: [thread.id] });
  await expect.poll(() => withdrawnLive.has(thread.id)).toBe(true);
  await record("withdrawn");
  await correct("withdrawn");
  const renamed = "Release bot after registry update";
  const registry = page.waitForResponse(
    async (response) =>
      response.request().method() === "GET" &&
      new URL(response.url()).pathname === "/api/v1/agents" &&
      JSON.stringify(await response.json()).includes(renamed)
  );
  await setLiveSessions([{ ...THREAD_SESSION, title: renamed }]);
  await registry;
  await record("registry-updated");
  await correct("registry-updated");
  await signIn(context, "bob");
  const otherInbox = page.waitForResponse(
    (response) =>
      response.request().method() === "GET" &&
      new URL(response.url()).pathname === "/api/v1/me/replies"
  );
  await page.goto(`/?assignee=everyone&item=${encodeURIComponent(thread.row)}`);
  await (await otherInbox).finished();
  await correct("other-reader", "bob");
  await writeParity(info, [
    {
      key: "agent/old-window",
      evidence: { initial, marks, editRefusal: editRefusal.code, refreshed: true, transitions },
      correction: {
        kind: "selected-agent-current",
        reader: "alice",
        root: seed.aliases[thread.id] ?? thread.id,
        stages,
      },
    },
  ]);
  expect(agreement.filter(([, agreed]) => !agreed).map(([key]) => key)).toEqual([]);
});
