import { type PointerEvent, useCallback, useEffect, useRef, useState } from "react";

import { ROW_ATTRIBUTE } from "./row-name";
import { type DropRow, dropAim } from "./tree-drop-place";
import { type DrawnItem, isLineKey } from "./tree-lines";
import { dropPlaces, type MoveGround } from "./tree-move-places";
import type { NodeActs, NodeMove } from "./tree-node-acts";

const START_PX = 4;
const BULLET_PX = 18;
const NO_STEP = 14;
const NO_CAP = 64;

export interface DropLine {
  readonly top: number;
  readonly left: number;
}

export interface BulletDrag {
  readonly line: DropLine | null;
  press(event: PointerEvent<HTMLElement>): void;
  dragged(): boolean;
}

interface Held {
  readonly id: string;
  readonly x: number;
  readonly y: number;
  readonly depth: number;
  started: boolean;
  move: NodeMove | undefined;
}

function cssNumber(element: Element, name: string, fallback: number): number {
  const value = Number.parseFloat(getComputedStyle(element).getPropertyValue(name));
  return Number.isFinite(value) && value > 0 ? value : fallback;
}

function rowElement(id: string): HTMLElement | null {
  return document.querySelector<HTMLElement>(`[${ROW_ATTRIBUTE}="${CSS.escape(id)}"]`);
}

export function useBulletDrag({
  acts,
  ground,
  items,
  list,
  select,
}: {
  readonly acts: Pick<NodeActs, "move" | "say">;
  readonly ground: MoveGround;
  readonly items: readonly DrawnItem[];
  readonly list: HTMLElement | null;
  readonly select: (id: string, focus: boolean) => void;
}): BulletDrag {
  const [line, setLine] = useState<DropLine | null>(null);
  const held = useRef<Held | null>(null);
  const justDragged = useRef(false);
  const placeOf = (id: string, parent: string | null, above: string | null) => {
    const row = ground.tree.rows.get(id);
    return row === undefined ? undefined : dropPlaces(ground, row, parent, above);
  };
  const drop = (id: string, move: NodeMove) => {
    select(id, false);
    acts.say(id, undefined);
    acts.move([id], [move]);
  };
  const now = useRef({ drop, items, list, placeOf });
  now.current = { drop, items, list, placeOf };
  const stop = useRef<() => void>(() => undefined);

  const aim = useCallback((hold: Held, x: number, y: number) => {
    const { items: drawn, list: tree, placeOf: place } = now.current;
    if (tree === null) return;
    const rows: DropRow[] = drawn.flatMap((item) => {
      const element = rowElement(item.id);
      if (element === null) return [];
      const { bottom, top } = element.getBoundingClientRect();
      return [{ bottom, depth: item.depth, id: item.id, parent: item.parent, top }];
    });
    const step = cssNumber(tree, "--tree-step", NO_STEP);
    const cap = cssNumber(tree, "--tree-cap", NO_CAP);
    const wanted = hold.depth + Math.round((x - hold.x) / step);
    const found = dropAim(rows, hold.id, y, wanted);
    const move = found === undefined ? undefined : place(hold.id, found.parent, found.above);
    hold.move = move;
    if (found === undefined || move === undefined) {
      setLine(null);
      return;
    }
    const box = tree.getBoundingClientRect();
    const indent = Math.min(step * Math.min(found.depth, cap), box.width * 0.4);
    setLine({ left: indent + 4 + BULLET_PX, top: found.y - box.top });
  }, []);

  const end = useCallback((dropped: boolean) => {
    const hold = held.current;
    held.current = null;
    stop.current();
    stop.current = () => undefined;
    setLine(null);
    if (hold === null || !hold.started) return;
    justDragged.current = true;
    if (dropped && hold.move !== undefined) now.current.drop(hold.id, hold.move);
  }, []);

  useEffect(() => () => stop.current(), []);

  const press = useCallback(
    (event: PointerEvent<HTMLElement>) => {
      justDragged.current = false;
      if (event.pointerType !== "mouse" || event.button !== 0) return;
      if (!(event.target instanceof Element)) return;
      const id = event.target.closest("[data-tree-bullet]")?.getAttribute("data-tree-bullet");
      if (id == null || isLineKey(id)) return;
      const item = now.current.items.find((each) => each.id === id);
      if (item === undefined) return;
      const hold: Held = {
        depth: item.depth,
        id,
        move: undefined,
        started: false,
        x: event.clientX,
        y: event.clientY,
      };
      held.current = hold;
      const moved = (next: globalThis.PointerEvent) => {
        if (next.pointerType !== "mouse") return;
        if (!hold.started) {
          if (Math.hypot(next.clientX - hold.x, next.clientY - hold.y) < START_PX) return;
          hold.started = true;
        }
        next.preventDefault();
        aim(hold, next.clientX, next.clientY);
      };
      const up = () => end(true);
      const cancel = () => end(false);
      const key = (next: KeyboardEvent) => {
        if (next.key !== "Escape" || !hold.started) return;
        next.preventDefault();
        next.stopPropagation();
        end(false);
      };
      window.addEventListener("pointermove", moved);
      window.addEventListener("pointerup", up);
      window.addEventListener("pointercancel", cancel);
      window.addEventListener("keydown", key, { capture: true });
      stop.current = () => {
        window.removeEventListener("pointermove", moved);
        window.removeEventListener("pointerup", up);
        window.removeEventListener("pointercancel", cancel);
        window.removeEventListener("keydown", key, { capture: true });
      };
    },
    [aim, end]
  );

  const dragged = useCallback(() => {
    const was = justDragged.current;
    justDragged.current = false;
    return was;
  }, []);

  return { dragged, line, press };
}
