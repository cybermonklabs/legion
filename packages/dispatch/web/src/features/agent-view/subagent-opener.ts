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

import { dialogOpen } from "../shell/useDialog";
import { PANE_ATTRIBUTE } from "./workspace-focus";

export type OpenSubagent = (subagent: AgentStreamSubagent, from: HTMLElement) => void;

export const SubagentOpener = createContext<OpenSubagent | null>(null);

export const NO_SUBAGENTS: readonly AgentStreamSubagent[] = [];

export const LiveSubagents = createContext(NO_SUBAGENTS);

export const SEEN_SUBAGENTS_KEPT = 1_024;

const NO_SEEN: ReadonlyMap<string, AgentStreamSubagent> = new Map();

export const SeenSubagents = createContext(NO_SEEN);

function remember(
  seen: ReadonlyMap<string, AgentStreamSubagent>,
  listed: readonly AgentStreamSubagent[]
): ReadonlyMap<string, AgentStreamSubagent> {
  if (listed.every((subagent) => seen.get(subagent.id) === subagent)) return seen;
  const next = new Map(seen);
  for (const subagent of listed) {
    next.delete(subagent.id);
    next.set(subagent.id, subagent);
  }
  for (const id of next.keys()) {
    if (next.size <= SEEN_SUBAGENTS_KEPT) break;
    next.delete(id);
  }
  return next;
}

interface Seen {
  readonly frame: AgentStreamSubagentsFrame | undefined;
  readonly map: ReadonlyMap<string, AgentStreamSubagent>;
  readonly sessionId: string;
}

export function useSeenSubagents(
  sessionId: string,
  frame: AgentStreamSubagentsFrame | undefined
): ReadonlyMap<string, AgentStreamSubagent> {
  const [seen, setSeen] = useState<Seen>(() => ({
    frame,
    map: remember(NO_SEEN, frame?.subagents ?? []),
    sessionId,
  }));
  if (seen.frame === frame && seen.sessionId === sessionId) return seen.map;
  const map = remember(seen.sessionId === sessionId ? seen.map : NO_SEEN, frame?.subagents ?? []);
  setSeen({ frame, map, sessionId });
  return map;
}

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

interface ChildMark {
  readonly id: string;
  readonly session: string;
}

function marks(state: unknown): readonly ChildMark[] {
  const listed = stateFields(state)[CHILD_MARK];
  if (!Array.isArray(listed)) return [];
  return listed.flatMap((mark: unknown) => {
    const { id, session } = stateFields(mark);
    return typeof id === "string" && typeof session === "string" ? [{ id, session }] : [];
  });
}

function markedChild(state: unknown, sessionId: string): string | undefined {
  return marks(state).find(({ session }) => session === sessionId)?.id;
}

function inScope(root: HTMLElement | null, target: EventTarget | null): boolean {
  const scope = root?.closest(`[${PANE_ATTRIBUTE}]`) ?? root;
  return target instanceof Node && scope?.contains(target) === true;
}

function inAView(root: HTMLElement | null, target: EventTarget | null): boolean {
  return (
    inScope(root, target) ||
    (target instanceof Element && target.closest(`[${PANE_ATTRIBUTE}]`) !== null)
  );
}

function around(root: HTMLElement | null, target: EventTarget | null): boolean {
  return root !== null && target instanceof Node && target.contains(root) && !inScope(root, target);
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
      const shown = marks(state);
      const own = shown.find(({ session }) => session === sessionId);
      const next =
        own === undefined
          ? [...shown, { id: subagent.id, session: sessionId }]
          : shown.map((mark) => (mark === own ? { id: subagent.id, session: sessionId } : mark));
      void navigate(
        { hash, pathname, search },
        { replace: own !== undefined, state: { ...stateFields(state), [CHILD_MARK]: next } }
      );
    },
    [holdParent, location, navigate, sessionId]
  );

  const back = useCallback(() => {
    const shown = marks(location.state);
    const own = shown.find(({ session }) => session === sessionId);
    if (child === null || own?.id !== child.id) {
      setChild(null);
    } else if (shown.at(-1) === own) {
      void navigate(-1);
    } else {
      setChild(null);
      const { hash, pathname, search, state } = location;
      void navigate(
        { hash, pathname, search },
        {
          replace: true,
          state: { ...stateFields(state), [CHILD_MARK]: shown.filter((mark) => mark !== own) },
        }
      );
    }
  }, [child, location, navigate, sessionId]);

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
      if (inAView(root.current, event.target)) used.current = inScope(root.current, event.target);
    };
    const leave = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented) return;
      const inView = inScope(root.current, event.target);
      if (!inView && (dialogOpen() || !around(root.current, event.target) || !used.current)) return;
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
