import type { Ask, Comment, CreateCommentInput } from "@legion/contracts";
import {
  createArtifactCommentRequest,
  createCommentRequest,
  type WriteRequest,
} from "../../api/client";

export function askArtifactId(ask: Pick<Ask, "artifact_id">): string {
  if (ask.artifact_id === null || ask.artifact_id === undefined) {
    throw new Error("document ask is missing its artifact id");
  }
  return ask.artifact_id;
}

export function askCommentRequest(
  ask: Pick<Ask, "artifact_id" | "id" | "issue_key">,
  text: string
): WriteRequest<Comment> {
  const input: CreateCommentInput = { ask_id: ask.id, body: text };
  if (ask.issue_key === null) {
    return createArtifactCommentRequest(askArtifactId(ask), input);
  }
  return createCommentRequest(ask.issue_key, input);
}
