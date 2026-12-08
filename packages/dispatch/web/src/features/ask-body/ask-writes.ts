import {
  api,
  type DeclineAskInput,
  type DispatchApiClient,
  type WriteBounds,
} from "../../api/client";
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
 *  test stands in for is the one called. The read goes through `reader`, the client the thread
 *  query's fetch was bound to (`readerOf`), so it names what that fetch is for. */
export const answerAsk = (id: string, input: AnswerAskInput, bounds: WriteBounds): Promise<Ask> =>
  api.answerAsk(id, input, bounds);
export const declineAsk = (id: string, input: DeclineAskInput, bounds: WriteBounds): Promise<Ask> =>
  api.declineAsk(id, input, bounds);
export const rewriteAsk = (id: string, bounds: WriteBounds): Promise<AskRewriteAnswer> =>
  api.rewriteAsk(id, bounds);
export const getAskThread = (id: string, reader: DispatchApiClient): Promise<AskRead> =>
  reader.getAsk(id);
export const createReply = (
  issueKey: string,
  input: CreateCommentInput,
  bounds: WriteBounds
): Promise<Comment> => api.createComment(issueKey, input, bounds);
