import {
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { takesText } from "../../hooks/keymap";
import type { AssembledTree } from "./assemble";
import { useSameItems } from "./steady-rows";
import { rowDomId } from "./TreeRow";
import {
  type DrawnItem,
  drawnItems,
  type Line,
  type SiblingPlaces,
  siblingPlaces,
} from "./tree-lines";
import { type Crumb, crumbTrail, zoomedItems } from "./tree-zoom";

type Zoom = string | null;

interface TreePlaceInput {
  readonly afterScroll: RefObject<() => void>;
  readonly lines: readonly Line[];
  readonly list: HTMLElement | null;
  readonly scrolledTo: (row: HTMLElement) => boolean;
  readonly setZoom: (next: (now: Zoom) => Zoom) => void;
  readonly tab: HTMLElement | null;
  readonly tree: AssembledTree;
  readonly whole?: string;
  readonly zoom: Zoom;
}

export interface TreePlace {
  readonly crumbs: readonly Crumb[];
  readonly folded: ReadonlySet<string>;
  readonly itemOf: ReadonlyMap<string, DrawnItem>;
  readonly items: readonly DrawnItem[];
  readonly places: SiblingPlaces;
  readonly selected: string | null;
  readonly shown: readonly string[];
  readonly zoomed: boolean;
  focusRow(id: string, scroll: boolean): void;
  focusRowSoon(id: string, scroll?: boolean): void;
  openTo(id: string): void;
  select(id: string, scroll?: boolean): void;
  setSelected(id: string | null): void;
  showRow(id: string, into?: boolean): void;
  toggleFold(id: string, open?: boolean): void;
  zoomTo(id: Zoom): void;
}

export function useTreePlace({
  afterScroll,
  lines,
  list,
  scrolledTo,
  setZoom,
  tab,
  tree,
  whole,
  zoom,
}: TreePlaceInput): TreePlace {
  const treeNow = useRef(tree);
  treeNow.current = tree;
  const [selected, setSelected] = useState<string | null>(null);
  const [folded, setFolded] = useState<ReadonlySet<string>>(() => new Set());
  const drawn = useSameItems(useMemo(() => drawnItems(tree, lines, folded), [folded, lines, tree]));
  const items = useMemo(() => zoomedItems(drawn, zoom), [drawn, zoom]);
  const zoomed = items !== drawn && zoom !== null;
  const crumbs = useMemo(
    () => (zoomed ? crumbTrail(tree, zoom, whole) : []),
    [tree, whole, zoom, zoomed]
  );
  const itemOf = useMemo(() => new Map(items.map((item) => [item.id, item])), [items]);
  const shown = useMemo(() => items.map((item) => item.id), [items]);
  const places = useMemo(() => siblingPlaces(items), [items]);

  const focusRow = useCallback(
    (id: string, scroll: boolean) => {
      const element = document.getElementById(rowDomId(id));
      if (element === null) return;
      element.focus({ preventScroll: true });
      if (!scroll) return;
      element.scrollIntoView({ block: "nearest" });
      afterScroll.current();
    },
    [afterScroll]
  );

  const focusRowSoon = useCallback(
    (id: string, scroll = false) => {
      const from = document.activeElement;
      requestAnimationFrame(() => {
        const now = document.activeElement;
        const taken = now !== null && now !== from;
        if (taken && (takesText(now) || now.closest('[role="menu"]') !== null)) return;
        focusRow(id, scroll);
      });
    },
    [focusRow]
  );

  useEffect(() => {
    if (list === null) return undefined;
    const clear = (event: globalThis.FocusEvent) => {
      const row = event.target;
      if (!(row instanceof HTMLElement) || row.getAttribute("role") !== "treeitem") return;
      requestAnimationFrame(() => {
        if (document.activeElement !== row) return;
        const padding = Number.parseFloat(
          getComputedStyle(document.documentElement).scrollPaddingTop
        );
        const { bottom, top } = row.getBoundingClientRect();
        if (bottom <= 0 || top >= (Number.isFinite(padding) ? padding : 0)) return;
        row.scrollIntoView({ block: "nearest" });
        afterScroll.current();
      });
    };
    list.addEventListener("focusin", clear);
    return () => list.removeEventListener("focusin", clear);
  }, [afterScroll, list]);

  const select = useCallback(
    (id: string, scroll = true) => {
      setSelected(id);
      focusRow(id, scroll);
    },
    [focusRow]
  );

  const toggleFold = useCallback((id: string, open?: boolean) => {
    setFolded((before) => {
      const isFolded = before.has(id);
      const fold = open === undefined ? !isFolded : !open;
      if (fold === isFolded) return before;
      const after = new Set(before);
      if (fold) after.add(id);
      else after.delete(id);
      return after;
    });
  }, []);

  const unfoldFrom = useCallback((lowest: string | null | undefined) => {
    const { rows } = treeNow.current;
    setFolded((before) => {
      let after: Set<string> | undefined;
      for (let up = lowest; up != null; up = rows.get(up)?.parent) {
        if (!before.has(up)) continue;
        after ??= new Set(before);
        after.delete(up);
      }
      return after ?? before;
    });
  }, []);

  const zoomOutTo = useCallback(
    (id: string) => {
      const { rows } = treeNow.current;
      setZoom((now) => {
        for (let at: string | null | undefined = id; at != null; at = rows.get(at)?.parent) {
          if (at === now) return now;
        }
        return null;
      });
    },
    [setZoom]
  );

  const openTo = useCallback(
    (id: string) => {
      unfoldFrom(id);
      zoomOutTo(id);
    },
    [unfoldFrom, zoomOutTo]
  );

  const zoomTo = useCallback(
    (id: Zoom) => {
      setZoom(() => id);
      if (id !== null) toggleFold(id, true);
    },
    [setZoom, toggleFold]
  );

  const [showing, setShowing] = useState<{ id: string; into: boolean } | null>(null);
  const showRow = useCallback(
    (id: string, into = false) => {
      const { rows } = treeNow.current;
      if (!rows.has(id)) return;
      unfoldFrom(into ? id : rows.get(id)?.parent);
      if (into) setZoom(() => id);
      else zoomOutTo(id);
      setSelected(id);
      setShowing({ id, into });
    },
    [setZoom, unfoldFrom, zoomOutTo]
  );
  useLayoutEffect(() => {
    if (showing === null || !itemOf.has(showing.id)) return;
    const element = document.getElementById(rowDomId(showing.id));
    if (element === null) return;
    setShowing(null);
    if (!showing.into) {
      focusRow(showing.id, !scrolledTo(element));
      return;
    }
    element.focus({ preventScroll: true });
    (tab?.querySelector("[data-tree-crumbs]") ?? element).scrollIntoView({ block: "start" });
    afterScroll.current();
  }, [afterScroll, focusRow, itemOf, scrolledTo, showing, tab]);

  return {
    crumbs,
    focusRow,
    focusRowSoon,
    folded,
    itemOf,
    items,
    openTo,
    places,
    select,
    selected,
    setSelected,
    showRow,
    shown,
    toggleFold,
    zoomed,
    zoomTo,
  };
}
