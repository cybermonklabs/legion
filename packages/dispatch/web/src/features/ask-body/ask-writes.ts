import { api, type WriteBounds } from "../../api/client";
import type { AskRead, AskRewriteAnswer } from "../../api/types";

export type AskAnswered = (askId: string) => void;

export const rewriteAsk = (id: string, bounds: WriteBounds): Promise<AskRewriteAnswer> =>
  api.rewriteAsk(id, bounds);
export const getAskThread = (id: string): Promise<AskRead> => api.getAsk(id);
