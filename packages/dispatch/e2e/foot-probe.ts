import { expect, type Page } from "@playwright/test";

import {
  CLEARANCE_PROPERTY,
  DOCUMENT_SCROLL_ATTRIBUTE,
  LAYER_INSET,
  MARK_ATTRIBUTE,
} from "../web/src/hooks/useFootInset";

export interface FootNames {
  readonly mark: string;
  readonly clearance: string;
  readonly documentScroll: string;
  readonly layerInset: string;
}

export const FOOT_NAMES: FootNames = {
  clearance: CLEARANCE_PROPERTY,
  documentScroll: DOCUMENT_SCROLL_ATTRIBUTE,
  layerInset: LAYER_INSET,
  mark: MARK_ATTRIBUTE,
};

interface Edges {
  readonly top: number;
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
}

export interface FootScroller {
  readonly name: string;
  readonly testid: string | null;
  readonly gap: number;
  readonly box: readonly [number, number];
  readonly mark: string;
  readonly last: {
    readonly text: string;
    readonly y: readonly [number, number];
    readonly cell: boolean;
  } | null;
  readonly covers: readonly string[];
}

export interface FootEndProblems {
  readonly covers: string[];
  readonly short: string[];
  readonly navigation: string[];
  readonly unsettled: string[];
}

export interface FootEnds {
  readonly floats: string[];
  readonly navigationTop: number | null;
  readonly scrollers: FootScroller[];
  readonly problems: FootEndProblems;
}

export interface FootElements {
  readonly floats: Record<string, [number, number]>;
  readonly feet: Record<string, [number, number]>;
  readonly problems: string[];
}

export interface KeptRoom {
  readonly kept: string[];
  readonly problems: string[];
}

export interface SidewaysReading {
  readonly overflow: string;
  readonly height: number;
  readonly after: number;
  readonly under: boolean;
  readonly settled: boolean;
}

declare global {
  interface Window {
    __footRoomHeld?: { readonly held: Map<Element, number> };
  }
}

export async function readFootEnds(names: FootNames): Promise<FootEnds> {
  const floatSelectors = [
    '[aria-label="Pending changes"]',
    '[aria-label="A new version is available"]',
  ];
  const meets = (a: Edges, b: Edges) =>
    Math.min(a.right, b.right) - Math.max(a.left, b.left) > 1 &&
    Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > 1;
  const frames = async (count: number) => {
    const { promise, resolve } = Promise.withResolvers<void>();
    let seen = 0;
    const tick = () => (++seen >= count ? resolve() : requestAnimationFrame(tick));
    requestAnimationFrame(tick);
    await promise;
  };
  const contentFoot = (parent: Element, lowest: number): number | undefined => {
    let foot = lowest;
    for (const node of parent.childNodes) {
      if (node instanceof Text) {
        if (node.data.trim() !== "") return undefined;
      } else if (node instanceof Element) {
        const { display, marginBottom } = getComputedStyle(node);
        if (display === "contents") {
          const inner = contentFoot(node, foot);
          if (inner === undefined) return undefined;
          foot = inner;
        } else if (display.startsWith("inline") || display.startsWith("ruby")) {
          return undefined;
        } else if (display !== "none") {
          const { bottom } = node.getBoundingClientRect();
          foot = Math.max(foot, bottom + (Number.parseFloat(marginBottom) || 0));
        }
      }
    }
    return foot;
  };
  const scrollsOnBlockAxis = (element: Element): element is HTMLElement => {
    if (!(element instanceof HTMLElement) || element.clientHeight === 0) return false;
    const computed = getComputedStyle(element);
    if (computed.overflowY !== "auto" && computed.overflowY !== "scroll") return false;
    const { height, top } = element.getBoundingClientRect();
    if (height === 0) return false;
    // In the page, where this function runs: the DOM's own read of the mark at the instant of
    // this reading, which only says which room to leave out and waits for nothing.
    const way = element.getAttribute(names.mark);
    const room =
      way === "after" ? Number.parseFloat(element.style.getPropertyValue(names.clearance)) || 0 : 0;
    if (element.scrollHeight - room > element.clientHeight + 1) return true;
    const origin = top + element.clientTop - element.scrollTop;
    const foot = contentFoot(element, origin + (Number.parseFloat(computed.paddingTop) || 0));
    if (foot === undefined) return false;
    const own = Number.parseFloat(computed.paddingBottom) || 0;
    return element.clientHeight > foot - origin + own + 1;
  };
  const shownFloats = (): Element[] =>
    floatSelectors
      .map((selector) => document.querySelector(selector))
      .filter(
        (element): element is Element =>
          element !== null && element.getBoundingClientRect().height > 0
      );
  const scrollersOutside = (floatEls: readonly Element[]): HTMLElement[] =>
    [...document.querySelectorAll("*")].filter(
      (element): element is HTMLElement =>
        !floatEls.some((float) => float.contains(element)) && scrollsOnBlockAxis(element)
    );
  const scrollers = [document.documentElement, ...scrollersOutside(shownFloats())];
  let heights = "";
  for (let pass = 0; pass < 6; pass++) {
    for (const element of scrollers) element.scrollTop = element.scrollHeight;
    await frames(3);
    const now = scrollers.map((element) => element.scrollHeight).join(",");
    const atEnd = scrollers.every(
      (element) => element.scrollHeight - element.scrollTop - element.clientHeight <= 1
    );
    if (atEnd && now === heights) break;
    heights = now;
  }
  const holdsABox = (element: Element): boolean =>
    [...element.children].some((child) =>
      getComputedStyle(child).display === "contents"
        ? holdsABox(child)
        : child.getBoundingClientRect().height > 0
    );
  const read = (): FootEnds => {
    const floatEls = shownFloats();
    const floats = floatEls.map((element) => ({
      name: element.getAttribute("aria-label"),
      rect: element.getBoundingClientRect(),
    }));
    const inner = scrollersOutside(floatEls);
    const html = document.documentElement;
    const documentScrolls =
      html.scrollHeight > html.clientHeight + 1 ||
      document.querySelector(`[${names.documentScroll}]`) !== null;
    const placed = new Map<Element, boolean>();
    const heldInPlace = (element: Element | null, stop: Element): boolean => {
      if (element === null || element === stop) return false;
      const known = placed.get(element);
      if (known !== undefined) return known;
      const { bottom, position, top } = getComputedStyle(element);
      const held =
        position === "fixed" ||
        (position === "sticky" && (top !== "auto" || bottom !== "auto")) ||
        heldInPlace(element.parentElement, stop);
      placed.set(element, held);
      return held;
    };
    const open: Edges = { top: -Infinity, bottom: Infinity, left: -Infinity, right: Infinity };
    const cut = (a: Edges, b: Edges): Edges => ({
      top: Math.max(a.top, b.top),
      bottom: Math.min(a.bottom, b.bottom),
      left: Math.max(a.left, b.left),
      right: Math.min(a.right, b.right),
    });
    const rootStyle = getComputedStyle(document.documentElement);
    const screenClips = new Set<Element>([document.documentElement]);
    if (rootStyle.overflowX === "visible" && rootStyle.overflowY === "visible") {
      screenClips.add(document.body);
    }
    const holdsFixed = (style: CSSStyleDeclaration) =>
      [
        style.transform,
        style.translate,
        style.rotate,
        style.scale,
        style.perspective,
        style.filter,
        style.backdropFilter,
      ].some((value) => value !== "none") ||
      /layout|paint|strict|content/.test(style.contain) ||
      /size/.test(style.containerType) ||
      /transform|translate|rotate|scale|perspective|filter/.test(style.willChange);
    const rooms = new Map<Element, Edges>();
    const roomIn = (box: Element, stop: Element | null): Edges => {
      const known = rooms.get(box);
      if (known !== undefined) return known;
      const style = getComputedStyle(box);
      let room = clipOf(box, stop);
      if (
        box instanceof HTMLElement &&
        !screenClips.has(box) &&
        !/^(inline|contents)$|^table-(row|column|header|footer)/.test(style.display)
      ) {
        const { left, top } = box.getBoundingClientRect();
        const x = left + box.clientLeft;
        const y = top + box.clientTop;
        const clipsX = style.overflowX !== "visible";
        const clipsY = style.overflowY !== "visible";
        room = cut(room, {
          top: clipsY ? y : -Infinity,
          bottom: clipsY ? y + box.clientHeight : Infinity,
          left: clipsX ? x : -Infinity,
          right: clipsX ? x + box.clientWidth : Infinity,
        });
      }
      rooms.set(box, room);
      return room;
    };
    const clipOf = (element: Element, stop: Element | null): Edges => {
      const { position } = getComputedStyle(element);
      let holder = element.parentElement;
      if (position === "absolute" || position === "fixed") {
        while (holder !== null && holder !== stop) {
          const style = getComputedStyle(holder);
          if (holdsFixed(style) || (position === "absolute" && style.position !== "static")) break;
          holder = holder.parentElement;
        }
      }
      return holder === null || holder === stop ? open : roomIn(holder, stop);
    };
    const leftOut = new Set<Element>([...floatEls, ...inner]);
    const answers = [...(documentScrolls ? [html] : []), ...inner].map((scroller): FootScroller => {
      const isDocument = scroller === document.documentElement;
      const box = isDocument
        ? { top: 0, bottom: innerHeight, left: 0, right: innerWidth }
        : scroller.getBoundingClientRect();
      const inside = cut(box, { top: 0, bottom: innerHeight, left: 0, right: innerWidth });
      const root = isDocument
        ? (document.getElementById("main-content") ?? document.body)
        : scroller;
      const stop = isDocument ? document.body : scroller;
      let last: {
        readonly rect: DOMRect;
        readonly text: string;
        readonly cell: boolean;
      } | null = null;
      const covers: string[] = [];
      const walk = document.createTreeWalker(root, NodeFilter.SHOW_ELEMENT, {
        acceptNode: (node) =>
          node !== scroller && leftOut.has(node as Element)
            ? NodeFilter.FILTER_REJECT
            : NodeFilter.FILTER_ACCEPT,
      });
      for (let node = walk.nextNode(); node !== null; node = walk.nextNode()) {
        const leaf = node as Element;
        const rect = leaf.getBoundingClientRect();
        if (rect.height === 0 || rect.width === 0) continue;
        const seen = cut(rect, inside);
        if (seen.bottom <= seen.top || seen.right <= seen.left) continue;
        if (holdsABox(leaf)) continue;
        if (heldInPlace(leaf, stop)) continue;
        const part = cut(seen, clipOf(leaf, isDocument ? null : scroller));
        if (part.bottom <= part.top || part.right <= part.left) continue;
        const text = (leaf.textContent || leaf.getAttribute("aria-label") || leaf.tagName)
          .trim()
          .slice(0, 40);
        if (last === null || rect.bottom > last.rect.bottom) {
          last = { cell: leaf.closest("tr > td, tr > th") !== null, rect, text };
        }
        for (const float of floats) {
          if (!meets(part, float.rect)) continue;
          covers.push(
            `"${text}" at y ${Math.round(part.top)}-${Math.round(part.bottom)} ` +
              `x ${Math.round(part.left)}-${Math.round(part.right)} meets ${float.name} at ` +
              `y ${Math.round(float.rect.top)}-${Math.round(float.rect.bottom)}`
          );
        }
      }
      const mark = isDocument
        ? [...document.querySelectorAll<HTMLElement>(`[${names.documentScroll}]`)]
            .filter((element) => element.hasAttribute(names.mark))
            .map((element) => `${element.tagName}:${element.style.paddingBottom}`)
            .join(",")
        : scroller.hasAttribute(names.mark)
          ? `${scroller.getAttribute(names.mark)}:${
              scroller.style.getPropertyValue(names.clearance) || scroller.style.paddingBottom
            }`
          : "";
      // In the page, where this function runs: the DOM's own read of the scroller's label at the
      // instant of this reading, which only names the scroller in a problem and waits for nothing.
      const label = scroller.getAttribute("aria-label");
      const testid = isDocument ? null : (scroller.dataset.testid ?? null);
      const name = isDocument
        ? "the document"
        : `${scroller.tagName}${scroller.id ? `#${scroller.id}` : ""}${label ? `[${label}]` : ""}${
            testid ? `(${testid})` : ""
          }`;
      return {
        name,
        testid,
        gap: Math.round(scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight),
        box: [Math.round(box.top), Math.round(box.bottom)],
        mark,
        last:
          last === null
            ? null
            : {
                text: last.text,
                y: [Math.round(last.rect.top), Math.round(last.rect.bottom)],
                cell: last.cell,
              },
        covers,
      };
    });
    const navigation = document.querySelector('aside[aria-label="Navigation"]');
    const column =
      navigation === null
        ? null
        : ([...navigation.children].find(
            (child) => getComputedStyle(child).position === "sticky"
          ) ?? navigation);
    const navRect = column?.getBoundingClientRect();
    const navigationTop = navRect && navRect.height > 0 ? Math.round(navRect.top) : null;
    const problems: FootEndProblems = {
      covers: answers
        .filter((answer) => answer.covers.length > 0)
        .map(
          (answer) =>
            `${answer.name}'s own content meets a float at its end: ${answer.covers
              .slice(0, 3)
              .join(
                "; "
              )}${answer.covers.length > 3 ? `; and ${answer.covers.length - 3} more` : ""}`
        ),
      short: answers
        .filter((answer) => answer.gap > 1)
        .map((answer) => `${answer.name} did not reach its end (${answer.gap}px left)`),
      navigation:
        navigationTop !== null && navigationTop < 0
          ? [`the Navigation's top is at y ${navigationTop} at the end of the scroll`]
          : [],
      unsettled: [],
    };
    return {
      floats: floats.map(
        (float) =>
          `${float.name} y ${Math.round(float.rect.top)}-${Math.round(float.rect.bottom)} x ${Math.round(float.rect.left)}-${Math.round(float.rect.right)}`
      ),
      navigationTop,
      scrollers: answers,
      problems,
    };
  };
  const pieces = (reading: FootEnds) => [
    `floats ${reading.floats.join(", ") || "none"}`,
    `the Navigation's top ${reading.navigationTop ?? "not shown"}`,
    ...reading.scrollers.map(
      (scroller) =>
        `${scroller.name} ${scroller.gap}px from its end, box y ${scroller.box.join("-")}, ` +
        `mark ${scroller.mark || "none"}, last content y ${scroller.last?.y.join("-") ?? "none"}, ` +
        `${scroller.covers.length} covers`
    ),
    ...Object.values(reading.problems).flat(),
  ];
  const first = read();
  await frames(2);
  const second = read();
  const before = pieces(first);
  const after = pieces(second);
  const went = before.filter((piece) => !after.includes(piece));
  const came = after.filter((piece) => !before.includes(piece));
  if (went.length === 0 && came.length === 0) return second;
  return {
    ...second,
    problems: {
      ...second.problems,
      unsettled: [
        `the foot was not settled: of two readings two animation frames apart, the first read ` +
          `${went.slice(0, 3).join("; ") || "nothing more"} and the second ` +
          `${came.slice(0, 3).join("; ") || "nothing more"}`,
      ],
    },
  };
}

export async function readFootElements(): Promise<FootElements> {
  const meets = (a: Edges, b: Edges) =>
    Math.min(a.right, b.right) - Math.max(a.left, b.left) > 1 &&
    Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > 1;
  const shown = (element: Element | null): element is Element =>
    element !== null && element.getBoundingClientRect().height > 0;
  const read = (): FootElements => {
    const floats = Object.entries({
      "Pending changes": '[aria-label="Pending changes"]',
      "the update banner": '[aria-label="A new version is available"]',
    })
      .map(([name, selector]) => [name, document.querySelector(selector)] as const)
      .filter((entry): entry is readonly [string, Element] => shown(entry[1]));
    const feet = Object.entries({
      "the selection bar": '[data-control="selection-bar"]',
      "the broadcast composer": 'section[aria-label="Broadcast"]',
      "the broadcast foot":
        'div.sticky.bottom-0:has(> section[aria-label="Broadcast"], > section[aria-label="Sends"])',
      "the comment composer": 'form[aria-label="Comment composer"]',
      "the margin's sheet": 'aside[aria-label="Review panel"]',
      "the live view's composer": '[data-testid="agent-composer"]',
      "the live view's rows": '[data-testid="agent-composer-footer"]',
      "Jump to latest": '[data-testid="jump-to-latest"]',
    })
      .map(([name, selector]) => [name, document.querySelector(selector)] as const)
      .filter((entry): entry is readonly [string, Element] => shown(entry[1]));
    const problems: string[] = [];
    for (const [name, element] of floats) {
      const rect = element.getBoundingClientRect();
      if (rect.top < 0 || rect.bottom > innerHeight) problems.push(`${name} is off the screen`);
      for (const [foot, footElement] of feet) {
        if (meets(rect, footElement.getBoundingClientRect())) {
          problems.push(`${name} meets ${foot}`);
        }
      }
    }
    if (
      floats.length === 2 &&
      meets(floats[0][1].getBoundingClientRect(), floats[1][1].getBoundingClientRect())
    ) {
      problems.push("Pending changes meets the update banner");
    }
    const open: Edges = { top: -Infinity, bottom: Infinity, left: -Infinity, right: Infinity };
    const cut = (a: Edges, b: Edges): Edges => ({
      top: Math.max(a.top, b.top),
      bottom: Math.min(a.bottom, b.bottom),
      left: Math.max(a.left, b.left),
      right: Math.min(a.right, b.right),
    });
    const rootStyle = getComputedStyle(document.documentElement);
    const screenClips = new Set<Element>([document.documentElement]);
    if (rootStyle.overflowX === "visible" && rootStyle.overflowY === "visible") {
      screenClips.add(document.body);
    }
    const holdsFixed = (style: CSSStyleDeclaration) =>
      [
        style.transform,
        style.translate,
        style.rotate,
        style.scale,
        style.perspective,
        style.filter,
        style.backdropFilter,
      ].some((value) => value !== "none") ||
      /layout|paint|strict|content/.test(style.contain) ||
      /size/.test(style.containerType) ||
      /transform|translate|rotate|scale|perspective|filter/.test(style.willChange);
    const rooms = new Map<Element, Edges>();
    const roomIn = (box: Element): Edges => {
      const known = rooms.get(box);
      if (known !== undefined) return known;
      const style = getComputedStyle(box);
      let room = clipOf(box);
      if (
        box instanceof HTMLElement &&
        !screenClips.has(box) &&
        !/^(inline|contents)$|^table-(row|column|header|footer)/.test(style.display)
      ) {
        const { left, top } = box.getBoundingClientRect();
        const x = left + box.clientLeft;
        const y = top + box.clientTop;
        const clipsX = style.overflowX !== "visible";
        const clipsY = style.overflowY !== "visible";
        room = cut(room, {
          top: clipsY ? y : -Infinity,
          bottom: clipsY ? y + box.clientHeight : Infinity,
          left: clipsX ? x : -Infinity,
          right: clipsX ? x + box.clientWidth : Infinity,
        });
      }
      rooms.set(box, room);
      return room;
    };
    const clipOf = (element: Element): Edges => {
      const { position } = getComputedStyle(element);
      let holder = element.parentElement;
      if (position === "absolute" || position === "fixed") {
        while (holder !== null) {
          const style = getComputedStyle(holder);
          if (holdsFixed(style) || (position === "absolute" && style.position !== "static")) break;
          holder = holder.parentElement;
        }
      }
      return holder === null ? open : roomIn(holder);
    };
    for (const [name, root] of [...floats, ...feet]) {
      for (const control of root.querySelectorAll(
        "button, select, textarea, input:not([type=hidden]), a[href]"
      )) {
        const rect = control.getBoundingClientRect();
        if (rect.width === 0 || rect.height === 0) continue;
        const x = rect.left + rect.width / 2;
        const y = rect.top + rect.height / 2;
        if (y < 0 || y >= innerHeight || x < 0 || x >= innerWidth) continue;
        const clip = clipOf(control);
        if (y < clip.top || y >= clip.bottom || x < clip.left || x >= clip.right) continue;
        const hit = document.elementFromPoint(x, y);
        if (hit && !(control === hit || control.contains(hit) || hit.contains(control))) {
          const label = (
            control.getAttribute("aria-label") ||
            control.textContent ||
            control.tagName
          )
            .trim()
            .slice(0, 30);
          const by = hit.closest("[aria-label]")?.getAttribute("aria-label") || hit.tagName;
          problems.push(`${name}'s control "${label}" is covered by ${by}`);
        }
      }
    }
    const boxes = (entries: readonly (readonly [string, Element])[]) =>
      Object.fromEntries(
        entries.map(([name, element]): [string, [number, number]] => {
          const rect = element.getBoundingClientRect();
          return [name, [Math.round(rect.top), Math.round(rect.bottom)]];
        })
      );
    return { floats: boxes(floats), feet: boxes(feet), problems };
  };
  const pieces = (reading: FootElements) => [
    ...Object.entries({ ...reading.floats, ...reading.feet }).map(
      ([name, [top, bottom]]) => `${name} at y ${top}-${bottom}`
    ),
    ...reading.problems,
  ];
  const first = read();
  const frames = Promise.withResolvers<void>();
  requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
  await frames.promise;
  const second = read();
  const before = pieces(first);
  const after = pieces(second);
  const went = before.filter((piece) => !after.includes(piece));
  const came = after.filter((piece) => !before.includes(piece));
  if (went.length === 0 && came.length === 0) return second;
  return {
    ...second,
    problems: [
      ...second.problems,
      `the foot elements were not settled: of two readings two animation frames apart, the ` +
        `first read ${went.slice(0, 3).join("; ") || "nothing more"} and the second ` +
        `${came.slice(0, 3).join("; ") || "nothing more"}`,
    ],
  };
}

export function watchRoomHeld(names: FootNames): void {
  if (window.__footRoomHeld !== undefined) return;
  const held = new Map<Element, number>();
  window.__footRoomHeld = { held };
  const floats = [
    '[aria-label="Pending changes"]',
    '[aria-label="A new version is available"]',
  ].map((selector) => ({ selector, element: null as Element | null }));
  const frame = () => {
    const floatShown = floats.some((float) => {
      if (float.element === null || !float.element.isConnected) {
        float.element = document.querySelector(float.selector);
      }
      return (float.element?.getBoundingClientRect().height ?? 0) > 0;
    });
    if (floatShown) {
      held.clear();
      for (const element of document.querySelectorAll<HTMLElement>(`[${names.mark}]`)) {
        // In the page, where this function runs: the DOM's own read of the mark in this frame,
        // which only says where the room is written and waits for nothing.
        const way = element.getAttribute(names.mark);
        const room =
          way === "after"
            ? element.style.getPropertyValue(names.clearance)
            : element.style.paddingBottom;
        held.set(element, Number.parseFloat(room) || 0);
      }
    }
    requestAnimationFrame(frame);
  };
  frame();
}

export async function readKeptRoom(names: FootNames): Promise<KeptRoom> {
  const roomHeld = window.__footRoomHeld?.held;
  const read = (): KeptRoom => {
    const topFloat = [
      ...document.querySelectorAll(
        '[data-testid="jump-to-latest"], [data-testid="chord-indicator"]'
      ),
    ].some(
      (element) =>
        getComputedStyle(element).position === "fixed" && element.getBoundingClientRect().height > 0
    );
    if (topFloat) return { kept: [], problems: [] };
    const kept: string[] = [];
    const problems: string[] = [];
    for (const element of document.querySelectorAll<HTMLElement>(`[${names.mark}]`)) {
      const name = `${element.tagName}${element.id ? `#${element.id}` : ""}${
        element.dataset.testid ? `(${element.dataset.testid})` : ""
      }`;
      // In the page, where this function runs: the DOM's own read of the mark at the instant of
      // this reading, which only says where the room is written and waits for nothing.
      const way = element.getAttribute(names.mark);
      const room =
        Number.parseFloat(
          way === "after"
            ? element.style.getPropertyValue(names.clearance)
            : element.style.paddingBottom
        ) || 0;
      const byDocument = element.hasAttribute(names.documentScroll);
      const scroll = byDocument ? document.documentElement : element;
      const gap = Math.round(scroll.scrollHeight - scroll.scrollTop - scroll.clientHeight);
      const stands = scroll.scrollTop > 0 && gap < room;
      const clamps =
        !stands &&
        byDocument &&
        Array.prototype.some.call(
          element.querySelectorAll<HTMLElement>("*"),
          (box: HTMLElement) =>
            box.scrollTop > 0 &&
            box.scrollHeight - box.scrollTop - box.clientHeight < room &&
            /^(auto|scroll)$/.test(getComputedStyle(box).overflowY)
        );
      const held = roomHeld?.get(element);
      kept.push(`${name} ${room}px, its reader ${gap}px from its end`);
      if (!stands && !clamps) {
        problems.push(
          `${name} keeps ${room}px of end room while its reader is out of it: its scroll is ` +
            `${Math.round(scroll.scrollTop)}px from its start and ${gap}px from its end` +
            (byDocument ? ", and no box it holds would be clamped without it" : "")
        );
      }
      if (held === undefined) {
        problems.push(`${name} keeps ${room}px of end room it did not hold while a float showed`);
      } else if (room > held + 0.5) {
        problems.push(
          `${name} keeps ${room}px of end room, more than the ${held}px it held while a float showed`
        );
      }
    }
    return { kept, problems };
  };
  const first = read();
  const frames = Promise.withResolvers<void>();
  requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
  await frames.promise;
  const second = read();
  const before = [...first.kept, ...first.problems];
  const after = [...second.kept, ...second.problems];
  const went = before.filter((piece) => !after.includes(piece));
  const came = after.filter((piece) => !before.includes(piece));
  if (went.length === 0 && came.length === 0) return second;
  return {
    ...second,
    problems: [
      ...second.problems,
      `the kept room was not settled: of two readings two animation frames apart, the first ` +
        `read ${went.slice(0, 3).join("; ") || "nothing more"} and the second ` +
        `${came.slice(0, 3).join("; ") || "nothing more"}`,
    ],
  };
}

export async function readRoomAtStart(names: FootNames): Promise<string[]> {
  const frames = async () => {
    const { promise, resolve } = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
    await promise;
  };
  for (const element of document.querySelectorAll("*")) {
    if (element.scrollTop > 0) element.scrollTop = 0;
  }
  await frames();
  const read = () => {
    const jump = document.querySelector('[data-testid="jump-to-latest"]');
    const jumpShown = jump !== null && jump.getBoundingClientRect().height > 0;
    return [...document.querySelectorAll(`[${names.mark}]`)].map(
      (element) =>
        `${element.tagName}${element.id ? `#${element.id}` : ""} carries ${names.mark}` +
        (jumpShown ? " while Jump to latest shows" : "")
    );
  };
  const first = read();
  await frames();
  const second = read();
  return first.join("|") === second.join("|")
    ? second
    : [
        ...second,
        `the marks were not settled: two readings two animation frames apart read ` +
          `${first.join(", ") || "none"} and then ${second.join(", ") || "none"}`,
      ];
}

export async function readSidewaysBox({
  after,
  code,
  toBanner,
}: {
  readonly after: string;
  readonly code: string;
  readonly toBanner: boolean;
}): Promise<SidewaysReading> {
  const block = [...document.querySelectorAll("pre")].find((pre) =>
    (pre.textContent ?? "").includes(code)
  );
  const next = [...document.querySelectorAll("p")].find(
    (paragraph) => paragraph.textContent === after
  );
  if (block === undefined || next === undefined) {
    return {
      after: Number.NaN,
      height: Number.NaN,
      overflow: "no block",
      settled: true,
      under: false,
    };
  }
  const banner = document.querySelector('[aria-label="A new version is available"]');
  if (toBanner && banner !== null) {
    const box = block.getBoundingClientRect();
    const bannerBox = banner.getBoundingClientRect();
    window.scrollBy(0, box.top + box.height / 2 - (bannerBox.top + bannerBox.height / 2));
  }
  const read = () => {
    const box = block.getBoundingClientRect();
    const bannerBox = banner?.getBoundingClientRect();
    const { overflowX, overflowY } = getComputedStyle(block);
    const under =
      bannerBox !== undefined &&
      bannerBox.height > 0 &&
      Math.min(box.right, bannerBox.right) - Math.max(box.left, bannerBox.left) > 1 &&
      Math.min(box.bottom, bannerBox.bottom) - Math.max(box.top, bannerBox.top) > 1;
    return {
      after: Math.round(next.getBoundingClientRect().top + window.scrollY),
      height: Math.round(box.height),
      overflow: `${overflowX}/${overflowY}`,
      under,
    };
  };
  const first = read();
  const frames = Promise.withResolvers<void>();
  requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
  await frames.promise;
  const second = read();
  return { ...second, settled: JSON.stringify(first) === JSON.stringify(second) };
}

export async function sampleFootRest({
  ms,
  names,
}: {
  readonly ms: number;
  readonly names: FootNames;
}): Promise<string[]> {
  const seen = new Set<string>();
  const floatIds = new Map<HTMLElement, number>();
  const start = performance.now();
  while (performance.now() - start < ms) {
    const insets = [...document.querySelectorAll<HTMLElement>(`[style*="${names.layerInset}:"]`)]
      .map((element) => {
        const id = floatIds.get(element) ?? floatIds.size;
        floatIds.set(element, id);
        return `${id}:${element.style.getPropertyValue(names.layerInset)}`;
      })
      .join(",");
    const marks = [...document.querySelectorAll<HTMLElement>(`[${names.mark}]`)]
      .map(
        (element) =>
          `${element.tagName}:${element.getAttribute(names.mark)}:${
            element.style.getPropertyValue(names.clearance) || element.style.paddingBottom
          }`
      )
      .join(",");
    seen.add([insets, document.documentElement.scrollHeight, Math.round(scrollY), marks].join("|"));
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
  return [...seen];
}

export function footCellLine(cell: string, problems: readonly string[]): string {
  return `FOOT-CELL ${cell} ${problems.length === 0 ? "clean" : problems.join(" | ")}`;
}

export function navigationProblems(ends: FootEnds): string[] {
  return [
    ...(ends.navigationTop === null ? ["the Navigation does not show"] : []),
    ...ends.problems.short,
    ...ends.problems.navigation,
    ...ends.problems.unsettled,
  ];
}

export async function expectFootClear(page: Page, message: string): Promise<FootEnds> {
  let ends: FootEnds = {
    floats: [],
    navigationTop: null,
    scrollers: [],
    problems: { covers: [], short: [], navigation: [], unsettled: [] },
  };
  let problems: readonly string[] = ["the foot was never read"];
  try {
    await page.evaluate(watchRoomHeld, FOOT_NAMES);
    await expect
      .poll(
        async () => {
          ends = await page.evaluate(readFootEnds, FOOT_NAMES);
          const elements = await page.evaluate(readFootElements);
          problems = [...Object.values(ends.problems).flat(), ...elements.problems];
          return problems;
        },
        { message }
      )
      .toEqual([]);
  } finally {
    console.log(footCellLine(message, problems));
  }
  return ends;
}

export async function expectNoEndRoom(page: Page, cell: string): Promise<void> {
  let problems: readonly string[] = ["the page was never read"];
  let kept: readonly string[] = [];
  try {
    await expect
      .poll(
        async () => {
          const reading = await page.evaluate(readKeptRoom, FOOT_NAMES);
          kept = reading.kept;
          problems = reading.problems;
          return problems;
        },
        {
          message: `${cell}: only a scroller whose reader stands in its room keeps it, no more than it held`,
        }
      )
      .toEqual([]);
    await expect
      .poll(
        async () => {
          problems = await page.evaluate(readRoomAtStart, FOOT_NAMES);
          return problems;
        },
        {
          message: `${cell}: no element carries ${MARK_ATTRIBUTE} with every scroller at its start`,
        }
      )
      .toEqual([]);
  } finally {
    console.log(
      `${footCellLine(cell, problems)}${kept.length > 0 ? ` (kept: ${kept.join(", ")})` : ""}`
    );
  }
}
