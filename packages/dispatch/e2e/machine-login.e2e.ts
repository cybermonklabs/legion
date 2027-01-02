/** @stack real device grants decided on the real broker */

import type { RecordResponse } from "@legion/contracts/dispatch-api-v2";
import type { Browser } from "@playwright/test";
import { KEPT_SEND_RESUME_MS } from "../web/src/features/writes/write-storage";
import type { FakeMachineLogin, FakeSignIn } from "./fake-broker";
import {
  fakeBrokerDecisions,
  setBrokerDeviceGrant,
  setMachineLogins,
  setSignIns,
} from "./fake-broker-helpers";
import { answerTo, holdFirstRequest, keyedWrite, tabEntries, watchWrites } from "./keyed-writes";
import { expectColumnFills } from "./layout-check";
import { expect, type Locator, type Page, test } from "./test";
import { asUser, withAlice } from "./users";

const typedCode = "wxyz4321";

const pendingLogin: RecordResponse = {
  approver: "alice",
  decided: null,
  dispatch_scopes: null,
  enrollment: null,
  expires_at: new Date(Date.now() + 60 * 60_000).toISOString(),
  identifiers: ["worker-7.example.com"],
  kind: "launcher_credential",
  lifetime_seconds: 900,
  machine_account: null,
  reason: "",
  record_id: "record-machine-login",
  requested_at: "2026-09-27T00:00:00Z",
  rules_version: "v3",
  session: { enrollment: null, request: null },
  service: null,
  state: "pending",
  thumbprint: null,
};

const boxSignIn: FakeSignIn = {
  approve: false,
  created_at: "2026-10-28T09:00:00Z",
  last_used_at: "2026-11-01T18:30:00Z",
  machine: "workstations@example-project.iam.gserviceaccount.com",
  person: pendingLogin.approver,
  signin_id: "11111111-1111-4111-8111-111111111111",
  thumbprint: "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs",
};

async function seedBoxApprove(): Promise<void> {
  const boxApprove: FakeMachineLogin = {
    code: "ABCD-1234",
    record: {
      ...pendingLogin,
      identifiers: [],
      kind: "person_signin_approve",
      lifetime_seconds: null,
      machine_account: boxSignIn.machine,
      record_id: "record-box-approve",
      rules_version: "",
      thumbprint: boxSignIn.thumbprint,
    },
    signInId: boxSignIn.signin_id,
  };
  await setSignIns([boxSignIn]);
  await setMachineLogins([boxApprove]);
}

async function lookUpBoxApprove(page: Page): Promise<void> {
  await page.goto("/credentials/machine");
  await page.getByLabel("Code shown on the machine").fill("abcd1234");
  await page.getByRole("button", { name: "Look up" }).click();
  await expect(page.getByText(boxSignIn.machine, { exact: true })).toBeVisible();
}

async function expectBoxApproveMark(page: Page, marked: boolean): Promise<void> {
  await page.goto("/settings");
  const row = page.getByRole("region", { name: "Sign-ins" }).getByRole("row").filter({
    hasText: boxSignIn.machine,
  });
  await expect(row).toHaveCount(1);
  await expect(row.getByRole("cell", { name: "approve", exact: true })).toHaveCount(marked ? 1 : 0);
}

function boxApprovalResponse(page: Page) {
  return page.waitForResponse(
    (response) =>
      new URL(response.url()).pathname ===
        "/api/v1/credential-requests/record-box-approve/approve" &&
      response.request().method() === "POST"
  );
}

async function confirmBoxApprove(page: Page): Promise<void> {
  await seedBoxApprove();
  await lookUpBoxApprove(page);
  await expect(page.getByText("key NzbLsXh8uDCc…", { exact: true })).toHaveAttribute(
    "title",
    boxSignIn.thumbprint
  );
  const choice = page.getByRole("checkbox", { name: "Approve as you" });
  await expect(choice).not.toBeChecked();
  await choice.check();

  const deciding = boxApprovalResponse(page);
  await page.getByRole("button", { name: "Approve" }).click();
  expect((await deciding).status()).toBe(200);
  await expect(
    page.getByText(
      "Approved. This box sign-in was given approve, which it keeps until the sign-in is revoked in Settings."
    )
  ).toBeVisible();
  await expect(page.getByText(/^Credential /)).toHaveCount(0);

  expect(await fakeBrokerDecisions()).toContainEqual({
    action: "approve",
    browserHeader: "true",
    recordId: "record-box-approve",
    scopes: ["approve"],
  });
  await expectBoxApproveMark(page, true);
}

async function denyBoxApprove(browser: Browser, alice: Page): Promise<void> {
  await seedBoxApprove();
  const bob = await asUser(browser, "bob");
  try {
    const page = await bob.newPage();
    await lookUpBoxApprove(page);
    await page.getByRole("checkbox", { name: "Approve as you" }).check();
    const deciding = boxApprovalResponse(page);
    await page.getByRole("button", { name: "Approve" }).click();
    const refusal = await deciding;
    expect(refusal.status()).toBe(403);
    expect(await refusal.json()).toMatchObject({ code: "NOT_APPROVER" });
    await expect(
      page.getByText("you may not decide or manage this credential record")
    ).toBeVisible();
  } finally {
    await bob.close();
  }

  await expectBoxApproveMark(alice, false);
  await lookUpBoxApprove(alice);
  await alice.getByRole("button", { name: "Deny" }).click();
  await expect(alice.getByText("Denied. This request granted no approve scope.")).toBeVisible();
  await expectBoxApproveMark(alice, false);
}

// SLOW(>=2s): Two people use the machine-code page, with a reload and Settings reads to check broker state.
test("the machine-login page finds a pending login by its typed code and Approve decides it on the broker", async ({
  browser,
}) => {
  await withAlice(browser, async (page) => {
    await setMachineLogins([{ code: "WXYZ-4321", record: pendingLogin }]);

    await page.goto("/credentials/machine");
    const code = page.getByLabel("Code shown on the machine");
    await code.fill("zzzz9999");
    await page.getByRole("button", { name: "Look up" }).click();
    await expect(page.getByText("no pending machine login has this code")).toBeVisible();
    await expectColumnFills(page);

    await code.fill(typedCode);
    await expect(code).toHaveValue("WXYZ-4321");
    await page.getByRole("button", { name: "Look up" }).click();

    await expect(page.getByText("worker-7.example.com", { exact: true })).toBeVisible();
    await expect(page.getByText("Machine login", { exact: true })).toBeVisible();
    await expect(page.getByText("15 minutes", { exact: true })).toBeVisible();
    await expect(
      page.getByText("Approving lets worker-7.example.com start agent sessions as you.")
    ).toBeVisible();
    await expectColumnFills(page);

    await page.getByRole("button", { name: "Approve" }).click();
    await expect(
      page.getByText("Approved. worker-7.example.com can start agent sessions as you.")
    ).toBeVisible();
    await expect(page.getByText("Credential cred-record-machine-login")).toBeVisible();
    await expect(page.getByRole("button", { name: "Approve" })).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Deny" })).toHaveCount(0);

    await page.reload();
    await page.getByLabel("Code shown on the machine").fill(typedCode);
    await page.getByRole("button", { name: "Look up" }).click();
    await expect(
      page.getByText("Approved. worker-7.example.com can start agent sessions as you.")
    ).toBeVisible();
    await expect(page.getByRole("button", { name: "Approve" })).toHaveCount(0);

    await test.step("another person's approval is refused, and the owner's denial grants no scope", () =>
      denyBoxApprove(browser, page));
    await test.step("the owner confirms with scopes [approve], and Settings marks the sign-in", () =>
      confirmBoxApprove(page));
  });
});

test("the machine-login page is headed Machine logins, with the code form under Log in a machine and the list under Live logins", async ({
  browser,
}) => {
  await withAlice(browser, async (page) => {
    await page.goto("/credentials/machine");
    await expect(page.getByRole("heading", { level: 1, name: "Machine logins" })).toBeVisible();
    await expect(page).toHaveTitle("Machine logins · Dispatch");
    const form = page.getByRole("region", { name: "Log in a machine" });
    await expect(form.getByLabel("Code shown on the machine")).toBeVisible();
    await expect(form.getByRole("button", { name: "Look up" })).toBeVisible();
    await expect(page.getByRole("region", { name: "Live logins" })).toBeVisible();
  });
});

// SLOW(>=2s): the row reloads the page until it is gone after the broker stops the device grant, and again until it is back.
test("the machine-code page is served only while the broker serves the device grant", async ({
  browser,
}) => {
  test.setTimeout(60_000);
  await withAlice(browser, async (page) => {
    await page.goto("/credentials/machine");
    await expect(page.getByLabel("Code shown on the machine")).toBeVisible();

    const reloadShows = async (locator: Locator): Promise<boolean> => {
      await page.reload();
      return locator.waitFor({ state: "visible", timeout: 2_000 }).then(
        () => true,
        () => false
      );
    };

    await setBrokerDeviceGrant(false);
    await expect
      .poll(() => reloadShows(page.getByRole("heading", { name: "Page not found" })), {
        message: "the machine-code page is gone once the broker serves no device grant",
        timeout: 20_000,
      })
      .toBe(true);

    await setBrokerDeviceGrant(true);
    await expect
      .poll(() => reloadShows(page.getByLabel("Code shown on the machine")), {
        message: "the machine-code page is back once the broker serves the device grant again",
        timeout: 20_000,
      })
      .toBe(true);
  });
});

for (const late of [false, true]) {
  // SLOW(>=2s): a real sign-in loads the page twice, and the row waits for a quiet network after the reload to show the lookup is not sent again.
  test(`a lookup held through a reload ${late ? "after the resume window" : "at once"} leaves its code in no storage of the tab, and the page neither sends it again nor offers it back`, async ({
    browser,
  }) => {
    await setMachineLogins([{ code: "WXYZ-4321", record: pendingLogin }]);
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const lookupPath = "/api/v2/machine-login-lookups";
      const lookups = watchWrites(page, "POST", lookupPath);
      const prompts: string[] = [];
      page.on("dialog", (dialog) => {
        prompts.push(dialog.type());
        void dialog.accept();
      });
      const reloaded = Promise.withResolvers<void>();
      const held = holdFirstRequest(page, `**${lookupPath}`, "POST", reloaded.promise);
      if (late) await page.clock.install();
      await page.goto("/credentials/machine");
      await page.getByLabel("Code shown on the machine").fill(typedCode);
      await page.getByRole("button", { name: "Look up" }).click();
      await held;
      const stored = await tabEntries(page, "dispatch.write:");
      expect(
        Object.values(stored).filter((value) => value.includes("WXYZ-4321")),
        "the tab's storage holds the code of the lookup still out"
      ).toEqual([]);
      if (late) await page.clock.fastForward(KEPT_SEND_RESUME_MS + 1_000);

      await page.reload();
      reloaded.resolve();
      expect(prompts, "leaving with the lookup out asked first").toEqual(["beforeunload"]);
      await expect(page.getByLabel("Code shown on the machine")).toHaveValue("");
      await page.waitForLoadState("networkidle");
      expect(lookups, "the page sent the lookup again after the reload").toHaveLength(1);
      await expect(
        page.locator("body"),
        "the page offers the lookup back after the reload"
      ).not.toContainText("Lookup of a machine login code");
    } finally {
      await alice.close();
    }
  });
}

test("a Dispatch sign-in asking only issue-create offers and approves only Create issues", async ({
  page,
}) => {
  const recordId = "record-issue-create-signin";
  const host = "issue-filer.example.com";
  await setMachineLogins([
    {
      code: "WXYZ-4321",
      record: {
        ...pendingLogin,
        dispatch_scopes: ["issue-create"],
        identifiers: [host],
        record_id: recordId,
      },
    },
  ]);

  await page.goto("/credentials/machine");
  await page.getByLabel("Code shown on the machine").fill(typedCode);
  await page.getByRole("button", { name: "Look up" }).click();
  await expect(page.getByText(host, { exact: true })).toBeVisible();
  await expect(page.getByText("Dispatch sign-in", { exact: true })).toBeVisible();
  const offered = page
    .getByRole("group", { name: "What this session or tool may do" })
    .getByRole("checkbox");
  await expect(offered, "the sign-in offers one scope").toHaveCount(1);
  await expect(offered).toHaveAccessibleName("Create issues");
  await expect(offered).toBeChecked();

  const approving = answerTo(page, "POST", `/api/v1/credential-requests/${recordId}/approve`);
  await page.getByRole("button", { name: "Approve", exact: true }).click();
  const approved = await approving;
  expect(approved.status()).toBe(200);
  expect(keyedWrite(approved.request()).input).toEqual({
    code: "WXYZ-4321",
    scopes: ["issue-create"],
  });
  expect(await fakeBrokerDecisions()).toEqual([
    {
      action: "approve",
      browserHeader: "true",
      recordId,
      scopes: ["issue-create"],
    },
  ]);
  await expect(
    page.getByText(`Approved. ${host} is signed in to Dispatch with Create issues.`, {
      exact: true,
    })
  ).toBeVisible();
});
