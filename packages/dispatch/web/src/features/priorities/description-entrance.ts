import type { TextSelection } from "@legion/proof-editor";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import {
  type EditorReferences,
  type OfferedReference,
  type ReferenceTitles,
  readsReferences,
  textblockCandidates,
} from "@legion/proof-editor/reference-titles";
import { replaceEqualDeep } from "@tanstack/react-query";
import {
  type FocusEvent as ReactFocusEvent,
  type KeyboardEvent as ReactKeyboardEvent,
  type MouseEvent as ReactMouseEvent,
  type PointerEvent as ReactPointerEvent,
  useCallback,
  useMemo,
  useRef,
  useState,
} from "react";
import { scanReferences } from "../doc/drawn-titles";
import type { EditorHandle } from "../doc/editor";
import { drawnTree } from "../refs/task-comments";
import type { PaintMarkdown } from "../refs/useRenderedMarkdown";
import { type DescriptionEntrance, descriptionPaint } from "./PriorityDescription";

const NO_OFFERS: readonly OfferedReference[] = [];
const TASK_BOX = "input[data-task-checkbox]";
const MOVED_PX = 4;

type Press = { readonly left: number; readonly top: number } | { readonly task: number };

function offeredIn(tree: ProseMirrorNode): readonly OfferedReference[] {
  const offered = new Map<string, OfferedReference>();
  tree.descendants((block) => {
    if (!block.isTextblock) return true;
    if (readsReferences(block)) {
      for (const { key, mention } of textblockCandidates(block, scanReferences)) {
        offered.set(`${mention}:${key}`, { key, mention });
      }
    }
    return false;
  });
  return [...offered.values()];
}

function drawTaskBoxes(body: ParentNode): void {
  for (const item of body.querySelectorAll<HTMLLIElement>('li[data-item-type="task"]')) {
    const checked = item.getAttribute("data-checked") === "true";
    item.classList.add(
      "proof-task-item",
      checked ? "proof-task-item-checked" : "proof-task-item-unchecked"
    );
    const box = document.createElement("input");
    box.type = "checkbox";
    box.className = "proof-task-checkbox";
    box.checked = checked;
    box.dataset.taskCheckbox = "true";
    box.setAttribute("contenteditable", "false");
    box.setAttribute("aria-label", checked ? "Mark task as incomplete" : "Mark task as complete");
    item.prepend(box);
  }
}

function handOver(
  view: EditorHandle["view"],
  box: HTMLElement,
  at: Press | undefined,
  typed: string
): void {
  if (!view.editable) return;
  if (at !== undefined && "task" in at) {
    view.dom.querySelectorAll<HTMLInputElement>(TASK_BOX)[at.task]?.click();
  } else if (at !== undefined) {
    const { left, top } = box.getBoundingClientRect();
    const place = view.posAtCoords({ left: left + at.left, top: top + at.top });
    if (place !== null) {
      const selection = view.state.selection.constructor as typeof TextSelection;
      view.dispatch(view.state.tr.setSelection(selection.near(view.state.doc.resolve(place.pos))));
    }
  }
  view.focus();
  if (typed !== "") view.dispatch(view.state.tr.insertText(typed));
}

function seedFirst(
  answers: ReferenceTitles | undefined,
  seeded: ReferenceTitles | undefined
): ReferenceTitles | undefined {
  if (answers === undefined || seeded === undefined) return answers ?? seeded;
  return {
    ...answers,
    targets: { get: (key) => answers.targets.get(key) ?? seeded.targets.get(key) },
  };
}

export function useDescriptionEntrance(): DescriptionEntrance {
  const [requested, setRequested] = useState(false);
  const [ready, setReady] = useState(false);
  const [answers, setAnswers] = useState<EditorReferences>();
  const box = useRef<HTMLDivElement>(null);
  const pointer = useRef<{ readonly x: number; readonly y: number } | undefined>(undefined);
  const press = useRef<Press | undefined>(undefined);
  const typed = useRef("");
  const keys = useRef(NO_OFFERS);
  const told = useRef<EditorReferences | undefined>(undefined);

  const references = useMemo(
    () => ({
      setReferences(next: EditorReferences | null) {
        told.current = next ?? undefined;
        if (next === null) return;
        setAnswers(next);
        next.onKeys(keys.current);
      },
    }),
    []
  );

  const offer = useCallback((found: readonly OfferedReference[]) => {
    const next = replaceEqualDeep(keys.current, found);
    if (next === keys.current) return;
    keys.current = next;
    told.current?.onKeys(next);
  }, []);

  const paint = useCallback(
    (seeded: ReferenceTitles | undefined): PaintMarkdown => {
      const draw = descriptionPaint(seedFirst(answers, seeded));
      return (element, parsed, engine, taskComments) => {
        offer(offeredIn(drawnTree(parsed, taskComments)));
        draw(element, parsed, engine, taskComments, drawTaskBoxes);
      };
    },
    [answers, offer]
  );

  const onReveal = useCallback(({ view }: EditorHandle) => {
    const field = box.current;
    if (field?.contains(document.activeElement)) {
      handOver(view, field, press.current, typed.current);
    }
    press.current = undefined;
    typed.current = "";
    setReady(true);
  }, []);

  const field: DescriptionEntrance["field"] = ({ describedBy, label, writes }) => {
    if (ready) return undefined;
    return {
      "aria-busy": requested || undefined,
      "aria-describedby": describedBy,
      "aria-label": label,
      "aria-multiline": true,
      "aria-readonly": true,
      onBlurCapture: ({ currentTarget, relatedTarget }: ReactFocusEvent<HTMLDivElement>) => {
        if (!(relatedTarget instanceof Node && currentTarget.contains(relatedTarget))) {
          pointer.current = undefined;
        }
      },
      onClickCapture: (event: ReactMouseEvent<HTMLDivElement>) => {
        const start = pointer.current;
        pointer.current = undefined;
        const { button, clientX, clientY, currentTarget, target } = event;
        if (button !== 0 || !(target instanceof Element)) return;
        const task = target.closest<HTMLInputElement>(TASK_BOX);
        if (task !== null) event.preventDefault();
        if (!writes) return;
        if (task !== null) {
          press.current = { task: [...currentTarget.querySelectorAll(TASK_BOX)].indexOf(task) };
        } else {
          const dragged =
            start !== undefined && Math.hypot(clientX - start.x, clientY - start.y) >= MOVED_PX;
          if (dragged || target.closest("a, button") !== null) return;
          const { left, top } = currentTarget.getBoundingClientRect();
          press.current = { left: clientX - left, top: clientY - top };
        }
        setRequested(true);
        currentTarget.focus({ preventScroll: true });
      },
      onFocus: (event: ReactFocusEvent<HTMLDivElement>) => {
        if (writes && event.target === event.currentTarget && pointer.current === undefined) {
          setRequested(true);
        }
      },
      onKeyDown: (event: ReactKeyboardEvent<HTMLDivElement>) => {
        if (!writes || event.target !== event.currentTarget || event.nativeEvent.isComposing) {
          return;
        }
        if (event.key === "Enter") {
          event.preventDefault();
          setRequested(true);
        } else if (event.key.length === 1 && !event.ctrlKey && !event.metaKey && !event.altKey) {
          event.preventDefault();
          typed.current += event.key;
          setRequested(true);
        }
      },
      onPointerDownCapture: ({ button, clientX, clientY }: ReactPointerEvent<HTMLDivElement>) => {
        pointer.current = button === 0 ? { x: clientX, y: clientY } : undefined;
      },
      ref: box,
      role: "textbox",
      tabIndex: writes ? 0 : undefined,
    };
  };

  return { field, onReveal, paint, references, requested };
}
