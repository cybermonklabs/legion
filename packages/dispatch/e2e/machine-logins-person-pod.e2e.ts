/** @stack real the machine logins it reads are written into the fake broker and the page is
 *  asserted against what the server relays back */
import type { FakeLauncherCredential } from "./fake-broker";
import { setLauncherCredentials } from "./fake-broker-helpers";
import { expect, type Locator, type Page, test } from "./test";
import { withAlice } from "./users";

const alicePodService = "person-alice";

const alicePod: FakeLauncherCredential = {
  approved_by: "",
  credential_id: "6f1c2d3e-4a5b-4c6d-8e7f-90a1b2c3d4e5",
  dispatch_scopes: null,
  expired: false,
  expires_at: "2026-11-18T13:00:00Z",
  host: "people/alice",
  issued_at: "2026-11-18T12:00:00Z",
  listedFor: "alice",
  person: "alice",
  reason: "",
  service: alicePodService,
  subject: "system:serviceaccount:people:alice",
};

const daemon: FakeLauncherCredential = {
  approved_by: "",
  credential_id: "cred-daemon",
  dispatch_scopes: null,
  expired: false,
  expires_at: "2026-11-18T13:00:00Z",
  host: "legion-system/legion-daemon",
  issued_at: "2026-11-18T12:00:00Z",
  listedFor: "alice",
  person: null,
  reason: "",
  service: "legion-daemon",
  subject: "system:serviceaccount:legion-system:legion-daemon",
};

async function revokeQuestion(page: Page, row: Locator): Promise<string> {
  const asked = Promise.withResolvers<string>();
  page.once("dialog", (dialog) => {
    asked.resolve(dialog.message());
    void dialog.dismiss();
  });
  await row.getByRole("button", { name: "Revoke" }).click();
  return asked.promise;
}

test("the machine logins section shows a person's pod login as that person's own, beside a service's login", async ({
  browser,
}) => {
  await withAlice(browser, async (page) => {
    await setLauncherCredentials([alicePod, daemon]);

    await page.goto("/credentials/machine");
    const section = page.getByRole("region", { name: "Machine logins" });
    const podRow = section.getByRole("row").filter({ hasText: alicePod.credential_id });
    const daemonRow = section.getByRole("row").filter({ hasText: daemon.credential_id });
    await expect(podRow).toHaveCount(1);
    await expect(daemonRow).toHaveCount(1);

    await expect(podRow.getByRole("cell").nth(0)).toHaveText("people/alice (your pod)");
    await expect(podRow.getByRole("cell").nth(2)).toHaveText(
      "No one: your pod's token login, as system:serviceaccount:people:alice"
    );
    await expect(podRow).not.toContainText(alicePodService);
    await expect(section).toContainText(
      "Only you may revoke the logins of your machines and your pods, and your Dispatch sign-ins. Anyone signed in may revoke a service's login."
    );
    const podQuestion = await revokeQuestion(page, podRow);
    expect(podQuestion).toBe(
      "Revoke the machine login for people/alice (your pod)? Every session it started ends at once. The pod logs in again with its token, under a new login, while the broker still lets it act for you, and that new login is yours."
    );
    expect(podQuestion).not.toContain(alicePodService);

    await expect(daemonRow.getByRole("cell").nth(0)).toHaveText(
      "legion-daemon on legion-system/legion-daemon"
    );
    await expect(daemonRow.getByRole("cell").nth(2)).toHaveText(
      "No one: system:serviceaccount:legion-system:legion-daemon"
    );
    const daemonQuestion = await revokeQuestion(page, daemonRow);
    expect(daemonQuestion).toContain("its worker pods included");
    expect(daemonQuestion).toContain("BROKER_SERVICE_LOGINS");

    await expect(podRow).toHaveCount(1);
    await expect(daemonRow).toHaveCount(1);

    page.once("dialog", (dialog) => void dialog.accept());
    await podRow.getByRole("button", { name: "Revoke" }).click();
    await expect(podRow).toHaveCount(0);
    await expect(daemonRow).toHaveCount(1);

    await page.reload();
    await expect(daemonRow).toHaveCount(1);
    await expect(podRow).toHaveCount(0);
  });
});
