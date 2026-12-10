import {
  type ComponentPropsWithoutRef,
  Fragment,
  type ReactNode,
  type RefObject,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

/**
 * How a list that changes while a person types draws what it shows, so that no change of the
 * list removes a node from the page between two keys: the reference picker's rows and notes in
 * every box that hosts it (`RefPickerList.tsx`, `agent-view/ReferenceTriggers.tsx`) and the live
 * composer's `/` list (`agent-view/AgentThread.tsx`).
 *
 * WHY. Chromium ends the run of typing that one undo takes back whenever a node leaves the
 * document between two keys, wherever that node is. Changing an attribute, a style, `hidden` or
 * a Text node's data does not end it, and appending a node does not end it either. A key that
 * filters the list, reranks it, empties it or closes it would otherwise end the run at that key,
 * and one undo would take back only the keys typed after it.
 *
 * HOW.
 * - Slot `i` stays at place `i` and draws row `i` of the list as it stands (`PositionalSlots`):
 *   a rerank changes what each slot draws and moves no node, so the order a reader sees and the
 *   order assistive technology reads stay the list's own. The list keeps as many slots as the
 *   most rows it has drawn at once since it mounted: it appends a slot when it needs one more,
 *   and hides the slots it does not fill. The slots go when the box that owns the list goes.
 * - A slot that draws no row, and each part of a slot that its row does not show, is `hidden` and
 *   keeps no words, no option role, no id, no test id and no action: nothing hidden is read as a
 *   row, holds an id a live row holds, or can be picked.
 * - Words are one Text node each, whose data changes (`useTextLeaf`, `TextLeaf`): React sets an
 *   element's `textContent` instead, which takes the Text node away when the words go empty, and
 *   swaps a text child for an element where a branch changes.
 * - A part that can be drawn only for a real value - an agent, a list's item - is mounted the
 *   first time its slot draws one, and keeps the last one it drew (`useKept`) while it is hidden.
 */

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

/** The last value other than `undefined` this was handed: a part of a slot that is drawn only for
 *  a real value is mounted with the first one its slot draws, and keeps drawing the last one,
 *  hidden, while its slot draws none. The value is stored as it is, a function too. */
export function useKept<T>(value: T | undefined): T | undefined {
  const [kept, setKept] = useState<T | undefined>(() => value);
  if (value !== undefined && value !== kept) setKept(() => value);
  return value ?? kept;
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
