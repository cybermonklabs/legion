import { api, type WriteBounds } from "../../api/client";
import type { AskRead, Comment, CreateCommentInput } from "../../api/types";

/** The write and the read an ask's form makes, which every host of the ask body hands it
 *  (`inbox/AskCard.tsx`, Dashboard's items): each calls the client when it runs, so the client a
 *  test stands in for is the one called. */
export const getAskThread = (id: string): Promise<AskRead> => api.getAsk(id);
export const createReply = (
  issueKey: string,
  input: CreateCommentInput,
  bounds: WriteBounds
): Promise<Comment> => api.createComment(issueKey, input, bounds);
