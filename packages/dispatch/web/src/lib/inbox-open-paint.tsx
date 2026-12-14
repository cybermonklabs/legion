import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useId,
  useRef,
  useState,
} from "react";

import { type InboxOpenRecovery, visible } from "./browser-timing-draws";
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
      // Like a body's renewal, the fresh tagged text serves only an open that waits for its paint.
      if (completed.current.bodies.size >= parts && claims > 0) setReady(generation);
    },
    [generation, parts]
  );
  const text = (
    <span
      className={className}
      key={identifier === undefined ? undefined : `${identifier}:${ready === generation}`}
      ref={ready === generation ? keepTagged : undefined}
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

/** Why a body is renewed: its completion, a readiness change that needs a new paint, a watch's
 *  rescan of a shown body without a visible witness, or a visible target whose paint was clipped. */
type RenewalReason = "complete" | "ready" | "clipped" | "rescan";

const REASON_RANK: Readonly<Record<RenewalReason, number>> = {
  complete: 3,
  ready: 2,
  clipped: 1,
  rescan: 0,
};

interface QueuedRenewal {
  readonly renewal: InboxOpenRenewal;
  readonly reason: RenewalReason;
}

interface RetainedText {
  readonly retained: HTMLElement;
  readonly display: string;
}

type PaintTarget = HTMLElement | RetainedText | undefined | null;

/** What a decision chose: a holder moved into a fresh element, a selected or focused holder
 *  kept in place, the body's own children wrapped, or nothing usable. */
interface Candidate {
  readonly kind: "move" | "retain" | "wrap" | "none";
  readonly holder: Element | undefined;
  readonly length: number;
}

/** One completed generation's recovery: the holder its last decision chose (none when nothing
 *  was usable) and in which wait, the renewal waiting for the batch, and what its last rescan saw.
 *  A renewed target awaits its native paint until the watch reports that paint clipped. */
interface Recovery {
  queued: RenewalReason | undefined;
  candidate: Candidate | undefined;
  wait: number | undefined;
  layout: number | undefined;
  reader: readonly unknown[] | undefined;
}

let batch: QueuedRenewal[] | undefined;
/** The pending Inbox opens' claims on renewal: an open claims it from its press until its paint
 *  hold is released and its result watch has stopped, whichever comes later. */
let claims = 0;
/** Each wait, from the first claim to the last release, counts once: a later wait's rescan renews
 *  the holder an earlier wait chose, whose tag that wait's end removed. */
let waits = 0;
/** The elements renewal and inline owners tagged while an open waited. A tag lives only while an
 *  open waits, so a later redraw of the body moves and rewrites no timed element. */
const tagged = new Set<HTMLElement>();

/** An inline owner's tagged text joins the tags the last release removes; text that mounts after
 *  that release, from a completion an open claimed, loses its tag before it paints. */
function keepTagged(element: HTMLElement | null): void {
  if (element === null) return;
  if (claims > 0) tagged.add(element);
  else element.removeAttribute("elementtiming");
}

/** Lets renewals serve an Inbox open until the returned release: a body that completes, or is
 *  drawn again, while no open waits keeps its nodes, so a live refresh adds no work to its frame.
 *  The last release removes every tag added while an open waited, so that write falls at the
 *  open's end. */
export function claimInboxOpenRenewal(): () => void {
  if (claims === 0) waits++;
  claims++;
  let released = false;
  return () => {
    if (released) return;
    released = true;
    claims--;
    if (claims > 0) return;
    for (const element of tagged) element.removeAttribute("elementtiming");
    tagged.clear();
  };
}

/** A root's renewal follows the root through detachment, without keeping an unmounted body alive. */
const latest = new WeakMap<Element, InboxOpenRenewal>();
const recoveries = new WeakMap<InboxOpenRenewal, Recovery>();
/** A fresh element continues the holder it replaced, so the holder's own renewal is not progress. */
const holders = new WeakMap<Element, Element>();
/** When each target was last renewed, and the latest clipped paint already answered for it, with
 *  the page and the body's reader as that answer saw them. */
const renewedAt = new WeakMap<Element, number>();
const clipAnswered = new WeakMap<
  Element,
  { readonly renderTime: number; readonly layout: number; readonly reader: readonly unknown[] }
>();

function recoveryOf(renewal: InboxOpenRenewal): Recovery {
  let recovery = recoveries.get(renewal);
  if (recovery === undefined) {
    recovery = {
      candidate: undefined,
      layout: undefined,
      queued: undefined,
      reader: undefined,
      wait: undefined,
    };
    recoveries.set(renewal, recovery);
  }
  return recovery;
}

function queueRenewal(renewal: InboxOpenRenewal, reason: RenewalReason): void {
  const recovery = recoveryOf(renewal);
  if (recovery.queued !== undefined && REASON_RANK[recovery.queued] >= REASON_RANK[reason]) return;
  recovery.queued = reason;
  const queued = { reason, renewal };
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
  queueRenewal(renewal, "complete");
}

function eachRenewal(body: Element, found: (root: Element, renewal: InboxOpenRenewal) => void) {
  for (const root of [body, ...body.querySelectorAll(`[${INBOX_OPEN_BODY_ATTRIBUTE}]`)]) {
    const renewal = latest.get(root);
    if (renewal !== undefined) found(root, renewal);
  }
}

/** Renews each of `bodies` at the end of this task, whose readiness changed after completion: a
 *  body whose latest renewal is still current and on the page takes a fresh target. */
export function renewInboxOpenBodies(bodies: readonly Element[]): void {
  for (const body of bodies) {
    eachRenewal(body, (root, renewal) => {
      if (root.isConnected && renewal.current()) queueRenewal(renewal, "ready");
    });
  }
}

/** The selection's ends and the focus inside `root`: protection elsewhere frees no holder here.
 *  Chromium keeps one selection range. */
function readerIn(root: Element): readonly unknown[] {
  const selection = root.ownerDocument.getSelection();
  const range =
    selection !== null && selection.rangeCount > 0 ? selection.getRangeAt(0) : undefined;
  const active = root.ownerDocument.activeElement;
  const start = range !== undefined && root.contains(range.startContainer) ? range : undefined;
  const end = range !== undefined && root.contains(range.endContainer) ? range : undefined;
  return [
    start?.startContainer,
    start?.startOffset,
    end?.endContainer,
    end?.endOffset,
    active !== null && root.contains(active) ? active : undefined,
  ];
}

function sameReader(left: readonly unknown[] | undefined, right: readonly unknown[]): boolean {
  return left?.every((value, index) => value === right[index]) === true;
}

/** Asks for a fresh target only where the page changed since the generation's last decision:
 *  `layout` counts the watch's page changes. A clipped paint is answered once, and again only
 *  while that body's last decision found nothing usable and the page or the body's reader has
 *  changed since the answer: a released selection or focus can free the only holder. */
export function recoverInboxOpenBodies(
  requests: readonly InboxOpenRecovery[],
  layout: number
): void {
  for (const request of requests) {
    if (request.clipped !== undefined) {
      const { renderTime, target } = request.clipped;
      const renewal = latest.get(request.body);
      if (
        renewal === undefined ||
        !request.body.contains(target) ||
        renderTime <= (renewedAt.get(target) ?? Number.NEGATIVE_INFINITY)
      ) {
        continue;
      }
      const answered = clipAnswered.get(target);
      const reader = readerIn(request.body);
      if (
        (answered !== undefined &&
          renderTime <= answered.renderTime &&
          (recoveryOf(renewal).candidate?.kind !== "none" ||
            (answered.layout === layout && sameReader(answered.reader, reader)))) ||
        !request.body.isConnected ||
        !renewal.current()
      ) {
        continue;
      }
      clipAnswered.set(target, { layout, reader, renderTime });
      queueRenewal(renewal, "clipped");
      continue;
    }
    eachRenewal(request.body, (root, renewal) => {
      const recovery = recoveryOf(renewal);
      const reader = readerIn(root);
      if (
        recovery.queued !== undefined ||
        (recovery.layout === layout && sameReader(recovery.reader, reader))
      ) {
        return;
      }
      recovery.layout = layout;
      recovery.reader = reader;
      if (root.isConnected && renewal.current()) queueRenewal(renewal, "rescan");
    });
  }
}

function candidateOf(target: PaintTarget): Candidate {
  if (target === null) return { holder: undefined, kind: "none", length: 0 };
  if (target === undefined) return { holder: undefined, kind: "wrap", length: 0 };
  const element = "retained" in target ? target.retained : target;
  return {
    holder: holders.get(element) ?? element,
    kind: "retained" in target ? "retain" : "move",
    length: element.textContent?.length ?? 0,
  };
}

function sameCandidate(left: Candidate | undefined, right: Candidate): boolean {
  return (
    left !== undefined &&
    left.kind === right.kind &&
    left.holder === right.holder &&
    left.length === right.length
  );
}

function renewBatch(): void {
  const queued = batch ?? [];
  batch = undefined;
  const renewals = new Map<InboxOpenRenewal, RenewalReason>();
  for (const { reason, renewal } of queued) {
    recoveryOf(renewal).queued = undefined;
    if (!renewal.root.isConnected || !renewal.current()) continue;
    // The renewal stays registered, so the next open's watch renews this body when it rescans; the
    // completion still hands back no target, which ends the body's deferred drawing.
    if (claims === 0) {
      if (reason === "complete") renewal.done(undefined);
      continue;
    }
    const prior = renewals.get(renewal);
    if (prior === undefined || REASON_RANK[reason] > REASON_RANK[prior]) {
      renewals.set(renewal, reason);
    }
  }
  const decisions = [...renewals].map(([renewal, reason]) => {
    const target = paintTarget(renewal.root, renewal.portalHosts, reason !== "complete");
    return { candidate: candidateOf(target), target };
  });
  let index = 0;
  for (const [renewal, reason] of renewals) {
    const { candidate, target } = decisions[index++];
    const recovery = recoveryOf(renewal);
    if (
      reason === "rescan" &&
      recovery.wait === waits &&
      sameCandidate(recovery.candidate, candidate)
    ) {
      continue;
    }
    recovery.candidate = candidate;
    recovery.wait = waits;
    if (target === null) {
      if (reason === "complete") renewal.done(undefined);
      continue;
    }
    renewal.done(renew(renewal, target));
  }
}

const TEXT_BLOCKS = "p, li, pre, h1, h2, h3, h4, h5, h6, td, th";
/** A body's candidate holders: the blocks of words and the images a renewal can time. */
export const INBOX_OPEN_CANDIDATES = `${TEXT_BLOCKS}, img`;
/** The text blocks' displays whose box a style-only recalc rebuilds in place. */
const RETAINED_DISPLAYS: Readonly<Record<string, true>> = {
  block: true,
  "list-item": true,
  "table-cell": true,
};

/** Only renderer-owned shells are renewed; their real children keep portal hosts and listeners.
 *  A selected or focused holder keeps its nodes and is renewed in place. Recovery needs a visible
 *  target: replacing an offscreen fallback would queue another ineffective recovery through its
 *  own mutation. `undefined` wraps the body's own children; null leaves a body without available
 *  words or an image unchanged. Reads but never moves. */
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
  let held: RetainedText | undefined;
  let inspected: HTMLElement | undefined;
  for (let text = texts.nextNode(); text !== null; text = texts.nextNode()) {
    if (text.textContent?.trim() === "") continue;
    const holder = text.parentElement?.closest<HTMLElement>(TEXT_BLOCKS);
    if (holder === undefined || holder === null || holder === inspected || !root.contains(holder))
      continue;
    inspected = holder;
    if (!available(holder)) {
      if (held === undefined && shown && available(holder, true) && visible(holder)) {
        const display = retainedDisplay(holder);
        if (display !== undefined) held = { display, retained: holder };
      }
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
  if (held !== undefined) return held;
  if (first !== undefined) return again && shown ? null : first;
  if (
    !available(root) ||
    root.querySelector(TEXT_BLOCKS) !== null ||
    (root.textContent?.trim().length ?? 0) === 0
  )
    return null;
  return undefined;
}

function retainedDisplay(element: HTMLElement): string | undefined {
  const { display } = getComputedStyle(element);
  return RETAINED_DISPLAYS[display] === true ? display : undefined;
}

function renew(
  { identifier, renewed, root }: InboxOpenRenewal,
  target: Exclude<PaintTarget, null>
): HTMLElement {
  if (target !== undefined && "retained" in target) {
    const { display, retained: element } = target;
    const style = element.getAttribute("style");
    element.setAttribute("elementtiming", identifier);
    tagged.add(element);
    // A computed-style read rebuilds the box without laying out the transient display, so the
    // next frame lays out the original style in a box Chromium has not reported yet. A CSSOM
    // write would leave an empty style attribute behind on a holder that had none.
    const transient = display === "block" ? "flow-root" : "block";
    element.setAttribute("style", `${style ?? ""};display:${transient} !important`);
    try {
      void getComputedStyle(element).display;
    } finally {
      if (style === null) element.removeAttribute("style");
      else element.setAttribute("style", style);
    }
    renewedAt.set(element, performance.now());
    renewed(element, element);
    return element;
  }
  const fresh =
    target === undefined
      ? root.ownerDocument.createElement("div")
      : (target.cloneNode(false) as HTMLElement);
  fresh.setAttribute("elementtiming", identifier);
  tagged.add(fresh);
  if (target !== undefined) holders.set(fresh, holders.get(target) ?? target);
  renewedAt.set(fresh, performance.now());
  if (target === undefined) {
    fresh.append(...root.childNodes);
    root.append(fresh);
  } else {
    fresh.append(...target.childNodes);
    target.replaceWith(fresh);
    tagged.delete(target);
  }
  renewed(target, fresh);
  return fresh;
}
