/** @stack real its claim is which path of the built web app leaves a cached keyboard reopen of an
 *  Inbox thread without its native Element Timing mark, as the page's own `dispatch.inbox.open`
 *  mark names it in `missed_paint`, which only a two-process stack serves */

import { writeFileSync } from "node:fs";
import type { DatadogRum } from "@datadog/browser-rum-slim";
import type { Page } from "@playwright/test";

import {
  INBOX_OPEN_LATER_ATTRIBUTE,
  inboxOpenInView,
  inboxOpenPrefix,
} from "../web/src/lib/inbox-open-end";
import { PRESS_LIMIT_MS } from "../web/src/lib/timing-contract";
import { setLiveSessions } from "./agents";
import {
  createArtifactComment,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  listMyReplies,
} from "./api";
import { LAYOUTS, MARK_PRESSED_SINCE_SCRIPT } from "./inbox-open-press-record";
import { readerMarks, restoreReaderMarks } from "./inbox-open-press-seed";
import {
  asSession,
  holdReadMarks,
  replyRowId,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { tenAtATime } from "./scale-seed";
import { expect, test } from "./test";
import { signIn } from "./users";

test.use({ trace: "off" });

const enabled = process.env.INBOX_OPEN_FORCED === "on";
const iterations = Number(process.env.FORCED_ITERATIONS || "10");
if (!Number.isInteger(iterations) || iterations < 1) {
  throw new Error(`FORCED_ITERATIONS ${iterations} is not a whole number of iterations`);
}

const SEQUENCES = {
  none: "native",
  "scroll-clipped-at-delivery": "native",
  "replace-after-paint": "native",
  "tagged-after-paint": "estimate",
  "unloaded-picture-after-paint": "overBound",
  "target-scrolled-out": "native",
  "visible-image-offscreen-text": "native",
  "visible-image-scroll-back": "native",
  "visible-b-after-scroll": "estimate",
  "visible-b-after-resize": "estimate",
  "visible-b-after-anchoring": "estimate",
  "visible-b-after-fade": "native",
  "no-target-b-after-scroll": "estimate",
} as const;
type Sequence = keyof typeof SEQUENCES;
const MOVED: Partial<Record<Sequence, "b" | "picture">> = {
  "no-target-b-after-scroll": "b",
  "visible-b-after-anchoring": "b",
  "visible-b-after-fade": "b",
  "visible-b-after-resize": "b",
  "visible-b-after-scroll": "b",
  "visible-image-offscreen-text": "picture",
  "visible-image-scroll-back": "picture",
};
const PICTURE_URL = "https://forced-picture.test/loop.png";
const NEVER_PICTURE_URL = "https://forced-picture.test/never.png";
const PLANT_AFTER_MS = 300;
const PLANT_AFTER_FRAMES = 5;
const B_MARKER = "Paragraph B is the later holder.";
const ROOM_MARKER = "Room paragraph";

const PROJECT = "FORCED";
const QUIET_MS = 1_500;
const MARK_GRACE_MS = 3_000;
const AFTER_ESTIMATE_MS = 3_000;
const RESIZE_AFTER_MS = 200;
const RESIZE_PX = 300;

interface SeenEntry {
  readonly arrival: number;
  readonly connected: boolean | null;
  readonly identifier: string;
  readonly inView: boolean;
  readonly paintTime: number | null;
  readonly renderTime: number;
  readonly role: "b" | "picture" | null;
}

interface SeenMark {
  readonly at: number;
  readonly context: Record<string, unknown>;
  readonly item: string | null;
}

interface Note {
  readonly at: number;
  readonly event: string;
  readonly [field: string]: unknown;
}

interface Place {
  readonly loaded?: boolean;
  readonly opacity: string;
  readonly shown: boolean;
  readonly tagged: boolean;
}

interface Places {
  readonly a: Place | null;
  readonly b: Place | null;
  readonly picture: Place | null;
  readonly scrollTop: number;
}

interface ForcedState {
  armed: boolean;
  fired: boolean;
  target: string | null;
  tagged: string;
  marker: string;
  staleTags: WeakSet<Element>;
  readonly columnWrites: { at: number; how: string }[];
  lastRequest: number;
  moving: Element | null;
  places: (() => Places) | null;
  atMark: Places | null;
  readonly entries: SeenEntry[];
  readonly inputs: { at: number; type: string; key: string | null }[];
  readonly marks: SeenMark[];
  readonly notes: Note[];
}

declare global {
  interface Window {
    __inboxForced: ForcedState;
    DD_RUM?: DatadogRum;
  }
}

function instrument({
  bMarker,
  inViewSource,
  laterAttribute,
  moved,
  neverPicture,
  roomMarker,
  sequence,
}: {
  bMarker: string;
  inViewSource: string;
  laterAttribute: string;
  moved: "b" | "picture" | null;
  neverPicture: { readonly url: string; readonly afterMs: number; readonly afterFrames: number };
  roomMarker: string;
  sequence: Sequence;
}): void {
  const inView = new Function(`return (${inViewSource});`)() as (element: Element) => boolean;
  const state: ForcedState = {
    armed: false,
    atMark: null,
    columnWrites: [],
    entries: [],
    fired: false,
    inputs: [],
    lastRequest: performance.now(),
    marker: "",
    marks: [],
    moving: null,
    notes: [],
    places: null,
    staleTags: new WeakSet(),
    tagged: "",
    target: null,
  };
  window.__inboxForced = state;
  const note = (event: string, values: Record<string, unknown> = {}) => {
    state.notes.push({ at: performance.now(), event, ...values });
  };
  const delivered = (identifier: string | null) =>
    state.entries.some((entry) => entry.identifier === identifier);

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
  if (sequence === "visible-b-after-anchoring") {
    const column = "[data-inbox-pane-scroller]";
    const wrote = (how: string) => state.columnWrites.push({ at: performance.now(), how });
    const offset = Object.getOwnPropertyDescriptor(Element.prototype, "scrollTop");
    const setOffset = offset?.set;
    if (offset !== undefined && setOffset !== undefined) {
      Object.defineProperty(Element.prototype, "scrollTop", {
        ...offset,
        set(this: Element, value: number) {
          if (this.matches(column)) wrote("scrollTop");
          setOffset.call(this, value);
        },
      });
    }
    for (const name of ["scroll", "scrollBy", "scrollTo"] as const) {
      const call = Element.prototype[name];
      Element.prototype[name] = function (this: Element, ...args: unknown[]) {
        if (this.matches(column)) wrote(name);
        Reflect.apply(call, this, args);
      };
    }
    const intoView = Element.prototype.scrollIntoView;
    Element.prototype.scrollIntoView = function (this: Element, ...args: unknown[]) {
      if (this.closest(column) !== null) wrote("scrollIntoView");
      Reflect.apply(intoView, this, args);
    };
    const focus = HTMLElement.prototype.focus;
    HTMLElement.prototype.focus = function (this: HTMLElement, options?: FocusOptions) {
      if (options?.preventScroll !== true && this.closest(column) !== null) wrote("focus");
      focus.call(this, options);
    };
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
      renderTime: number;
      intersectionRect: DOMRectReadOnly;
    })[]) {
      state.entries.push({
        arrival,
        connected: entry.element === null ? null : entry.element.isConnected,
        identifier: entry.identifier,
        inView: entry.intersectionRect.width > 0 && entry.intersectionRect.height > 0,
        paintTime: typeof entry.paintTime === "number" ? entry.paintTime : null,
        renderTime: entry.renderTime,
        role: entry.element !== null && entry.element === state.moving ? moved : null,
      });
    }
  }).observe({ buffered: true, type: "element" });

  let api: Window["DD_RUM"];
  Object.defineProperty(window, "DD_RUM", {
    configurable: true,
    get: () => api,
    set: (value: NonNullable<Window["DD_RUM"]>) => {
      const addAction = value.addAction.bind(value);
      value.addAction = (name, context) => {
        if (name === "dispatch.inbox.open") {
          const copied: Record<string, unknown> = JSON.parse(JSON.stringify(context ?? {}));
          if (state.armed && state.atMark === null && state.places !== null) {
            state.atMark = state.places();
          }
          state.marks.push({
            at: performance.now(),
            context: copied,
            item: new URL(location.href).searchParams.get("item"),
          });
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

  const letTheColumnGo = (scroller: HTMLElement) => {
    const box = scroller.getBoundingClientRect();
    const x = scroller.clientLeft + scroller.clientWidth / 2;
    const y = scroller.clientTop + scroller.clientHeight / 2;
    for (const type of ["pointerdown", "pointerup"]) {
      scroller.dispatchEvent(
        new PointerEvent(type, { bubbles: true, clientX: box.left + x, clientY: box.top + y })
      );
    }
    const press = state.inputs.at(-1);
    note("column-pressed", {
      by: "driver",
      fromPressMs: press === undefined ? null : performance.now() - press.at,
      onScrollbar:
        x >= scroller.clientLeft + scroller.clientWidth ||
        y >= scroller.clientTop + scroller.clientHeight,
      trusted: false,
    });
  };
  const holdersOf = (body: HTMLElement) => {
    const paragraphs = [...body.querySelectorAll<HTMLElement>(`p${state.tagged}`)];
    const a = paragraphs.find((holder) => holder.textContent?.includes(state.marker) === true);
    const b =
      moved === "b"
        ? paragraphs.find((holder) => holder.textContent?.includes(bMarker) === true)
        : undefined;
    const picture = moved === "picture" ? body.querySelector("img") : null;
    if (a === undefined || (moved === "b" ? b === undefined : picture === null)) return undefined;
    return { a, b: b ?? null, picture };
  };
  const placesOf =
    (a: Element, picture: HTMLImageElement | null, scroller: HTMLElement) => (): Places => {
      const place = (element: Element | null): Place | null =>
        element === null || !element.isConnected
          ? null
          : {
              opacity: getComputedStyle(element).opacity,
              shown: inView(element),
              tagged: element.matches(state.tagged),
            };
      const drawn = place(picture);
      return {
        a: place(a),
        b: moved === "b" ? place(state.moving) : null,
        picture:
          picture === null || drawn === null
            ? null
            : { ...drawn, loaded: picture.complete && picture.naturalWidth > 0 },
        scrollTop: scroller.scrollTop,
      };
    };
  const forcePicture = (a: HTMLElement, picture: HTMLImageElement, scroller: HTMLElement) => {
    picture.style.cssText = "display:block;width:600px;height:1200px;max-height:none";
    scroller.scrollTop = 0;
    const places = placesOf(a, picture, scroller);
    state.moving = picture;
    state.places = places;
    note("picture-prepared", { places: places() });
    if (sequence !== "visible-image-scroll-back") return;
    const clip = () =>
      requestAnimationFrame(() =>
        setTimeout(() => {
          const before = scroller.scrollTop;
          scroller.style.paddingBottom = "200vh";
          scroller.scrollTop = scroller.scrollHeight;
          note("clipped", {
            delivered: state.entries.some((entry) => entry.role === "picture"),
            places: places(),
          });
          setTimeout(() => {
            scroller.style.paddingBottom = "";
            scroller.scrollTop = before;
            note("unclipped", {
              delivered: state.entries.some((entry) => entry.role === "picture"),
              places: places(),
            });
          }, 300);
        }, 0)
      );
    if (picture.complete) clip();
    else picture.addEventListener("load", clip, { once: true });
  };
  const plantUnloadedPicture = (
    holder: HTMLElement,
    identifier: string,
    scroller: HTMLElement | null
  ) => {
    const painted = performance.now();
    const plant = () => {
      if (!holder.isConnected || scroller === null) {
        note(scroller === null ? "no-scroller" : "no-target");
        return;
      }
      const picture = document.createElement("img");
      picture.alt = "";
      picture.style.cssText = "display:block;width:240px;height:160px";
      picture.setAttribute("elementtiming", `${identifier}-unloaded`);
      picture.src = neverPicture.url;
      holder.after(picture);
      const places = placesOf(holder, picture, scroller);
      state.places = places;
      const press = state.inputs.at(-1);
      note("picture-planted", {
        fromPressMs: press === undefined ? null : performance.now() - press.at,
        places: places(),
      });
    };
    const afterFrames = (left: number) => {
      if (left > 0) requestAnimationFrame(() => afterFrames(left - 1));
      else setTimeout(plant, Math.max(0, painted + neverPicture.afterMs - performance.now()));
    };
    afterFrames(neverPicture.afterFrames);
  };
  const forceLater = (body: HTMLElement, a: HTMLElement, b: HTMLElement, scroller: HTMLElement) => {
    const fade = sequence === "visible-b-after-fade";
    const untagged = sequence === "no-target-b-after-scroll";
    state.moving = b;
    const places = placesOf(a, null, scroller);
    state.places = places;
    scroller.style.overflowAnchor = "none";
    body.style.display = "flow-root";
    b.style.marginBottom = "1500px";
    if (sequence === "visible-b-after-resize") {
      a.style.visibility = "hidden";
      const below = () =>
        b.getBoundingClientRect().top -
        (scroller.getBoundingClientRect().top + scroller.clientTop + scroller.clientHeight);
      for (let pass = 0; pass < 2; pass += 1) {
        b.style.marginTop = `${Number.parseFloat(getComputedStyle(b).marginTop) + 100 - below()}px`;
      }
      addEventListener(
        "resize",
        () => note("b-shown", { height: scroller.clientHeight, places: places() }),
        { once: true }
      );
      note("b-prepared", { height: scroller.clientHeight, places: places() });
      return;
    }
    scroller.style.paddingBottom = "300vh";
    if (fade) {
      const style = document.createElement("style");
      style.textContent =
        "[data-forced-fade]{opacity:0}[data-forced-fade][data-forced-shown]{opacity:1;transition:opacity 150ms linear}";
      document.head.append(style);
      b.setAttribute("data-forced-fade", "");
      const faded = (event: Event) => {
        if (event.target !== b || !("propertyName" in event) || event.propertyName !== "opacity") {
          return;
        }
        document.removeEventListener("transitionend", faded, true);
        note("b-faded", { places: places() });
      };
      document.addEventListener("transitionend", faded, true);
    }
    if (untagged) b.removeAttribute("elementtiming");
    b.style.marginTop = fade ? "300px" : "1500px";
    scroller.scrollTop +=
      a.getBoundingClientRect().bottom - scroller.getBoundingClientRect().top + 100;
    note("b-prepared", { places: places() });
    if (untagged) {
      setTimeout(() => {
        const tags = body.querySelectorAll(state.tagged);
        for (const tag of tags) tag.remove();
        note("target-removed", {
          places: places(),
          removed: tags.length,
          tagged: body.querySelectorAll(state.tagged).length,
        });
      }, 120);
    }
    setTimeout(() => {
      const scrollBefore = scroller.scrollTop;
      if (fade) b.setAttribute("data-forced-shown", "");
      else {
        scroller.scrollTop +=
          b.getBoundingClientRect().top - scroller.getBoundingClientRect().top - 200;
      }
      note("b-shown", { places: places(), scrollBefore });
      if (!fade) return;
      const visible = () => {
        const { opacity } = getComputedStyle(b);
        if (opacity === "0") requestAnimationFrame(visible);
        else note("b-visible", { opacity });
      };
      requestAnimationFrame(visible);
    }, 250);
  };
  const forceAnchoring = (
    body: HTMLElement,
    a: HTMLElement,
    b: HTMLElement,
    scroller: HTMLElement
  ) => {
    state.moving = b;
    const places = placesOf(a, null, scroller);
    state.places = places;
    const turn = b.closest<HTMLElement>("[data-inbox-thread-turn]");
    if (turn === null) {
      note("no-turn");
      return;
    }
    let root: HTMLElement = turn;
    while (
      root.nextElementSibling === null &&
      root.parentElement !== null &&
      !root.parentElement.matches("[data-inbox-thread]")
    ) {
      root = root.parentElement;
    }
    root.style.overflowAnchor = "none";
    const box = scroller.getBoundingClientRect();
    const top = box.top + scroller.clientTop;
    const later = document.createElement("div");
    later.setAttribute(laterAttribute, "");
    later.style.cssText = `position:fixed;left:${box.left + scroller.clientLeft + 8}px;top:${top + 8}px;width:8px;height:8px;overflow-anchor:none;pointer-events:none`;
    body.append(later);
    const afterPaint = (step: () => void) => requestAnimationFrame(() => setTimeout(step, 0));
    afterPaint(() => {
      note("b-prepared", { places: places() });
      letTheColumnGo(scroller);
      afterPaint(() => {
        const inserted = document.createElement("div");
        inserted.style.height = "300px";
        const scrollBefore = scroller.scrollTop;
        const next = b.nextElementSibling;
        const down = () =>
          next === null ? Number.NaN : next.getBoundingClientRect().top + scroller.scrollTop;
        const from = down();
        b.after(inserted);
        note("inserted", {
          height: inserted.offsetHeight,
          overflowAnchor: getComputedStyle(scroller).overflowAnchor,
          pushed: down() - from,
          scrollBefore,
        });
        afterPaint(() => {
          note("anchored", { places: places() });
          const rooms = [...body.querySelectorAll("p")].filter(
            (paragraph) => paragraph.textContent?.includes(roomMarker) === true
          );
          const reach = b.getBoundingClientRect().height + 40;
          const kept = rooms.findIndex(
            (paragraph) => paragraph.getBoundingClientRect().top - top >= reach
          );
          const taken = kept === -1 ? rooms : rooms.slice(0, kept);
          const scrollBefore = scroller.scrollTop;
          const bTop = b.getBoundingClientRect().top - top;
          inserted.remove();
          for (const paragraph of taken) paragraph.remove();
          note("removed", { bTop, rooms: rooms.length, scrollBefore, taken: taken.length });
          afterPaint(() => {
            note("b-shown", { bTop: b.getBoundingClientRect().top - top, places: places() });
            later.remove();
            note("released");
          });
        });
      });
    });
  };
  const acts = sequence !== "none";
  new MutationObserver(() => {
    if (!state.armed || state.fired || state.target === null || !acts) return;
    const tagged = [...document.querySelectorAll(state.target)]
      .flatMap((result) => [
        ...result.querySelectorAll<HTMLElement>(`[data-inbox-open-body] ${state.tagged}`),
      ])
      .find(
        (holder) =>
          !state.staleTags.has(holder) &&
          holder.closest("[data-inbox-open-body]")?.textContent?.includes(state.marker) === true
      );
    const body = tagged?.closest<HTMLElement>("[data-inbox-open-body]");
    if (tagged === undefined || !body) return;
    const holders = moved === null ? null : holdersOf(body);
    if (holders === undefined) return;
    state.fired = true;
    const identifier = tagged.getAttribute("elementtiming") ?? "";
    note("built", {
      identifier,
      pending:
        body.closest("[data-markdown-pending]") !== null ||
        body.querySelector("[data-markdown-pending]") !== null,
    });
    const scroller = body.closest<HTMLElement>("[data-inbox-pane-scroller]");
    if (holders !== null) {
      if (scroller === null) {
        note("no-scroller");
        return;
      }
      if (sequence !== "visible-b-after-anchoring") letTheColumnGo(scroller);
      if (holders.picture !== null) forcePicture(holders.a, holders.picture, scroller);
      else if (holders.b === null) return;
      else if (sequence === "visible-b-after-anchoring") {
        forceAnchoring(body, holders.a, holders.b, scroller);
      } else forceLater(body, holders.a, holders.b, scroller);
      return;
    }
    if (sequence === "target-scrolled-out") {
      if (scroller === null) {
        note("no-scroller");
        return;
      }
      scroller.style.paddingBottom = "200vh";
      const top = scroller.getBoundingClientRect().top;
      const move = Math.max(0, Math.ceil(tagged.getBoundingClientRect().bottom - top) + 1);
      scroller.scrollTop += move;
      note("scrolled-out", {
        bodyShown: body.getBoundingClientRect().bottom > top,
        identifier,
        move,
        targetBottom: tagged.getBoundingClientRect().bottom - top,
      });
    } else if (sequence === "tagged-after-paint" || sequence === "unloaded-picture-after-paint") {
      queueMicrotask(() =>
        requestAnimationFrame(() => {
          tagged.removeAttribute("elementtiming");
          note("untagged", { delivered: delivered(identifier), identifier });
          setTimeout(() => {
            tagged.setAttribute("elementtiming", identifier);
            note("tagged", {
              connected: tagged.isConnected,
              delivered: delivered(identifier),
              identifier,
            });
            if (sequence === "unloaded-picture-after-paint") {
              plantUnloadedPicture(tagged, identifier, scroller);
            }
          }, 0);
        })
      );
    } else {
      requestAnimationFrame(() => {
        setTimeout(() => {
          if (!tagged.isConnected) {
            note("no-target");
            return;
          }
          if (sequence === "replace-after-paint") {
            const fresh = tagged.cloneNode(false) as HTMLElement;
            fresh.append(...tagged.childNodes);
            tagged.replaceWith(fresh);
            note("replaced", { delivered: delivered(identifier), identifier });
            return;
          }
          if (scroller === null) {
            note("no-scroller");
            return;
          }
          const before = scroller.scrollTop;
          scroller.style.paddingBottom = "200vh";
          scroller.scrollTop = scroller.scrollHeight;
          note("clipped", {
            before,
            delivered: delivered(identifier),
            identifier,
            scrollTop: scroller.scrollTop,
          });
          setTimeout(() => {
            scroller.style.paddingBottom = "";
            scroller.scrollTop = before;
            note("unclipped", { delivered: delivered(identifier), scrollTop: scroller.scrollTop });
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
  readonly threads: readonly { readonly id: string; readonly opening: string }[];
}

function rootBody(sequence: Sequence, opening: string): string {
  const moved = MOVED[sequence];
  if (moved === "picture") return [`![Loop picture](${PICTURE_URL})`, "", opening].join("\n");
  const a = `${opening} ${"Holder A keeps its words. ".repeat(6)}`;
  const b = `${B_MARKER} ${"Holder B keeps its words. ".repeat(6)}`;
  if (sequence === "visible-b-after-anchoring") {
    return [
      a,
      ...Array.from({ length: 12 }, (_, index) => `Gap paragraph ${index + 1} keeps A above B.`),
      b,
      ...Array.from(
        { length: 30 },
        (_, index) => `${ROOM_MARKER} ${index + 1} stands between B and the reply.`
      ),
    ].join("\n\n");
  }
  if (moved === "b") return [a, "", b].join("\n");
  return [
    opening,
    "",
    "A cached body keeps its completed Markdown, so a reopen draws it at once. ".repeat(8),
    "",
    "- The root keeps its words.",
    "- The reply keeps its own.",
    "",
    "The note closes with one sentence.",
  ].join("\n");
}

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

async function quiet(page: Page): Promise<void> {
  await page.waitForFunction(
    (quietMs: number) => performance.now() - window.__inboxForced.lastRequest > quietMs,
    QUIET_MS,
    { polling: 250, timeout: 60_000 }
  );
}

async function markOf(page: Page, from: number, item: string): Promise<SeenMark | null> {
  return page
    .waitForFunction(
      ({ from, item }) => {
        const { inputs, marks } = window.__inboxForced;
        const last = inputs.at(-1);
        if (last === undefined) return null;
        return (
          marks
            .slice(from)
            .find(
              (mark) =>
                mark.item === item && window.__markPressedSince(mark.at, mark.context, last.at)
            ) ?? null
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

function outcomeOf(mark: SeenMark | null): "native" | "estimate" | "overBound" | "noMark" {
  if (mark === null) return "noMark";
  if (typeof mark.context.over_bound_ms === "number") return "overBound";
  return mark.context.render_source === "element" ? "native" : "estimate";
}

function pathsOf(mark: SeenMark | null): string[] {
  const missed = mark?.context.missed_paint;
  if (typeof missed !== "object" || missed === null) return [];
  const record = missed as {
    ambiguous_scroll?: { limit?: unknown };
    incomplete?: unknown;
    checks?: Record<string, unknown>;
    lower_bound?: { hold?: unknown; kept_view?: unknown };
    reader_resize?: unknown;
    reader_scroll?: unknown;
  };
  return [
    `incomplete:${String(record.incomplete)}`,
    ...Object.keys(record.checks ?? {}).map((check) => `entry:${check}`),
    ...(record.lower_bound === undefined
      ? []
      : [
          `lower-bound:${String(record.lower_bound.hold)} ${record.lower_bound.kept_view === true ? "kept view" : "delayed mark"}`,
        ]),
    ...(record.reader_scroll === undefined ? [] : ["reader-scroll"]),
    ...(record.reader_resize === undefined ? [] : ["reader-resize"]),
    ...(record.ambiguous_scroll === undefined
      ? []
      : [`ambiguous-scroll:${String(record.ambiguous_scroll.limit)}`]),
  ];
}

function forcedProblems(
  sequence: Sequence,
  seen: {
    readonly atMark: Places | null;
    readonly columnWrites: readonly { readonly at: number }[];
    readonly entries: readonly SeenEntry[];
    readonly inputs: readonly { readonly at: number; readonly key: string | null }[];
    readonly notes: readonly Note[];
  },
  mark: SeenMark | null
): string[] {
  if (sequence === "unloaded-picture-after-paint") return unloadedPictureProblems(seen, mark);
  const moved = MOVED[sequence];
  if (moved === undefined) return [];
  const problems: string[] = [];
  const noted = (event: string) => seen.notes.find((note) => note.event === event);
  const placed = (event: string) => noted(event)?.places as Places | undefined;
  const { atMark } = seen;
  if (noted("column-pressed")?.onScrollbar !== false) {
    problems.push("did not note its press in the column, off the scrollbar");
  }
  if (moved === "picture") {
    const prepared = placed("picture-prepared");
    if (prepared?.picture?.shown !== true || prepared.a?.shown !== false) {
      problems.push("did not stand the picture in view with the root's words below the fold");
    }
    if (
      atMark?.picture?.shown !== true ||
      atMark.picture.loaded !== true ||
      atMark.a?.shown !== false
    ) {
      problems.push("had no loaded picture in view, or the root's words in view, at the mark");
    }
    if (!seen.entries.some((entry) => entry.role === "picture" && entry.inView)) {
      problems.push("got no paint of the picture made in view");
    }
    const clipped = noted("clipped");
    if (sequence === "visible-image-scroll-back") {
      if (
        clipped === undefined ||
        mark === null ||
        clipped.at >= mark.at ||
        placed("clipped")?.picture?.shown !== false ||
        placed("unclipped")?.picture?.shown !== true
      ) {
        problems.push("did not scroll the picture out of the pane and back while the open waited");
      }
      if (clipped?.delivered !== false) {
        problems.push("had the picture's paint delivered before it scrolled the picture out");
      }
      if (
        clipped === undefined ||
        !seen.entries.some(
          (entry) =>
            entry.role === "picture" &&
            entry.inView &&
            (entry.paintTime ?? entry.renderTime) < clipped.at
        )
      ) {
        problems.push(
          "got no paint of the picture made in view before it scrolled the picture out"
        );
      }
    }
    return problems;
  }
  const paths = pathsOf(mark);
  const prepared = placed("b-prepared");
  const shown = placed("b-shown");
  const paintsOfB = seen.entries.filter((entry) => entry.role === "b");
  const press = seen.inputs.find((input) => input.key === "j")?.at;
  const pressToMark = mark?.context.press_to_mark_ms;
  const missed = mark?.context.missed_paint as
    | { readonly [field: string]: { readonly at_ms?: unknown } | undefined }
    | undefined;
  const timed = (field: "reader_resize" | "reader_scroll", from: number | undefined) => {
    const at = missed?.[field]?.at_ms;
    return (
      typeof at === "number" &&
      typeof pressToMark === "number" &&
      press !== undefined &&
      from !== undefined &&
      at >= from - press - 1 &&
      at <= pressToMark
    );
  };
  if (prepared?.a?.shown !== false || prepared.b?.shown !== false) {
    problems.push("did not start with A and B out of view");
  }
  if (atMark?.b?.shown !== true || atMark.a?.shown === true) {
    problems.push("did not have B, and not A, in view at the mark");
  }
  if (sequence === "visible-b-after-scroll") {
    if (!timed("reader_scroll", noted("b-shown")?.at)) {
      problems.push("did not name the reader's scroll at the time it brought B in");
    }
  } else if (paths.includes("reader-scroll")) {
    problems.push("named a reader's scroll");
  }
  const preparedAt = noted("b-prepared")?.at;
  if (sequence === "visible-b-after-resize") {
    if (
      !timed("reader_resize", preparedAt === undefined ? undefined : preparedAt + RESIZE_AFTER_MS)
    ) {
      problems.push("did not name the reader's resize at its time");
    }
  } else if (paths.includes("reader-resize")) {
    problems.push("named a reader's resize");
  }
  if (
    (sequence === "visible-b-after-resize" || sequence === "visible-b-after-anchoring") &&
    paths.some((path) => path.startsWith("ambiguous-scroll:"))
  ) {
    problems.push("named a scroll of the column it could not tell from the browser's anchoring");
  }
  if (sequence === "visible-b-after-fade") {
    const faded = placed("b-faded");
    if (
      prepared?.b?.opacity !== "0" ||
      faded?.b?.shown !== true ||
      faded.b.opacity !== "1" ||
      faded.scrollTop !== prepared.scrollTop
    ) {
      problems.push("did not fade B in where it stood");
    }
    const began = noted("b-shown")?.at ?? Number.POSITIVE_INFINITY;
    const visible = noted("b-visible")?.at ?? Number.POSITIVE_INFINITY;
    if (paintsOfB.some((entry) => entry.renderTime <= began)) {
      problems.push("got a paint of B made before the fade began");
    }
    if (paintsOfB.some((entry) => entry.renderTime > began && entry.renderTime < visible)) {
      problems.push("got a paint of B made while the fade still held B at opacity 0");
    }
    const duration = mark?.context.duration_ms;
    const end = press === undefined || typeof duration !== "number" ? Number.NaN : press + duration;
    if (
      !paintsOfB.some(
        (entry) =>
          entry.inView && entry.renderTime >= visible && Math.abs(entry.renderTime - end) <= 1
      )
    ) {
      problems.push("did not end at a paint of B made in view once the fade had made B visible");
    }
    return problems;
  }
  if (sequence === "visible-b-after-resize") {
    if (
      shown?.b?.shown !== true ||
      shown.scrollTop !== prepared?.scrollTop ||
      !(Number(noted("b-shown")?.height) > Number(noted("b-prepared")?.height))
    ) {
      problems.push("did not bring B into view by a taller pane, with no scroll");
    }
  } else if (sequence === "visible-b-after-anchoring") {
    const pressed = noted("column-pressed");
    const inserted = noted("inserted");
    const removed = noted("removed");
    const shownAt = noted("b-shown")?.at;
    if (!(Number(prepared?.scrollTop) > 0)) {
      problems.push("did not stand the column below its top, by the page's opening scroll");
    }
    if (inserted?.overflowAnchor === "none") {
      problems.push("found the column's scroll anchoring off, so the browser made no scroll");
    }
    if (
      !(Number(inserted?.pushed) >= Number(inserted?.height)) ||
      !(
        Math.abs(
          Number(placed("anchored")?.scrollTop) -
            Number(inserted?.scrollBefore) -
            Number(inserted?.pushed)
        ) <= 1
      )
    ) {
      problems.push(
        "did not see anchoring scroll the column down by as far as the block put above the view pushed what follows it"
      );
    }
    const scrolledUp = Number(removed?.scrollBefore) - Number(shown?.scrollTop);
    if (
      shown?.b?.shown !== true ||
      !(scrolledUp > Number(inserted?.height)) ||
      !(Math.abs(scrolledUp - (Number(noted("b-shown")?.bTop) - Number(removed?.bTop))) <= 1)
    ) {
      problems.push("did not see anchoring scroll the column up by what left above the view, B in");
    }
    if (
      pressed === undefined ||
      shownAt === undefined ||
      seen.columnWrites.some((write) => write.at >= pressed.at && write.at <= shownAt)
    ) {
      problems.push("saw a script write the column's scroll between the press on it and B in view");
    }
    if (seen.inputs.some((input) => input.key !== "j")) {
      problems.push("got an input other than the driver's j");
    }
  } else if (shown?.b?.shown !== true || shown.scrollTop === noted("b-shown")?.scrollBefore) {
    problems.push("did not scroll B into view");
  }
  if (sequence === "no-target-b-after-scroll") {
    const removed = noted("target-removed");
    if (
      prepared?.b?.tagged !== false ||
      removed === undefined ||
      removed.removed === 0 ||
      removed.tagged !== 0
    ) {
      problems.push("did not leave the root with no tagged holder");
    }
    if (!paths.includes("incomplete:body_without_target")) {
      problems.push("did not stop at a body in view with no target");
    }
    return problems;
  }
  if (paintsOfB.length === 0 || paintsOfB.some((entry) => entry.inView)) {
    problems.push("got no paint of B, or one made in view");
  }
  if (
    !paths.includes("incomplete:target_unpainted") ||
    !(paths.includes("entry:not_visible") || paths.includes("entry:clipped_earlier"))
  ) {
    problems.push("did not name a paint made out of view");
  }
  return problems;
}

function unloadedPictureProblems(
  seen: { readonly atMark: Places | null; readonly notes: readonly Note[] },
  mark: SeenMark | null
): string[] {
  const problems: string[] = [];
  const planted = seen.notes.find((note) => note.event === "picture-planted");
  if (planted === undefined) return ["did not put the unloaded picture in"];
  if ((planted.places as Places | undefined)?.picture?.shown !== true) {
    problems.push("did not put the unloaded picture in view");
  }
  if (mark !== null && planted.at >= mark.at) {
    problems.push("put the unloaded picture in only after the mark");
  }
  if (seen.atMark?.picture?.shown !== true || seen.atMark.picture.loaded !== false) {
    problems.push("had no unloaded picture in view at the mark");
  }
  return problems;
}

async function resizeAfterB(page: Page, notes: number): Promise<void> {
  const placed = await page
    .waitForFunction(
      (from) => window.__inboxForced.notes.slice(from).some((note) => note.event === "b-prepared"),
      notes,
      { polling: 20, timeout: PRESS_LIMIT_MS }
    )
    .then(
      () => true,
      (error: unknown) => {
        if (error instanceof Error && error.name === "TimeoutError") return false;
        throw error;
      }
    );
  if (!placed) return;
  await page.waitForTimeout(RESIZE_AFTER_MS);
  await page.setViewportSize({
    height: LAYOUTS.intermediate.height + RESIZE_PX,
    width: LAYOUTS.intermediate.width,
  });
}

for (const sequence of Object.keys(SEQUENCES) as Sequence[]) {
  const expected = SEQUENCES[sequence];
  // SLOW(>=2s): each iteration loads a fresh context, opens three threads and, after an estimate, reads entries for three more seconds.
  test(`a cached keyboard reopen of an unanchored document comment thread under ${sequence}`, async ({
    browser,
  }, testInfo) => {
    test.skip(!enabled, "only a command that sets INBOX_OPEN_FORCED=on runs this");
    test.setTimeout(120_000 + iterations * (3 * (PRESS_LIMIT_MS + MARK_GRACE_MS) + 40_000));
    const seed = await seedInbox(sequence);
    const marks = await readerMarks();
    const records: Record<string, unknown>[] = [];
    const problems: string[] = [];
    const outcomes = { estimate: 0, native: 0, noMark: 0, overBound: 0 };
    const paths: Record<string, number> = {};
    try {
      for (let iteration = 1; iteration <= iterations; iteration += 1) {
        await restoreReaderMarks(marks);
        const context = await browser.newContext({ viewport: LAYOUTS.intermediate });
        try {
          if (MOVED[sequence] === "picture") {
            await context.route(PICTURE_URL, (route) =>
              route.fulfill({
                body: Buffer.from(ONE_PIXEL_PNG, "base64"),
                contentType: "image/png",
              })
            );
          }
          if (sequence === "unloaded-picture-after-paint") {
            await context.route(NEVER_PICTURE_URL, () => new Promise<void>(() => {}));
          }
          await signIn(context, "alice");
          await context.addInitScript({ content: MARK_PRESSED_SINCE_SCRIPT });
          await context.addInitScript(instrument, {
            bMarker: B_MARKER,
            inViewSource: inboxOpenInView.toString(),
            laterAttribute: INBOX_OPEN_LATER_ATTRIBUTE,
            moved: MOVED[sequence] ?? null,
            neverPicture: {
              afterFrames: PLANT_AFTER_FRAMES,
              afterMs: PLANT_AFTER_MS,
              url: NEVER_PICTURE_URL,
            },
            roomMarker: ROOM_MARKER,
            sequence,
          });
          const page = await context.newPage();
          if (sequence === "visible-b-after-anchoring") await holdReadMarks(page);
          await page.goto("/?assignee=everyone");
          await page.locator("[data-inbox-row]").first().waitFor({ timeout: 60_000 });
          await page.waitForFunction(() => window.DD_RUM !== undefined, undefined, {
            timeout: 30_000,
          });
          await quiet(page);
          const order = await page
            .locator("[data-inbox-row]")
            .evaluateAll((listed) => listed.map((row) => row.getAttribute("data-inbox-row") ?? ""));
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

          await page.locator(`[data-inbox-row="${rowA}"]`).locator("time").first().click();
          await page.locator(drawnA).waitFor({ timeout: 60_000 });
          const firstOpen = await markOf(page, 0, rowA);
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

          const [head, tail] = inboxOpenPrefix("\n", a.id).split("\n");
          const start = await page.evaluate(
            ({ marker, tagged, target }) => {
              const state = window.__inboxForced;
              state.target = target;
              state.tagged = tagged;
              state.marker = marker;
              state.staleTags = new WeakSet(document.querySelectorAll(tagged));
              state.fired = false;
              state.armed = true;
              return {
                at: performance.now(),
                columnWrites: state.columnWrites.length,
                entries: state.entries.length,
                inputs: state.inputs.length,
                marks: state.marks.length,
                notes: state.notes.length,
              };
            },
            {
              marker: a.opening,
              tagged: `[elementtiming^="${head}"][elementtiming*="${tail}"]`,
              target: drawnA,
            }
          );
          await page.keyboard.press("j");
          if (sequence === "visible-b-after-resize") await resizeAfterB(page, start.notes);
          const mark = await markOf(page, start.marks, rowA);
          const outcome = outcomeOf(mark);
          if (outcome === "estimate" || outcome === "overBound") {
            await page.waitForTimeout(AFTER_ESTIMATE_MS);
          }
          const seen = await page.evaluate((from) => {
            const state = window.__inboxForced;
            return {
              columnWrites: state.columnWrites.slice(from.columnWrites),
              entries: state.entries.slice(from.entries),
              fired: state.fired,
              inputs: state.inputs.slice(from.inputs),
              item: new URL(location.href).searchParams.get("item"),
              marks: state.marks.slice(from.marks),
              notes: state.notes.slice(from.notes),
              now: performance.now(),
              atMark: state.atMark,
            };
          }, start);
          const missedPaint = mark?.context.missed_paint;
          records.push({
            a: rowA,
            b: rowB,
            columnPress: seen.notes.find((note) => note.event === "column-pressed") ?? null,
            firstOpen,
            iteration,
            mark,
            missedPaint: missedPaint ?? null,
            openB,
            outcome,
            start,
            ...seen,
          });
          outcomes[outcome] += 1;
          for (const path of pathsOf(mark)) paths[path] = (paths[path] ?? 0) + 1;
          if (seen.item !== rowA) problems.push(`iteration ${iteration} landed on ${seen.item}`);
          if (seen.inputs.at(-1)?.key !== "j") {
            problems.push(`iteration ${iteration}'s last input was not j`);
          }
          if (sequence !== "none" && !seen.fired) {
            problems.push(`iteration ${iteration} did not apply ${sequence}`);
          }
          for (const problem of forcedProblems(sequence, seen, mark)) {
            problems.push(`iteration ${iteration} ${problem}`);
          }
          if (
            outcome === "estimate" &&
            mark?.context.element_timing === "supported" &&
            missedPaint === undefined
          ) {
            problems.push(`iteration ${iteration}'s estimate names no missed paint`);
          }
          if (outcome !== "estimate" && missedPaint !== undefined) {
            problems.push(`iteration ${iteration}'s ${outcome} mark names a missed paint`);
          }
          if (outcome !== expected) {
            problems.push(
              `iteration ${iteration} ended ${outcome}, where the end rule gives ${expected}`
            );
          }
        } finally {
          await context.close();
        }
      }
    } finally {
      const summary = { ...outcomes, paths, problems };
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
        `inbox-open-forced ${sequence}: native ${outcomes.native}, estimate ${outcomes.estimate}, over bound ${outcomes.overBound}, no mark ${outcomes.noMark}, paths ${JSON.stringify(paths)}`
      );
    }
    expect(
      problems,
      `${sequence}: harness sanity, the missed-paint records and the outcome the end rule gives`
    ).toEqual([]);
  });
}
