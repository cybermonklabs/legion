import {
  createContext,
  type ReactNode,
  useContext,
  useEffectEvent,
  useLayoutEffect,
  useRef,
} from "react";

import { isReadRefusal } from "../../api/client";
import { authorText } from "../issue-page/page-structure";

interface ReplyFocus {
  readonly enter: () => void;
  readonly finish: () => void;
  readonly leave: (focused: boolean) => void;
}

export const DashboardReplyFocus = createContext<ReplyFocus | null>(null);

function useReplyRemoval(focus: ReplyFocus | null) {
  const box = useRef<HTMLDivElement>(null);
  const leave = useEffectEvent((focused: boolean) => focus?.leave(focused));
  useLayoutEffect(
    () => () => {
      leave(box.current?.contains(document.activeElement) === true);
    },
    []
  );
  return box;
}

export function ReplyBox({ children }: { children: ReactNode }): ReactNode {
  const focus = useContext(DashboardReplyFocus);
  const box = useReplyRemoval(focus);
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: the reply's own controls take focus.
    <div onFocus={focus?.enter} onInput={focus?.enter} ref={box}>
      {children}
    </div>
  );
}

export function ReplyRowBody({ children }: { children: ReactNode }): ReactNode {
  const box = useReplyRemoval(useContext(DashboardReplyFocus));
  return (
    <div className="space-y-2" ref={box} {...authorText}>
      {children}
    </div>
  );
}

export function readableReply<T>({ data, error }: { data: T; error: unknown }): T | undefined {
  return isReadRefusal(error) ? undefined : data;
}
