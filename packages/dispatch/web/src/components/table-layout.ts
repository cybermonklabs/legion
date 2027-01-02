import type { ColumnOrderState, ColumnSizingState, VisibilityState } from "@tanstack/react-table";
import {
  type Dispatch,
  type RefObject,
  type SetStateAction,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";
import { whatScrolls, whereTheReaderIs } from "../features/doc/readers-place";
import { FOOT_TOP_EVENT } from "../hooks/useFootInset";
import { readLayout, type StoredColumns, writeLayout } from "./table-storage";

export interface LayoutPins {
  readonly wide: { readonly columns: readonly string[]; readonly share: number };
  readonly phone: {
    readonly columns: readonly string[];
    readonly share: number;
    readonly widths: Readonly<Record<string, number>>;
    readonly flexibleMin: number;
  };
  readonly flexible: string;
  readonly breaks?: string;
}

const EDGE_ROOM = 20;

const PHONE_BOX_BELOW = 640;

const PINNED_DIVIDER = 1;

const FITTED_AT_LEAST = 72;

export interface ColumnFit {
  readonly most?: number;
}

export interface LayoutColumns extends StoredColumns {
  readonly rowAttribute: string;
  readonly sizes?: Readonly<Partial<Record<string, number>>>;
  readonly minimums?: Readonly<Partial<Record<string, number>>>;
  readonly pins?: LayoutPins;
  readonly fills?: string;
  readonly trailing?: number;
  readonly fits?: Readonly<Partial<Record<string, ColumnFit>>>;
  readonly yields?: Readonly<Partial<Record<string, number>>>;
  readonly phoneLead?: readonly string[];
}

export interface TableLayoutModel {
  readonly attachAbove: (node: HTMLDivElement | null) => void;
  readonly attachBox: (node: HTMLDivElement | null) => void;
  readonly boxHeight: number;
  readonly boxWidth: number;
  readonly fitHeight: () => void;
  readonly order: ColumnOrderState;
  readonly pagerRef: RefObject<HTMLDivElement | null>;
  readonly responsive: {
    readonly sizing: ColumnSizingState;
    readonly pinned: string[];
    readonly compact: boolean;
  };
  readonly scrollRef: RefObject<HTMLDivElement | null>;
  readonly setOrder: Dispatch<SetStateAction<ColumnOrderState>>;
  readonly setSizing: Dispatch<SetStateAction<ColumnSizingState>>;
  readonly setVisibility: Dispatch<SetStateAction<VisibilityState>>;
  readonly sizing: ColumnSizingState;
  readonly visibility: VisibilityState;
  readonly setPageRows: (ids: readonly string[]) => void;
}

interface CellNeed {
  readonly line: number;
  readonly narrowest: number;
}

interface ReadNeed {
  readonly markup: string;
  readonly windowWidth: number;
  readonly need: CellNeed;
}

interface FittedWidth {
  readonly width: number;
  readonly narrowest: number;
}

interface Measured {
  readonly fitted: Readonly<Record<string, FittedWidth>>;
  readonly headerFloors: Readonly<Record<string, number>>;
}

const NOTHING_MEASURED: Measured = { fitted: {}, headerFloors: {} };

function cellNeeds(cells: readonly { readonly cell: Element; readonly narrowest: boolean }[]) {
  const copies = cells.map(({ cell, narrowest }) => {
    const content = [...cell.childNodes];
    const copy = (width: string) => {
      const node = document.createElement("div");
      node.style.cssText = `position:absolute;left:0;top:0;visibility:hidden;width:${width}`;
      for (const child of content) node.append(child.cloneNode(true));
      cell.append(node);
      return node;
    };
    return { cell, line: copy("max-content"), narrowest: narrowest ? copy("min-content") : null };
  });
  const needs = copies.map(({ cell, line, narrowest }): CellNeed => {
    const style = getComputedStyle(cell);
    const edges = [style.paddingLeft, style.paddingRight, style.borderLeftWidth].reduce(
      (sum, value) => sum + (Number.parseFloat(value) || 0),
      0
    );
    const oneLine = line.getBoundingClientRect().width + edges;
    return {
      line: oneLine,
      narrowest: narrowest === null ? oneLine : narrowest.getBoundingClientRect().width + edges,
    };
  });
  for (const { line, narrowest } of copies) {
    line.remove();
    narrowest?.remove();
  }
  return needs;
}

export function reorder(current: readonly string[], dragged: string, before: string): string[] {
  if (dragged === before || !current.includes(dragged) || !current.includes(before))
    return [...current];
  const next = current.filter((id) => id !== dragged);
  next.splice(next.indexOf(before), 0, dragged);
  return next;
}

export function useTableLayout(
  layoutKey: string,
  columns: LayoutColumns,
  keptInSight?: RefObject<string | null>
): TableLayoutModel {
  const saved = useMemo(() => readLayout(layoutKey, columns), [layoutKey, columns]);
  const [sizing, setSizing] = useState<ColumnSizingState>(saved.sizing);
  const [order, setOrder] = useState<ColumnOrderState>(saved.order);
  const [visibility, setVisibility] = useState<VisibilityState>(saved.visibility);
  const [heldKey, setHeldKey] = useState(layoutKey);
  if (heldKey !== layoutKey) {
    setHeldKey(layoutKey);
    setSizing(saved.sizing);
    setOrder(saved.order);
    setVisibility(saved.visibility);
  }
  const [boxWidth, setBoxWidth] = useState(1000);
  const [boxEdge, setBoxEdge] = useState(0);
  const [boxHeight, setBoxHeight] = useState(400);
  const scrollRef = useRef<HTMLDivElement>(null);
  const pagerRef = useRef<HTMLDivElement>(null);
  const [box, setBox] = useState<HTMLDivElement | null>(null);
  const [above, setAbove] = useState<HTMLDivElement | null>(null);
  const { rowAttribute } = columns;
  const [measured, setMeasured] = useState<Measured>(NOTHING_MEASURED);
  const needs = useRef({
    headers: new Map<string, ReadNeed>(),
    rows: new Map<string, Map<string, ReadNeed>>(),
  });
  const readWidth = useRef<number | undefined>(undefined);
  const pageRows = useRef<ReadonlySet<string> | undefined>(undefined);
  const drawn = useRef<MutationObserver | null>(null);
  const attachBox = useCallback((node: HTMLDivElement | null) => {
    scrollRef.current = node;
    setBox(node);
  }, []);
  const attachAbove = useCallback((node: HTMLDivElement | null) => setAbove(node), []);

  useEffect(() => {
    writeLayout(layoutKey, { sizing, order, visibility });
  }, [layoutKey, sizing, order, visibility]);

  const responsive = useMemo(() => {
    const {
      fills,
      fits = {},
      ids,
      minimums = {},
      pins,
      sizes = {},
      trailing = 0,
      yields = {},
    } = columns;
    const { fitted, headerFloors } = measured;
    const heading = (id: string, divided?: string) =>
      (headerFloors[id] ?? 0) + (id === divided ? PINNED_DIVIDER : 0);
    const least = (id: string, divided?: string) =>
      Math.max(minimums[id] ?? 0, heading(id, divided));
    const widths: ColumnSizingState = Object.fromEntries(
      ids.flatMap((id): [string, number][] => {
        const fit = fitted[id]?.width;
        const width = sizing[id] ?? fit ?? sizes[id];
        return width === undefined ? [] : [[id, Math.max(minimums[id] ?? 0, fit ?? 0, width)]];
      })
    );
    const others = (fittedAtLeast = 0) =>
      ids.reduce((sum, id) => {
        if (id === fills || visibility[id] === false) return sum;
        return sum + Math.max(widths[id] ?? 0, fits[id] === undefined ? 0 : fittedAtLeast);
      }, trailing);
    const desktop =
      boxWidth >= PHONE_BOX_BELOW ||
      (fills !== undefined &&
        others(FITTED_AT_LEAST) + (minimums[fills] ?? 0) + EDGE_ROOM <= boxWidth);
    if (!desktop)
      for (const [id, width] of Object.entries(pins?.phone.widths ?? {}))
        widths[id] = Math.max(width, fitted[id]?.width ?? 0);
    for (const [id, width] of Object.entries(widths)) widths[id] = Math.max(width, heading(id));
    const fill = (divided?: string) => {
      if (fills === undefined || sizing[fills] !== undefined) return;
      const room = () => Math.floor(boxWidth - boxEdge) - others();
      for (const [id, leaving = 0] of Object.entries(yields)) {
        const width = widths[id];
        const short = leaving - room();
        if (
          width === undefined ||
          short <= 0 ||
          visibility[id] === false ||
          sizing[id] !== undefined
        )
          continue;
        widths[id] = Math.max(least(id), fitted[id]?.narrowest ?? 0, width - short);
      }
      widths[fills] = Math.max(least(fills, divided), room());
    };
    if (pins === undefined) {
      if (desktop) fill();
      return { sizing: widths, pinned: [], compact: !desktop };
    }
    const { breaks, flexible, phone, wide } = pins;
    const covered = (pinned: readonly string[]) =>
      pinned.reduce((sum, id) => sum + (visibility[id] === false ? 0 : (widths[id] ?? 0)), 0);
    const divide = (pinned: readonly string[]) => {
      const last = pinned.filter((id) => visibility[id] !== false).at(-1);
      const width = last === undefined ? undefined : widths[last];
      if (last !== undefined && width !== undefined)
        widths[last] = Math.max(
          width,
          heading(last, last),
          (fitted[last]?.width ?? 0) + PINNED_DIVIDER
        );
      return last;
    };
    const flexibleWidth = widths[flexible];
    if (!desktop) {
      const divided = divide(phone.columns);
      const room = Math.min(boxWidth * phone.share, Math.floor(boxWidth - boxEdge));
      const spare = room - covered(phone.columns.filter((id) => id !== flexible));
      if (flexibleWidth !== undefined)
        widths[flexible] = Math.max(
          phone.flexibleMin,
          heading(flexible, divided),
          fills === undefined || sizing[flexible] !== undefined
            ? Math.min(flexibleWidth, spare)
            : spare
        );
      return { sizing: widths, pinned: [...phone.columns], compact: true };
    }
    const budget = boxWidth * wide.share;
    const pinned = [...wide.columns];
    if (flexibleWidth !== undefined)
      widths[flexible] = Math.max(
        least(flexible),
        flexibleWidth - Math.max(0, covered(pinned) - budget)
      );
    const whole = breaks === undefined ? undefined : widths[breaks];
    const over = covered(pinned) - budget;
    if (breaks !== undefined && whole !== undefined && over > 0 && sizing[breaks] === undefined) {
      widths[breaks] = Math.max(least(breaks), sizes[breaks] ?? whole, Math.floor(whole - over));
      if (covered(pinned) > budget) widths[breaks] = whole;
    }
    while (pinned.length > 1 && covered(pinned) > budget) pinned.pop();
    fill(divide(pinned));
    return { sizing: widths, pinned, compact: false };
  }, [boxEdge, boxWidth, columns, measured, sizing, visibility]);

  const boxHeightNow = useCallback(
    (box: HTMLDivElement): number => {
      const bounds = box.getBoundingClientRect();
      const header = box.querySelector("thead")?.getBoundingClientRect().height ?? 61;
      const firstRows = [...box.querySelectorAll<HTMLElement>(`[${rowAttribute}]`)].slice(0, 3);
      const rowsHeight = firstRows.reduce(
        (height, row) => height + row.getBoundingClientRect().height,
        0
      );
      const pager = pagerRef.current;
      const foot =
        (pager?.getBoundingClientRect().bottom ?? bounds.bottom) +
        whereTheReaderIs(whatScrolls(pager ?? box));
      const padding = (element: Element | null) =>
        element === null ? 0 : Number.parseFloat(getComputedStyle(element).paddingBottom) || 0;
      const slack =
        window.innerHeight - padding(box.parentElement) - padding(box.closest("main")) - foot;
      const available = bounds.height + slack;
      return Math.max(400, header + rowsHeight + 2, available);
    },
    [rowAttribute]
  );
  const fitHeight = useCallback(() => {
    const box = scrollRef.current;
    if (!box) return;
    const height = boxHeightNow(box);
    const key = keptInSight?.current;
    const kept =
      key == null || height >= box.getBoundingClientRect().height
        ? null
        : box.querySelector(`[${rowAttribute}="${CSS.escape(key)}"]`)?.getBoundingClientRect();
    const foot = () => box.getBoundingClientRect().top + box.clientTop + box.clientHeight;
    const inSight = kept != null && kept.top < foot();
    if (box.style.maxHeight !== "") box.style.maxHeight = `${height}px`;
    else if (box.style.height !== "") box.style.height = `${height}px`;
    if (inSight) box.scrollTop += Math.max(0, kept.bottom - foot());
    setBoxHeight(height);
  }, [boxHeightNow, keptInSight, rowAttribute]);
  const measure = useCallback(() => {
    const box = scrollRef.current;
    if (!box) return;
    setBoxWidth(box.getBoundingClientRect().width);
    setBoxEdge(box.offsetWidth - box.clientWidth);
    setBoxHeight(boxHeightNow(box));
  }, [boxHeightNow]);
  useLayoutEffect(() => {
    measure();
    window.addEventListener("resize", measure);
    const root = document.documentElement;
    root.addEventListener(FOOT_TOP_EVENT, fitHeight);
    const sizes = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
    if (box) {
      sizes?.observe(box);
      const page = box.closest("main") ?? box.parentElement;
      if (page) sizes?.observe(page);
    }
    if (above) sizes?.observe(above);
    return () => {
      window.removeEventListener("resize", measure);
      root.removeEventListener(FOOT_TOP_EVENT, fitHeight);
      sizes?.disconnect();
    };
  }, [above, box, fitHeight, measure]);

  const fit = useCallback((): Measured | undefined => {
    const { fits } = columns;
    const box = scrollRef.current;
    if (box === null) return undefined;
    const fitsColumn = (id: string) => fits?.[id] !== undefined;
    const { headers, rows } = needs.current;
    const held = pageRows.current;
    if (held !== undefined) for (const row of rows.keys()) if (!held.has(row)) rows.delete(row);
    const shown = [...box.querySelectorAll<HTMLTableCellElement>("thead th[data-column]")];
    if (shown.length === 0 || shown.every((header) => header.offsetWidth === 0)) return undefined;
    const windowWidth = window.innerWidth;
    readWidth.current = windowWidth;
    const drawnRows =
      fits === undefined
        ? []
        : [...box.querySelectorAll<HTMLTableRowElement>(`tr[${rowAttribute}]`)];
    const unread: { cell: Element; narrowest: boolean; keep: (need: CellNeed) => void }[] = [];
    for (const header of shown) {
      const id = header.dataset.column ?? "";
      const markup = header.innerHTML;
      const headerRead = headers.get(id);
      if (headerRead?.markup !== markup || headerRead.windowWidth !== windowWidth)
        unread.push({
          cell: header,
          narrowest: true,
          keep: (need) => headers.set(id, { markup, need, windowWidth }),
        });
      if (!fitsColumn(id)) continue;
      const narrowest = fits?.[id]?.most !== undefined;
      for (const line of drawnRows) {
        const row = line.getAttribute(rowAttribute) ?? "";
        const cell = line.cells[header.cellIndex];
        if (cell === undefined || (held !== undefined && !held.has(row))) continue;
        const own = rows.get(row) ?? new Map<string, ReadNeed>();
        rows.set(row, own);
        const html = cell.innerHTML;
        const cellRead = own.get(id);
        if (cellRead?.markup !== html || cellRead.windowWidth !== windowWidth)
          unread.push({
            cell,
            narrowest,
            keep: (need) => own.set(id, { markup: html, need, windowWidth }),
          });
      }
    }
    const read = cellNeeds(unread);
    unread.forEach(({ keep }, at) => {
      const need = read[at];
      if (need !== undefined) keep(need);
    });
    drawn.current?.takeRecords();
    const ids = shown.map((header) => header.dataset.column ?? "");
    return {
      fitted: Object.fromEntries(
        ids.filter(fitsColumn).map((id) => {
          let line = 0;
          let narrowest = 0;
          for (const cells of rows.values()) {
            const need = cells.get(id)?.need;
            if (need === undefined) continue;
            line = Math.max(line, need.line);
            narrowest = Math.max(narrowest, need.narrowest);
          }
          const most = fits?.[id]?.most;
          const width = Math.ceil(
            most === undefined ? line : Math.max(narrowest, Math.min(most, line))
          );
          return [id, { narrowest: Math.min(width, Math.ceil(narrowest)), width }];
        })
      ),
      headerFloors: Object.fromEntries(
        ids.map((id) => {
          const need = headers.get(id)?.need;
          return [id, Math.ceil((fitsColumn(id) ? need?.line : need?.narrowest) ?? 0)];
        })
      ),
    };
  }, [columns, rowAttribute]);
  const keepFit = useCallback((next: Measured | undefined) => {
    if (next === undefined) return;
    setMeasured((current) => {
      const ids = Object.keys(next.fitted);
      const floors = Object.keys(next.headerFloors);
      const same =
        ids.length === Object.keys(current.fitted).length &&
        ids.every(
          (id) =>
            current.fitted[id]?.width === next.fitted[id]?.width &&
            current.fitted[id]?.narrowest === next.fitted[id]?.narrowest
        ) &&
        floors.length === Object.keys(current.headerFloors).length &&
        floors.every((id) => current.headerFloors[id] === next.headerFloors[id]);
      return same ? current : next;
    });
  }, []);
  const setPageRows = useCallback(
    (ids: readonly string[]) => {
      pageRows.current = new Set(ids);
      keepFit(fit());
    },
    [fit, keepFit]
  );
  useLayoutEffect(() => {
    if (box === null) return;
    keepFit(fit());
    const refit = () => {
      if (window.innerWidth !== readWidth.current) keepFit(fit());
    };
    window.addEventListener("resize", refit);
    const fonts = "fonts" in document ? document.fonts : undefined;
    const readAgain = () => {
      needs.current.headers.clear();
      needs.current.rows.clear();
      keepFit(fit());
    };
    fonts?.addEventListener("loadingdone", readAgain);
    const observer = new MutationObserver(() => {
      const next = fit();
      if (next !== undefined) flushSync(() => keepFit(next));
    });
    const watched = columns.fits === undefined ? box.querySelector("thead") : box;
    observer.observe(watched ?? box, {
      attributeFilter: ["class"],
      characterData: true,
      childList: true,
      subtree: true,
    });
    drawn.current = observer;
    return () => {
      window.removeEventListener("resize", refit);
      fonts?.removeEventListener("loadingdone", readAgain);
      observer.disconnect();
      drawn.current = null;
    };
  }, [box, columns.fits, fit, keepFit]);

  const { ids, phoneLead } = columns;
  const ledOrder = useMemo(
    () =>
      phoneLead === undefined || !responsive.compact
        ? order
        : [
            ...phoneLead,
            ...(order.length > 0 ? order : ids).filter((id) => !phoneLead.includes(id)),
          ],
    [ids, order, phoneLead, responsive.compact]
  );

  return {
    attachAbove,
    attachBox,
    boxHeight,
    boxWidth,
    fitHeight,
    order: ledOrder,
    pagerRef,
    responsive,
    scrollRef,
    setOrder,
    setPageRows,
    setSizing,
    setVisibility,
    sizing,
    visibility,
  };
}
