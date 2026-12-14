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
import { INBOX_OPEN_BODY_ATTRIBUTE, inboxOpenElementTiming } from "./timing-contract";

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

/** A body whose completed text takes a fresh element carrying `identifier`, so Chromium times
 *  its paint. `current` says whether the body still wants this renewal when its batch runs;
 *  `done` gets the fresh element, or none where the body has no words or image to time. */
export interface InboxOpenRenewal {
  readonly root: HTMLElement;
  readonly identifier: string;
  readonly portalHosts: readonly HTMLElement[];
  readonly current: () => boolean;
  readonly renewed: (previous: HTMLElement | undefined, current: HTMLElement) => void;
  readonly done: (fresh: HTMLElement | undefined) => void;
}

/** A renewal waiting for the end of this task, and whether it renews a body a second time. */
interface QueuedRenewal {
  readonly renewal: InboxOpenRenewal;
  readonly again: boolean;
}

interface RetainedText {
  readonly retained: HTMLElement;
}

type PaintTarget = HTMLElement | RetainedText | undefined | null;

let batch: QueuedRenewal[] | undefined;

/** A root's renewal follows the root through detachment, without keeping an unmounted body alive. */
const latest = new WeakMap<Element, InboxOpenRenewal>();

function queueRenewal(queued: QueuedRenewal): void {
  if (batch !== undefined) {
    batch.push(queued);
    return;
  }
  batch = [queued];
  queueMicrotask(renewBatch);
}

/** Renew the body at the end of this task, with every other body that completed in it. A visibility
 *  read lays the page out, and each renewal moves nodes, so renewing one body at a time would lay
 *  the page out once per body: hundreds of times for a long thread drawn in one commit. So the
 *  batch reads every body's target first, against one layout, and only then moves any node. The
 *  microtask still runs before the frame that paints the bodies. */
export function renewInboxOpenContent(renewal: InboxOpenRenewal): void {
  latest.set(renewal.root, renewal);
  queueRenewal({ again: false, renewal });
}

/** Renews each of `bodies`, at the end of this task, against the page as it stands then: a body
 *  whose latest renewal is still current and whose root is on the page takes a fresh target, so
 *  Chromium times a paint of it while it is shown. A body with nothing to time keeps its target. */
export function renewInboxOpenBodies(bodies: readonly Element[]): void {
  for (const body of bodies) {
    for (const root of [body, ...body.querySelectorAll(`[${INBOX_OPEN_BODY_ATTRIBUTE}]`)]) {
      const renewal = latest.get(root);
      if (renewal !== undefined && root.isConnected && renewal.current()) {
        queueRenewal({ again: true, renewal });
      }
    }
  }
}

function renewBatch(): void {
  const queued = batch ?? [];
  batch = undefined;
  const renewals = new Map<InboxOpenRenewal, boolean>();
  for (const { again, renewal } of queued) {
    if (renewal.root.isConnected && renewal.current() && !renewals.has(renewal)) {
      renewals.set(renewal, again);
    }
  }
  const targets = [...renewals.keys()].map((renewal) =>
    paintTarget(renewal.root, renewal.portalHosts, renewals.get(renewal) === true)
  );
  let index = 0;
  for (const [renewal, again] of renewals) {
    const target = targets[index++];
    if (target !== null) renewal.done(renew(renewal, target));
    else if (!again) renewal.done(undefined);
  }
}

const TEXT_BLOCKS = "p, li, pre, h1, h2, h3, h4, h5, h6, td, th";

/** Only renderer-owned shells are renewed; their real children keep portal hosts and listeners.
 *  Recovery needs a visible target: replacing an offscreen fallback would queue another
 *  ineffective recovery through its own mutation. `undefined` wraps the body's own children;
 *  null leaves a body without available words or an image unchanged. Reads but never moves. */
function paintTarget(
  root: HTMLElement,
  portalHosts: readonly HTMLElement[],
  again: boolean
): PaintTarget {
  const selection = root.ownerDocument.getSelection();
  const range =
    selection !== null && selection.rangeCount > 0 ? selection.getRangeAt(0) : undefined;
  const active = root.ownerDocument.activeElement;
  const available = (element: HTMLElement, retain = false): boolean =>
    !portalHosts.some((host) => host === element || host.contains(element)) &&
    element.closest(".dispatch-mermaid") === null &&
    element.querySelector("[data-markdown-pending]") === null &&
    // A block fully between the selection's ends can move without moving either end. A block
    // that holds an end, or sits just before one, cannot: its replacement shifts that end.
    (retain ||
      ((range === undefined ||
        (!element.contains(range.startContainer) &&
          !element.contains(range.endContainer) &&
          range.startContainer.childNodes[range.startOffset - 1] !== element &&
          range.endContainer.childNodes[range.endOffset - 1] !== element)) &&
        (active === null || !element.contains(active))));
  // A body off the screen paints nothing a press waits for, so its first block serves, and its
  // blocks take no visibility read each: a thread's hundreds of replies are mostly off it.
  const shown = visible(root, true);
  const texts = root.ownerDocument.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  let first: HTMLElement | undefined;
  let held: HTMLElement | undefined;
  let inspected: HTMLElement | undefined;
  for (let text = texts.nextNode(); text !== null; text = texts.nextNode()) {
    if (text.textContent?.trim() === "") continue;
    const holder = text.parentElement?.closest<HTMLElement>(TEXT_BLOCKS);
    if (holder === undefined || holder === null || holder === inspected || !root.contains(holder))
      continue;
    inspected = holder;
    if (!available(holder)) {
      if (
        held === undefined &&
        shown &&
        available(holder, true) &&
        reattachable(root, holder) &&
        visible(holder)
      )
        held = holder;
      continue;
    }
    first ??= holder;
    if (!shown || visible(holder)) return holder;
  }
  for (const image of root.querySelectorAll("img")) {
    if (!available(image)) continue;
    first ??= image;
    if (!shown || visible(image)) return image;
  }
  if (held !== undefined) return { retained: held };
  if (first !== undefined) return again && shown ? null : first;
  if (
    !available(root) ||
    root.querySelector(TEXT_BLOCKS) !== null ||
    (root.textContent?.trim().length ?? 0) === 0
  )
    return null;
  return undefined;
}

/** The Markdown renderer's direct paragraphs have no float participants in their owned chain.
 *  Inline-only, unstyled descendants give no child margins to collapse and no portal layout
 *  to change. The paragraph's own inline style is restored exactly, before any paint. */
function reattachable(root: HTMLElement, element: HTMLElement): boolean {
  if (
    !root.classList.contains("dispatch-markdown") ||
    element.parentElement !== root ||
    element.tagName !== "P" ||
    element.querySelector(":not(a, strong, em, s, code, br), [style], [class]") !== null
  )
    return false;
  const style = getComputedStyle(element);
  return (
    style.display === "block" &&
    style.getPropertyValue("float") === "none" &&
    style.position === "static"
  );
}

function renew(
  { identifier, renewed, root }: InboxOpenRenewal,
  target: Exclude<PaintTarget, null>
): HTMLElement {
  if (target !== undefined && "retained" in target) {
    const element = target.retained;
    const style = element.getAttribute("style");
    element.setAttribute("elementtiming", identifier);
    // Recreate the painted layout object, not its selected nodes. Restore the exact authored
    // style before the browser can paint, including an inline display's priority.
    element.style.setProperty("display", "flow-root", "important");
    void element.offsetWidth;
    if (style === null) element.removeAttribute("style");
    else element.setAttribute("style", style);
    renewed(element, element);
    return element;
  }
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
  renewed(target, fresh);
  return fresh;
}
