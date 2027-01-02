/** @stack real idempotency keys and one delivery proved against the server */
import { IDEMPOTENCY_KEY_IN_FLIGHT, IDEMPOTENCY_RUN_LIMIT_MS } from "@legion/contracts";

import {
  agentRow,
  getSentMessages,
  openAgents,
  plannerSession,
  postedBroadcasts,
  reviewerSession,
  seedAgents,
  setSessionSendDelay,
} from "./agents";
import {
  dashboardOrigin,
  listBroadcasts,
  listComments,
  publishAgentStreamFrame,
  slowWrites,
} from "./api";
import {
  dropFirstAnswer,
  keptWrites,
  replayed,
  runClockUntil,
  watchAnswers,
  watchWrites,
} from "./keyed-writes";
import { pickReference } from "./ref-picker";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const messages = `/api/v2/agents/${plannerSession.session_id}/comments`;
const broadcasts = "/api/v2/broadcasts";

async function send(page: Page, body: string): Promise<void> {
  const field = agentRow(page, plannerSession.session_id).getByRole("textbox", { name: "Comment" });
  await page.keyboard.press("j");
  await page.keyboard.press("Enter");
  await expect(field).toBeFocused();
  await page.keyboard.type(body);
  await page.keyboard.press("Control+Enter");
}

async function broadcast(page: Page, body: string): Promise<void> {
  for (const title of ["Planner", "Reviewer"]) {
    await page.getByRole("checkbox", { name: `Select ${title} for broadcast` }).check();
  }
  const composer = page.getByRole("region", { name: "Broadcast" });
  await composer.getByRole("textbox", { name: "Broadcast message" }).fill(body);
  await composer.getByRole("button", { name: "Send to 2" }).click();
}

async function plannerAttempts(
  issueKey: string
): Promise<{ attempt: number; comment: string; state: string }[]> {
  return (await listComments(issueKey))
    .flatMap(({ deliveries }) => deliveries ?? [])
    .filter((delivery) => delivery.session_id === plannerSession.session_id)
    .map(({ attempt, comment_id, state }) => ({ attempt, comment: comment_id, state }));
}

test("a send whose answer is lost is tried again under its key, and delivered once", async ({
  browser,
}) => {
  await seedAgents();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const posts = watchWrites(page, "POST", messages);
    const firstAnswer = dropFirstAnswer(page, `**${messages}`, "POST");
    const landed = replayed(page, "POST", messages);
    await page.clock.install();
    await openAgents(page);
    await send(page, "Exactly once, please");

    const answer = await runClockUntil(page, landed);
    expect(await firstAnswer).toBe(201);
    expect(answer.status()).toBe(201);
    expect(posts).toHaveLength(2);
    const [first, second] = posts;
    expect(first).toEqual({
      input: { body: "Exactly once, please", delivery: "aside" },
      key: expect.any(String),
    });
    expect(second).toEqual(first);
    expect((await answer.json()).body).toBe("Exactly once, please");
    await expect
      .poll(getSentMessages)
      .toMatchObject([
        { message: "Exactly once, please", target_session: plannerSession.session_id },
      ]);
    const row = agentRow(page, plannerSession.session_id);
    await expect(row.getByRole("textbox", { name: "Comment" })).toHaveValue("");
    await expect(row.getByText(/^Couldn't send/)).toHaveCount(0);
    expect(await getSentMessages()).toHaveLength(1);
  } finally {
    await alice.close();
  }
});

test("a send a server that is down answers 503 is tried again, not refused, and delivered once", async ({
  browser,
}) => {
  await seedAgents();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const posts = watchWrites(page, "POST", messages);
    let refused = false;
    await page.route(`**${messages}`, async (route) => {
      if (route.request().method() !== "POST" || refused) return route.fallback();
      refused = true;
      return route.fulfill({
        body: JSON.stringify({ code: "UNAVAILABLE", error: "the server is down" }),
        contentType: "application/json",
        status: 503,
      });
    });
    const landed = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === messages &&
        response.status() === 201
    );
    await page.clock.install();
    await openAgents(page);
    await send(page, "Once, after the outage");

    expect((await runClockUntil(page, landed)).headers()["idempotency-replayed"]).toBeUndefined();
    expect(refused).toBe(true);
    expect(posts).toHaveLength(2);
    const [first, second] = posts;
    expect(first?.key).toEqual(expect.any(String));
    expect(second).toEqual(first);
    const row = agentRow(page, plannerSession.session_id);
    await expect(row.getByRole("textbox", { name: "Comment" })).toHaveValue("");
    await expect(row.getByText(/^Couldn't send/)).toHaveCount(0);
    await expect
      .poll(getSentMessages)
      .toMatchObject([
        { message: "Once, after the outage", target_session: plannerSession.session_id },
      ]);
  } finally {
    await alice.close();
  }
});

test("a send held through a reload is resumed under its key, and delivered once @webkit @firefox", async ({
  browser,
}) => {
  await seedAgents();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const posts = watchWrites(page, "POST", messages);
    const prompts: string[] = [];
    page.on("dialog", (dialog) => {
      prompts.push(dialog.type());
      void dialog.accept();
    });
    const reloaded = Promise.withResolvers<void>();
    const firstAnswer = dropFirstAnswer(page, `**${messages}`, "POST", reloaded.promise);
    const resumed = replayed(page, "POST", messages);
    await openAgents(page);
    await send(page, "Kept through the reload");
    expect(await firstAnswer).toBe(201);

    await page.reload();
    reloaded.resolve();
    await resumed;
    expect(prompts).toEqual(["beforeunload"]);
    expect(posts).toHaveLength(2);
    const [first, second] = posts;
    expect(first).toEqual({
      input: { body: "Kept through the reload", delivery: "aside" },
      key: expect.any(String),
    });
    expect(second).toEqual(first);
    await expect
      .poll(getSentMessages)
      .toMatchObject([
        { message: "Kept through the reload", target_session: plannerSession.session_id },
      ]);
    await expect.poll(() => keptWrites(page)).toBe(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the row seeds two live sessions, opens the Agents page, and waits until the server
test("a broadcast whose answer is lost is tried again under its key, and each agent hears it once", async ({
  browser,
}) => {
  await seedAgents();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const posted = postedBroadcasts(page);
    const firstAnswer = dropFirstAnswer(page, `**${broadcasts}`, "POST");
    const landed = replayed(page, "POST", broadcasts);
    await page.clock.install();
    await openAgents(page);
    await broadcast(page, "Exactly once, everyone");

    const answer = await runClockUntil(page, landed);
    expect(await firstAnswer).toBe(201);
    await page.waitForURL(/\/agents\/broadcasts\/[0-9a-f-]+$/u);
    expect(page.url().split("/").at(-1)).toBe((await answer.json()).id);
    expect(posted.length).toBeGreaterThanOrEqual(2);
    const [first] = posted;
    expect(first).toEqual({
      input: {
        body: "Exactly once, everyone",
        delivery: "btw",
        session_ids: [plannerSession.session_id, reviewerSession.session_id],
      },
      key: expect.any(String),
    });
    for (const attempt of posted) expect(attempt).toEqual(first);
    await expect
      .poll(async () => (await getSentMessages()).map((entry) => entry.target_session).sort())
      .toEqual([plannerSession.session_id, reviewerSession.session_id].sort());
    expect(await getSentMessages()).toHaveLength(2);
    await expect(page.getByText(/^Could not send/)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("a broadcast held through a reload is resumed under its key, and each agent hears it once", async ({
  browser,
}) => {
  await seedAgents();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const posted = postedBroadcasts(page);
    const prompts: string[] = [];
    page.on("dialog", (dialog) => {
      prompts.push(dialog.type());
      void dialog.accept();
    });
    const reloaded = Promise.withResolvers<void>();
    const firstAnswer = dropFirstAnswer(page, `**${broadcasts}`, "POST", reloaded.promise);
    const resumed = replayed(page, "POST", broadcasts);
    await openAgents(page);
    await broadcast(page, "Kept through the reload");
    expect(await firstAnswer).toBe(201);

    await page.reload();
    reloaded.resolve();
    await resumed;
    expect(prompts).toEqual(["beforeunload"]);
    expect(posted.length).toBeGreaterThanOrEqual(2);
    const [first] = posted;
    expect(first).toEqual({
      input: {
        body: "Kept through the reload",
        delivery: "btw",
        session_ids: [plannerSession.session_id, reviewerSession.session_id],
      },
      key: expect.any(String),
    });
    for (const attempt of posted) expect(attempt).toEqual(first);
    await expect(
      page.getByRole("region", { name: "Sends" }).getByRole("link", { name: "Sent to 2 agents" })
    ).toBeVisible();
    await expect
      .poll(async () => (await getSentMessages()).map((entry) => entry.target_session).sort())
      .toEqual([plannerSession.session_id, reviewerSession.session_id].sort());
    expect(await getSentMessages()).toHaveLength(2);
    await expect.poll(() => keptWrites(page)).toBe(0);
  } finally {
    await alice.close();
  }
});

for (const { arrived, name } of [
  { arrived: false, name: "that never arrived is posted once" },
  { arrived: true, name: "whose answer was lost is posted no second time" },
]) {
  test(`a broadcast that a build before /api/v2 saved and ${name} after a reload`, async ({
    browser,
  }) => {
    await seedAgents();
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const posted = postedBroadcasts(page);
      const answers = watchAnswers(page, "POST", broadcasts);
      page.on("dialog", (dialog) => void dialog.accept());
      await page.route(`**${broadcasts}`, (route) =>
        route.request().method() === "POST" ? route.abort("failed") : route.fallback()
      );
      await openAgents(page);
      await broadcast(page, "Saved by an earlier build");
      await expect.poll(() => posted.length).toBeGreaterThan(0);
      const [first] = posted;
      if (first?.key === undefined) throw new Error("the page sent the broadcast without a key");
      if (arrived) {
        const anotherRequestUnderTheSameKey = {
          ...first.input,
          session_ids: [...(first.input.session_ids ?? [])].reverse(),
        };
        const taken = await alice.request.post(broadcasts, {
          data: anotherRequestUnderTheSameKey,
          headers: { "Idempotency-Key": first.key, Origin: dashboardOrigin },
        });
        expect(taken.status()).toBe(201);
      }

      await page.addInitScript(() => {
        for (const [entry, json] of Object.entries(window.sessionStorage)) {
          if (!entry.startsWith("dispatch.write:")) continue;
          const kept = JSON.parse(json);
          kept.request.path = "/api/v1/broadcasts";
          window.sessionStorage.setItem(entry, JSON.stringify(kept));
        }
      });
      await page.unroute(`**${broadcasts}`);
      await page.reload();

      const sends = page.getByRole("region", { name: "Sends" });
      await expect(
        arrived
          ? sends.getByText(
              /it may have been delivered\. Dispatch's last answer: .+ With a Retry, it can be delivered twice\./
            )
          : sends.getByRole("link", { name: "Sent to 2 agents" })
      ).toBeVisible();
      await expect(sends.getByText("Saved by an earlier build")).toBeVisible();
      await expect
        .poll(() => answers.map(({ code, key, status }) => ({ code, key, status })))
        .toEqual([
          arrived
            ? { code: "KEY_REUSED", key: first.key, status: 422 }
            : { code: undefined, key: first.key, status: 201 },
        ]);
      expect(await listBroadcasts()).toHaveLength(1);
      await expect
        .poll(async () => (await getSentMessages()).map((entry) => entry.target_session).sort())
        .toEqual([plannerSession.session_id, reviewerSession.session_id].sort());
    } finally {
      await alice.close();
    }
  });
}

test("two live-view sends pressed during an outage go out in press order, each once, with Send pressable throughout @webkit @firefox", async ({
  browser,
}) => {
  await seedAgents();
  await publishAgentStreamFrame(
    plannerSession.session_id,
    {
      frames: [
        {
          kind: "message",
          message: {
            at: 1_000,
            id: "u1000",
            parts: [{ text: "Start the release notes", type: "text" }],
            role: "user",
            streaming: false,
          },
          seq: 1,
          v: 1,
        },
      ],
      session_id: plannerSession.session_id,
      v: 1,
    },
    "replay"
  );
  const first = "First, pressed while the network was down";
  const second = "Second, pressed after the first";
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const posts = watchWrites(page, "POST", messages);
    const answers = watchAnswers(page, "POST", messages);
    await page.clock.install();
    await page.goto(`/agents/${plannerSession.session_id}/live`);
    await expect(page.getByTestId("agent-thread")).toContainText("Start the release notes");
    const composer = page.getByTestId("agent-composer");
    const field = composer.locator("textarea");
    const send = composer.getByRole("button", { exact: true, name: "Send" });

    await alice.setOffline(true);
    for (const body of [first, second]) {
      await field.fill(body);
      await expect(send).toBeEnabled();
      await send.click();
      await expect(field).toHaveValue("");
    }
    await field.fill("A third, typed while both are out");
    await expect(send).toBeEnabled();
    await field.fill("");
    expect(await getSentMessages()).toEqual([]);

    await alice.setOffline(false);
    await runClockUntil(
      page,
      expect
        .poll(() => new Set(answers.filter((a) => a.status === 201).map((a) => a.key)).size, {
          timeout: 30_000,
        })
        .toBe(2)
    );
    await expect
      .poll(async () => (await getSentMessages()).map((sent) => sent.message))
      .toEqual([first, second]);
    const keys = [...new Set(posts.map((post) => post.key))];
    expect(keys).toHaveLength(2);
    expect(posts.find((post) => post.key === keys[0])?.input).toMatchObject({ body: first });
    expect(posts.find((post) => post.key === keys[1])?.input).toMatchObject({ body: second });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the row seeds two live sessions, and the page waits out its one-second backoffs on
test("a comment the page gives up on while Dispatch still writes it is answered from its key, its @-mention delivered once", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const issueKey = await seedAgents();
  const path = `/api/v1/issues/${issueKey}/comments`;
  const alice = await asUser(browser, "alice");
  try {
    await slowWrites("POST", path, IDEMPOTENCY_RUN_LIMIT_MS);
    const page = await alice.newPage();
    const posts = watchWrites(page, "POST", path);
    const answers = watchAnswers(page, "POST", path);
    const landed = replayed(page, "POST", path);
    await page.clock.install();
    await page.goto(`/issues/${issueKey}/conversation`);
    const form = page.getByRole("form", { name: "Comment composer" }).last();
    const field = form.getByLabel("Comment");
    await pickReference(field, "Heads up @", /^Planner\b/);
    await form.getByRole("button", { exact: true, name: "Send" }).click();

    await expect.poll(() => posts.length, { timeout: 15_000 }).toBe(1);
    expect(await plannerAttempts(issueKey)).toEqual([]);
    expect(await getSentMessages()).toEqual([]);
    await page.clock.fastForward(15_000);

    await expect
      .poll(
        () =>
          answers.some(
            (answer) => answer.status === 409 && answer.code === IDEMPOTENCY_KEY_IN_FLIGHT
          ),
        {
          message:
            "Dispatch never answered a repeat 409 KEY_IN_FLIGHT while the first run was held",
        }
      )
      .toBe(true);
    expect(new Set(posts.map((post) => post.key)).size).toBe(1);
    await slowWrites("POST", path, 0);

    const answer = await landed;
    expect(answer.status()).toBe(201);
    const comment: { id: string } = await answer.json();
    await expect
      .poll(() => plannerAttempts(issueKey), { timeout: 10_000 })
      .toEqual([{ attempt: 1, comment: comment.id, state: "sent" }]);
    expect(
      (await getSentMessages()).filter((sent) => sent.target_session === plannerSession.session_id)
    ).toHaveLength(1);
    await expect(field).toHaveValue("");
    await expect(page.getByText(/^Couldn't send/)).toHaveCount(0);
  } finally {
    await slowWrites("POST", path, 0);
    await alice.close();
  }
});

// SLOW(>=2s): the listener's 4 s answer to the mention's send is the server's own time, which no
test("a comment whose @-mention's send is slow is answered before the send, with no repeat, and delivered once @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const issueKey = await seedAgents();
  const path = `/api/v1/issues/${issueKey}/comments`;
  await setSessionSendDelay(plannerSession.session_id, 4_000);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const posts = watchWrites(page, "POST", path);
    const answered = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" && new URL(response.url()).pathname === path
    );
    await page.goto(`/issues/${issueKey}/conversation`);
    const form = page.getByRole("form", { name: "Comment composer" }).last();
    const field = form.getByLabel("Comment");
    await pickReference(field, "Heads up @", /^Planner\b/);
    await form.getByRole("button", { exact: true, name: "Send" }).click();

    const answer = await answered;
    expect(answer.status()).toBe(201);
    expect(answer.headers()["idempotency-replayed"]).toBeUndefined();
    const comment: {
      id: string;
      deliveries: { target: string; session_id?: string | null; state: string }[];
    } = await answer.json();
    expect(
      comment.deliveries
        .filter((delivery) => delivery.target === `session:${plannerSession.session_id}`)
        .map((delivery) => delivery.state)
    ).toEqual(["pending"]);
    await expect(field).toHaveValue("");
    await expect
      .poll(
        async () => {
          const listed = (await listComments(issueKey)).find((row) => row.id === comment.id);
          return (listed?.deliveries ?? [])
            .filter((delivery) => delivery.session_id === plannerSession.session_id)
            .map((delivery) => ({ attempt: delivery.attempt, state: delivery.state }));
        },
        { timeout: 20_000 }
      )
      .toEqual([{ attempt: 1, state: "sent" }]);
    expect(
      (await getSentMessages()).filter((sent) => sent.target_session === plannerSession.session_id)
    ).toHaveLength(1);
    expect(posts).toHaveLength(1);
    await expect(page.getByText(/^Couldn't send/)).toHaveCount(0);
  } finally {
    await setSessionSendDelay(plannerSession.session_id, 0);
    await alice.close();
  }
});
