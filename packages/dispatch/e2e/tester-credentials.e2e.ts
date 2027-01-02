/** @stack real The fake broker holds the sign-ins and machine logins; the case holds or stops the list's later reads. */
import type { Page } from "@playwright/test";

import type { FakeGrant, FakeLauncherCredential, FakeSignIn } from "./fake-broker";
import { setCredentialGrants, setLauncherCredentials, setSignIns } from "./fake-broker-helpers";
import { afterPress } from "./held-press";
import { expect, test } from "./test";
import { withAlice } from "./users";

const signIn = (n: number): FakeSignIn => ({
  approve: n === 1,
  created_at: `2026-10-2${n}T09:00:00Z`,
  last_used_at: `2026-11-0${n}T18:30:00Z`,
  machine: `box-${n}@example-project.iam.gserviceaccount.com`,
  person: "alice",
  signin_id: `${n}${n}${n}${n}${n}${n}${n}${n}-1111-4111-8111-111111111111`,
  thumbprint: `${n}aaabbbbccccddddeeeeffffgggghhhhiiiijjjjkkk`,
});
const login = (n: number): FakeLauncherCredential => ({
  approved_by: "alice",
  credential_id: `${n}${n}${n}${n}${n}${n}${n}${n}-2222-4222-8222-222222222222`,
  dispatch_scopes: null,
  expired: false,
  expires_at: "2026-11-18T13:00:00Z",
  host: `box-${n}.example.com`,
  issued_at: "2026-11-18T12:00:00Z",
  listedFor: "alice",
  person: "alice",
  reason: "",
  service: null,
  subject: null,
});

const grant = (n: number): FakeGrant => ({
  approver: "alice",
  created_at: "2026-10-03T12:07:00Z",
  decided_by: "alice",
  enrollment: { kind: "pod", operator: "", runtime_id: `pod-${n}`, slot: null },
  expires_at: "2026-10-03T12:22:00Z",
  grant_id: `${n}${n}${n}${n}${n}${n}${n}${n}-3333-4333-8333-333333333333`,
  granted: "approval",
  listedFor: "alice",
  names: [`SECRET_${n}`],
  record_id: String(n).repeat(64),
});

const LISTS = [
  { at: "/settings", name: "Live grants", noun: "grants", path: "credential-grants", row: (n: number) => `SECRET_${n}`, seed: (ns: number[]) => setCredentialGrants(ns.map(grant)) },
  { at: "/settings", name: "Sign-ins", noun: "sign-ins", path: "me/signins", row: (n: number) => signIn(n).machine, seed: (ns: number[]) => setSignIns(ns.map(signIn)) },
  { at: "/credentials/machine", name: "Machine logins", noun: "machine logins", path: "machine-logins", row: (n: number) => login(n).credential_id, seed: (ns: number[]) => setLauncherCredentials(ns.map(login)) },
] as const;

const focusOf = (page: Page) =>
  page.evaluate(() => {
    const node = document.activeElement;
    if (node === null || node === document.body) return "BODY";
    const row = node.closest("tr");
    return `${node.tagName} ${node.getAttribute("aria-label") ?? node.id ?? ""} ${node.textContent?.trim().slice(0, 40)}${row === null ? "" : ` IN ROW ${row.textContent?.slice(0, 40)}`}`;
  });

for (const list of LISTS) {
  for (const { by, later, rows } of [
    { by: "Enter", later: "is answered", rows: [1, 2, 3] },
    { by: "a click", later: "is answered", rows: [1, 2, 3] },
    { by: "Enter", later: "is answered", rows: [1] },
    { by: "Enter", later: "gets no answer", rows: [1, 2, 3] },
    { by: "Enter", later: "is refused", rows: [1, 2, 3] },
    { by: "Enter", later: "is answered with null", rows: [1, 2, 3] },
  ] as const) {
    // SLOW(>=2s): a revoke is held, and a read that gets no answer is tried again before it counts as failed.
    test(`own ${list.name}: Revoke by ${by} with ${rows.length} listed, and the read after it ${later}`, async ({ browser }) => {
      test.setTimeout(120_000);
      await withAlice(browser, async (page) => {
        await list.seed([...rows]);
        const sent: string[] = [];
        let after = false;
        let open: () => void = () => {};
        const gate = new Promise<void>((resolve) => { open = resolve; });
        await page.route((url) => new RegExp(`^/api/v\\d+/${list.path}(?:/|$)`, "u").test(url.pathname), async (route) => {
          const method = route.request().method();
          if (method !== "GET") {
            sent.push(`${method} ${new URL(route.request().url()).pathname}`);
            await gate;
            after = true;
            if (list.name === "Live grants") {
              const gone = rows.length === 1 ? 1 : 2;
              await list.seed(rows.filter((n) => n !== gone));
              return route.fulfill({ json: { state: "revoked" }, status: 200 });
            }
            return route.fallback();
          }
          if (!after || later === "is answered") return route.fallback();
          if (later === "is answered with null") return route.fulfill({ json: null, status: 200 });
          return later === "is refused"
            ? route.fulfill({ json: { code: "FORBIDDEN", error: "These are not yours to read." }, status: 403 })
            : route.fulfill({ json: { code: "UNAVAILABLE", error: "Dispatch is starting" }, status: 503 });
        });
        page.on("dialog", (dialog) => void dialog.accept());
        await page.goto(list.at);
        const region = page.getByRole("region", { exact: true, name: list.name });
        await expect(region.getByRole("row")).toHaveCount(rows.length + 1);
        const target = region.getByRole("row").filter({ hasText: list.row(rows.length === 1 ? 1 : 2) });
        const revoke = target.getByRole("button", { name: /Revok/u });
        if (by === "Enter") {
          await revoke.focus();
          await page.keyboard.press("Enter");
        } else await revoke.click();
        await expect.poll(() => sent.length, { message: "STEP Revoke is sent" }).toBe(1);
        await afterPress(page);
        console.log("WHILE IT IS OUT", await focusOf(page), "DISABLED", await revoke.getAttribute("disabled"), await revoke.getAttribute("aria-disabled"));
        expect.soft(await focusOf(page), "STEP the focus stays while Revoke is out").toMatch(/^BUTTON /u);
        await page.waitForTimeout(1_200);
        if (by === "Enter") await page.keyboard.press("Enter");
        else await revoke.click({ force: true });
        await page.waitForTimeout(300);
        expect(sent, "STEP a second press sends nothing").toHaveLength(1);
        open();
        if (later === "is answered") {
          await expect(target, "STEP the revoked row goes").toHaveCount(0);
        } else if (later !== "is refused") {
          await expect(region.getByRole("alert").filter({ hasText: `Could not refresh the ${list.noun}. Showing what was last loaded.` }), "STEP the line says that the list may be old").toBeVisible({ timeout: 30_000 });
          await expect(region.getByRole("row"), "STEP the list stays").toHaveCount(rows.length + 1);
        } else {
          await expect(region.getByText(`Couldn't load ${list.noun}.`), "STEP the error takes the list's place").toBeVisible({ timeout: 30_000 });
          await expect(region.getByRole("row"), "STEP the refused list is gone").toHaveCount(0);
        }
        await afterPress(page);
        await page.waitForTimeout(800);
        console.log("AFTER", await focusOf(page), "SAYS", JSON.stringify(await region.getByRole("alert").allInnerTexts()));
        expect(await focusOf(page), "STEP the focus is not on the page body").not.toBe("BODY");
        expect(sent, "STEP Revoke was sent once").toHaveLength(1);
        if (later === "is answered") return;
        after = false;
        await region.getByRole("button", { exact: true, name: "Retry" }).focus();
        await page.keyboard.press("Enter");
        await expect(target, "STEP Retry brings the list without the revoked row").toHaveCount(0);
        await expect(region.getByRole("row"), "STEP Retry brings the other rows").toHaveCount(rows.length);
        await expect(region.getByRole("alert"), "STEP the line goes with Retry").toHaveCount(0);
        await afterPress(page);
        await page.waitForTimeout(800);
        console.log("AFTER RETRY", await focusOf(page));
        expect(await focusOf(page), "STEP after Retry the focus is not on the page body").not.toBe("BODY");
      });
    });
  }
}

// SLOW(>=2s): the app counts a list as fresh for 30 seconds, and the reader comes back after that.
test("own Live grants: a loaded list that the reader comes back to, whose read is then answered with null", async ({ browser }) => {
  test.setTimeout(120_000);
  await withAlice(browser, async (page) => {
    await setCredentialGrants([1, 2, 3].map(grant));
    let after = false;
    let reads = 0;
    await page.route((url) => /^\/api\/v[12]\/credential-grants$/u.test(url.pathname), (route) => {
      if (!after) return route.fallback();
      reads += 1;
      return route.fulfill({ json: null, status: 200 });
    });
    await page.goto("/settings");
    const region = page.getByRole("region", { exact: true, name: "Live grants" });
    await expect(region.getByRole("row")).toHaveCount(4);
    after = true;
    await page.getByRole("link", { name: /^Inbox/u }).first().click();
    await expect(region).toHaveCount(0);
    await page.waitForTimeout(31_000);
    await page.goBack();
    await expect.poll(() => reads, { message: "STEP the list is read again", timeout: 30_000 }).toBeGreaterThan(0);
    await expect(region.getByRole("alert").filter({ hasText: "Could not refresh the grants. Showing what was last loaded." }), "STEP the line says that the grants may be old").toBeVisible({ timeout: 30_000 });
    await expect(region.getByRole("row"), "STEP the rows stay").toHaveCount(4);
    await expect(region.getByText("No live grants."), "STEP the page does not say that there are none").toHaveCount(0);
    after = false;
    await region.getByRole("button", { exact: true, name: "Retry" }).click();
    await expect(region.getByRole("alert"), "STEP the line goes with Retry").toHaveCount(0);
    await expect(region.getByRole("row")).toHaveCount(4);
  });
});
