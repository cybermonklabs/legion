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
import { inboxOpenElementTiming, PRESS_LIMIT_MS } from "./timing-contract";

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

let batch: QueuedRenewal[] | undefined;

/** Each root's latest renewal, kept after its batch ran: a root that was off the page then, or
 *  whose target the page has since clipped, is renewed when an open's watch finds its body shown
 *  with no paint it can take (`renewInboxOpenBodies`). A root off the page past the press bound is
 *  in no open, and is forgotten. */
const latest = new Map<HTMLElement, { readonly renewal: InboxOpenRenewal; readonly at: number }>();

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
  latest.set(renewal.root, { at: performance.now(), renewal });
  queueRenewal({ again: false, renewal });
}

/** Renews each of `bodies`, at the end of this task, against the page as it stands then: a body
 *  whose latest renewal is still current and whose root is on the page takes a fresh target, so
 *  Chromium times a paint of it while it is shown. A body with nothing to time keeps its target. */
export function renewInboxOpenBodies(bodies: readonly Element[]): void {
  for (const [root, { renewal }] of latest) {
    if (root.isConnected && renewal.current() && bodies.some((body) => body.contains(root))) {
      queueRenewal({ again: true, renewal });
    }
  }
}

function renewBatch(): void {
  const queued = batch ?? [];
  batch = undefined;
  const now = performance.now();
  for (const [root, { at, renewal }] of latest) {
    if (!renewal.current() || (!root.isConnected && now - at > PRESS_LIMIT_MS)) latest.delete(root);
  }
  const renewals = new Map<InboxOpenRenewal, boolean>();
  for (const { again, renewal } of queued) {
    if (renewal.root.isConnected && renewal.current() && !renewals.has(renewal)) {
      renewals.set(renewal, again);
    }
  }
  const targets = [...renewals.keys()].map((renewal) =>
    paintTarget(renewal.root, renewal.portalHosts)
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
 *  The body's first visible block of words, else its first such block, else its first visible
 *  image, else its first image; `undefined` to wrap the body's own children, and null where the
 *  body has nothing to time. Reads the page and moves no node. */
function paintTarget(
  root: HTMLElement,
  portalHosts: readonly HTMLElement[]
): HTMLElement | undefined | null {
  const selection = root.ownerDocument.getSelection();
  const range =
    selection !== null && selection.rangeCount > 0 ? selection.getRangeAt(0) : undefined;
  const active = root.ownerDocument.activeElement;
  const available = (element: HTMLElement): boolean =>
    !portalHosts.some((host) => host === element || host.contains(element)) &&
    element.closest(".dispatch-mermaid") === null &&
    element.querySelector("[data-markdown-pending]") === null &&
    // A block fully between the selection's ends can move without moving either end. A block
    // that holds an end, or sits just before one, cannot: its replacement shifts that end.
    (range === undefined ||
      (!element.contains(range.startContainer) &&
        !element.contains(range.endContainer) &&
        range.startContainer.childNodes[range.startOffset - 1] !== element &&
        range.endContainer.childNodes[range.endOffset - 1] !== element)) &&
    (active === null || !element.contains(active));
  // A body off the screen paints nothing a press waits for, so its first block serves, and its
  // blocks take no visibility read each: a thread's hundreds of replies are mostly off it.
  const shown = visible(root, true);
  const texts = root.ownerDocument.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  let first: HTMLElement | undefined;
  for (let text = texts.nextNode(); text !== null; text = texts.nextNode()) {
    if (text.textContent?.trim() === "") continue;
    const holder = text.parentElement?.closest<HTMLElement>(TEXT_BLOCKS);
    if (holder === undefined || holder === null || !root.contains(holder) || !available(holder))
      continue;
    first ??= holder;
    if (!shown || visible(holder)) return holder;
  }
  if (first !== undefined) return first;
  for (const image of root.querySelectorAll("img")) {
    if (!available(image)) continue;
    first ??= image;
    if (!shown || visible(image)) return image;
  }
  if (first !== undefined) return first;
  if (
    !available(root) ||
    root.querySelector(TEXT_BLOCKS) !== null ||
    (root.textContent?.trim().length ?? 0) === 0
  )
    return null;
  return undefined;
}

function renew(
  { identifier, renewed, root }: InboxOpenRenewal,
  target: HTMLElement | undefined
): HTMLElement {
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
