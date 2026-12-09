import { api, type DeclineAskInput, type ReplyPageQuery, type WriteBounds } from "../../api/client";
import type {
  AnswerAskInput,
  Ask,
  AskRead,
  AskRewriteAnswer,
  Comment,
  CreateCommentInput,
} from "../../api/types";

/** An answer recorded by Dispatch. */
export type AskAnswered = (askId: string) => void;

/** The writes and the read an ask's form makes, which every host of the ask body hands it
 *  (`inbox/AskCard.tsx`, Dashboard's items): each calls the client when it runs, so the client a
 *  test stands in for is the one called. */
export const answerAsk = (id: string, input: AnswerAskInput, bounds: WriteBounds): Promise<Ask> =>
  api.answerAsk(id, input, bounds);
export const declineAsk = (id: string, input: DeclineAskInput, bounds: WriteBounds): Promise<Ask> =>
  api.declineAsk(id, input, bounds);
/** The ask with its thread: every reply, or under `page` one page of them, which Threads' opened
 *  record alone reads (dispatch://INFRA-6935, S10). A read with no page calls the client as it
 *  always did, with the id alone. */
export const getAskThread = (id: string, page?: ReplyPageQuery): Promise<AskRead> =>
  page === undefined ? api.getAsk(id) : api.getAsk(id, page);
export const rewriteAsk = (id: string, bounds: WriteBounds): Promise<AskRewriteAnswer> =>
  api.rewriteAsk(id, bounds);
export const createReply = (
  issueKey: string,
  input: CreateCommentInput,
  bounds: WriteBounds
): Promise<Comment> => api.createComment(issueKey, input, bounds);
