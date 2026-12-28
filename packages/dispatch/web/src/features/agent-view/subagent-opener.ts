import type { AgentStreamSubagent, AgentStreamSubagentsFrame } from "@legion/contracts";
import {
  createContext,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { NavigationType, useLocation, useNavigate, useNavigationType } from "react-router-dom";

export type OpenSubagent = (subagent: AgentStreamSubagent, from: HTMLElement) => void;

export const SubagentOpener = createContext<OpenSubagent | null>(null);

export type OpenableSubagent = AgentStreamSubagent & { readonly transcriptCursor: string };

const CHILD_MARK = "agentSubagent";

function openable(subagent: AgentStreamSubagent | undefined): subagent is OpenableSubagent {
  return subagent?.transcriptCursor !== undefined;
}

function stateFields(state: unknown): Readonly<Record<string, unknown>> {
  return typeof state === "object" && state !== null ? (state as Record<string, unknown>) : {};
}

function markedChild(state: unknown, sessionId: string): string | undefined {
  const mark = stateFields(stateFields(state)[CHILD_MARK]);
  return mark.session === sessionId && typeof mark.id === "string" ? mark.id : undefined;
}

export interface OpenedSubagent {
  readonly back: () => void;
  readonly child: OpenableSubagent | null;
  readonly open: OpenSubagent;
  readonly viewRef: RefObject<HTMLElement | null>;
}

export function useOpenedSubagent(
  sessionId: string,
  frame: AgentStreamSubagentsFrame | undefined,
  returnTo: RefObject<HTMLElement | null>
): OpenedSubagent {
  const navigate = useNavigate();
  const location = useLocation();
  const navigationType = useNavigationType();
  const [child, setChild] = useState<OpenableSubagent | null>(null);
  const listed = child === null ? undefined : frame?.subagents.find(({ id }) => id === child.id);
  if (child !== null && openable(listed) && listed !== child) setChild(listed);
  const opener = useRef<HTMLElement | null>(null);
  const viewRef = useRef<HTMLElement | null>(null);

  const open = useCallback<OpenSubagent>(
    (subagent, from) => {
      if (!openable(subagent)) return;
      opener.current = from;
      setChild(subagent);
      const { hash, pathname, search, state } = location;
      void navigate(
        { hash, pathname, search },
        { state: { ...stateFields(state), [CHILD_MARK]: { id: subagent.id, session: sessionId } } }
      );
    },
    [location, navigate, sessionId]
  );

  const back = useCallback(() => {
    if (child !== null && markedChild(location.state, sessionId) === child.id) void navigate(-1);
    else setChild(null);
  }, [child, location.state, navigate, sessionId]);

  const seenKey = useRef(location.key);
  useEffect(() => {
    if (seenKey.current === location.key) return;
    seenKey.current = location.key;
    if (navigationType !== NavigationType.Pop) return;
    const marked = markedChild(location.state, sessionId);
    const entry = frame?.subagents.find(({ id }) => id === marked);
    setChild((shown) => {
      if (marked !== undefined && shown?.id === marked) return shown;
      return openable(entry) ? entry : null;
    });
  }, [frame, location.key, location.state, navigationType, sessionId]);

  const openId = child?.id;
  const wasOpen = useRef(false);
  useLayoutEffect(() => {
    if (openId !== undefined) {
      if (!wasOpen.current) viewRef.current?.focus({ preventScroll: true });
      wasOpen.current = true;
      return;
    }
    if (!wasOpen.current) return;
    wasOpen.current = false;
    const from = opener.current;
    opener.current = null;
    (from?.isConnected === true ? from : returnTo.current)?.focus({ preventScroll: true });
  }, [openId, returnTo]);

  return { back, child, open, viewRef };
}
