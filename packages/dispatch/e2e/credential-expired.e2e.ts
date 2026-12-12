/** @stack real a Dismiss is a write the server relays to the broker, and the reload after it reads
 *  the list the broker kept; an expired machine login's record is the one the broker answers for
 *  its typed code */
import type { FakePendingRequest } from "./fake-broker";
import {
  brokerMoment,
  expiredCredentialRequest,
  expiredMachineLogin,
  setMachineLogins,
  setPendingCredentialRequests,
} from "./fake-broker-helpers";
import { expectInboxCount } from "./inbox-threads";
import { LIST_ROUTES } from "./list-views";
import { watchLiveSockets } from "./live-socket-watch";
import { expect, test } from "./test";
import { withAlice } from "./users";

/**
 * dispatch://INFRA-3921: a credential request whose deadline passed before anybody decided it
 * stays in its approver's Inbox, marked expired, until somebody dismisses it. The broker refuses
 * every decision of such a request, so its row leads to no decision page, and nothing waits on
 * the person, so "Needs you" leaves it out. Each row reads the list Dispatch relays from the fake
 * broker (e2e/fake-broker.ts), which lists the pending rows before the expired ones and drops a
 * row once Dispatch relays its dismissal; the reload after a Dismiss reads that list again, so a
 * row still gone then is gone at the broker and not only on the page.
 *
 * The rows carry no `@pr`: the pull-request lane's real-stack share is full
 * (e2e/__tests__/pull-request-lane.test.ts), so they gate `main` on the full lane, at the merge
 * queue and on the nightly.
 */

/** When the expired rows' deadlines passed, as the broker writes a time: an hour before this run.
 *  The page's `<time>` carries this string: the Inbox reads it from the credential_requests view,
 *  which writes the broker's rows again in that form (`brokerMoment`). */
const deadline = brokerMoment(Date.now() - 3_600_000);
/** When they were asked, an hour before that. */
const askedAt = new Date(Date.now() - 2 * 3_600_000).toISOString();
/** The deadline of each pending row, an hour from now. */
const pendingUntil = new Date(Date.now() + 3_600_000).toISOString();

/** A secret request waiting on alice, as a current broker lists it: marked pending, with the page
 *  on the broker where she decides it. */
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

/** Alice's secret request nobody decided in time. The broker still names its page, which a
 *  decision there would now refuse, so the row must not lead to it. */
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

/** A machine login waiting on alice: its row leads to the machine-code page, which also proves
 *  this deployment serves that page, so the expired row's missing link is the row's own. */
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

/** The machine login `agent-secrets machine login` opened on worker-9 and nobody decided in
 *  time: its row in the list, and the code its machine printed with the record the broker keeps
 *  for it, still pending, which the broker reads as expired since its deadline passed. */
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

// The pending request beside it is the control: it is a link to its broker page and is the one
// thing "Needs you" counts, before the dismissal and after it, so the expired row's lack of a
// link and of a count is its own and not a list that failed to load.
// SLOW(>=2s): reads the credential view, dismisses at the broker, then reloads to prove it stayed gone.
test("an expired secret request is marked with its deadline, leads to no decision page, is not counted, and Dismiss takes it off for good", async ({
  browser,
}) => {
  test.setTimeout(60_000);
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
    // No link of any kind: not the broker's page it still names, nor any other decision page.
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

// A pending machine login's row leads to the machine-code page, where its code decides it; an
// expired one's leads nowhere, since the broker refuses its decision there too.
// SLOW(>=2s): reads the credential view, dismisses the machine request, then reloads.
test("an expired machine login is marked with its deadline, leads to no machine-code page, and Dismiss takes it off for good", async ({
  browser,
}) => {
  test.setTimeout(60_000);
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

// The code still selects the login, so a person who typed it before reading the Inbox learns
// what happened to it: its facts, and one line saying it expired, in place of the two buttons
// whose decision the broker would refuse.
// SLOW(>=2s): looks up the expired login on the real server and reads its rendered facts.
test("the machine-login page shows an expired login's facts and that it expired, with no Approve or Deny", async ({
  browser,
}) => {
  test.setTimeout(60_000);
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

// A write the store makes again after a reload lands with no surface waiting for it, and the
// store then reads the page's queries again. The list views are not among them: each keeps its
// own body current over the socket, and a view dropped and subscribed again costs the server a
// whole new snapshot for nothing. No list route is read over HTTP either way, so only the socket
// shows the difference.
// SLOW(>=2s): two loads of the Inbox around a reload, a Dismiss held over it, and the broker
// read the credential view makes after the dismissal lands.
test("a Dismiss made again after a reload lands without dropping or subscribing a list view again", async ({
  browser,
}) => {
  test.setTimeout(60_000);
  await withAlice(browser, async (page) => {
    await setPendingCredentialRequests([pendingSecret, expiredSecret]);
    const first = Promise.withResolvers<void>();
    const second = Promise.withResolvers<void>();
    let dismissCalls = 0;
    await page.route("**/api/v1/credential-requests/*/dismiss", async (route) => {
      dismissCalls += 1;
      if (dismissCalls === 1) {
        await first.promise;
        await route.abort().catch(() => undefined);
        return;
      }
      await second.promise;
      await route.continue();
    });
    const requests: { at: number; path: string }[] = [];
    page.on("request", (request) => {
      requests.push({ at: Date.now(), path: new URL(request.url()).pathname });
    });
    const sockets = watchLiveSockets(page);
    const listKinds = new Set(["agents", "credential_requests", "inbox"]);
    // Every unsubscribe, and every subscribe of a list view, the page has sent.
    const listFramesSent = () =>
      sockets.sent.filter((frame) => {
        const view = (frame as { view?: { kind?: string } }).view;
        return (
          frame.type === "unsubscribe" ||
          (frame.type === "subscribe" && listKinds.has(view?.kind ?? ""))
        );
      });
    try {
      await page.goto("/");
      const region = page.getByRole("region", { name: "Credential requests" });
      const expired = region.getByRole("listitem").filter({ hasText: "RETIRED_API_KEY" });
      await expired
        .getByRole("button", { name: "Dismiss expired secret request RETIRED_API_KEY" })
        .click();
      await expect.poll(() => dismissCalls, "the first dismissal went out").toBe(1);

      const reloadedAt = Date.now();
      await page.reload();
      await expect(
        region.getByRole("listitem").filter({ hasText: "LEDGER_API_KEY" })
      ).toBeVisible();
      await expect(expired).toBeVisible();
      await expect
        .poll(() => dismissCalls, "the write store made the dismissal again after the reload")
        .toBe(2);
      const sentBefore = listFramesSent().length;
      const receivedBefore = sockets.received.length;
      const answered = page.waitForResponse((response) =>
        /\/api\/v1\/credential-requests\/[^/]+\/dismiss$/.test(new URL(response.url()).pathname)
      );
      second.resolve();
      expect((await answered).ok(), "the dismissal made again lands").toBe(true);
      // The view takes the row away with a frame of its own, after the landing's refresh has run.
      await expect(expired).toHaveCount(0);
      await expect
        .poll(() => sockets.received.length, "the socket carries a frame after the landing")
        .toBeGreaterThan(receivedBefore);
      expect(
        listFramesSent()
          .slice(sentBefore)
          .map((frame) => JSON.stringify(frame)),
        "list views dropped or subscribed again after the landing"
      ).toEqual([]);
      expect(
        requests.filter((r) => r.at >= reloadedAt && LIST_ROUTES.test(r.path)).map((r) => r.path),
        "list routes read after the reload"
      ).toEqual([]);
    } finally {
      first.resolve();
      second.resolve();
    }
  });
});
