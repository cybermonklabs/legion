/** A separate real-stack seed for the typed agent's rendered order on both AskCard forms and a
 *  margin comment. Every author write acts for alice; the live registry keeps the current name
 *  distinct from the stamped name without aging the session between page views. */
import type { Ask } from "../web/src/api/types";
import { writer } from "./agent-name";
import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  mintAgentToken,
  requestApproval,
  withOpenedAsk,
} from "./api";

export interface AgentOrderSeed {
  approvalAsk: Ask;
  artifactId: string;
  blockingAsk: Ask;
  commentId: string;
  currentName: string;
  issueKey: string;
  sessionId: string;
  stampedName: string;
}

export async function seedAgentOrder(): Promise<AgentOrderSeed> {
  const sessionId = "e2e-order-agent";
  const currentName = "Order agent";
  const stampedName = "Order agent (stamped)";
  const quote = "The agent comments here.";
  await createProject({ default_assignee: "alice", key: "ORDER", name: "Agent order" });
  const issue = await createIssue({
    assignee: "alice",
    project: "ORDER",
    spec: quote,
    title: "Shared agent identity order",
  });
  await setLiveSessions([{ session_id: sessionId, title: currentName }]);
  const token = await mintAgentToken("agent-order-e2e", "alice");
  const ownedWriter = { ...writer(sessionId, stampedName), token };
  const blockingAsk = await createAsk(
    issue.key,
    { question: "Which order should the agent use?", urgency: "blocking" },
    ownedWriter
  );
  const approval = withOpenedAsk(await requestApproval(issue.primary_artifact_id, {}, ownedWriter));
  const comment = await createComment(
    issue.key,
    { anchor: { artifact: "spec", quote }, body: "Read the agent's name in this header." },
    ownedWriter
  );
  return {
    approvalAsk: approval.ask,
    artifactId: issue.primary_artifact_id,
    blockingAsk,
    commentId: comment.id,
    currentName,
    issueKey: issue.key,
    sessionId,
    stampedName,
  };
}
