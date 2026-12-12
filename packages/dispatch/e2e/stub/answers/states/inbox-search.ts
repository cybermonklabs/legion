/** States of `e2e/inbox-search.stub.e2e.ts`.
 *
 *  - `inbox-search`: eight questions across `LEDGER` and `MIRROR`, three agent authors, three
 *    assignees and one project document, plus one pending credential request, from the words of
 *    `inbox-search-texts.ts`, in the order the file's seed wrote them. Every write follows the one
 *    before it, so the Inbox's newest-first order within a band never ties.
 *  - `inbox-search-stepped`: three questions of the planner's in `STEP`, the question the column
 *    will keep written last so it heads the list. No credential request waits.
 *
 *  The fake broker's credential request goes through `fake-broker-helpers.ts`; every other write
 *  goes through the API. */
import {
  AUDITOR,
  PLANNER,
  RUNNER,
  RUNNER_OWNER,
  RUNNER_TOKEN_NAME,
  SEARCH_CLOCK,
  SEARCH_LEASE,
  SEARCH_LEDGER,
  SEARCH_MIRROR,
  SEARCH_MIRROR_OWNER,
  SEARCH_REPLAY,
  SEARCH_RETRY,
  SEARCH_RUNBOOK,
  type Seed,
  searchCredentialRequest,
} from "../../../inbox-search-texts";
import { defineState, type StateHarness } from "../types";

/** Waits until the reader's reply has handed the question's turn to its agent, which the server
 *  records after it answers the reply. */
async function waitingOnAgent(api: StateHarness["api"], askId: string): Promise<void> {
  const deadline = Date.now() + 10_000;
  for (;;) {
    if ((await api.getAsk(askId)).ask.waiting_on === "agent") return;
    if (Date.now() > deadline) throw new Error(`the question ${askId} never waited on its agent`);
    await Bun.sleep(50);
  }
}

export const inboxSearchState = defineState({
  id: "inbox-search",
  fixed: {
    clockIssue: "LEDGER-1",
    clockAsk: "7250b35f-67f7-4558-8415-0ece99b740a9",
    retryIssue: "LEDGER-2",
    retryAsk: "21533d0b-d470-405e-a66e-2bc6cee6d055",
    wakeAsk: "050e0ba4-9b7f-4a00-9d4e-6d95f89005ec",
    budgetAsk: "d510d896-e7e1-40cc-a164-d6e0b0fa9ebe",
    replayIssue: "MIRROR-1",
    replayAsk: "b917b1cc-eb2f-4a0e-8b71-50d08d632998",
    windowAsk: "8da945fe-e02e-484c-b7cf-b0e0892aa047",
    replayReply: "478c9582-3e99-4aef-8d0a-4ef6428b0281",
    leaseIssue: "MIRROR-2",
    leaseAsk: "16079d0c-8165-493c-953d-a136812fa15d",
    documentId: "8e8be831-2d85-460f-8b8f-bde871b7a6c8",
    runbookAsk: "5c433ad7-d687-4da3-b1da-5504341d28b6",
  },
  scene: (ids): Seed => ({
    budgetAskId: ids.budgetAsk,
    clockAskId: ids.clockAsk,
    leaseAskId: ids.leaseAsk,
    listed: 8,
    replayAskId: ids.replayAsk,
    retryAskId: ids.retryAsk,
    runbookAskId: ids.runbookAsk,
    wakeAskId: ids.wakeAsk,
    windowAskId: ids.windowAsk,
  }),
  make: async ({ api, fakeBroker }) => {
    await api.createProject(SEARCH_LEDGER);
    await api.createProject(SEARCH_MIRROR, { login: SEARCH_MIRROR_OWNER });
    // The owner a session's ask carries is the owner of the credential that wrote it, never a
    // field of the body, so bob's own token is what puts `bob` in that row's author.
    const runner = { ...RUNNER, token: await api.mintAgentToken(RUNNER_TOKEN_NAME, RUNNER_OWNER) };

    const clockIssue = await api.createIssue({
      project: SEARCH_LEDGER.key,
      title: SEARCH_CLOCK.title,
    });
    await api.patchIssue(clockIssue.key, { priority: SEARCH_CLOCK.priority });
    const clock = await api.createAsk(clockIssue.key, { question: SEARCH_CLOCK.question }, PLANNER);

    const retryIssue = await api.createIssue({
      project: SEARCH_LEDGER.key,
      title: SEARCH_RETRY.title,
    });
    await api.patchIssue(retryIssue.key, { priority: SEARCH_RETRY.priority });
    const retry = await api.createAsk(retryIssue.key, { question: SEARCH_RETRY.retry }, AUDITOR);
    const wake = await api.createAsk(retryIssue.key, { question: SEARCH_RETRY.wake }, AUDITOR);
    const budget = await api.createAsk(retryIssue.key, { question: SEARCH_RETRY.budget }, PLANNER);

    const replayIssue = await api.createIssue(
      { project: SEARCH_MIRROR.key, title: SEARCH_REPLAY.title },
      { login: SEARCH_REPLAY.owner }
    );
    if (replayIssue.assignee !== SEARCH_REPLAY.owner) {
      throw new Error(
        `${replayIssue.key} is ${replayIssue.assignee}'s, not ${SEARCH_REPLAY.owner}'s`
      );
    }
    await api.patchIssue(replayIssue.key, { priority: SEARCH_REPLAY.priority });
    const replay = await api.createAsk(
      replayIssue.key,
      { question: SEARCH_REPLAY.replay },
      PLANNER
    );
    const window = await api.createAsk(
      replayIssue.key,
      { question: SEARCH_REPLAY.window },
      PLANNER
    );
    const reply = await api.createComment(
      replayIssue.key,
      { ask_id: replay.id, body: SEARCH_REPLAY.reply },
      { login: "alice" }
    );
    await waitingOnAgent(api, replay.id);

    const leaseIssue = await api.createIssue(
      { project: SEARCH_MIRROR.key, title: SEARCH_LEASE.title },
      { as: "agent" }
    );
    if (leaseIssue.assignee !== SEARCH_MIRROR_OWNER) {
      throw new Error(
        `${leaseIssue.key} is ${leaseIssue.assignee}'s, not ${SEARCH_MIRROR_OWNER}'s`
      );
    }
    await api.patchIssue(leaseIssue.key, { priority: SEARCH_LEASE.priority });
    const lease = await api.createAsk(leaseIssue.key, { question: SEARCH_LEASE.question }, runner);
    if (lease.author.kind !== "session" || lease.author.owner !== RUNNER_OWNER) {
      throw new Error(`the runner's question carries no owner ${RUNNER_OWNER}`);
    }

    const document = await api.createProjectDocument(SEARCH_MIRROR.key, {
      content: SEARCH_RUNBOOK.content,
      name: SEARCH_RUNBOOK.name,
    });
    const runbook = await api.createArtifactAsk(
      document.artifact.id,
      { question: SEARCH_RUNBOOK.question },
      PLANNER
    );

    await fakeBroker.setPendingCredentialRequests([
      searchCredentialRequest(new Date().toISOString()),
    ]);

    return {
      clockIssue: clockIssue.key,
      clockAsk: clock.id,
      retryIssue: retryIssue.key,
      retryAsk: retry.id,
      wakeAsk: wake.id,
      budgetAsk: budget.id,
      replayIssue: replayIssue.key,
      replayAsk: replay.id,
      windowAsk: window.id,
      replayReply: reply.id,
      leaseIssue: leaseIssue.key,
      leaseAsk: lease.id,
      documentId: document.artifact.id,
      runbookAsk: runbook.id,
    };
  },
});

export interface InboxSearchSteppedScene {
  /** The question that heads the list, which the column keeps. */
  readonly top: string;
}

/** The three questions, oldest first: the list heads its band with the newest ask, so the one
 *  the column keeps is written last and stands above both rows the text `cold` leaves. */
const STEPPED = [
  { question: "Does a cold start need a second pass?", title: "Cold replay" },
  { question: "Who holds the cold lease?", title: "Cold lease handover" },
  {
    question: "Which source of truth does the ledger read at startup?",
    title: "Ledger clock drift",
  },
] as const;

export const inboxSearchSteppedState = defineState({
  id: "inbox-search-stepped",
  fixed: {
    replayIssue: "STEP-1",
    replayAsk: "d2f50e6e-96b0-4d34-8676-b0273b5fb14d",
    leaseIssue: "STEP-2",
    leaseAsk: "4cdddc1c-546d-4218-accb-fcb59871cf3b",
    topIssue: "STEP-3",
    topAsk: "f221e853-be94-42c4-a5ac-ef6bd9d50bd7",
  },
  scene: (ids): InboxSearchSteppedScene => ({ top: ids.topAsk }),
  make: async ({ api }) => {
    await api.createProject({ key: "STEP", name: "Step service" });
    const made: { issue: string; ask: string }[] = [];
    for (const { question, title } of STEPPED) {
      const issue = await api.createIssue({ project: "STEP", title });
      const ask = await api.createAsk(issue.key, { question }, PLANNER);
      made.push({ issue: issue.key, ask: ask.id });
    }
    const [replay, lease, top] = made;
    if (replay === undefined || lease === undefined || top === undefined) {
      throw new Error("the state made fewer than three questions");
    }
    return {
      replayIssue: replay.issue,
      replayAsk: replay.ask,
      leaseIssue: lease.issue,
      leaseAsk: lease.ask,
      topIssue: top.issue,
      topAsk: top.ask,
    };
  },
});
