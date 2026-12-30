// @ts-nocheck
import { createIssue, createProject, createProjectDocument, putProjectAccessPerson } from "./api";
import { withIssuePage } from "./issue-page-option";
import { expect, test } from "./test";
import { asUser } from "./users";

const OWNER = "ada@example.com";
test.use({ signedIn: false });
const going = (...missing: string[]) => ({
  closing: { clicked_at: "2026-12-30T10:00:00Z", missing },
  visibility: "private",
});
const running = (agents: object[], more = 0, unread = false) => ({ running: { agents, more, unread } });
const two = [
  { machine: "sorter-box-2.example-region1-a", session: "ses-1", title: "Compare sorters with the numbers of last week" },
  { machine: "build-2", session: "ses-2", title: "Fix import" },
];
const ten = Array.from({ length: 10 }, (_, at) => ({ machine: `build-${at}`, session: `ses-${at}`, title: `Sort numbers ${at}` }));
for (const [name, viewport, colorScheme] of [
  ["1440", { height: 900, width: 1440 }, "light"],
  ["390", { height: 844, width: 390 }, "light"],
  ["1440-dark", { height: 900, width: 1440 }, "dark"],
  ["390-dark", { height: 844, width: 390 }, "dark"],
] as const) {
  test(`shots at ${name}`, async ({ browser }, testInfo) => {
    test.setTimeout(240_000);
    await (await asUser(browser, "grace@example.com")).close();
    const context = await asUser(browser, OWNER, { colorScheme, deviceScaleFactor: 2, hasTouch: viewport.width === 390, viewport });
    await createProject({ key: "ACME", name: "Acme" }, { login: OWNER });
    await putProjectAccessPerson("ACME", "grace@example.com", { login: OWNER });
    const issue = await createIssue({ project: "ACME", title: "Fix the sorter" });
    const { artifact } = await createProjectDocument("ACME", { content: "# Sorter notes\n", name: "Sorter notes" });
    const page = await context.newPage();
    let state: object = {};
    let refusal: { code: string; error: string; status: number } | undefined;
    await page.route("**/api/v2/projects/ACME/access", async (route) => {
      if (route.request().method() === "PUT" && refusal !== undefined) {
        const { status, ...body } = refusal;
        return route.fulfill({ json: body, status });
      }
      const stored = await route.fetch({ method: "GET" });
      return route.fulfill({ json: { ...(await stored.json()), ...state }, response: stored });
    });
    const shot = (what: string) => page.screenshot({ path: testInfo.outputPath(`${name}-${what}.png`) });
    const toggle = page.getByRole("switch");
    const at = async (what: string, next: object, path = "/projects/ACME/access") => {
      state = next;
      await page.goto(path);
      await expect(path.endsWith("access") ? toggle : page.locator("h1, h2").first()).toBeVisible();
      await page.waitForLoadState("networkidle");
      await shot(what);
    };
    await at("1-public", {});
    await at("2-going", going());
    await at("3-waiting", { ...going("session-databases"), ...running(two, 3) });
    await at("3-waiting-three", { ...going("session-databases", "Envoy", "Dispatch's own check"), ...running(ten, 3) });
    await at("3-agents-unread", { ...going("Envoy"), ...running([], 0, true) });
    await at("4-private", { visibility: "private" });
    await toggle.click();
    await expect(page.getByRole("dialog")).toBeVisible();
    await shot("5-ask");
    await page.keyboard.press("Escape");
    for (const [what, code, status] of [
      ["owner", "PROJECT_OWNER_REQUIRED", 403],
      ["off", "PRIVATE_SWITCH_UNAVAILABLE", 409],
      ["channel", "PRIVATE_SWITCH_SLACK_CHANNEL", 409],
    ] as const) {
      state = {};
      refusal = { code, error: "Slack channel C0123456789 belongs to another private project", status };
      await page.goto("/projects/ACME/access");
      await toggle.click();
      await expect(page.getByRole("alert")).toBeVisible();
      await shot(`6-refused-${what}`);
    }
    refusal = undefined;
    const issuePath = `/issues/${issue.key}`;
    const header = page.getByTestId("issue-identity");
    for (const [what, next, word] of [
      ["going", going(), "Going private"],
      ["private", { visibility: "private" }, "Private"],
    ] as const) {
      await at(`7-issue-${what}`, next, issuePath);
      await expect(header.getByText(word, { exact: true })).toBeVisible();
      await shot(`7-issue-${what}`);
    }
    await at("7-document-private", { visibility: "private" }, `/projects/ACME/documents/${artifact.slug}`);
    await expect(page.getByText("Private", { exact: true })).toBeVisible();
    await shot("7-document-private");
    await at("7-issues-tab", going("Envoy"), "/projects/ACME/issues");
    await expect(page.getByText("Going private", { exact: true })).toBeVisible();
    await shot("7-issues-tab");
    if (viewport.width === 390) {
      await createProject({ key: "LONGPROJEC", name: "A long key" }, { login: OWNER });
      const long = await createIssue({ project: "LONGPROJEC", title: "Fix the sorter" });
      await page.route("**/api/v2/projects/LONGPROJEC/access", async (route) => {
        const stored = await route.fetch();
        await route.fulfill({ json: { ...(await stored.json()), ...going() }, response: stored });
      });
      for (const width of [320, 360, 390]) {
        await page.setViewportSize({ height: 844, width });
        await page.goto(`/issues/${long.key}`);
        await expect(header.getByText("Going private", { exact: true })).toBeVisible();
        await header.locator("code").evaluate((code) => {
          code.textContent = "LONGPROJEC-12345";
        });
        await page.screenshot({ path: testInfo.outputPath(`${name.replace("390", String(width))}-8-long-key.png`) });
        const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
        console.log(`long key at ${width}, ${colorScheme}: ${over} px over`);
      }
      await page.setViewportSize(viewport);
    }
    await withIssuePage(context, OWNER);
    state = going();
    await page.goto(issuePath);
    await expect(page.locator("[data-identity-block]").getByText("Going private", { exact: true })).toBeVisible();
    await page.waitForLoadState("networkidle");
    await shot("7-new-issue-going");
    await context.close();
  });
}
