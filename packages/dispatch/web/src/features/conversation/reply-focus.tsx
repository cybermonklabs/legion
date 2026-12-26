import { createContext, type ReactNode, useContext, useMemo, useRef } from "react";

export interface ReplyFocusKeeper {
  readonly onReply: (replyId: string) => boolean;
  readonly keepReply: (replyId: string | undefined) => void;
  readonly leaveReply: (replyId: string) => void;
}

const noKeeper: ReplyFocusKeeper = {
  keepReply: () => {},
  leaveReply: () => {},
  onReply: () => false,
};

const ReplyFocusContext = createContext<ReplyFocusKeeper>(noKeeper);

export function ReplyFocusKeeperProvider({ children }: { children: ReactNode }): ReactNode {
  const kept = useRef<string | undefined>(undefined);
  const leaving = useRef(false);
  const keeper = useMemo<ReplyFocusKeeper>(() => {
    const hold = (replyId: string | undefined) => {
      kept.current = replyId;
      leaving.current = false;
    };
    return {
      keepReply: hold,
      leaveReply: (replyId) => {
        if (kept.current !== replyId) return;
        leaving.current = true;
        queueMicrotask(() => {
          if (!leaving.current) return;
          kept.current = undefined;
          leaving.current = false;
        });
      },
      onReply: (replyId) => {
        if (kept.current !== replyId) return false;
        leaving.current = false;
        return true;
      },
    };
  }, []);
  return <ReplyFocusContext.Provider value={keeper}>{children}</ReplyFocusContext.Provider>;
}

export function useReplyFocusKeeper(): ReplyFocusKeeper {
  return useContext(ReplyFocusContext);
}
