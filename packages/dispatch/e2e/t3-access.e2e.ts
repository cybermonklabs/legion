/** @stack real the tester's walk of a project's Access page */
import { createIssue, createProject, putProjectAccessPerson } from "./api";
import { listOf } from "./filters";
import { sql } from "./psql";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

test.setTimeout(240_000);

const shots = process.env.T3_SHOTS ?? "test-results";
const shot = (page: Page, name: string) =>
  page.screenshot({ fullPage: true, path: `${shots}/${name}.png` });
const remove = (page: Page, person: string) =>
  page.getByRole("button", { exact: true, name: `Remove ${person}` });

for (const wide of [true, false]) {
  const size = wide ? { height: 900, width: 1440 } : { height: 844, width: 390 };
  const at = wide ? "wide" : "phone";
  test(`the owner adds and removes a person on the Access page, ${at}`, async ({
    browser,
    page,
  }) => {
    const key = wide ? "ACCW" : "ACCP";
    await page.setViewportSize(size);
    for (const person of ["bea@example.com", "xia@example.com"]) {
      await (await asUser(browser, person)).close();
    }
    await createProject({ key, name: "Brass access" });
    const issue = await createIssue({ project: key, title: "Seen by members alone" });
    await sql(`update projects set visibility = 'private' where key = '${key}'`);
    console.log("owner", await sql(`select owner from projects where key = '${key}'`));

    const bea = await asUser(browser, "bea@example.com", { viewport: size });
    const hers = await bea.newPage();
    await hers.goto(`/issues/${issue.key}`);
    await expect(hers.getByRole("heading", { name: "Seen by members alone" })).toHaveCount(0);

    await page.goto(`/projects/${key}/access`);
    const add = page.getByRole("button", { exact: true, name: "Add people" });
    await add.click();
    await listOf(add).getByRole("option", { exact: true, name: "bea@example.com" }).click();
    await expect(remove(page, "bea@example.com")).toHaveCount(1);
    await page.keyboard.press("Escape");
    await shot(page, `${at}-1-added`);
    await expect
      .poll(() => sql(`select principal from project_access where project_key = '${key}'`))
      .toContain("bea@example.com");

    await hers.goto(`/issues/${issue.key}`);
    await expect(hers.getByRole("heading", { name: "Seen by members alone" })).toBeVisible();
    await shot(hers, `${at}-2-bea-sees`);

    const answered = page.waitForResponse(
      (response) => response.request().method() === "DELETE" && response.url().includes("/access/")
    );
    await remove(page, "bea@example.com").click();
    const answer = await answered;
    console.log("removal", answer.status(), await answer.text());
    expect(answer.status()).toBe(200);
    await expect(remove(page, "bea@example.com")).toHaveCount(0);
    await expect(page.getByRole("alert")).toHaveCount(0);
    await shot(page, `${at}-3-removed`);
    await page.reload();
    await expect(add).toBeVisible();
    await expect(remove(page, "bea@example.com")).toHaveCount(0);

    await hers.goto(`/issues/${issue.key}`);
    await expect(hers.getByText(/not found|cannot find|no issue/i).first()).toBeVisible();
    await expect(hers.getByRole("heading", { name: "Seen by members alone" })).toHaveCount(0);
    await shot(hers, `${at}-4-bea-sees-nothing`);
    await hers.goto(`/projects/${key}/access`);
    await expect(hers.getByText(/not found|cannot find|no project/i).first()).toBeVisible();
    await expect(hers.getByText("Brass access")).toHaveCount(0);

    await putProjectAccessPerson(key, "xia@example.com");
    await page.reload();
    await expect(remove(page, "xia@example.com")).toHaveCount(1);
    await page.route("**/access/persons/**", async (route) => {
      await route.fulfill({
        json: {
          code: "MACHINE_LOGIN_APPROVAL_IN_FLIGHT",
          error: "store: another holder has the person's machine-login approval lock",
        },
        status: 409,
      });
    });
    await remove(page, "xia@example.com").click();
    const alert = page.getByRole("alert").first();
    await expect(alert).toBeVisible();
    console.log("an earlier server's 409 reads:", await alert.innerText());
    await shot(page, `${at}-5-earlier-409`);
    await page.unroute("**/access/persons/**");

    await sql(
      `insert into project_access (project_key, principal_kind, principal, added_by) select key, 'person', owner, '{"kind":"user","id":"alice"}' from projects where key = '${key}'`
    );
    await sql(`update projects set owner = 'bea@example.com' where key = '${key}'`);
    const refusing = page.waitForResponse(
      (response) => response.request().method() === "DELETE" && response.url().includes("/access/")
    );
    await remove(page, "xia@example.com").click();
    const refusal = await refusing;
    console.log("refused removal", refusal.status(), await refusal.text());
    expect(refusal.status()).toBe(403);
    await expect(alert).toBeVisible();
    await expect.poll(() => alert.innerText()).not.toContain("approval lock");
    console.log("a refused removal reads:", await alert.innerText());
    await expect(remove(page, "xia@example.com")).toHaveCount(1);
    await shot(page, `${at}-6-refused`);
    expect(
      await sql(`select principal from project_access where project_key = '${key}'`)
    ).toContain("xia@example.com");
    await bea.close();
  });
}
