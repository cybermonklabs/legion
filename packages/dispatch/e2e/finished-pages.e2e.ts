/** @stack real the server pages Done from its own rows, withholds a hidden project's issues and
 *  references, and refuses the next page after the owner removes the reader's grant */
import { createIssue, createProject, patchIssue } from "./api";
import { listTrigger, pickFromList } from "./filters";
import { putPlan } from "./issue-page-m";
import { isLiveSocketUrl } from "./live-socket-watch";
import { sql } from "./psql";
import { expect, type Page, type Response, test } from "./test";
import { asUser } from "./users";

const READER = "finished-pages-reader@example.com";
const SHARED = "Shared finished work";
const PAGE_ROWS = 25;
const CLOSED = 2 * PAGE_ROWS + 1;

const doneRead = (project: string, offset: number) => (response: Response) => {
  const url = new URL(response.url());
  return (
    url.pathname === "/api/v2/issues" &&
    url.searchParams.getAll("project").includes(project) &&
    url.searchParams.getAll("include").includes("plan_facts") &&
    url.searchParams.get("limit") === String(PAGE_ROWS) &&
    url.searchParams.get("offset") === String(offset)
  );
};

const keysIn = (text: string, project: string) =>
  [...text.matchAll(new RegExp(`\\b${project}-\\d+\\b`, "g"))].map(([key]) => key);

async function listedKeys(response: Response): Promise<string[]> {
  const { items } = (await response.json()) as { items: { key: string }[] };
  return items.map(({ key }) => key);
}

async function drawnKeys(page: Page): Promise<(string | null)[]> {
  return page
    .getByRole("table", { name: "Done issues table" })
    .locator("tr[data-issue-row]")
    .evaluateAll((rows) => rows.map((row) => row.getAttribute("data-issue-row")));
}

function expectNone(what: string, found: readonly string[]): void {
  expect(`${what}: ${found.join(", ") || "none"}`).toBe(`${what}: none`);
}

async function hrefsOf(page: Page): Promise<string[]> {
  return page
    .locator("a[href]")
    .evaluateAll((links) => links.map((link) => link.getAttribute("href") ?? ""));
}

// SLOW(>=2s): 52 issues written and closed, three pages of Done read, and a grant removed.
test("Finished pages hold only the shared project's records, and a grant removed before the next page leaves nothing of them", async ({
  browser,
}) => {
  await createProject({ key: "SHARED", name: SHARED });
  await createProject({ key: "SEALED", name: "Sealed finished work" });
  const sealed = await createIssue({ project: "SEALED", title: "A sealed finished issue" });
  await patchIssue(sealed.key, { status: "done" });
  const shared: { key: string; title: string }[] = [];
  for (let batch = 0; batch < CLOSED; batch += 10) {
    shared.push(
      ...(await Promise.all(
        Array.from({ length: Math.min(10, CLOSED - batch) }, (_, offset) =>
          createIssue({
            ...(batch + offset === 13 ? { parent: sealed.key } : {}),
            project: "SHARED",
            title: `Shared finished row ${batch + offset + 1}`,
          })
        )
      ))
    );
  }
  const referring = shared[13];
  if (referring === undefined) throw new Error("the shared project has no row 14");
  await putPlan(referring.key, [{ id: "carry", needs: [], steps: ["implementer", "tester"] }]);
  for (let batch = 0; batch < CLOSED; batch += 10) {
    await Promise.all(
      shared.slice(batch, batch + 10).map(({ key }) => patchIssue(key, { status: "done" }))
    );
  }
  await sql(
    `update issues set closed_at = now() - interval '2 days'
       + split_part(key, '-', 2)::int * interval '1 minute' where key like 'SHARED-%'`,
    `update workflow_nodes set attributes = jsonb_set(
       attributes, '{tasks,0,child_issue}', to_jsonb('${sealed.key}'::text)
     ) where kind = 'plan' and attributes->'tasks'->0->>'id' = 'carry'`,
    "update projects set owner = 'alice', visibility = 'private' where key in ('SHARED', 'SEALED')",
    `insert into project_access (project_key, principal_kind, principal, added_by)
     values ('SHARED', 'person', '${READER}', '{"kind":"user","id":"alice"}'),
            ('SEALED', 'person', 'sealed-reader@example.com', '{"kind":"user","id":"alice"}')`
  );
  const newestFirst = shared
    .map(({ key }) => key)
    .sort((a, b) => Number(b.split("-")[1]) - Number(a.split("-")[1]));
  const pages = [0, 1, 2].map((index) =>
    newestFirst.slice(index * PAGE_ROWS, (index + 1) * PAGE_ROWS)
  );
  const titles = shared.map(({ title }) => title);
  const sealedIn = (text: string) => [
    ...keysIn(text, "SEALED"),
    ...(text.includes(sealed.title) ? [sealed.title] : []),
  ];
  const sharedIn = (text: string) => [
    ...keysIn(text, "SHARED"),
    ...titles.filter((title) => text.includes(title)),
  ];

  const owner = await asUser(browser, "alice");
  const reader = await asUser(browser, READER, { viewport: { height: 2600, width: 1440 } });
  try {
    for (const [version, path] of [
      ["v1", "/api/v1/projects/SEALED/plans"],
      ["v2", "/api/v2/projects/SEALED/plans"],
      [
        "v2 list",
        `/api/v2/issues?project=SEALED&status=done&include=plan_facts&sort=-closed_at&limit=${PAGE_ROWS}&offset=0`,
      ],
    ] as const) {
      const hidden = await reader.request.get(path);
      expectNone(
        `the sealed project's records in the reader's ${version} Finished read of it`,
        sealedIn(await hidden.text())
      );
    }
    const page = await reader.newPage();
    let quiet = false;
    await page.routeWebSocket(isLiveSocketUrl, (route) => {
      const server = route.connectToServer();
      server.onMessage((message) => {
        if (!quiet) route.send(message);
      });
      server.onClose((code, reason) =>
        quiet ? undefined : route.close({ ...(code === undefined ? {} : { code }), reason })
      );
    });
    const table = page.getByRole("table", { name: "Done issues table" });
    const pager = page.getByRole("button", { exact: true, name: "Next ›" });

    await page.goto("/projects/SHARED/finished");
    await expect(page).toHaveURL("/projects/SHARED/issues?view=done");
    await expect(page.getByRole("tab", { name: `Done ${CLOSED}` })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    const firstRead = page.waitForResponse(doneRead("SHARED", 0));
    await pickFromList(listTrigger(page, "Rows per page"), `${PAGE_ROWS} per page`);
    const first = await firstRead;
    await expect(page.getByText("Page 1 of 3", { exact: true })).toBeVisible();
    expect(await listedKeys(first), "the first page is Dispatch's newest closes").toEqual(pages[0]);
    await expect.poll(() => drawnKeys(page)).toEqual(pages[0]);

    const secondRead = page.waitForResponse(doneRead("SHARED", PAGE_ROWS));
    await pager.click();
    const second = await secondRead;
    await expect(page.getByText("Page 2 of 3", { exact: true })).toBeVisible();
    expect(await listedKeys(second), "the second page is Dispatch's next closes").toEqual(pages[1]);
    await expect.poll(() => drawnKeys(page)).toEqual(pages[1]);

    const row = table.locator(`tr[data-issue-row="${referring.key}"]`);
    await expect(
      row.getByRole("link", { name: `${referring.key} ${referring.title}` })
    ).toBeVisible();
    await row.getByRole("button", { name: `The plan of ${referring.key}` }).click();
    const plan = page.getByRole("dialog", { name: `The plan of ${referring.key}` });
    await expect(plan).toContainText("carry: implementer, tester");
    expectNone(
      "the sealed issue in the plan of the referring row",
      sealedIn(await plan.innerText())
    );
    await page.keyboard.press("Escape");
    await expect(plan).toHaveCount(0);

    for (const [name, read] of [
      ["first", first],
      ["second", second],
    ] as const) {
      expectNone(
        `the sealed issue in the ${name} Finished page's answer`,
        sealedIn(await read.text())
      );
    }
    expectNone(
      "links to the sealed issue on the Finished page",
      (await hrefsOf(page)).filter((href) => href.includes(sealed.key))
    );
    expectNone(
      "the sealed issue in the Finished page's text",
      sealedIn(await page.locator("body").innerText())
    );

    const ownersAnswer = await owner.request.get(second.url());
    expect(ownersAnswer.status()).toBe(200);
    expect(keysIn(await ownersAnswer.text(), "SEALED"), "the owner reads the references").toContain(
      sealed.key
    );
    for (const version of ["v1", "v2"]) {
      const records = await reader.request.get(`/api/${version}/projects/SHARED/plans`);
      expect(records.status()).toBe(200);
      const text = await records.text();
      expect(text).toContain(referring.key);
      expectNone(
        `the sealed issue in the reader's ${version} Finished read of the shared project`,
        sealedIn(text)
      );
    }

    const projectLists: Response[] = [];
    quiet = true;
    const origin = new URL(page.url()).origin;
    const removed = await owner.request.delete(
      `/api/v2/projects/SHARED/access/persons/${encodeURIComponent(READER)}`,
      { headers: { Origin: origin } }
    );
    expect(removed.status(), await removed.text()).toBe(200);
    page.on("response", (response) => {
      const path = new URL(response.url()).pathname;
      if (path === "/api/v1/projects" && response.request().method() === "GET") {
        projectLists.push(response);
      }
    });
    const thirdRead = page.waitForResponse(doneRead("SHARED", 2 * PAGE_ROWS));
    await pager.click();
    expectNone(
      "the shared project's records in the next page's answer after the grant went",
      sharedIn(await (await thirdRead).text())
    );

    const rows = table.locator("tr[data-issue-row]");
    await expect
      .poll(async () => `Finished rows in the denied view: ${await rows.count()}`)
      .toBe("Finished rows in the denied view: 0");
    await expect(page.getByRole("heading", { name: "Page not found" })).toBeVisible();
    await expect
      .poll(
        async () =>
          `the shared project's name in the denied view: ${await page.getByText(SHARED).count()}`
      )
      .toBe("the shared project's name in the denied view: 0");
    await expect(page).toHaveTitle("Not found · Dispatch");
    expectNone(
      "the shared project's records in the denied view's text",
      sharedIn(await page.locator("body").innerText())
    );
    expectNone(
      "links to the shared project in the denied view",
      (await hrefsOf(page)).filter((href) => href.includes("SHARED"))
    );

    await expect
      .poll(() => projectLists.length, { message: "the page read the projects again" })
      .toBeGreaterThan(0);
    const listed = (await projectLists.at(-1)?.text()) ?? "";
    expectNone(
      "the shared project in the projects answer after the grant went",
      listed.includes(SHARED) ? [SHARED] : []
    );
    for (const path of [
      "/api/v1/projects/SHARED/plans",
      "/api/v2/projects/SHARED/plans",
      "/api/v2/projects/SHARED/issues",
    ]) {
      const refused = await reader.request.get(path);
      expect(refused.status(), `${path} after the grant went`).toBe(404);
      expectNone(
        `the shared project's records in ${path} after the grant went`,
        sharedIn(await refused.text())
      );
    }
  } finally {
    await Promise.all([owner.close(), reader.close()]);
  }
});
