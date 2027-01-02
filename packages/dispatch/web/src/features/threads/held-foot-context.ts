import { createContext, useContext } from "react";

export const InHeldFoot = createContext(false);

export function useInHeldFoot(): boolean {
  return useContext(InHeldFoot);
}

export const FootReplySent = createContext(false);

export function useFootReplySent(): boolean {
  return useContext(FootReplySent);
}

export const ReplyQuoteInFoot = createContext(false);

export function useReplyQuoteInFoot(): boolean {
  return useContext(ReplyQuoteInFoot);
}
