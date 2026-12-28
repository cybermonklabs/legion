/**
 * @stack real each row holds a real Dispatch write and the read after it while it reads where
 * the focus is, which a recorded answer cannot hold
 */
import { type AddressInfo, createServer, type Socket } from "node:net";

import { INBOX_DISMISSED_PAGE } from "@legion/contracts";
import type { RecordResponse } from "../web/src/api/types";
import { ANSWER_LINES } from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { KEPT_SEND_RESUME_MS, type KeptWrite } from "../web/src/features/writes/write-storage";

import { plannerSession, setInterests, setLiveSessions, setSessionSendStatus } from "./agents";
import {
  changeIssueStatus,
  claimIssue,
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  editArtifact,
  getArtifact,
  getIssueDecisions,
  listComments,
  markThreadRead,
  mintAgentToken,
  patchIssue,
  putArchitectureSource,
  requestApproval,
  snoozeAsk,
  syncArchitectureSource,
} from "./api";
import { openAskRecipients } from "./ask-card";
import { blockId } from "./editor";
import {
  expiredCredentialRequest,
  setMachineLogins,
  setPendingCredentialRequests,
} from "./fake-broker-helpers";
import { seedFakeGithub } from "./fake-github-helpers";
import { listOf, listTrigger } from "./filters";
import {
  afterPress,
  captureControl,
  expectFocus,
  expectHeld,
  expectRetainedFocus,
  holdRequests,
  pressHeld,
  untilRoutesSeeRequests,
} from "./held-press";
import { drawer } from "./inbox-drawer";
import { askCard, askControls, inboxPane, inboxRow, selectRow } from "./inbox-pane";
import {
  asSession,
  replyRowId,
  seedAskThread,
  seedBulkReplyThreads,
  THREAD_SESSION,
} from "./inbox-threads";
import { openIssueDetails } from "./issue-details";
import { nodeRow } from "./issue-page-g";
import { openPreset } from "./issue-page-i";
import { withIssuePage } from "./issue-page-option";
import {
  keptAges,
  keptWrites,
  outage,
  runClockUntil,
  tabEntries,
  watchWrites,
} from "./keyed-writes";
import { openInboxDrawer } from "./pick-writes";
import { sql } from "./psql";
import { READING_PANE_WIDTH } from "./reading-pane";
import { pickReference } from "./ref-picker";
import { sqlLiteral } from "./seed";
import { expect, type Locator, type Page, type Request, type Route, test } from "./test";

test.use({ viewport: { height: 900, width: READING_PANE_WIDTH } });

const modEnter = "Control+Enter";
const agent = {
  actor: { id: "e2e-architect", kind: "session", origin: { session_title: "Architect" } },
  as: "agent",
} as const;
const button = (surface: Page | Locator, name: string | RegExp) =>
  surface.getByRole("button", { exact: true, name });
const issueURL = (key: string, suffix = "") => new RegExp(`/api/v1/issues/${key}${suffix}$`);
const versions = /\/api\/v1\/artifacts\/[^/]+\/versions$/;

interface PressOptions {
  key?: string;
  busyIn?: Locator | "description";
  matches?: (request: Request) => boolean;
  inspect?: () => Promise<void>;
}

async function checkPress(
  control: Locator,
  label: string,
  busy: RegExp,
  method: string,
  url: RegExp,
  options: PressOptions = {}
) {
  const page = control.page();
  const held = await holdRequests(page, method, url, options.matches);
  try {
    await pressHeld(page, control, held, { label, busy, ...options });
    await options.inspect?.();
  } finally {
    await held.release();
  }
}

async function checkListPick(
  trigger: Locator,
  word: string,
  label: string,
  busy: RegExp,
  method: string,
  url: RegExp,
  { busyIn }: Pick<PressOptions, "busyIn"> = {}
) {
  const page = trigger.page();
  const held = await holdRequests(page, method, url);
  try {
    const control = await captureControl(trigger, label);
    await control.focus();
    await page.keyboard.press("ArrowDown");
    const search = listOf(trigger).getByRole("combobox");
    await expect(search, `${label}: ArrowDown opens the list on its text box`).toBeFocused();
    await search.pressSequentially(word);
    await page.keyboard.press("Enter");
    await expect.poll(held.count, { message: `${label}: the pick must send one request` }).toBe(1);
    await afterPress(page);
    await expectRetainedFocus(control, `${label} while its request runs`);
    await expectHeld(control, label, busy, busyIn);
    await page.keyboard.press("ArrowDown");
    await afterPress(page);
    await expect(page.getByRole("listbox"), `${label}: the held trigger opens no list`).toHaveCount(
      0
    );
    expect.soft(held.count(), `${label}: second press must not send another request`).toBe(1);
    await expectRetainedFocus(control, `${label} after its second press`);
  } finally {
    await held.release();
  }
}

async function checkOpener({
  opener,
  dialog,
  submit,
  label,
  busy,
  method,
  url,
  closeWithEscape,
}: {
  opener: Locator;
  dialog: Locator;
  submit: () => Promise<void>;
  label: string;
  busy: RegExp;
  method: string;
  url: RegExp;
  closeWithEscape?: boolean;
}) {
  const page = opener.page();
  const control = await captureControl(opener, label);
  await opener.press("Enter");
  await expect(dialog, `${label}: Enter opens its dialog`).toBeVisible();
  const held = await holdRequests(page, method, url);
  try {
    await submit();
    await expect.poll(held.count, { message: `${label}: dialog submits one request` }).toBe(1);
    if (closeWithEscape) await page.keyboard.press("Escape");
    await expect(dialog, `${label}: dialog closes while the request runs`).toBeHidden();
    await afterPress(page);
    await expectRetainedFocus(control, `${label} after the dialog closes`);
    await expectHeld(control, label, busy);
    await page.keyboard.press("Enter");
    await afterPress(page);
    expect.soft(await dialog.count(), `${label}: second press must not reopen the dialog`).toBe(0);
    expect.soft(held.count(), `${label}: second press must not send another request`).toBe(1);
    await expectRetainedFocus(control, `${label} after the second press`);
  } finally {
    await held.release();
  }
}

async function seedIssue(title: string, spec?: string) {
  await createProject({ key: "CORE", name: "Core" });
  return createIssue({ project: "CORE", spec, title });
}

test("Sign out keeps keyboard focus while signing out", async ({ page }) => {
  await page.goto("/");
  await checkPress(button(page, "Sign out"), "Sign out", /Signing out/, "POST", /\/auth\/logout$/);
});

test("Architecture Refresh keeps keyboard focus while syncing", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  await seedFakeGithub({
    "legion/arch": {
      contents: "read",
      files: { "platform.md": "---\ntitle: Platform\n---\nEverything that runs.\n" },
      installation_id: 101,
    },
  });
  await putArchitectureSource("CORE", { branch: "main", repo: "legion/arch" });
  await syncArchitectureSource("CORE", "legion/arch");
  await page.goto("/projects/CORE/architecture");
  await checkPress(
    button(page, "Refresh legion/arch"),
    "Architecture Refresh",
    /Refreshing/,
    "POST",
    /\/api\/v1\/projects\/CORE\/architecture-sources\/legion\/arch\/sync$/
  );
});

const machineRecord = "record-machine-login";
function pendingMachineLogin(): RecordResponse {
  return {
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
    record_id: machineRecord,
    requested_at: "2026-09-27T00:00:00Z",
    rules_version: "v3",
    session: { enrollment: null, request: null },
    service: null,
    state: "pending",
    thumbprint: null,
  };
}

for (const [label, busy] of [
  ["Look up", /Looking up/],
  ["Approve", /Approving/],
  ["Deny", /Denying/],
] as const) {
  // SLOW(>=2s): Open the machine login page and, for decisions, look up the credential first.
  test(`Machine login ${label} keeps keyboard focus during its request`, async ({ page }) => {
    await setMachineLogins([{ code: "WXYZ-4321", record: pendingMachineLogin() }]);
    await page.goto("/credentials/machine");
    const code = page.getByLabel("Code shown on the machine");
    await code.fill("wxyz4321");
    await expect(code, `${label}: machine code is normalized`).toHaveValue("WXYZ-4321");
    if (label !== "Look up") await button(page, "Look up").press("Enter");
    const url =
      label === "Look up"
        ? /\/api\/v1\/credential-requests\/machine-lookup$/
        : new RegExp(`/api/v1/credential-requests/${machineRecord}/${label.toLowerCase()}$`);
    await checkPress(button(page, label), `Machine login ${label}`, busy, "POST", url);
  });
}

test("Expired credential Dismiss keeps keyboard focus during dismissal", async ({ page }) => {
  const record = "record-retired";
  await setPendingCredentialRequests([
    expiredCredentialRequest(
      {
        approve_url: `https://secrets.internal.example/approve/${record}`,
        approver: "alice",
        dispatch_scopes: null,
        identifiers: ["RETIRED_API_KEY"],
        kind: "agent_secret",
        reason: "",
        record_id: record,
        requested_at: new Date(Date.now() - 7_200_000).toISOString(),
        session: { enrollment: null, request: null },
      },
      new Date(Date.now() - 3_600_000).toISOString()
    ),
  ]);
  await page.goto("/");
  await checkPress(
    button(page, "Dismiss expired secret request RETIRED_API_KEY"),
    "Expired credential Dismiss",
    /Dismissing/,
    "POST",
    new RegExp(`/api/v1/credential-requests/${record}/dismiss$`)
  );
});

for (const label of ["Save", "What changed?", "Name toolbar opener"] as const) {
  // SLOW(>=2s): Load the live document and open its naming dialog.
  test(`Version ${label} keeps keyboard focus while naming a version`, async ({ page }) => {
    const issue = await seedIssue("Version names", "Use SQLite.\n");
    await page.goto(`/issues/${issue.key}/spec`);
    const name = button(page, "Name version");
    const dialog = page.getByRole("dialog", { name: "Name this version" });
    const box = dialog.getByRole("textbox", { name: "What changed?" });
    const save = button(dialog, "Save");
    const fill = async () => {
      await expect(box, `${label}: Name opens the dialog on What changed?`).toBeFocused();
      await box.fill("Recorded the storage choice");
    };
    if (label === "Name toolbar opener") {
      await checkOpener({
        opener: name,
        dialog,
        submit: async () => {
          await fill();
          await save.press("Enter");
        },
        label,
        busy: /Naming/,
        method: "POST",
        url: versions,
        closeWithEscape: true,
      });
    } else {
      await name.press("Enter");
      await fill();
      await checkPress(
        label === "Save" ? save : box,
        `Version ${label}`,
        /Saving/,
        "POST",
        versions,
        label === "Save" ? {} : { busyIn: button(dialog, "Saving…") }
      );
    }
  });
}

// SLOW(>=2s): Open a live issue document whose text read is deliberately refused.
test("Rebuild from the latest version keeps keyboard focus while rebuilding", async ({ page }) => {
  const issue = await seedIssue("Rebuild document", "The original text.\n");
  await page.route(/\/api\/v1\/artifacts\/[^/]+\/text$/, (route) =>
    route.request().method() === "GET"
      ? route.fulfill({
          json: { code: "DOCUMENT_UNLOADABLE", error: "The history cannot load." },
          status: 409,
        })
      : route.fallback()
  );
  page.on("dialog", (dialog) => void dialog.accept());
  await page.goto(`/issues/${issue.key}/spec`);
  await checkPress(
    button(page, "Rebuild from the latest version"),
    "Rebuild",
    /Rebuilding/,
    "POST",
    /\/api\/v1\/artifacts\/[^/]+\/rebuild$/
  );
});

for (const label of ["Reason box", "Request changes opener"] as const) {
  // SLOW(>=2s): Seed an approval request and draw its review dialog on the issue page.
  test(`Approval ${label} keeps keyboard focus while requesting changes`, async ({ page }) => {
    const issue = await seedIssue("Design gate", "The plan.\n");
    const artifact = issue.primary_artifact_id;
    if (!artifact) throw new Error(`${label}: issue needs a primary artifact`);
    await requestApproval(artifact, {}, agent);
    await page.goto(`/issues/${issue.key}`);
    const dialog = page.getByRole("dialog", { name: "Request changes" });
    const opener = button(page, "Request changes");
    const reason = dialog.getByLabel("Reason");
    const url = new RegExp(`/api/v1/artifacts/${artifact}/reviews$`);
    if (label === "Request changes opener") {
      await checkOpener({
        opener,
        dialog,
        submit: async () => {
          await reason.fill("Name the rollback path.");
          await reason.press(modEnter);
        },
        label,
        busy: /Submitting/,
        method: "POST",
        url,
        closeWithEscape: true,
      });
    } else {
      await opener.press("Enter");
      await reason.fill("Name the rollback path.");
      await checkPress(reason, label, /Submitting/, "POST", url, {
        busyIn: button(dialog, "Submitting…"),
        key: modEnter,
      });
    }
  });
}

for (const label of ["Close issue", "Reopen issue", "Status select", "Release", "Pin"] as const) {
  // SLOW(>=2s): Open a seeded issue in the status or claim state that offers the control.
  test(`${label} keeps keyboard focus during its issue write`, async ({ page }) => {
    const issue = await seedIssue("Issue state controls");
    if (label === "Reopen issue") await changeIssueStatus(issue.key, { status: "done" });
    if (label === "Release") {
      const id = "e2e-claim-holder";
      const token = await mintAgentToken("claim-e2e", "alice");
      await setLiveSessions([{ session_id: id, title: "Implementer" }]);
      await claimIssue(issue.key, {
        actor: { id, kind: "session", origin: { session_title: "Implementer" } },
        as: "agent",
        token,
      });
    }
    await page.goto(`/issues/${issue.key}`);
    if (label === "Status select") {
      await checkListPick(
        listTrigger(page.getByTestId("issue-state"), "Status"),
        "In progress",
        label,
        /Saving/,
        "PATCH",
        issueURL(issue.key),
        { busyIn: page.getByRole("status").filter({ hasText: "Saving…" }) }
      );
    } else if (label === "Release") {
      await checkPress(
        button(page, `Release the claim on ${issue.key}`),
        label,
        /Releasing/,
        "DELETE",
        issueURL(issue.key, "/claim")
      );
    } else if (label === "Pin") {
      await checkPress(
        button(page, "Pin issue"),
        label,
        /Pinning/,
        "PUT",
        new RegExp(`/api/v1/me/issues/${issue.key}/state$`),
        { busyIn: "description" }
      );
    } else {
      await checkPress(
        button(page, label),
        label,
        label === "Close issue" ? /Closing/ : /Reopening/,
        "PATCH",
        issueURL(issue.key)
      );
    }
  });
}

for (const label of ["Title box", "Spec box", "Create anyway"] as const) {
  // SLOW(>=2s): Load the issue creation dialog and, for Create anyway, get a real duplicate notice.
  test(`Create issue ${label} keeps keyboard focus during creation`, async ({ page }) => {
    const subject = "Astrolabe drift spoils the mooring calibration of the quadrant bezel";
    if (label === "Create anyway")
      await seedIssue(subject, "The astrolabe drifts during calibration.\n");
    else await createProject({ key: "CORE", name: "Core" });
    await page.goto("/");
    await expect(
      page.getByRole("heading", { name: "Inbox" }),
      `${label}: Inbox loads`
    ).toBeVisible();
    await page.keyboard.press("c");
    const dialog = page.getByRole("dialog", { name: "Create issue" });
    const title = dialog.getByRole("textbox", { name: "Title" });
    await expect(title, `${label}: creation dialog opens on Title`).toBeFocused();
    await title.fill(label === "Create anyway" ? subject : "New replay tool");
    const spec = dialog.getByRole("textbox", { name: "Spec (optional)" });
    if (label === "Spec box") await spec.fill("Check the replay window.\n");
    if (label === "Create anyway") {
      await title.press("Enter");
      await expect(
        dialog.getByRole("alert"),
        "Create anyway: duplicate notice lists the existing issue"
      ).toContainText(subject);
    }
    const field = label === "Title box" ? title : label === "Spec box" ? spec : undefined;
    await checkPress(
      field ?? button(dialog, label),
      `Create issue ${label}`,
      /Creating/,
      "POST",
      /\/api\/v1\/issues$/,
      field !== undefined
        ? { busyIn: button(dialog, "Creating…"), key: label === "Spec box" ? modEnter : "Enter" }
        : {
            inspect: () =>
              expect
                .soft(
                  dialog.getByRole("alert"),
                  "Create anyway: duplicate notice remains while its write runs"
                )
                .toContainText(subject, { timeout: 1000 }),
          }
    );
  });
}

for (const label of ["Move them with it", "Unlink them"] as const) {
  // SLOW(>=2s): Seed a parent and child and let the status dialog's dry runs finish.
  test(`Parent status choice ${label} keeps keyboard focus during the move`, async ({ page }) => {
    const parent = await seedIssue("Parent of the status move");
    const child = await createIssue({
      parent: parent.key,
      project: "CORE",
      title: "Child of the status move",
    });
    await patchIssue(parent.key, { status: "in_progress" });
    await patchIssue(child.key, { status: "todo" });
    await page.goto(`/issues/${parent.key}`);
    await button(page, "Close issue").press("Enter");
    const dialog = page.getByRole("dialog", { name: new RegExp(`^Move ${parent.key} to `) });
    const choice = button(dialog, label);
    await expect(choice, `${label}: dry run leaves the choice ready`).toBeEnabled();
    await checkPress(choice, label, /Saving/, "POST", issueURL(parent.key, "/status-change"), {
      matches: (request) => request.postDataJSON().dry_run !== true,
    });
  });
}

async function seedAsk(
  options: readonly { label: string }[] = [{ label: "Ship" }, { label: "Hold" }]
) {
  await setLiveSessions([THREAD_SESSION]);
  const issue = await seedIssue("Lease handover");
  const ask = await createAsk(
    issue.key,
    {
      options: [...options],
      question: "Ship the lease handover?",
    },
    asSession()
  );
  return { ask, issue };
}

for (const label of ["Ask back instead", "answer box", "Ship option", "Other option"] as const) {
  // SLOW(>=2s): Open the seeded question in the Inbox reading pane.
  test(`Inbox ${label} keeps keyboard focus during its write`, async ({ page }) => {
    const askBack = label === "Ask back instead";
    const { ask, issue } = await seedAsk(askBack ? [] : undefined);
    await page.goto("/");
    const card = await askCard(page, ask.id);
    const field = card.getByLabel("Your answer");
    const ship = card.getByRole("radio", { exact: true, name: "Ship" });
    const other = card.getByRole("radio", { exact: true, name: "Other" });
    let control = button(card, label);
    const options: PressOptions = {};
    if (askBack) {
      await field.fill("How does this fit our release plan?");
      await button(card, "Answer").press("Enter");
      await expect(
        button(card, "Ask back instead"),
        `${label}: confirmation is open`
      ).toBeFocused();
    } else if (label === "Other option") {
      await other.check();
      await field.fill("Next Tuesday.");
      control = other;
      options.busyIn = button(card, "Answering…");
    } else {
      await ship.check();
      if (label === "answer box") {
        await field.fill("Ship it on Friday.");
        control = field;
        options.key = modEnter;
        options.busyIn = button(card, "Answering…");
      } else if (label === "Ship option") {
        control = ship;
        options.busyIn = button(card, "Answering…");
      }
    }
    await checkPress(
      control,
      label,
      askBack ? /Sending/ : /Answering/,
      "POST",
      askBack ? issueURL(issue.key, "/comments") : new RegExp(`/api/v1/asks/${ask.id}/answer$`),
      options
    );
  });
}

for (const label of ["Decline", "decline note box"] as const) {
  // SLOW(>=2s): Open the Inbox question and its decline dialog with the note field focused.
  test(`${label} keeps keyboard focus while declining an ask`, async ({ page }) => {
    const { ask } = await seedAsk();
    await page.goto("/");
    const card = await askCard(page, ask.id);
    await button(card, "More actions").press("Enter");
    await page.getByRole("menuitem", { name: "Decline to answer" }).press("Enter");
    const dialog = page.getByRole("dialog", { name: "Decline to answer" });
    const note = dialog.getByLabel("Note (optional)");
    await expect(note, `${label}: dialog opens on the note field`).toBeFocused();
    await note.fill("Not mine to decide.");
    await checkPress(
      label === "Decline" ? button(dialog, "Decline to answer") : note,
      label,
      /Declining/,
      "POST",
      new RegExp(`/api/v1/asks/${ask.id}/decline$`),
      label === "Decline" ? {} : { busyIn: button(dialog, "Declining…"), key: modEnter }
    );
  });
}

for (const label of ["Reply box"] as const) {
  // SLOW(>=2s): Seed and open a settled question with a reply thread in the Inbox.
  test(`${label} keeps keyboard focus while replying to a settled ask`, async ({ page }) => {
    await setLiveSessions([THREAD_SESSION]);
    const issue = await seedIssue("Window size");
    await patchIssue(issue.key, { assignee: "bob" });
    const id = await seedAskThread(
      issue.key,
      "Which window does the mirror replay?",
      "The last hour."
    );
    await page.goto("/");
    await selectRow(page, replyRowId(id));
    const thread = inboxPane(page).getByTestId(`thread-${id}`);
    const box = thread.getByRole("textbox", { name: "Reply" });
    await box.fill("The last hour is right.");
    await checkPress(box, label, /Replying/, "POST", issueURL(issue.key, "/comments"), {
      busyIn: button(thread, "Replying…"),
      key: modEnter,
    });
  });
}

// SLOW(>=2s): Seed a read thread and open the Inbox drawer from Settings.
test("Thread card Mark read keeps keyboard focus during its write", async ({ page }) => {
  await setLiveSessions([THREAD_SESSION]);
  const issue = await seedIssue("Replay budget");
  const head = await createComment(issue.key, { body: "How far back does a replay go?" });
  const reply = await createComment(
    issue.key,
    { body: "One hour.", reply_to: head.id },
    asSession()
  );
  await markThreadRead(head.id, reply.created_at);
  await page.goto("/settings");
  await openInboxDrawer(page);
  const card = drawer(page).locator("[data-inbox-thread-card]");
  await expect(card, "Mark read: one seeded thread card").toHaveCount(1);
  await checkPress(
    button(card, "Mark read"),
    "Mark read",
    /Marking read/,
    "PUT",
    new RegExp(`/api/v1/me/threads/${head.id}/read$`)
  );
});

// SLOW(>=2s): Open the Snoozed band and the snoozed question's reading pane.
test("Un-snooze keeps keyboard focus during its write", async ({ page }) => {
  const { ask, issue } = await seedAsk();
  await snoozeAsk(ask.id, new Date(Date.now() + 24 * 3600_000).toISOString());
  await page.goto("/");
  await button(page, /^Snoozed \(1\)/).press("Enter");
  await expect(inboxRow(page, ask.id), "Un-snooze: Snoozed contains the seeded ask").toBeVisible();
  const head = await askControls(page, ask.id);
  await checkPress(
    button(head, new RegExp(`^Un-snooze ${issue.key}`)),
    "Un-snooze",
    /Un-snoozing/,
    "DELETE",
    new RegExp(`/api/v1/me/asks/${ask.id}/snooze$`)
  );
});

// SLOW(>=2s): Seed the unassigned question and open it in the Everyone view.
test("Assign to me keeps keyboard focus during assignment", async ({ page }) => {
  const { ask, issue } = await seedAsk();
  await sql(`UPDATE asks SET asked_of = '' WHERE id = ${sqlLiteral(ask.id)}`);
  await page.goto("/?assignee=everyone");
  await checkPress(
    button(await askControls(page, ask.id), `Assign ${issue.key} to me`),
    "Assign to me",
    /Assigning/,
    "PATCH",
    issueURL(issue.key)
  );
});

for (const label of ["Unfollow", "Unsubscribe"] as const) {
  // SLOW(>=2s): Resolve the question's recipients before opening its confirmation.
  test(`${label} keeps keyboard focus while its confirmation writes`, async ({ page }) => {
    const issue = await seedIssue("Who hears the answer");
    const author = "e2e-follow-asker";
    const recipient = "e2e-follow-recipient";
    const follow = label === "Unfollow";
    const ask = await createAsk(
      issue.key,
      {
        options: [{ label: "Ship" }, { label: "Hold" }],
        question: "Ship it?",
      },
      { actor: { id: author, kind: "session" }, as: "agent" }
    );
    await setLiveSessions([
      { session_id: author, title: "Asker" },
      { session_id: recipient, title: "Recipient" },
    ]);
    if (follow) {
      await createComment(
        issue.key,
        { ask_id: ask.id, body: "The tests are green." },
        { actor: { id: recipient, kind: "session" }, as: "agent" }
      );
    } else {
      await setInterests([
        { session_id: recipient, topics: [`notifications.dispatch.issue.${issue.key}.>`] },
      ]);
    }
    await page.goto("/");
    const card = await askCard(page, ask.id);
    const recipients = await openAskRecipients(card);
    await expect(recipients, `${label}: the recipient and asker are listed`).toContainText(
      "Reaches 2"
    );
    const source = follow
      ? recipients.getByRole("listitem").filter({ has: page.locator(`[title="${recipient}"]`) })
      : recipients.getByRole("list", { name: "Via issue subscription" });
    const dialog = page.getByRole("dialog", { name: label });
    await checkOpener({
      opener: button(source, label),
      dialog,
      submit: () => button(dialog, "Confirm").press("Enter"),
      label,
      busy: follow ? /Unfollowing/ : /Requesting/,
      method: "DELETE",
      url: follow
        ? new RegExp(`/api/v1/asks/${ask.id}/followers/${recipient}$`)
        : new RegExp(`/api/v2/issues/${issue.key}/subscribers/${recipient}$`),
    });
  });
}

// SLOW(>=2s): The real conversation records a failed mention before it offers Retry.
test("Mention delivery Retry keeps keyboard focus while retrying", async ({ page }) => {
  const worker = { ...plannerSession, capabilities: ["steer"], session_id: "B", title: "Worker" };
  await setLiveSessions([worker]);
  const issue = await seedIssue("Offline mention");
  await page.goto(`/issues/${issue.key}/conversation`);
  const composer = page.getByRole("form", { name: "Comment composer" });
  await pickReference(composer.getByLabel("Comment"), "@", worker.title);
  await setSessionSendStatus(worker.session_id, 404);
  await button(composer, "Send").press("Enter");
  const deliveries = page.getByRole("list", { name: "Mention deliveries" });
  await expect(deliveries, "Delivery Retry: mention delivery failed").toContainText("failed");
  await checkPress(
    button(deliveries, "Retry"),
    "Mention delivery Retry",
    /Retrying/,
    "POST",
    /\/api\/v1\/comments\/[^/]+\/deliveries$/
  );
});

for (const [label, field] of [
  ["Send", false],
  ["message box", true],
] as const) {
  // SLOW(>=2s): Open the new issue page with an existing session thread and composer.
  test(`Issue thread ${label} keeps keyboard focus while sending`, async ({ page }) => {
    await setLiveSessions([plannerSession]);
    const issue = await seedIssue("Message thread");
    const root = await createMessage(
      issue.key,
      {
        body: "Planner root message.",
        delivery: "aside",
        target: `session:${plannerSession.session_id}`,
      },
      agent
    );
    await withIssuePage(page.context(), "alice");
    await page.goto(`/issues/${issue.key}/threads/${root.id}`);
    const foot = page.locator('[data-thread-box="foot"]');
    const box = foot.getByRole("textbox");
    await box.fill("The replay is complete.");
    await checkPress(
      field ? box : button(foot, "Send"),
      label,
      /Sending/,
      "POST",
      issueURL(issue.key, "/messages"),
      field ? { busyIn: button(foot, "Sending…"), key: modEnter } : {}
    );
  });
}

for (const scope of [
  "Act as you",
  "Approve and control credentials",
  "Set P0",
  "Read only",
] as const) {
  test(`New token ${scope} scope keeps keyboard focus while minting`, async ({ page }) => {
    await page.goto("/settings");
    await button(page, "New token").click();
    const dialog = page.getByRole("dialog", { name: "New token" });
    await dialog.getByLabel("Label", { exact: true }).fill("Replay reader");
    const box = dialog.getByRole("checkbox", { exact: true, name: `${scope} (new token)` });
    await checkPress(
      box,
      `${scope} scope`,
      /Creating token/,
      "POST",
      /\/api\/v1\/me\/agent-tokens$/,
      { busyIn: button(dialog, "Creating token…") }
    );
  });
}

const mints = /\/api\/v1\/me\/agent-tokens$/;

async function openNewToken(page: Page): Promise<Locator> {
  await page.goto("/settings");
  await button(page, "New token").click();
  const dialog = page.getByRole("dialog", { name: "New token" });
  await dialog.getByLabel("Label", { exact: true }).fill("Replay reader");
  return dialog;
}

test("New token expiry choice keeps keyboard focus while minting", async ({ page }) => {
  const dialog = await openNewToken(page);
  const choice = dialog.getByRole("radio", { exact: true, name: "90 days" });
  await expect(choice, "Expiry choice: 90 days is the checked choice").toBeChecked();
  await checkPress(choice, "Expiry choice", /Creating token/, "POST", mints, {
    busyIn: button(dialog, "Creating token…"),
    inspect: async () => {
      await page.keyboard.press("ArrowRight");
      await afterPress(page);
      await expect(
        dialog.getByRole("radio", { checked: true }),
        "Expiry choice: ArrowRight while minting changes no choice"
      ).toHaveAccessibleName("90 days");
      await dialog.getByRole("radio", { exact: true, name: "366 days" }).focus();
      await page.keyboard.press("Space");
      await afterPress(page);
      await expect(
        dialog.getByRole("radio", { checked: true }),
        "Expiry choice: Space on another choice while minting changes no choice"
      ).toHaveAccessibleName("90 days");
    },
  });
});

test("New token Expiry date box keeps keyboard focus while minting", async ({ page }) => {
  const dialog = await openNewToken(page);
  await dialog.getByText("A date…", { exact: true }).click();
  const date = dialog.getByLabel("Expiry date", { exact: true });
  const at = new Date(Date.now() + 10 * 24 * 3_600_000);
  const picked = [
    at.getFullYear(),
    String(at.getMonth() + 1).padStart(2, "0"),
    String(at.getDate()).padStart(2, "0"),
  ].join("-");
  await date.fill(picked);
  await checkPress(date, "Expiry date", /Creating token/, "POST", mints, {
    busyIn: button(dialog, "Creating token…"),
    inspect: async () => {
      await page.keyboard.type("01012030");
      await afterPress(page);
      await expect(date, "Expiry date: typing while minting leaves the date").toHaveValue(picked);
      await expect(date, "Expiry date: read-only while minting").toHaveJSProperty("readOnly", true);
    },
  });
});

test("Edit token Save keeps keyboard focus and says it is busy while saving", async ({ page }) => {
  const label = "Held reader";
  await mintAgentToken(label, "alice");
  await page.goto("/settings");
  await button(page, `Edit ${label}`).click();
  const edit = page.getByRole("dialog", { name: `Edit ${label}` });
  const approve = edit.getByRole("checkbox", {
    exact: true,
    name: `Approve and control credentials (${label})`,
  });
  await expect(approve, "Edit token Save: the minted token holds Approve").toBeChecked();
  await approve.uncheck();
  await checkPress(
    button(edit, "Save"),
    "Edit token Save",
    /Saving/,
    "PATCH",
    /\/api\/v1\/me\/agent-tokens\/[^/]+$/
  );
});

for (const label of ["Keep", "Send change", "Kept Send change"] as const) {
  // SLOW(>=2s): Write the decision into the spec, wait for its read, and draw the review card.
  test(`Decision ${label} keeps keyboard focus during its write`, async ({ page }) => {
    const issue = await seedIssue(
      "Decision records",
      "Notices are lost today.\n\nStore each notice.\n"
    );
    const artifact = issue.primary_artifact_id;
    if (!artifact) throw new Error(`${label}: issue needs a primary artifact`);
    const id = await blockId(artifact, "Store each notice.");
    await editArtifact(
      artifact,
      {
        ops: [
          {
            after: "end",
            markdown: `## Decisions\n\n:::decision{#d-store shaped="dispatch://${issue.key}/spec#b-${id}"}\n### Store notices in a table\n\nChosen for the simplest storage.\n:::`,
            op: "insert",
          },
        ],
      },
      agent
    );
    await expect
      .poll(
        async () =>
          ((await getIssueDecisions(issue.key)).entries ?? []).some(
            (entry) => entry.document?.block_id === "d-store" && entry.waiting_review
          ),
        { message: `${label}: the decision waits for review` }
      )
      .toBe(true);
    await page.goto(`/issues/${issue.key}/decisions`);
    const waiting = page.getByRole("region", { name: "Waiting for your review" });
    if (label === "Keep") {
      await checkPress(
        button(waiting, label),
        label,
        /Keeping/,
        "POST",
        /\/api\/v1\/artifacts\/[^/]+\/blocks\/[^/]+\/keep$/
      );
    } else {
      await button(waiting, "Change").press("Enter");
      const composer = page.getByRole("form", { name: "Change Store notices in a table" });
      await composer.getByRole("textbox").fill("Measure the file store first.");
      if (label === "Send change") {
        await checkPress(
          button(composer, label),
          label,
          /Sending/,
          "POST",
          issueURL(issue.key, "/comments")
        );
      } else {
        await page.clock.install();
        const comments = issueURL(issue.key, "/comments");
        let attempts = 0;
        const disconnected = async (route: Route) => {
          if (route.request().method() !== "POST") return route.fallback();
          attempts += 1;
          await route.abort("internetdisconnected");
        };
        await page.route(comments, disconnected);
        await untilRoutesSeeRequests(page);
        page.on("dialog", (dialog) => void dialog.accept());
        await button(composer, "Send change").press("Enter");
        await expect.poll(() => attempts).toBeGreaterThan(0);
        await page.clock.fastForward(KEPT_SEND_RESUME_MS + 1_000);
        await expect
          .poll(() => keptAges(page))
          .toEqual([{ age: expect.any(Number), status: "late" }]);
        expect((await keptAges(page))[0]?.age).toBeGreaterThan(KEPT_SEND_RESUME_MS);
        await page.reload();
        const keptSend = button(waiting, "Send change");
        await expect(keptSend).toBeVisible();
        await expect(composer).toHaveCount(0);
        await page.unroute(comments, disconnected);

        const read = await holdRequests(
          page,
          "GET",
          new RegExp(`/api/v1/artifacts/${artifact}/text$`)
        );
        const write = await holdRequests(page, "POST", comments);
        try {
          const original = await captureControl(keptSend, label);
          await pressHeld(page, keptSend, read, { label, busy: /Sending/ });
          expect(write.count(), "the kept Change waits for its anchor read").toBe(0);
          await read.release();
          await expect.poll(write.count).toBe(1);
          await expect.poll(() => original.evaluate((node) => node.isConnected)).toBe(false);
          await expectFocus(button(waiting, "Change"), {
            message: "removal hands focus back to Change",
            timeout: 15_000,
          });
          await write.release();
          await expect(composer).toHaveCount(0);
          await expectFocus(button(waiting, "Change"), {
            message: "the answer leaves focus on Change",
            timeout: 15_000,
          });
        } finally {
          await read.release();
          await write.release();
        }
      }
    }
  });
}

async function issuePageChange(page: Page) {
  const id = "r-store";
  const issue = await seedIssue(
    "Issue-page decision records",
    `Notices are lost today.\n\n:::requirement{#${id}}\nStore each notice.\n:::\n`
  );
  const artifact = issue.primary_artifact_id;
  if (!artifact) throw new Error("Issue-page Change needs a primary artifact");
  await editArtifact(
    artifact,
    {
      ops: [
        {
          after: "end",
          markdown: `## Decisions\n\n:::decision{#d-store shaped="dispatch://${issue.key}/spec#b-${id}"}\n### Store notices in a table\n\nChosen for the simplest storage.\n:::`,
          op: "insert",
        },
      ],
    },
    agent
  );
  await expect
    .poll(
      async () =>
        ((await getIssueDecisions(issue.key)).entries ?? []).some(
          (entry) => entry.document?.block_id === "d-store" && entry.waiting_review
        ),
      { message: "Issue-page Change: the decision waits for review" }
    )
    .toBe(true);
  await withIssuePage(page.context(), "alice");
  await openPreset(page, issue.key, "decisions");
  const row = nodeRow(page, blockNodeId((await getArtifact(artifact)).slug, "d-store"));
  await expect(row, "the new issue page draws the seeded decision once").toHaveCount(1);
  await expect(row).toHaveAttribute("data-node-state", "waiting_review");
  await button(row, "Change").press("Enter");
  const composer = row.getByRole("form", { name: "Change Store notices in a table" });
  const words = "Measure the file store first.";
  await composer.getByRole("textbox").fill(words);
  return { artifact, composer, issue, row, words };
}

// SLOW(>=2s): Interrupt a real Change, reload past its resume window, then hold its anchor read and write.
test("Issue-page Kept Send change keeps focus through removal", async ({ page }) => {
  await page.clock.install();
  const { artifact, composer, issue, row, words } = await issuePageChange(page);
  const path = `/api/v1/issues/${issue.key}/comments`;
  const posts = watchWrites(page, "POST", path);
  const network = await outage(page, `**${path}`, "POST");
  await untilRoutesSeeRequests(page);
  page.on("dialog", (dialog) => void dialog.accept());
  await button(composer, "Send change").press("Enter");
  await expect.poll(() => posts.length).toBeGreaterThan(0);
  await page.clock.fastForward(KEPT_SEND_RESUME_MS + 1_000);
  await expect.poll(() => keptAges(page)).toEqual([{ age: expect.any(Number), status: "late" }]);
  expect((await keptAges(page))[0]?.age).toBeGreaterThan(KEPT_SEND_RESUME_MS);
  await page.reload();
  await expect(row).toHaveCount(1);
  await expect(row.getByText(ANSWER_LINES.change_not_confirmed, { exact: true })).toBeVisible();
  const keptSend = button(row, "Send change");
  await expect(keptSend).toBeVisible();
  await expect(composer).toHaveCount(0);
  network.end();

  const read = await holdRequests(page, "GET", new RegExp(`/api/v1/artifacts/${artifact}/text$`));
  const write = await holdRequests(page, "POST", issueURL(issue.key, "/comments"));
  const attempts = posts.length;
  try {
    const original = await captureControl(keptSend, "Issue-page Kept Send change");
    await pressHeld(page, keptSend, read, {
      label: "Issue-page Kept Send change",
      busy: /Sending/,
    });
    expect(write.count(), "the kept Change waits for its anchor read").toBe(0);
    await read.release();
    await expect.poll(write.count).toBe(1);
    await expect.poll(() => original.evaluate((node) => node.isConnected)).toBe(false);
    await expectFocus(row, {
      message: "removing the kept Send hands focus to its decision row",
      timeout: 15_000,
    });
    await write.release();
    await expect.poll(() => keptWrites(page)).toBe(0);
    await expect
      .poll(async () => (await listComments(issue.key)).filter((comment) => comment.body === words))
      .toHaveLength(1);
    await expect(row).toHaveAttribute("data-node-state", "change_requested");
    await expectFocus(row, {
      message: "the answer leaves focus on the same decision",
      timeout: 15_000,
    });
    expect(posts.slice(attempts), "the kept Send makes one new comment request").toEqual([
      { input: expect.objectContaining({ body: words }), key: expect.any(String) },
    ]);
    expect(posts[attempts]?.key, "Send is new, not a replay").not.toBe(posts[0]?.key);
  } finally {
    await read.release();
    await write.release();
  }
});

// SLOW(>=2s): A second tab holds a real sign-out while Change queues; reload past the resume window before releasing it.
test("Issue-page Kept Retry hands focus to its decision row", async ({ page }) => {
  await page.clock.install();
  const { composer, issue, row, words } = await issuePageChange(page);
  const path = `/api/v1/issues/${issue.key}/comments`;
  const posts = watchWrites(page, "POST", path);
  const sockets: Socket[] = [];
  const silent = createServer((socket) => sockets.push(socket));
  const listening = Promise.withResolvers<void>();
  silent.listen(0, "127.0.0.1", listening.resolve);
  await listening.promise;
  const { port } = silent.address() as AddressInfo;
  const signingOut = await page.context().newPage();
  try {
    signingOut.on("dialog", (dialog) => void dialog.accept());
    const sent = Promise.withResolvers<void>();
    await signingOut.route("**/auth/logout", async (route) => {
      sent.resolve();
      await route.continue({ url: `http://127.0.0.1:${port}/auth/logout` });
    });
    await signingOut.goto("/");
    const heldForSignOut = page.evaluate(async () => {
      const held = Promise.withResolvers<void>();
      const channel = new BroadcastChannel("dispatch-sign-in");
      channel.addEventListener("message", (event: MessageEvent<unknown>) => {
        if (
          typeof event.data === "object" &&
          event.data !== null &&
          "signingOut" in event.data &&
          event.data.signingOut === "alice"
        ) {
          channel.close();
          held.resolve();
        }
      });
      await held.promise;
    });
    await button(signingOut, "Sign out").press("Enter");
    await sent.promise;
    await heldForSignOut;
    await page.bringToFront();
    page.on("dialog", (dialog) => void dialog.accept());
    await button(composer, "Send change").press("Enter");
    await expect
      .poll(() => keptAges(page))
      .toEqual([{ age: expect.any(Number), status: "queued" }]);
    const queued = Object.values(await tabEntries(page, "dispatch.write:"))
      .map((json): KeptWrite => JSON.parse(json))
      .filter((kept) => kept.presentation !== "quiet");
    expect(queued, "the real Change is kept without ever sending its request").toEqual([
      expect.objectContaining({
        key: expect.any(String),
        request: expect.objectContaining({ body: expect.objectContaining({ body: words }), path }),
        sent: false,
        state: { status: "queued" },
      }),
    ]);
    expect(posts, "another tab's sign-out holds the Change before its first POST").toEqual([]);
    await page.clock.fastForward(KEPT_SEND_RESUME_MS + 1_000);
    await expect
      .poll(() => keptAges(page))
      .toEqual([{ age: expect.any(Number), status: "queued" }]);
    expect((await keptAges(page))[0]?.age).toBeGreaterThan(KEPT_SEND_RESUME_MS);
    await page.reload();
    await expect(row).toHaveCount(1);
    await expect(row.getByText(ANSWER_LINES.change_interrupted, { exact: true })).toBeVisible();
    const keptRetry = button(row, "Retry");
    await expect(keptRetry).toBeVisible();
    await expect(composer).toHaveCount(0);
    expect(posts, "the reload does not send the old queued Change on its own").toEqual([]);

    const write = await holdRequests(page, "POST", issueURL(issue.key, "/comments"));
    try {
      await signingOut.close();
      await page.bringToFront();
      const original = await captureControl(keptRetry, "Issue-page Kept Retry");
      await original.focus();
      await page.keyboard.press("Enter");
      await afterPress(page);
      await expect.poll(() => original.evaluate((node) => node.isConnected)).toBe(false);
      await expectFocus(row, {
        message: "Retry's press-time removal hands focus to its decision row",
        timeout: 15_000,
      });
      await runClockUntil(page, expect.poll(write.count).toBe(1), 1_000);
      await expectFocus(row, {
        message: "the decision row keeps focus while Retry's request is out",
        timeout: 15_000,
      });
      expect(posts, "Retry sends the kept request once, under its original key").toEqual([
        { input: expect.objectContaining({ body: words }), key: queued[0]?.key },
      ]);
      await write.release();
      await expect.poll(() => keptWrites(page)).toBe(0);
      await expect
        .poll(async () =>
          (await listComments(issue.key)).filter((comment) => comment.body === words)
        )
        .toHaveLength(1);
      await expect(row).toHaveAttribute("data-node-state", "change_requested");
      await expectFocus(row, {
        message: "the confirmed Retry leaves focus on its decision row",
        timeout: 15_000,
      });
      expect(posts, "the never-sent Change is not posted twice").toHaveLength(1);
    } finally {
      await write.release();
    }
  } finally {
    await signingOut.close();
    for (const socket of sockets) socket.destroy();
    silent.close();
  }
});

// SLOW(>=2s): Seed enough dismissed threads to make a second page.
test("Dismissed Show more keeps keyboard focus while loading the next page", async ({ page }) => {
  await setLiveSessions([THREAD_SESSION]);
  const issue = await seedIssue("Mirror retries");
  await seedBulkReplyThreads({
    count: INBOX_DISMISSED_PAGE + 1,
    issueKey: issue.key,
    prefix: "Mirror",
  });
  await sql(
    `UPDATE user_threads SET dismissed_at = now() WHERE issue_key = ${sqlLiteral(issue.key)}`
  );
  await page.addInitScript(() => {
    const note = (kind: string, event: Event) => {
      const target = event.target;
      if (!(target instanceof Element) || !target.closest('[data-inbox-show-more="done"]')) {
        return;
      }
      if (event instanceof KeyboardEvent && event.key !== "Enter") return;
      const marks = document.documentElement.dataset;
      marks.showMorePresses = `${marks.showMorePresses ?? ""}${kind}:${event.isTrusted} `;
    };
    document.addEventListener("keydown", (event) => note("keydown", event), true);
    document.addEventListener("click", (event) => note("click", event), true);
  });
  const label = "Dismissed Show more";
  const pressesNow = () =>
    page.evaluate(() => (document.documentElement.dataset.showMorePresses ?? "").trim());
  const gate = Promise.withResolvers<void>();
  const reads: string[] = [];
  const holdRead = async (route: Route) => {
    const request = route.request();
    if (request.method() === "GET" && new URL(request.url()).searchParams.has("cursor")) {
      reads.push(await pressesNow());
      await gate.promise;
    }
    await route.fallback();
  };
  await page.route(/\/api\/v1\/me\/replies(?:\?|$)/, holdRead);
  try {
    await page.goto("/?show=dismissed");
    const more = page.locator('[data-inbox-show-more="done"]');
    await expect(more, `${label}: the first page can load more`).toHaveText("Show more");
    const control = await captureControl(more, label);
    await control.evaluate((node) => {
      if (!(node instanceof HTMLElement)) throw new Error("Show more is not an HTML control");
      node.focus({ preventScroll: true });
    });
    await afterPress(page);
    expect(reads, `${label}: no next-page read starts before the press`).toEqual([]);
    expect(await pressesNow(), `${label}: no key or click before the press`).toBe("");
    await expect(more, `${label}: focus before the press`).toBeFocused();
    await expect(more, `${label}: enabled before the press`).toBeEnabled();
    await page.keyboard.press("Enter");
    await expect
      .poll(() => reads.length, { message: `${label}: the press sends one read` })
      .toBe(1);
    expect(reads[0], `${label}: the read follows the button's own key and click`).toBe(
      "keydown:true click:true"
    );
    await afterPress(page);
    await expectRetainedFocus(control, `${label} while its read runs`);
    await expectHeld(control, label, /Loading/);
    await page.keyboard.press("Enter");
    await afterPress(page);
    expect.soft(reads.length, `${label}: second press must not send another read`).toBe(1);
    await expectRetainedFocus(control, `${label} after its second press`);
  } finally {
    gate.resolve();
    await page.unroute(/\/api\/v1\/me\/replies(?:\?|$)/, holdRead);
  }
});

// SLOW(>=2s): The references query must reach its error state before it offers Retry.
test("Referenced by Retry keeps keyboard focus while reading references again", async ({
  page,
}) => {
  const issue = await seedIssue("Referenced issue");
  const url = /\/api\/v1\/references\?/;
  const refuse = async (route: Route) => {
    await route.fulfill({
      json: { code: "INTERNAL", error: "Could not read references." },
      status: 500,
    });
  };
  await page.route(url, refuse);
  await page.goto(`/issues/${issue.key}`);
  await openIssueDetails(page);
  await button(page, /^Referenced by/).press("Enter");
  await expect(
    page.getByText("Referenced by unavailable."),
    "Referenced by Retry: initial read failed"
  ).toBeVisible();
  await page.unroute(url, refuse);
  const panel = page.getByRole("region", { name: "Referenced by" });
  await checkPress(button(panel, "Retry"), "Referenced by Retry", /Retrying/, "GET", url);
});

// SLOW(>=2s): The issue's refresh must fail three times, 500 ms apart, before Retry shows.
test("Margin issue Retry keeps keyboard focus and says it is busy while retrying", async ({
  page,
}) => {
  const title = "Margin with no document";
  const issue = await seedIssue(title);
  await sql(
    `UPDATE artifacts SET is_primary = false WHERE issue_key = ${sqlLiteral(issue.key)} AND is_primary`
  );
  const read = new RegExp(`/api/v1/issues/${issue.key}(?:\\?.*)?$`);
  const issueRead = page.waitForResponse(
    (response) => response.request().method() === "GET" && read.test(response.url())
  );
  const live = Promise.withResolvers<void>();
  page.on("websocket", (socket) => {
    if (new URL(socket.url()).pathname !== "/ws/live") return;
    socket.on("framereceived", ({ payload }) => {
      const frame = JSON.parse(String(payload)) as { readonly type?: string };
      if (frame.type === "events_start") live.resolve();
    });
  });
  await page.goto(`/issues/${issue.key}`);
  const response = await issueRead;
  expect(response.status(), "Margin issue Retry: the initial issue read succeeds").toBe(200);
  const loaded = await response.json();
  expect(
    loaded.primary_artifact_id ?? "",
    "Margin issue Retry: the server returns no primary artifact id"
  ).toBe("");
  expect(
    loaded.artifacts ?? [],
    "Margin issue Retry: the issue has no visible primary artifact"
  ).not.toContainEqual(expect.objectContaining({ id: loaded.primary_artifact_id }));
  const readTitle = `${issue.key} · ${title} · Dispatch`;
  await expect(page, "Margin issue Retry: the issue page draws the issue it read").toHaveTitle(
    readTitle
  );
  const sheet = page.getByTestId("margin-sheet");
  await expect(sheet, "Margin issue Retry: the issue page draws its margin").toBeVisible();
  const refuse = async (route: Route) => {
    if (route.request().method() !== "GET") return route.fallback();
    await route.fulfill({ json: { code: "UNAVAILABLE", error: "Dispatch is down." }, status: 503 });
  };
  await page.route(read, refuse);
  await untilRoutesSeeRequests(page);
  await live.promise;
  await patchIssue(issue.key, { title: `${title}, renamed` });
  await expect(
    sheet.getByText("Could not load this issue's margin."),
    "Margin issue Retry: the refresh of the issue failed"
  ).toBeVisible();
  await expect(page, "Margin issue Retry: the page keeps the issue it read").toHaveTitle(readTitle);
  await page.unroute(read, refuse);
  await checkPress(button(sheet, "Retry"), "Margin issue Retry", /Retrying/, "GET", read);
});

test("Board Load more keeps keyboard focus and says it is busy while it reads the next page", async ({
  page,
}) => {
  await createProject({ key: "PAGE", name: "Board pages" });
  await sql(`
    insert into issues (key, project_key, number, title, status, created_by, rank)
    select 'PAGE-' || n, 'PAGE', n, 'Card ' || n, 'todo', '{"kind":"user","id":"alice"}',
           lpad(n::text, 7, '0')
      from generate_series(1, 52) n
  `);
  await page.addInitScript(() =>
    localStorage.setItem("dispatch.project.issue-view:alice", "board")
  );
  await page.goto("/projects/PAGE/issues");
  const todo = page
    .getByRole("region", { name: "Project board", exact: true })
    .getByRole("region", { name: "Todo", exact: true });
  await expect(todo.getByRole("article"), "Board Load more: the first page is drawn").toHaveCount(
    50
  );
  const label = "Board Load more";
  const held = await holdRequests(
    page,
    "GET",
    /\/api\/v2\/projects\/PAGE\/issues\?/,
    (request) => new URL(request.url()).searchParams.get("offset") === "50"
  );
  try {
    const control = await captureControl(button(todo, "Load more Todo cards"), label);
    await control.focus();
    await expect
      .poll(held.count, { message: `${label}: the button in view reads the next page once` })
      .toBe(1);
    await afterPress(page);
    await expectRetainedFocus(control, `${label} while its read runs`);
    await expectHeld(control, label, /Loading more Todo cards/);
    await page.keyboard.press("Enter");
    await afterPress(page);
    expect.soft(held.count(), `${label}: a press must not send another read`).toBe(1);
    await expectRetainedFocus(control, `${label} after its press`);
  } finally {
    await held.release();
  }
});
