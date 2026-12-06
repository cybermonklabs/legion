/** State of `e2e/inbox-reading-pane.stub.e2e.ts`: the six questions of
 *  `inbox-reading-pane.ts#seedInbox` in project `PANE`, which every row reads. In the order the
 *  Inbox lists them: the decision block of `PANE-1`'s spec (P0), the request to approve version 4
 *  of `PANE-2`'s spec, approved at version 3 (P1), a first request to approve `PANE-3`'s spec (P2),
 *  the question in no document on `PANE-5` and the question anchored on `PANE-4`'s spec (both P3,
 *  the newer first), and the decision block of the project document `mirror-runbook.md`.
 *
 *  It writes what the seed writes, every text and edit from `inbox-reading-pane-texts.ts`, but one
 *  write after another where the seed sends its chains side by side: an issue's key is the order
 *  it was made in, so only one order of the writes gives the rows the keys and ids they were
 *  recorded with, run after run. The Inbox orders the rows by resolved priority, the person's turn
 *  and then the newest write (`api/inbox.go#listInbox`), so the two P3 questions, made one after
 *  the other, never tie. No write answers a decision block, so no document waits on a settlement. */
import {
  ANCHORED_ASK,
  ANCHORED_ISSUE,
  APPROVAL_ISSUE,
  APPROVE,
  BASELINE_EDIT,
  DECISION_BLOCK,
  DECISION_ISSUE,
  DOCUMENT_BLOCK,
  LEASE_ISSUE,
  LEASE_REQUEST,
  LEDGER_FIRST_REQUEST,
  MIRROR_FIRST_EDIT,
  MIRROR_FIRST_REQUEST,
  PANE_PROJECT,
  PLACEHOLDER_EDIT,
  PLAIN_ASK,
  PLAIN_ISSUE,
  RUNBOOK_DOCUMENT,
  type Seed,
  session,
} from "../../../inbox-reading-pane-texts";
import { defineState, type StateHarness } from "../types";

/** The Inbox row of the decision block `blockId`, once the server has indexed the block into an
 *  ask: about 150 ms after the write, as the seed measured. */
async function indexedAsk(api: StateHarness["api"], blockId: string): Promise<string> {
  const deadline = Date.now() + 10_000;
  for (;;) {
    const row = (await api.getInbox()).find((candidate) => candidate.block_id === blockId);
    if (row !== undefined) return row.id;
    if (Date.now() > deadline)
      throw new Error(`the decision block ${blockId} never reached the Inbox`);
    await Bun.sleep(50);
  }
}

export const inboxReadingPaneState = defineState({
  id: "inbox-reading-pane",
  fixed: {
    decisionIssueKey: "PANE-1",
    decisionSpecId: "e4752dac-ca36-4139-847e-60d460920a28",
    decisionAskId: "55827dfc-7547-4555-8a2c-c43c4ea489a0",
    approvalIssueKey: "PANE-2",
    approvalArtifactId: "b45e18e1-c0f8-45f1-8b0f-4daf6d46a810",
    approvalAskId: "9d0a7a6f-2c73-4797-89ab-b7f6e439b27e",
    leaseIssueKey: "PANE-3",
    firstApprovalArtifactId: "8c683fda-c6a6-4af2-83f4-75cf186c3f29",
    firstApprovalAskId: "a90a0b39-ffba-429f-b735-991609debd4e",
    anchoredIssueKey: "PANE-4",
    anchoredSpecId: "e77d3817-b771-4c2f-a79d-ba70203f71d3",
    anchoredBlockId: "7a29fc16-f877-47d9-ba25-e8b66e8a2a9e",
    anchoredAskId: "27a1f0ce-664a-4c4f-b4c1-63b6b23e24ea",
    plainIssueKey: "PANE-5",
    plainAskId: "d5c524f4-b011-4181-a812-9569b59da87c",
    documentId: "f5ecba68-521a-481f-850d-b6a244eaadae",
    documentAskId: "7a23a105-54bc-4993-8473-4e17dba4e521",
  },
  scene: (ids): Seed => ({
    anchoredAskId: ids.anchoredAskId,
    approvalArtifactId: ids.approvalArtifactId,
    approvalAskId: ids.approvalAskId,
    decisionAskId: ids.decisionAskId,
    decisionIssueKey: ids.decisionIssueKey,
    documentAskId: ids.documentAskId,
    firstApprovalArtifactId: ids.firstApprovalArtifactId,
    firstApprovalAskId: ids.firstApprovalAskId,
    plainAskId: ids.plainAskId,
  }),
  make: async ({ api }) => {
    await api.createProject(PANE_PROJECT);

    const decision = await api.createIssue({
      project: PANE_PROJECT.key,
      spec: DECISION_ISSUE.spec,
      title: DECISION_ISSUE.title,
    });
    await api.patchIssue(decision.key, { priority: DECISION_ISSUE.priority });
    const decisionAskId = await indexedAsk(api, DECISION_BLOCK);

    const approval = await api.createIssue({
      project: PANE_PROJECT.key,
      spec: APPROVAL_ISSUE.spec,
      title: APPROVAL_ISSUE.title,
    });
    await api.patchIssue(approval.key, { priority: APPROVAL_ISSUE.priority });
    const approvalArtifactId = approval.primary_artifact_id;
    await api.editArtifact(approvalArtifactId, BASELINE_EDIT, session);
    await api.editArtifact(approvalArtifactId, PLACEHOLDER_EDIT, session);
    const atThree = api.withOpenedAsk(
      await api.requestApproval(approvalArtifactId, LEDGER_FIRST_REQUEST, session)
    );
    if (atThree.version !== 3)
      throw new Error(`the first request named version ${atThree.version}`);
    await api.answerAsk(atThree.ask.id, APPROVE, { login: "alice" });
    await api.editArtifact(approvalArtifactId, MIRROR_FIRST_EDIT, session);
    const atFour = api.withOpenedAsk(
      await api.requestApproval(approvalArtifactId, MIRROR_FIRST_REQUEST, session)
    );
    if (atFour.version !== 4) throw new Error(`the second request named version ${atFour.version}`);

    const lease = await api.createIssue({
      project: PANE_PROJECT.key,
      spec: LEASE_ISSUE.spec,
      title: LEASE_ISSUE.title,
    });
    await api.patchIssue(lease.key, { priority: LEASE_ISSUE.priority });
    const firstApproval = api.withOpenedAsk(
      await api.requestApproval(lease.primary_artifact_id, LEASE_REQUEST, session)
    );
    if (firstApproval.version !== 1) {
      throw new Error(`the first handover request named version ${firstApproval.version}`);
    }

    const anchoredIssue = await api.createIssue({
      project: PANE_PROJECT.key,
      spec: ANCHORED_ISSUE.spec,
      title: ANCHORED_ISSUE.title,
    });
    await api.patchIssue(anchoredIssue.key, { priority: ANCHORED_ISSUE.priority });
    const anchored = await api.createAsk(anchoredIssue.key, ANCHORED_ASK, session);
    const anchoredBlockId = anchored.anchor?.block_id;
    if (anchoredBlockId === undefined || anchoredBlockId === null) {
      throw new Error("the anchored question names no block");
    }
    const plainIssue = await api.createIssue({
      project: PANE_PROJECT.key,
      title: PLAIN_ISSUE.title,
    });
    await api.patchIssue(plainIssue.key, { priority: PLAIN_ISSUE.priority });
    const plain = await api.createAsk(plainIssue.key, PLAIN_ASK, session);

    const { artifact: document } = await api.createProjectDocument(
      PANE_PROJECT.key,
      RUNBOOK_DOCUMENT
    );
    const documentAskId = await indexedAsk(api, DOCUMENT_BLOCK);

    return {
      decisionIssueKey: decision.key,
      decisionSpecId: decision.primary_artifact_id,
      decisionAskId,
      approvalIssueKey: approval.key,
      approvalArtifactId,
      approvalAskId: atFour.ask.id,
      leaseIssueKey: lease.key,
      firstApprovalArtifactId: lease.primary_artifact_id,
      firstApprovalAskId: firstApproval.ask.id,
      anchoredIssueKey: anchoredIssue.key,
      anchoredSpecId: anchoredIssue.primary_artifact_id,
      anchoredBlockId,
      anchoredAskId: anchored.id,
      plainIssueKey: plainIssue.key,
      plainAskId: plain.id,
      documentId: document.id,
      documentAskId,
    };
  },
});
