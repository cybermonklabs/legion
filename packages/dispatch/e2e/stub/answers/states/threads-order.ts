/** States of `e2e/threads-order.stub.e2e.ts`: the three threads of `threads-order.ts#seedThreads`,
 *  each a root and six replies of the Inbox's session, with the ask's own thread on `CORE-2` read
 *  through its fourth reply (`threads-order`) or its second (`threads-order-unread`).
 *
 *  The seed is the file's own one, through the API: a comment thread on `CORE-1` anchored on its
 *  spec, an answered ask on `CORE-2` and an answered decision block in `CORE-3`'s spec. The texts
 *  are `threads-order.ts`'s, which the rows read through its `REPLIES` and `foldParts`. The state
 *  is made once the spec has settled the block's answer into its second version.
 *
 *  Both states hold the same fixed ids, so a row of the unread state is served the entries of the
 *  read state wherever the thread's read mark changes nothing in the answer: neither row sends a
 *  write the fixture answers, so its list may take entries of both (inventory test row 8). */
import { compareTimestamps } from "../../../../web/src/lib/timestamps";
import { defineState, type StateHarness } from "../types";

export interface ThreadsOrderScene {
  readonly askId: string;
  readonly askIssue: string;
  readonly blockAsk: string;
  readonly blockIssue: string;
  readonly comment: string;
  readonly commentIssue: string;
}

/** The root of the comment thread, as `threads-order.ts#ROOT` writes it. */
const ROOT = "How far back does a replay go?";
/** The six replies, oldest first, as `threads-order.ts#REPLIES` writes them. */
const REPLIES = [1, 2, 3, 4, 5, 6].map((place) => `Reply ${place} about the replay budget.`);
/** The decision block of `CORE-3`'s spec, as `threads-order.ts#decisionSpec` writes it. */
export const DECISION_BLOCK = "replay-window";
const decisionSpec = [
  "# Replay window",
  "",
  "The mirror replays the ledger on a cold start.",
  "",
  `:::ask{#${DECISION_BLOCK} urgency="med" multiple="false" state="open"}`,
  "Which window does the mirror replay?",
  "",
  "- The last hour",
  "- The last day",
  ":::",
  "",
].join("\n");

/** The decision block's ask, once the server has indexed the block into the Inbox. */
async function indexedBlockAsk(api: StateHarness["api"]): Promise<string> {
  const deadline = Date.now() + 10_000;
  for (;;) {
    const row = (await api.getInbox()).find((candidate) => candidate.block_id === DECISION_BLOCK);
    if (row !== undefined) return row.id;
    if (Date.now() > deadline) {
      throw new Error(`the decision block ${DECISION_BLOCK} never reached the Inbox`);
    }
    await Bun.sleep(100);
  }
}

/** Waits until the document `artifactId` holds a version past `version`. An answer to a block's
 *  ask writes the ask's state into the block at once and arms the settlement that saves it as the
 *  document's next version once the settle delay has passed (`DISPATCH_TEST_SETTLE_DELAY`,
 *  `e2e/run-server.sh`), as `e2e/inbox-reading-pane.ts`'s seed waits for it. */
async function settledPast(
  api: StateHarness["api"],
  artifactId: string,
  version: number
): Promise<void> {
  const deadline = Date.now() + 10_000;
  for (;;) {
    if ((await api.latestVersion(artifactId)) > version) return;
    if (Date.now() > deadline) {
      throw new Error(`document ${artifactId} never settled past version ${version}`);
    }
    await Bun.sleep(100);
  }
}

function threadsOrderState(id: string, readThrough: number) {
  return defineState({
    id,
    fixed: {
      sessionId: "019a1c01-0d7b-7a2a-8e93-4a5b6c7d8e01",
      commentIssue: "CORE-1",
      commentId: "6b392f54-559b-4837-b0b5-6b64fbd1dbef",
      commentSpecId: "566cc70d-cf50-4464-a64e-0c015b611783",
      commentBlockId: "f52cc5d6-ba94-4193-a422-c00eb52768a2",
      askIssue: "CORE-2",
      askId: "4c82479e-ad9a-4043-8ad4-a3df0c2729ad",
      blockIssue: "CORE-3",
      blockSpecId: "2c343125-92b4-40d5-a38e-f7292750ba88",
      blockAskId: "19d4bd10-00cb-485a-8461-19915eeb7925",
      blockAnsweredAt: "2026-12-04T18:11:32.477144Z",
    },
    scene: (ids): ThreadsOrderScene => ({
      askId: ids.askId,
      askIssue: ids.askIssue,
      blockAsk: ids.blockAskId,
      blockIssue: ids.blockIssue,
      comment: ids.commentId,
      commentIssue: ids.commentIssue,
    }),
    make: async ({ agents, api, inboxThreads }) => {
      const session = inboxThreads.THREAD_SESSION;
      const asSession = inboxThreads.asSession(session);
      await agents.setLiveSessions([session]);
      await api.createProject({ key: "CORE", name: "Core" });

      const commentIssue = await api.createIssue({
        project: "CORE",
        spec: "# Replay budget\n\nThe mirror replays the ledger on a cold start.\n",
        title: "Replay budget",
      });
      const comment = await api.createComment(commentIssue.key, {
        anchor: { artifact: "spec", quote: "replays the ledger" },
        body: ROOT,
      });
      for (const body of REPLIES) {
        await api.createComment(commentIssue.key, { body, reply_to: comment.id }, asSession);
      }

      const askIssue = await api.createIssue({ project: "CORE", title: "Lease handover" });
      const ask = await api.createAsk(
        askIssue.key,
        { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship the lease handover?" },
        asSession
      );
      await api.answerAsk(ask.id, { expected_edited_at: null, selected: ["Ship"] });
      for (const body of REPLIES) {
        await api.createComment(askIssue.key, { ask_id: ask.id, body }, asSession);
      }

      // Forced, as the seed's own create is: its one meaning sentence is the comment issue's too.
      const blockIssue = await api.createIssue({
        force: true,
        project: "CORE",
        spec: decisionSpec,
        title: "Replay window",
      });
      const blockAskId = await indexedBlockAsk(api);
      const unanswered = await api.latestVersion(blockIssue.primary_artifact_id);
      await api.answerAsk(blockAskId, { expected_edited_at: null, selected: ["The last hour"] });
      for (const body of REPLIES) {
        await api.createComment(blockIssue.key, { ask_id: blockAskId, body }, asSession);
      }
      // The entries answer the spec as its settlement leaves it, at its second version; a read
      // inside the settle delay answers the first, unsettled, so the state waits for the second.
      await settledPast(api, blockIssue.primary_artifact_id, unanswered);
      // The ask's answer and kept markdown both use Go's UTC RFC 3339 time, with every
      // fractional digit (asks.AnsweredAtValue); keep the string rather than parsing a Date.
      const blockAnsweredAt = (await api.getAsk(blockAskId)).ask.answer?.at;
      if (blockAnsweredAt === undefined) {
        throw new Error(`the decision block's ask ${blockAskId} holds no answer time`);
      }

      // The ask's own thread read through its `readThrough`th reply (`readAskThrough`): its
      // replies are the only comments on its issue.
      const replies = (await api.listComments(askIssue.key)).sort((left, right) =>
        compareTimestamps(left.created_at, right.created_at)
      );
      const through = replies[readThrough - 1];
      if (through === undefined) throw new Error(`${askIssue.key} holds no reply ${readThrough}`);
      await api.markThreadRead(ask.id, through.created_at);

      const [commentDetail, blockDetail] = await Promise.all([
        api.getIssue(commentIssue.key),
        api.getIssue(blockIssue.key),
      ]);
      const commentBlockId = comment.anchor?.block_id;
      if (commentBlockId === undefined || commentBlockId === null) {
        throw new Error("the anchored root comment has no block");
      }
      return {
        sessionId: session.session_id,
        commentIssue: commentIssue.key,
        commentId: comment.id,
        commentSpecId: commentDetail.primary_artifact_id,
        commentBlockId,
        askIssue: askIssue.key,
        askId: ask.id,
        blockIssue: blockIssue.key,
        blockSpecId: blockDetail.primary_artifact_id,
        blockAskId,
        blockAnsweredAt,
      };
    },
  });
}

/** The ask's thread read through reply 4, so the fold holds four and replies 5 and 6 show. */
export const threadsOrderReadState = threadsOrderState("threads-order", 4);

/** The ask's thread read through reply 2, leaving four replies unread. */
export const threadsOrderUnreadState = threadsOrderState("threads-order-unread", 2);
