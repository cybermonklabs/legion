import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useId,
  useRef,
  useState,
} from "react";

import { visible } from "./browser-timing-draws";
import { inboxOpenElementTiming } from "./timing-contract";

export const InboxOpenInlinePaintContext = createContext<((bodyId: string) => void) | undefined>(
  undefined
);
const InboxOpenPaintContext = createContext<string | undefined>(undefined);

/** Scope only the selected result, using its underlying thread or ask ID rather than its row ID. */
export function InboxOpenPaintScope({
  children,
  threadId,
}: {
  children: ReactNode;
  threadId: string;
}): ReactNode {
  return (
    <InboxOpenPaintContext.Provider value={threadId}>{children}</InboxOpenPaintContext.Provider>
  );
}

export function useInboxOpenElementTiming(): string | undefined {
  const threadId = useContext(InboxOpenPaintContext);
  const bodyId = useId();
  return threadId === undefined ? undefined : inboxOpenElementTiming(threadId, bodyId);
}

/** The existing flex item owns inline text's layout; only its text subtree is renewed. */
export function InboxOpenInlinePaintOwner({
  children,
  className,
  contentKey,
  parts,
}: {
  children: ReactNode;
  className: string;
  contentKey: string;
  parts: number;
}): ReactNode {
  const identifier = useInboxOpenElementTiming();
  const generation = `${identifier}:${contentKey}`;
  const [ready, setReady] = useState<string>();
  const completed = useRef({ generation, bodies: new Set<string>() });
  if (completed.current.generation !== generation) {
    completed.current = { generation, bodies: new Set<string>() };
  }
  const complete = useCallback(
    (bodyId: string) => {
      if (completed.current.generation !== generation) return;
      completed.current.bodies.add(bodyId);
      if (completed.current.bodies.size >= parts) setReady(generation);
    },
    [generation, parts]
  );
  const text = (
    <span
      className={className}
      key={identifier === undefined ? undefined : `${identifier}:${ready === generation}`}
      {...{
        elementtiming: identifier !== undefined && ready === generation ? identifier : undefined,
      }}
    >
      {children}
    </span>
  );
  return identifier === undefined ? (
    text
  ) : (
    <InboxOpenInlinePaintContext.Provider value={complete}>
      {text}
    </InboxOpenInlinePaintContext.Provider>
  );
}

/** Only renderer-owned shells are renewed; their real children keep portal hosts and listeners. */
export function renewInboxOpenContent(
  root: HTMLElement,
  identifier: string,
  portalHosts: readonly HTMLElement[],
  renewed?: (previous: HTMLElement | undefined, current: HTMLElement) => void
): HTMLElement | undefined {
  const selection = root.ownerDocument.getSelection();
  const range =
    selection !== null && selection.rangeCount > 0 ? selection.getRangeAt(0) : undefined;
  const active = root.ownerDocument.activeElement;
  const available = (element: HTMLElement): boolean =>
    !portalHosts.some((host) => host === element || host.contains(element)) &&
    element.closest(".dispatch-mermaid") === null &&
    element.querySelector("[data-markdown-pending]") === null &&
    !range?.intersectsNode(element) &&
    (active === null || !element.contains(active));
  const blocks = "p, li, pre, h1, h2, h3, h4, h5, h6, td, th";
  const texts = root.ownerDocument.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  let first: HTMLElement | undefined;
  let target: HTMLElement | undefined;
  for (let text = texts.nextNode(); text !== null; text = texts.nextNode()) {
    if (text.textContent?.trim() === "") continue;
    const holder = text.parentElement?.closest<HTMLElement>(blocks);
    if (holder === undefined || holder === null || !root.contains(holder) || !available(holder))
      continue;
    first ??= holder;
    if (visible(holder)) {
      target = holder;
      break;
    }
  }
  if (first === undefined) {
    for (const image of root.querySelectorAll("img")) {
      if (!available(image)) continue;
      first ??= image;
      if (visible(image)) {
        target = image;
        break;
      }
    }
  }
  target ??= first;
  if (
    target === undefined &&
    (!available(root) ||
      root.querySelector(blocks) !== null ||
      (root.textContent?.trim().length ?? 0) === 0)
  )
    return;

  const fresh =
    target === undefined
      ? root.ownerDocument.createElement("div")
      : (target.cloneNode(false) as HTMLElement);
  fresh.setAttribute("elementtiming", identifier);
  if (target === undefined) {
    fresh.append(...root.childNodes);
    root.append(fresh);
  } else {
    fresh.append(...target.childNodes);
    target.replaceWith(fresh);
  }
  renewed?.(target, fresh);
  return fresh;
}
