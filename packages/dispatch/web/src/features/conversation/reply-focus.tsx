import { createContext, type ReactNode, useContext, useMemo, useRef } from "react";

export type ReplyComposerId = symbol;

export interface ReplyFocusKeeper {
  readonly onReply: (replyId: string, composer: ReplyComposerId) => boolean;
  readonly keepReply: (replyId: string, composer: ReplyComposerId) => void;
  readonly enterReply: (replyId: string, composer: ReplyComposerId) => void;
  readonly leaveReply: (replyId: string, composer: ReplyComposerId) => void;
}

const noKeeper: ReplyFocusKeeper = {
  enterReply: () => {},
  keepReply: () => {},
  leaveReply: () => {},
  onReply: () => false,
};

const ReplyFocusContext = createContext<ReplyFocusKeeper>(noKeeper);

export function ReplyFocusKeeperProvider({ children }: { children: ReactNode }): ReactNode {
  const focused = useRef(new Set<string>());
  const live = useRef(new Map<string, Set<ReplyComposerId>>());
  const leaving = useRef(new Set<string>());
  const keeper = useMemo<ReplyFocusKeeper>(() => {
    const others = (replyId: string, composer: ReplyComposerId) => {
      const held = live.current.get(replyId);
      if (held === undefined) return false;
      for (const other of held) {
        if (other !== composer) return true;
      }
      return false;
    };
    return {
      enterReply: (replyId, composer) => {
        leaving.current.delete(replyId);
        const held = live.current.get(replyId) ?? new Set<ReplyComposerId>();
        held.add(composer);
        live.current.set(replyId, held);
      },
      keepReply: (replyId, composer) => {
        leaving.current.delete(replyId);
        focused.current.add(replyId);
        const held = live.current.get(replyId) ?? new Set<ReplyComposerId>();
        held.add(composer);
        live.current.set(replyId, held);
      },
      leaveReply: (replyId, composer) => {
        const held = live.current.get(replyId);
        held?.delete(composer);
        if (held?.size === 0) live.current.delete(replyId);
        if (!focused.current.has(replyId) || others(replyId, composer)) return;
        leaving.current.add(replyId);
        queueMicrotask(() => {
          if (!leaving.current.delete(replyId)) return;
          focused.current.delete(replyId);
        });
      },
      onReply: (replyId, composer) => {
        if (!focused.current.has(replyId) || others(replyId, composer)) return false;
        leaving.current.delete(replyId);
        return true;
      },
    };
  }, []);
  return <ReplyFocusContext.Provider value={keeper}>{children}</ReplyFocusContext.Provider>;
}

export function useReplyFocusKeeper(): ReplyFocusKeeper {
  return useContext(ReplyFocusContext);
}
