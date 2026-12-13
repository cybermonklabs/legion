/** @stack real device grants decided on the real broker */
import type { Browser } from "@playwright/test";
import type { RecordResponse } from "../web/src/api/types";
import type { FakeMachineLogin, FakeSignIn } from "./fake-broker";
import {
  fakeBrokerDecisions,
  setBrokerDeviceGrant,
  setMachineLogins,
  setSignIns,
} from "./fake-broker-helpers";
import { answerTo, keyedWrite } from "./keyed-writes";
import { expect, type Locator, type Page, test } from "./test";
import { asUser, withAlice } from "./users";

/** The code as the operator types it off the machine's screen: the page upper-cases it and puts
 *  the hyphen back, and the broker normalizes it again before it looks it up. */
const typedCode = "wxyz4321";

/** The machine login `agent-secrets machine login` opened, as the broker's lookup answers it:
 *  waiting on alice, who is the only person it admits. Its deadline is an hour after this run
 *  starts, since the broker reads a login whose deadline passed as expired and refuses its
 *  decision (e2e/fake-broker.ts does too). */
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
  // The broker names the session a request stands for; a machine login opened by
  // `agent-secrets machine login` has enrolled none and made none of its own.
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

/** Seeds the pending request and the sign-in the broker updates when its person confirms. */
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

/** Types the one-time code and waits for the box facts to arrive. */
async function lookUpBoxApprove(page: Page): Promise<void> {
  await page.goto("/credentials/machine");
  await page.getByLabel("Code shown on the machine").fill("abcd1234");
  await page.getByRole("button", { name: "Look up" }).click();
  await expect(page.getByText(boxSignIn.machine, { exact: true })).toBeVisible();
}

/** Reads the scope mark on this specific sign-in, not the table's header or another row. */
async function expectBoxApproveMark(page: Page, marked: boolean): Promise<void> {
  await page.goto("/settings");
  const row = page.getByRole("region", { name: "Sign-ins" }).getByRole("row").filter({
    hasText: boxSignIn.machine,
  });
  await expect(row).toHaveCount(1);
  await expect(row.getByRole("cell", { name: "approve", exact: true })).toHaveCount(marked ? 1 : 0);
}

/** Waits on the v1 request itself so a switch to a state write cannot pass the test. */
function boxApprovalResponse(page: Page) {
  return page.waitForResponse(
    (response) =>
      new URL(response.url()).pathname ===
        "/api/v1/credential-requests/record-box-approve/approve" &&
      response.request().method() === "POST"
  );
}

/** Confirms the box sign-in through Dispatch and reads the broker's resulting scope in Settings. */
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

/** Proves that neither another person's attempted approval nor the owner's denial grants scope. */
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
    await expect(page.getByText("bob may not decide this request")).toBeVisible();
  } finally {
    await bob.close();
  }

  await expectBoxApproveMark(alice, false);
  await lookUpBoxApprove(alice);
  await alice.getByRole("button", { name: "Deny" }).click();
  await expect(alice.getByText("Denied. This request granted no approve scope.")).toBeVisible();
  await expectBoxApproveMark(alice, false);
}

// A7's last clause: "Dispatch's machine-login page still finds and decides it in Dispatch's
// browser suite." This rollout step moves a secret request's approval to the secrets broker's own
// page and leaves a machine login where it has always been, so a browser must drive the whole of
// that path: the operator types the code the machine printed, Dispatch relays the lookup and then
// the approval to the broker (here e2e/fake-broker.ts, which the harness server reads), and the
// broker keeps the decision. The fake broker refuses a decision from anyone the record does not
// admit (NOT_APPROVER), so an approval that goes through is one Dispatch named alice on. The
// reload at the end drops everything the page knew: the decision it shows afterwards can only
// have come from the broker's own record.
// The box-approve checks share this row to keep the pull-request lane inside its real-stack budget.
// @pr: Sign-in and tokens: machine approval, box approval and refusal, and the resulting scope in Settings.
// SLOW(>=2s): Two people use the machine-code page, with a reload and Settings reads to check broker state.
test("the machine-login page finds a pending login by its typed code and Approve decides it on the broker @pr", async ({
  browser,
}) => {
  await withAlice(browser, async (page) => {
    await setMachineLogins([{ code: "WXYZ-4321", record: pendingLogin }]);

    await page.goto("/credentials/machine");
    const code = page.getByLabel("Code shown on the machine");
    await code.fill(typedCode);
    await expect(code).toHaveValue("WXYZ-4321");
    await page.getByRole("button", { name: "Look up" }).click();

    await expect(page.getByText("worker-7.example.com", { exact: true })).toBeVisible();
    await expect(page.getByText("Machine login", { exact: true })).toBeVisible();
    await expect(page.getByText("15 minutes", { exact: true })).toBeVisible();
    await expect(
      page.getByText("Approving lets worker-7.example.com start agent sessions as you.")
    ).toBeVisible();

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

test("a Dispatch sign-in explains the ten resource scopes and submits the broker words person and p0", async ({
  browser,
}) => {
  await withAlice(browser, async (page) => {
    const signIn: RecordResponse = {
      ...pendingLogin,
      dispatch_scopes: ["person", "p0"],
      expires_at: new Date(Date.now() + 60 * 60_000).toISOString(),
      identifiers: ["scope-client.example.com"],
      record_id: "record-dispatch-signin",
    };
    await setMachineLogins([{ code: "WXYZ-4321", record: signIn }]);
    expect(await fakeBrokerDecisions()).toEqual([]);

    await page.goto("/credentials/machine");
    await page.getByLabel("Code shown on the machine").fill(typedCode);
    await page.getByRole("button", { name: "Look up" }).click();
    await expect(page.getByText("Dispatch sign-in", { exact: true })).toBeVisible();
    await expect(page.getByText("scope-client.example.com", { exact: true })).toBeVisible();
    const consent = page.getByRole("group", { name: "What this session or tool may do" });
    await expect(consent.getByRole("checkbox")).toHaveCount(2);
    await expect(consent.locator("label")).toHaveText(["Dispatch actions", "Set P0"]);
    const person = consent.getByRole("checkbox", { exact: true, name: "Dispatch actions" });
    const p0 = consent.getByRole("checkbox", { exact: true, name: "Set P0" });
    await expect(person).toBeChecked();
    await expect(p0).not.toBeChecked();

    // These meanings are the page's own contract; the fake broker supplies only scope words.
    const resourceMeanings = [
      "Read your Inbox, your answers, your replies, your reviews and the credential requests that wait on you, and keep your read marks, pins, snoozes and dismissals.",
      "Answer and decline asks as you, give an ask to another person, reword or follow another session's ask, ask what an ask's words mean, and have an ask reworded.",
      "Send direct messages and broadcasts to sessions as you, read any session's direct conversations, watch a session's live view, stop a session's turn, and correct and delete your own messages.",
      "Read a person's page, read and set each project's default assignee, turn off a project's proven sessions, and remove a project's spec source or move it to another branch.",
      "Remove another session's subscription to an issue or a document.",
      "Rebuild a document's history, settle or move any proposal, remove a lens, finding, risk or constraint, and remove or retype an answered ask's block.",
      "Correct and delete your own comments.",
      "List your credential grants, machine logins, sign-ins, credential capabilities and personal tokens.",
      "Take an issue's claim from a live holder, and release another holder's claim.",
      "Retract a check result that another session recorded.",
    ];
    // The broker's word person also grants issue creation, which the page names after the ten.
    const createIssuesMeaning = "Create issues in projects you can access.";
    await expect(
      person
        .locator("..")
        .locator("..")
        .getByText([...resourceMeanings, createIssuesMeaning].join(" "), { exact: true })
    ).toBeVisible();
    await expect(
      p0
        .locator("..")
        .locator("..")
        .getByText("Makes work P0: sets P0, or moves, clears or files work under a P0 issue.", {
          exact: true,
        })
    ).toBeVisible();

    await p0.check();
    await expect(person).toBeChecked();
    const deciding = page.waitForResponse(
      (response) =>
        new URL(response.url()).pathname ===
          `/api/v1/credential-requests/${signIn.record_id}/approve` &&
        response.request().method() === "POST"
    );
    await page.getByRole("button", { name: "Approve", exact: true }).click();
    expect((await deciding).status()).toBe(200);
    await expect(
      page.getByText(
        "Approved. scope-client.example.com is signed in to Dispatch with Dispatch actions, Set P0.",
        { exact: true }
      )
    ).toBeVisible();
    expect(await fakeBrokerDecisions()).toEqual([
      {
        action: "approve",
        browserHeader: "true",
        recordId: signIn.record_id,
        scopes: ["person", "p0"],
      },
    ]);
  });
});

// R7 of dispatch://INFRA-958: a broker started with no BROKER_MACHINE_LOGIN_URL serves no device
// grant, so no machine ever prints a code and Dispatch serves no page to type one into. Dispatch
// cannot reach the broker from a browser, so it relays that one fact out of the broker's RFC
// 8414 metadata (GET /api/v1/credentials/capabilities) and the app gates the route on it. Both
// answers are driven here against the same page, because "the page is gone" is only worth
// anything beside "the page is there".
//
// The waits are the server's cache of that document (`deviceGrantTTL`,
// packages/envoy/internal/dispatch/cipher/client.go): a change at the broker reaches a
// reloaded page within it, which is what `expect.poll` waits for here rather than a fixed sleep.
// The row serves the grant again at the end, so it leaves the broker as it found it.
// @pr: Sign-in and tokens: the machine-code page is served only while the broker serves the device grant.
test("the machine-code page is served only while the broker serves the device grant @pr", async ({
  browser,
}) => {
  test.setTimeout(60_000);
  await withAlice(browser, async (page) => {
    await page.goto("/credentials/machine");
    await expect(page.getByLabel("Code shown on the machine")).toBeVisible();

    // One reload, and what it settled on: the capability answer is out for a moment and the
    // page's own chunk for another, so each try waits for one of the two outcomes rather than
    // reading the instant the reload returns, which would find neither every time.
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

// This row carries no `@pr` tag: the pull-request lane's real-stack share is at its cap
// (`realStackBudget`, e2e/__tests__/pull-request-lane.test.ts), so the full lane runs it.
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
  // A build before the Create issues choice draws the asked word as itself, unticked, so it fails
  // here.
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
