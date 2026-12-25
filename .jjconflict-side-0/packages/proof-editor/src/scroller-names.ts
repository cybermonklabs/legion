import type { EditorState } from "@milkdown/kit/prose/state";
import { Plugin, PluginKey } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";

export interface ScrollerLabels {
  readonly code?: string;
  readonly diagram?: string;
  readonly table?: string;
}

export function overflows(element: Element): boolean {
  return element.scrollWidth > element.clientWidth || element.scrollHeight > element.clientHeight;
}

function scrolls(element: Element): boolean {
  const win = element.ownerDocument.defaultView;
  const style = win?.getComputedStyle(element);
  if (style === undefined) return false;
  return (
    style.overflowX === "auto" ||
    style.overflowX === "scroll" ||
    style.overflowY === "auto" ||
    style.overflowY === "scroll"
  );
}

interface ScrollerNamesState {
  readonly decorations: DecorationSet;
  readonly positions: readonly number[];
}

const EMPTY_STATE: ScrollerNamesState = {
  decorations: DecorationSet.empty,
  positions: [],
};

const scrollerNamesKey = new PluginKey<ScrollerNamesState>("dispatch-scroller-names");

function samePositions(left: readonly number[], right: readonly number[]): boolean {
  if (left.length !== right.length) return false;
  for (let index = 0; index < left.length; index += 1) {
    if (left[index] !== right[index]) return false;
  }
  return true;
}

function tableDecorations(
  doc: EditorState["doc"],
  positions: readonly number[],
  label: string
): DecorationSet {
  if (positions.length === 0) return DecorationSet.empty;
  const decorations: Decoration[] = [];
  for (const pos of positions) {
    const node = doc.nodeAt(pos);
    if (node === null || node.type.name !== "table") continue;
    decorations.push(Decoration.node(pos, pos + node.nodeSize, { "aria-label": label }));
  }
  return DecorationSet.create(doc, decorations);
}

export function resizeObserverOf(view: EditorView): typeof ResizeObserver | undefined {
  const win = view.dom.ownerDocument.defaultView as
    | (Window & { ResizeObserver?: typeof ResizeObserver })
    | null;
  if (win?.ResizeObserver !== undefined) return win.ResizeObserver;
  return typeof ResizeObserver === "undefined" ? undefined : ResizeObserver;
}

export function scrollerNamesPlugin(labels: ScrollerLabels | undefined) {
  const tableLabel = labels?.table;
  if (tableLabel === undefined || tableLabel === "") return [];
  return $prose(
    () =>
      new Plugin<ScrollerNamesState>({
        key: scrollerNamesKey,
        state: {
          init: () => EMPTY_STATE,
          apply(transaction, value) {
            const next = transaction.getMeta(scrollerNamesKey) as readonly number[] | undefined;
            if (next !== undefined) {
              return {
                decorations: tableDecorations(transaction.doc, next, tableLabel),
                positions: next,
              };
            }
            if (!transaction.docChanged) return value;
            if (value.positions.length === 0) return value;
            const decorations = value.decorations.map(transaction.mapping, transaction.doc);
            const positions = decorations.find().map((decoration) => decoration.from);
            return { decorations, positions };
          },
        },
        props: {
          decorations: (state: EditorState) =>
            (scrollerNamesKey.getState(state) ?? EMPTY_STATE).decorations,
        },
        view(editorView) {
          let destroyed = false;
          let scheduled = false;
          const sized = new Set<Element>();
          const ResizeObs = resizeObserverOf(editorView);
          const sizes = ResizeObs === undefined ? undefined : new ResizeObs(() => measure());

          const measure = (): void => {
            if (destroyed || editorView.isDestroyed) return;
            const tables: Array<{ readonly dom: Element; readonly pos: number }> = [];
            editorView.state.doc.descendants((node, pos) => {
              if (node.type.name === "table") {
                const dom = editorView.nodeDOM(pos);
                if (dom !== null && dom.nodeType === 1) {
                  tables.push({ dom: dom as Element, pos });
                }
                return false;
              }
              return !node.isTextblock;
            });

            const nextPositions: number[] = [];
            const wanted = new Set<Element>();
            if (tables.length > 0) wanted.add(editorView.dom);
            for (const { dom, pos } of tables) {
              wanted.add(dom);
              if (dom.firstElementChild !== null) wanted.add(dom.firstElementChild);
              if (scrolls(dom) && overflows(dom)) nextPositions.push(pos);
            }

            if (sizes !== undefined) {
              for (const target of sized) {
                if (wanted.has(target)) continue;
                sizes.unobserve(target);
                sized.delete(target);
              }
              for (const target of wanted) {
                if (sized.has(target)) continue;
                sizes.observe(target);
                sized.add(target);
              }
            }

            const current = (scrollerNamesKey.getState(editorView.state) ?? EMPTY_STATE).positions;
            if (samePositions(current, nextPositions)) return;
            editorView.dispatch(
              editorView.state.tr
                .setMeta(scrollerNamesKey, nextPositions)
                .setMeta("addToHistory", false)
            );
          };

          const scheduleMeasure = (): void => {
            if (destroyed || scheduled) return;
            scheduled = true;
            queueMicrotask(() => {
              scheduled = false;
              measure();
            });
          };

          scheduleMeasure();

          return {
            update(view, prevState) {
              if (view.state.doc !== prevState.doc) scheduleMeasure();
            },
            destroy() {
              destroyed = true;
              sizes?.disconnect();
              sized.clear();
            },
          };
        },
      })
  );
}
