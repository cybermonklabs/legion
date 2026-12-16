import {
  createContext,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";

import {
  type InboxOpenRecovery,
  type InboxOpenRenewalEvent,
  visible,
} from "./browser-timing-draws";
import { inboxOpenIdentifier, inboxOpenPrefix } from "./inbox-open-end";
import {
  INBOX_OPEN_BODY_ATTRIBUTE,
  INBOX_RENEWAL_OUTCOME,
  type InboxRenewalOutcome,
  type InboxRenewalReason,
} from "./timing-contract";

export const InboxOpenInlinePaintContext = createContext<((bodyId: string) => void) | undefined>(
  undefined
);
/** The Inbox's selection generation (`PaneSelection.generation`), which every change of selection
 *  mints anew. A result drawn under no Inbox list, as a surface's own test draws it, stays in the
 *  first generation. */
export const InboxOpenGenerationContext = createContext("0");

export function useInboxOpenGeneration(): string {
  return useContext(InboxOpenGenerationContext);
}

const InboxOpenPaintContext = createContext<string | undefined>(undefined);

/** Scope only the selected result, using its underlying thread or ask ID rather than its row ID:
 *  its owners tag what they build with `inbox-open:<generation>:<thread>:<part>`. A scope with no
 *  thread leaves the enclosing one in place, so a surface can keep one scope element around each
 *  result whether or not it is selected, and a change of selection re-renders the result rather
 *  than mounting it again. */
export function InboxOpenPaintScope({
  children,
  threadId,
}: {
  children: ReactNode;
  threadId: string | undefined;
}): ReactNode {
  const enclosing = useContext(InboxOpenPaintContext);
  const generation = useContext(InboxOpenGenerationContext);
  const prefix = threadId === undefined ? enclosing : inboxOpenPrefix(generation, threadId);
  return <InboxOpenPaintContext.Provider value={prefix}>{children}</InboxOpenPaintContext.Provider>;
}

/**
 * The `elementtiming` value of the body or part that calls it: undefined until the part is first
 * drawn inside the selected result's scope, then fixed for that selection generation. It keeps
 * its value when the result leaves the selection, so leaving draws nothing again; it changes only
 * when the result is selected under a new generation, which is when its owner builds its text
 * holders again, tagged with the new value. So the tag never depends on whether an open is timed.
 */
export function useInboxOpenElementTiming(): string | undefined {
  const prefix = useContext(InboxOpenPaintContext);
  const partId = useId();
  const scoped = prefix === undefined ? undefined : inboxOpenIdentifier(prefix, partId);
  const [kept, setKept] = useState(scoped);
  if (scoped !== undefined && scoped !== kept) setKept(scoped);
  return scoped ?? kept;
}

/** What the bylines of an Inbox open's result take part in that open by
 *  (`InboxOpenBylineContext`). */
export interface InboxOpenBylines {
  /** The selector of the open's result. */
  readonly result: string;
  /** Whether the open still waits for its result's paint: once it has marked, ended over its
   *  bound or been dropped, a byline holds and renews nothing. */
  readonly waits: () => boolean;
}

/** The open of the selected row's result, which the bylines under it take part in as
 *  `useInboxOpenByline` says: undefined where no press timed one. */
export const InboxOpenBylineContext = createContext<InboxOpenBylines | undefined>(undefined);

/** The results whose bylines changed in this task: each is walked and its bodies renewed once,
 *  at the task's end, however many of its bylines settled in it. */
let renamed: Set<Element> | undefined;

function renewRenamed(result: Element): void {
  if (renamed === undefined) {
    const results = new Set<Element>();
    renamed = results;
    queueMicrotask(() => {
      renamed = undefined;
      for (const around of results) {
        renewInboxOpenBodies([...around.querySelectorAll(`[${INBOX_OPEN_BODY_ATTRIBUTE}]`)]);
      }
    });
  }
  renamed.add(result);
}

/** Draws the bodies of the result `element` is in again, where `bylines`' open still waits and
 *  `element` is in view: what `element` draws changed after those bodies painted. */
export function renewInboxOpenResultAround(
  bylines: InboxOpenBylines | undefined,
  element: Element
): void {
  if (bylines?.waits() !== true) return;
  const around = element.closest(bylines.result);
  if (around !== null && visible(element)) renewRenamed(around);
}

/**
 * A session byline's part in the Inbox open whose result it is drawn in (`bylines`, from
 * `InboxOpenBylineContext`), while that open still waits for its paint. `drawn` is what the byline
 * shows - its name and its state mark - and `settled` whether the agent registry has settled for
 * its session. While it has not, the byline is `naming`: it carries `INBOX_OPEN_NAMING_ATTRIBUTE`,
 * and the result watch does not complete while such a byline of the result is in view
 * (`names_pending`). A folded reply, or one still behind a stand-in, draws no byline, so it holds
 * nothing. Once settled for an open, the byline stays settled for it, even where a later read of
 * its session's chunk starts again from no failure. Where the byline then draws other than it drew
 * while naming and is in view, the result's bodies take a fresh paint, so the open's mark is the
 * paint of what the byline shows now; the bylines that settle in one task renew their result once.
 * An answer always changes the state mark, from the dashed unknown to a known state, so a session
 * the registry answers for repaints a byline in view even where its name stays.
 *
 * The holders of a body that renewed them already in this open's wait are not renewed again
 * (`queueHolders`), so where every visible target is such a holder, the open ends at their
 * earlier paint.
 */
export function useInboxOpenByline<T extends HTMLElement>(
  bylines: InboxOpenBylines | undefined,
  drawn: string,
  settled: boolean
): { readonly naming: boolean; readonly ref: RefObject<T | null> } {
  const waits = bylines?.waits() === true;
  const [settledFor, setSettledFor] = useState<InboxOpenBylines | undefined>(undefined);
  if (waits && settled && settledFor !== bylines) setSettledFor(bylines);
  const naming = waits && !settled && settledFor !== bylines;
  const ref = useRef<T>(null);
  const drawnWhileNaming = useRef<string | undefined>(undefined);
  useLayoutEffect(() => {
    if (naming) {
      drawnWhileNaming.current ??= drawn;
      return;
    }
    const before = drawnWhileNaming.current;
    drawnWhileNaming.current = undefined;
    const byline = ref.current;
    if (before === undefined || before === drawn || byline === null) return;
    renewInboxOpenResultAround(bylines, byline);
  }, [bylines, drawn, naming]);
  return { naming, ref };
}

/** What a React-owned holder of a body's words or picture draws its element with. `ref` registers
 *  the holder with the body around it, so a renewal of that body reaches it, and each renewal
 *  while an open waits moves `key` once, so the element mounts afresh carrying `tag`. A holder has
 *  neither before its first such renewal: while no open waits it draws as it would outside the
 *  Inbox. A tag serves only the identifier it was renewed under: a change of identifier, such as
 *  a result leaving the selection and coming back, removes it and remounts nothing, and the
 *  holder carries no tag again until it renews. `renew` asks for a renewal where the holder's own
 *  content completed. */
export interface InboxOpenHolder {
  readonly key: string | undefined;
  readonly ref: (element: HTMLElement | null) => (() => void) | undefined;
  readonly renew: () => void;
  readonly tag: string | undefined;
}

export function useInboxOpenHolder(identifier: string | undefined): InboxOpenHolder {
  const [renewal, setRenewal] = useState({ count: 0, live: false });
  const [holder] = useState<ReactHolder>(() => ({
    renew: () => setRenewal(({ count }) => ({ count: count + 1, live: true })),
    wait: undefined,
  }));
  const [renewedFor, setRenewedFor] = useState(identifier);
  if (renewedFor !== identifier) {
    setRenewedFor(identifier);
    if (renewal.live) setRenewal({ count: renewal.count, live: false });
  }
  const tag = renewal.live && identifier !== undefined ? identifier : undefined;
  const tagged = tag !== undefined;
  const ref = useCallback(
    (element: HTMLElement | null) => {
      if (element === null || identifier === undefined) return;
      if (tagged) keepTagged(element);
      const body = element.closest(`[${INBOX_OPEN_BODY_ATTRIBUTE}]`);
      if (body === null) return;
      const held = bodyHolders.get(body) ?? new Set<ReactHolder>();
      bodyHolders.set(body, held);
      held.add(holder);
      return () => {
        held.delete(holder);
      };
    },
    [holder, identifier, tagged]
  );
  const renew = useCallback(() => {
    if (identifier === undefined || claims === 0) return;
    holder.wait = waits;
    holder.renew();
  }, [holder, identifier]);
  return { key: renewal.count > 0 ? String(renewal.count) : undefined, ref, renew, tag };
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
  const { key, ref, renew, tag } = useInboxOpenHolder(identifier);
  const generation = `${identifier}:${contentKey}`;
  const completed = useRef<{
    readonly generation: string;
    readonly bodies: Set<string>;
    wait: number | undefined;
  }>({ bodies: new Set(), generation, wait: undefined });
  if (completed.current.generation !== generation) {
    completed.current = { bodies: new Set(), generation, wait: undefined };
  }
  const complete = useCallback(
    (bodyId: string) => {
      const current = completed.current;
      if (current.generation !== generation) return;
      current.bodies.add(bodyId);
      // Like a body's renewal, completed text takes a fresh tag only for an open waiting for its
      // paint, and once in that wait.
      if (current.bodies.size < parts || claims === 0 || current.wait === waits) return;
      current.wait = waits;
      renew();
    },
    [generation, parts, renew]
  );
  const text = (
    <span className={className} key={key} ref={ref} {...{ elementtiming: tag }}>
      {children}
    </span>
  );
  // The provider stands whether or not the owner is scoped, so a change of scope remounts no text.
  return (
    <InboxOpenInlinePaintContext.Provider value={identifier === undefined ? undefined : complete}>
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

const REASON_RANK: Readonly<Record<InboxRenewalReason, number>> = {
  complete: 3,
  ready: 2,
  clipped: 1,
  unreported: 1,
  rescan: 0,
};

interface QueuedRenewal {
  readonly renewal: InboxOpenRenewal;
  readonly reason: InboxRenewalReason;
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
  queued: InboxRenewalReason | undefined;
  candidate: Candidate | undefined;
  wait: number | undefined;
  layout: number | undefined;
  reader: readonly unknown[] | undefined;
}

/** What a renewal reports it did with the holder its decision chose. */
const RENEWED = {
  move: INBOX_RENEWAL_OUTCOME.moved,
  retain: INBOX_RENEWAL_OUTCOME.retained,
  wrap: INBOX_RENEWAL_OUTCOME.wrapped,
  none: INBOX_RENEWAL_OUTCOME.noTarget,
} as const satisfies Record<Candidate["kind"], InboxRenewalOutcome>;

let batch: QueuedRenewal[] | undefined;
/** The pending Inbox opens' claims on renewal: an open claims it from its press until its paint
 *  hold is released and its result watch has stopped, whichever comes later. */
let claims = 0;
/** Each claim starts a wait, and a rescan renews a body or holder once per wait. An open claims at
 *  its press, before the open it replaces lets go, so a wait counted from the first claim to the
 *  last release would let a reopen share the wait of the open that left it and skip what that
 *  open renewed. */
let waits = 0;
/** The elements renewal and React-owned holders tagged while an open waited. A tag lives only
 *  while an open waits, so a later redraw of the body moves and rewrites no timed element. */
const tagged = new Set<HTMLElement>();
/** The record each claim keeps of the renewals made while it lasts. */
const journals = new Set<(event: InboxOpenRenewalEvent) => void>();

/** A React-owned holder: its renewal remounts its element, which renewal cannot move. */
interface ReactHolder {
  readonly renew: () => void;
  /** The wait in which the holder last renewed: a rescan renews it once per wait. */
  wait: number | undefined;
}

/** The React-owned holders under each body, by the nearest body around them. A body's holders
 *  renew where it has no renewal of its own, or where its renewal finds nothing usable. */
const bodyHolders = new WeakMap<Element, Set<ReactHolder>>();
/** The holders the next batch renews once its nodes have moved. */
const queuedHolders = new Set<ReactHolder>();

/** A React-owned holder's tagged element joins the tags the last release removes; one that
 *  mounts after that release, from a renewal an open claimed, loses its tag before it paints. */
function keepTagged(element: HTMLElement): void {
  if (claims > 0) {
    tagged.add(element);
    // A frame painted before this element mounted says nothing of its paint.
    renewedAt.set(element, performance.now());
  } else {
    element.removeAttribute("elementtiming");
  }
}

/** Lets renewals serve an Inbox open until the returned release: a body that completes, or is
 *  drawn again, while no open waits keeps its nodes, so a live refresh adds no work to its frame.
 *  The last release removes every tag added while an open waited, so that write falls at the
 *  open's end. `journal` hears each renewal made until the release. */
export function claimInboxOpenRenewal(
  journal?: (event: InboxOpenRenewalEvent) => void
): () => void {
  waits++;
  claims++;
  if (journal !== undefined) journals.add(journal);
  let released = false;
  return () => {
    if (released) return;
    released = true;
    claims--;
    if (journal !== undefined) journals.delete(journal);
    if (claims > 0) return;
    for (const element of tagged) element.removeAttribute("elementtiming");
    tagged.clear();
  };
}

/** Whether an Inbox open waits for its paint: only then does a body's renewal move any node. */
export function inboxOpenWaits(): boolean {
  return claims > 0;
}

/** The wrappers renewal made around words that sit in no text block. */
const wrappers = new WeakSet<Element>();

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
/** The body generations already renewed once because a reported frame painted after the target's
 *  renewal held no accepted paint of the target: such a renewal is answered once, so a target the
 *  watch keeps turning away costs one extra paint, not one per frame. */
const unreportedAnswered = new WeakSet<InboxOpenRenewal>();

/** The element that takes over a tagged element's words takes its tag, as a code block's coloured
 *  copy does and as a GitHub snippet's lines do in place of their link's paragraph. It is tracked
 *  as the element was: the last release removes that tag too, and a later open of the same result
 *  never counts a target that already painted under an earlier open. The element it took over
 *  loses its tag: one still on the page, as a tight list item around a snippet is, no longer draws
 *  those words, so Chromium would make no entry for it while the open waited on it. */
export function continueInboxOpenTarget(element: HTMLElement, next: HTMLElement): void {
  if (!tagged.delete(element)) return;
  const identifier = element.getAttribute("elementtiming");
  element.removeAttribute("elementtiming");
  if (identifier !== null) next.setAttribute("elementtiming", identifier);
  tagged.add(next);
  holders.set(next, holders.get(element) ?? element);
  // A frame painted before `next` took the words says nothing of its paint.
  renewedAt.set(next, performance.now());
}

/** A tagged element of the body `body` whose words no paint of it can stand for any more loses its
 *  tag: a Mermaid block's source, moved into the figure of its diagram, which no renewal times;
 *  and the words a withdrawn snippet hands back to its paragraph, which may hold a paint the watch
 *  took under the tag before it gave them up, where Chromium makes one entry for a box. While the
 *  open waits, `body` is renewed instead, which hands its words to a fresh element; a body that
 *  left the open's scope, and so dropped its tag, takes none. */
export function withdrawInboxOpenTarget(element: HTMLElement, body: Element): void {
  if (!tagged.delete(element)) return;
  const identifier = element.getAttribute("elementtiming");
  element.removeAttribute("elementtiming");
  if (identifier !== null) renewInboxOpenBodies([body]);
}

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

function scheduleBatch(): QueuedRenewal[] {
  if (batch === undefined) {
    batch = [];
    queueMicrotask(renewBatch);
  }
  return batch;
}

function queueRenewal(renewal: InboxOpenRenewal, reason: InboxRenewalReason): void {
  const recovery = recoveryOf(renewal);
  if (recovery.queued !== undefined && REASON_RANK[recovery.queued] >= REASON_RANK[reason]) return;
  recovery.queued = reason;
  scheduleBatch().push({ reason, renewal });
}

function report(
  renewal: InboxOpenRenewal,
  reason: InboxRenewalReason,
  outcome: InboxRenewalOutcome
): void {
  if (journals.size === 0) return;
  const event = { at: performance.now(), identifier: renewal.identifier, outcome, reason };
  for (const journal of journals) journal(event);
}

/** Queues the holders of a body with no renewal of its own, each once per wait, while an open
 *  waits: a later wait's rescan renews a holder an earlier wait renewed and untagged. */
function queueHolders(root: Element): void {
  const held = bodyHolders.get(root);
  if (held === undefined || claims === 0 || !root.isConnected) return;
  for (const holder of held) {
    if (holder.wait === waits) continue;
    queuedHolders.add(holder);
    scheduleBatch();
  }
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
    if (renewal === undefined) queueHolders(root);
    else found(root, renewal);
  }
}

/** Renews each of `bodies` at the end of this task, whose readiness changed after completion: a
 *  body whose latest renewal is still current and on the page takes a fresh target, and a body
 *  with no renewal of its own renews its React-owned holders. */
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
 *  changed since the answer: a released selection or focus can free the only holder. A target
 *  left out of a frame the browser painted after the target's renewal is renewed once per body
 *  generation. */
export function recoverInboxOpenBodies(
  requests: readonly InboxOpenRecovery[],
  layout: number
): void {
  for (const request of requests) {
    if (request.unreported !== undefined) {
      const { paintTime, target } = request.unreported;
      const renewal = latest.get(request.body);
      if (
        renewal === undefined ||
        unreportedAnswered.has(renewal) ||
        !request.body.contains(target) ||
        !request.body.isConnected ||
        !renewal.current() ||
        paintTime <= (renewedAt.get(target) ?? Number.NEGATIVE_INFINITY)
      ) {
        continue;
      }
      unreportedAnswered.add(renewal);
      queueRenewal(renewal, "unreported");
      continue;
    }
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
  const remounts = new Set(queuedHolders);
  queuedHolders.clear();
  // A body's completion draws its own extras (highlights, diagrams, column widths); one body that
  // throws there, or whose state or target cannot be read, must not leave the rest of the batch
  // without its target, its completion or its remount.
  const failures: unknown[] = [];
  const attempt = (step: () => void) => {
    try {
      step();
    } catch (error) {
      failures.push(error);
    }
  };
  const renewals = new Map<InboxOpenRenewal, InboxRenewalReason>();
  for (const { reason, renewal } of queued) {
    recoveryOf(renewal).queued = undefined;
    const connected = renewal.root.isConnected;
    let current: boolean | undefined;
    attempt(() => {
      current = connected && renewal.current();
    });
    if (current !== true || claims === 0) {
      if (current === false) {
        const outcome = connected
          ? INBOX_RENEWAL_OUTCOME.notCurrent
          : INBOX_RENEWAL_OUTCOME.detached;
        attempt(() => report(renewal, reason, outcome));
      } else if (reason === "complete") {
        // A body whose state cannot be read, or one renewed while no open waits, still completes
        // with no target, which ends its deferred drawing; the renewal stays registered, so the
        // next open's watch renews this body when it rescans.
        attempt(() => renewal.done(undefined));
      }
      continue;
    }
    const prior = renewals.get(renewal);
    if (prior === undefined || REASON_RANK[reason] > REASON_RANK[prior]) {
      renewals.set(renewal, reason);
    }
  }
  const decisions = new Map<InboxOpenRenewal, { candidate: Candidate; target: PaintTarget }>();
  for (const [renewal, reason] of renewals) {
    attempt(() => {
      const target = paintTarget(renewal.root, renewal.portalHosts, reason !== "complete");
      decisions.set(renewal, { candidate: candidateOf(target), target });
    });
  }
  for (const [renewal, reason] of renewals) {
    const decision = decisions.get(renewal);
    if (decision === undefined) {
      // Its target could not be read; its completion still ends the body's deferred drawing.
      if (reason === "complete") attempt(() => renewal.done(undefined));
      continue;
    }
    const { candidate, target } = decision;
    const recovery = recoveryOf(renewal);
    if (
      reason === "rescan" &&
      recovery.wait === waits &&
      sameCandidate(recovery.candidate, candidate)
    ) {
      attempt(() => report(renewal, reason, INBOX_RENEWAL_OUTCOME.unchanged));
      continue;
    }
    recovery.candidate = candidate;
    recovery.wait = waits;
    attempt(() => report(renewal, reason, RENEWED[candidate.kind]));
    if (target === null) {
      if (reason === "complete") attempt(() => renewal.done(undefined));
      // What the body shows may be React's alone, as a picture-only body's picture is.
      for (const holder of bodyHolders.get(renewal.root) ?? []) remounts.add(holder);
      continue;
    }
    let fresh: HTMLElement | undefined;
    attempt(() => {
      fresh = renew(renewal, target);
    });
    // A completing body whose nodes could not be moved still completes, with no target.
    if (fresh !== undefined || reason === "complete") attempt(() => renewal.done(fresh));
  }
  if (claims > 0 && remounts.size > 0) {
    // Remounted now, the holders paint in the same frame as the nodes this batch moved.
    attempt(() =>
      flushSync(() => {
        for (const holder of remounts) {
          holder.wait = waits;
          holder.renew();
        }
      })
    );
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length > 1) throw new AggregateError(failures, "Inbox body renewals failed");
}

const TEXT_BLOCKS = "p, li, pre, h1, h2, h3, h4, h5, h6, td, th";
/** The elements Chromium credits words to: the text blocks, and the groups of a GitHub snippet's
 *  header, each a flex item, so a box between the figure, or the list item around it, and the
 *  words. */
const TEXT_HOLDERS = `[data-snippet-part], ${TEXT_BLOCKS}`;
/** A body's candidate holders: the holders of words and the images a renewal can time. */
export const INBOX_OPEN_CANDIDATES = `${TEXT_HOLDERS}, img`;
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
    const holder = text.parentElement?.closest<HTMLElement>(TEXT_HOLDERS);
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
  // A body an earlier renewal wrapped is renewed through that wrapper, never wrapped again.
  const only = root.childNodes.length === 1 ? root.firstElementChild : null;
  const holder = target ?? (only instanceof HTMLElement && wrappers.has(only) ? only : undefined);
  const fresh =
    holder === undefined
      ? root.ownerDocument.createElement("div")
      : (holder.cloneNode(false) as HTMLElement);
  fresh.setAttribute("elementtiming", identifier);
  tagged.add(fresh);
  if (target === undefined) wrappers.add(fresh);
  else holders.set(fresh, holders.get(target) ?? target);
  renewedAt.set(fresh, performance.now());
  if (holder === undefined) {
    fresh.append(...root.childNodes);
    root.append(fresh);
  } else {
    fresh.append(...holder.childNodes);
    holder.replaceWith(fresh);
    tagged.delete(holder);
  }
  renewed(holder, fresh);
  return fresh;
}
