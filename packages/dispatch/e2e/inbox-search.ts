import { expect, type Locator, type Page } from "@playwright/test";

import {
  createArtifactAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  getAsk,
  mintAgentToken,
  patchIssue,
} from "./api";
import { setPendingCredentialRequests } from "./fake-broker-helpers";

export const PLANNER = {
  actor: {
    id: "e2e-nightly-planner",
    kind: "session" as const,
    origin: { session_title: "Nightly planner" },
  },
  as: "agent" as const,
};

export const AUDITOR = {
  actor: {
    id: "e2e-morning-auditor",
    kind: "session" as const,
    origin: { session_title: "Morning auditor" },
  },
  as: "agent" as const,
};

const RUNNER_SESSION = "e2e-sweep-runner";

export const SILENT_SESSION = "e2e-silent-session";

export const INBOX = "/?assignee=everyone";

const CREDENTIAL_RECORD = "record-search-alice";

export interface Seed {
  budgetAskId: string;
  clockAskId: string;
  leaseAskId: string;
  listed: number;
  replayAskId: string;
  retryAskId: string;
  runbookAskId: string;
  wakeAskId: string;
  windowAskId: string;
}

export async function seedInbox(): Promise<Seed> {
  await createProject({ key: "LEDGER", name: "Ledger service" });
  await createProject({ key: "MIRROR", name: "Mirror service" }, { login: "dave" });
  const bobsToken = await mintAgentToken("search-seed", "bob");
  const runner = {
    actor: {
      id: RUNNER_SESSION,
      kind: "session" as const,
      origin: { session_title: "Sweep runner" },
    },
    as: "agent" as const,
    token: bobsToken,
  };

  const clockIssue = await createIssue({ project: "LEDGER", title: "Clock drift" });
  await patchIssue(clockIssue.key, { priority: 0 });
  const clock = await createAsk(
    clockIssue.key,
    { question: "Which source of truth does the ledger read at startup?" },
    PLANNER
  );

  const retryIssue = await createIssue({ project: "LEDGER", title: "Retry budget" });
  await patchIssue(retryIssue.key, { priority: 1 });
  const retry = await createAsk(
    retryIssue.key,
    { question: "How many attempts before the lease is dropped?" },
    AUDITOR
  );
  const wake = await createAsk(
    retryIssue.key,
    { question: "Should a refused attempt page the operator when the drift widens?" },
    AUDITOR
  );
  const budget = await createAsk(
    retryIssue.key,
    { question: "Does the budget reset after a successful write?" },
    PLANNER
  );

  const replayIssue = await createIssue(
    { project: "MIRROR", title: "Replay window" },
    {
      login: "bob",
    }
  );
  expect(replayIssue.assignee).toBe("bob");
  await patchIssue(replayIssue.key, { priority: 2 });
  const replay = await createAsk(
    replayIssue.key,
    { question: "Does a cold start need a second pass?" },
    PLANNER
  );
  const window = await createAsk(
    replayIssue.key,
    { question: "Which window does the mirror replay first?" },
    PLANNER
  );
  await createComment(
    replayIssue.key,
    { ask_id: replay.id, body: "Cold start from which snapshot?" },
    { login: "alice" }
  );
  await expect.poll(() => getAsk(replay.id)).toMatchObject({ ask: { waiting_on: "agent" } });

  const leaseIssue = await createIssue(
    { project: "MIRROR", title: "Lease handover" },
    { as: "agent" }
  );
  expect(leaseIssue.assignee).toBe("dave");
  await patchIssue(leaseIssue.key, { priority: 3 });
  const lease = await createAsk(
    leaseIssue.key,
    { question: "Who holds the lease during a cold handover?" },
    runner
  );
  expect(lease.author).toMatchObject({ owner: "bob" });

  const document = await createProjectDocument("MIRROR", {
    content: "# Mirror runbook\n\nThe evening sweep replays what the ledger wrote.\n",
    name: "Mirror runbook",
  });
  const runbook = await createArtifactAsk(
    document.artifact.id,
    { question: "Who signs off the evening checklist?" },
    PLANNER
  );

  await setPendingCredentialRequests([
    {
      approve_url: "https://secrets.internal.example/approve/search",
      approver: "alice",
      dispatch_scopes: null,
      identifiers: ["LEDGER_API_KEY"],
      kind: "agent_secret",
      reason: "",
      record_id: CREDENTIAL_RECORD,
      requested_at: new Date().toISOString(),
      session: { enrollment: null, request: null },
    },
  ]);

  return {
    budgetAskId: budget.id,
    clockAskId: clock.id,
    leaseAskId: lease.id,
    listed: 8,
    replayAskId: replay.id,
    retryAskId: retry.id,
    runbookAskId: runbook.id,
    wakeAskId: wake.id,
    windowAskId: window.id,
  };
}

export function rows(page: Page): Locator {
  return page.locator("[data-inbox-row]");
}

export function emptyState(page: Page): Locator {
  return page.getByRole("region", { name: "Inbox empty state" });
}

export async function openInbox(page: Page, listed: number, address = INBOX): Promise<void> {
  await page.goto(address);
  await expect(rows(page)).toHaveCount(listed);
}
