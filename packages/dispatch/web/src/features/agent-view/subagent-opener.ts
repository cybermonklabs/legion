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

export function sendsTranscripts(frame: AgentStreamSubagentsFrame | undefined): boolean {
  return frame?.subagents.some(openable) ?? false;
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
  readonly listed: boolean;
  readonly open: OpenSubagent;
  readonly viewRef: RefObject<HTMLElement | null>;
}

export function useOpenedSubagent({
  front,
  holdParent,
  returnTo,
  root,
  sessionId,
  subagents,
}: {
  front: boolean;
  holdParent: () => (() => void) | undefined;
  returnTo: RefObject<HTMLElement | null>;
  root: RefObject<HTMLElement | null>;
  sessionId: string;
  subagents: AgentStreamSubagentsFrame | undefined;
}): OpenedSubagent {
  const navigate = useNavigate();
  const location = useLocation();
  const navigationType = useNavigationType();
  const [child, setChild] = useState<OpenableSubagent | null>(null);
  const entry = child === null ? undefined : subagents?.subagents.find(({ id }) => id === child.id);
  if (child !== null && openable(entry) && entry !== child) setChild(entry);
  const opener = useRef<HTMLElement | null>(null);
  const viewRef = useRef<HTMLElement | null>(null);
  const parentLine = useRef<(() => void) | null>(null);
  const used = useRef(false);

  const open = useCallback<OpenSubagent>(
    (subagent, from) => {
      if (!openable(subagent)) return;
      opener.current = from;
      used.current = true;
      parentLine.current ??= holdParent() ?? null;
      setChild(subagent);
      const { hash, pathname, search, state } = location;
      void navigate(
        { hash, pathname, search },
        {
          replace: stateFields(state)[CHILD_MARK] !== undefined,
          state: { ...stateFields(state), [CHILD_MARK]: { id: subagent.id, session: sessionId } },
        }
      );
    },
    [holdParent, location, navigate, sessionId]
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
    setChild((shown) => (shown !== null && shown.id === marked ? shown : null));
  }, [location.key, location.state, navigationType, sessionId]);

  const backNow = useRef(back);
  useLayoutEffect(() => {
    backNow.current = back;
  }, [back]);
  const opened = child !== null;
  useEffect(() => {
    if (!opened || !front) return;
    const note = (event: Event) => {
      used.current = event.target instanceof Node && root.current?.contains(event.target) === true;
    };
    const leave = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented) return;
      const inView = event.target instanceof Node && root.current?.contains(event.target) === true;
      if (!inView && !(event.target === document.body && used.current)) return;
      event.preventDefault();
      backNow.current();
    };
    document.addEventListener("pointerdown", note, true);
    document.addEventListener("focusin", note, true);
    document.addEventListener("keydown", leave);
    return () => {
      document.removeEventListener("pointerdown", note, true);
      document.removeEventListener("focusin", note, true);
      document.removeEventListener("keydown", leave);
    };
  }, [front, opened, root]);

  const openId = child?.id;
  const wasOpen = useRef(false);
  useLayoutEffect(() => {
    if (openId !== undefined) {
      viewRef.current?.focus({ preventScroll: true });
      wasOpen.current = true;
      return;
    }
    if (!wasOpen.current) return;
    wasOpen.current = false;
    const from = opener.current;
    opener.current = null;
    (from?.isConnected === true ? from : returnTo.current)?.focus({ preventScroll: true });
    const release = parentLine.current;
    parentLine.current = null;
    if (release !== null) requestAnimationFrame(() => requestAnimationFrame(release));
  }, [openId, returnTo]);

  useEffect(() => () => parentLine.current?.(), []);

  return { back, child, listed: entry !== undefined, open, viewRef };
}
