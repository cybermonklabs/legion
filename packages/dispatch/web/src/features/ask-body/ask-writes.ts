import { api, type WriteBounds } from "../../api/client";
import type { AskRead, AskRewriteAnswer } from "../../api/types";

/** An answer recorded by Dispatch. */
export type AskAnswered = (askId: string) => void;

/** The rewrite and the read an ask's form makes, which every host of the ask body hands it
 *  (`inbox/AskCard.tsx`, Dashboard's items): each calls the client when it runs, so the client a
 *  test stands in for is the one called. A Rewrite of the person's own instructions passes them,
 *  and one without passes nothing in their place. */
export const rewriteAsk = (
  id: string,
  bounds: WriteBounds,
  instructions?: string
): Promise<AskRewriteAnswer> =>
  instructions === undefined
    ? api.rewriteAsk(id, bounds)
    : api.rewriteAsk(id, bounds, instructions);
export const getAskThread = (id: string): Promise<AskRead> => api.getAsk(id);
