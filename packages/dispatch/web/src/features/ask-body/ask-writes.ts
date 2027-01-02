import { api, type WriteBounds } from "../../api/client";
import type { AskRead, AskRewriteAnswer } from "../../api/types";

export type { AskAnswered } from "../../components/list-pane/list-types";

export const rewriteAsk = (
  id: string,
  bounds: WriteBounds,
  instructions?: string
): Promise<AskRewriteAnswer> => api.rewriteAsk(id, bounds, instructions);
export const getAskThread = (id: string): Promise<AskRead> => api.getAsk(id);
