/** States for proof-only inventory entries: the dashboard build poll and the table of writes'
 *  named-read proofs. */
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";

import { sessionIds } from "../../../session-ids";
import { entryChunkFromIndexHtml } from "../builders/shell";
import { defineState } from "../types";

/** Reads the built SPA's entry chunk from the `index.html` of the web dist `run-server.sh` hands
 *  the server as `DISPATCH_WEB_DIST`: `DISPATCH_E2E_WEB_DIST` where a Bazel target names the dist
 *  it built (.github/scripts/dispatch-browser-built-inputs.sh), else `web/dist`. */
function readPlacedEntryChunk(): string {
  const dispatchRoot = fileURLToPath(new URL("../../../..", import.meta.url));
  const dist = process.env.DISPATCH_E2E_WEB_DIST || resolve(dispatchRoot, "web/dist");
  const html = readFileSync(resolve(dist, "index.html"), "utf8");
  return entryChunkFromIndexHtml(html);
}

export const buildPollState = defineState({
  id: "proof-build-poll",
  fixed: { entryChunk: "/assets/index-stub.js" },
  scene: (ids) => ({ entryChunk: ids.entryChunk }),
  make: async () => ({ entryChunk: readPlacedEntryChunk() }),
});

/** A parent, a child under it and an unrelated issue that a comment on the child cites: the state
 *  in which the comment line's relation and citation bindings each name a read. */
export const proofCommentCitingState = defineState({
  id: "proof-comment-citing",
  fixed: {
    parentKey: "CORE-1",
    childKey: "CORE-2",
    citedKey: "OPS-1",
  },
  relations: (ids) => ({
    ancestors: { [ids.childKey]: [ids.parentKey] },
  }),
  scene: (ids) => ({
    parentKey: ids.parentKey,
    childKey: ids.childKey,
    citedKey: ids.citedKey,
  }),
  make: async ({ api }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    await api.createProject({ key: "OPS", name: "Operations" });
    const parent = await api.createIssue({ project: "CORE", title: "Parent issue" });
    const child = await api.createIssue({
      parent: parent.key,
      project: "CORE",
      title: "Child issue",
    });
    const cited = await api.createIssue({ project: "OPS", title: "Cited issue" });
    return {
      parentKey: parent.key,
      childKey: child.key,
      citedKey: cited.key,
    };
  },
});

/** The id of `inboxThreads.THREAD_SESSION`, which `make` answers again; typed `string` so `fixed`
 *  does not narrow it to the one literal `sessionIds` holds. */
const threadSessionId: string = sessionIds.planner;

/** A live agent session whose reply the reader has not read, for the `read_replies` binding of the
 *  agent state line. */
export const proofAgentStateState = defineState({
  id: "proof-agent-state",
  fixed: {
    sessionId: threadSessionId,
    replyId: "00000000-0000-4000-8000-000000000011",
  },
  scene: (ids) => ({
    sessionId: ids.sessionId,
    replyId: ids.replyId,
  }),
  make: async ({ api, agents, inboxThreads }) => {
    const session = inboxThreads.THREAD_SESSION;
    await agents.setLiveSessions([session]);
    const sent = await api.createAgentMessage(session.session_id, {
      body: "Check the release checklist.",
      delivery: "btw",
    });
    const reply = await api.replyToMessageDelivery(
      sent.id,
      { attempt: 1, body: "Checklist is green." },
      inboxThreads.sessionActor(session)
    );
    const replyId = "id" in reply ? reply.id : reply.reply_id;
    if (typeof replyId !== "string") {
      throw new Error(`the session's reply to message ${sent.id} answered with no reply id`);
    }
    return { sessionId: session.session_id, replyId };
  },
});

/** A comment thread the reader wrote in and the session has answered, so its read mark moves:
 *  the proof-only thread read mark, whose answer is a 204 with no body. */
export const proofThreadReadState = defineState({
  id: "proof-thread-read",
  fixed: {
    threadId: "00000000-0000-4000-8000-000000000021",
    readThrough: "2026-01-01T00:00:00Z",
  },
  scene: (ids) => ({
    threadId: ids.threadId,
    readThrough: ids.readThrough,
  }),
  make: async ({ api, inboxThreads }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const issue = await api.createIssue({ project: "CORE", title: "Thread issue" });
    const head = await api.createComment(issue.key, { body: "Can you check this?" });
    const reply = await api.createComment(
      issue.key,
      { body: "Checked and verified.", reply_to: head.id },
      inboxThreads.asSession()
    );
    return { threadId: head.id, readThrough: reply.created_at };
  },
});

/** A document the reader has read no version of, for `PUT /api/v1/me/documents/{id}/read`. */
export const proofDocumentReadState = defineState({
  id: "proof-document-read",
  fixed: {
    artifactId: "00000000-0000-4000-8000-000000000031",
  },
  scene: (ids) => ({ artifactId: ids.artifactId }),
  make: async ({ api }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const issue = await api.createIssue({ project: "CORE", title: "Spec issue" });
    const created = await api.createIssueArtifact(issue.key, {
      content: "# Notes\n\nInitial version.\n",
      name: "notes.md",
    });
    return { artifactId: created.artifact.id };
  },
});

/** An issue the reader holds no read state for, for `PUT /api/v1/me/issues/{key}/state`. */
export const proofIssueStateState = defineState({
  id: "proof-issue-state",
  fixed: {
    issueKey: "CORE-1",
  },
  scene: (ids) => ({ issueKey: ids.issueKey }),
  make: async ({ api }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const issue = await api.createIssue({ project: "CORE", title: "State issue" });
    return { issueKey: issue.key };
  },
});
