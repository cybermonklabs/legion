/** @stack real Each read passes through the browser session, the list route and PostgreSQL. */
import { baseUrl, createIssue, createProject, patchIssue, sessionCookie, userHeaders } from "./api";
import { sql } from "./psql";
import { expect, test } from "./test";

async function seedLists() {
  await createProject({ key: "OPEN", name: "Public work" });
  await createProject({ key: "VAULT", name: "Private work" });
  const first = await createIssue({ project: "OPEN", title: "First public task" });
  const secret = await createIssue({ project: "VAULT", title: "Private acquisition" });
  const last = await createIssue({ project: "OPEN", title: "Second public task" });
  const other = await createIssue({ project: "VAULT", title: "Private accounting" });
  await sql(
    "update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'",
    `insert into people (email, member_kind) values
      ('listed@example.com', 'restricted'), ('unlisted@example.com', 'restricted')`,
    `insert into project_access (project_key, principal_kind, principal, added_by)
      values ('OPEN', 'person', 'listed@example.com', '{"kind":"user","id":"alice"}')`
  );
  return { first, last, secret, other };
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
test("an old list answer cannot cross a delayed change of login", async ({ page, context }) => {
  const { first, secret } = await seedLists();
  await page.goto("/settings");
  await page.getByRole("checkbox", { name: "Issues across projects", exact: true }).check();
  await page.goto("/issues");
  const privateRow = page.getByRole("row", { name: `${secret.key} Private acquisition` });
  await expect(privateRow).toBeVisible();
  const old = Promise.withResolvers<void>();
  const deliver = Promise.withResolvers<void>();
  const delivered = Promise.withResolvers<void>();
  const identify = Promise.withResolvers<void>();
  const identifying = Promise.withResolvers<void>();
  await page.route("**/api/v2/issues?*", async (route) => {
    const response = await route.fetch();
    expect(response.status()).toBe(200);
    expect(await response.text()).toContain(secret.key);
    old.resolve();
    await deliver.promise;
    await route.fulfill({ response });
    delivered.resolve();
  }, { times: 1 });
  await patchIssue(first.key, { title: "Changed public task" });
  await old.promise;
  await page.route("**/auth/whoami", async (route) => {
    identifying.resolve();
    await identify.promise;
    await route.continue();
  });
  const second = await context.newPage();
  try {
    await context.addCookies([await sessionCookie("bob")]);
    await second.goto("/settings");
    await second.getByRole("checkbox", { name: "Issues across projects", exact: true }).check();
    await identifying.promise;
    await expect(page.getByRole("table", { name: "Issues across projects" })).toHaveCount(0);
    await expect(privateRow).toHaveCount(0);
    identify.resolve();
    await expect(page.getByText("2 open issues in board order.", { exact: true })).toBeVisible();
    await expect(page.getByRole("row", { name: `${first.key} Changed public task` })).toBeVisible();
    deliver.resolve();
    await delivered.promise;
    await expect(page.getByRole("table", { name: "Issues across projects" })).toHaveAttribute("aria-rowcount", "3");
    await expect(page.getByText(/VAULT-|Private acquisition|Private accounting/)).toHaveCount(0);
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
  const next = `&cursor=${encodeURIComponent(start.next_cursor)}`;
  expect((await read(next)).items[0].key).toBe(secret.key);
  const removed = await fetch(
    `${baseUrl}/api/v2/projects/VAULT/access/persons/${encodeURIComponent(email)}`,
    {
      headers: { ...(await userHeaders("alice")), "Idempotency-Key": crypto.randomUUID() },
      method: "DELETE",
    }
  );
  expect(removed.status, await removed.text()).toBe(200);
  const identity = await fetch(`${baseUrl}/auth/whoami`, { headers });
  expect(await identity.json()).toMatchObject({ login: email });
  const after = await read(next);
  expect(after.total).toBe(2);
  expect(after.items.map(({ key }: { key: string }) => key)).toEqual([last.key]);
  expect(after.next_cursor).toBeNull();
  expect((await read("&offset=1")).items[0].key).toBe(last.key);
  expect((await fetch(`${baseUrl}/api/v2/issues/${secret.key}`, { headers })).status).toBe(404);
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
  await page.goto("/settings");
  await page.getByRole("checkbox", { name: "Issues across projects", exact: true }).check();
  await page.goto(`/issues?parent=${root.key}&subtree=1&group=project&sort=created`);
  await expect(page.getByRole("row", { name: `${visible.key} Direct` })).toBeVisible();
  await expect(page.getByText(/Private bridge|Detached/)).toHaveCount(0);
});
