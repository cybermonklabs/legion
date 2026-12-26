import { createContext, type ReactNode, useContext, useMemo, useRef } from "react";

export interface ReplyFocusKeeper {
  readonly onReply: (replyId: string) => boolean;
  readonly keepReply: (replyId: string | undefined) => void;
}

const noKeeper: ReplyFocusKeeper = { keepReply: () => {}, onReply: () => false };

const ReplyFocusContext = createContext<ReplyFocusKeeper>(noKeeper);

export function ReplyFocusKeeperProvider({ children }: { children: ReactNode }): ReactNode {
  const kept = useRef<string | undefined>(undefined);
  const keeper = useMemo<ReplyFocusKeeper>(
    () => ({
      keepReply: (replyId) => {
        kept.current = replyId;
      },
      onReply: (replyId) => kept.current === replyId,
    }),
    []
  );
  return <ReplyFocusContext.Provider value={keeper}>{children}</ReplyFocusContext.Provider>;
}

export function useReplyFocusKeeper(): ReplyFocusKeeper {
  return useContext(ReplyFocusContext);
}
