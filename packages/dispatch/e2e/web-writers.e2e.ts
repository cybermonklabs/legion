/** @stack real each writer's post read back from the server's stored comment, its mentions and
 *  its attempts, with the page's own requests recorded */
import { randomUUID } from "node:crypto";

import { KEPT_SEND_RESUME_MS, type KeptWrite } from "../web/src/features/writes/write-storage";
import {
  agentRow,
  type FakeSession,
  getSentMessages,
  openAgents,
  plannerSession,
  resetFakeEnvoy,
  setLiveSessions,
  setSessionSendStatus,
  setSessionStopped,
} from "./agents";
import {
  claimIssue,
  createAgentMessage,
  createBroadcast,
  createComment,
  createIssue,
  createMessage,
  createProject,
  editComment,
  getComment,
  getIssue,
  listAgentComments,
  listComments,
  mintAgentToken,
  patchIssue,
  publishAgentStreamFrame,
  replyToCommentDelivery,
  replyToDirectPost,
  setNewIssueSettings,
  takeDirectPost,
} from "./api";
import { openIssue } from "./issue-page-g";
import { replyFromRow } from "./issue-page-l";
import { rowFacts } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import {
  CHOOSER,
  loadThreads,
  NEW_THREAD,
  NEW_THREAD_BOX,
  newThreadPanel,
  openedRecord,
  REPLY,
  REPLY_BOX,
  recordBox,
  recordEntry,
  SEND,
  threadsList,
  threadsPath,
} from "./issue-page-threads";
import { firstWritePerKey, keptWrites, watchWrites } from "./keyed-writes";
import { isMessageRoute, messageRouteRequests } from "./message-routes";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, type Locator, type Page, type Response, test } from "./test";
import { asUser } from "./users";

// The live view requires a UUID session ID.
const AGENT: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/workspaces/kestrel",
  machine_id: "writers-host",
  roles: [],
  session_id: "01a0e0c1-0195-7000-8000-0000000000c1",
  title: "Kestrel",
};
const AGENT_TARGET = `session:${AGENT.session_id}`;
const AGENT_ACTOR = { id: AGENT.session_id, kind: "session" as const };

async function postedId(response: Response): Promise<string> {
  const answer: unknown = await response.json();
  if (
    typeof answer !== "object" ||
    answer === null ||
    !("id" in answer) ||
    typeof answer.id !== "string"
  ) {
    throw new Error(`${response.url()} answered no post: ${JSON.stringify(answer)}`);
  }
  return answer.id;
}

function posted(page: Page, path: string): Promise<Response> {
  return page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === path &&
      response.ok()
  );
}

async function attemptsOf(
  id: string
): Promise<{ attempt: number; delivery: string; state: string; target: string }[]> {
  return ((await getComment(id)).comment.deliveries ?? []).map(
    ({ attempt, delivery, state, target }) => ({ attempt, delivery, state, target })
  );
}

async function seedEpics(): Promise<{ source: string; target: { key: string; title: string } }> {
  await createProject({ key: "CORE", name: "Core" });
  const source = await createIssue({ project: "CORE", title: "Source epic" });
  const target = await createIssue({ project: "CORE", title: "Target epic" });
  await patchIssue(source.key, { labels: ["epic"] });
  await patchIssue(target.key, { labels: ["epic"] });
  await createIssue({ project: "CORE", parent: source.key, title: "Open child" });
  return { source: source.key, target: { key: target.key, title: target.title } };
}

async function mergeEpic(page: Page, source: string, target: string): Promise<void> {
  await page.goto("/projects/CORE/issues?group=epic");
  await page
    .getByRole("row")
    .filter({ has: page.getByRole("button", { name: new RegExp(source) }) })
    .getByRole("button", { name: "Epic actions ▾" })
    .click();
  await page.getByRole("button", { name: "Merge into another epic" }).click();
  await page.getByRole("option", { exact: true, name: target }).click();
  await page.getByRole("button", { name: "Merge…" }).click();
  await page
    .getByRole("dialog", { name: "Merge this epic?" })
    .getByRole("button", { exact: true, name: "Merge" })
    .click();
}

test("the epic merge records its reason on the merged-from issue as a comment", async ({
  browser,
}) => {
  const { source, target } = await seedEpics();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 1000, width: 1600 });
    const messageRoutes = messageRouteRequests(page);
    const reasons = watchWrites(page, "POST", `/api/v1/issues/${source}/comments`);
    await mergeEpic(page, "Source epic", target.title);
    await expect.poll(async () => (await getIssue(source)).status).toBe("done");
    const reason = `Merged into ${target.key} (“${target.title}”) from the issues table.`;
    expect(firstWritePerKey(reasons).map(({ input }) => input)).toEqual([{ body: reason }]);
    expect((await listComments(source)).map(({ body }) => body)).toEqual([reason]);
    expect(messageRoutes, "the requests the page sent to a message route").toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a merge held at its close, a reload, and Finish, which reads the source's comments.
test("an epic merge that resumes finds its reason among the merged-from issue's comments and posts no second one", async ({
  browser,
}) => {
  const { source, target } = await seedEpics();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 1000, width: 1600 });
    const messageRoutes = messageRouteRequests(page);
    const reasons = watchWrites(page, "POST", `/api/v1/issues/${source}/comments`);
    // The reload must find the merge interrupted after its reason landed, so the source's close
    // is held until then and refused once.
    let close: "hold" | "refuse" | "through" = "hold";
    await page.route(`**/api/v1/issues/${source}`, async (route) => {
      if (route.request().method() !== "PATCH" || close === "through") return route.fallback();
      if (close === "hold") return;
      await route.fulfill({ json: { error: "Close refused during reload" }, status: 403 });
    });
    await mergeEpic(page, "Source epic", target.title);
    const reason = `Merged into ${target.key} (“${target.title}”) from the issues table.`;
    await expect
      .poll(async () => (await listComments(source)).map(({ body }) => body))
      .toEqual([reason]);
    close = "refuse";
    await page.reload();
    const interrupted = page.getByRole("region", { name: "Interrupted table action" });
    await expect(interrupted).toContainText(`Merge ${source} into ${target.key}`);
    expect((await getIssue(source)).status).not.toBe("done");

    close = "through";
    const read = page.waitForResponse(
      (response) =>
        response.request().method() === "GET" &&
        new URL(response.url()).pathname === `/api/v1/issues/${source}/comments`
    );
    await interrupted.getByRole("button", { exact: true, name: "Finish" }).click();
    expect((await read).ok(), "Finish read the source's comments").toBe(true);
    await expect.poll(async () => (await getIssue(source)).status).toBe("done");
    expect(firstWritePerKey(reasons), "the reasons the page posted").toHaveLength(1);
    expect((await listComments(source)).map(({ body }) => body)).toEqual([reason]);
    expect(messageRoutes, "the requests the page sent to a message route").toEqual([]);
  } finally {
    await alice.close();
  }
});

async function typeIntoBar(page: Page, path: string, ready: Locator, words: string) {
  await page.goto(path);
  await expect(ready).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press("/");
  const bar = page.getByRole("dialog", { name: "Search" });
  await expect(bar).toBeVisible();
  await page.getByRole("combobox", { name: "Search" }).fill(words);
  await expect(bar.getByRole("option").first()).toBeVisible();
  return bar;
}

// SLOW(>=2s): the bar makes an issue, writes its criterion, routes it and posts its first words.
test("the search bar's new issue posts its first words as a comment of the new issue that mentions the session in mode aside", async ({
  browser,
}) => {
  await resetFakeEnvoy();
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ project: "CORE", title: "Hull plating survey" });
  await setLiveSessions([plannerSession]);
  await setNewIssueSettings({ label: "from-the-bar", session: plannerSession.session_id });
  const words = "the sextant rota is nowhere written down";
  const target = `session:${plannerSession.session_id}`;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const messageRoutes = messageRouteRequests(page);
    const bar = await typeIntoBar(
      page,
      "/projects/CORE/issues",
      page.getByRole("link", { name: /Hull plating/ }),
      words
    );
    const first = page.waitForRequest(
      (request) =>
        request.method() === "POST" &&
        /^\/api\/v1\/issues\/[^/]+\/comments$/.test(new URL(request.url()).pathname)
    );
    await bar.getByRole("option", { name: `Make a new issue from “${words}”` }).click();
    expect((await first).postDataJSON()).toEqual({
      body: words,
      delivery: "aside",
      mentions: [{ target }],
    });
    await expect(page).toHaveURL(/\/issues\/CORE-\d+$/);
    const key = new URL(page.url()).pathname.split("/")[2] ?? "";
    await expect
      .poll(async () =>
        (await listComments(key)).map(({ body, deliveries, mentions }) => ({
          attempts: (deliveries ?? []).map(({ delivery, target }) => ({ delivery, target })),
          body,
          mentions: (mentions ?? []).map((mention) => mention.target),
        }))
      )
      .toEqual([{ attempts: [{ delivery: "aside", target }], body: words, mentions: [target] }]);
    expect(messageRoutes, "the requests the page sent to a message route").toEqual([]);
  } finally {
    await alice.close();
  }
});

test("the search bar's send to an agent posts a direct post to that session in mode aside", async ({
  browser,
}) => {
  await resetFakeEnvoy();
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "The watch rota" });
  await setLiveSessions([plannerSession]);
  const session = plannerSession.session_id;
  await claimIssue(issue.key, {
    actor: { id: session, kind: "session", origin: { session_title: plannerSession.title } },
    as: "agent",
    token: await mintAgentToken("web-writers", "alice"),
  });
  const words = "write up the rota and say who is on call";
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const messageRoutes = messageRouteRequests(page);
    const bar = await typeIntoBar(
      page,
      `/issues/${issue.key}`,
      page.getByRole("heading", { name: "The watch rota" }),
      words
    );
    const sent = posted(page, `/api/v1/agents/${session}/comments`);
    await bar.getByRole("option", { name: `Send this to the agent on ${issue.key}` }).click();
    const response = await sent;
    const body = `${issue.key}: ${words}`;
    expect(response.request().postDataJSON()).toEqual({ body, delivery: "aside" });
    const id = await postedId(response);
    const { comment } = await getComment(id);
    expect({
      body: comment.body,
      direct: comment.direct_session_id,
      mentions: (comment.mentions ?? []).map(({ target }) => target),
    }).toEqual({ body, direct: session, mentions: [`session:${session}`] });
    expect((await attemptsOf(id)).map(({ delivery, target }) => ({ delivery, target }))).toEqual([
      { delivery: "aside", target: `session:${session}` },
    ]);
    expect(messageRoutes, "the requests the page sent to a message route").toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): New thread opened, sent and read back, the agent's answer written through the API,
// and a reply under it sent and read back.
test("New thread in the Threads view is a comment that mentions its agent in the mode its slash picks, and a reply in it names its head and the post it answers", async ({
  browser,
}) => {
  await setLiveSessions([AGENT]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Threads writer" });
  const alice = await asUser(browser, "alice");
  try {
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const messageRoutes = messageRouteRequests(page);
    const commentsPath = `/api/v1/issues/${issue.key}/comments`;
    await loadThreads(page, issue.key);
    await threadsList(page).getByRole("button", { exact: true, name: NEW_THREAD }).click();
    const panel = newThreadPanel(page);
    await panel
      .getByRole("listbox", { exact: true, name: CHOOSER })
      .locator(`[data-thread-party="${AGENT_TARGET}"]`)
      .click();
    await panel
      .getByRole("textbox", { exact: true, name: NEW_THREAD_BOX })
      .fill("/aside Is the rollout green?");
    const rootSent = posted(page, commentsPath);
    await panel.getByRole("button", { exact: true, name: SEND }).click();
    const rootResponse = await rootSent;
    expect(rootResponse.request().postDataJSON()).toEqual({
      body: "Is the rollout green?",
      delivery: "aside",
      mentions: [{ target: AGENT_TARGET }],
    });
    const root = await postedId(rootResponse);
    await expect(openedRecord(page)).toHaveAttribute("data-thread-record", root);
    expect(await attemptsOf(root)).toMatchObject([
      { attempt: 1, delivery: "aside", target: AGENT_TARGET },
    ]);

    const answer = await replyToCommentDelivery(
      root,
      { attempt: 1, body: "Green since noon." },
      AGENT_ACTOR
    );
    if (!("id" in answer)) throw new Error(`the answer stored no reply: ${JSON.stringify(answer)}`);
    const answerId = answer.id;
    const entry = recordEntry(page, answerId);
    await expect(entry).toBeVisible();
    await entry.getByRole("button", { exact: true, name: REPLY }).click();
    const box = recordBox(page, answerId);
    await box.getByRole("textbox", { exact: true, name: REPLY_BOX }).fill("Thanks.");
    const replySent = posted(page, commentsPath);
    await box.getByRole("button", { exact: true, name: SEND }).click();
    const reply = await postedId(await replySent);
    const { comment } = await getComment(reply);
    expect({
      answers: comment.answers,
      body: comment.body,
      mentions: (comment.mentions ?? []).map(({ target }) => target),
      replyTo: comment.reply_to,
    }).toEqual({ answers: answerId, body: "Thanks.", mentions: [AGENT_TARGET], replyTo: root });
    expect(messageRoutes, "the requests the page sent to a message route").toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): three surfaces load cold, one after the other, and each sends a reply.
test("a reply in the thread of an old message whose mention only an edit gave names nobody, from a conversation card, the Threads view and the outline", async ({
  browser,
}) => {
  await setLiveSessions([AGENT]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Whom a reply names" });
  const root = await createMessage(
    issue.key,
    { body: "Is the rollout green?" },
    { login: "alice" }
  );
  await sql(`UPDATE comments SET moved = true WHERE id = ${sqlLiteral(root.id)}`);
  await editComment(
    root.id,
    { body: `Is the rollout green? [Kestrel](dispatch://agent/${AGENT.session_id})` },
    { login: "alice" }
  );
  const commentsPath = `/api/v1/issues/${issue.key}/comments`;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const replies: { asked: unknown; mentions: readonly unknown[] | null | undefined }[] = [];
    const sendReply = async (send: () => Promise<void>) => {
      const sent = posted(page, commentsPath);
      await send();
      const response = await sent;
      const { comment } = await getComment(await postedId(response));
      replies.push({ asked: response.request().postDataJSON(), mentions: comment.mentions });
    };

    await page.goto(`/issues/${issue.key}/conversation`);
    await page
      .locator(`[data-turn="comment:${root.id}"]`)
      .getByRole("button", { exact: true, name: REPLY })
      .click();
    const form = page.getByRole("form", { name: "Comment composer" });
    await sendReply(async () => {
      await form.getByRole("textbox", { name: "Comment" }).pressSequentially("From the card.");
      await form.getByRole("button", { exact: true, name: SEND }).click();
    });

    await withIssuePage(alice, "alice");
    await loadThreads(page, issue.key, root.id);
    await recordEntry(page, root.id).getByRole("button", { exact: true, name: REPLY }).click();
    const box = recordBox(page, root.id);
    await sendReply(async () => {
      await box
        .getByRole("textbox", { exact: true, name: REPLY_BOX })
        .pressSequentially("From the Threads view.");
      await box.getByRole("button", { exact: true, name: SEND }).click();
    });

    await openIssue(page, issue.key);
    await sendReply(() => replyFromRow(page, root.id, "From the outline."));

    expect(replies).toEqual(
      ["From the card.", "From the Threads view.", "From the outline."].map((body) => ({
        asked: { body, reply_to: root.id },
        mentions: [],
      }))
    );
  } finally {
    await alice.close();
  }
});

function switchReplay(): Record<string, unknown> {
  return {
    frames: [
      {
        kind: "settings",
        model: "anthropic/model-a",
        models: ["anthropic/model-a", "anthropic/model-b", "openai/model-c"],
        reported: true,
        seq: 1,
        thinking: { level: "auto", levels: ["auto", "low", "medium", "high"] },
        v: 1,
      },
      {
        commands: [
          { description: "Switch the session's model", name: "model", source: "builtin" },
          { description: "Set the thinking level", name: "effort", source: "builtin" },
        ],
        kind: "commands",
        seq: 2,
        v: 1,
      },
    ],
    session_id: AGENT.session_id,
    v: 1,
  };
}

// SLOW(>=2s): two switches, each a round trip through the fake listener, and the session's take
// and answer of the first.
test("the live view's switch to a running session is a direct post with connected_only in mode steer that records its command outcome, and to a stopped session fails and is not queued", async ({
  browser,
}) => {
  await setLiveSessions([AGENT]);
  await publishAgentStreamFrame(AGENT.session_id, switchReplay(), "replay");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 800, width: 1280 });
    const messageRoutes = messageRouteRequests(page);
    const path = `/api/v1/agents/${AGENT.session_id}/comments`;
    await page.goto(`/agents/${AGENT.session_id}/live`);
    const model = page.getByRole("combobox", { name: "Model" });
    await expect(model).toHaveValue("anthropic/model-a");

    const first = posted(page, path);
    await model.selectOption("anthropic/model-b");
    const response = await first;
    expect(response.request().postDataJSON()).toEqual({
      body: "/model anthropic/model-b",
      connected_only: true,
      delivery: "steer",
    });
    const id = await postedId(response);
    await expect
      .poll(async () => (await attemptsOf(id)).map(({ state }) => state))
      .toEqual(["sent"]);
    await takeDirectPost(id, 1, AGENT_ACTOR);
    await replyToDirectPost(
      id,
      { attempt: 1, body: "Model set to anthropic/model-b.", command_outcome: "ran" },
      AGENT_ACTOR
    );
    await expect
      .poll(async () =>
        ((await getComment(id)).comment.deliveries ?? []).map((attempt) => ({
          command_outcome: attempt.command_outcome,
          connected_only: attempt.connected_only,
          delivery: attempt.delivery,
          target: attempt.target,
        }))
      )
      .toEqual([
        { command_outcome: "ran", connected_only: true, delivery: "steer", target: AGENT_TARGET },
      ]);

    await setSessionStopped(AGENT.session_id, true);
    const second = posted(page, path);
    await model.selectOption("openai/model-c");
    const stopped = await postedId(await second);
    await expect(page.getByRole("status").and(page.getByTestId("agent-switch-status"))).toHaveText(
      "No answer came from the session: the session is stopped"
    );
    expect(await attemptsOf(stopped)).toEqual([
      { attempt: 1, delivery: "steer", state: "failed", target: AGENT_TARGET },
    ]);
    expect(
      (await getSentMessages()).map((send) => [send.message, send.connected_only])
    ).toContainEqual(["/model openai/model-c", true]);
    expect(messageRoutes, "the requests the page sent to a message route").toEqual([]);
  } finally {
    await alice.close();
  }
});

async function failedMention(): Promise<{ id: string; issue: string }> {
  await setLiveSessions([AGENT]);
  // A 404 fails a mention; a 503 would leave it pending.
  await setSessionSendStatus(AGENT.session_id, 404);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A delivery to retry" });
  const comment = await createComment(issue.key, {
    body: "Is the rollout green?",
    delivery: "steer",
    mentions: [{ target: AGENT_TARGET }],
  });
  await expect
    .poll(async () => (await attemptsOf(comment.id)).map(({ state }) => state), {
      message: "the mention's attempt did not fail",
    })
    .toEqual(["failed"]);
  await setSessionSendStatus(AGENT.session_id, 200);
  return { id: comment.id, issue: issue.key };
}

async function expectRetried(
  page: Page,
  id: string,
  control: Locator,
  mode: "aside" | "btw" | "steer"
): Promise<void> {
  const asked = page.waitForRequest(
    (request) =>
      request.method() === "POST" &&
      new URL(request.url()).pathname === `/api/v1/comments/${id}/deliveries`
  );
  await control.click();
  expect((await asked).postDataJSON()).toEqual({ delivery: mode, target: AGENT_TARGET });
  await expect
    .poll(async () =>
      (await attemptsOf(id)).map(({ attempt, delivery, target }) => ({ attempt, delivery, target }))
    )
    .toEqual([
      { attempt: 1, delivery: "steer", target: AGENT_TARGET },
      { attempt: 2, delivery: mode, target: AGENT_TARGET },
    ]);
}

// SLOW(>=2s): the mention's first attempt fails only once the listener take-over window passed.
test("Retry from the Agents page makes a new attempt of the comment in the mode chosen", async ({
  browser,
}) => {
  const { id } = await failedMention();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const messageRoutes = messageRouteRequests(page);
    await openAgents(page);
    const card = agentRow(page, AGENT.session_id);
    await card.getByRole("button", { exact: true, name: AGENT.title }).click();
    await expectRetried(page, id, card.getByRole("button", { name: "Use BTW instead" }), "btw");
    expect(messageRoutes, "the requests the page sent to a message route").toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the copy's first try fails at the listener, and its next try, on the relay's
// back-off, finds the agent no longer takes the copy's mode.
test("Retry from the broadcast page makes a new attempt of the copy in the mode chosen", async ({
  browser,
}) => {
  await setLiveSessions([AGENT]);
  // A 404 queues direct copies; a 503 keeps this copy pending until its mode is refused.
  await setSessionSendStatus(AGENT.session_id, 503);
  const broadcast = await createBroadcast({
    body: "Report status.",
    delivery: "steer",
    session_ids: [AGENT.session_id],
  });
  const copy = (broadcast.recipients ?? [])[0]?.message.id;
  if (copy === undefined) throw new Error("the broadcast made no copy for the agent");
  await expect
    .poll(async () => JSON.stringify(await getSentMessages()), {
      message: "the copy's first try did not reach the listener",
    })
    .toContain(copy);
  await setLiveSessions([{ ...AGENT, capabilities: ["btw"] }]);
  await expect
    .poll(async () => (await attemptsOf(copy)).map(({ state }) => state), {
      message: "the copy's attempt did not fail",
    })
    .toEqual(["failed"]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const messageRoutes = messageRouteRequests(page);
    await page.goto(`/agents/broadcasts/${broadcast.id}`);
    const recipient = page.getByRole("article", { name: AGENT.title });
    await expectRetried(
      page,
      copy,
      recipient.getByRole("button", { name: "Use BTW instead" }),
      "btw"
    );
    expect(messageRoutes, "the requests the page sent to a message route").toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the mention's first attempt fails only once the listener take-over window passed.
test("Retry from a conversation card makes a new attempt of the comment in the mode chosen", async ({
  browser,
}) => {
  const { id, issue } = await failedMention();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const messageRoutes = messageRouteRequests(page);
    await page.goto(`/issues/${issue}/conversation`);
    const deliveries = page
      .locator(`[data-turn="comment:${id}"]`)
      .getByRole("list", { name: "Mention deliveries" });
    await expectRetried(
      page,
      id,
      deliveries.getByRole("button", { name: "Use Aside instead" }),
      "aside"
    );
    expect(messageRoutes, "the requests the page sent to a message route").toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the mention's first attempt fails only once the listener take-over window passed.
test("Retry from the issue page's delivery facts makes a new attempt of the comment in its mode", async ({
  browser,
}) => {
  const { id, issue } = await failedMention();
  const alice = await asUser(browser, "alice");
  try {
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const messageRoutes = messageRouteRequests(page);
    const facts = await rowFacts(page, issue, id);
    const deliveries = facts.locator("[data-deliveries]");
    await expectRetried(
      page,
      id,
      deliveries.getByRole("button", { exact: true, name: "Retry" }),
      "steer"
    );
    expect(messageRoutes, "the requests the page sent to a message route").toEqual([]);
  } finally {
    await alice.close();
  }
});

type KeptStanding = "went out" | "re-pressed" | "stale" | "never out";

// Omitting commentRoutes restores the send as an old tab's message-route write.
function keptAgentSend(key: string, body: string, standing: KeptStanding): KeptWrite {
  const out = standing === "went out" || standing === "stale";
  return {
    carried: standing === "never out" ? null : "POST",
    detail: {
      draft: {
        ask: { multiple: false, options: [], urgency: "med" },
        draft: { body, replacement: "" },
      },
      mutationKey: ["agent-composer", AGENT.session_id],
      request: {
        ask: { multiple: false, options: [], urgency: "med" },
        draft: { body, replacement: "" },
        edit: null,
        kind: "comment",
        owner: { kind: "session", sessionId: AGENT.session_id },
        plainDelivery: "steer",
        replyTo: null,
        sendKey: key,
      },
    },
    key,
    keyed: true,
    kind: "composer",
    label: `Message to ${AGENT.title}`,
    login: "alice",
    made: "Sent",
    presentation: "composer",
    pressedAt: Date.now() - (standing === "stale" ? KEPT_SEND_RESUME_MS + 60_000 : 1_000),
    request:
      standing === "re-pressed"
        ? null
        : {
            body: { body, delivery: "steer" },
            method: "POST",
            path: `/api/v1/agents/${AGENT.session_id}/messages`,
          },
    sent: out,
    state: out ? { status: "sending" } : { status: "queued" },
    target: AGENT_TARGET,
  };
}

// addInitScript runs on reload too; replanting would overwrite the store's resumed write.
async function plantKept(page: Page, kept: KeptWrite): Promise<void> {
  await page.addInitScript(
    ({ name, value }) => {
      const planted = `e2e.planted:${name}`;
      if (window.sessionStorage.getItem(planted) !== null) return;
      window.sessionStorage.setItem(planted, "1");
      window.sessionStorage.setItem(name, value);
    },
    { name: `dispatch.write:${kept.key}`, value: JSON.stringify({ ...kept, version: 1 }) }
  );
}

async function agentPosts(): Promise<{ body: string; id: string }[]> {
  return (await listAgentComments(AGENT.session_id)).map(({ body, id }) => ({ body, id }));
}

function keyedAnswer(
  page: Page,
  path: string
): Promise<{ key: string | undefined; response: Response }> {
  return page
    .waitForResponse(
      (response) =>
        response.request().method() === "POST" && new URL(response.url()).pathname === path
    )
    .then((response) => ({ key: response.request().headers()["idempotency-key"], response }));
}

for (const standing of ["went out", "re-pressed"] as const) {
  // SLOW(>=2s): the first post made through the API, then the Agents page loaded over the kept
  // write, which the store takes up as the person signs in.
  test(`a send an old tab kept ${standing === "went out" ? "out" : "as a re-pressed Retry"} under a key that carried a message-route request resumes on that route and is answered with the first post`, async ({
    browser,
  }) => {
    await setLiveSessions([AGENT]);
    const key = randomUUID();
    const body = "Status of the rollout?";
    const first = await createAgentMessage(
      AGENT.session_id,
      { body, delivery: "steer" },
      { idempotencyKey: key }
    );
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await plantKept(page, keptAgentSend(key, body, standing));
      const messageRoutes = messageRouteRequests(page);
      const resumed = keyedAnswer(page, `/api/v1/agents/${AGENT.session_id}/messages`);
      await openAgents(page);
      const { key: sentKey, response } = await resumed;
      expect(sentKey, "the key the resumed send went under").toBe(key);
      expect(response.request().postDataJSON()).toEqual({ body, delivery: "steer" });
      expect(response.ok(), `the resumed send answered ${response.status()}`).toBe(true);
      expect(await postedId(response), "the post Dispatch answered the key with").toBe(first.id);
      await expect.poll(() => keptWrites(page), { message: "a kept write is left" }).toBe(0);
      expect(await agentPosts()).toEqual([{ body, id: first.id }]);
      expect(messageRoutes, "the one message-route request is the resumed send").toEqual([
        `POST /api/v1/agents/${AGENT.session_id}/messages`,
      ]);
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): the first post made through the API, the Agents page loaded over the kept write,
// and the row's Retry of the send that came back not confirmed.
test("a send an old tab kept out past the resume window comes back for Retry, which goes on its message route and is answered with the first post", async ({
  browser,
}) => {
  await setLiveSessions([AGENT]);
  const key = randomUUID();
  const body = "Status of the rollout?";
  const first = await createAgentMessage(
    AGENT.session_id,
    { body, delivery: "steer" },
    { idempotencyKey: key }
  );
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await plantKept(page, keptAgentSend(key, body, "stale"));
    const messageRoutes = messageRouteRequests(page);
    await openAgents(page);
    const card = agentRow(page, AGENT.session_id);
    await card.getByRole("button", { exact: true, name: AGENT.title }).click();
    const retry = card.getByRole("button", { exact: true, name: "Retry" });
    await expect(retry).toBeVisible();
    expect(messageRoutes, "a request before Retry").toEqual([]);
    const resumed = keyedAnswer(page, `/api/v1/agents/${AGENT.session_id}/messages`);
    await retry.click();
    const { key: sentKey, response } = await resumed;
    expect(sentKey, "the key Retry went under").toBe(key);
    expect(response.request().postDataJSON()).toEqual({ body, delivery: "steer" });
    expect(await postedId(response), "the post Dispatch answered the key with").toBe(first.id);
    expect(await agentPosts()).toEqual([{ body, id: first.id }]);
    expect(messageRoutes, "the one message-route request is Retry's").toEqual([
      `POST /api/v1/agents/${AGENT.session_id}/messages`,
    ]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the Agents page loaded over the kept write, which the store takes up as the person
// signs in, and the post it makes read back.
test("a send an old tab kept under a key that carried nothing goes on the direct-post route", async ({
  browser,
}) => {
  await setLiveSessions([AGENT]);
  const key = randomUUID();
  const body = "Status of the rollout?";
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await plantKept(page, keptAgentSend(key, body, "never out"));
    const messageRoutes = messageRouteRequests(page);
    const sent = keyedAnswer(page, `/api/v1/agents/${AGENT.session_id}/comments`);
    await openAgents(page);
    const { key: sentKey, response } = await sent;
    expect(sentKey, "the key the send went under").toBe(key);
    expect(response.request().postDataJSON()).toEqual({ body, delivery: "steer" });
    const id = await postedId(response);
    await expect.poll(() => keptWrites(page), { message: "a kept write is left" }).toBe(0);
    expect(await agentPosts()).toEqual([{ body, id }]);
    expect(messageRoutes, "the requests the page sent to a message route").toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the first post made through the API, then Threads loaded over the kept write.
test("a Threads post an old tab kept out lands with the first post and refreshes the issue's comment reads", async ({
  browser,
}) => {
  await setLiveSessions([AGENT]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A kept thread" });
  const key = randomUUID();
  const body = "Is the rollout green?";
  const request = { body, delivery: "steer", target: AGENT_TARGET };
  const first = await createMessage(issue.key, request, { idempotencyKey: key });
  const kept: KeptWrite = {
    carried: "POST",
    detail: { body, issueKey: issue.key },
    issue: issue.key,
    key,
    keyed: true,
    kind: "threads-message",
    label: "New thread",
    login: "alice",
    made: "Sent",
    presentation: "composer",
    pressedAt: Date.now() - 1_000,
    request: { body: request, method: "POST", path: `/api/v1/issues/${issue.key}/messages` },
    sent: true,
    state: { status: "sending" },
    target: null,
  };
  const alice = await asUser(browser, "alice");
  try {
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await plantKept(page, kept);
    const order: string[] = [];
    page.on("response", (response) => {
      if (response.request().method() === "POST" && isMessageRoute(response.url())) {
        order.push("landed");
      }
    });
    page.on("request", (sent) => {
      if (
        sent.method() === "GET" &&
        new URL(sent.url()).pathname === `/api/v1/issues/${issue.key}/comments`
      ) {
        order.push("read comments");
      }
    });
    const messageRoutes = messageRouteRequests(page);
    const resumed = keyedAnswer(page, `/api/v1/issues/${issue.key}/messages`);
    await page.goto(threadsPath(issue.key));
    const { key: sentKey, response } = await resumed;
    expect(sentKey, "the key the resumed post went under").toBe(key);
    expect(await postedId(response), "the post Dispatch answered the key with").toBe(first.id);
    await expect
      .poll(
        () => {
          const landed = order.indexOf("landed");
          return landed === -1 ? [] : order.slice(landed + 1);
        },
        { message: "the reads of the issue's comments after the post landed" }
      )
      .toContain("read comments");
    expect((await listComments(issue.key)).map(({ body, id }) => ({ body, id }))).toEqual([
      { body, id: first.id },
    ]);
    expect(messageRoutes, "the one message-route request is the resumed post").toEqual([
      `POST /api/v1/issues/${issue.key}/messages`,
    ]);
  } finally {
    await alice.close();
  }
});
