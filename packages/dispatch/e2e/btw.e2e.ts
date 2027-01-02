/** @stack real delivery modes and sends asserted against the fake Envoy */
import { z } from "zod";
import { type FakeSession, getSentMessages, setLiveSessions, setSessionSendStatus } from "./agents";
import { createIssue, createProject, listComments } from "./api";
import { harnessWriter } from "./harness-writer";
import { modelRequests, setModelRules } from "./fake-model-helpers";
import { selectMention } from "./mention";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const planner: FakeSession = {
  capabilities: ["aside", "btw"],
  dir: "/w/legion",
  last_seen: 1_700_000_000_000,
  machine_id: "e2e",
  roles: [],
  session_id: "s1",
  title: "planner",
};

async function post(page: Page): Promise<Record<string, unknown>> {
  const response = page.waitForResponse(
    (candidate) =>
      candidate.request().method() === "POST" &&
      /\/api\/v1\/issues\/[^/]+\/comments$/.test(candidate.url())
  );
  await page
    .getByRole("form", { name: "Comment composer" })
    .getByRole("button", { name: "Send" })
    .click();
  return (await response).request().postDataJSON() as Record<string, unknown>;
}

test("/btw with a surviving mention strips its token and sends one comment-level mode", async ({
  browser,
}) => {
  await setLiveSessions([planner]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "BTW comment" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    await selectMention(page, "/btw @", "planner");
    expect(await post(page)).toEqual({
      body: "[@planner](dispatch://agent/s1)",
      delivery: "btw",
    });
    await expect
      .poll(() => listComments(issue.key))
      .toMatchObject([
        { body: "[@planner](dispatch://agent/s1)", mentions: [{ target: "session:s1" }] },
      ]);
  } finally {
    await alice.close();
  }
});

test("a browser BTW to a harness writer answers from a read-only fork", async ({ browser }) => {
  test.skip(process.env.DISPATCH_E2E_LEGION_HARNESS !== "1", "uses the local Legion harness");
  const person = "alice";
  const fact = "The original turn recorded a cobalt beacon.";
  const question = "Which colour was the beacon?";
  const answer = "The beacon was cobalt.";
  await setModelRules([
    { contains: question, reply: { text: answer } },
    { contains: fact, reply: { text: fact } },
  ]);
  const writer = await harnessWriter(person, fact);
  const source = writer.sessionId;
  const before = await writer.head();
  await setLiveSessions([
    { ...planner, session_id: source, client_instance_id: `agentsession:${source}`, title: "C11 writer" },
  ]);
  const numberOfSends = (await getSentMessages()).length;
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "BTW through the harness" });
  const browserContext = await asUser(browser, person);
  try {
    const page = await browserContext.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    await selectMention(page, "/btw @", "C11 writer");
    await page.keyboard.press("End");
    await page.keyboard.type(` ${question}`);
    expect(await post(page)).toMatchObject({ delivery: "btw" });
    await expect
      .poll(async () => (await listComments(issue.key)).some((row) => row.body === answer &&
        row.author.kind === "session" && row.author.id === source))
      .toBe(true);
    const calls = (await modelRequests()).filter(({ text }) => text.includes(question));
    expect(calls).toHaveLength(1);
    expect(calls[0]?.text).toContain(fact);
    expect(z.object({ tools: z.array(z.unknown()).optional() }).parse(calls[0]?.body).tools ?? []).toEqual([]);
    expect(await writer.head()).toBe(before);
    expect(await getSentMessages()).toHaveLength(numberOfSends);
  } finally {
    await browserContext.close();
  }
});

test("/btw without a surviving mention remains verbatim and never sends delivery", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Plain BTW comment" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    await page
      .getByRole("form", { name: "Comment composer" })
      .getByLabel("Comment")
      .fill("/btw hello");
    expect(await post(page)).toEqual({ body: "/btw hello" });
    await expect
      .poll(() => listComments(issue.key))
      .toMatchObject([{ body: "/btw hello", deliveries: [], mentions: [] }]);
  } finally {
    await alice.close();
  }
});

test("an unsupported selected mode warns but does not prevent Send", async ({ browser }) => {
  const offline: FakeSession = { ...planner, capabilities: [], session_id: "s2", title: "worker" };
  await setLiveSessions([offline]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Unadvertised delivery" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    await selectMention(page, "/aside @", "worker");
    await expect(
      page.getByText("worker advertises no delivery mode, so sending it records a failed attempt.")
    ).toBeVisible();
    await setSessionSendStatus("s2", 404);
    expect(await post(page)).toEqual({
      body: "[@worker](dispatch://agent/s2)",
      delivery: "aside",
    });
  } finally {
    await alice.close();
  }
});

test("/btw with nothing after it keeps an agent's direct composer from sending, and Send says why on screen", async ({
  browser,
}) => {
  const worker: FakeSession = {
    capabilities: ["aside", "btw", "steer"],
    dir: "/w/legion",
    machine_id: "e2e",
    roles: [],
    session_id: "s3",
    title: "worker",
  };
  await setLiveSessions([worker]);
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    const posts: string[] = [];
    page.on("request", (request) => {
      if (request.method() === "POST" && request.url().includes("/api/v1/agents/")) {
        posts.push(request.url());
      }
    });
    await page.goto("/agents");
    const agents = page.getByRole("region", { name: "Agents" });
    const card = agents
      .locator("article")
      .filter({ has: page.getByRole("heading", { level: 2, name: "worker" }) });
    await card.getByRole("button", { exact: true, name: "worker" }).click();
    const field = card.getByRole("textbox", { name: "Comment" });
    const send = card.getByRole("button", { exact: true, name: "Send" });
    const reason = card.getByText("Type the message after /btw.", { exact: true });

    await field.fill("/btw ");
    await expect(send).toBeDisabled();
    await expect(send).toHaveAccessibleDescription("Type the message after /btw.");
    await expect(send).toHaveAttribute("title", "Type the message after /btw.");
    await expect(reason).toBeVisible();
    expect((await reason.boundingBox())?.height ?? 0).toBeGreaterThan(8);
    await field.press("Tab");
    await expect(send).toBeFocused();
    await send.click({ force: true });
    await expect(send).toBeFocused();
    await field.press("Control+Enter");

    await field.fill("/btw status?");
    await expect(send).toBeEnabled();
    await expect(send).not.toHaveAttribute("aria-describedby");
    await expect(reason).toHaveCount(0);

    const sent = page.waitForRequest(
      (request) => request.method() === "POST" && request.url().includes("/api/v1/agents/")
    );
    await send.click();
    const later = await sent;
    expect(posts).toEqual([later.url()]);
  } finally {
    await alice.close();
  }
});
