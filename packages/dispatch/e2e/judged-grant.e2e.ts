/** @stack real the two grants it reads are written into the fake broker and the page is asserted
 *  against what the server lists back */
import type { FakeGrant } from "./fake-broker";
import { setCredentialGrants } from "./fake-broker-helpers";
import { expect, test } from "./test";
import { withAlice } from "./users";

const judge = "judge:claude-opus-4-6";

const judged: FakeGrant = {
  approver: "alice",
  created_at: "2026-10-03T12:07:00Z",
  decided_by: judge,
  enrollment: { kind: "pod", operator: "", runtime_id: "pod-7", slot: null },
  expires_at: "2026-10-03T12:22:00Z",
  grant_id: "11111111-1111-4111-8111-111111111111",
  granted: "approval",
  listedFor: "alice",
  names: ["DEEL_API_KEY"],
  record_id: "aa11bb22cc33dd44ee55ff6677889900aa11bb22cc33dd44ee55ff6677889900",
};

const byAlice: FakeGrant = {
  ...judged,
  created_at: "2026-10-03T12:08:00Z",
  decided_by: "alice",
  grant_id: "22222222-2222-4222-8222-222222222222",
  names: ["BILLING_KEY"],
  record_id: "bb22cc33dd44ee55ff6677889900aa11bb22cc33dd44ee55ff6677889900aa11",
};

test("Live grants says the model judge decided a judged grant, and alice decided her own", async ({
  browser,
}) => {
  await withAlice(browser, async (page) => {
    await setCredentialGrants([judged, byAlice]);

    await page.goto("/settings");
    const grants = page.getByRole("region", { name: "Live grants" });
    const judgedRow = grants.getByRole("row").filter({ hasText: "DEEL_API_KEY" });
    const ownRow = grants.getByRole("row").filter({ hasText: "BILLING_KEY" });
    await expect(judgedRow).toHaveCount(1);
    await expect(ownRow).toHaveCount(1);

    await expect(judgedRow.getByText(`Approved by ${judge}`)).toBeVisible();
    await expect(judgedRow.getByText("Approved by alice", { exact: true })).toHaveCount(0);
    await expect(ownRow.getByText("Approved by alice", { exact: true })).toBeVisible();

    await expect(judgedRow.getByRole("button", { name: "Revoke" })).toBeVisible();
  });
});
