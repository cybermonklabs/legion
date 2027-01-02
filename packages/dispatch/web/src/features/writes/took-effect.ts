import type { CommentWithTrees } from "@legion/contracts";

import { api, type CommentState, type WriteRequest } from "../../api/client";
import { routePattern } from "../../api/paths";

const COMMENT_STATE = routePattern("/api/v2/comments/{id}/state");

const STANDS: Readonly<Record<CommentState, (comment: CommentWithTrees) => boolean>> = {
  accepted: ({ suggestion }) => suggestion?.accepted === true,
  open: ({ resolved }) => !resolved,
  rejected: ({ suggestion }) => suggestion?.accepted === false,
  resolved: ({ resolved }) => resolved,
};

export async function tookEffect(request: WriteRequest | null): Promise<boolean> {
  if (request === null) return false;
  const id = COMMENT_STATE.exec(request.path)?.[1];
  if (id === undefined) return false;
  const { state } = request.body as { readonly state: CommentState };
  const read = await api.getComment(decodeURIComponent(id)).catch(() => undefined);
  return read !== undefined && STANDS[state](read.comment);
}
