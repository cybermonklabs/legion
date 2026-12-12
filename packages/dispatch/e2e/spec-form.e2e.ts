/** @stack real the server's refusal of an approval for the form of The Spec is the assertion, read
 *  through the real `dispatch` command and the page */
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { presetPath } from "../web/src/features/issue-page/issue-address";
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
import { drawer, openDrawerRow, peekTrigger } from "./inbox-drawer";
import { inboxPane, inboxRow, paneApprovalCard, paneCardOf } from "./inbox-pane";
import { inboxAt } from "./inbox-pane-scroll";
import { gotoIssue, issuePage, issueRead, openDetails } from "./issue-page";
import { liveUpdateTakesTheParentLink, parentIssueLink } from "./issue-page-h";
import { withIssuePage } from "./issue-page-option";
import { answerTo, outage, pendingWrites, watchWrites } from "./keyed-writes";
import { stopTrying } from "./pick-writes";
import { safariPress } from "./safari-press";
import { navigateInApp } from "./sends";
import { expect, type Locator, type Page, type Route, test } from "./test";

/**
 * The form of The Spec, end to end: Dispatch refuses an approval request, and a person's approval,
 * when a text of a document under the root of The Spec breaks the form, and the refusal names the
 * node and the rule. The real `dispatch` command (`e2e/dispatch-cli.ts`) and a real browser drive
 * the real server, whose root is `STE-1`: `e2e/run-server.sh` names it in `DISPATCH_SPEC_ROOTS`
 * unless the caller's `DISPATCH_E2E_SPEC_ROOTS` names another root.
 *
 * The first four rows seed the same tree in the project STE. The root, an issue outside it, and
 * four issues whose spec holds one statement of three sentences. Three of them are under the issue
 * outside the root when the agent asks for their approval, so Dispatch opens those requests, which
 * is the control of the gate's scope. Then two of them move under the root, so the person's
 * approval of them is judged; the third stays outside until the reopen row moves it. The fourth is
 * under the root from the start, and the agent's request of it is refused.
 *
 * The last two rows seed the list of terms instead: the root's terms.md defines `session`, the
 * agent asks for its approval, and the person approves it in the Inbox. One issue under the root
 * then defines `session` again, or a term that only the agent's unapproved version of terms.md
 * defines.
 */

/** The root of The Spec that `e2e/run-server.sh` names for every harness server. */
const ROOT = "STE-1";
/** The node of the one statement every spec of the tree holds. */
const node = "keep-each-message";
/** A statement of three sentences, where the form allows one or two. */
const threeSentences =
  "Dispatch keeps each message. Dispatch indexes each message. Dispatch shows each message.";
/** What every refusal and every listing says of that statement. */
const detail = "it has 3 sentences, and a statement has one or two";
/** The refusal's line for it in spec.md version 1. */
const findingLine = `- statement ${node} in spec.md version 1: ${detail}.`;
/** The control of the form in the other direction: two sentences of 25 words each, which no rule
 *  refuses (`twentyFiveWords`, `internal/dispatch/api/spec_form_routes_test.go`). */
const twentyFiveWords =
  "Dispatch shows the person each question of each issue that the person follows, with the time of the question and the name of its project. " +
  "Dispatch shows the person each approval request that waits on the person, with the document, its version and the short summary that its agent wrote.";
/** The text a person's refused approval sends to the author with Request changes. */
const changesReason = [
  "Dispatch refused my approval, because 1 text breaks the form of The Spec.",
  findingLine,
  "Fix each text, then request approval again.",
].join("\n");
const approvalRefusal =
  "Dispatch refused this approval, because 1 text breaks the form of The Spec.";
/** A laptop's width, where the Inbox drawer opens over the Agents page and draws an approval as
 *  its own card, answered by Approve and the request for changes. */
const CARD_WIDTH = 1100;
/** The agent's own writes, as the session the command runs as. */
const agent = { actor: { id: cliSession, kind: "session" as const }, as: "agent" as const };

function spec(statement: string): string {
  return `# Spec\n\n:::requirement{#${node}}\n${statement}\n:::\n`;
}

/** What a run printed, both streams: a refusal goes to stderr and an answer to stdout. */
function printed(run: CliRun): string {
  return `${run.stdout}${run.stderr}`;
}

/** The ids of the open approval requests of an issue. */
async function openRequests(issue: string): Promise<string[]> {
  return (await listIssueAsks(issue))
    .filter((ask) => ask.kind === "approval" && ask.state === "open")
    .map((ask) => ask.id);
}

/** The one open approval request of an issue, which the seed opened. */
async function theOpenRequest(issue: string): Promise<string> {
  const open = await openRequests(issue);
  expect(open, `the open approval requests of ${issue}`).toHaveLength(1);
  return open[0] ?? "";
}

/** The command's own home and state directory for one row, removed when the row ends. */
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
  // e2e/run-server.sh names this key, so the seed must make it.
  expect(root.key).toBe(ROOT);
  const outside = await createIssue({ project: "STE", title: "Work outside The Spec" });
  // The four specs hold the same statement on purpose, so creation is told they are no
  // duplicates (`force`), which it would otherwise refuse as near copies.
  const broken = (parent: string, title: string) =>
    createIssue({ force: true, parent, project: "STE", spec: spec(threeSentences), title });
  const header = await broken(outside.key, "Approved from the header");
  const card = await broken(outside.key, "Approved from the Inbox card");
  const reopened = await broken(outside.key, "Closed and reopened");
  const requested = await broken(root.key, "Requested by the agent");
  // Outside the root no text is judged: the agent's request of each opens.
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

/** An issue whose spec holds `count` statements of three sentences, each a finding, and whose
 *  request the agent opened outside the root before the issue moved under it, so the person's
 *  approval of it is judged. */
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

/** The height of the reason field and of the text it holds, and the height of the window. */
function reasonFit(field: HTMLTextAreaElement) {
  return {
    held: field.scrollHeight,
    shown: field.clientHeight,
    tall: field.getBoundingClientRect().height,
    window: window.innerHeight,
  };
}

/** The definition of `session` that the person approves in the root's terms.md. */
const sessionDefinition =
  "One conversation of an agent, with its id, in which the agent does its work.";
/** A second definition of `session`, which the form refuses under the root. */
const otherSession = "The record of one agent process in Envoy.";
/** The definition of a term that the approved list does not hold. */
const leaseDefinition = "The time for which a session holds an issue.";
/** The one statement of a spec that defines terms, which breaks no rule. */
const oneSentence = "Dispatch keeps each message for 72 hours.";
/** The line `spec-form --terms` prints for the approved `session`. */
const sessionListLine = `session: ${sessionDefinition} (terms.md version 1 of ${ROOT})`;

/** A term line as the form reads one under a `Terms` heading, without its list marker: an edit
 *  replaces the text of a list item and keeps its marker. */
function termLine(term: string, definition: string): string {
  return `**${term}**: ${definition}`;
}

/** A spec of one statement and a `## Terms` list that defines each of `lines`. */
function specWithTerms(...lines: string[]): string {
  const items = lines.map((line) => `- ${line}`).join("\n");
  return `# Spec\n\n:::requirement{#${node}}\n${oneSentence}\n:::\n\n## Terms\n\n${items}\n`;
}

/**
 * The root of The Spec with its terms.md, which defines `session`. The agent asks for its approval
 * through the real command, and the signed-in person approves it in the Inbox: only a version that
 * a person approved counts for the list of terms.
 */
async function seedApprovedTerms(page: Page, home: string): Promise<{ terms: string }> {
  await createProject({ key: "STE", name: "The Spec" });
  const root = await createIssue({ project: "STE", title: "The Spec" });
  // e2e/run-server.sh names this key, so the seed must make it.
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
  // The root's terms.md is judged too, and its one definition of one sentence breaks no rule.
  expect(requested.code, printed(requested)).toBe(0);
  expect(requested.stdout).toContain(
    "Dispatch read the form of 0 statements, 0 claims, 0 purposes and 1 definition: no text breaks it."
  );
  await page.goto("/");
  // The card the reading column draws the request in holds Approve (the design's Part 2, 9.6
  // row 4).
  const askId = await theOpenRequest(ROOT);
  await (await paneApprovalCard(page, askId))
    .getByRole("button", { exact: true, name: "Approve" })
    .click();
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

    // (a) to (b2) each read their own output, so each is its own reported check
    // (`expect.soft`): a run where one of them is wrong says which.
    // (a) The request is refused, with the code, the finding and the next step, and opens nothing.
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

    // (b) spec-form shows the same finding before a request.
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

    // (b2) The walk lists each issue under the root with its spec, and the issue outside it not.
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

    // (d) The agent fixes the statement, and the request opens and says what Dispatch read.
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
    // The header's own Approve, named apart from the card's: the Needs you card of the same
    // request now draws its own Approve too (the design's 9.2 row 10d).
    const approve = page
      .getByTestId("issue-review")
      .getByRole("button", { exact: true, name: "Approve" });
    await approve.click();
    // The header's last line names Request changes. The Needs you card of the same request shows
    // the refusal too, and its last line names Answer.
    const refusal = page
      .getByRole("alert")
      .filter({ hasText: "To send these findings to the author, choose Request changes." });
    await expect(refusal).toContainText(findingLine);
    await expect(refusal).toContainText(
      "To send these findings to the author, choose Request changes."
    );
    await expect(page.getByRole("button", { name: /^Approved/ })).toHaveCount(0);
    // The refusal is an answer, which the header shows: the press keeps the focus, and the
    // shell's corner lists no Retry that Dispatch can only refuse again.
    await expect(approve).toBeFocused();
    await expect(page.getByTestId("pending-writes")).toHaveCount(0);

    await page.getByRole("button", { exact: true, name: "Request changes" }).click();
    const dialog = page.getByRole("dialog", { name: "Request changes" });
    const reason = dialog.getByLabel("Reason");
    await expect(reason).toHaveValue(changesReason);
    // The field shows the whole reason it opens with, so the person reads what Request changes
    // sends to the author without scrolling inside a two-line box.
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
    // This row reads the question's own card in the drawer, over another page, in the row a
    // press opens: the drawer's other rows are short rows with their mark checkboxes (the
    // design's Part 2, 9.1). The next row reads the reading column's card.
    await page.goto("/agents");
    await peekTrigger(page).click();
    await openDrawerRow(page, tree.asks.card);
    const card = drawer(page).getByTestId(`ask-${tree.asks.card}`);
    await expect(card).toBeVisible();
    // The card answers an approval with its own two controls and no option rows and no Answer
    // button (the design's Part 2, 9.2 row 10d).
    await card.getByRole("button", { exact: true, name: "Approve" }).click();
    await expect(card.getByRole("alert")).toContainText(
      "Dispatch refused this approval, because 1 text breaks the form of The Spec."
    );
    await expect(card.getByRole("alert")).toContainText(findingLine);
    // The card has picked Request changes itself, so its last line names the press left, and
    // that press keeps the focus.
    const send = card.getByRole("button", { exact: true, name: "Send request for changes" });
    await expect(card.getByRole("alert")).toContainText(
      "To send these findings to the author, choose Send request for changes."
    );
    await expect(card.getByRole("alert")).not.toContainText("choose Request changes.");
    // The refusal gives the focus to the reason it filled, which the reader reads and may add
    // to before the press that sends it (`useAnswerFormFocus`).
    await expect(card.getByLabel("Reason (required)")).toBeFocused();
    await expect(card.getByLabel("Reason (required)")).toHaveValue(changesReason);

    await send.click();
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

    const sent = watchWrites(page, "POST", `/api/v1/asks/${askId}/answer`);
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(inboxAt(askId));
    // The reading column draws the request in its card, which holds the one Approve and, once
    // Dispatch refuses it, Send request for changes with the reason it wrote (the design's
    // Part 2, 9.2 row 10d).
    const pane = inboxPane(page);
    const approve = pane.getByRole("button", { exact: true, name: "Approve" });
    await approve.click();

    const alert = pane.getByRole("alert");
    await expect(alert).toHaveCount(1);
    await expect(alert).toContainText(approvalRefusal);
    await expect(alert).toContainText(findingLine);
    const reason = pane.getByLabel("Reason (required)");
    await expect(reason).toHaveValue(changesReason);
    await expect(reason).toBeFocused();
    expect(sent.map(({ input }) => input)).toEqual([
      expect.objectContaining({ selected: ["Approve"] }),
    ]);

    await pane.getByRole("button", { exact: true, name: "Send request for changes" }).click();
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

  const sent = watchWrites(page, "POST", `/api/v1/asks/${ask.id}/answer`);
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(inboxAt(ask.id));
  const pane = inboxPane(page);
  // The card's one Approve, which the reading column draws in the request's card.
  await pane.getByRole("button", { exact: true, name: "Approve" }).click();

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

    // The Inbox lists the card's request, which is still open, so its list is drawn; the
    // reopened request is not in it.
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

    // The request is refused: the finding names the term and the document that defines it.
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

    // The list of terms shows the definition to use, with the document that defines it.
    const list = await runDispatch(["spec-form", "--issue", change.key, "--terms"], home);
    expect.soft(list.code, printed(list)).toBe(0);
    expect.soft(list.stdout).toContain(sessionListLine);

    // The agent removes the second definition, and the request opens.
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
    // The agent's version 2 replaces `session` with `lease`, and no person approves it.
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

// The issue page's Needs you card is a second place where the person presses Approve. The
// answer takes the request's row out of the Inbox read while it is out, and the refusal puts it
// back, which draws the card again: the refusal, the pick and the focus survive that redraw, and
// one more press sends the findings to the author.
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
    // The card answers an approval with Approve and, once Dispatch refuses it, Send request
    // for changes with the reason it wrote (the design's 9.2 row 10d).
    await card.getByRole("button", { exact: true, name: "Approve" }).click();
    await expect(card.getByRole("alert")).toContainText(
      "Dispatch refused this approval, because 1 text breaks the form of The Spec."
    );
    await expect(card.getByRole("alert")).toContainText(findingLine);
    await expect(card.getByRole("alert")).toContainText(
      "To send these findings to the author, choose Send request for changes."
    );
    const answer = card.getByRole("button", { exact: true, name: "Send request for changes" });
    const reason = card.getByLabel("Reason (required)");
    await expect(reason).toHaveValue(changesReason);
    await expect(reason).toBeFocused();

    await answer.click();
    await expect.poll(async () => (await getAsk(tree.asks.card)).ask.state).toBe("answered");
    const ref = `dispatch://${tree.card.key}/ask/${tree.asks.card}`;
    const read = await runDispatch(["read", "--ref", ref], home);
    expect(read.code, printed(read)).toBe(0);
    expect(read.stdout).toContain("- Selected: Request changes");
    expect(read.stdout).toContain(`- Text: ${changesReason}`);
  });
});

// The issue page's Conversation tab shows the request in a card of its own, beside the Needs you
// card of the margin. The refusal belongs to the request, so both cards show it and pick Request
// changes. The focus stays on Reason in the card that the person pressed: the margin's card takes
// no focus, and the page does not move to it.
// SLOW(>=2s): four cold `bun` starts of the real `dispatch` command around the issue page and an answer written in it.
test("the person's refused Approve on the Conversation tab's card keeps the focus in that card, and the Needs you card beside it shows the refusal too", async ({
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
    await card.getByRole("button", { exact: true, name: "Approve" }).click();

    for (const each of [card, margin]) {
      await expect(each.getByRole("alert")).toContainText(
        "Dispatch refused this approval, because 1 text breaks the form of The Spec."
      );
      await expect(
        each.getByRole("button", { exact: true, name: "Send request for changes" })
      ).toBeVisible();
      await expect(each.getByLabel("Reason (required)")).toHaveValue(changesReason);
    }
    const reason = card.getByLabel("Reason (required)");
    await expect(reason).toBeFocused();
    // An absence window: the margin's card, drawn with the refusal, must not take the focus
    // after.
    await page.waitForTimeout(1000);
    await expect(reason).toBeFocused();
    expect(await margin.evaluate((element) => element.contains(document.activeElement))).toBe(
      false
    );
  });
});

// One request has one refusal on the page. A refused Approve in the issue page's header shows in
// the Needs you card of the same request, which picks Request changes with the reason, and a
// refused Approve in that card shows in the header. The focus stays where the person pressed.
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
    const approve = page
      .getByTestId("issue-review")
      .getByRole("button", { exact: true, name: "Approve" });

    await page.goto(`/issues/${tree.header.key}`);
    const headerCard = page
      .locator(`[data-margin-item="${tree.asks.header}"]`)
      .getByTestId(`ask-${tree.asks.header}`);
    await approve.click();
    await expect(headerRefusal).toContainText(findingLine);
    await expect(headerCard.getByRole("alert")).toContainText(
      "To send these findings to the author, choose Send request for changes."
    );
    await expect(
      headerCard.getByRole("button", { exact: true, name: "Send request for changes" })
    ).toBeVisible();
    await expect(headerCard.getByLabel("Reason (required)")).toHaveValue(changesReason);
    await expect(approve).toBeFocused();

    await page.goto(`/issues/${tree.card.key}`);
    const card = page
      .locator(`[data-margin-item="${tree.asks.card}"]`)
      .getByTestId(`ask-${tree.asks.card}`);
    await card.getByRole("button", { exact: true, name: "Approve" }).click();
    await expect(card.getByRole("alert")).toContainText(findingLine);
    await expect(headerRefusal).toContainText(findingLine);
    await expect(card.getByLabel("Reason (required)")).toBeFocused();
  });
});

// The new issue page's Dashboard answers a request in place with its ask body, and a refused
// Approve gives the focus the press owes to Reason, where the person pressed. A focus on the body
// as the refusal comes says only that a control went, not who took it. Here the person moves to the
// parent's link in Details while the answer is out, and the parent is then cleared in Dispatch: the
// page reads the issue again through its live feed, the link goes, and the focus falls to the
// body, where the refusal leaves it, scrolling nothing. An ask body that took any focus on the
// body as the refusal came for the press's own (`form-refusals.ts`) would move it to Reason.
// Dispatch judges the answer as it comes, with the issue under the root, and the route holds its
// refusal from the page until the parent is cleared: an issue outside the root is not judged. The
// body is read again two frames later, so a late move fails the row too.
// SLOW(>=2s): four cold `bun` starts of the real `dispatch` command around the new issue page, and
// a refusal held across a write made in Dispatch, which the page reads through its live feed.
test("the person's refused Approve on Dashboard that comes after a live update took away the control they moved to leaves the focus on the body", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    await page.setViewportSize({ height: 900, width: 1440 });
    await withIssuePage(page.context(), "alice");
    const { held } = await holdFirstRequest(page, /\/api\/v1\/asks\/[^/]+\/answer$/, {
      method: "POST",
    });
    await gotoIssue(page, presetPath(tree.card.key, "dashboard"));
    await openDetails(page);
    const card = itemOf(waitingOf(issuePage(page)), { id: tree.asks.card, kind: "approval" });
    const answer = card.getByRole("button", { exact: true, name: "Approve" });
    await answer.focus();
    await expect(answer).toBeFocused();
    await page.keyboard.press("Enter");
    const route = await held;
    const refused = await route.fetch();
    expect(refused.status(), "Dispatch did not refuse the approval").toBe(409);
    expect(await refused.json()).toMatchObject({ code: "SPEC_FORM" });

    // While the answer is out the person moves to the parent's link, and the parent is cleared.
    await liveUpdateTakesTheParentLink(page, tree.card.key, ROOT);
    await nextFrames(page);
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    await route.fulfill({ response: refused });
    await expect(card.getByRole("alert")).toContainText(
      "Dispatch refused this approval, because 1 text breaks the form of The Spec."
    );
    await expect(card.getByLabel("Reason (required)")).toHaveValue(changesReason);
    await expectStillOnBody(page, offsets, before, "the refusal came");
  });
});

// The Inbox's reading column answers a request with its own Approve, whose press watches the
// reader from then on (`pressOn`, `form-refusals.ts`). Approve says Approving… while the answer is
// out, so the row holds the button it presses by its element, found once before the press, and
// reads that the same button stays in the page and keeps the focus while the answer is held. Here
// the person presses it and, while the answer is out, goes to the issue's Dashboard in the app,
// which takes the column out of the page. They move to the parent's link in Details, and the
// parent is then cleared in Dispatch: the page reads the issue again through its live feed, the
// link goes, and the focus falls to the body.
// Once the reader moved, a focus a live update left on the body is not the press's, so no surface
// of the request drawn after the press takes it, the Dashboard's ask body included, which shows
// the refusal and picks Request changes: the focus stays on the body, scrolling nothing. An ask
// body that took any focus on the body for the press's own would move it to Reason. Dispatch
// judges the answer as it comes, with the issue under the root, and the route holds its refusal
// from the page until the parent is cleared: an issue outside the root is not judged. The body is
// read again two frames later, so a late move fails the row too.
// SLOW(>=2s): three cold `bun` starts of the real `dispatch` command around the Inbox and the new
// issue page, and a refusal held across a write made in Dispatch, which the page reads through its
// live feed.
test("the person's refused Approve in the Inbox's reading column that comes after a live update took away the control they moved to leaves the focus on the body", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    await page.setViewportSize({ height: 900, width: 1440 });
    await withIssuePage(page.context(), "alice");
    const { held } = await holdFirstRequest(page, /\/api\/v1\/asks\/[^/]+\/answer$/, {
      method: "POST",
    });
    await page.goto(inboxAt(tree.asks.card));
    const columnCard = paneCardOf(page, tree.asks.card);
    const approveControl = columnCard.getByRole("button", { exact: true, name: "Approve" });
    await expect(approveControl, "the reading column's card draws no one Approve").toHaveCount(1);
    // The count above waited for exactly one Approve, and `elementHandle` waits for a match
    // itself, so the handle read here is never null.
    const approve = await approveControl.elementHandle();
    if (approve === null) throw new Error("the reading column's card draws no Approve");
    const answers = await approve.evaluate((button) => {
      const form = button instanceof HTMLButtonElement ? button.form : null;
      return form?.dataset.askAnswerForm;
    });
    expect(answers, "the card's Approve sends no form of the card").toBe(tree.asks.card);
    await approve.click();
    const route = await held;
    await nextFrames(page);
    expect(
      await approve.evaluate((button) => button.isConnected && button === document.activeElement),
      "the Approve pressed left the page or the focus while the answer is held"
    ).toBe(true);
    const refused = await route.fetch();
    expect(refused.status(), "Dispatch did not refuse the approval").toBe(409);
    expect(await refused.json()).toMatchObject({ code: "SPEC_FORM" });

    // While the answer is out the person goes to the issue's Dashboard, which takes the reading
    // column out of the page, then moves to the parent's link, and the parent is cleared.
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
    await expect(card.getByLabel("Reason (required)")).toHaveValue(changesReason);
    await expectStillOnBody(page, offsets, before, "the refusal came");
  });
});

/** What the note of a review that a reload left unconfirmed says on the Review group's chip, as
 *  its surface draws it from the tab's storage (`keptNote`). */
const keptReviewNote = "Dispatch has not confirmed your review: it may have been made.";
/** The reason of the kept Request changes, which Dispatch records without judging it: only an
 *  Approve is judged for the form of The Spec. */
const keptReason = "Split the statement into one or two sentences.";

/** The issue page's Review group, which draws the chip of the issue's document with its Approve,
 *  its Request changes and what the chip says of the reader's reviews (`IssueSidebarGroups`). */
function reviewGroup(page: Page): Locator {
  return page.getByTestId("issue-review");
}

/** The refusal the Review group's chip shows under its actions, whose last line names Request
 *  changes. */
function reviewRefusal(page: Page): Locator {
  return reviewGroup(page)
    .getByRole("alert")
    .filter({ hasText: "To send these findings to the author, choose Request changes." });
}

/** The parts of a write a reload kept, as a surface draws it again from the tab's storage
 *  (`KeptWriteNotice`). */
interface KeptWriteParts {
  /** The Discard beside the line of the note and its Retry. */
  readonly discard: Locator;
  /** The note, the paragraph in the line of its Retry (`QueryError`). */
  readonly note: Locator;
  /** The surface's one Retry. */
  readonly retry: Locator;
}

/** The write a reload kept, as `surface` draws it again (`KeptWriteNotice`), read by its elements
 *  and its controls rather than by its words. */
function keptWriteNotice(surface: Locator): KeptWriteParts {
  const retry = surface.getByRole("button", { exact: true, name: "Retry" });
  const line = retry.locator("xpath=..");
  return {
    discard: line.locator("xpath=..").getByRole("button", { exact: true, name: "Discard" }),
    note: line.locator(":scope > p"),
    retry,
  };
}

/** Moves the focus to `target` with no scroll, so the page stands where the row reads it, and
 *  reads that it holds the focus; `what` names it in the failure. */
async function focusWithoutScroll(target: Locator, what: string): Promise<void> {
  await target.evaluate((element) => (element as HTMLElement).focus({ preventScroll: true }));
  await expect(target, `${what} took no focus`).toBeFocused();
}

/** Presses `control` from the keyboard: the focus goes to it with no scroll, and Enter. */
async function pressByKey(control: Locator, what: string): Promise<void> {
  await focusWithoutScroll(control, what);
  await control.page().keyboard.press("Enter");
}

/**
 * Leaves the reader's write to `write.path` kept across a reload, as a write Dispatch never
 * answered: `press` makes it while every attempt fails at the connection (`outage`), and the
 * page's own clock passes the send deadline. A write with no `write.card` is then ended with
 * Pending changes' Stop trying, and its row says it is not confirmed. A write with `write.card`
 * is left late instead, since an ask body's answer stopped there leaves no kept write for the card
 * to draw: the clock passes `KEPT_SEND_RESUME_MS` since the press, so the reload keeps the answer
 * without making it again. The page then loads again, which draws the write from the tab's
 * storage on the surface it is of, with Retry and Discard: `write.card` draws its note in the line
 * of its one Retry, with its Discard beside that line (`keptWriteNotice`). Each state is read
 * before the next step. The outage then ends, and the first request after it, the row's Retry, is
 * held for the row to answer (`holdFirstRequest`). `write.label` is the start of the write's name
 * in Pending changes. The caller installs the page's clock before it opens the page.
 */
async function keptAcrossReload(
  page: Page,
  write: {
    /** The card that draws the kept answer again after the reload. */
    readonly card?: Locator;
    readonly label: string;
    readonly path: string;
  },
  press: () => Promise<void>
): Promise<{ held: Promise<Route> }> {
  const network = await outage(page, `**${write.path}`, "POST");
  const attempts = watchWrites(page, "POST", write.path);
  await press();
  await expect
    .poll(() => attempts.length, `no attempt of "${write.label}" went out`)
    .toBeGreaterThan(0);
  await page.clock.fastForward(SEND_DEADLINE_MS + 1);
  const stop = stopTrying(page, write.label);
  const row = pendingWrites(page).getByRole("listitem").filter({ hasText: write.label });
  if (write.card === undefined) {
    await stop.click();
    await expect(row).toContainText(`Not confirmed: ${write.label}`);
  } else {
    await expect(stop, `"${write.label}" is not late`).toBeVisible();
    await page.clock.fastForward(KEPT_SEND_RESUME_MS);
  }
  await page.reload();
  await issueRead(page);
  if (write.card === undefined) {
    await expect(row).toContainText(`Not confirmed: ${write.label}`);
  } else {
    const kept = keptWriteNotice(write.card);
    await expect(kept.retry, "the card draws no one Retry of the kept write").toHaveCount(1);
    await expect(kept.note, "the card draws no note in the line of its Retry").toHaveCount(1);
    await expect(kept.discard, "the card draws no Discard beside that line").toHaveCount(1);
    await expect(kept.note).toBeVisible();
    await expect(kept.retry).toBeVisible();
    await expect(kept.discard).toBeVisible();
  }
  network.end();
  return holdFirstRequest(page, new RegExp(`${write.path}$`), { method: "POST" });
}

// A review a reload left unconfirmed is drawn again from the tab's storage in the new issue page's
// Review group, and its Retry there records the reader's press (`pressOn`), which Dispatch's
// refusal of the form reads back (`pressOfKeptRetry`, `form-refusals.ts`): the refusal owes the
// focus to Approve only while that press stands. Every read of the review - Approve, the kept
// note, its Retry and the refusal - is the Review group's, where the issue page draws the chip
// and its actions. Here the reader moves to the parent's link in Details while the Retry is out,
// and the parent is then cleared in Dispatch: the page reads the issue again through its live
// feed, the link goes, and the focus falls to the body, where the refusal leaves it, scrolling
// nothing. A refusal that made a press of its own as it came would move the focus to Approve.
// Dispatch judges the Retry as it comes, with the issue under the root, and the route holds its
// refusal from the page until the parent is cleared. The body is read again two frames later, so
// a late move fails the row too. `@webkit` for the keyed write path's storage across a reload and
// for a hand-on after a live update took away the control the reader moved to, both of which the
// `webkit` project lists.
// SLOW(>=2s): three cold `bun` starts of the real `dispatch` command, an Approve kept through a
// reload of the new issue page, and its Retry held across a write made in Dispatch.
test("Review group kept Approve refused after the reader moved: body keeps the focus @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    const spec = await getArtifact(tree.header.primary_artifact_id);
    const review = {
      label: `Approval on ${spec.name}`,
      path: `/api/v1/artifacts/${tree.header.primary_artifact_id}/reviews`,
    };
    await page.setViewportSize({ height: 900, width: 1440 });
    await withIssuePage(page.context(), "alice");
    await page.clock.install();
    await gotoIssue(page, `/issues/${tree.header.key}`);
    const approve = reviewGroup(page).getByRole("button", { exact: true, name: "Approve" });
    const { held } = await keptAcrossReload(page, review, () => approve.click());
    const kept = keptWriteNotice(reviewGroup(page));
    await expect(kept.note).toContainText(keptReviewNote);
    await openDetails(page);
    await pressByKey(kept.retry, "Retry");
    const route = await held;
    const refused = await route.fetch();
    expect(refused.status(), "Dispatch did not refuse the kept Approve").toBe(409);
    expect(await refused.json()).toMatchObject({ code: "SPEC_FORM" });

    // While the Retry is out the person moves to the parent's link, and the parent is cleared.
    await liveUpdateTakesTheParentLink(page, tree.header.key, ROOT);
    await nextFrames(page);
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    await route.fulfill({ response: refused });
    await expect(reviewRefusal(page)).toContainText(findingLine);
    const landed = "the Review group's kept Approve was refused after the reader moved";
    await expectStillOnBody(page, offsets, before, landed);
  });
});

// The same kept review, whose Retry the reader presses as Safari presses a button: the press
// walks the focus to the nearest element above Retry with a `tabindex`, outside the chip, and the
// reader moves it nowhere after. Retry leaves the page as its write goes out. Dispatch's refusal
// then gives the focus the press owes to Approve, as a refused press of Approve itself does: the
// press is the reader's own act and still stands. `@webkit` for Safari's press, which the `webkit`
// project lists (`safariPress`): the row fails in every engine where the refusal answers only a
// focus inside the chip.
// SLOW(>=2s): three cold `bun` starts of the real `dispatch` command, and an Approve kept through
// a reload of the new issue page.
test("Review group kept Approve refused as the reader stays: Approve takes the focus @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    const spec = await getArtifact(tree.header.primary_artifact_id);
    const review = {
      label: `Approval on ${spec.name}`,
      path: `/api/v1/artifacts/${tree.header.primary_artifact_id}/reviews`,
    };
    await page.setViewportSize({ height: 900, width: 1440 });
    await withIssuePage(page.context(), "alice");
    await page.clock.install();
    await gotoIssue(page, `/issues/${tree.header.key}`);
    const approve = reviewGroup(page).getByRole("button", { exact: true, name: "Approve" });
    const { held } = await keptAcrossReload(page, review, () => approve.click());
    const kept = keptWriteNotice(reviewGroup(page));
    await expect(kept.note).toContainText(keptReviewNote);
    await safariPress(kept.retry);
    const route = await held;
    const refused = await route.fetch();
    expect(refused.status(), "Dispatch did not refuse the kept Approve").toBe(409);
    expect(await refused.json()).toMatchObject({ code: "SPEC_FORM" });

    await route.fulfill({ response: refused });
    await expect(reviewRefusal(page)).toContainText(findingLine);
    const stayed = "the Review group's kept Approve was refused while the reader stayed";
    await expect(approve, `the focus is not on Approve as ${stayed}`).toBeFocused();
  });
});

// An answer a reload left unconfirmed is drawn again from the tab's storage in the Dashboard's ask
// body, inside its answer form, and its Retry there records the reader's press with the form it
// was made in (`pressOn`, `formPlaceAtPress`), which Dispatch's refusal of the form reads back
// (`pressOfKeptRetry`): the refusal owes the focus to Reason only while that press stands. Here
// the reader moves to the parent's link in Details while the Retry is out, and the parent is then
// cleared in Dispatch, so the focus falls to the body. The refusal shows and picks Request changes,
// and leaves the focus on the body, scrolling nothing. A refusal that made a press of its own as it
// came would move the focus to Reason. `@webkit` for the keyed write path's storage across a
// reload and for a hand-on after a live update took away the control the reader moved to, both
// of which the `webkit` project lists.
// SLOW(>=2s): three cold `bun` starts of the real `dispatch` command, an answer kept through a
// reload of the new issue page, and its Retry held across a write made in Dispatch.
test("Dashboard kept Approve refused after the reader moved: body keeps the focus @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    const kept = { label: "Answer to", path: `/api/v1/asks/${tree.asks.card}/answer` };
    await page.setViewportSize({ height: 900, width: 1440 });
    await withIssuePage(page.context(), "alice");
    await page.clock.install();
    await gotoIssue(page, presetPath(tree.card.key, "dashboard"));
    const card = itemOf(waitingOf(issuePage(page)), { id: tree.asks.card, kind: "approval" });
    const answer = card.getByRole("button", { exact: true, name: "Approve" });
    const { held } = await keptAcrossReload(page, { ...kept, card }, async () => {
      await answer.click();
    });
    await openDetails(page);
    await pressByKey(keptWriteNotice(card).retry, "Retry");
    const route = await held;
    const refused = await route.fetch();
    expect(refused.status(), "Dispatch did not refuse the kept answer").toBe(409);
    expect(await refused.json()).toMatchObject({ code: "SPEC_FORM" });

    // While the Retry is out the person moves to the parent's link, and the parent is cleared.
    await liveUpdateTakesTheParentLink(page, tree.card.key, ROOT);
    await nextFrames(page);
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    await route.fulfill({ response: refused });
    await expect(card.getByRole("alert")).toContainText(approvalRefusal);
    await expect(card.getByLabel("Reason (required)")).toHaveValue(changesReason);
    const landed = "the answer form's kept Approve was refused after the reader moved";
    await expectStillOnBody(page, offsets, before, landed);
  });
});

// The same kept answer, whose Retry the reader presses as Safari presses a button: the press
// walks the focus to the nearest element above Retry with a `tabindex`, which holds the form, and
// the reader moves it nowhere after. Retry leaves the page as its write goes out. Dispatch's
// refusal picks Request changes and gives the focus the press owes to Reason, the press its last
// line names. `@webkit` for Safari's press, which the `webkit` project lists (`safariPress`): the
// row fails in every engine where the refusal answers only a focus inside the form.
// SLOW(>=2s): three cold `bun` starts of the real `dispatch` command, and an answer kept through a
// reload of the new issue page.
test("Dashboard kept Approve refused as the reader stays: Reason takes the focus @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    const kept = { label: "Answer to", path: `/api/v1/asks/${tree.asks.card}/answer` };
    await page.setViewportSize({ height: 900, width: 1440 });
    await withIssuePage(page.context(), "alice");
    await page.clock.install();
    await gotoIssue(page, presetPath(tree.card.key, "dashboard"));
    const card = itemOf(waitingOf(issuePage(page)), { id: tree.asks.card, kind: "approval" });
    const answer = card.getByRole("button", { exact: true, name: "Approve" });
    const { held } = await keptAcrossReload(page, { ...kept, card }, async () => {
      await answer.click();
    });
    await safariPress(keptWriteNotice(card).retry);
    const route = await held;
    const refused = await route.fetch();
    expect(refused.status(), "Dispatch did not refuse the kept answer").toBe(409);
    expect(await refused.json()).toMatchObject({ code: "SPEC_FORM" });

    await route.fulfill({ response: refused });
    await expect(card.getByRole("alert")).toContainText(approvalRefusal);
    const reason = card.getByLabel("Reason (required)");
    await expect(reason).toHaveValue(changesReason);
    const stayed = "the answer form's kept Approve was refused while the reader stayed";
    await expect(reason, `the focus is not on Reason as ${stayed}`).toBeFocused();
  });
});

// A kept answer that Dispatch records closes the form, and the form's close lands the focus on the
// nearest focusable ancestor outside the card, `main` on Dashboard, only where the close is the
// reader's: while the kept Retry's press stands (`justAnsweredByReader`, `useAskAnswerForm.ts`).
// Any other close leaves a focus in the form on the body (`handOffFocus`). The reader presses the
// card's Retry from the keyboard, which captures the form, moves to the parent's link in Details
// while the Retry is out, which ends that press, and comes back into the form's answer box: the
// return grants nothing new. Dispatch then records the answer, the record stands in the form's
// place, and the focus is on the body, scrolling nothing. A landing that counted the close as the
// reader's would move the focus to `main`. The held request is let through to Dispatch rather
// than fetched and fulfilled: Dispatch records the answer as it takes the request and tells the
// page through its live feed, and the page must hear the write's own answer before any read that
// feed starts. `@webkit` for the keyed write path's storage across a reload, which the `webkit`
// project lists, and for the focus a form's going takes, which this engine drops with no
// `focusout`.
// SLOW(>=2s): three cold `bun` starts of the real `dispatch` command, and an answer kept through a
// reload of the new issue page.
test("kept answer accepted after the reader left and returned: body keeps focus @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    const kept = { label: "Answer to", path: `/api/v1/asks/${tree.asks.card}/answer` };
    await page.setViewportSize({ height: 900, width: 1440 });
    await withIssuePage(page.context(), "alice");
    await page.clock.install();
    await gotoIssue(page, presetPath(tree.card.key, "dashboard"));
    const card = itemOf(waitingOf(issuePage(page)), { id: tree.asks.card, kind: "approval" });
    const { held } = await keptAcrossReload(page, { ...kept, card }, async () => {
      await card.getByRole("button", { exact: true, name: "Request changes" }).click();
      await card.getByLabel("Reason (required)").fill(keptReason);
      await card.getByRole("button", { exact: true, name: "Send request for changes" }).click();
    });
    await openDetails(page);
    await pressByKey(keptWriteNotice(card).retry, "Retry");
    const route = await held;

    // While the Retry is out the person moves out of the form, then back into its answer box.
    const parentLink = parentIssueLink(page, ROOT);
    await expect(parentLink, "Details draws no link to the parent").toHaveCount(1);
    await focusWithoutScroll(parentLink, "the parent's link in Details");
    await focusWithoutScroll(card.locator("[data-ask-answer]"), "the form's answer box");
    await nextFrames(page);
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    const answered = answerTo(page, "POST", kept.path);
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

// The same kept answer, whose Retry the reader presses from the keyboard, which captures the
// form, and who then moves the focus to the form's answer box without leaving the form. The
// Retry's press stands, so the record that takes the form's place as Dispatch records the answer
// is the reader's close, and the focus goes to the nearest focusable ancestor outside the card:
// `main` on Dashboard. The held request is let through to Dispatch for the reason the row above
// gives. `@webkit` for the keyed write path's storage across a reload, which the `webkit` project
// lists, and for the focus a form's going takes, which this engine drops with no `focusout`.
// SLOW(>=2s): three cold `bun` starts of the real `dispatch` command, and an answer kept through a
// reload of the new issue page.
test("kept answer accepted as the reader stays in its form: main takes the focus @webkit", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    const kept = { label: "Answer to", path: `/api/v1/asks/${tree.asks.card}/answer` };
    await page.setViewportSize({ height: 900, width: 1440 });
    await withIssuePage(page.context(), "alice");
    await page.clock.install();
    await gotoIssue(page, presetPath(tree.card.key, "dashboard"));
    const card = itemOf(waitingOf(issuePage(page)), { id: tree.asks.card, kind: "approval" });
    const { held } = await keptAcrossReload(page, { ...kept, card }, async () => {
      await card.getByRole("button", { exact: true, name: "Request changes" }).click();
      await card.getByLabel("Reason (required)").fill(keptReason);
      await card.getByRole("button", { exact: true, name: "Send request for changes" }).click();
    });
    await pressByKey(keptWriteNotice(card).retry, "Retry");
    const route = await held;
    await focusWithoutScroll(card.locator("[data-ask-answer]"), "the form's answer box");

    const answered = answerTo(page, "POST", kept.path);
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

// Nothing that the person typed is lost: after a refused Approve the reason field holds Dispatch's
// reason, then one empty line, then the person's note as it was. The draft belongs to the request,
// so the Needs you card beside the pressed Conversation card shows the same text.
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
    await card.getByLabel("Note (optional)", { exact: true }).fill(note);
    // The card's own Approve sends the note with it (the design's 9.2 row 10d): an approval's box
    // is named Note (optional), as its placeholder reads, until a pick needs a reason, and Reason
    // (required) then.
    await card.getByRole("button", { exact: true, name: "Approve" }).click();

    for (const each of [card, margin]) {
      await expect(each.getByRole("alert")).toContainText("Dispatch refused this approval");
      await expect(each.getByLabel("Reason (required)")).toHaveValue(`${changesReason}\n\n${note}`);
    }
  });
});

// The reason field of the Inbox card grows with the reason Dispatch wrote, up to half the height
// of the window, and scrolls past that: a reason of three findings that is shorter than half the
// window shows whole on a phone, and one of twenty-five stops at half the window, so Answer stays
// on the screen. The refusal above the field lists each finding.
// SLOW(>=2s): three cold `bun` starts of the real `dispatch` command around the Inbox and two refused answers.
test("the Inbox card's reason field at 390 px shows a refusal of three findings whole, and stops a refusal of twenty-five at half the window", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await withHome(async (home) => {
    const tree = await seedTree(home);
    const three = await brokenRequestUnderRoot(tree.outside, 3);
    const many = await brokenRequestUnderRoot(tree.outside, 25);
    await page.setViewportSize({ height: 844, width: 390 });
    // The question's own card, with its reason field, read in the drawer at a phone's width.
    await page.goto("/agents");
    // One Peek: the drawer holds both questions, and a second press would close it.
    await peekTrigger(page).click();
    await expect(drawer(page)).toBeVisible();
    for (const [ask, whole] of [
      [three, true],
      [many, false],
    ] as const) {
      // The drawer opens one row at a time as its card, so each question is opened in turn.
      await openDrawerRow(page, ask);
      const card = drawer(page).getByTestId(`ask-${ask}`);
      await expect(card).toBeVisible();
      await card.getByRole("button", { exact: true, name: "Approve" }).click();
      await expect(card.getByRole("alert")).toContainText("Dispatch refused this approval");
      const field = card.getByLabel("Reason (required)");
      await expect(field).toHaveValue(/^Dispatch refused my approval/);
      // Each poll answers what it measured, so a failure names the heights it read.
      const measured = async () => {
        // expect.poll calls this again until the shape it wants holds, so one reading is safe here.
        const fit = await field.evaluate(reasonFit);
        const shape =
          fit.held <= fit.shown
            ? "whole"
            : Math.abs(fit.tall - fit.window / 2) <= 1
              ? "stops at half the window"
              : "scrolls under half the window";
        return `${shape}: ${fit.held} px of text, a field of ${fit.shown} px, a window of ${fit.window} px`;
      };
      await expect.poll(measured).toMatch(whole ? /^whole:/ : /^stops at half the window:/);
    }
  });
});
