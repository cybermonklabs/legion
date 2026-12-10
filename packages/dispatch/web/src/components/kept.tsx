import {
  type ComponentPropsWithoutRef,
  Fragment,
  type ReactNode,
  type RefObject,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

/**
 * The one way the app keeps a node on the page where it would otherwise take it away while a
 * person may be typing in a box: a mark a read clears, a count that goes to 0, a refusal the next
 * key ends, a list a key filters, reranks, empties or closes. Every site that keeps a node keeps it
 * with these helpers and names this module.
 *
 * WHY. Chromium ends the run of typing that one undo takes back whenever a node leaves the
 * document between two keys, wherever that node is. Changing an attribute, a style, `hidden` or
 * a Text node's data does not end it, and appending a node does not end it either. A read mark, a
 * count or a key that took a node away would otherwise end the run at that moment, and one undo
 * would take back only the keys typed after it.
 *
 * A HIDDEN KEPT NODE COUNTS FOR NOTHING A PERSON MEETS:
 * - Keyboard navigation never lands on it.
 * - No number on the page counts it.
 * - It never decides whether a list shows its empty text.
 * - No ARIA reference - `aria-describedby`, `aria-labelledby`, `aria-controls`,
 *   `aria-activedescendant`, `aria-owns`, `htmlFor` - points at it while it is hidden: it holds no
 *   id then (`whileShown`).
 * Code that walks the rendered DOM rather than the data it was drawn from gets this wrong, so every
 * walk that can reach a kept node skips a hidden one: a node under a `hidden` element
 * (`closest("[hidden]")`), a picture `hidden` itself (`img:not([hidden])`), and a status mark,
 * which takes no `hidden`, is hidden by its own inline `display: none`, and holds no
 * `data-status-glyph` while hidden, so `svg[data-status-glyph]` finds the shown marks alone
 * (`StatusGlyph`). A kept node in last place among a `space-y-*` or `divide-*` list's children
 * still makes the child before it take the gap, so such a list gives that child none while every
 * child after it is hidden (a `space-y-*` list by `noGapAfterLastShown`).
 *
 * HOW.
 * - A node drawn only for a value - a count, a mark, a refusal, an agent, a list's item - is
 *   mounted with the first value it has, and from then on draws the last one it had, hidden while
 *   it has none (`useKept`). A boolean latch is `useKept(condition ? true : undefined)`. A site
 *   draws `hidden={kept.hidden}`, or hands `kept.hidden` to a component that hides itself
 *   (`StatusGlyph`, `BlockPicture`, `TextLeaf`); no site writes a hide condition of its own.
 * - What a node says only while it shows - its id, its role, its name, its title, its test id, a
 *   `data-*` mark - it draws through `whileShown`, so nothing hidden is read, found or named.
 * - A list's rows are slots (`PositionalSlots`): slot `i` stays at place `i` and draws row `i` of
 *   the list as it stands, so a rerank changes what each slot draws and moves no node, and the
 *   order a reader sees and the order assistive technology reads stay the list's own. The list
 *   keeps as many slots as the most rows it has drawn at once since it mounted: it appends a slot
 *   when it needs one more, and hides the slots it does not fill. The slots go when the box that
 *   owns the list goes. A slot that draws no row, and each part of a slot that its row does not
 *   show, is hidden and keeps no words, no option role, no id, no test id and no action: nothing
 *   hidden is read as a row, holds an id a live row holds, or can be picked.
 * - Words are one Text node each, whose data changes (`useTextLeaf`, `TextLeaf`): React sets an
 *   element's `textContent` instead, which takes the Text node away when the words go empty, and
 *   swaps a text child for an element where a branch changes. A line drawn as a React text child
 *   holds a space while it says nothing, since React takes an empty text out of the page.
 * - A list whose rows are whole items - a waiting item, a thread's row, an ended session - draws
 *   each row under the data's own key (`useKeptRows`), the rows the data holds in the data's
 *   order, as the list draws them with no keep, and keeps a row that leaves the data where it
 *   was drawn, between the same neighbours, hidden with the last value it was drawn for, until
 *   the list goes. A slot would draw another row's whole item in its place, which takes that
 *   item's nodes away. The list's count, its empty text and its walks read the data, never its
 *   rows, and a kept row says nothing through `whileShown`.
 */

/** A node kept on the page (`useKept`): the last value it was drawn for, and whether it is hidden
 *  now, its site handing it no value. */
export interface Kept<T> {
  readonly value: T;
  readonly hidden: boolean;
}

/**
 * Keeps a node for `value`: undefined until the first value other than `undefined`, which mounts
 * the node; from then on the last such value, `hidden` while the value handed now is `undefined`.
 * The value is stored as it is, a function too, and told apart from the last by identity, so a site
 * hands one it reads rather than one it builds anew at each draw.
 */
export function useKept<T>(value: T | undefined): Kept<T> | undefined {
  const [last, setLast] = useState<T | undefined>(() => value);
  if (value !== undefined && value !== last) setLast(() => value);
  const drawn = value === undefined ? last : value;
  const hidden = value === undefined;
  return useMemo(
    () => (drawn === undefined ? undefined : { hidden, value: drawn }),
    [drawn, hidden]
  );
}

/** `props` while `kept` shows, and none while it is hidden: what a node says only while a person
 *  can meet it - its id, its role, its name, its title, its test id, a `data-*` mark - so a hidden
 *  node holds no id an ARIA reference or a test finds, and nothing names it. A node a site keeps
 *  only some of the time (`kept` undefined) always shows. */
export function whileShown<P>(kept: Kept<unknown> | undefined, props: P): P | undefined {
  return kept?.hidden === true ? undefined : props;
}

/** The class a `space-y-*` list takes when its last children can be kept nodes, hidden: its last
 *  shown child takes no gap under it, as it would were every child after it gone, since a hidden
 *  child in last place still makes the one before it take the gap. */
export const noGapAfterLastShown = "[&>:not(:has(~:not([hidden])))]:mb-0";

/**
 * A line that says `text`, kept from the first time it says something (`useKept`): hidden while
 * `text` is undefined, holding a space then, since React takes an empty text out of the page,
 * and holding the last words it said no more. It carries its `id` only while it shows
 * (`whileShown`), so nothing is described by a hidden line; `mark` goes on it either way.
 */
export function KeptLine({
  as: Tag = "p",
  className,
  id,
  mark,
  text,
}: {
  /** The line's element: a paragraph, or a span inside a phrase. */
  as?: "p" | "span";
  className: string;
  id: string | undefined;
  mark?: Readonly<Record<string, string>>;
  /** What the line says while it shows. */
  text: string | undefined;
}): ReactNode {
  const line = useKept(text);
  return line === undefined ? null : (
    <Tag className={className} hidden={line.hidden} {...whileShown(line, { id })} {...mark}>
      {line.hidden ? " " : line.value}
    </Tag>
  );
}

/** The most rows a list has drawn at once since it mounted, which is how many slots it keeps. */
function useSlotCount(rows: number): number {
  const [most, setMost] = useState(rows);
  if (rows > most) setMost(rows);
  return Math.max(most, rows);
}

/**
 * One slot for each row the list has drawn at once since it mounted, each at its own place:
 * `slot(index)` draws slot `index`, which shows row `index` where the list has one and hides
 * itself where it has none. A list that needs more slots appends them, and none is removed while
 * the list is mounted.
 */
export function PositionalSlots({
  count,
  slot,
}: {
  /** How many rows the list shows now. */
  count: number;
  slot: (index: number) => ReactNode;
}): ReactNode {
  const slots = useSlotCount(count);
  return Array.from({ length: slots }, (_, index) => (
    // biome-ignore lint/suspicious/noArrayIndexKey: a slot is its place, whichever row it draws now; a key by row would move the slot's nodes when the list reranks.
    <Fragment key={index}>{slot(index)}</Fragment>
  ));
}

/**
 * Holds `text` as the data of the one Text node the element holds, which it appends at the
 * element's first draw: the words change, to empty words too, with no node leaving the page. The
 * element is drawn with no React children, so React never writes its `textContent`.
 */
export function useTextLeaf<E extends Element>(text: string): RefObject<E | null> {
  const element = useRef<E>(null);
  useLayoutEffect(() => {
    const node = element.current;
    if (node === null) return;
    const leaf = node.firstChild;
    if (leaf === null) {
      node.append(text);
    } else if (leaf.nodeValue !== text) {
      leaf.nodeValue = text;
    }
  }, [text]);
  return element;
}

/** The span props a `TextLeaf` takes: all but those that would give the span content of its own,
 *  since its one Text node is the whole of what it holds. */
type LeafSpanProps = Omit<ComponentPropsWithoutRef<"span">, "children" | "dangerouslySetInnerHTML">;

/** A `<span>` whose words are one Text node it keeps (`useTextLeaf`). */
export function TextLeaf({ text, ...span }: { readonly text: string } & LeafSpanProps): ReactNode {
  const leaf = useTextLeaf<HTMLSpanElement>(text);
  return <span {...span} ref={leaf} />;
}

/** A row of a list drawn by `useKeptRows`: the data's own key for it, and the row as its node is
 *  drawn - the row the data holds now, or the last one it held, hidden. */
export interface KeptRow<T> {
  readonly key: string;
  readonly kept: Kept<T>;
}

/** `drawn`, the rows a list drew last, over `rows`, the data now (`useKeptRows`). */
function keptRows<T>(
  drawn: readonly KeptRow<T>[],
  rows: readonly T[],
  keyOf: (row: T) => string
): KeptRow<T>[] {
  const keyed = rows.map((row) => ({ key: keyOf(row), row }));
  const held = new Set(keyed.map(({ key }) => key));
  // Each drawn row that has left the data, under the key of the row drawn just before it, or
  // null for one drawn first: it is drawn after that row again.
  const after = new Map<string | null, KeptRow<T>[]>();
  let before: string | null = null;
  for (const row of drawn) {
    if (!held.has(row.key)) {
      const left = row.kept.hidden
        ? row
        : { key: row.key, kept: { hidden: true, value: row.kept.value } };
      const following = after.get(before);
      if (following === undefined) after.set(before, [left]);
      else following.push(left);
    }
    before = row.key;
  }
  const next: KeptRow<T>[] = [];
  const keepAfter = (key: string | null): void => {
    for (const row of after.get(key) ?? []) {
      next.push(row);
      keepAfter(row.key);
    }
  };
  keepAfter(null);
  for (const { key, row } of keyed) {
    next.push({ key, kept: { hidden: false, value: row } });
    keepAfter(key);
  }
  return next;
}

/**
 * The rows a list draws, each under its data key from `keyOf`: every row of `rows` in the data's
 * order, as the list draws them with no keep - a reorder of the data moves their nodes as it
 * would - and each row the list drew that has left the data since, hidden, where it was drawn,
 * between the same neighbours, with the last row it was drawn for. A row new to the data is drawn
 * at its data place, which ends no run. A row that comes back into the data is drawn at its data
 * place too: where its kept node stands there, that node shows again; where it does not, React
 * moves the kept node there, under the same key, as it moves a row the data reorders - neither is
 * a read. A row that left stays until the list goes.
 *
 * What the list drew is read from its last commit, so a render that is thrown away keeps
 * nothing.
 */
export function useKeptRows<T>(
  rows: readonly T[],
  keyOf: (row: T) => string
): readonly KeptRow<T>[] {
  const drawn = useRef<readonly KeptRow<T>[]>([]);
  const next = keptRows(drawn.current, rows, keyOf);
  useLayoutEffect(() => {
    drawn.current = next;
  });
  return next;
}
