/** @stack real its claim is which existing check of the built web app leaves a cached keyboard
 *  reopen of an Inbox thread without its native Element Timing mark, as the page's own
 *  `dispatch.inbox.open` mark and Chromium's own entries show it, which only a two-process stack
 *  serves */
/*
 * A diagnostic, not a row of the browser lane: it runs only where `INBOX_OPEN_FORCED=on`, in
 * two-process mode, against a built web app. Each row seeds alice's Inbox with two unanchored
 * document comment threads (a root and one reply each) and one long issue comment thread, and,
 * at 1024 x 768, `FORCED_ITERATIONS` times in a fresh context: opens thread A with a click, goes
 * back to the list, opens thread B with a click, and returns to A with `j`, A's read cached. One
 * forced sequence acts on that last open alone. The diagnostic overlay must record the app's
 * original arming cutoff, each renewal decision and the cause of each page change it counts; the
 * fixture records its forces and passive native entries separately.
 * The staged rows hold renewal only to capture completed-content pixels before its new paint; an
 * iteration whose hold started in time but outlasts `HOLD_BUDGET_MS` is void and runs again, at
 * most `MAX_VOIDS` times.
 * The state rows drive the shipped renewal owner with browser events alone, each requiring its
 * own cause before its renewing decision: a later holder B entering view by a scroll, by a
 * viewport resize or by an opacity transition while the tagged holder A stays above the screen,
 * an image loading in view, B scrolled in with no tagged holder left, a released selection or
 * focus, a clipped paint answered with nothing usable until a release, and unchanged or
 * outside-focus events, which must take no decision. Original forced rows need their full
 * diagnostic overlay; this edge proof's minimal overlay does not implement their delayed-arming
 * switch. Each row writes `<sequence>.json` and one summary. Native edge rows require native
 * marks; the excluded-layout row is a negative control, not a waiver of required native
 * completion.
 */

import { createHash } from "node:crypto";
import { writeFileSync } from "node:fs";
import type { DatadogRum } from "@datadog/browser-rum-slim";
import type { Page } from "@playwright/test";

import { DWELL_MS } from "../web/src/features/shell/useDwell";
import type { InboxOpenDiagnostic } from "../web/src/lib/browser-timing-draws";
import { inboxOpenElementTiming, PRESS_LIMIT_MS } from "../web/src/lib/timing-contract";
import { setLiveSessions } from "./agents";
import {
  createArtifactComment,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  getInbox,
  listMyReplies,
  uploadIssueFile,
} from "./api";
import { LAYOUTS } from "./inbox-open-press-record";
import { readerMarks, restoreReaderMarks } from "./inbox-open-press-seed";
import { asSession, replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { tenAtATime } from "./scale-seed";
import { expect, test } from "./test";
import { signIn } from "./users";

const enabled = process.env.INBOX_OPEN_FORCED === "on";
const iterations = Number(process.env.FORCED_ITERATIONS || "10");
if (!Number.isInteger(iterations) || iterations < 1) {
  throw new Error(`FORCED_ITERATIONS ${iterations} is not a whole number of iterations`);
}
/** A staged row's renewal hold must be released within this many ms of the open's press: the
 *  reading dwell marks the thread read DWELL_MS after the press, and the watch ends on its estimate
 *  1000 ms after its frame bound, which follows the press. The driver, not the product, releases
 *  the hold, so an iteration held longer is void: it keeps its record and counts neither way, and
 *  the row runs another, up to MAX_VOIDS. Only the interval the driver holds can void an
 *  iteration, never the product's timing: a hold that started more than HOLD_START_LIMIT_MS after
 *  the press began on a late completion, and that iteration counts as it ended. check.ts holds the
 *  same three numbers. */
const HOLD_BUDGET_MS = 800;
const HOLD_START_LIMIT_MS = 200;
const MAX_VOIDS = 2;

const SEQUENCES = [
  "none",
  "selection-over-result",
  "focus-in-body",
  "scroll-clipped-at-delivery",
  "detached-at-renewal",
  "watcher-armed-late",
  "replace-after-paint",
  "visible-image-offscreen-text",
  "visible-image-scroll-back",
  "staged-selection-in-paragraph",
  "staged-focused-caret",
  "staged-excluded-layout-control",
  "visible-b-after-scroll",
  "visible-b-after-resize",
  "visible-b-after-fade",
  "image-b-after-load",
  "no-target-b-after-scroll",
  "release-selection",
  "release-focus",
  "clipped-release",
] as const;
type Sequence = (typeof SEQUENCES)[number];
/** The rows whose native end the shipped renewal owner reaches from browser events alone. */
const STATE_ROWS: readonly Sequence[] = [
  "visible-b-after-scroll",
  "visible-b-after-resize",
  "visible-b-after-fade",
  "image-b-after-load",
  "no-target-b-after-scroll",
  "release-selection",
  "release-focus",
  "clipped-release",
];
/** The page change each B row's renewal of its later holder must follow (`page-change` records). */
const B_CAUSES: Partial<Record<Sequence, string>> = {
  "image-b-after-load": "image-load",
  "no-target-b-after-scroll": "visibility",
  "visible-b-after-fade": "transition",
  "visible-b-after-resize": "visibility",
  "visible-b-after-scroll": "visibility",
};
/** The viewport height the resize row grows the page to, from the intermediate layout's 768, and
 *  how long after B is placed it grows. */
const RESIZED_HEIGHT = 1_068;
const RESIZE_AFTER_MS = 200;
/** How long the image row's late image takes to answer. */
const LATE_IMAGE_MS = 300;
/** The words that open the later paragraph B of the B rows' root. */
const B_MARKER = "Paragraph B is the later holder.";

const PROJECT = "FORCED";
const ARM_DELAY_MS = 200;
const STAGED_DRAFT = "A draft retained through the staged paragraph's final paint.";
/** How long the page must have sent no read before a press. */
const QUIET_MS = 1_500;
/** How long past the press limit the driver waits for the page's own mark. */
const MARK_GRACE_MS = 3_000;
/** How long the driver keeps reading entries after a mark that was not an element's paint. */
const AFTER_ESTIMATE_MS = 3_000;

/** One Element Timing entry as a passive observer saw it, with the diagnostic count at arrival,
 *  and whether its element holds the reopened root's opening words (`a`) or B's (`b`). */
interface SeenEntry {
  readonly arrival: number;
  readonly connected: boolean | null;
  readonly diagnostics: number;
  readonly identifier: string;
  readonly paintTime: number | null;
  readonly presentationTime: number | null;
  readonly renderTime: number;
  readonly role: "a" | "b" | "img" | null;
  readonly stagedParagraph: boolean;
}

interface SeenMark {
  readonly at: number;
  readonly context: Record<string, unknown>;
  readonly diagnostics: number;
  readonly item: string | null;
}

interface ReaderPreservation {
  selectionKept: boolean;
  selectedTextKept: boolean;
  focusKept: boolean;
  scrollKept: boolean;
  collapsed: boolean | null;
  selectedText: string;
}

/** Where one holder of the reopened root stands, relative to the reading pane's top. */
interface HolderPlace {
  readonly bottom: number;
  readonly opacity: string;
  readonly tagged: boolean;
  readonly top: number;
  readonly visible: boolean;
}

interface StateGeometry {
  readonly a: HolderPlace | null;
  readonly b: HolderPlace | null;
  readonly bodyShown: boolean;
  readonly connected: boolean;
  /** The body's first image: the image row's late-loading holder. */
  readonly image: HolderPlace | null;
  readonly paneHeight: number;
  readonly scrollTop: number;
  /** How many of the body's elements carry the open's identifier. */
  readonly tagged: number;
}

interface EdgeEvidence {
  completedAt: number | null;
  pendingAtReader: boolean | null;
  paragraphKept: boolean | null;
  singleParagraph: boolean | null;
  imageVisible: boolean | null;
  textOffscreen: boolean | null;
  imagePrepared: boolean;
  geometryAtComplete: string | null;
  geometryAtMark: string | null;
  draftsKept: boolean | null;
  renewalHeld: boolean;
  renewalReleasedAt: number | null;
  /** The staged paragraph's Element Timing identifier at the mark. */
  tagAtMark: string | null;
  /** The staged paragraph's words, which name it in the overlay's `untagged` record. */
  stagedWords: string | null;
  /** Where the state rows' holders stood when the row prepared them and at the mark. */
  preparedGeometry: StateGeometry | null;
  markGeometry: StateGeometry | null;
  readonly targets: { at: number; tag: string }[];
}

/** What the page's first script keeps (`instrument`). */
interface ForcedState {
  armed: boolean;
  /** Whether the forced sequence acted on the reopen. */
  fired: boolean;
  seen: boolean;
  /** The reopened thread's result, the prefix of its Element Timing identifiers, and words of
   *  its root's body. */
  target: string | null;
  prefix: string;
  marker: string;
  /** The reopened thread's tagged targets already on the page when the reopen was armed. */
  staleTags: WeakSet<Element>;
  lastRequest: number;
  preservation: (() => ReaderPreservation) | null;
  preservedAtMark: ReaderPreservation | null;
  readonly edge: EdgeEvidence;
  readonly entries: SeenEntry[];
  readonly inputs: { at: number; type: string; key: string | null }[];
  readonly marks: SeenMark[];
}

/** The nodes of a decision's block a reopen must keep (`keepDecisionNodes`). */
interface HolderNodes {
  readonly article: Element | null;
  readonly block: Element;
  readonly bodies: readonly Element[];
  readonly card: Element | null;
  readonly rows: readonly (Element | null)[];
}

declare global {
  interface Window {
    __inboxForced: ForcedState;
    __holderNodes?: Readonly<Record<string, HolderNodes>>;
    __holderPicture?: { image: HTMLImageElement; removed: number; tagWrites: number };
    __INBOX_OPEN_DIAG_BEFORE_RENEW?: () => Promise<void> | undefined;
    __INBOX_OPEN_DIAG_RELEASE_RENEWAL?: () => void;
    __INBOX_OPEN_DIAG_ARM_DELAY_MS?: number;
    DD_RUM?: DatadogRum;
  }
}

/** The page's first script: the diagnostic array, the marks, the inputs, the entries a passive
 *  observer sees, and the one forced sequence of this row. */
function instrument({ bMarker, sequence }: { bMarker: string; sequence: Sequence }): void {
  const diagnostics: InboxOpenDiagnostic[] = [];
  window.__INBOX_OPEN_DIAG = diagnostics;
  const textBlocks = "p, li, pre, h1, h2, h3, h4, h5, h6, td, th";
  const state: ForcedState = {
    armed: false,
    edge: {
      completedAt: null,
      imagePrepared: false,
      imageVisible: null,
      paragraphKept: null,
      pendingAtReader: null,
      singleParagraph: null,
      targets: [],
      textOffscreen: null,
      geometryAtComplete: null,
      geometryAtMark: null,
      draftsKept: null,
      renewalHeld: false,
      renewalReleasedAt: null,
      tagAtMark: null,
      stagedWords: null,
      preparedGeometry: null,
      markGeometry: null,
    },
    entries: [],
    fired: false,
    inputs: [],
    lastRequest: performance.now(),
    marks: [],
    preservation: null,
    preservedAtMark: null,
    marker: "",
    prefix: "",
    seen: false,
    staleTags: new WeakSet(),
    target: null,
  };
  window.__inboxForced = state;
  let stagedParagraph: HTMLElement | null = null;
  let edgeTarget: Element | null = null;
  let draftAtComplete: string | null = null;
  let stateBody: HTMLElement | null = null;
  const drafts = () =>
    JSON.stringify(
      [...document.querySelectorAll<HTMLTextAreaElement>("textarea")].map((field) => field.value)
    );
  const stagedGeometry = () => {
    const paragraph = stagedParagraph;
    const body = paragraph?.parentElement;
    if (paragraph === null || body === null || body === undefined) return null;
    const text = document.createRange();
    text.selectNodeContents(paragraph);
    return JSON.stringify({
      body: body.getBoundingClientRect().toJSON(),
      display: getComputedStyle(paragraph).display,
      paragraph: paragraph.getBoundingClientRect().toJSON(),
      siblings: [
        paragraph.previousElementSibling,
        paragraph.nextElementSibling,
        body.previousElementSibling,
        body.nextElementSibling,
      ].map((element) => element?.getBoundingClientRect().toJSON() ?? null),
      style: paragraph.getAttribute("style"),
      text: [...text.getClientRects()].map((rect) => rect.toJSON()),
    });
  };
  // Where the root's holder A and its later holder B stand in the reading pane, which of them
  // carries the open's identifier, and whether the body is shown at all: in view means inside
  // both the pane and the window, as the product's own reading of a holder has it.
  const stateGeometry = (): StateGeometry | null => {
    const body = stateBody;
    const scroller = body?.closest("[data-inbox-pane-scroller]");
    if (body === null || scroller === null || scroller === undefined) return null;
    const port = scroller.getBoundingClientRect();
    const inView = (box: DOMRect) =>
      box.bottom > Math.max(port.top, 0) && box.top < Math.min(port.bottom, innerHeight);
    const placeOf = (holder: Element | null | undefined): HolderPlace | null => {
      if (holder === null || holder === undefined) return null;
      const box = holder.getBoundingClientRect();
      return {
        bottom: box.bottom - port.top,
        opacity: getComputedStyle(holder).opacity,
        tagged: holder.getAttribute("elementtiming")?.startsWith(state.prefix) === true,
        top: box.top - port.top,
        visible: box.width > 0 && box.height > 0 && inView(box),
      };
    };
    const place = (words: string) =>
      placeOf(
        [...body.querySelectorAll(textBlocks)].find(
          (element) => element.textContent?.includes(words) === true
        )
      );
    const box = body.getBoundingClientRect();
    return {
      a: place(state.marker),
      b: place(bMarker),
      bodyShown: box.height > 0 && inView(box),
      connected: body.isConnected,
      image: placeOf(body.querySelector("img")),
      paneHeight: port.height,
      scrollTop: scroller.scrollTop,
      tagged: body.querySelectorAll(`[elementtiming^="${state.prefix}"]`).length,
    };
  };
  const note = (phase: string, values: Record<string, unknown> = {}) => {
    diagnostics.push({ at: performance.now(), event: `force:${phase}`, ...values });
  };
  if (sequence.startsWith("staged-")) {
    window.__INBOX_OPEN_DIAG_BEFORE_RENEW = () => {
      if (
        !state.armed ||
        !state.fired ||
        state.edge.renewalHeld ||
        stagedParagraph === null ||
        !stagedParagraph.isConnected ||
        stagedParagraph.closest("[data-markdown-pending]") !== null
      )
        return;
      const waiting = Promise.withResolvers<void>();
      state.edge.renewalHeld = true;
      window.__INBOX_OPEN_DIAG_RELEASE_RENEWAL = waiting.resolve;
      note("renewal-held");
      return waiting.promise;
    };
  }
  const delivered = (identifier: string | null) =>
    state.entries.some((entry) => entry.identifier === identifier);
  const rememberReader = () => {
    const selection = getSelection();
    const anchor = selection?.anchorNode;
    const anchorOffset = selection?.anchorOffset;
    const focus = selection?.focusNode;
    const focusOffset = selection?.focusOffset;
    const active = document.activeElement;
    const text = selection?.toString() ?? "";
    const scroller = document.querySelector("[data-inbox-pane-scroller]");
    const scrollTop = scroller?.scrollTop;
    state.preservation = () => {
      const now = getSelection();
      return {
        collapsed: now?.isCollapsed ?? null,
        focusKept: document.activeElement === active,
        scrollKept: scroller?.scrollTop === scrollTop,
        selectedText: text,
        selectedTextKept: (now?.toString() ?? "") === text,
        selectionKept:
          now?.anchorNode === anchor &&
          now?.anchorOffset === anchorOffset &&
          now?.focusNode === focus &&
          now?.focusOffset === focusOffset,
      };
    };
  };

  for (const type of ["pointerdown", "keydown"]) {
    addEventListener(
      type,
      (event) => {
        if (!event.isTrusted) return;
        state.inputs.push({
          at: event.timeStamp,
          key: event instanceof KeyboardEvent ? event.key : null,
          type,
        });
      },
      { capture: true }
    );
  }
  new PerformanceObserver((list) => {
    if (list.getEntries().some((entry) => entry.name.includes("/api/"))) {
      state.lastRequest = performance.now();
    }
  }).observe({ buffered: true, type: "resource" });
  new PerformanceObserver((list) => {
    const arrival = performance.now();
    for (const entry of list.getEntries() as (PerformanceEntry & {
      element: Element | null;
      identifier: string;
      paintTime?: number;
      presentationTime?: number | null;
      renderTime: number;
    })[]) {
      const words = entry.element?.textContent ?? "";
      state.entries.push({
        arrival,
        connected: entry.element === null ? null : entry.element.isConnected,
        diagnostics: diagnostics.length,
        identifier: entry.identifier,
        paintTime: entry.paintTime ?? null,
        presentationTime: entry.presentationTime ?? null,
        renderTime: entry.renderTime,
        role:
          entry.element?.tagName === "IMG"
            ? "img"
            : state.marker !== "" && words.includes(state.marker)
              ? "a"
              : words.includes(bMarker)
                ? "b"
                : null,
        stagedParagraph: stagedParagraph !== null && entry.element === stagedParagraph,
      });
    }
  }).observe({ buffered: true, type: "element" });

  // The RUM SDK sets `window.DD_RUM` once it loads; its `addAction` is the call every mark of the
  // page makes (`rumMark`, `lib/rum.ts`), as the press driver reads it.
  let api: Window["DD_RUM"];
  Object.defineProperty(window, "DD_RUM", {
    configurable: true,
    get: () => api,
    set: (value: NonNullable<Window["DD_RUM"]>) => {
      const addAction = value.addAction.bind(value);
      value.addAction = (name, context) => {
        if (name === "dispatch.inbox.open") {
          const copied: Record<string, unknown> = JSON.parse(JSON.stringify(context ?? {}));
          if (state.armed) state.preservedAtMark = state.preservation?.() ?? null;
          if (state.armed && stagedParagraph !== null) {
            state.edge.geometryAtMark = stagedGeometry();
            state.edge.draftsKept = drafts() === draftAtComplete;
            state.edge.tagAtMark = stagedParagraph.getAttribute("elementtiming");
          }
          if (state.armed && stateBody !== null) state.edge.markGeometry = stateGeometry();
          state.marks.push({
            at: performance.now(),
            context: copied,
            diagnostics: diagnostics.length,
            item: new URL(location.href).searchParams.get("item"),
          });
          // An entry that Chromium holds until the page draws again arrives after this frame.
          if (state.armed && copied.render_source !== "element") {
            const frame = document.createElement("div");
            frame.style.cssText =
              "position:fixed;left:0;top:0;width:2px;height:2px;background:#000;z-index:2147483647";
            document.body.append(frame);
            note("frame-outside-result");
          }
        }
        addAction(name, context);
      };
      api = value;
    },
  });

  const staged = sequence.startsWith("staged-");
  const imageCase = sequence.startsWith("visible-image-");
  const stateRow =
    sequence.startsWith("visible-b-") ||
    sequence.startsWith("no-target-b-") ||
    sequence.startsWith("image-b-");
  const releaseRow = sequence.startsWith("release-");

  const beforeRenewal =
    sequence === "selection-over-result" ||
    sequence === "focus-in-body" ||
    sequence === "detached-at-renewal";
  const afterRenewal =
    sequence === "scroll-clipped-at-delivery" ||
    sequence === "replace-after-paint" ||
    sequence === "visible-image-scroll-back" ||
    sequence === "clipped-release";
  // A mutation callback runs in the microtask that the commit's first DOM change queued, before
  // the renewal's microtask, which the commit's layout effects queue later.
  new MutationObserver(() => {
    if (
      !state.armed ||
      state.target === null ||
      !(beforeRenewal || afterRenewal || staged || imageCase || stateRow || releaseRow)
    ) {
      return;
    }
    // The root's own words, not a body element's identity, pick the reopened thread's body: the
    // pane can reuse an element of the thread shown before, and keep one of the first open.
    const body = [...document.querySelectorAll(state.target)]
      .flatMap((result) => [...result.querySelectorAll<HTMLElement>("[data-inbox-open-body]")])
      .find(
        (candidate) =>
          candidate.textContent?.includes(state.marker) === true &&
          ![...candidate.querySelectorAll(`[elementtiming^="${state.prefix}"]`)].some((tag) =>
            state.staleTags.has(tag)
          )
      );
    if (body === undefined) return;
    const complete =
      body.closest("[data-markdown-pending]") === null &&
      body.querySelector("[data-markdown-pending]") === null &&
      body.querySelector(textBlocks) !== null;
    const tagged = body.querySelector<HTMLElement>(`[elementtiming^="${state.prefix}"]`);
    if (staged && state.fired && complete && state.edge.completedAt === null) {
      state.edge.completedAt = performance.now();
      state.edge.paragraphKept = body.querySelector("p") === stagedParagraph;
      state.edge.singleParagraph = body.querySelectorAll(textBlocks).length === 1;
      state.edge.geometryAtComplete = stagedGeometry();
      draftAtComplete = drafts();
      note("staged-complete", {
        paragraphKept: state.edge.paragraphKept,
        singleParagraph: state.edge.singleParagraph,
      });
    }
    if (imageCase && tagged !== null && tagged !== edgeTarget) {
      edgeTarget = tagged;
      state.edge.targets.push({ at: performance.now(), tag: tagged.tagName });
      note("image-target", { tag: tagged.tagName });
    }
    if (state.fired) return;
    if (!state.seen) {
      state.seen = true;
      note("first-seen", { complete, renewed: tagged !== null });
    }
    if (staged) {
      const paragraph = body.querySelector("p");
      const text =
        paragraph === null
          ? null
          : document.createTreeWalker(paragraph, NodeFilter.SHOW_TEXT).nextNode();
      if (
        paragraph === null ||
        text === null ||
        complete ||
        paragraph.querySelector("strong") === null
      )
        return;
      if (sequence === "staged-excluded-layout-control") {
        paragraph.style.display = "inline-block";
      }
      if (sequence === "staged-focused-caret") {
        paragraph.tabIndex = -1;
        paragraph.focus({ preventScroll: true });
      }
      getSelection()?.setBaseAndExtent(text, 2, text, sequence === "staged-focused-caret" ? 2 : 10);
      stagedParagraph = paragraph;
      state.edge.stagedWords = paragraph.textContent?.slice(0, 80) ?? null;
      state.fired = true;
      state.edge.pendingAtReader = true;
      rememberReader();
      note("staged-reader", {
        descendants: paragraph.querySelectorAll("*").length,
        pending: !complete,
      });
      return;
    }
    if (stateRow || releaseRow) {
      if (!complete || tagged !== null) return;
      const scroller = body.closest<HTMLElement>("[data-inbox-pane-scroller]");
      const holders = [...body.querySelectorAll<HTMLElement>(textBlocks)];
      const a = holders.find((holder) => holder.textContent?.includes(state.marker) === true);
      const b = holders.find((holder) => holder.textContent?.includes(bMarker) === true);
      if (scroller === null || a === undefined) return;
      stateBody = body;
      if (releaseRow) {
        // The only holder is protected, in a layout the in-place renewal does not cover.
        a.style.display = "inline-block";
        if (sequence === "release-focus") {
          a.tabIndex = -1;
          a.focus({ preventScroll: true });
        } else {
          const text = document.createTreeWalker(a, NodeFilter.SHOW_TEXT).nextNode();
          if (text === null) return;
          getSelection()?.setBaseAndExtent(text, 2, text, 10);
        }
        state.fired = true;
        state.edge.preparedGeometry = stateGeometry();
        note("protected", {
          focused: document.activeElement === a,
          selected: getSelection()?.toString() ?? "",
        });
        // Controls outside the result take the focus without touching the body's reader state.
        const outside = document.createElement("div");
        outside.style.cssText = "position:fixed;right:0;bottom:0;z-index:2147483647";
        outside.innerHTML =
          '<button type="button">First outside</button><button type="button">Second outside</button>';
        document.body.append(outside);
        const [first, second] = outside.querySelectorAll("button");
        if (sequence === "release-focus") {
          setTimeout(() => {
            first.focus({ preventScroll: true });
            note("released", { focused: document.activeElement === first });
          }, 300);
          return;
        }
        setTimeout(() => {
          note("unchanged-start");
          document.dispatchEvent(new Event("selectionchange"));
          first.focus({ preventScroll: true });
          setTimeout(() => {
            second.focus({ preventScroll: true });
            document.dispatchEvent(new Event("selectionchange"));
            setTimeout(() => {
              note("unchanged-end", {
                focused: document.activeElement === second,
                selected: getSelection()?.toString() ?? "",
              });
              getSelection()?.removeAllRanges();
              note("released");
            }, 100);
          }, 100);
        }, 100);
        return;
      }
      if (b === undefined) return;
      state.fired = true;
      scroller.style.paddingBottom = "300vh";
      scroller.style.overflowAnchor = "none";
      // B's top margin stays inside the body when A is gone, so the body stays shown.
      body.style.display = "flow-root";
      const pane = scroller.getBoundingClientRect();
      if (sequence === "visible-b-after-fade") {
        // B starts transparent with no transition, so it paints nothing before it fades in.
        const fade = document.createElement("style");
        fade.textContent =
          "[data-forced-fade]{opacity:0}[data-forced-fade][data-forced-shown]{opacity:1;transition:opacity 150ms linear}";
        document.head.append(fade);
        b.setAttribute("data-forced-fade", "");
        // The document's capture listener runs before the watch's own on the page's root.
        const faded = (event: Event) => {
          if (event.target !== b || !("propertyName" in event) || event.propertyName !== "opacity")
            return;
          document.removeEventListener("transitionend", faded, true);
          note("b-faded", { geometry: stateGeometry() });
        };
        document.addEventListener("transitionend", faded, true);
      }
      // B lies far below the pane, or inside it for the fade.
      b.style.marginTop = `${sequence === "visible-b-after-fade" ? 300 : 3000}px`;
      // The pane's top sits 100 px below A: the body is shown, and A is not.
      scroller.scrollTop += a.getBoundingClientRect().bottom - pane.top + 100;
      if (sequence === "visible-b-after-resize") {
        // B sits 100 px below the window's bottom edge, which the resize moves 300 px down.
        b.style.marginTop = "0px";
        b.style.marginTop = `${Math.max(0, innerHeight + 100 - b.getBoundingClientRect().top)}px`;
      }
      if (sequence === "image-b-after-load") {
        // An image without a size of its own is 0 x 0 in view until its late answer loads.
        const late = document.createElement("img");
        late.alt = "";
        late.style.cssText = "display:block;margin-top:200px";
        // An element's load event never reaches the window, so the document's capture listener
        // notes it, before the watch's own on the page's root.
        const loaded = (event: Event) => {
          if (event.target !== late) return;
          document.removeEventListener("load", loaded, true);
          note("image-loaded", { geometry: stateGeometry() });
        };
        document.addEventListener("load", loaded, true);
        late.src = `https://forced-picture.test/late.png?open=${performance.now()}`;
        a.after(late);
      }
      state.edge.preparedGeometry = stateGeometry();
      note("b-prepared", { geometry: state.edge.preparedGeometry });
      if (sequence === "no-target-b-after-scroll") {
        setTimeout(() => {
          const tags = body.querySelectorAll(`[elementtiming^="${state.prefix}"]`);
          for (const tag of tags) tag.remove();
          note("target-removed", { geometry: stateGeometry(), removed: tags.length });
        }, 120);
      }
      if (sequence === "visible-b-after-resize") {
        // The driver grows the viewport; the pane grows with it and takes B into view.
        addEventListener(
          "resize",
          () => note("b-shown", { geometry: stateGeometry(), scrollTop: scroller.scrollTop }),
          { once: true }
        );
        return;
      }
      if (sequence === "image-b-after-load") return;
      setTimeout(() => {
        const scrollBefore = scroller.scrollTop;
        if (sequence === "visible-b-after-fade") b.setAttribute("data-forced-shown", "");
        else {
          scroller.scrollTop +=
            b.getBoundingClientRect().top - scroller.getBoundingClientRect().top - 200;
        }
        note("b-shown", {
          geometry: stateGeometry(),
          scrollAfter: scroller.scrollTop,
          scrollBefore,
        });
      }, 250);
      return;
    }
    if (imageCase && !state.edge.imagePrepared) {
      const image = body.querySelector("img");
      const scroller = body.closest<HTMLElement>("[data-inbox-pane-scroller]");
      const text = [...body.querySelectorAll("p")].find((paragraph) =>
        paragraph.textContent?.includes(state.marker)
      );
      if (!complete || tagged !== null || image === null || scroller === null || text === undefined)
        return;
      image.style.cssText = "display:block;width:600px;height:1200px;max-height:none";
      scroller.scrollTop = 0;
      const clip = scroller.getBoundingClientRect();
      const picture = image.getBoundingClientRect();
      state.edge.imageVisible = picture.top < clip.bottom && picture.bottom > clip.top;
      state.edge.textOffscreen = text.getBoundingClientRect().top >= clip.bottom;
      state.edge.imagePrepared = true;
      note("image-prepared", {
        imageVisible: state.edge.imageVisible,
        textOffscreen: state.edge.textOffscreen,
      });
      if (sequence === "visible-image-offscreen-text") state.fired = true;
      return;
    }
    if (beforeRenewal ? !complete || tagged !== null : tagged === null) return;
    state.fired = true;
    if (sequence === "clipped-release") stateBody = body;
    if (sequence === "selection-over-result") {
      getSelection()?.selectAllChildren(document.body);
      note("selected", { collapsed: getSelection()?.isCollapsed ?? null });
      rememberReader();
    } else if (sequence === "focus-in-body") {
      const block = body.querySelector<HTMLElement>(textBlocks);
      if (block === null) return;
      block.tabIndex = -1;
      block.focus({ preventScroll: true });
      const text = document.createTreeWalker(block, NodeFilter.SHOW_TEXT).nextNode();
      if (text !== null) getSelection()?.collapse(text, Math.min(2, text.textContent?.length ?? 0));
      rememberReader();
      note("focused", { focused: document.activeElement === block, tag: block.tagName });
    } else if (sequence === "detached-at-renewal") {
      const place = document.createComment("forced detach");
      body.replaceWith(place);
      note("detached", { connected: body.isConnected });
      setTimeout(() => {
        place.replaceWith(body);
        note("reattached", { connected: body.isConnected });
      }, 0);
    } else {
      // The frame after the renewal paints the target first; a task its callback posts runs
      // after that paint and before Chromium reports it.
      requestAnimationFrame(() => {
        setTimeout(() => {
          const target = body.querySelector<HTMLElement>(`[elementtiming^="${state.prefix}"]`);
          if (target === null) {
            note("no-target");
            return;
          }
          const identifier = target.getAttribute("elementtiming");
          if (sequence === "replace-after-paint") {
            const fresh = target.cloneNode(false) as HTMLElement;
            fresh.append(...target.childNodes);
            target.replaceWith(fresh);
            note("replaced", { delivered: delivered(identifier), identifier });
            return;
          }
          const scroller = body.closest<HTMLElement>("[data-inbox-pane-scroller]");
          if (scroller === null) {
            note("no-scroller");
            return;
          }
          const before = scroller.scrollTop;
          scroller.style.paddingBottom = "200vh";
          scroller.scrollTop = scroller.scrollHeight;
          if (sequence === "clipped-release") {
            // The reader selects in the clipped target, in a layout the in-place renewal does
            // not cover, so the clipped paint's answer finds nothing usable until the release.
            target.style.display = "inline-block";
            const text = document.createTreeWalker(target, NodeFilter.SHOW_TEXT).nextNode();
            if (text !== null) getSelection()?.setBaseAndExtent(text, 2, text, 10);
          }
          note("clipped", {
            before,
            delivered: delivered(identifier),
            identifier,
            scrollTop: scroller.scrollTop,
            selected: getSelection()?.toString() ?? "",
          });
          setTimeout(() => {
            scroller.style.paddingBottom = "";
            scroller.scrollTop = before;
            note("unclipped", { delivered: delivered(identifier), scrollTop: scroller.scrollTop });
            if (sequence !== "clipped-release") return;
            setTimeout(() => {
              getSelection()?.removeAllRanges();
              note("released", { geometry: stateGeometry() });
            }, 250);
          }, 300);
        }, 0);
      });
    }
  }).observe(document, {
    attributeFilter: ["data-markdown-pending"],
    attributes: true,
    childList: true,
    subtree: true,
  });
}

interface ForcedSeed {
  readonly document: string;
  readonly long: string;
  /** Each unanchored thread's root, with the first sentence of the root's body. */
  readonly threads: readonly { readonly id: string; readonly opening: string }[];
}

/** The Markdown of each unanchored thread's root, in the shape the row needs. */
function rootBody(sequence: Sequence, opening: string): string {
  if (sequence.startsWith("staged-")) {
    return `${opening} ${"**later** ".repeat(350)}Completed paragraph.`;
  }
  if (B_CAUSES[sequence] !== undefined) {
    return [
      `${opening} ${"Holder A keeps its words. ".repeat(6)}`,
      "",
      `${B_MARKER} ${"Holder B keeps its words. ".repeat(6)}`,
    ].join("\n");
  }
  if (sequence.startsWith("release-") || sequence === "clipped-release") {
    return `${opening} ${"The only holder keeps its words. ".repeat(8)}`;
  }
  return [
    ...(sequence.startsWith("visible-image-")
      ? ["![Loop image](https://forced-picture.test/loop.png)", ""]
      : []),
    opening,
    "",
    ...(sequence.startsWith("visible-image-")
      ? []
      : [
          "A cached body keeps its completed Markdown, so a reopen draws it at once. ".repeat(8),
          "",
          "- The root keeps its words.",
          "- The reply keeps its own.",
          "",
          "The note closes with one sentence.",
        ]),
  ].join("\n");
}

/** Alice's Inbox: a long issue comment thread, then two unanchored comment threads on a project
 *  document, each her root and the session's reply. */
async function seedInbox(sequence: Sequence): Promise<ForcedSeed> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: PROJECT, name: "Forced cached reopen" });
  const issue = await createIssue({ project: PROJECT, title: "A long comment thread" });
  const long = await seedCommentThread(issue.key, "The long thread's root.", "Long reply 1.");
  await tenAtATime(83, (index) =>
    createComment(
      issue.key,
      {
        body: `Long reply ${index + 2}. ${"A paragraph the long thread holds below the fold. ".repeat(12)}`,
        reply_to: long,
      },
      asSession()
    )
  );
  const document = await createProjectDocument(PROJECT, {
    content: [
      "# Reopen runbook",
      "",
      "## Steps",
      "",
      "The threads on this document have no anchor.",
    ].join("\n"),
    name: "forced-reopen.md",
  });
  const threads: { id: string; opening: string }[] = [];
  for (const number of [1, 2]) {
    const opening = `Runbook note ${number} opens with one sentence.`;
    const root = await createArtifactComment(document.artifact.id, {
      body: rootBody(sequence, opening),
    });
    await createArtifactComment(
      document.artifact.id,
      { body: `Runbook note reply ${number}.`, reply_to: root.id },
      asSession()
    );
    threads.push({ id: root.id, opening });
  }
  await expect
    .poll(
      async () => {
        const rows = (await listMyReplies({ kind: ["reply"], state: "inbox" })).rows ?? [];
        return [...threads.map(({ id }) => id), long].every((id) =>
          rows.some((row) => row.thread_id === id)
        );
      },
      { message: "alice's Inbox lists the three threads", timeout: 60_000 }
    )
    .toBe(true);
  return { document: document.artifact.id, long, threads };
}

/** Waits until the page has finished every read for `QUIET_MS`. */
async function quiet(page: Page): Promise<void> {
  await page.waitForFunction(
    (quietMs: number) => performance.now() - window.__inboxForced.lastRequest > quietMs,
    QUIET_MS,
    { polling: 250, timeout: 60_000 }
  );
}

/** The first mark from `from` on of an open of `item` that started at or after the last input,
 *  or null once the press limit and its grace have passed without one. */
async function markOf(page: Page, from: number, item: string): Promise<SeenMark | null> {
  return page
    .waitForFunction(
      ({ from, item }) => {
        const { inputs, marks } = window.__inboxForced;
        const last = inputs.at(-1);
        if (last === undefined) return null;
        return (
          marks.slice(from).find((mark) => {
            const pressToMark = mark.context.press_to_mark_ms;
            return (
              mark.item === item &&
              typeof pressToMark === "number" &&
              mark.at - pressToMark >= last.at - 2
            );
          }) ?? null
        );
      },
      { from, item },
      { polling: 50, timeout: PRESS_LIMIT_MS + MARK_GRACE_MS }
    )
    .then((handle) => handle.jsonValue() as Promise<SeenMark>)
    .catch((error: unknown) => {
      if (error instanceof Error && error.name === "TimeoutError") return null;
      throw error;
    });
}

/** How a mark ended: Chromium's paint of an element, an estimate, past the bound, or no mark. */
function outcomeOf(mark: SeenMark | null): "native" | "estimate" | "overBound" | "noMark" {
  if (mark === null) return "noMark";
  if (typeof mark.context.over_bound_ms === "number") return "overBound";
  return mark.context.render_source === "element" ? "native" : "estimate";
}

/** The diagnostic reason a record names, or null for a record that names none. */
function reasonOf(record: InboxOpenDiagnostic): string | null {
  if (record.event === "renewal")
    return record.answer === "element" ? null : `renewal:${record.answer}`;
  return typeof record.reason === "string" ? `${record.event}:${record.reason}` : null;
}

/** What b6a3's own sequence must show once A's earlier open has completed and its tags are gone:
 *  the reopen is timed from its `j` press, renewed after its arming, and ends inside its bound at
 *  a fresh paint after that arming. */
function reopenProblems(
  seen: {
    readonly diagnostics: readonly InboxOpenDiagnostic[];
    readonly entries: readonly SeenEntry[];
    readonly inputs: readonly { readonly at: number }[];
  },
  firstOpen: SeenMark | null,
  mark: SeenMark,
  prefix: string
): string[] {
  const armed = seen.diagnostics.filter((record) => record.event === "watch-armed").at(-1);
  const input = seen.inputs.at(-1);
  const duration = mark.context.duration_ms;
  const committedAt = armed?.committedAt;
  if (
    input === undefined ||
    typeof duration !== "number" ||
    typeof committedAt !== "number" ||
    typeof armed?.started !== "number"
  ) {
    return ["did not record the reopen's press, arming and mark"];
  }
  const problems: string[] = [];
  if (firstOpen === null) problems.push("reopened A before its first open completed");
  if (Math.abs(armed.started - input.at) >= 0.05) problems.push("did not time the reopen from j");
  if (duration > PRESS_LIMIT_MS || mark.context.over_bound_ms !== undefined) {
    problems.push("did not mark inside the reopen's bound");
  }
  if (
    !seen.diagnostics.some(
      (record) => record.event === "decision" && record.renewed === true && record.at >= committedAt
    )
  ) {
    problems.push("renewed nothing after the reopen's arming");
  }
  if (
    !seen.entries.some(
      (entry) =>
        entry.identifier.startsWith(prefix) &&
        entry.connected === true &&
        entry.renderTime > committedAt &&
        Math.abs(entry.renderTime - (input.at + duration)) < 0.05
    )
  ) {
    problems.push("did not end at a fresh paint after the reopen's arming");
  }
  return problems;
}

/** What the decision row's reopen must show: it is timed from its `k` press and ends inside its
 *  bound; a renewal runs under this open's own claim, which starts at its press (a Markdown body's
 *  renewal decision, or the holders' rescan, `holder-renewal`), whether or not the watch has armed;
 *  no paint from before the press is accepted; and the open ends at a fresh paint after that
 *  renewal. */
function claimedReopenProblems(
  seen: {
    readonly diagnostics: readonly InboxOpenDiagnostic[];
    readonly entries: readonly SeenEntry[];
    readonly inputs: readonly { readonly at: number }[];
  },
  firstOpen: SeenMark | null,
  mark: SeenMark,
  prefix: string
): string[] {
  const armed = seen.diagnostics.filter((record) => record.event === "watch-armed").at(-1);
  const input = seen.inputs.at(-1);
  const duration = mark.context.duration_ms;
  if (input === undefined || typeof duration !== "number" || typeof armed?.started !== "number") {
    return ["did not record the reopen's press, arming and mark"];
  }
  const problems: string[] = [];
  if (firstOpen === null) problems.push("reopened A before its first open completed");
  if (Math.abs(armed.started - input.at) >= 0.05) problems.push("did not time the reopen from k");
  if (duration > PRESS_LIMIT_MS || mark.context.over_bound_ms !== undefined) {
    problems.push("did not mark inside the reopen's bound");
  }
  const renewal = seen.diagnostics.find(
    (record) =>
      ((record.event === "decision" && record.renewed === true) ||
        record.event === "holder-renewal") &&
      record.at > input.at
  );
  if (renewal === undefined) problems.push("renewed nothing under the reopen's own claim");
  if (
    seen.diagnostics.some(
      (record) =>
        record.event === "accepted" &&
        typeof record.identifier === "string" &&
        record.identifier.startsWith(prefix) &&
        typeof record.renderTime === "number" &&
        record.renderTime <= input.at
    )
  ) {
    problems.push("accepted a paint from before the reopen's press");
  }
  if (
    renewal === undefined ||
    !seen.entries.some(
      (entry) =>
        entry.identifier.startsWith(prefix) &&
        entry.connected === true &&
        entry.renderTime > renewal.at &&
        Math.abs(entry.renderTime - (input.at + duration)) < 0.05
    )
  ) {
    problems.push("did not end at the fresh paint of the reopen's own renewal");
  }
  return problems;
}

/** What a state row's iteration shows beyond its native end, from the overlay's renewal
 *  decisions, the fixture's notes and the passive entries; each miss is one problem. */
function stateProblems(
  sequence: Sequence,
  seen: {
    readonly diagnostics: readonly InboxOpenDiagnostic[];
    readonly edge: EdgeEvidence;
    readonly entries: readonly SeenEntry[];
    readonly inputs: readonly { readonly at: number }[];
  },
  mark: SeenMark | null,
  opening: string,
  prefix: string
): string[] {
  const problems: string[] = [];
  const noted = (phase: string) =>
    seen.diagnostics.find((record) => record.event === `force:${phase}`);
  // The root's words name its decisions; with holder A removed, B's words open the root.
  const decisions = seen.diagnostics.filter(
    (record) =>
      record.event === "decision" &&
      typeof record.root === "string" &&
      (record.root.includes(opening) || record.root.includes(B_MARKER))
  );
  const renewed = decisions.filter((record) => record.renewed === true);
  const holds = (record: InboxOpenDiagnostic | undefined, words: string) =>
    typeof record?.words === "string" && record.words.includes(words);
  const input = seen.inputs.at(-1);
  const duration = mark?.context.duration_ms;
  const markAt =
    input === undefined || typeof duration !== "number" ? undefined : input.at + duration;
  const ofOpen = (entry: SeenEntry) =>
    entry.identifier.startsWith(prefix) && entry.connected === true;
  if (
    markAt === undefined ||
    !seen.entries.some((entry) => ofOpen(entry) && Math.abs(entry.renderTime - markAt) < 0.05)
  ) {
    problems.push("did not end at an entry of the open");
  }
  const bRow = B_CAUSES[sequence] !== undefined;
  const imageRow = sequence === "image-b-after-load";
  const role = imageRow ? "img" : bRow ? "b" : "a";
  // The mark is the latest paint of every visible target, which another body can give: the
  // expected holder's fresh paint must be one of them.
  const paintedInMark = (from: number) =>
    markAt !== undefined &&
    seen.entries.some(
      (entry) =>
        ofOpen(entry) &&
        entry.role === role &&
        entry.renderTime > from &&
        entry.renderTime <= markAt + 0.05
    );
  // The overlay logs what raised each page count (`page-change`). The overlay and the fixture
  // write one array in the order things happen, and the page's clock is coarse enough to give a
  // cause and the change it raised the same time, so the array's order decides.
  const changes = (from: InboxOpenDiagnostic, to: InboxOpenDiagnostic) => {
    const start = seen.diagnostics.indexOf(from);
    const end = seen.diagnostics.indexOf(to);
    return seen.diagnostics.filter(
      (record, index) => record.event === "page-change" && index > start && index < end
    );
  };
  if (bRow) {
    const trigger = noted(imageRow ? "image-loaded" : "b-shown");
    const prepared = seen.edge.preparedGeometry;
    const atMark = seen.edge.markGeometry;
    const later = (geometry: StateGeometry | null | undefined) =>
      imageRow ? geometry?.image : geometry?.b;
    const fade = sequence === "visible-b-after-fade";
    if (
      prepared === null ||
      !prepared.bodyShown ||
      prepared.a?.visible !== false ||
      (fade
        ? prepared.b?.visible !== true || prepared.b.opacity !== "0"
        : later(prepared)?.visible !== false)
    ) {
      problems.push("did not start from a shown body with A and the later holder out of view");
    }
    if (renewed[0]?.reason !== "complete" || !holds(renewed[0], opening)) {
      problems.push("did not tag A at completion");
    }
    const renewedLater = renewed.filter((record) =>
      imageRow ? record.tag === "IMG" : holds(record, B_MARKER)
    );
    // The row's own cause, noted as it happened: B in view after its scroll or resize, the late
    // image loaded in view, or B opaque once its fade ended.
    const cause = fade ? noted("b-faded") : trigger;
    const causeGeometry = cause?.geometry as StateGeometry | null | undefined;
    if (
      cause === undefined ||
      later(causeGeometry)?.visible !== true ||
      (fade && causeGeometry?.b?.opacity !== "1")
    ) {
      problems.push("did not record the later holder in view as its cause happened");
    }
    if (trigger === undefined || renewedLater.length !== 1 || renewedLater[0].at <= trigger.at) {
      problems.push("did not renew the later holder once, after it came into view");
    } else if (changes(cause ?? trigger, renewedLater[0]).at(-1)?.cause !== B_CAUSES[sequence]) {
      problems.push(`did not renew the later holder on its own ${B_CAUSES[sequence]} change`);
    }
    if (trigger === undefined || !paintedInMark(trigger.at)) {
      problems.push("did not paint the later holder into the mark after it came into view");
    }
    // A tag lives only while the open waits, so the holder's tag is read from the entries the open
    // accepted: a paint of the later holder's own element, after its renewal, and never an older one.
    const isLater = (record: InboxOpenDiagnostic) =>
      record.event === "accepted" &&
      typeof record.identifier === "string" &&
      record.identifier.startsWith(prefix) &&
      typeof record.renderTime === "number" &&
      (imageRow
        ? record.tag === "IMG"
        : typeof record.words === "string" && record.words.includes(B_MARKER));
    const renewedAt = renewedLater.length === 1 ? renewedLater[0].at : undefined;
    const acceptedLater = seen.diagnostics.filter(isLater);
    if (
      later(atMark)?.visible !== true ||
      renewedAt === undefined ||
      !acceptedLater.some((record) => (record.renderTime as number) > renewedAt)
    ) {
      problems.push("did not accept a fresh paint of the later holder's own tag");
    }
    if (
      renewedAt !== undefined &&
      acceptedLater.some((record) => (record.renderTime as number) <= renewedAt)
    ) {
      problems.push("accepted a paint of the later holder from before its renewal");
    }
    if (atMark?.a?.visible === true) problems.push("showed A at the mark");
    if (fade && (trigger === undefined || trigger.scrollAfter !== trigger.scrollBefore)) {
      problems.push("scrolled while B faded in");
    }
    if (sequence === "visible-b-after-resize") {
      const geometry = trigger?.geometry as StateGeometry | null | undefined;
      if (
        prepared === null ||
        geometry === null ||
        geometry === undefined ||
        geometry.scrollTop !== prepared.scrollTop ||
        geometry.paneHeight <= prepared.paneHeight
      ) {
        problems.push("did not grow the pane without a scroll");
      }
    }
    if (sequence === "no-target-b-after-scroll") {
      const removed = noted("target-removed");
      const geometry = removed?.geometry as StateGeometry | null | undefined;
      if (
        removed === undefined ||
        removed.removed === 0 ||
        geometry?.tagged !== 0 ||
        geometry.bodyShown !== true
      ) {
        problems.push("did not leave a shown body without a tagged holder");
      }
    }
    return problems;
  }
  const released = noted("released");
  if (released === undefined) return [...problems, "never released the holder"];
  if (renewed.some((record) => record.reason !== "complete" && record.at < released.at)) {
    problems.push("renewed before the release");
  }
  const renewedA = renewed.find((record) => record.at > released.at && holds(record, opening));
  if (!paintedInMark(released.at)) problems.push("did not paint A into the mark after the release");
  if (renewedA === undefined) problems.push("did not renew A after the release");
  else if (changes(released, renewedA).length > 0) {
    problems.push("counted a page change between the release and the renewal");
  }
  if (sequence === "release-selection") {
    const start = noted("unchanged-start");
    const end = noted("unchanged-end");
    const protectedText = noted("protected")?.selected;
    if (
      start === undefined ||
      end === undefined ||
      decisions.some((record) => record.at >= start.at && record.at <= end.at)
    ) {
      problems.push("took a decision on unchanged or outside-focus events");
    }
    if (
      typeof protectedText !== "string" ||
      protectedText === "" ||
      end?.selected !== protectedText
    ) {
      problems.push("did not keep the protecting selection through the unchanged events");
    }
  }
  if (sequence === "release-focus" && noted("protected")?.focused !== true) {
    problems.push("did not focus the protected holder");
  }
  if (sequence.startsWith("release-") && renewed.some((record) => record.reason === "complete")) {
    problems.push("found a usable holder at completion");
  }
  if (sequence === "clipped-release") {
    const clipped = noted("clipped");
    if (clipped === undefined || clipped.selected === "") {
      problems.push("did not protect the clipped target");
    }
    if (
      !decisions.some(
        (record) => record.reason === "clipped" && record.kind === "none" && record.at < released.at
      )
    ) {
      problems.push("did not answer the clipped paint with nothing usable before the release");
    }
    if (!renewed.some((record) => record.reason === "clipped" && record.at > released.at)) {
      problems.push("did not answer the clipped paint again after the release");
    }
  }
  return problems;
}

for (const sequence of SEQUENCES) {
  // SLOW(>=2s): each iteration loads a fresh context, opens three threads and, after an estimate, reads entries for three more seconds.
  test(`a cached keyboard reopen of an unanchored document comment thread under ${sequence}`, async ({
    browser,
  }, testInfo) => {
    test.skip(!enabled, "only a command that sets INBOX_OPEN_FORCED=on runs this");
    test.setTimeout(
      120_000 + (iterations + MAX_VOIDS) * (3 * (PRESS_LIMIT_MS + MARK_GRACE_MS) + 40_000)
    );
    const seed = await seedInbox(sequence);
    const marks = await readerMarks();
    const records: Record<string, unknown>[] = [];
    const problems: string[] = [];
    const outcomes = { estimate: 0, native: 0, noMark: 0, overBound: 0 };
    const reasons: Record<string, number> = {};
    let counted = 0;
    const voids: number[] = [];
    try {
      for (let iteration = 1; counted < iterations; iteration += 1) {
        await restoreReaderMarks(marks);
        const context = await browser.newContext({ viewport: LAYOUTS.intermediate });
        try {
          if (sequence.startsWith("visible-image-")) {
            await context.route("https://forced-picture.test/loop.png", (route) =>
              route.fulfill({
                body: Buffer.from(ONE_PIXEL_PNG, "base64"),
                contentType: "image/png",
              })
            );
          }
          if (sequence === "image-b-after-load") {
            // The image answers after the completed body's decisions, so it loads in view later.
            await context.route("https://forced-picture.test/late.png*", async (route) => {
              await new Promise((resolve) => setTimeout(resolve, LATE_IMAGE_MS));
              await route.fulfill({
                body: Buffer.from(ONE_PIXEL_PNG, "base64"),
                contentType: "image/png",
              });
            });
          }
          await signIn(context, "alice");
          await context.addInitScript(instrument, { bMarker: B_MARKER, sequence });
          const page = await context.newPage();
          await page.goto("/?assignee=everyone");
          await page.locator("[data-inbox-row]").first().waitFor({ timeout: 60_000 });
          await page.waitForFunction(() => window.DD_RUM !== undefined, undefined, {
            timeout: 30_000,
          });
          await quiet(page);
          const order = await page
            .locator("[data-inbox-row]")
            .evaluateAll((listed) => listed.map((row) => row.getAttribute("data-inbox-row") ?? ""));
          // `j` from B's reading view opens the row below B.
          const [b, a] = seed.threads
            .map((thread) => ({ ...thread, at: order.indexOf(replyRowId(thread.id)) }))
            .sort((first, second) => first.at - second.at);
          if (a === undefined || b === undefined || b.at === -1 || a.at !== b.at + 1) {
            throw new Error(`j from B must reach A, and the list holds ${order.join(", ")}`);
          }
          const rowA = replyRowId(a.id);
          const rowB = replyRowId(b.id);
          const drawnA = `#inbox-pane [data-inbox-thread="${a.id}"]`;
          const drawnB = `#inbox-pane [data-inbox-thread="${b.id}"]`;
          const prefix = inboxOpenElementTiming(a.id, "");

          await page.locator(`[data-inbox-row="${rowA}"]`).locator("time").first().click();
          await page.locator(drawnA).waitFor({ timeout: 60_000 });
          const firstOpen = await markOf(page, 0, rowA);
          if (sequence.startsWith("staged-")) {
            await page
              .locator(drawnA)
              .locator("textarea")
              .last()
              .evaluate((box, draft) => {
                const write = Object.getOwnPropertyDescriptor(
                  HTMLTextAreaElement.prototype,
                  "value"
                )?.set;
                if (write === undefined) throw new Error("the composer has no value setter");
                write.call(box, draft);
                box.dispatchEvent(new Event("input", { bubbles: true }));
              }, STAGED_DRAFT);
          }
          await page.keyboard.press("Escape");
          await page.waitForFunction(
            () => new URL(location.href).searchParams.get("item") === null
          );
          await quiet(page);
          const beforeB = await page.evaluate(() => window.__inboxForced.marks.length);
          await page.locator(`[data-inbox-row="${rowB}"]`).locator("time").first().click();
          await page.locator(drawnB).waitFor({ timeout: 60_000 });
          const openB = await markOf(page, beforeB, rowB);
          await quiet(page);
          const readBeforeAt = sequence.startsWith("staged-")
            ? await page.evaluate(() => performance.now())
            : null;
          const readBefore = sequence.startsWith("staged-")
            ? ((await listMyReplies({ kind: ["reply"], state: "inbox" })).rows?.find(
                (row) => row.thread_id === a.id
              )?.unread ?? null)
            : null;

          const start = await page.evaluate(
            ({ armDelayMs, marker, prefix, sequence, target }) => {
              const state = window.__inboxForced;
              state.target = target;
              state.prefix = prefix;
              state.marker = marker;
              state.staleTags = new WeakSet(
                document.querySelectorAll(`[elementtiming^="${prefix}"]`)
              );
              state.seen = false;
              state.fired = sequence === "watcher-armed-late";
              if (state.fired) window.__INBOX_OPEN_DIAG_ARM_DELAY_MS = armDelayMs;
              state.armed = true;
              return {
                at: performance.now(),
                diagnostics: window.__INBOX_OPEN_DIAG?.length ?? 0,
                entries: state.entries.length,
                inputs: state.inputs.length,
                marks: state.marks.length,
              };
            },
            {
              armDelayMs: ARM_DELAY_MS,
              marker: a.opening,
              prefix,
              sequence,
              target: drawnA,
            }
          );
          await page.keyboard.press("j");
          if (sequence === "visible-b-after-resize") {
            await page.waitForFunction(
              () =>
                window.__INBOX_OPEN_DIAG?.some(({ event }) => event === "force:b-prepared") ===
                true,
              undefined,
              { polling: 16, timeout: 10_000 }
            );
            // The completed body's own decisions settle first, as the other B rows wait 250 ms.
            await page.waitForTimeout(RESIZE_AFTER_MS);
            await page.setViewportSize({
              height: RESIZED_HEIGHT,
              width: LAYOUTS.intermediate.width,
            });
          }
          let beforePixels:
            | {
                bytes: Buffer;
                clip: { x: number; y: number; width: number; height: number };
                path: string;
              }
            | undefined;
          if (sequence.startsWith("staged-")) {
            await page.waitForFunction(
              () =>
                window.__inboxForced.edge.renewalHeld &&
                window.__inboxForced.edge.completedAt !== null &&
                window.__INBOX_OPEN_DIAG_RELEASE_RENEWAL !== undefined,
              undefined,
              { timeout: 10_000 }
            );
            const paragraph = page
              .locator(drawnA)
              .locator("[data-inbox-open-body]")
              .filter({ hasText: a.opening })
              .locator("p")
              .first();
            const clip = await paragraph.evaluate((element) => {
              const box = element.getBoundingClientRect();
              const port = element.closest("[data-inbox-pane-scroller]")?.getBoundingClientRect();
              if (port === undefined) throw new Error("the staged paragraph has no scroller");
              const left = Math.max(0, box.left, port.left);
              const top = Math.max(0, box.top, port.top);
              const right = Math.min(innerWidth, box.right, port.right);
              const bottom = Math.min(innerHeight, box.bottom, port.bottom);
              if (right <= left || bottom <= top)
                throw new Error("the staged paragraph is not visible");
              return {
                x: left + scrollX,
                y: top + scrollY,
                width: right - left,
                height: bottom - top,
              };
            });
            // The bytes stay in memory while the renewal is held: the driver releases the hold, so
            // a disk write here would lengthen it. The file is written after the second screenshot.
            beforePixels = {
              bytes: await page.screenshot({ clip, caret: "hide" }),
              clip,
              path: testInfo.outputPath(`iteration-${iteration}-before.png`),
            };
            await page.evaluate(() => {
              const release = window.__INBOX_OPEN_DIAG_RELEASE_RENEWAL;
              if (release === undefined) throw new Error("no held renewal can be released");
              window.__inboxForced.edge.renewalReleasedAt = performance.now();
              window.__INBOX_OPEN_DIAG_RELEASE_RENEWAL = undefined;
              release();
            });
          }
          const mark = await markOf(page, start.marks, rowA);
          const outcome = outcomeOf(mark);
          // Read right after the mark, before the screenshot, at a time the record keeps: the
          // reading dwell may mark the thread read on its own once it has stood long enough.
          const readAfterAt = sequence.startsWith("staged-")
            ? await page.evaluate(() => performance.now())
            : null;
          const readAfter = sequence.startsWith("staged-")
            ? ((await listMyReplies({ kind: ["reply"], state: "inbox" })).rows?.find(
                (row) => row.thread_id === a.id
              )?.unread ?? null)
            : null;
          let pixels: {
            same: boolean;
            before: string;
            after: string;
            beforeSha256: string;
            afterSha256: string;
            clip: { x: number; y: number; width: number; height: number };
          } | null = null;
          let screenshotAt: number | null = null;
          if (beforePixels !== undefined) {
            const path = testInfo.outputPath(`iteration-${iteration}-after.png`);
            screenshotAt = await page.evaluate(() => performance.now());
            const after = await page.screenshot({ path, clip: beforePixels.clip, caret: "hide" });
            writeFileSync(beforePixels.path, beforePixels.bytes);
            pixels = {
              same: beforePixels.bytes.equals(after),
              before: beforePixels.path,
              after: path,
              beforeSha256: createHash("sha256").update(beforePixels.bytes).digest("hex"),
              afterSha256: createHash("sha256").update(after).digest("hex"),
              clip: beforePixels.clip,
            };
            await testInfo.attach(`pixels-before-${iteration}`, {
              contentType: "image/png",
              path: beforePixels.path,
            });
            await testInfo.attach(`pixels-after-${iteration}`, {
              contentType: "image/png",
              path,
            });
          }
          if (outcome === "estimate" || outcome === "overBound") {
            await page.waitForTimeout(AFTER_ESTIMATE_MS);
          }
          const seen = await page.evaluate((from) => {
            const state = window.__inboxForced;
            return {
              diagnostics: window.__INBOX_OPEN_DIAG?.slice(from.diagnostics) ?? [],
              entries: state.entries.slice(from.entries),
              edge: state.edge,
              fired: state.fired,
              inputs: state.inputs.slice(from.inputs),
              item: new URL(location.href).searchParams.get("item"),
              marks: state.marks.slice(from.marks),
              now: performance.now(),
              preservation: state.preservedAtMark,
            };
          }, start);
          const draft = sequence.startsWith("staged-")
            ? await page.locator(drawnA).locator("textarea").last().inputValue()
            : null;
          const armed = seen.diagnostics.findLast(
            (record) => record.event === "watch-armed" && record.selectionId === a.id
          );
          const held = seen.diagnostics.find((record) => record.event === "renewal-held");
          const released = seen.diagnostics.find((record) => record.event === "renewal-released");
          const hold =
            typeof armed?.committedAt === "number"
              ? {
                  committedAt: armed.committedAt,
                  heldAt: held?.at ?? null,
                  heldMs:
                    held !== undefined && released !== undefined ? released.at - held.at : null,
                  heldQueue: held?.queued ?? null,
                  releasedAt: released?.at ?? null,
                  releasedQueue: released?.queued ?? null,
                }
              : null;
          const press = seen.inputs.at(-1);
          const heldAt = hold?.heldAt ?? null;
          const releasedAt = hold?.releasedAt ?? null;
          const outlasted: InboxOpenDiagnostic | undefined =
            press?.key === "j" &&
            heldAt !== null &&
            releasedAt !== null &&
            heldAt - press.at <= HOLD_START_LIMIT_MS &&
            releasedAt - press.at > HOLD_BUDGET_MS
              ? {
                  at: releasedAt,
                  budgetMs: HOLD_BUDGET_MS,
                  event: "renewal-hold-outlasted",
                  heldAfterPressMs: heldAt - press.at,
                  press: press.at,
                  releasedAfterPressMs: releasedAt - press.at,
                  startLimitMs: HOLD_START_LIMIT_MS,
                }
              : undefined;
          const instrumentFailures = [
            ...seen.diagnostics.filter(
              (record) =>
                record.event === "renewal-hold-failed" || record.event === "renewal-hold-expired"
            ),
            ...(outlasted === undefined ? [] : [outlasted]),
          ];
          // This iteration's own problems: a void iteration keeps them in its record alone.
          const found: string[] = [];
          records.push({
            a: rowA,
            prefix,
            b: rowB,
            firstOpen,
            iteration,
            mark,
            openB,
            outcome,
            start,
            draft,
            readAfter,
            readAfterAt,
            readBefore,
            readBeforeAt,
            screenshotAt,
            hold,
            instrumentFailures,
            pixels,
            problems: found,
            ...seen,
          });
          if (seen.item !== rowA) found.push(`iteration ${iteration} landed on ${seen.item}`);
          if (seen.inputs.at(-1)?.key !== "j") {
            found.push(`iteration ${iteration}'s last input was not j`);
          }
          if (
            seen.preservation !== null &&
            (!seen.preservation.selectionKept ||
              !seen.preservation.selectedTextKept ||
              !seen.preservation.focusKept ||
              !seen.preservation.scrollKept)
          ) {
            found.push(
              `iteration ${iteration} changed the reader's selection, focus, caret or scroll`
            );
          }
          if (
            (sequence.startsWith("staged-") || sequence.startsWith("visible-image-")) &&
            sequence !== "staged-excluded-layout-control" &&
            outcome !== "native"
          ) {
            found.push(`edge iteration ${iteration} ended ${outcome}`);
          }
          if (STATE_ROWS.includes(sequence)) {
            if (outcome !== "native") found.push(`state iteration ${iteration} ended ${outcome}`);
            for (const problem of stateProblems(sequence, seen, mark, a.opening, prefix)) {
              found.push(`iteration ${iteration} ${problem}`);
            }
          }
          if (sequence === "staged-excluded-layout-control" && outcome !== "estimate") {
            found.push(`excluded-layout control iteration ${iteration} ended ${outcome}`);
          }
          if (sequence.startsWith("staged-") && draft !== STAGED_DRAFT) {
            found.push(`iteration ${iteration} lost the retained reply draft`);
          }
          if (sequence.startsWith("staged-") && pixels?.same !== true) {
            found.push(`iteration ${iteration} changed the staged paragraph's visible pixels`);
          }
          // The reading dwell marks a thread read once it has stood DWELL_MS from the press, so a
          // read that starts later cannot tell the open's own change from the dwell's: that
          // iteration is refused as inconclusive, and an earlier change is the open's own.
          if (
            sequence.startsWith("staged-") &&
            sequence !== "staged-excluded-layout-control" &&
            (readBefore !== true || readAfter !== readBefore)
          ) {
            found.push(
              readAfterAt === null || press === undefined || readAfterAt >= press.at + DWELL_MS
                ? `iteration ${iteration} read the unread state only after the dwell could end: inconclusive`
                : `iteration ${iteration} changed the cached thread's unread state`
            );
          }
          if (
            sequence.startsWith("staged-") &&
            (!seen.edge.pendingAtReader ||
              !seen.edge.paragraphKept ||
              !seen.edge.singleParagraph ||
              !seen.edge.draftsKept ||
              seen.edge.geometryAtComplete !== seen.edge.geometryAtMark ||
              seen.edge.completedAt === null)
          ) {
            found.push(`iteration ${iteration} did not retain one staged paragraph`);
          }
          if (
            sequence.startsWith("staged-") &&
            sequence !== "staged-excluded-layout-control" &&
            mark !== null
          ) {
            const input = seen.inputs.at(-1);
            const duration = mark.context.duration_ms;
            const completedAt = seen.edge.completedAt;
            if (
              input === undefined ||
              typeof duration !== "number" ||
              completedAt === null ||
              input.at + duration <= completedAt ||
              !seen.entries.some(
                (entry) =>
                  entry.stagedParagraph &&
                  entry.connected === true &&
                  entry.renderTime > completedAt &&
                  entry.renderTime <= input.at + duration
              ) ||
              !seen.entries.some(
                (entry) =>
                  entry.identifier.startsWith(prefix) &&
                  entry.connected === true &&
                  Math.abs(entry.renderTime - (input.at + duration)) < 0.05
              )
            ) {
              found.push(`iteration ${iteration} did not end at a fresh completed-stage paint`);
            }
          }
          if (
            sequence.startsWith("visible-image-") &&
            (!seen.edge.imageVisible ||
              !seen.edge.textOffscreen ||
              seen.edge.targets.length !== (sequence === "visible-image-scroll-back" ? 2 : 1) ||
              seen.edge.targets.some(({ tag }) => tag !== "IMG"))
          ) {
            found.push(`iteration ${iteration} churned or did not renew the visible image`);
          }
          if (sequence !== "none" && !seen.fired) {
            found.push(`iteration ${iteration} did not apply ${sequence}`);
          }
          if (
            !seen.diagnostics.some(
              ({ event }) => event === "watch-armed" || event === "arm-skipped"
            )
          ) {
            found.push(`iteration ${iteration} recorded no arming: the build lacks the hooks`);
          }
          if (instrumentFailures.length > 0) {
            found.push(`iteration ${iteration} ended with an instrument failure`);
          }
          if (
            sequence.startsWith("staged-") &&
            (hold === null ||
              hold.heldAt === null ||
              hold.releasedAt === null ||
              hold.heldAt <= hold.committedAt)
          ) {
            found.push(`iteration ${iteration} did not hold and release its completed renewal`);
          }
          if (sequence === "none" && outcome !== "native") {
            found.push(`control iteration ${iteration} ended ${outcome}`);
          }
          if (sequence === "none" && mark !== null) {
            for (const problem of reopenProblems(seen, firstOpen, mark, prefix)) {
              found.push(`iteration ${iteration} ${problem}`);
            }
          }
          if (outlasted !== undefined) {
            voids.push(iteration);
            if (voids.length > MAX_VOIDS) {
              problems.push(
                `${voids.length} iterations held their renewal more than ${HOLD_BUDGET_MS} ms past the press, and at most ${MAX_VOIDS} may be void`
              );
              break;
            }
          } else {
            counted += 1;
            outcomes[outcome] += 1;
            for (const record of seen.diagnostics) {
              const reason = reasonOf(record);
              if (reason !== null) reasons[reason] = (reasons[reason] ?? 0) + 1;
            }
            problems.push(...found);
          }
        } finally {
          await context.close();
        }
      }
    } finally {
      const summary = { ...outcomes, problems, reasons, voids };
      const path = testInfo.outputPath(`${sequence}.json`);
      writeFileSync(
        path,
        JSON.stringify(
          {
            chromium: browser.version(),
            iterations,
            records,
            seed,
            sequence,
            summary,
            viewport: LAYOUTS.intermediate,
          },
          null,
          1
        )
      );
      await testInfo.attach(sequence, { contentType: "application/json", path });
      console.log(
        `inbox-open-forced ${sequence}: native ${outcomes.native}, estimate ${outcomes.estimate}, over bound ${outcomes.overBound}, no mark ${outcomes.noMark}, void ${voids.length}${voids.length === 0 ? "" : ` (iteration ${voids.join(", ")})`}, reasons ${JSON.stringify(reasons)}`
      );
    }
    expect(problems, `${sequence}: harness sanity and the none control`).toEqual([]);
  });
}

/** The rows that prove the React-owned holders' rules in the app: a picture in a reply refreshed
 *  while no open waits, and a decision reopened with its card still mounted. */
const HOLDER_ROWS = ["picture-refresh-no-open", "decision-reopen-still-mounted"] as const;
type HolderRow = (typeof HOLDER_ROWS)[number];
/** The holder rows force nothing: the first script only records. */
const UNFORCED: Sequence = "none";
const LATER_REPLY = "A later reply arrives while no open waits.";
const DECISION_A = "Which service moves first?";
const DECISION_B = "Which service moves last?";

/** Uploads the one-pixel picture to `issueKey` and answers the address a body embeds it by. */
async function seededPicture(issueKey: string): Promise<string> {
  const uploaded = await uploadIssueFile(issueKey, {
    bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
    contentType: "image/png",
    name: "shot.png",
  });
  return `![shot.png](dispatch://${issueKey}/artifact/${uploaded.artifact.slug}@v1)`;
}

/** The decision block `blockId` asking `question` with its own two options. */
function decisionLines(blockId: string, question: string, options: readonly string[]): string[] {
  return [
    `:::ask{#${blockId} urgency="med" multiple="false" state="open"}`,
    question,
    "",
    ...options.map((option) => `- ${option}`),
    ":::",
    "",
  ];
}

interface HolderSeed {
  readonly issueKey: string;
  /** The row the iteration opens first, and the decision row it moves to and back from. */
  readonly first: string;
  readonly second?: string;
  readonly root?: string;
  /** The picture row's embedded picture, which each iteration's own thread holds. */
  readonly picture?: string;
}

/** A comment thread on `issueKey` whose reply holds `picture`, once alice's Inbox lists it. Each
 *  iteration of the picture row reads a thread of its own: the later replies an earlier iteration
 *  added would fold the picture's reply away once the open marks the thread read. */
async function pictureThread(
  issueKey: string,
  picture: string
): Promise<{ first: string; root: string }> {
  const root = await seedCommentThread(
    issueKey,
    "A reply below holds a picture.",
    `The reply that holds a picture.\n\n${picture}`
  );
  await expect
    .poll(
      async () =>
        ((await listMyReplies({ kind: ["reply"], state: "inbox" })).rows ?? []).some(
          (listed) => listed.thread_id === root
        ),
      { message: "alice's Inbox lists the picture's thread", timeout: 60_000 }
    )
    .toBe(true);
  return { first: replyRowId(root), root };
}

async function seedHolderRow(row: HolderRow): Promise<HolderSeed> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: PROJECT, name: "Forced holders" });
  const pictures = await createIssue({ project: PROJECT, title: "The pictures' issue" });
  const picture = await seededPicture(pictures.key);
  if (row === "picture-refresh-no-open") {
    return { ...(await pictureThread(pictures.key, picture)), issueKey: pictures.key, picture };
  }
  const issue = await createIssue({
    project: PROJECT,
    spec: [
      "# Rollout",
      "",
      "## Rollout order",
      "",
      ...decisionLines("first-order", `${DECISION_A} ${picture}`, [
        "Ledger first",
        "Mirrors first",
      ]),
      ...decisionLines("last-order", DECISION_B, ["Ledger last", "Mirrors last"]),
    ].join("\n"),
    title: "Rollout order",
  });
  const asks: Record<string, string> = {};
  await expect
    .poll(
      async () => {
        for (const listed of await getInbox()) {
          if (listed.block_id === "first-order" || listed.block_id === "last-order") {
            asks[listed.block_id] = listed.id;
          }
        }
        return Object.keys(asks).length;
      },
      { message: "alice's Inbox lists both decisions", timeout: 60_000 }
    )
    .toBe(2);
  return { first: asks["first-order"], issueKey: issue.key, second: asks["last-order"] };
}

/** The nodes of decision `askId`'s block that A->B->A must keep, kept on `window.__holderNodes`:
 *  the block, its card (the header slot's content), the Inbox bodies outside its footer, and its
 *  footer's article and option rows. */
function keepDecisionNodes(askId: string): { bodies: number; pictures: number; rows: number } {
  const block = document.querySelector<HTMLElement>(`[data-inbox-decision="${askId}"]`);
  if (block === null) throw new Error(`decision ${askId} is not drawn as the selected block`);
  const footer = block.querySelector("[data-dispatch-ask-footer]");
  const card = block.querySelector("[data-dispatch-ask-header]")?.firstElementChild ?? null;
  const article = footer?.querySelector("article[data-ask-card]") ?? null;
  const rows = [...(footer?.querySelectorAll('input[type="radio"]') ?? [])].map((radio) =>
    radio.closest("label")
  );
  const bodies = [...block.querySelectorAll("[data-inbox-open-body]")].filter(
    (body) => footer === null || !footer.contains(body)
  );
  window.__holderNodes = {
    ...window.__holderNodes,
    [askId]: { article, block, bodies, card, rows },
  };
  return {
    bodies: bodies.length,
    pictures: block.querySelectorAll("img").length,
    rows: rows.length,
  };
}

/** Whether each node `keepDecisionNodes` kept for `askId` is the same connected node of that
 *  block now, whichever decision is selected: only the selected one carries Inbox markers, so
 *  the bodies are compared while it is selected. */
function decisionNodesKept(askId: string) {
  const kept = window.__holderNodes?.[askId];
  if (kept === undefined) throw new Error(`decision ${askId}'s nodes were not kept`);
  const { block } = kept;
  const footer = block.querySelector("[data-dispatch-ask-footer]");
  const card = block.querySelector("[data-dispatch-ask-header]")?.firstElementChild ?? null;
  const rows = [...(footer?.querySelectorAll('input[type="radio"]') ?? [])].map((radio) =>
    radio.closest("label")
  );
  const bodies = [...block.querySelectorAll("[data-inbox-open-body]")].filter(
    (body) => footer === null || !footer.contains(body)
  );
  return {
    article:
      kept.article !== null && footer?.querySelector("article[data-ask-card]") === kept.article,
    block: block.isConnected,
    bodies: bodies.length,
    bodiesKept:
      bodies.length === kept.bodies.length &&
      bodies.every((body, index) => body === kept.bodies[index]),
    card: kept.card !== null && card === kept.card,
    rows: rows.length,
    rowsKept:
      rows.length > 0 &&
      rows.length === kept.rows.length &&
      rows.every((row, index) => row !== null && row === kept.rows[index]),
  };
}

/** Watches the reply's picture from now: every write of an Element Timing identifier onto an
 *  image and every image that leaves the pane, kept on `window.__holderPicture`. */
function watchPicture(): { taggedAtStart: boolean } {
  const image = document.querySelector<HTMLImageElement>("#inbox-pane img");
  if (image === null) throw new Error("the reply's picture is not drawn");
  const watch = { image, removed: 0, tagWrites: 0 };
  new MutationObserver((records) => {
    for (const record of records) {
      if (record.type === "attributes" && record.target instanceof HTMLImageElement) {
        watch.tagWrites++;
      }
      for (const node of record.removedNodes) {
        if (
          node instanceof HTMLImageElement ||
          (node instanceof Element && node.querySelector("img"))
        ) {
          watch.removed++;
        }
      }
    }
  }).observe(document.body, {
    attributeFilter: ["elementtiming"],
    childList: true,
    subtree: true,
  });
  window.__holderPicture = watch;
  return { taggedAtStart: image.hasAttribute("elementtiming") };
}

function pictureKept() {
  const watch = window.__holderPicture;
  if (watch === undefined) throw new Error("the reply's picture was not watched");
  const now = document.querySelector<HTMLImageElement>("#inbox-pane img");
  return {
    removed: watch.removed,
    same: now === watch.image && watch.image.isConnected,
    tagWrites: watch.tagWrites,
    taggedAtEnd: now?.hasAttribute("elementtiming") ?? null,
  };
}

for (const row of HOLDER_ROWS) {
  // SLOW(>=2s): each iteration loads a fresh context, opens a row and waits out its reads twice.
  test(`a holder row of the Inbox open under ${row}`, async ({ browser }, testInfo) => {
    test.skip(!enabled, "only a command that sets INBOX_OPEN_FORCED=on runs this");
    test.setTimeout(120_000 + iterations * (3 * (PRESS_LIMIT_MS + MARK_GRACE_MS) + 40_000));
    const seed = await seedHolderRow(row);
    const marks = await readerMarks();
    const records: Record<string, unknown>[] = [];
    const problems: string[] = [];
    const outcomes = { estimate: 0, native: 0, noMark: 0, overBound: 0 };
    try {
      for (let iteration = 1; iteration <= iterations; iteration += 1) {
        const thread =
          row === "picture-refresh-no-open" && iteration > 1
            ? await pictureThread(seed.issueKey, seed.picture as string)
            : { first: seed.first, root: seed.root };
        await restoreReaderMarks(marks);
        const context = await browser.newContext({ viewport: LAYOUTS.intermediate });
        try {
          await signIn(context, "alice");
          await context.addInitScript(instrument, { bMarker: B_MARKER, sequence: UNFORCED });
          const page = await context.newPage();
          await page.goto("/?assignee=everyone");
          await page.locator("[data-inbox-row]").first().waitFor({ timeout: 60_000 });
          await page.waitForFunction(() => window.DD_RUM !== undefined, undefined, {
            timeout: 30_000,
          });
          await quiet(page);
          const order = await page
            .locator("[data-inbox-row]")
            .evaluateAll((listed) =>
              listed.map((item) => item.getAttribute("data-inbox-row") ?? "")
            );
          if (row === "picture-refresh-no-open") {
            await page
              .locator(`[data-inbox-row="${thread.first}"]`)
              .locator("time")
              .first()
              .click();
            await page.locator(`#inbox-pane [data-inbox-thread="${thread.root}"] img`).waitFor({
              timeout: 60_000,
            });
            const open = await markOf(page, 0, thread.first);
            // Once the page has read nothing for a while the open's watch has stopped, so no
            // open waits while the later reply refreshes the thread.
            await quiet(page);
            const start = await page.evaluate(watchPicture);
            await createComment(
              seed.issueKey,
              { body: LATER_REPLY, reply_to: thread.root },
              asSession()
            );
            await page
              .locator(`#inbox-pane [data-inbox-thread="${thread.root}"]`)
              .getByText(LATER_REPLY)
              .waitFor({ timeout: 60_000 });
            await quiet(page);
            const picture = { ...start, ...(await page.evaluate(pictureKept)), refreshed: true };
            const outcome = outcomeOf(open);
            outcomes[outcome] += 1;
            records.push({ iteration, mark: open, outcome, picture, row: thread.first });
            if (
              !picture.same ||
              picture.removed > 0 ||
              picture.tagWrites > 0 ||
              picture.taggedAtStart ||
              picture.taggedAtEnd !== false
            ) {
              problems.push(
                `iteration ${iteration} changed the picture: ${JSON.stringify(picture)}`
              );
            }
            continue;
          }
          const second = seed.second as string;
          const firstAt = order.indexOf(seed.first);
          const secondAt = order.indexOf(second);
          if (firstAt === -1 || secondAt === -1 || Math.abs(firstAt - secondAt) !== 1) {
            throw new Error(
              `the two decisions must be adjacent, and the list holds ${order.join(", ")}`
            );
          }
          // A is the upper decision, opened by a click; `j` moves to B and `k` back to A.
          const [a, b] = firstAt < secondAt ? [seed.first, second] : [second, seed.first];
          await page.locator(`[data-inbox-row="${a}"]`).locator("time").first().click();
          await page.locator(`[data-inbox-decision="${a}"]`).waitFor({ timeout: 60_000 });
          const firstOpen = await markOf(page, 0, a);
          await quiet(page);
          const nodes = { a: await page.evaluate(keepDecisionNodes, a) };
          const beforeB = await page.evaluate(() => window.__inboxForced.marks.length);
          await page.keyboard.press("j");
          await page.locator(`[data-inbox-decision="${b}"]`).waitFor({ timeout: 60_000 });
          const openB = await markOf(page, beforeB, b);
          await quiet(page);
          const away = await page.evaluate(decisionNodesKept, a);
          const nodesB = await page.evaluate(keepDecisionNodes, b);
          const prefix = inboxOpenElementTiming(a, "");
          const start = await page.evaluate((prefix) => {
            const state = window.__inboxForced;
            state.prefix = prefix;
            return {
              diagnostics: window.__INBOX_OPEN_DIAG?.length ?? 0,
              entries: state.entries.length,
              inputs: state.inputs.length,
              marks: state.marks.length,
            };
          }, prefix);
          await page.keyboard.press("k");
          await page.locator(`[data-inbox-decision="${a}"]`).waitFor({ timeout: 60_000 });
          const mark = await markOf(page, start.marks, a);
          const outcome = outcomeOf(mark);
          if (outcome === "estimate" || outcome === "overBound") {
            await page.waitForTimeout(AFTER_ESTIMATE_MS);
          }
          const kept = {
            a: await page.evaluate(decisionNodesKept, a),
            b: await page.evaluate(decisionNodesKept, b),
          };
          const seen = await page.evaluate((from) => {
            const state = window.__inboxForced;
            return {
              diagnostics: window.__INBOX_OPEN_DIAG?.slice(from.diagnostics) ?? [],
              entries: state.entries.slice(from.entries),
              inputs: state.inputs.slice(from.inputs),
              item: new URL(location.href).searchParams.get("item"),
            };
          }, start);
          outcomes[outcome] += 1;
          records.push({
            a,
            away,
            b,
            firstOpen,
            iteration,
            kept,
            mark,
            nodes: { ...nodes, b: nodesB },
            openB,
            outcome,
            prefix,
            ...seen,
          });
          if (seen.item !== a) problems.push(`iteration ${iteration} landed on ${seen.item}`);
          if (seen.inputs.at(-1)?.key !== "k") {
            problems.push(`iteration ${iteration}'s last input was not k`);
          }
          if (outcome !== "native") problems.push(`iteration ${iteration} ended ${outcome}`);
          // A keeps its card, its bodies and its footer's article and option rows across the
          // switches, and B keeps its card and footer while A is selected again.
          if (
            !kept.a.block ||
            !kept.a.card ||
            !kept.a.bodiesKept ||
            !kept.a.article ||
            !kept.a.rowsKept ||
            !kept.b.card ||
            !kept.b.article ||
            !kept.b.rowsKept
          ) {
            problems.push(`iteration ${iteration} did not keep its nodes: ${JSON.stringify(kept)}`);
          }
          if (mark !== null) {
            for (const problem of claimedReopenProblems(seen, firstOpen, mark, prefix)) {
              problems.push(`iteration ${iteration} ${problem}`);
            }
          }
        } finally {
          await context.close();
        }
      }
    } finally {
      const summary = { ...outcomes, problems };
      const path = testInfo.outputPath(`${row}.json`);
      writeFileSync(
        path,
        JSON.stringify(
          {
            chromium: browser.version(),
            iterations,
            records,
            seed,
            sequence: row,
            summary,
            viewport: LAYOUTS.intermediate,
          },
          null,
          1
        )
      );
      await testInfo.attach(row, { contentType: "application/json", path });
      console.log(
        `inbox-open-forced ${row}: native ${outcomes.native}, estimate ${outcomes.estimate}, over bound ${outcomes.overBound}, no mark ${outcomes.noMark}`
      );
    }
    expect(problems, `${row}: the holder row's own checks`).toEqual([]);
  });
}
