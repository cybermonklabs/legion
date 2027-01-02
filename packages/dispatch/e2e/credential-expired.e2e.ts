/** @stack real a Dismiss is a write the server relays to the broker, and the reload after it reads
 *  the list the broker kept; an expired machine login's record is the one the broker answers for
 *  its typed code */
import { pressFaults } from "./design-audits";
import {
  expiredCredentialRequest,
  expiredMachineLogin,
  type FakePendingRequest,
  setMachineLogins,
  setPendingCredentialRequests,
} from "./fake-broker-helpers";
import { expectInboxCount } from "./inbox-threads";
import { expect, test } from "./test";
import { asUser, withAlice } from "./users";

const deadline = new Date(Math.floor((Date.now() - 3_600_000) / 1000) * 1000 + 970).toISOString();
const askedAt = new Date(Date.now() - 2 * 3_600_000).toISOString();
const pendingUntil = new Date(Date.now() + 3_600_000).toISOString();

const ledgerSecretPage = "https://secrets.internal.example/approve/record-ledger";
const pendingSecret: FakePendingRequest = {
  approve_url: ledgerSecretPage,
  approver: "alice",
  dispatch_scopes: null,
  expires_at: pendingUntil,
  identifiers: ["LEDGER_API_KEY"],
  kind: "agent_secret",
  reason: "",
  record_id: "record-ledger",
  requested_at: new Date().toISOString(),
  session: { enrollment: null, request: null },
  state: "pending",
};

const retiredSecretPage = "https://secrets.internal.example/approve/record-retired";
const expiredSecret = expiredCredentialRequest(
  {
    approve_url: retiredSecretPage,
    approver: "alice",
    dispatch_scopes: null,
    identifiers: ["RETIRED_API_KEY"],
    kind: "agent_secret",
    reason: "",
    record_id: "record-retired",
    requested_at: askedAt,
    session: { enrollment: null, request: null },
  },
  deadline
);

const pendingMachine: FakePendingRequest = {
  approver: "alice",
  dispatch_scopes: null,
  expires_at: pendingUntil,
  identifiers: ["worker-8.example.com"],
  kind: "launcher_credential",
  reason: "",
  record_id: "record-machine-pending",
  requested_at: new Date().toISOString(),
  session: { enrollment: null, request: null },
  state: "pending",
};

const expiredMachineRecordID = "record-machine-expired";
const expiredMachine = expiredCredentialRequest(
  {
    approver: "alice",
    dispatch_scopes: null,
    identifiers: ["worker-9.example.com"],
    kind: "launcher_credential",
    reason: "",
    record_id: expiredMachineRecordID,
    requested_at: askedAt,
    session: { enrollment: null, request: null },
  },
  deadline
);
const expiredMachineCode = "QRST-5678";
const expiredLogin = expiredMachineLogin(
  expiredMachineCode,
  {
    approver: "alice",
    dispatch_scopes: null,
    enrollment: null,
    identifiers: ["worker-9.example.com"],
    kind: "launcher_credential",
    lifetime_seconds: 900,
    machine_account: null,
    reason: "",
    record_id: expiredMachineRecordID,
    requested_at: askedAt,
    rules_version: "v3",
    service: null,
    session: { enrollment: null, request: null },
    thumbprint: null,
  },
  deadline
);

test("an expired secret request is marked with its deadline, leads to no decision page, is not counted, and Dismiss takes it off for good", async ({
  browser,
}) => {
  await withAlice(browser, async (page) => {
    await setPendingCredentialRequests([pendingSecret, expiredSecret]);
    await page.goto("/");

    const requests = page.getByRole("region", { name: "Credential requests" });
    const pending = requests.getByRole("listitem").filter({ hasText: "LEDGER_API_KEY" });
    const expired = requests.getByRole("listitem").filter({ hasText: "RETIRED_API_KEY" });

    await expect(pending.getByRole("link")).toHaveAttribute("href", ledgerSecretPage);
    await expect(pending.getByRole("link")).toContainText("Secret request");
    await expect(pending.getByText("Expired", { exact: true })).toHaveCount(0);
    await expect(pending.getByRole("button", { name: /^Dismiss/ })).toHaveCount(0);

    await expect(expired).toContainText("Secret request");
    await expect(expired.getByText("Expired", { exact: true })).toBeVisible();
    const passed = expired.getByText(/^Its deadline passed/);
    await expect(passed).toBeVisible();
    await expect(passed.locator("time")).toHaveAttribute("datetime", deadline);
    await expect(expired.locator("a")).toHaveCount(0);
    await expect(page.locator(`a[href="${retiredSecretPage}"]`)).toHaveCount(0);
    const dismiss = expired.getByRole("button", {
      name: "Dismiss expired secret request RETIRED_API_KEY",
    });
    await expect(dismiss).toBeVisible();
    await expectInboxCount(page, 1);

    await dismiss.click();
    await expect(expired).toHaveCount(0);

    await page.reload();
    await expect(pending.getByRole("link")).toHaveAttribute("href", ledgerSecretPage);
    await expect(expired).toHaveCount(0);
    await expect(requests.getByRole("listitem")).toHaveCount(1);
    await expect(pending.getByRole("link")).toContainText("Secret request");
    await expect(pending.getByText("Expired", { exact: true })).toHaveCount(0);
    await expectInboxCount(page, 1);
  });
});

// SLOW(>=2s): a sign-in on a touch screen and a load of the Inbox.
test("on a touch screen the Dismiss of an expired request that names six secrets does not cover its deadline", async ({
  browser,
}) => {
  const identifiers = Array.from({ length: 6 }, (_, at) => `RETIRED_API_KEY_NUMBER_${at}`);
  const alice = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 1280 },
  });
  try {
    await setPendingCredentialRequests([{ ...expiredSecret, identifiers }]);
    const page = await alice.newPage();
    await page.goto("/");
    const expired = page
      .getByRole("region", { name: "Credential requests" })
      .getByRole("listitem")
      .filter({ hasText: "RETIRED_API_KEY_NUMBER_5" });
    const dismiss = expired.getByRole("button", { name: /^Dismiss/ });
    await expect(dismiss).toBeVisible();
    const face = await dismiss.boundingBox();
    const passed = await expired
      .getByText(/^Its deadline passed/)
      .locator("time")
      .boundingBox();
    expect(
      Math.min((face?.x ?? 0) + (face?.width ?? 0), (passed?.x ?? 0) + (passed?.width ?? 0)) -
        Math.max(face?.x ?? 0, passed?.x ?? 0),
      "Dismiss does not stand over the time of the deadline"
    ).toBeGreaterThan(0);
    expect(await pressFaults(dismiss, "li time")).toEqual([]);
  } finally {
    await alice.close();
  }
});

test("an expired machine login is marked with its deadline, leads to no machine-code page, and Dismiss takes it off for good", async ({
  browser,
}) => {
  await withAlice(browser, async (page) => {
    await setPendingCredentialRequests([pendingMachine, expiredMachine]);
    await page.goto("/");

    const requests = page.getByRole("region", { name: "Credential requests" });
    const pending = requests.getByRole("listitem").filter({ hasText: "worker-8.example.com" });
    const expired = requests.getByRole("listitem").filter({ hasText: "worker-9.example.com" });

    await expect(pending.getByRole("link")).toHaveAttribute("href", "/credentials/machine");
    await expect(pending.getByText("Expired", { exact: true })).toHaveCount(0);

    await expect(expired.getByText("Machine login", { exact: true })).toBeVisible();
    await expect(expired.getByText("Expired", { exact: true })).toBeVisible();
    const passed = expired.getByText(/^Its deadline passed/);
    await expect(passed).toBeVisible();
    await expect(passed.locator("time")).toHaveAttribute("datetime", deadline);
    await expect(expired.locator("a")).toHaveCount(0);
    await expect(requests.locator('a[href="/credentials/machine"]')).toHaveCount(1);
    await expectInboxCount(page, 1);

    await expired
      .getByRole("button", { name: "Dismiss expired machine login worker-9.example.com" })
      .click();
    await expect(expired).toHaveCount(0);

    await page.reload();
    await expect(pending.getByRole("link")).toHaveAttribute("href", "/credentials/machine");
    await expect(expired).toHaveCount(0);
    await expect(requests.getByRole("listitem")).toHaveCount(1);
    await expectInboxCount(page, 1);
  });
});

test("the machine-login page shows an expired login's facts and that it expired, with no Approve or Deny", async ({
  browser,
}) => {
  await withAlice(browser, async (page) => {
    await setMachineLogins([expiredLogin]);

    await page.goto("/credentials/machine");
    await page.getByLabel("Code shown on the machine").fill(expiredMachineCode);
    await page.getByRole("button", { name: "Look up" }).click();

    await expect(page.getByText("This login expired before anyone decided it.")).toBeVisible();
    await expect(page.getByText("worker-9.example.com", { exact: true })).toBeVisible();
    await expect(page.getByText("Machine login", { exact: true })).toBeVisible();
    await expect(page.getByText("15 minutes", { exact: true })).toBeVisible();
    await expect(page.locator(`time[datetime="${deadline}"]`)).toBeVisible();
    await expect(page.getByRole("button", { name: "Approve" })).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Deny" })).toHaveCount(0);
    await expect(page.getByText(/^Approving lets/)).toHaveCount(0);
  });
});
