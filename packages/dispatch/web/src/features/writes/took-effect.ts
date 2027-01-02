import type { CommentWithTrees } from "@legion/contracts";

import { api, type CommentState, type WriteRequest } from "../../api/client";
import { routePattern } from "../../api/paths";

const COMMENT_STATE = routePattern("/api/v2/comments/{id}/state");
const DIRECT_MESSAGES = routePattern("/api/v2/agents/{session_id}/messages");

const STANDS: Readonly<Record<CommentState, (comment: CommentWithTrees) => boolean>> = {
  accepted: ({ suggestion }) => suggestion?.accepted === true,
  open: ({ resolved }) => !resolved,
  rejected: ({ suggestion }) => suggestion?.accepted === false,
  resolved: ({ resolved }) => resolved,
};

function idIn(route: RegExp, path: string): string | undefined {
  const id = route.exec(path)?.[1];
  return id === undefined ? undefined : decodeURIComponent(id);
}

async function standsInThread(request: WriteRequest, key: string): Promise<boolean> {
  const comment = idIn(COMMENT_STATE, request.path);
  if (comment !== undefined) {
    const { state } = request.body as { readonly state: CommentState };
    return STANDS[state]((await api.getComment(comment)).comment);
  }
  const session = idIn(DIRECT_MESSAGES, request.path);
  if (session === undefined) return false;
  const rows = await api.listAgentComments(session);
  return rows.some((row) =>
    [row, ...(row.replies ?? [])].some((post) => post.send_request_key === key)
  );
}

export function tookEffect(request: WriteRequest | null, key: string): Promise<boolean> {
  return request === null
    ? Promise.resolve(false)
    : standsInThread(request, key).then(() => false, () => false);
}
