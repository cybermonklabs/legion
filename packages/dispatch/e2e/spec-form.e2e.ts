/** @stack real the server's refusal of an approval for the form of The Spec is the assertion, read
 *  through the real `dispatch` command and the page */
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { presetPath } from "../web/src/features/issue-page/issue-address";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import { KEPT_SEND_RESUME_MS } from "../web/src/features/writes/write-storage";
import {
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getArtifact,
  getAsk,
  listIssueAsks,
  patchIssue,
  requestApproval,
  reviewArtifact,
  withOpenedAsk,
} from "./api";
import { itemOf, waitingOf } from "./dashboard-support";
import { type CliRun, cliSession, runDispatch } from "./dispatch-cli";
import { holdFirstRequest } from "./editor";
import { describeFocus } from "./focus";
import { expectStillOnBody, nextFrames, scrollOffsets } from "./frames";
import { drawer, peekTrigger } from "./inbox-drawer";
import { askControls, inboxPane, inboxRow } from "./inbox-pane";
import { inboxAt } from "./inbox-pane-scroll";
import { gotoIssue, issuePage, issueRead, openDetails } from "./issue-page";
import { detailsRow, liveUpdateTakesTheParentLink } from "./issue-page-h";
import { withIssuePage } from "./issue-page-option";
import { issueHeader } from "./issue-page-p";
import { answerTo, outage, pendingWrites, watchWrites } from "./keyed-writes";
import { stopTrying } from "./pick-writes";
import { PHONE_LAYOUT_WIDTH } from "./reading-pane";
import { safariPress } from "./safari-press";
import { navigateInApp } from "./sends";
import { expect, type Locator, type Page, type Route, test } from "./test";
import { watchApiRequests } from "./traffic";

const ROOT = "STE-1";
const node = "keep-each-message";
const threeSentences =
  "Dispatch keeps each message. Dispatch indexes each message. Dispatch shows each message.";
const detail = "it has 3 sentences, and a statement has one or two";
const findingLine = `- statement ${node} in spec.md version 1: ${detail}.`;
const twentyFiveWords =
  "Dispatch shows the person each question of each issue that the person follows, with the time of the question and the name of its project. " +
  "Dispatch shows the person each approval request that waits on the person, with the document, its version and the short summary that its agent wrote.";
const changesReason = [
  "Dispatch refused my approval, because 1 text breaks the form of The Spec.",
  findingLine,
  "Fix each text, then request approval again.",
].join("\n");
const approvalRefusal =
  "Dispatch refused this approval, because 1 text breaks the form of The Spec.";
const CARD_WIDTH = PHONE_LAYOUT_WIDTH;
const agent = { actor: { id: cliSession, kind: "session" as const }, as: "agent" as const };

function spec(statement: string): string {
  return `# Spec\n\n:::requirement{#${node}}\n${statement}\n:::\n`;
}

function printed(run: CliRun): string {
  return `${run.stdout}${run.stderr}`;
}

async function openRequests(issue: string): Promise<string[]> {
  return (await listIssueAsks(issue))
    .filter((ask) => ask.kind === "approval" && ask.state === "open")
    .map((ask) => ask.id);
}

async function theOpenRequest(issue: string): Promise<string> {
  const open = await openRequests(issue);
  expect(open, `the open approval requests of ${issue}`).toHaveLength(1);
  return open[0] ?? "";
}

async function withHome(row: (home: string) => Promise<void>): Promise<void> {
  const home = mkdtempSync(join(tmpdir(), "dispatch-spec-form-"));
  try {
    await row(home);
  } finally {
    rmSync(home, { force: true, recursive: true });
  }
}

async function seedTree(home: string) {
  await createProject({ key: "STE", name: "The Spec" });
  const root = await createIssue({ project: "STE", title: "The Spec" });
  expect(root.key).toBe(ROOT);
  const outside = await createIssue({ project: "STE", title: "Work outside The Spec" });
  const broken = (parent: string, title: string) =>
    createIssue({ force: true, parent, project: "STE", spec: spec(threeSentences), title });
  const header = await broken(outside.key, "Approved from the header");
  const card = await broken(outside.key, "Approved from the Inbox card");
  const reopened = await broken(outside.key, "Closed and reopened");
  const requested = await broken(root.key, "Requested by the agent");
  for (const issue of [header, card, reopened]) {
    const request = ["request-approval", "--issue", issue.key, "--summary", "The statement."];
    const opened = await runDispatch(request, home);
    expect(opened.code, printed(opened)).toBe(0);
  }
  const asks = {
    card: await theOpenRequest(card.key),
    header: await theOpenRequest(header.key),
    reopened: await theOpenRequest(reopened.key),
  };
  await patchIssue(header.key, { parent: root.key });
  await patchIssue(card.key, { parent: root.key });
  return { asks, card, header, outside: outside.key, reopened, requested };
}

async function brokenRequestUnderRoot(outside: string, count: number): Promise<string> {
  const blocks = Array.from(
    { length: count },
    (_, index) => `:::requirement{#s${index + 1}}\n${threeSentences}\n:::\n`
  );
  const issue = await createIssue({
    force: true,
    parent: outside,
    project: "STE",
    spec: `# Spec\n\n${blocks.join("\n")}`,
    title: `${count} broken statements`,
  });
  const opened = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary: "The statements." }, agent)
  );
  await patchIssue(issue.key, { parent: ROOT });
  return opened.ask.id;
}

function reasonFit(field: HTMLTextAreaElement) {
  return {
    held: field.scrollHeight,
    shown: field.clientHeight,
    tall: field.getBoundingClientRect().height,
    window: window.innerHeight,
  };
}

const sessionDefinition =
  "One conversation of an agent, with its id, in which the agent does its work.";
const otherSession = "The record of one agent process in Envoy.";
const leaseDefinition = "The time for which a session holds an issue.";
const oneSentence = "Dispatch keeps each message for 72 hours.";
const sessionListLine = `session: ${sessionDefinition} (terms.md version 1 of ${ROOT})`;

function termLine(term: string, definition: string): string {
  return `**${term}**: ${definition}`;
}

function specWithTerms(...lines: string[]): string {
  const items = lines.map((line) => `- ${line}`).join("\n");
  return `# Spec\n\n:::requirement{#${node}}\n${oneSentence}\n:::\n\n## Terms\n\n${items}\n`;
}

async function seedApprovedTerms(page: Page, home: string): Promise<{ terms: string }> {
  await createProject({ key: "STE", name: "The Spec" });
  const root = await createIssue({ project: "STE", title: "The Spec" });
  expect(root.key).toBe(ROOT);
  const terms = await createIssueArtifact(
    ROOT,
    { content: `# Terms\n\n- ${termLine("session", sessionDefinition)}\n`, name: "terms.md" },
    agent
  );
  const requested = await runDispatch(
    ["request-approval", "--issue", ROOT, "--artifact", "terms.md", "--summary", "The terms."],
    home
  );
  expect(requested.code, printed(requested)).toBe(0);
  expect(requested.stdout).toContain(
    "Dispatch read the form of 0 statements, 0 claims, 0 purposes and 1 definition: no text breaks it."
  );
  await page.goto("/");
  const head = await askControls(page, await theOpenRequest(ROOT));
  await head.getByRole("button", { exact: true, name: "Approve" }).click();
  await expect
    .poll(async () => (await getArtifact(terms.artifact.id)).approval?.state)
    .toBe("approved");
  return { terms: terms.artifact.id };
}

// SLOW(>=2s): eight cold `bun` starts of the real `dispatch` command around one Inbox page load.
test("an agent's request of a broken statement under the root is refused with the finding, spec-form lists it, and the request of the fixed statement reaches the person", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    const request = [
      "request-approval",
      "--issue",
      tree.requested.key,
      "--summary",
      "The statement.",
    ];

    const refused = await runDispatch(request, home);
    expect.soft(refused.code, printed(refused)).toBe(1);
    expect
      .soft(printed(refused))
      .toContain(
        "SPEC_FORM: Dispatch refused this approval request, because 1 text breaks the form of The Spec."
      );
    expect.soft(printed(refused)).toContain(findingLine);
    expect.soft(printed(refused)).toContain("Fix each text, then request approval again.");
    expect.soft(await openRequests(tree.requested.key)).toEqual([]);

    const form = await runDispatch(["spec-form", "--issue", tree.requested.key], home);
    expect.soft(form.code, printed(form)).toBe(0);
    expect
      .soft(form.stdout)
      .toContain(
        [
          "spec.md version 1:",
          "Dispatch refuses an approval request of spec.md version 1, because 1 text breaks the form of The Spec.",
          findingLine,
        ].join("\n")
      );

    const walk = await runDispatch(["spec-form", "--root", ROOT], home);
    expect.soft(walk.code, printed(walk)).toBe(0);
    const counts = "1 statement, 0 claims, 0 purposes and 0 definitions, with 1 finding.";
    for (const issue of [tree.header, tree.card, tree.requested]) {
      expect
        .soft(walk.stdout)
        .toContain(
          `${issue.key} [${issue.status}] ${issue.title}: ${counts}\n  spec.md version 1 (scope covered): ${counts}`
        );
    }
    expect.soft(walk.stdout).not.toContain(tree.reopened.key);
    expect
      .soft(walk.stdout.trimEnd().split("\n").at(-1))
      .toBe(`Dispatch read 3 issues and 3 documents under ${ROOT}.`);

    await editArtifact(
      tree.requested.primary_artifact_id,
      { ops: [{ op: "replace", find: threeSentences, with: twentyFiveWords }] },
      agent
    );
    const fixed = await runDispatch(request, home);
    expect(fixed.code, printed(fixed)).toBe(0);
    expect(fixed.stdout).toContain(
      "Dispatch read the form of 1 statement, 0 claims, 0 purposes and 0 definitions: no text breaks it."
    );
    const [opened] = await openRequests(tree.requested.key);
    expect(opened, "the request the fixed statement opened").toBeDefined();
    await page.goto("/");
    await expect(inboxRow(page, opened ?? "")).toBeVisible();
  });
});

// SLOW(>=2s): four cold `bun` starts of the real `dispatch` command around a spec page and a review written in it.
test("the person's Approve on the header of a broken statement under the root shows Dispatch's refusal, and Request changes sends the findings to the author", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    await page.goto(`/issues/${tree.header.key}`);
    const approve = page.getByRole("button", { exact: true, name: "Approve" });
    await approve.click();
    const refusal = page
      .getByRole("alert")
      .filter({ hasText: "To send these findings to the author, choose Request changes." });
    await expect(refusal).toContainText(findingLine);
    await expect(refusal).toContainText(
      "To send these findings to the author, choose Request changes."
    );
    await expect(page.getByRole("button", { name: /^Approved/ })).toHaveCount(0);
    await expect(approve).toBeFocused();
    await expect(page.getByTestId("pending-writes")).toHaveCount(0);

    await page.getByRole("button", { exact: true, name: "Request changes" }).click();
    const dialog = page.getByRole("dialog", { name: "Request changes" });
    const reason = dialog.getByLabel("Reason");
    await expect(reason).toHaveValue(changesReason);
    await expect
      .poll(() => reason.evaluate((field) => field.scrollHeight <= field.clientHeight))
      .toBe(true);
    await expect(dialog.getByRole("alert")).toHaveCount(0);
    await dialog.getByRole("button", { exact: true, name: "Request changes" }).click();
    await expect(page.getByRole("button", { name: "Changes requested" })).toBeVisible();

    const ref = `dispatch://${tree.header.key}/ask/${tree.asks.header}`;
    const read = await runDispatch(["read", "--ref", ref], home);
    expect(read.code, printed(read)).toBe(0);
    expect(read.stdout).toContain("State: answered");
    expect(read.stdout).toContain("- Selected: Request changes");
    expect(read.stdout).toContain(`- Text: ${changesReason}`);
  });
});

// SLOW(>=2s): four cold `bun` starts of the real `dispatch` command around the Inbox and an answer written in it.
test("the person's Approve on the Inbox card of a broken statement under the root shows Dispatch's refusal and picks Request changes with the findings", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    await page.setViewportSize({ height: 900, width: CARD_WIDTH });
    await page.goto("/agents");
    await peekTrigger(page).click();
    const card = drawer(page).getByTestId(`ask-${tree.asks.card}`);
    await expect(card).toBeVisible();
    await card.getByRole("radio", { name: /^Approve / }).check();
    await card.getByRole("button", { name: "Answer" }).click();
    await expect(card.getByRole("alert")).toContainText(
      "Dispatch refused this approval, because 1 text breaks the form of The Spec."
    );
    await expect(card.getByRole("alert")).toContainText(findingLine);
    await expect(card.getByRole("alert")).toContainText(
      "To send these findings to the author, choose Answer."
    );
    await expect(card.getByRole("alert")).not.toContainText("choose Request changes");
    await expect(card.getByRole("button", { name: "Answer" })).toBeFocused();
    await expect(card.getByRole("radio", { name: /^Request changes / })).toBeChecked();
    await expect(card.getByLabel("Reason (required)")).toHaveValue(changesReason);

    await card.getByRole("button", { name: "Answer" }).click();
    await expect.poll(async () => (await getAsk(tree.asks.card)).ask.state).toBe("answered");
    const ref = `dispatch://${tree.card.key}/ask/${tree.asks.card}`;
    const read = await runDispatch(["read", "--ref", ref], home);
    expect(read.code, printed(read)).toBe(0);
    expect(read.stdout).toContain("- Selected: Request changes");
    expect(read.stdout).toContain(`- Text: ${changesReason}`);
  });
});

// SLOW(>=2s): three cold `bun` starts to seed requests, then an Inbox approval and change request.
test("the person's Approve in the Inbox's reading column of a broken statement under the root shows Dispatch's refusal, and Request changes sends the findings to the author", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    const askId = tree.asks.header;
    const specId = tree.header.primary_artifact_id;
    await expect
      .poll(async () => (await getArtifact(specId, { login: "alice" })).approval)
      .toMatchObject({ ask_id: askId, state: "awaiting" });

    const sent = watchWrites(page, "PUT", `/api/v2/asks/${askId}/state`);
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(inboxAt(askId));
    const pane = inboxPane(page);
    const approve = pane.getByRole("button", { exact: true, name: "Approve" });
    await approve.click();

    const alert = pane.getByRole("alert");
    await expect(alert).toHaveCount(1);
    await expect(alert).toContainText(approvalRefusal);
    await expect(alert).toContainText(findingLine);
    const sendChanges = pane.getByRole("button", {
      exact: true,
      name: "Send request for changes",
    });
    await expect(sendChanges).toBeFocused();
    await expect(pane.getByLabel("Reason (required)")).toHaveValue(changesReason);
    expect(sent.map(({ input }) => input)).toEqual([
      expect.objectContaining({ selected: ["Approve"] }),
    ]);

    await sendChanges.click();
    await expect
      .poll(async () => (await getAsk(askId, { login: "alice" })).ask)
      .toMatchObject({
        answer: { selected: ["Request changes"], text: changesReason },
        state: "answered",
      });
  });
});

// SLOW(>=2s): a pair of documents seeded, reviewed and revised before a refused answer in the Inbox.
test("the person's Approve in the Inbox's reading column of a request whose approved spec stands beside a broken Verification text shows Dispatch's refusal", async ({
  page,
}) => {
  const alice = { login: "alice" };
  await createProject({ key: "STE", name: "The Spec" });
  const root = await createIssue({ project: "STE", title: "The Spec" });
  expect(root.key).toBe(ROOT);
  const issue = await createIssue({
    parent: root.key,
    project: "STE",
    spec: spec(oneSentence),
    title: "A spec with Verification",
  });
  const specId = issue.primary_artifact_id;
  const claim = "Dispatch shows the approval request.";
  const verificationId = (
    await createIssueArtifact(
      issue.key,
      {
        content: `# Verification\n\n:::check{#shows-request}\n${claim}\n:::\n`,
        name: "verification.md",
      },
      agent
    )
  ).artifact.id;
  const priorReview = await reviewArtifact(specId, { state: "approved" }, alice);
  const { ask } = withOpenedAsk(
    await requestApproval(specId, { include_verification: true }, agent)
  );
  await editArtifact(
    verificationId,
    {
      ops: [
        { find: claim, op: "replace", with: "Dispatch shows the request; it names the author." },
      ],
    },
    agent
  );
  await expect
    .poll(async () => (await getAsk(ask.id, alice)).ask)
    .toMatchObject({
      approval: {
        documents: [
          { artifact_id: specId, version: 1 },
          { artifact_id: verificationId, version: 2 },
        ],
      },
      state: "open",
    });
  await expect
    .poll(async () => (await getArtifact(specId, alice)).approval)
    .toMatchObject({ state: "approved", version: 1 });
  await expect
    .poll(async () => (await getArtifact(verificationId, alice)).approval)
    .toMatchObject({ ask_id: ask.id, latest_version: 2, state: "awaiting" });

  const sent = watchWrites(page, "PUT", `/api/v2/asks/${ask.id}/state`);
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(inboxAt(ask.id));
  const pane = inboxPane(page);
  await pane.locator("[data-approval-request-approve]").click();

  const alert = pane.getByRole("alert");
  await expect(alert).toHaveCount(1);
  await expect(alert).toContainText(approvalRefusal);
  await expect(alert).toContainText(
    '- claim shows-request in verification.md version 2: ASD-STE100 does not permit a semicolon: ";".'
  );
  expect(sent.map(({ input }) => input)).toEqual([
    expect.objectContaining({ selected: ["Approve"] }),
  ]);
  expect((await getAsk(ask.id, alice)).ask.state).toBe("open");
  const specReviews = await page.request.get(`/api/v1/artifacts/${specId}/reviews`);
  await expect(specReviews).toBeOK();
  expect(await specReviews.json()).toEqual([expect.objectContaining({ id: priorReview.id })]);
  const verificationReviews = await page.request.get(`/api/v1/artifacts/${verificationId}/reviews`);
  await expect(verificationReviews).toBeOK();
  expect(await verificationReviews.json()).toEqual([]);
});

// SLOW(>=2s): six cold `bun` starts of the real `dispatch` command, a close and a reopen, then the Inbox.
test("a reopen leaves a broken request under the root resolved with its finding, and the person's Inbox shows no card for it", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    const key = tree.reopened.key;
    await patchIssue(key, { parent: ROOT });
    const close = ["issue-update", "--issue", key, "--status", "done"];
    const closed = await runDispatch([...close, "--reason", "Close to try the reopen."], home);
    expect(closed.code, printed(closed)).toBe(0);
    const reopen = await runDispatch(["issue-update", "--issue", key, "--status", "todo"], home);
    expect(reopen.code, printed(reopen)).toBe(0);

    const read = await runDispatch(
      ["read", "--ref", `dispatch://${key}/ask/${tree.asks.reopened}`],
      home
    );
    expect(read.code, printed(read)).toBe(0);
    expect(read.stdout).toContain("State: resolved");
    expect(read.stdout).toContain(
      [
        "- Reason: Dispatch did not open this approval request again, because 1 text breaks the form of The Spec.",
        findingLine,
        "Fix each text, then request approval again.",
      ].join("\n")
    );

    await page.goto("/");
    await expect(inboxRow(page, tree.asks.card)).toBeVisible();
    await expect(inboxRow(page, tree.asks.reopened)).toHaveCount(0);
  });
});

// SLOW(>=2s): four cold `bun` starts of the real `dispatch` command around the person's Approve in the Inbox.
test("an agent's second definition of a term that the person approved under the root is refused with the term and the document that defines it, and spec-form --terms shows the definition to use", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    await seedApprovedTerms(page, home);
    const change = await createIssue({
      parent: ROOT,
      project: "STE",
      spec: specWithTerms(termLine("lease", leaseDefinition), termLine("session", otherSession)),
      title: "Defines session again",
    });
    const request = ["request-approval", "--issue", change.key, "--summary", "The message."];

    const refused = await runDispatch(request, home);
    expect.soft(refused.code, printed(refused)).toBe(1);
    expect
      .soft(printed(refused))
      .toContain(
        "SPEC_FORM: Dispatch refused this approval request, because 1 text breaks the form of The Spec."
      );
    expect
      .soft(printed(refused))
      .toContain(
        `- definition session in spec.md version 1: terms.md version 1 of ${ROOT} already defines this term. Use that definition, or change it there and request approval of that document. When that issue has the status done, reopen it first.`
      );
    expect.soft(await openRequests(change.key)).toEqual([]);

    const list = await runDispatch(["spec-form", "--issue", change.key, "--terms"], home);
    expect.soft(list.code, printed(list)).toBe(0);
    expect.soft(list.stdout).toContain(sessionListLine);

    await editArtifact(
      change.primary_artifact_id,
      { ops: [{ find: termLine("session", otherSession), op: "delete" }] },
      agent
    );
    const opened = await runDispatch(request, home);
    expect(opened.code, printed(opened)).toBe(0);
    expect(opened.stdout).toContain(
      "Dispatch read the form of 1 statement, 0 claims, 0 purposes and 1 definition: no text breaks it."
    );
  });
});

// SLOW(>=2s): three cold `bun` starts of the real `dispatch` command around the person's Approve in the Inbox.
test("spec-form --terms lists only what the person approved: the agent's later version of terms.md changes nothing in the list, and its new term is no second definition", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const { terms } = await seedApprovedTerms(page, home);
    await editArtifact(
      terms,
      {
        ops: [
          {
            find: termLine("session", sessionDefinition),
            op: "replace",
            with: termLine("lease", leaseDefinition),
          },
        ],
      },
      agent
    );
    await expect.poll(async () => ((await getArtifact(terms)).versions ?? []).length).toBe(2);
    const change = await createIssue({
      parent: ROOT,
      project: "STE",
      spec: specWithTerms(termLine("lease", leaseDefinition)),
      title: "Defines lease",
    });

    const list = await runDispatch(["spec-form", "--issue", change.key, "--terms"], home);
    expect.soft(list.code, printed(list)).toBe(0);
    expect
      .soft(list.stdout)
      .toBe(`The list of terms of ${ROOT} holds 1 term:\n${sessionListLine}\n`);

    const request = ["request-approval", "--issue", change.key, "--summary", "The lease."];
    const opened = await runDispatch(request, home);
    expect(opened.code, printed(opened)).toBe(0);
    expect(opened.stdout).toContain(
      "Dispatch read the form of 1 statement, 0 claims, 0 purposes and 1 definition: no text breaks it."
    );
  });
});

// SLOW(>=2s): four cold `bun` starts of the real `dispatch` command around the issue page and an answer written in it.
test("the person's Approve on the Needs you card of the issue page shows Dispatch's refusal and picks Request changes with the findings", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(`/issues/${tree.card.key}`);
    const card = page
      .locator(`[data-margin-item="${tree.asks.card}"]`)
      .getByTestId(`ask-${tree.asks.card}`);
    await card.getByRole("radio", { name: /^Approve / }).check();
    const answer = card.getByRole("button", { exact: true, name: "Answer" });
    await answer.click();
    await expect(card.getByRole("alert")).toContainText(
      "Dispatch refused this approval, because 1 text breaks the form of The Spec."
    );
    await expect(card.getByRole("alert")).toContainText(findingLine);
    await expect(card.getByRole("alert")).toContainText(
      "To send these findings to the author, choose Answer."
    );
    await expect(card.getByRole("radio", { name: /^Request changes / })).toBeChecked();
    await expect(card.getByLabel("Reason (required)")).toHaveValue(changesReason);
    await expect(answer).toBeFocused();

    await answer.click();
    await expect.poll(async () => (await getAsk(tree.asks.card)).ask.state).toBe("answered");
    const ref = `dispatch://${tree.card.key}/ask/${tree.asks.card}`;
    const read = await runDispatch(["read", "--ref", ref], home);
    expect(read.code, printed(read)).toBe(0);
    expect(read.stdout).toContain("- Selected: Request changes");
    expect(read.stdout).toContain(`- Text: ${changesReason}`);
  });
});

// SLOW(>=2s): four cold `bun` starts of the real `dispatch` command around the issue page and an answer written in it.
test("the person's refused Approve on the Conversation tab's card keeps the focus in that card, and the Needs you card beside it shows the refusal too", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.clock.install();
    const traffic = watchApiRequests(page);
    await page.goto(`/issues/${tree.card.key}`);
    await page.getByRole("tab", { name: "Conversation" }).first().click();
    const card = page.locator(`[data-turn] [data-testid="ask-${tree.asks.card}"]`);
    const margin = page
      .locator(`[data-margin-item="${tree.asks.card}"]`)
      .getByTestId(`ask-${tree.asks.card}`);
    await card.getByRole("radio", { name: /^Approve / }).check();
    const answer = card.getByRole("button", { exact: true, name: "Answer" });
    await answer.click();

    for (const each of [card, margin]) {
      await expect(each.getByRole("alert")).toContainText(
        "Dispatch refused this approval, because 1 text breaks the form of The Spec."
      );
      await expect(each.getByRole("radio", { name: /^Request changes / })).toBeChecked();
      await expect(each.getByLabel("Reason (required)")).toHaveValue(changesReason);
    }
    await expect(answer).toBeFocused();
    await expect
      .poll(() => traffic.quietFor(0), {
        intervals: [50],
        message: "a request of the page stayed in flight after the refusal",
      })
      .toBe(true);
    await nextFrames(page);
    await page.clock.runFor(1_000);
    await nextFrames(page);
    await expect(answer).toBeFocused();
    expect(await margin.evaluate((element) => element.contains(document.activeElement))).toBe(
      false
    );
  });
});

// SLOW(>=2s): four cold `bun` starts of the real `dispatch` command around two issue pages and two answers written in them.
test("the person's refused Approve in the issue page's header shows in the Needs you card of the same request, and a refusal in that card shows in the header", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    await page.setViewportSize({ height: 900, width: 1440 });
    const headerRefusal = page
      .getByRole("alert")
      .filter({ hasText: "To send these findings to the author, choose Request changes." });
    const approve = page.getByRole("button", { exact: true, name: "Approve" });

    await page.goto(`/issues/${tree.header.key}`);
    const headerCard = page
      .locator(`[data-margin-item="${tree.asks.header}"]`)
      .getByTestId(`ask-${tree.asks.header}`);
    await approve.click();
    await expect(headerRefusal).toContainText(findingLine);
    await expect(headerCard.getByRole("alert")).toContainText(
      "To send these findings to the author, choose Answer."
    );
    await expect(headerCard.getByRole("radio", { name: /^Request changes / })).toBeChecked();
    await expect(headerCard.getByLabel("Reason (required)")).toHaveValue(changesReason);
    await expect(approve).toBeFocused();

    await page.goto(`/issues/${tree.card.key}`);
    const card = page
      .locator(`[data-margin-item="${tree.asks.card}"]`)
      .getByTestId(`ask-${tree.asks.card}`);
    await card.getByRole("radio", { name: /^Approve / }).check();
    const answer = card.getByRole("button", { exact: true, name: "Answer" });
    await answer.click();
    await expect(card.getByRole("alert")).toContainText(findingLine);
    await expect(headerRefusal).toContainText(findingLine);
    await expect(answer).toBeFocused();
  });
});

// SLOW(>=2s): four cold `bun` starts of the real `dispatch` command around the new issue page, and
test("the person's refused Approve on Dashboard that comes after a live update took away the control they moved to leaves the focus on the body", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    await page.setViewportSize({ height: 900, width: 1440 });
    await withIssuePage(page.context(), "alice");
    const { held } = await holdFirstRequest(page, /\/api\/v2\/asks\/[^/]+\/state$/, {
      method: "PUT",
    });
    await gotoIssue(page, presetPath(tree.card.key, "dashboard"));
    await openDetails(page);
    const card = itemOf(waitingOf(issuePage(page)), { id: tree.asks.card, kind: "approval" });
    await card.getByRole("radio", { name: /^Approve/ }).check();
    const answer = card.getByRole("button", { exact: true, name: "Answer" });
    await answer.focus();
    await expect(answer).toBeFocused();
    await page.keyboard.press("Enter");
    const route = await held;
    const refused = await route.fetch();
    expect(refused.status(), "Dispatch did not refuse the approval").toBe(409);
    expect(await refused.json()).toMatchObject({ code: "SPEC_FORM" });

    await liveUpdateTakesTheParentLink(page, tree.card.key, ROOT);
    await nextFrames(page);
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    await route.fulfill({ response: refused });
    await expect(card.getByRole("alert")).toContainText(
      "Dispatch refused this approval, because 1 text breaks the form of The Spec."
    );
    await expect(card.getByRole("radio", { name: /^Request changes/ })).toBeChecked();
    await expectStillOnBody(page, offsets, before, "the refusal came");
  });
});

// SLOW(>=2s): three cold `bun` starts of the real `dispatch` command around the Inbox and the new
test("the person's refused Approve in the Inbox's reading column that comes after a live update took away the control they moved to leaves the focus on the body", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    await page.setViewportSize({ height: 900, width: 1440 });
    await withIssuePage(page.context(), "alice");
    const { held } = await holdFirstRequest(page, /\/api\/v2\/asks\/[^/]+\/state$/, {
      method: "PUT",
    });
    await page.goto(inboxAt(tree.asks.card));
    const approve = inboxPane(page).locator("[data-approval-request-approve]");
    await approve.click();
    await expect(approve).toBeFocused();
    const route = await held;
    const refused = await route.fetch();
    expect(refused.status(), "Dispatch did not refuse the approval").toBe(409);
    expect(await refused.json()).toMatchObject({ code: "SPEC_FORM" });

    await navigateInApp(page, presetPath(tree.card.key, "dashboard"));
    const card = itemOf(waitingOf(issuePage(page)), { id: tree.asks.card, kind: "approval" });
    await expect(card).toBeVisible();
    await openDetails(page);
    await liveUpdateTakesTheParentLink(page, tree.card.key, ROOT);
    await nextFrames(page);
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    await route.fulfill({ response: refused });
    await expect(card.getByRole("alert")).toContainText(approvalRefusal);
    await expect(card.getByRole("radio", { name: /^Request changes/ })).toBeChecked();
    await expectStillOnBody(page, offsets, before, "the refusal came");
  });
});

const keptReviewNote = "Dispatch has not confirmed your review: it may have been made.";
const keptAnswerNote = "Dispatch has not confirmed your answer: it may have been saved.";
const keptReason = "Split the statement into one or two sentences.";

function headerRefusal(page: Page): Locator {
  return issueHeader(page)
    .getByRole("alert")
    .filter({ hasText: "To send these findings to the author, choose Request changes." });
}

async function focusWithoutScroll(target: Locator, what: string): Promise<void> {
  await target.evaluate((element) => (element as HTMLElement).focus({ preventScroll: true }));
  await expect(target, `${what} took no focus`).toBeFocused();
}

async function pressByKey(control: Locator, what: string): Promise<void> {
  await focusWithoutScroll(control, what);
  await control.page().keyboard.press("Enter");
}

async function keptAcrossReload(
  page: Page,
  write: {
    readonly label: string;
    readonly method: "POST" | "PUT";
    readonly path: string;
    readonly shown?: { readonly note: string; readonly on: Locator };
  },
  press: () => Promise<void>
): Promise<{ held: Promise<Route> }> {
  const network = await outage(page, `**${write.path}`, write.method);
  const attempts = watchWrites(page, write.method, write.path);
  await press();
  await expect
    .poll(() => attempts.length, `no attempt of "${write.label}" went out`)
    .toBeGreaterThan(0);
  await page.clock.fastForward(SEND_DEADLINE_MS + 1);
  const stop = stopTrying(page, write.label);
  const row = pendingWrites(page).getByRole("listitem").filter({ hasText: write.label });
  if (write.shown === undefined) {
    await stop.click();
    await expect(row).toContainText(`Not confirmed: ${write.label}`);
  } else {
    await expect(stop, `"${write.label}" is not late`).toBeVisible();
    await page.clock.fastForward(KEPT_SEND_RESUME_MS);
  }
  await page.reload();
  await issueRead(page);
  if (write.shown === undefined) await expect(row).toContainText(`Not confirmed: ${write.label}`);
  else await expect(write.shown.on).toContainText(write.shown.note);
  network.end();
  return holdFirstRequest(page, new RegExp(`${write.path}$`), { method: write.method });
}

// SLOW(>=2s): three cold `bun` starts of the real `dispatch` command, an Approve kept through a
test("header kept Approve refused after the reader moved: body keeps the focus @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    const spec = await getArtifact(tree.header.primary_artifact_id);
    const review = {
      label: `Approval on ${spec.name}`,
      method: "POST" as const,
      path: `/api/v1/artifacts/${spec.id}/versions/${spec.approval?.latest_version}/reviews`,
    };
    await page.setViewportSize({ height: 900, width: 1440 });
    await withIssuePage(page.context(), "alice");
    await page.clock.install();
    await gotoIssue(page, `/issues/${tree.header.key}`);
    const header = issueHeader(page);
    const approve = header.getByRole("button", { exact: true, name: "Approve" });
    const { held } = await keptAcrossReload(page, review, () => approve.click());
    await expect(header).toContainText(keptReviewNote);
    await openDetails(page);
    await pressByKey(header.getByRole("button", { exact: true, name: "Retry" }), "Retry");
    const route = await held;
    const refused = await route.fetch();
    expect(refused.status(), "Dispatch did not refuse the kept Approve").toBe(409);
    expect(await refused.json()).toMatchObject({ code: "SPEC_FORM" });

    await liveUpdateTakesTheParentLink(page, tree.header.key, ROOT);
    await nextFrames(page);
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    await route.fulfill({ response: refused });
    await expect(headerRefusal(page)).toContainText(findingLine);
    const landed = "the header's kept Approve was refused after the reader moved";
    await expectStillOnBody(page, offsets, before, landed);
  });
});

// SLOW(>=2s): three cold `bun` starts of the real `dispatch` command, and an Approve kept through
test("header kept Approve refused as the reader stays: Approve takes the focus @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    const spec = await getArtifact(tree.header.primary_artifact_id);
    const review = {
      label: `Approval on ${spec.name}`,
      method: "POST" as const,
      path: `/api/v1/artifacts/${spec.id}/versions/${spec.approval?.latest_version}/reviews`,
    };
    await page.setViewportSize({ height: 900, width: 1440 });
    await withIssuePage(page.context(), "alice");
    await page.clock.install();
    await gotoIssue(page, `/issues/${tree.header.key}`);
    const header = issueHeader(page);
    const approve = header.getByRole("button", { exact: true, name: "Approve" });
    const { held } = await keptAcrossReload(page, review, () => approve.click());
    await expect(header).toContainText(keptReviewNote);
    await safariPress(header.getByRole("button", { exact: true, name: "Retry" }));
    const route = await held;
    const refused = await route.fetch();
    expect(refused.status(), "Dispatch did not refuse the kept Approve").toBe(409);
    expect(await refused.json()).toMatchObject({ code: "SPEC_FORM" });

    await route.fulfill({ response: refused });
    await expect(headerRefusal(page)).toContainText(findingLine);
    const stayed = "the header's kept Approve was refused while the reader stayed";
    await expect(approve, `the focus is not on Approve as ${stayed}`).toBeFocused();
  });
});

// SLOW(>=2s): three cold `bun` starts of the real `dispatch` command, an answer kept through a
test("Dashboard kept Approve refused after the reader moved: body keeps the focus @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    const kept = {
      label: "Answer to",
      method: "PUT" as const,
      path: `/api/v2/asks/${tree.asks.card}/state`,
    };
    await page.setViewportSize({ height: 900, width: 1440 });
    await withIssuePage(page.context(), "alice");
    await page.clock.install();
    await gotoIssue(page, presetPath(tree.card.key, "dashboard"));
    const card = itemOf(waitingOf(issuePage(page)), { id: tree.asks.card, kind: "approval" });
    const answer = card.getByRole("button", { exact: true, name: "Answer" });
    const shown = { ...kept, shown: { note: keptAnswerNote, on: card } };
    const { held } = await keptAcrossReload(page, shown, async () => {
      await card.getByRole("radio", { name: /^Approve/ }).check();
      await answer.click();
    });
    await expect(card).toContainText(keptAnswerNote);
    await openDetails(page);
    await pressByKey(card.getByRole("button", { exact: true, name: "Retry" }), "Retry");
    const route = await held;
    const refused = await route.fetch();
    expect(refused.status(), "Dispatch did not refuse the kept answer").toBe(409);
    expect(await refused.json()).toMatchObject({ code: "SPEC_FORM" });

    await liveUpdateTakesTheParentLink(page, tree.card.key, ROOT);
    await nextFrames(page);
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    await route.fulfill({ response: refused });
    await expect(card.getByRole("alert")).toContainText(approvalRefusal);
    await expect(card.getByRole("radio", { name: /^Request changes/ })).toBeChecked();
    const landed = "the answer form's kept Approve was refused after the reader moved";
    await expectStillOnBody(page, offsets, before, landed);
  });
});

// SLOW(>=2s): three cold `bun` starts of the real `dispatch` command, and an answer kept through a
test("Dashboard kept Approve refused as the reader stays: Answer takes the focus @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    const kept = {
      label: "Answer to",
      method: "PUT" as const,
      path: `/api/v2/asks/${tree.asks.card}/state`,
    };
    await page.setViewportSize({ height: 900, width: 1440 });
    await withIssuePage(page.context(), "alice");
    await page.clock.install();
    await gotoIssue(page, presetPath(tree.card.key, "dashboard"));
    const card = itemOf(waitingOf(issuePage(page)), { id: tree.asks.card, kind: "approval" });
    const answer = card.getByRole("button", { exact: true, name: "Answer" });
    const shown = { ...kept, shown: { note: keptAnswerNote, on: card } };
    const { held } = await keptAcrossReload(page, shown, async () => {
      await card.getByRole("radio", { name: /^Approve/ }).check();
      await answer.click();
    });
    await expect(card).toContainText(keptAnswerNote);
    await safariPress(card.getByRole("button", { exact: true, name: "Retry" }));
    const route = await held;
    const refused = await route.fetch();
    expect(refused.status(), "Dispatch did not refuse the kept answer").toBe(409);
    expect(await refused.json()).toMatchObject({ code: "SPEC_FORM" });

    await route.fulfill({ response: refused });
    await expect(card.getByRole("alert")).toContainText(approvalRefusal);
    await expect(card.getByRole("radio", { name: /^Request changes/ })).toBeChecked();
    const stayed = "the answer form's kept Approve was refused while the reader stayed";
    await expect(answer, `the focus is not on Answer as ${stayed}`).toBeFocused();
  });
});

// SLOW(>=2s): three cold `bun` starts of the real `dispatch` command, and an answer kept through a
test("kept answer accepted after the reader left and returned: body keeps focus @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    const kept = {
      label: "Answer to",
      method: "PUT" as const,
      path: `/api/v2/asks/${tree.asks.card}/state`,
    };
    await page.setViewportSize({ height: 900, width: 1440 });
    await withIssuePage(page.context(), "alice");
    await page.clock.install();
    await gotoIssue(page, presetPath(tree.card.key, "dashboard"));
    const card = itemOf(waitingOf(issuePage(page)), { id: tree.asks.card, kind: "approval" });
    const shown = { ...kept, shown: { note: keptAnswerNote, on: card } };
    const { held } = await keptAcrossReload(page, shown, async () => {
      await card.getByRole("radio", { name: /^Request changes/ }).check();
      await card.getByLabel("Reason (required)").fill(keptReason);
      await card.getByRole("button", { exact: true, name: "Answer" }).click();
    });
    await expect(card).toContainText(keptAnswerNote);
    await openDetails(page);
    await pressByKey(card.getByRole("button", { exact: true, name: "Retry" }), "Retry");
    const route = await held;

    const parentLink = detailsRow(page, PROPERTY_LABELS.parent).getByRole("link", {
      exact: true,
      name: ROOT,
    });
    await focusWithoutScroll(parentLink, "the parent's link in Details");
    await focusWithoutScroll(card.locator("[data-ask-answer]"), "the form's answer box");
    await nextFrames(page);
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    const answered = answerTo(page, "PUT", kept.path);
    await route.continue();
    expect((await answered).status(), "Dispatch did not accept the kept answer").toBe(200);
    await expect(card.locator("[data-ask-answer-form]")).toHaveCount(0);
    const landed = "the kept answer was accepted once the reader had left its form and come back";
    const onBody = `the focus is not on the page's body as ${landed}`;
    await expect.poll(() => describeFocus(page), onBody).toBe("the page's body");
    await expectStillOnBody(page, offsets, before, landed);
    await expect
      .poll(async () => (await getAsk(tree.asks.card)).ask)
      .toMatchObject({
        answer: { selected: ["Request changes"], text: keptReason },
        state: "answered",
      });
  });
});

// SLOW(>=2s): three cold `bun` starts of the real `dispatch` command, and an answer kept through a
test("kept answer accepted as the reader stays in its form: main takes the focus @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    const kept = {
      label: "Answer to",
      method: "PUT" as const,
      path: `/api/v2/asks/${tree.asks.card}/state`,
    };
    await page.setViewportSize({ height: 900, width: 1440 });
    await withIssuePage(page.context(), "alice");
    await page.clock.install();
    await gotoIssue(page, presetPath(tree.card.key, "dashboard"));
    const card = itemOf(waitingOf(issuePage(page)), { id: tree.asks.card, kind: "approval" });
    const shown = { ...kept, shown: { note: keptAnswerNote, on: card } };
    const { held } = await keptAcrossReload(page, shown, async () => {
      await card.getByRole("radio", { name: /^Request changes/ }).check();
      await card.getByLabel("Reason (required)").fill(keptReason);
      await card.getByRole("button", { exact: true, name: "Answer" }).click();
    });
    await expect(card).toContainText(keptAnswerNote);
    await pressByKey(card.getByRole("button", { exact: true, name: "Retry" }), "Retry");
    const route = await held;
    await focusWithoutScroll(card.locator("[data-ask-answer]"), "the form's answer box");

    const answered = answerTo(page, "PUT", kept.path);
    await route.continue();
    expect((await answered).status(), "Dispatch did not accept the kept answer").toBe(200);
    await expect(card.locator("[data-ask-answer-form]")).toHaveCount(0);
    const stayed = "the kept answer was accepted while the reader stayed in its form";
    await expect(page.getByRole("main"), `the focus is not on main as ${stayed}`).toBeFocused();
    await expect
      .poll(async () => (await getAsk(tree.asks.card)).ask)
      .toMatchObject({
        answer: { selected: ["Request changes"], text: keptReason },
        state: "answered",
      });
  });
});

// SLOW(>=2s): four cold `bun` starts of the real `dispatch` command around the issue page and an answer written in it.
test("the person's note survives a refused Approve: the field holds Dispatch's reason, an empty line and the note, in each card of the request", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(`/issues/${tree.card.key}`);
    await page.getByRole("tab", { name: "Conversation" }).first().click();
    const card = page.locator(`[data-turn] [data-testid="ask-${tree.asks.card}"]`);
    const margin = page
      .locator(`[data-margin-item="${tree.asks.card}"]`)
      .getByTestId(`ask-${tree.asks.card}`);
    const note = "I read each statement, and I approve it.";
    await card.getByRole("radio", { name: /^Approve / }).check();
    await card.getByLabel("Note (optional)", { exact: true }).fill(note);
    await card.getByRole("button", { exact: true, name: "Answer" }).click();

    for (const each of [card, margin]) {
      await expect(each.getByRole("alert")).toContainText("Dispatch refused this approval");
      await expect(each.getByLabel("Reason (required)")).toHaveValue(`${changesReason}\n\n${note}`);
    }
  });
});

// SLOW(>=2s): three cold `bun` starts of the real `dispatch` command around the Inbox and two refused answers.
test("the Inbox card's reason field at 390 px shows a refusal of three findings whole, and stops a refusal of twenty-five at 40% of the window", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    const three = await brokenRequestUnderRoot(tree.outside, 3);
    const many = await brokenRequestUnderRoot(tree.outside, 25);
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto("/agents");
    await peekTrigger(page).click();
    await expect(drawer(page)).toBeVisible();
    for (const [ask, whole] of [
      [three, true],
      [many, false],
    ] as const) {
      const card = drawer(page).getByTestId(`ask-${ask}`);
      await expect(card).toBeVisible();
      await card.getByRole("radio", { name: /^Approve / }).check();
      await card.getByRole("button", { name: "Answer" }).click();
      await expect(card.getByRole("alert")).toContainText("Dispatch refused this approval");
      const field = card.getByLabel("Reason (required)");
      await expect(field).toHaveValue(/^Dispatch refused my approval/);
      const measured = async () => {
        const fit = await field.evaluate(reasonFit);
        const shape =
          fit.held <= fit.shown
            ? "whole"
            : Math.abs(fit.tall - fit.window * 0.4) <= 1
              ? "stops at 40% of the window"
              : "scrolls at another height";
        return `${shape}: ${fit.held} px of text, a field of ${fit.shown} px, a window of ${fit.window} px`;
      };
      await expect.poll(measured).toMatch(whole ? /^whole:/ : /^stops at 40% of the window:/);
    }
  });
});
