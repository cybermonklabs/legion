/** @stack real close withdraws asks server-side, then reopen and version history are re-read */
import type { Actor } from "../web/src/api/types";
import {
  createAsk,
  createIssue,
  createProject,
  editArtifact,
  getArtifact,
  getArtifactText,
  getArtifactVersion,
  getIssue,
  patchIssue,
  requestApproval,
  withOpenedAsk,
} from "./api";
import {
  connectedDot,
  countDocumentSockets,
  documentEditor,
  pickVersion,
  reconnectedSockets,
} from "./editor";
import { inboxRow } from "./inbox-pane";
import { marginShell } from "./issue-page";
import { type Browser, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const asker = { actor: { id: "e2e-seed", kind: "session" } as Actor, as: "agent" as const };

const PROBE = { intervals: [50, 50, 100, 200, 500] };

function reviewRow(page: Page): Locator {
  return marginShell(page).getByTestId("issue-review");
}

const decisionBlock =
  ':::ask{#decision urgency="high" multiple="false" state="open"}\nShip now?\n\n- Ship: Release it\n- Hold: Wait for review\n:::\n';

const storedDecision = ':::ask{#decision urgency="high" multiple="false"}\n';
const storedResolvedDecision =
  ':::ask{#decision urgency="high" multiple="false" state="resolved"}\n';

async function decisionState(artifactId: string): Promise<string | undefined> {
  const text = await getArtifactText(artifactId);
  expect(text.markdown).toContain(storedDecision);
  return text.asks?.find((entry) => entry.block_id === "decision")?.state;
}

async function newestVersion(artifactId: string): Promise<number> {
  const { versions } = await getArtifact(artifactId, { login: "alice" });
  return Math.max(...(versions ?? []).map((version) => version.number));
}

interface Seeded {
  askIds: string[];
  artifactId: string;
  key: string;
}

async function seedIssue(project: string): Promise<Seeded> {
  await createProject({ key: project, name: project });
  const issue = await createIssue({
    project,
    spec: "## Plan\n\nContext.\n",
    title: "Close withdraws asks",
  });
  await editArtifact(
    issue.primary_artifact_id,
    { ops: [{ after: "end", markdown: decisionBlock, op: "insert" }] },
    asker
  );
  await expect
    .poll(
      async () =>
        ((await getIssue(issue.key)).open_asks ?? []).some((ask) => ask.block_id === "decision"),
      PROBE
    )
    .toBe(true);
  const block = ((await getIssue(issue.key)).open_asks ?? []).find(
    (ask) => ask.block_id === "decision"
  );
  if (block === undefined) {
    throw new Error("the decision block was not indexed");
  }
  const [plain, requested] = await Promise.all([
    createAsk(issue.key, { question: "Which region first?" }, asker),
    requestApproval(issue.primary_artifact_id, {}, asker),
  ]);
  const approval = withOpenedAsk(requested);
  return {
    askIds: [plain.id, block.id, approval.ask.id],
    artifactId: issue.primary_artifact_id,
    key: issue.key,
  };
}

interface Opened {
  decision: Locator;
  inbox: Page;
  page: Page;
  sockets: () => number;
}

async function openIssueAndInbox(
  browser: Browser,
  seeded: Seeded,
  { clock = false }: { clock?: boolean } = {}
): Promise<Opened> {
  const alice = await asUser(browser, "alice");
  const inbox = await alice.newPage();
  const page = await alice.newPage();
  const sockets = countDocumentSockets(page, seeded.artifactId);
  if (clock) await page.clock.install();
  await Promise.all([inbox.goto("/"), page.goto(`/issues/${seeded.key}/spec`)]);
  for (const id of seeded.askIds) {
    await expect(inboxRow(inbox, id)).toBeVisible();
  }
  const decision = documentEditor(page).locator('[data-dispatch-ask-block="decision"]');
  await expectOpenDecision(decision);
  await expect(page.getByTestId("issue-whose-turn")).toHaveText("Waiting on you · 3");
  await expect(reviewRow(page).getByRole("button", { name: "Awaiting approval" })).toBeVisible();
  return { decision, inbox, page, sockets };
}

async function expectOpenDecision(decision: Locator): Promise<void> {
  await expect(decision.getByRole("radio", { name: "Ship Release it" })).toBeVisible();
  await expect(decision.getByRole("textbox", { name: "Ask a question back" })).toBeVisible();
  await expect(decision.getByTestId("ask-resolution-badge")).toHaveCount(0);
}

async function expectWithdrawn(
  { decision, inbox, page }: Opened,
  seeded: Seeded,
  closer: string
): Promise<void> {
  await expect(page.getByRole("button", { name: "Reopen" })).toBeVisible();
  await expect(page.getByTestId("issue-whose-turn")).toHaveCount(0);
  await expect(decision.getByTestId("ask-resolution-badge")).toHaveText("Withdrawn");
  await expect(decision).toContainText(`Withdrawn when ${closer} closed the issue`);
  await expect(decision).not.toContainText("Withdrawn by the close of");
  await expect(decision.getByRole("radio")).toHaveCount(0);
  await expect(decision.locator("[data-ask-answer]")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Awaiting approval" })).toHaveCount(0);
  await inbox.reload();
  await expect(inbox.getByText("Nothing needs you")).toBeVisible();
  for (const id of seeded.askIds) {
    await expect(inboxRow(inbox, id)).toHaveCount(0);
  }
}

// SLOW(>=2s): two pages of the issue, one of them the document editor with its own socket, then a
test("a person's Close withdraws the issue's asks and writes one version showing them resolved, and Reopen brings the asks back in one more", async ({
  browser,
}) => {
  const seeded = await seedIssue("CLOSE");
  const opened = await openIssueAndInbox(browser, seeded, { clock: true });
  const { decision, inbox, page, sockets } = opened;
  try {
    const before = await newestVersion(seeded.artifactId);
    await page.getByRole("button", { name: "Close issue" }).click();
    await expectWithdrawn(opened, seeded, "alice");

    const savedMarkdown = (await getArtifactVersion(seeded.artifactId, before)).markdown;
    expect(savedMarkdown).toContain(storedDecision);
    expect(savedMarkdown).not.toContain("state=");
    await pickVersion(page, before);
    const saved = page
      .getByRole("region", { name: `Document version ${before}` })
      .locator('[data-dispatch-ask-block="decision"]');
    await expect(saved).toContainText("Ship now?");
    await expect(saved.locator('ul[aria-label="Options"] li')).toHaveCount(2);
    await expect(saved.locator("[data-dispatch-ask-asked]")).toBeVisible();
    await expect(saved.getByRole("radio")).toHaveCount(0);
    await expect(saved.getByTestId("ask-resolution-badge")).toHaveCount(0);
    await expect(saved).not.toContainText("Withdrawn");
    await expect(saved.getByText("Resolved", { exact: true })).toBeVisible();
    await pickVersion(page, null);

    await reconnectedSockets(page, sockets, 2);
    await expect(connectedDot(page)).toHaveText("connected");
    await expect(documentEditor(page)).toHaveAttribute("contenteditable", "false");
    await expect(page.getByText("Reload to edit.")).toHaveCount(0);
    await expect.poll(() => decisionState(seeded.artifactId), PROBE).toBe("resolved");
    await expect.poll(() => newestVersion(seeded.artifactId), PROBE).toBe(before + 1);
    expect((await getArtifactVersion(seeded.artifactId, before + 1)).markdown).toContain(
      storedResolvedDecision
    );
    await page.getByRole("button", { name: "Reopen" }).click();
    await expect(page.getByRole("button", { name: "Close issue" })).toBeVisible();
    await expect(page.getByTestId("issue-whose-turn")).toHaveText("Waiting on you · 3");
    await expect(decision.getByTestId("ask-resolution-badge")).toHaveCount(0);
    await expect(decision).not.toContainText("Withdrawn");
    await reconnectedSockets(page, sockets, 3);
    await expect(connectedDot(page)).toHaveText("connected");
    await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
    await expect(page.getByText("Reload to edit.")).toHaveCount(0);
    await expectOpenDecision(decision);
    await expect(decision.getByRole("radio", { name: "Hold Wait for review" })).toBeVisible();
    await expect(reviewRow(page).getByRole("button", { name: "Awaiting approval" })).toBeVisible();
    for (const id of seeded.askIds) {
      await expect(inboxRow(inbox, id)).toBeVisible();
    }
    await page.reload();
    await reconnectedSockets(page, sockets, 4);
    await expect(connectedDot(page)).toHaveText("connected");
    await expectOpenDecision(decision);
    expect(await decisionState(seeded.artifactId)).toBe("open");
    await expect.poll(() => newestVersion(seeded.artifactId), PROBE).toBe(before + 2);
    expect((await getArtifactVersion(seeded.artifactId, before + 2)).markdown).toContain(
      storedDecision
    );
  } finally {
    await page.context().close();
  }
});

// SLOW(>=2s): the six-call seed and two pages, one of them the document editor with its own
test("an agent session's close names the session on the withdrawn decision", async ({
  browser,
}) => {
  const seeded = await seedIssue("AGENT");
  const opened = await openIssueAndInbox(browser, seeded);
  try {
    await patchIssue(
      seeded.key,
      { status: "done" },
      { actor: { id: "closer-session", kind: "session" }, as: "agent" }
    );
    await expectWithdrawn(opened, seeded, "session:closer-s…");
  } finally {
    await opened.page.context().close();
  }
});

// SLOW(>=2s): the six-call seed and two pages, one of them the document editor with its own
test("the Legion daemon's close names the daemon whole on the withdrawn decision", async ({
  browser,
}) => {
  const seeded = await seedIssue("DAEMON");
  const opened = await openIssueAndInbox(browser, seeded);
  try {
    await patchIssue(
      seeded.key,
      { status: "done" },
      { actor: { id: "legion-daemon:E2E", kind: "session" }, as: "agent" }
    );
    await expectWithdrawn(opened, seeded, "legion-daemon:E2E");
  } finally {
    await opened.page.context().close();
  }
});

test("a closed issue's document names no unsent edit to a person who typed nothing", async ({
  browser,
}) => {
  await createProject({ key: "READ", name: "READ" });
  const issue = await createIssue(
    { project: "READ", spec: "## Plan\n\nContext.\n", title: "Closed" },
    asker
  );
  await patchIssue(issue.key, { status: "done" }, asker);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    for (const load of ["first", "reload"]) {
      if (load === "first") {
        await page.goto(`/issues/${issue.key}/spec`);
      } else {
        await page.reload();
      }
      await expect(documentEditor(page)).toContainText("Context.");
      await expect(
        page.getByText("This issue is closed. Its document is read-only.")
      ).toBeVisible();
      await expect(connectedDot(page)).toHaveAccessibleName("connected");
    }
  } finally {
    await alice.close();
  }
});
