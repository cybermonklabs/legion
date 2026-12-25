/** The page half of `rewrite-feel.e2e.ts`. `recordFeel` runs in the page as an init script, so it
 *  names nothing outside its own body: Playwright sends the function's text, not its closure. */

type Json = Record<string, unknown>;

export interface FeelLog {
  readonly press: number | null;
  readonly timeOrigin: number;
  readonly flash: Json | null;
  readonly scroller: string | null;
  readonly frames: readonly Json[];
  readonly streams: readonly Json[];
  readonly shifts: readonly Json[];
  readonly longFrames: readonly Json[];
  readonly loafs: readonly Json[];
  readonly marks: readonly Json[];
  readonly paints: readonly Json[];
  readonly controls: readonly Json[];
  readonly layouts: readonly Json[];
}

export interface FeelRecorder {
  readonly start: (card: string) => Promise<void>;
  readonly mark: (label: string) => void;
  readonly read: () => FeelLog;
}

declare global {
  interface Window {
    __feel?: FeelRecorder;
  }
}

export function recordFeel(): void {
  if (window.__feel !== undefined) return;
  const round = (value: number) => Math.round(value * 10) / 10;
  const describe = (node: Node | null | undefined): string | null => {
    if (node == null) return null;
    if (node.nodeType === Node.TEXT_NODE) {
      return `#text ${JSON.stringify((node.textContent ?? "").slice(0, 32))}`;
    }
    if (!(node instanceof Element)) return node.nodeName;
    const named = [...node.attributes]
      .filter(
        (attribute) =>
          attribute.name === "id" ||
          attribute.name === "role" ||
          attribute.name === "aria-label" ||
          attribute.name.startsWith("data-")
      )
      .map((attribute) =>
        attribute.value === ""
          ? attribute.name
          : `${attribute.name}=${attribute.value.slice(0, 40)}`
      );
    return [node.tagName.toLowerCase(), ...named].join(" ");
  };
  const rectOf = (rect: DOMRectReadOnly | undefined) =>
    rect === undefined
      ? null
      : {
          height: round(rect.height),
          left: round(rect.left),
          top: round(rect.top),
          width: round(rect.width),
        };

  let press: number | null = null;
  let armed = false;
  let cardSelector: string | null = null;
  let flash: Json | null = null;
  let scroller: Element | null = null;
  let scrollerCard: Element | null = null;
  let last = "";
  let lastFrameAt = 0;
  const counts = { card: 0, doc: 0, question: 0, questionAdded: 0, questionRemoved: 0 };
  const frames: Json[] = [];
  const streams: Json[] = [];
  const shifts: Json[] = [];
  const longFrames: Json[] = [];
  const loafs: Json[] = [];
  const paints: Json[] = [];
  const controls: Json[] = [];
  // Element Timing reports when the browser presented an element's text, which the frame log,
  // read from the DOM, cannot show; each element that the card's region gains is tagged for it.
  // The document editor reads an attribute set inside its own text as an edit and draws that text
  // again, which would change what is measured, so its text is left untagged.
  const tagged = new Map<string, Json>();
  const tag = (element: Element, where: string) => {
    if (element.hasAttribute("elementtiming") || tagged.size > 20_000) return;
    const editor = element.closest(".ProseMirror");
    if (
      editor !== null &&
      element.closest(
        "[data-dispatch-ask-header], [data-dispatch-ask-footer], [data-dispatch-ask-question]"
      ) === null
    ) {
      return;
    }
    const own = [...element.childNodes].some(
      (child) => child.nodeType === Node.TEXT_NODE && (child.textContent ?? "").trim() !== ""
    );
    if (!own && element.tagName !== "IMG") return;
    const id = `rf${tagged.size}`;
    element.setAttribute("elementtiming", id);
    tagged.set(id, {
      tag: element.tagName.toLowerCase(),
      taggedAt: performance.now(),
      text: (element.textContent ?? "").slice(0, 48),
      where,
    });
  };

  window.addEventListener(
    "keydown",
    (event: KeyboardEvent) => {
      if (armed && press === null && event.key === "r" && !event.repeat) press = event.timeStamp;
    },
    true
  );

  const pageFetch = window.fetch.bind(window);
  window.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const startedAt = performance.now();
    const response = await pageFetch(input, init);
    const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
    const path = new URL(url, location.href).pathname;
    if (!path.endsWith("/rewrites/stream") || response.body === null) return response;
    const pieces: Json[] = [];
    const stream: Json = {
      headersAt: performance.now(),
      path,
      pieces,
      startedAt,
      status: response.status,
    };
    streams.push(stream);
    const text = new TextDecoder();
    const passed = response.body.pipeThrough(
      new TransformStream<Uint8Array, Uint8Array>({
        flush() {
          stream.endedAt = performance.now();
        },
        transform(chunk, controller) {
          const words = text.decode(chunk, { stream: true });
          pieces.push({
            bytes: chunk.byteLength,
            events: [...words.matchAll(/^event: ?(.*)$/gm)].map((found) => found[1]),
            t: performance.now(),
            text: words,
          });
          controller.enqueue(chunk);
        },
      })
    );
    Object.defineProperty(response, "body", { configurable: true, value: passed });
    return response;
  }) as typeof fetch;

  try {
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries() as (PerformanceEntry & {
        value: number;
        hadRecentInput: boolean;
        sources?: { node?: Node; previousRect?: DOMRectReadOnly; currentRect?: DOMRectReadOnly }[];
      })[]) {
        shifts.push({
          recentInput: entry.hadRecentInput,
          sources: (entry.sources ?? []).map((source) => ({
            current: rectOf(source.currentRect),
            node: describe(source.node),
            previous: rectOf(source.previousRect),
          })),
          t: entry.startTime,
          value: entry.value,
        });
      }
    }).observe({ buffered: true, type: "layout-shift" });
  } catch {}
  try {
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries() as (PerformanceEntry & {
        blockingDuration?: number;
        renderStart?: number;
        styleAndLayoutStart?: number;
        scripts?: {
          duration: number;
          invoker?: string;
          sourceURL?: string;
          sourceFunctionName?: string;
        }[];
      })[]) {
        loafs.push({
          blocking: entry.blockingDuration,
          d: entry.duration,
          renderStart: entry.renderStart,
          scripts: (entry.scripts ?? []).slice(0, 4).map((script) => ({
            d: script.duration,
            fn: script.sourceFunctionName,
            invoker: script.invoker,
            source: script.sourceURL?.split("/").pop(),
          })),
          styleAndLayoutStart: entry.styleAndLayoutStart,
          t: entry.startTime,
        });
      }
    }).observe({ buffered: true, type: "long-animation-frame" });
  } catch {}
  try {
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries() as (PerformanceEntry & {
        identifier: string;
        loadTime: number;
        renderTime: number;
      })[]) {
        paints.push({
          id: entry.identifier,
          load: entry.loadTime,
          render: entry.renderTime,
          t: entry.renderTime || entry.startTime,
          ...(tagged.get(entry.identifier) ?? {}),
        });
      }
    }).observe({ buffered: true, type: "element" });
  } catch {}

  const mainCard = (selector: string) =>
    document.querySelector(`[data-proof-block-type="ask"] ${selector}`) ??
    document.querySelector(selector);

  // A decision block draws a draft, and the original that `w` shows, in its question slot just
  // above the block's own text, which it then hides; elsewhere the card draws them in its question.
  const parts = (card: Element) => {
    const frame = card.closest('[data-proof-block-type="ask"]');
    const question = card.querySelector("[data-ask-question]");
    const slot =
      frame?.querySelector(":scope > [data-dispatch-ask-question] [data-ask-question]") ?? null;
    const doc = frame?.querySelector("[data-proof-block-content]") ?? null;
    return { doc, frame, question, slot };
  };

  new MutationObserver((records) => {
    if (cardSelector === null) return;
    const card = mainCard(cardSelector);
    if (card === null) return;
    const { doc, frame, question, slot } = parts(card);
    const region = frame ?? card;
    const asked = (node: Node) => question?.contains(node) || slot?.contains(node);
    for (const record of records) {
      if (record.type !== "childList" || !region.contains(record.target)) continue;
      counts.card += 1;
      if (asked(record.target)) {
        counts.question += 1;
        counts.questionAdded += record.addedNodes.length;
        counts.questionRemoved += record.removedNodes.length;
      }
      if (doc?.contains(record.target)) counts.doc += 1;
      for (const added of record.addedNodes) {
        if (!(added instanceof Element)) continue;
        const where = asked(added) ? "question" : doc?.contains(added) ? "doc" : "card";
        tag(added, where);
        for (const inner of added.querySelectorAll("*")) tag(inner, where);
      }
    }
  }).observe(document, { childList: true, subtree: true });

  const scrollerOf = (card: Element): Element | null => {
    if (scrollerCard === card) return scroller;
    scrollerCard = card;
    scroller = document.scrollingElement;
    for (let at = card.parentElement; at !== null; at = at.parentElement) {
      if (/(auto|scroll|overlay)/.test(getComputedStyle(at).overflowY)) {
        scroller = at;
        break;
      }
    }
    return scroller;
  };

  const markdownOf = (element: Element) => ({
    fallback: element.querySelector("[data-markdown-fallback]") !== null,
    pending: element.querySelector("[data-markdown-pending]") !== null,
    source:
      element.querySelector("[data-markdown-source]")?.getAttribute("data-markdown-source") ?? null,
  });

  const measured = (element: Element) => {
    const rect = element.getBoundingClientRect();
    const text = (element as HTMLElement).innerText;
    return { height: round(rect.height), len: text.length, text, top: round(rect.top) };
  };

  const readCard = (card: Element): Json => {
    const { doc, frame, question, slot } = parts(card);
    const hidden = frame?.hasAttribute("data-ask-original") ?? false;
    const visible = hidden ? (slot !== null ? "slot" : "card") : doc !== null ? "doc" : "card";
    const shown = visible === "slot" ? slot : visible === "doc" ? doc : question;
    const options =
      [...card.querySelectorAll("fieldset")].find(
        (set) => set.querySelector("[data-ask-option]") !== null
      ) ?? null;
    const answer = card.querySelector("[data-ask-answer]");
    const badge = (frame ?? card).querySelector("[data-ask-rewrite]");
    const active = document.activeElement;
    const selection = getSelection();
    const unfurls = [
      ...(frame ?? card).querySelectorAll<HTMLElement>('section[aria-label="References"]'),
    ];
    const box = card.getBoundingClientRect();
    const own = scrollerOf(card);
    return {
      active:
        active === null
          ? null
          : {
              label: active.getAttribute("aria-label"),
              role: active.getAttribute("role"),
              tag: active.tagName.toLowerCase(),
            },
      answer: answer === null ? null : round(answer.getBoundingClientRect().top),
      badge: badge?.textContent ?? null,
      copies: cardSelector === null ? 0 : document.querySelectorAll(cardSelector).length,
      bottom: round(box.bottom),
      doc:
        doc === null ? null : { ...measured(doc), shown: (doc as HTMLElement).checkVisibility() },
      options: options === null ? null : measured(options),
      original: frame === null ? null : frame.hasAttribute("data-ask-original"),
      question:
        question === null ? null : { ...measured(question), markdown: markdownOf(question) },
      slot:
        slot === null
          ? null
          : {
              ...measured(slot),
              markdown: markdownOf(slot),
              shown: (slot as HTMLElement).checkVisibility(),
            },
      scrollTop: own === null ? null : round(own.scrollTop),
      scrollY: round(scrollY),
      selection:
        selection === null || selection.rangeCount === 0
          ? null
          : {
              anchor: describe(selection.anchorNode),
              anchorOffset: selection.anchorOffset,
              collapsed: selection.isCollapsed,
              focus: describe(selection.focusNode),
              focusOffset: selection.focusOffset,
              inQuestion:
                shown !== null &&
                selection.anchorNode !== null &&
                shown.contains(selection.anchorNode),
            },
      top: round(box.top),
      unfurls: { count: unfurls.length, texts: unfurls.map((unfurl) => unfurl.innerText) },
      visible,
    };
  };

  // At a frame where the question moves between its places, the height of each block of each
  // place shows which block the two draw differently.
  const blocksOf = (root: Element | null | undefined) =>
    root == null
      ? null
      : [...root.children].map((child) => {
          const style = getComputedStyle(child);
          const rect = child.getBoundingClientRect();
          return {
            h: round(rect.height),
            mb: style.marginBottom,
            mt: style.marginTop,
            tag: child.tagName.toLowerCase(),
            text: (child.textContent ?? "").slice(0, 32),
            top: round(rect.top),
          };
        });
  const layouts: Json[] = [];
  let lastPlaces: Json | null = null;
  let lastVisible: unknown;

  const tick = (now: number) => {
    const card = cardSelector === null ? null : mainCard(cardSelector);
    const values: Json = card === null ? { card: null } : readCard(card);
    if (card !== null) {
      const { doc, question, slot } = parts(card);
      const places = {
        doc: blocksOf(doc),
        draft: blocksOf((slot ?? question)?.querySelector(".dispatch-markdown")),
      };
      if (lastVisible !== undefined && values.visible !== lastVisible) {
        layouts.push({
          at: places,
          before: lastPlaces,
          from: lastVisible,
          t: now,
          to: values.visible,
        });
      }
      lastVisible = values.visible;
      lastPlaces = places;
    }
    const signature = JSON.stringify(values);
    const mutated = counts.card + counts.question + counts.doc > 0;
    if (signature !== last || mutated) {
      frames.push({ mutations: { ...counts }, t: now, ...values });
      last = signature;
      counts.card = 0;
      counts.doc = 0;
      counts.question = 0;
      counts.questionAdded = 0;
      counts.questionRemoved = 0;
    }
    if (lastFrameAt > 0 && now - lastFrameAt > 50) {
      longFrames.push({ dt: round(now - lastFrameAt), t: lastFrameAt });
    }
    lastFrameAt = now;
    requestAnimationFrame(tick);
  };

  const square = (label: string, background: string, top: number) => {
    const element = document.createElement("div");
    element.textContent = label;
    element.setAttribute("elementtiming", `rf-${label}`);
    tagged.set(`rf-${label}`, {
      tag: "div",
      taggedAt: performance.now(),
      text: label,
      where: label,
    });
    element.style.cssText = `position:fixed;left:0;top:${top}px;width:64px;height:32px;background:${background};color:${background};font:12px sans-serif;z-index:2147483647;pointer-events:none`;
    document.body.append(element);
    return element;
  };

  window.__feel = {
    mark: (label: string) => {
      const element = square(label, "#00ffff", 40);
      controls.push({ at: performance.now(), label });
      setTimeout(() => element.remove(), 600);
    },
    read: () => ({
      controls,
      flash,
      frames,
      layouts,
      loafs,
      longFrames,
      marks: performance.getEntriesByType("mark").map((mark) => ({
        detail: (mark as PerformanceMark).detail ?? null,
        name: mark.name,
        t: mark.startTime,
      })),
      paints,
      press,
      scroller: describe(scroller),
      shifts,
      streams,
      timeOrigin: performance.timeOrigin,
    }),
    start: (card: string) => {
      cardSelector = card;
      const { promise, resolve } = Promise.withResolvers<void>();
      // The square gives the video one frame whose page time is known, which maps each logged
      // frame to its place in the video.
      const flashSquare = square("flash", "#ff00ff", 0);
      requestAnimationFrame((on) => {
        flash = { on };
        setTimeout(() => {
          flashSquare.remove();
          requestAnimationFrame((off) => {
            if (flash !== null) flash.off = off;
            armed = true;
            requestAnimationFrame(tick);
            resolve();
          });
        }, 600);
      });
      return promise;
    },
  };
}
