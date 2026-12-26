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
  const leaving = useRef(new Map<string, number>());
  const tookOver = useRef(new Set<ReplyComposerId>());
  const takenOver = useRef(new Set<string>());
  const live = useRef(new Map<string, Set<ReplyComposerId>>());
  const releases = useRef(0);
  const keeper = useMemo<ReplyFocusKeeper>(
    () => ({
      enterReply: (replyId, composer) => {
        const held = live.current.get(replyId) ?? new Set<ReplyComposerId>();
        held.add(composer);
        live.current.set(replyId, held);
        if (!leaving.current.has(replyId)) return;
        tookOver.current.add(composer);
        takenOver.current.add(replyId);
      },
      keepReply: (replyId, composer) => {
        leaving.current.delete(replyId);
        takenOver.current.delete(replyId);
        tookOver.current.delete(composer);
        focused.current.add(replyId);
      },
      leaveReply: (replyId, composer) => {
        tookOver.current.delete(composer);
        const held = live.current.get(replyId);
        held?.delete(composer);
        if (held !== undefined && held.size > 0) return;
        live.current.delete(replyId);
        takenOver.current.delete(replyId);
        if (!focused.current.has(replyId)) return;
        releases.current += 1;
        const release = releases.current;
        leaving.current.set(replyId, release);
        queueMicrotask(() => {
          if (leaving.current.get(replyId) !== release) return;
          leaving.current.delete(replyId);
          if (takenOver.current.delete(replyId)) return;
          focused.current.delete(replyId);
        });
      },
      onReply: (replyId, composer) =>
        focused.current.has(replyId) && tookOver.current.has(composer),
    }),
    []
  );
  return <ReplyFocusContext.Provider value={keeper}>{children}</ReplyFocusContext.Provider>;
}

export function useReplyFocusKeeper(): ReplyFocusKeeper {
  return useContext(ReplyFocusContext);
}
