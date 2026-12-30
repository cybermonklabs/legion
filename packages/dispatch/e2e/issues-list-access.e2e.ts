/** @stack real Each read passes through the browser session, the list route and PostgreSQL. */
import type { LiveServerFrame } from "../web/src/api/types";
import {
  baseUrl,
  createComment,
  createIssue,
  createProject,
  patchIssue,
  sessionCookie,
  userHeaders,
} from "./api";
import { listOf, openFilterPanel } from "./filters";
import { holdRequests, untilRoutesSeeRequests } from "./held-press";
import { isLiveSocket, watchLiveSockets } from "./live-socket-watch";
import { sql } from "./psql";
import { expect, type Page, type Request, type Response, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";
import { asUser, signIn } from "./users";

async function seedLists() {
  await createProject({ key: "OPEN", name: "Public work" });
  await createProject({ key: "VAULT", name: "Private work" });
  const first = await createIssue({ project: "OPEN", title: "Publish the roadmap" });
  const secret = await createIssue({ project: "VAULT", title: "Private acquisition" });
  const last = await createIssue({ project: "OPEN", title: "Update billing" });
  const other = await createIssue({ project: "VAULT", title: "Confidential audit" });
  await sql(
    "update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'",
    `insert into people (email, member_kind) values
      ('listed@example.com', 'restricted'), ('unlisted@example.com', 'restricted')`,
    `insert into project_access (project_key, principal_kind, principal, added_by)
      values ('OPEN', 'person', 'listed@example.com', '{"kind":"user","id":"alice"}')`
  );
  return { first, last, secret, other };
}

async function enableIssuesAcross(page: Page) {
  await page.goto("/settings");
  await page.getByRole("checkbox", { name: "Issues across projects", exact: true }).check();
}

async function changeProjectAccess(project: string, reader: string, method: "PUT" | "DELETE") {
  const answer = await fetch(
    `${baseUrl}/api/v2/projects/${encodeURIComponent(project)}/access/persons/${encodeURIComponent(reader)}`,
    {
      headers: { ...(await userHeaders("alice")), "Idempotency-Key": crypto.randomUUID() },
      method,
    }
  );
  const body = await answer.text();
  expect(answer.status, body).toBe(200);
  const access = JSON.parse(body) as { project: string; people: string[] };
  expect(access.project).toBe(project);
  expect(access.people.includes(reader)).toBe(method === "PUT");
}

const liveReader = "bob@example.com";

async function signInVaultReader(page: Page, privateKey: string) {
  await signIn(page.context(), liveReader);
  const who = await page.request.get("/auth/whoami");
  expect(who.status()).toBe(200);
  expect(await who.json()).toMatchObject({ login: liveReader });
  expect(await sql(`select member_kind from people where email = '${liveReader}'`)).toBe("full");
  const detail = `/api/v2/issues/${privateKey}`;
  expect((await page.request.get(detail)).status()).toBe(404);
  await changeProjectAccess("VAULT", liveReader, "PUT");
  expect((await page.request.get(detail)).status()).toBe(200);
}

function watchListFrames(page: Page): LiveServerFrame[] {
  const frames: LiveServerFrame[] = [];
  page.on("websocket", (socket) => {
    if (!isLiveSocket(socket)) return;
    socket.on("framereceived", ({ payload }) => {
      frames.push(JSON.parse(String(payload)) as LiveServerFrame);
    });
  });
  return frames;
}

async function expectVaultGrantFrame(frames: readonly LiveServerFrame[], after: number) {
  const wanted = expect.objectContaining({
    type: "event",
    event: expect.objectContaining({
      type: "project.access_changed",
      actor: expect.objectContaining({ id: "alice" }),
      payload: expect.objectContaining({ project: "VAULT", change: "person_added" }),
    }),
  });
  await expect.poll(() => frames.slice(after)).toContainEqual(wanted);
}

async function expectVaultAccessRestart(frames: readonly LiveServerFrame[], after: number) {
  const started = frames.slice(0, after).reverse().find((frame) => frame.type === "events_start");
  expect(started, "the reader started the event subscription before removal").toBeDefined();
  await expect
    .poll(() => {
      const afterRemoval = frames.slice(after);
      const ended = afterRemoval.findIndex(
        (frame) => frame.type === "ended" && frame.sub === started?.sub && frame.reason === "behind"
      );
      return ended >= 0 && afterRemoval.slice(ended + 1).some(
        (frame) =>
          frame.type === "events_start" && frame.sub === started?.sub && frame.replay_complete === false
      );
    }, {
      message: "the removed reader's event subscription restarts without replay",
      timeout: 10_000,
    })
    .toBe(true);
  expect(frames.slice(after)).not.toContainEqual(
    expect.objectContaining({
      type: "event",
      event: expect.objectContaining({
        type: "project.access_changed",
        payload: expect.objectContaining({ project: "VAULT", change: "person_removed" }),
      }),
    })
  );
}

// SLOW(>=2s): mint four independent login cookies and walk the visible pages of each list.
test("the signed-in reader's visible issues determine every offset and count", async () => {
  const { first, last, secret, other } = await seedLists();
  const list = `${baseUrl}/api/v2/issues?open=true&sort=rank`;
  expect((await fetch(`${list}&limit=1&offset=0`)).status).toBe(401);
  for (const [login, expected] of [
    ["alice", [first.key, secret.key, last.key, other.key]],
    ["bob", [first.key, last.key]],
    ["listed@example.com", [first.key, last.key]],
    ["unlisted@example.com", []],
  ] as const) {
    await test.step(login, async () => {
      const headers = await userHeaders(login);
      const identity = await fetch(`${baseUrl}/auth/whoami`, { headers });
      expect(identity.status).toBe(200);
      expect(await identity.json()).toMatchObject({ login });
      const single = await fetch(`${baseUrl}/api/v2/issues/${secret.key}`, { headers });
      expect(single.status).toBe(login === "alice" ? 200 : 404);
      for (const limit of [100, 1]) {
        for (let offset = 0; offset < expected.length + limit; offset += limit) {
          const response = await fetch(`${list}&limit=${limit}&offset=${offset}`, { headers });
          const text = await response.text();
          expect(response.status, `${login} at offset ${offset}: ${text}`).toBe(200);
          if (login !== "alice") expect(text).not.toContain("VAULT");
          const page = JSON.parse(text);
          expect(page).toMatchObject({ total: expected.length, offset, limit });
          expect((page.items ?? []).map(({ key }: { key: string }) => key)).toEqual(
            expected.slice(offset, offset + limit)
          );
        }
      }
    });
  }
});

// SLOW(>=2s): hold a real private answer across a sign-in in another tab of the same browser.
test("an old list answer cannot cross a delayed change of login", async ({ page, context }, info) => {
  const { first, secret } = await seedLists();
  await enableIssuesAcross(page);
  const sockets = watchLiveSockets(page);
  const traffic = watchApiRequests(page);
  await page.goto("/issues");
  const privateRow = page.getByRole("row", { name: `${secret.key} Private acquisition`, exact: true });
  await expectQueriesSettled(page, traffic, async () => {
    await expect(privateRow).toBeVisible();
    await expect.poll(() => sockets.received.includes("events_start")).toBe(true);
  });
  const old = Promise.withResolvers<Request>();
  const deliver = Promise.withResolvers<void>();
  const released = Promise.withResolvers<"aborted" | "delivered">();
  const identify = Promise.withResolvers<void>();
  const identifying = Promise.withResolvers<void>();
  const list = (url: URL) => url.pathname === "/api/v2/issues";
  await page.route(list, async (route) => {
    const request = route.request();
    let failure: string | undefined;
    const onFailed = (failed: Request) => {
      if (failed === request) failure = failed.failure()?.errorText;
    };
    page.on("requestfailed", onFailed);
    try {
      const response = await route.fetch();
      expect(response.status()).toBe(200);
      const bytes = await response.body();
      expect(JSON.parse(bytes.toString("utf8")).items).toContainEqual(
        expect.objectContaining({ key: secret.key, title: "Private acquisition" })
      );
      old.resolve(request);
      await deliver.promise;
      let fulfilled = false;
      try {
        await route.fulfill({ response });
        fulfilled = true;
      } catch (error) {
        if (!(error instanceof Error) || error.message !== "route.fulfill: Route is already handled!") {
          throw error;
        }
      }
      const browserAnswer = fulfilled ? await request.response() : null;
      if (browserAnswer === null) {
        await expect.poll(() => failure, {
          message: "the browser cancelled the intercepted request",
        }).toBe("net::ERR_ABORTED");
        released.resolve("aborted");
      } else {
        expect(browserAnswer.status()).toBe(200);
        expect(await browserAnswer.body()).toEqual(bytes);
        released.resolve("delivered");
      }
    } finally {
      page.off("requestfailed", onFailed);
    }
  }, { times: 1 });
  await untilRoutesSeeRequests(page);
  await patchIssue(first.key, { title: "Changed public task" });
  const oldRequest = await old.promise;
  const whoAmI = (url: URL) => url.pathname === "/auth/whoami";
  await page.route(whoAmI, async (route) => {
    identifying.resolve();
    await identify.promise;
    await route.continue();
  }, { times: 1 });
  await untilRoutesSeeRequests(page);
  const second = await context.newPage();
  try {
    expect(oldRequest.failure()).toBeNull();
    await signIn(context, "bob");
    await enableIssuesAcross(second);
    await identifying.promise;
    await expect(page.getByRole("table", { name: "Issues across projects" })).toHaveCount(0);
    await expect(privateRow).toHaveCount(0);
    identify.resolve();
    await expect(page.getByText("2 open issues in board order.", { exact: true })).toBeVisible();
    await expect(page.getByRole("row", { name: `${first.key} Changed public task` })).toBeVisible();
    deliver.resolve();
    await info.attach("held Alice list outcome", {
      body: await released.promise,
      contentType: "text/plain",
    });
    await expectQueriesSettled(page, traffic, async () => {
      await expect(page.getByRole("table", { name: "Issues across projects" })).toHaveAttribute(
        "aria-rowcount",
        "3"
      );
    });
    await expect(page.getByText(/VAULT-|Private acquisition|Confidential audit/)).toHaveCount(0);

    const revised = "Private acquisition revised";
    expect((await patchIssue(secret.key, { title: revised })).title).toBe(revised);
    const returning = page.waitForResponse((response) => whoAmI(new URL(response.url())));
    await signIn(context, "alice");
    await second.reload();
    expect(await (await returning).json()).toMatchObject({ login: "alice" });
    await expect(privateRow).toHaveCount(0);
    await expect(page.getByRole("row", { name: `${secret.key} ${revised}`, exact: true })).toBeVisible();
    await expect(privateRow).toHaveCount(0);
    await expect(page.getByText("Changed public task", { exact: true })).toBeVisible();
  } finally {
    identify.resolve();
    deliver.resolve();
    await second.close();
  }
});

// SLOW(>=2s): reuse one session cookie across a real grant withdrawal in the disposable database.
test("revoking listed membership removes a private middle row and invalidates the old continuation", async () => {
  const { first, secret, last } = await seedLists();
  const email = "reader@example.com";
  const headers = await userHeaders(email);
  await sql(`insert into project_access (project_key, principal_kind, principal, added_by)
    values ('VAULT','person','reader@example.com','{"kind":"user","id":"alice"}')`);
  const list = `${baseUrl}/api/v2/issues?open=true&sort=rank&limit=1`;
  const read = async (after: string) => {
    const response = await fetch(list + after, { headers });
    expect(response.status).toBe(200);
    return response.json();
  };
  const start = await read("");
  expect(start.total).toBe(4);
  expect(start.items[0].key).toBe(first.key);
  expect(start.next_cursor).toEqual(expect.any(String));
  const next = `&cursor=${encodeURIComponent(start.next_cursor)}`;
  expect((await read(next)).items[0].key).toBe(secret.key);
  expect((await read("&offset=1")).items[0].key).toBe(secret.key);
  await changeProjectAccess("VAULT", email, "DELETE");
  const identity = await fetch(`${baseUrl}/auth/whoami`, { headers });
  expect(await identity.json()).toMatchObject({ login: email });
  const after = await read(next);
  expect(after.total).toBe(2);
  expect(after.items.map(({ key }: { key: string }) => key)).toEqual([last.key]);
  expect(after.next_cursor).toBeNull();
  expect((await read("&offset=1")).items[0].key).toBe(last.key);
  expect((await fetch(`${baseUrl}/api/v2/issues/${secret.key}`, { headers })).status).toBe(404);
  await changeProjectAccess("VAULT", email, "PUT");
  for (const position of [next, "&offset=1"]) {
    const restored = await read(position);
    expect(restored.total).toBe(4);
    expect(restored.items.map(({ key }: { key: string }) => key)).toEqual([secret.key]);
  }
});

// SLOW(>=2s): reuse one restricted session across signed revocation and restoration.
test("the next signed list read reflects a restricted reader's grant change", async () => {
  const { first, last } = await seedLists();
  const reader = "listed@example.com";
  const headers = await userHeaders(reader);
  const identity = await fetch(`${baseUrl}/auth/whoami`, { headers });
  expect(await identity.json()).toMatchObject({ login: reader });
  expect(await sql("select member_kind from people where email = 'listed@example.com'"))
    .toBe("restricted");

  async function expectVisible(want: string[]) {
    const response = await fetch(`${baseUrl}/api/v2/issues?open=true&sort=rank`, { headers });
    expect(response.status).toBe(200);
    const answer = await response.json();
    expect(answer.total).toBe(want.length);
    expect((answer.items ?? []).map(({ key }: { key: string }) => key)).toEqual(want);
  }

  await expectVisible([first.key, last.key]);
  await changeProjectAccess("OPEN", reader, "DELETE");
  await expectVisible([]);
  await changeProjectAccess("OPEN", reader, "PUT");
  await expectVisible([first.key, last.key]);
});

// SLOW(>=2s): exercise the same hierarchy and grouped list with two authenticated readers.
test("a private intermediate parent separates the visible subtree and roots", async ({ page }) => {
  await createProject({ key: "AA", name: "First" });
  await createProject({ key: "BB", name: "Second" });
  const root = await createIssue({ project: "AA", title: "Root" });
  const hidden = await createIssue({ project: "BB", title: "Private bridge", parent: root.key });
  const child = await createIssue({ project: "AA", title: "Detached", parent: hidden.key });
  const visible = await createIssue({ project: "AA", title: "Direct", parent: root.key });
  await sql("update projects set owner='alice', visibility='private' where key='BB'");
  const query = `/api/v2/issues?sort=rank&ancestor=${root.key}`;
  const member = await page.request.get(query);
  expect(member.status()).toBe(200);
  expect((await member.json()).items).toContainEqual(
    expect.objectContaining({ key: child.key, ancestor_path: [hidden.key] })
  );
  await page.context().addCookies([await sessionCookie("bob")]);
  const outsider = await page.request.get(query);
  expect(outsider.status()).toBe(200);
  expect(await outsider.json()).toMatchObject({ total: 1, items: [{ key: visible.key }] });
  const roots = await page.request.get("/api/v2/issues?sort=rank&roots=true");
  expect((await roots.json()).items.map(({ key }: { key: string }) => key)).toEqual([root.key, child.key]);
  await enableIssuesAcross(page);
  await page.goto(`/issues?parent=${root.key}&subtree=1&group=project&sort=created`);
  await expect(page.getByRole("row", { name: `${visible.key} Direct` })).toBeVisible();
  await expect(page.getByText(/Private bridge|Detached/)).toHaveCount(0);
});

// SLOW(>=2s): separate signed-in contexts load the real list and observe permission writes on the live socket.
test("a listed reader loses private issues before the refresh answers and sees them again after a grant", async ({
  browser,
  page,
}) => {
  const { first, last, secret, other } = await seedLists();
  await patchIssue(last.key, { status: "todo", priority: 2 });
  await patchIssue(secret.key, { status: "todo", priority: 1, blocked_by: [last.key] });

  const outsider = await asUser(browser, "bob", { baseURL: baseUrl });
  try {
    const outside = await outsider.newPage();
    await enableIssuesAcross(outside);
    await outside.goto("/issues");
    const outsiderRows = outside.locator("[data-issue-row]");
    await expect(outsiderRows).toHaveCount(2);
    await expect(outsiderRows.nth(0)).toHaveAttribute("data-issue-row", first.key);
    await expect(outsiderRows.nth(1)).toHaveAttribute("data-issue-row", last.key);
    expect(await (await outsider.request.get("/auth/whoami")).json()).toMatchObject({ login: "bob" });
  } finally {
    await outsider.close();
  }

  await signInVaultReader(page, secret.key);
  await enableIssuesAcross(page);
  const frames = watchListFrames(page);
  const released = Promise.withResolvers<void>();
  const older = Promise.withResolvers<Request>();
  const releaseOlder = Promise.withResolvers<void>();
  let holdOlder = false;
  let withdrawing = false;
  let held = 0;
  await page.route((url) => url.pathname === "/api/v2/issues", async (route) => {
    const request = route.request();
    if (request.method() !== "GET") return route.continue();
    if (holdOlder) {
      holdOlder = false;
      const response = await route.fetch();
      expect(response.status()).toBe(200);
      expect(await response.json()).toMatchObject({
        total: 4,
        items: expect.arrayContaining([expect.objectContaining({ key: secret.key })]),
      });
      older.resolve(request);
      await releaseOlder.promise;
      if (request.failure() === null) await route.fulfill({ response });
      return;
    }
    if (withdrawing) {
      held += 1;
      await released.promise;
    }
    await route.continue();
  });
  const traffic = watchApiRequests(page);
  await page.goto("/issues");
  const table = page.getByRole("table", { name: "Issues across projects" });
  const rows = table.locator("[data-issue-row]");
  const rankLink = rows.and(page.locator(`[data-issue-row="${last.key}"]`))
    .getByRole("link", { name: secret.key, exact: true });
  const privateText = page.getByText(/Private acquisition|Confidential audit/);
  await expectQueriesSettled(page, traffic, async () => {
    await expect(rows).toHaveCount(4);
    await expect(rows.nth(1)).toHaveAttribute("data-issue-row", secret.key);
    await expect(rankLink).toHaveAttribute("href", `/issues/${secret.key}`);
    await expect(rows.nth(3)).toHaveAttribute("data-issue-row", other.key);
    await expect.poll(() => frames.some((frame) => frame.type === "events_start")).toBe(true);
  });

  try {
    holdOlder = true;
    await patchIssue(first.key, { title: "Publish the updated roadmap" });
    const staleRequest = await older.promise;
    expect(staleRequest.failure()).toBeNull();
    withdrawing = true;
    const beforeRemoval = frames.length;
    await changeProjectAccess("VAULT", liveReader, "DELETE");
    await expectVaultAccessRestart(frames, beforeRemoval);
    await expect.poll(() => staleRequest.failure()?.errorText, {
      message: "the browser cancelled the old signed list request",
    }).toBe("net::ERR_ABORTED");
    releaseOlder.resolve();
    await expect.poll(() => held).toBeGreaterThan(0);
    await expect(rankLink).toHaveCount(0);
    await expect(privateText).toHaveCount(0);
    await expect(table).toHaveCount(0);
    await expect(page.getByText("4 open issues in board order.", { exact: true })).toHaveCount(0);
    expect((await page.request.get(`/api/v2/issues/${secret.key}`)).status()).toBe(404);
  } finally {
    withdrawing = false;
    released.resolve();
    releaseOlder.resolve();
  }

  await expect(page.getByText("2 open issues in board order.", { exact: true })).toBeVisible();
  await expect(rows.nth(0)).toHaveAttribute("data-issue-row", first.key);
  await expect(rows.nth(1)).toHaveAttribute("data-issue-row", last.key);
  await expect(privateText).toHaveCount(0);
  await expect(rankLink).toHaveCount(0);
  await page.getByRole("navigation", { name: "Navigation" }).getByRole("link", { name: /^Inbox/ }).click();
  await expect(page.getByRole("heading", { name: "Inbox", level: 1 })).toBeVisible();
  await page.goBack();
  await expect(rows).toHaveCount(2);
  const starts = frames.filter((frame) => frame.type === "events_start").length;
  await page.reload();
  await expect(rows).toHaveCount(2);
  await expect(privateText).toHaveCount(0);
  await expect.poll(() => frames.filter((frame) => frame.type === "events_start").length)
    .toBeGreaterThan(starts);

  const beforeGrant = frames.length;
  await changeProjectAccess("VAULT", liveReader, "PUT");
  await expectVaultGrantFrame(frames, beforeGrant);
  expect((await page.request.get(`/api/v2/issues/${secret.key}`)).status()).toBe(200);
  await expect(rows).toHaveCount(4);
  await expect(rows.nth(1)).toHaveAttribute("data-issue-row", secret.key);
  await expect(rows.nth(3)).toHaveAttribute("data-issue-row", other.key);
  await expect(rankLink).toHaveAttribute("href", `/issues/${secret.key}`);
  await table.getByRole("link", { name: `${secret.key} Private acquisition` }).click();
  await expect(page).toHaveURL(new RegExp(`/issues/${secret.key}(?:/|$)`));
  await page.goto(`/issues/${secret.key}/conversation`);
  const turns = page.getByRole("list", { name: "Conversation turns" });
  const firstComment = "Review opened for the listed reader.";
  await createComment(secret.key, { body: firstComment });
  await expect(turns.getByText(firstComment, { exact: true })).toBeVisible();
  const comment = "The access review is complete.";
  await createComment(secret.key, { body: comment });
  await expect(turns.getByText(comment, { exact: true })).toBeVisible();
});

// SLOW(>=2s): signed grants, a two-tab account switch, and fresh Project chooser reads.
test("the Project filter reopens with the current reader's complete project choices", async ({
  page,
  context,
}) => {
  const { first, last, secret } = await seedLists();
  await createProject({ key: "EMPTY", name: "Empty project" });
  await signInVaultReader(page, secret.key);
  await enableIssuesAcross(page);
  const frames = watchListFrames(page);
  const withVault = ["EMPTY · Empty project", "OPEN · Public work", "VAULT · Private work"];
  const withoutVault = withVault.slice(0, 2);
  const title = page.getByRole("heading", { name: "Issues", level: 1, exact: true });
  const table = page.getByRole("table", { name: "Issues across projects" });
  const rows = table.locator("[data-issue-row]");

  async function expectChoices(want: string[]) {
    const panel = await openFilterPanel(page);
    const trigger = panel.getByRole("button", { name: "Project", exact: true });
    await trigger.click();
    const options = listOf(trigger).getByRole("option");
    await expect(options).toHaveCount(want.length);
    for (const [index, name] of want.entries()) {
      await expect(options.nth(index)).toHaveAccessibleName(name);
    }
    await title.click();
    await expect(panel).toHaveCount(0);
  }

  function projectResponse() {
    return page.waitForResponse((response) =>
      response.request().method() === "GET" &&
      new URL(response.url()).pathname === "/api/v1/projects"
    );
  }

  async function expectProjectAnswer(read: Promise<Response>, want: string[]) {
    const response = await read;
    expect(response.status()).toBe(200);
    const projects: { key: string; name: string }[] = await response.json();
    expect(projects.map(({ key, name }) => `${key} · ${name}`).sort()).toEqual(want);
  }

  await page.goto("/issues?project=OPEN");
  await expect(rows).toHaveCount(2);
  await expect(rows.nth(0)).toHaveAttribute("data-issue-row", first.key);
  await expect(rows.nth(1)).toHaveAttribute("data-issue-row", last.key);
  await expect.poll(() => frames.some((frame) => frame.type === "events_start")).toBe(true);
  await expectChoices(withVault);

  for (const [method, want] of [
    ["DELETE", withoutVault],
    ["PUT", withVault],
  ] as const) {
    const read = projectResponse();
    const before = frames.length;
    await changeProjectAccess("VAULT", liveReader, method);
    if (method === "DELETE") await expectVaultAccessRestart(frames, before);
    else await expectVaultGrantFrame(frames, before);
    await expectProjectAnswer(read, want);
    await expectChoices(want);
    await expect(page).toHaveURL(/\/issues\?project=OPEN$/);
  }

  const freshChoices = projectResponse();
  const otherTab = await context.newPage();
  try {
    await signIn(context, "bob");
    await enableIssuesAcross(otherTab);
    await expectProjectAnswer(freshChoices, withoutVault);
    await expectChoices(withoutVault);
    expect(await (await page.request.get("/auth/whoami")).json()).toMatchObject({ login: "bob" });
  } finally {
    await otherTab.close();
  }
});

// SLOW(>=2s): load two signed pages in two tabs and wait for the independent access check.
test("a missed access notice refreshes the mounted list and a list reopened with Back", async ({
  page,
  context,
}, info) => {
  await createProject({ key: "OPEN", name: "Public work" });
  await createProject({ key: "VAULT", name: "Work that will become private" });
  const publicIssue = await createIssue({ project: "OPEN", title: "Public notes" });
  for (let start = 1; start < 99; start += 10) {
    await Promise.all(
      Array.from({ length: Math.min(10, 99 - start) }, (_, index) =>
        createIssue({ project: "OPEN", title: `Public list issue ${start + index}` })
      )
    );
  }
  const lastPublic = await createIssue({ project: "OPEN", title: "Last public list issue" });
  const hiddenIssue = await createIssue({ project: "VAULT", title: "Notes that will become private" });
  await patchIssue(hiddenIssue.key, { rank: { after: lastPublic.key } });
  await signIn(context, liveReader);
  await enableIssuesAcross(page);
  const other = await context.newPage();
  try {
    const frames = watchListFrames(page);
    const otherFrames = watchListFrames(other);
    const traffic = watchApiRequests(page);
    const isList = (request: Request) =>
      request.method() === "GET" && new URL(request.url()).pathname === "/api/v2/issues";
    const isFirstPage = (request: Request) =>
      isList(request) && new URL(request.url()).searchParams.get("offset") === "0";
    const hiddenRow = (tab: Page) =>
      tab.getByRole("row", { name: `${hiddenIssue.key} ${hiddenIssue.title}`, exact: true });
    const total = (tab: Page, count: number) =>
      tab.getByText(`${count} open issues in board order.`, { exact: true });

    async function openSecondPage(tab: Page, received: readonly LiveServerFrame[], name: string) {
      const first = tab.waitForResponse((response) => isFirstPage(response.request()));
      await tab.goto("/issues");
      await expect(tab.getByText("Showing 100 of 101 open issues in board order.")).toBeVisible();
      const start = await first;
      expect(start.status()).toBe(200);
      const firstPage = await start.json();
      expect(firstPage).toMatchObject({ offset: 0, total: 101, next_cursor: expect.any(String) });
      expect(firstPage.items).toHaveLength(100);
      const precedingKey = firstPage.items.at(-1)?.key;
      expect(precedingKey).toBe(lastPublic.key);
      const second = tab.waitForResponse((response) =>
        isList(response.request()) && new URL(response.url()).searchParams.has("cursor")
      );
      await tab.getByRole("button", { name: "Show more", exact: true }).click();
      const answer = await second;
      expect(answer.status()).toBe(200);
      const secondPage = await answer.json();
      expect(secondPage).toMatchObject({ total: 101, items: [{ key: hiddenIssue.key }] });
      const cursor = new URL(answer.url()).searchParams.get("cursor");
      expect(cursor).toBe(firstPage.next_cursor);
      await info.attach(`${name} signed paging position`, {
        body: JSON.stringify({ cursor, precedingKey, nextKey: secondPage.items[0].key }),
        contentType: "application/json",
      });
      await tab.getByTestId("issues-across-scroll").evaluate((element) => {
        element.scrollTop = element.scrollHeight;
      });
      await expect(hiddenRow(tab)).toBeVisible();
      await expect(total(tab, 101)).toBeVisible();
      await expect.poll(() => received.some((frame) => frame.type === "events_start")).toBe(true);
    }

    async function expectCurrentPage(response: Response) {
      expect(response.status()).toBe(200);
      const answer = await response.json();
      expect(answer).toMatchObject({ total: 100, offset: 0, next_cursor: null });
      expect(answer.items).toHaveLength(100);
      expect(answer.items).toContainEqual(expect.objectContaining({ key: publicIssue.key }));
      expect(answer.items).not.toContainEqual(expect.objectContaining({ key: hiddenIssue.key }));
    }

    await Promise.all([
      openSecondPage(page, frames, "mounted"),
      openSecondPage(other, otherFrames, "reopened"),
    ]);
    await expectQueriesSettled(page, traffic, () => expect(hiddenRow(page)).toBeVisible());
    await other.getByRole("navigation", { name: "Navigation" })
      .getByRole("link", { name: /^Inbox/ }).click();
    await expect(other.getByRole("heading", { name: "Inbox", level: 1 })).toBeVisible();

    await page.bringToFront();
    const held = await holdRequests(page, "GET", /\/api\/v2\/issues\?/, isFirstPage);
    const read = page.waitForResponse((response) => isFirstPage(response.request()));
    const roster = page.waitForResponse((response) =>
      response.request().method() === "GET" && new URL(response.url()).pathname === "/api/v1/projects"
    );
    const refreshed = Promise.all([read, roster]);
    void refreshed.catch(() => undefined);
    try {
      const before = frames.length;
      const beforeOther = otherFrames.length;
      // Update the fixture row directly so the access handler cannot announce the change.
      expect(await sql(
        `with hidden as (
          update projects set owner = 'alice', visibility = 'private'
          where key = 'VAULT' returning key
        ) select key from hidden`
      )).toBe("VAULT");
      expect((await page.request.get(`/api/v2/issues/${hiddenIssue.key}`)).status()).toBe(404);
      await Promise.all([
        expectVaultAccessRestart(frames, before),
        expectVaultAccessRestart(otherFrames, beforeOther),
      ]);
      await expect.poll(held.count).toBe(1);
      await expect(hiddenRow(page)).toHaveCount(0);
      await expect(total(page, 101)).toHaveCount(0);
    } finally {
      await held.release();
    }
    const [answer, choices] = await refreshed;
    await expectCurrentPage(answer);
    expect(choices.status()).toBe(200);
    expect(await choices.json()).toEqual([expect.objectContaining({ key: "OPEN" })]);
    await expect(hiddenRow(page)).toHaveCount(0);
    await expect(total(page, 100)).toBeVisible();
    await expect(page.getByRole("button", { name: "Show more", exact: true })).toHaveCount(0);

    const reopened = other.waitForResponse((response) => isFirstPage(response.request()));
    await other.goBack();
    await expectCurrentPage(await reopened);
    await expect(total(other, 100)).toBeVisible();
    await expect(hiddenRow(other)).toHaveCount(0);
  } finally {
    await other.close();
  }
});

for (const [status, code, address, message] of [
  [403, "FORBIDDEN", "/issues", "Could not load open issues."],
  [404, "NOT_FOUND", "/issues?view=triage", "Could not load issues."],
  [503, "DATABASE_UNAVAILABLE", "/issues", "Could not load open issues."],
] as const) {
  // SLOW(>=2s): a real issue edit triggers a browser refresh of a warm list.
  test(`a ${status} from a live reread hides cached rows and offers Retry`, async ({ page }) => {
    const { first, secret, other } = await seedLists();
    await signInVaultReader(page, secret.key);
    await enableIssuesAcross(page);
    const frames = watchListFrames(page);
    const traffic = watchApiRequests(page);
    let refuse = false;
    let refusedRequest: Request | undefined;
    await page.route((url) => url.pathname === "/api/v2/issues", async (route) => {
      if (!refuse || route.request().method() !== "GET") return route.continue();
      refusedRequest ??= route.request();
      await route.fulfill({ status, json: { code, error: "List read refused" } });
    });
    await page.goto(address);
    const table = page.getByRole("table", { name: "Issues across projects" });
    const rows = table.locator("[data-issue-row]");
    const privateRow = rows.and(page.locator(`[data-issue-row="${secret.key}"]`));
    await expectQueriesSettled(page, traffic, async () => {
      await expect(privateRow).toBeVisible();
      await expect.poll(() => frames.some((frame) => frame.type === "events_start")).toBe(true);
    });
    const listResponse = page.waitForResponse((response) => response.request() === refusedRequest);
    const beforeEdit = frames.length;
    refuse = true;
    const title = "Roadmap revised";
    expect((await patchIssue(first.key, { title })).title).toBe(title);
    await expect.poll(() => frames.slice(beforeEdit)).toContainEqual(
      expect.objectContaining({
        type: "event",
        event: expect.objectContaining({
          type: "issue.updated",
          issue_key: first.key,
          payload: expect.objectContaining({ title }),
        }),
      })
    );
    const refused = await listResponse;
    expect(refused.status()).toBe(status);
    expect(await refused.json()).toEqual({ code, error: "List read refused" });
    const error = page.getByRole("alert").filter({ hasText: message });
    await expect(error).toBeVisible();
    await expect(table).toHaveCount(0);
    await expect(page.getByText(/Private acquisition|Confidential audit/)).toHaveCount(0);

    refuse = false;
    await error.getByRole("button", { name: "Retry", exact: true }).click();
    await expect(rows).toHaveCount(4);
    await expect(rows.nth(0)).toHaveAccessibleName(`${first.key} ${title}`);
    await expect(rows.nth(1)).toHaveAttribute("data-issue-row", secret.key);
    await expect(rows.nth(3)).toHaveAttribute("data-issue-row", other.key);
    await expect(error).toHaveCount(0);
  });
}
