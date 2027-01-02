import { foldAnchor } from "@legion/proof-editor/fold-anchor";
import {
  createContext,
  type RefObject,
  useCallback,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";

import { EDITOR_SELECTOR } from "../doc/editor-attributes";
import { usePlacementReports } from "./margin-context";
import type { MarkPlacement } from "./useMarginItems";

const CARD_GAP = 8;

export const CardPlacesHeld = createContext(false);
export const CardsBesideText = createContext(true);

function regionOrigin(region: HTMLElement): number {
  let scrolled = 0;
  const root = region.ownerDocument.documentElement;
  for (let node = region.parentElement; node !== null && node !== root; node = node.parentElement) {
    scrolled += node.scrollTop;
  }
  return region.getBoundingClientRect().top + scrolled;
}

export interface CardStack {
  readonly cardRef: (key: string) => (element: HTMLDivElement | null) => void;
  readonly height: number;
  readonly region: RefObject<HTMLElement | null>;
  readonly topOf: (key: string) => number;
}

interface MeasuredAnchor {
  element: Element;
  editor: HTMLElement;
  offset: number;
  pos: number;
  top: number;
}

export function useCardStack<Card>(
  cards: readonly Card[],
  keyOf: (card: Card) => string,
  placementOf: (card: Card) => MarkPlacement | undefined,
  elementOf: (card: Card) => HTMLElement | null
): CardStack {
  const region = useRef<HTMLElement | null>(null);
  const listenToReports = usePlacementReports();
  const placesHeld = useContext(CardPlacesHeld);
  const besideText = useContext(CardsBesideText);
  const boxes = useRef(new Map<string, HTMLDivElement>());
  const heights = useRef(new Map<string, number>());
  const wanted = useRef(new Map<string, number | undefined>());
  const anchors = useRef(new Map<string, MeasuredAnchor>());
  const observer = useRef<ResizeObserver | null>(null);
  const refs = useRef(new Map<string, (element: HTMLDivElement | null) => void>());
  const [tops, setTops] = useState<ReadonlyMap<string, number>>(() => new Map());
  const [height, setHeight] = useState(0);
  const stack = useCallback(() => {
    const next = new Map<string, number>();
    let bottom = 0;
    for (const [key, want] of wanted.current) {
      const top = Math.max(want ?? bottom, bottom);
      next.set(key, top);
      bottom = top + (heights.current.get(key) ?? 0) + CARD_GAP;
    }
    setTops((current) => {
      if (current.size !== next.size) return next;
      for (const [key, top] of next) {
        if (current.get(key) !== top) return next;
      }
      return current;
    });
    setHeight(bottom);
  }, []);
  const place = useRef(() => {});
  const placeCards = () => {
    const next = new Map<string, number | undefined>();
    const nextAnchors = new Map<string, MeasuredAnchor>();
    let changed = false;
    if (region.current !== null) {
      const origin = regionOrigin(region.current);
      const editorTops = new Map<HTMLElement, number>();
      const keys = wanted.current.keys();
      changed = wanted.current.size !== cards.length;
      for (const card of cards) {
        const key = keyOf(card);
        const placement = besideText ? placementOf(card) : undefined;
        let want: number | undefined;
        if (placement !== undefined) {
          const drawn = elementOf(card);
          if (drawn === null) {
            want = placement.top;
          } else {
            const element = foldAnchor(drawn);
            const editor = element.closest<HTMLElement>(EDITOR_SELECTOR);
            if (editor === null) {
              want = element.getBoundingClientRect().top - origin;
            } else {
              let editorTop = editorTops.get(editor);
              if (editorTop === undefined) {
                editorTop = editor.getBoundingClientRect().top;
                editorTops.set(editor, editorTop);
              }
              let anchor = anchors.current.get(key);
              if (
                anchor === undefined ||
                anchor.element !== element ||
                anchor.editor !== editor ||
                anchor.pos !== placement.pos ||
                anchor.top !== placement.top
              ) {
                anchor = {
                  element,
                  editor,
                  offset: element.getBoundingClientRect().top - editorTop,
                  pos: placement.pos,
                  top: placement.top,
                };
              }
              nextAnchors.set(key, anchor);
              want = anchor.offset + editorTop - origin;
            }
          }
        }
        next.set(key, want);
        if (keys.next().value !== key || wanted.current.get(key) !== want) changed = true;
        const box = boxes.current.get(key);
        if (box !== undefined && !heights.current.has(key)) {
          heights.current.set(key, box.getBoundingClientRect().height);
          changed = true;
        }
      }
    }
    wanted.current = next;
    anchors.current = nextAnchors;
    if (changed) stack();
    for (const key of refs.current.keys()) {
      if (!wanted.current.has(key)) refs.current.delete(key);
    }
  };
  useLayoutEffect(() => {
    place.current = placesHeld ? () => {} : placeCards;
    place.current();
  });
  useLayoutEffect(() => listenToReports(() => place.current()), [listenToReports]);
  useLayoutEffect(() => {
    const sizes = new ResizeObserver(() => {
      let changed = false;
      for (const [key, box] of boxes.current) {
        const drawn = box.getBoundingClientRect().height;
        if (heights.current.get(key) !== drawn) {
          heights.current.set(key, drawn);
          changed = true;
        }
      }
      if (changed) flushSync(stack);
    });
    observer.current = sizes;
    for (const box of boxes.current.values()) sizes.observe(box);
    return () => {
      observer.current = null;
      sizes.disconnect();
    };
  }, [stack]);
  const cardRef = useCallback((key: string) => {
    let ref = refs.current.get(key);
    if (ref === undefined) {
      let held: HTMLDivElement | null = null;
      ref = (element: HTMLDivElement | null) => {
        if (held === element) return;
        if (held !== null) {
          observer.current?.unobserve(held);
          boxes.current.delete(key);
          heights.current.delete(key);
        }
        held = element;
        if (element !== null) {
          boxes.current.set(key, element);
          observer.current?.observe(element);
        }
      };
      refs.current.set(key, ref);
    }
    return ref;
  }, []);
  const topOf = useCallback((key: string) => tops.get(key) ?? 0, [tops]);
  return { cardRef, height, region, topOf };
}
