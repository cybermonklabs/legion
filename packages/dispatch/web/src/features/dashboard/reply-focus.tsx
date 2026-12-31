import { createContext, type ReactNode, useContext, useLayoutEffect, useRef } from "react";

import { isReadRefusal } from "../../api/client";
import { authorText } from "../issue-page/page-structure";

interface ReplyFocus {
  readonly enter: () => void;
  readonly finish: () => void;
  readonly leave: (control: Element | null) => void;
}

export const DashboardReplyFocus = createContext<ReplyFocus | null>(null);

function useReplyRemoval(focus: ReplyFocus | null) {
  const box = useRef<HTMLDivElement>(null);
  const latest = useRef(focus);
  latest.current = focus;
  useLayoutEffect(
    () => () => {
      const view = box.current;
      const control = view?.ownerDocument.activeElement ?? null;
      latest.current?.leave(view?.contains(control) ? control : null);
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
    <div onFocus={focus?.enter} ref={box}>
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
