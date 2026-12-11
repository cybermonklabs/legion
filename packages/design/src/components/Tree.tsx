import { type ComponentPropsWithoutRef, type ReactNode, useId, useRef, useState } from "react";
import { FOCUS_RING_INSET_CLASS, LIST_ROW_CLASS } from "./recipes";

export interface TreeNode<Value extends string = string> {
  value: Value;
  label: ReactNode;
  children?: readonly TreeNode<Value>[];
}
export type TreeProps<Value extends string = string> = Omit<
  ComponentPropsWithoutRef<"div">,
  "children" | "defaultValue" | "onChange"
> & {
  items: readonly TreeNode<Value>[];
  value?: Value;
  defaultValue?: Value;
  onValueChange?: (value: Value) => void;
  expandedValues?: readonly Value[];
  defaultExpandedValues?: readonly Value[];
  onExpandedValuesChange?: (values: Value[]) => void;
};

interface VisibleNode<Value extends string> {
  node: TreeNode<Value>;
  parent?: Value;
  level: number;
}

/** A tree of label rows; one visible row owns the Tab stop, independently of selection. */
export function Tree<Value extends string = string>({
  items,
  value,
  defaultValue,
  onValueChange,
  expandedValues,
  defaultExpandedValues = [],
  onExpandedValuesChange,
  className,
  onKeyDown,
  ...props
}: TreeProps<Value>) {
  const [selection, setSelection] = useState(defaultValue);
  const selected = value ?? selection;
  const [uncontrolledExpanded, setExpanded] = useState<readonly Value[]>(defaultExpandedValues);
  const expanded = new Set(expandedValues ?? uncontrolledExpanded);
  const labelPrefix = useId();
  const visible: VisibleNode<Value>[] = [];
  const collect = (nodes: readonly TreeNode<Value>[], level: number, parent?: Value) => {
    for (const node of nodes) {
      visible.push({ node, level, parent });
      if (node.children && expanded.has(node.value)) collect(node.children, level + 1, node.value);
    }
  };
  collect(items, 1);
  const [active, setActive] = useState(selected ?? items[0]?.value);
  // If a controlled collapse hides the active row, keep the Tab stop on its closest visible parent.
  let activeValue = active;
  if (!visible.some(({ node }) => node.value === activeValue)) {
    const visibleValues = new Set(visible.map(({ node }) => node.value));
    const ancestor = (nodes: readonly TreeNode<Value>[], parent?: Value): Value | undefined => {
      for (const node of nodes) {
        if (node.value === active) return parent;
        const parentValue = visibleValues.has(node.value) ? node.value : parent;
        const found = node.children ? ancestor(node.children, parentValue) : undefined;
        if (found !== undefined) return found;
      }
      return undefined;
    };
    activeValue = ancestor(items) ?? visible[0]?.node.value;
  }
  const rows = useRef(new Map<Value, HTMLDivElement>());
  const focus = (next: Value | undefined) => {
    if (next === undefined) return;
    setActive(next);
    rows.current.get(next)?.focus();
  };
  const toggle = (next: Value) => {
    const values = new Set(expanded);
    if (values.has(next)) values.delete(next);
    else values.add(next);
    const result = [...values];
    if (expandedValues === undefined) setExpanded(result);
    onExpandedValuesChange?.(result);
  };
  const select = (next: Value) => {
    if (value === undefined) setSelection(next);
    onValueChange?.(next);
  };
  const draw = (nodes: readonly TreeNode<Value>[], level = 1): ReactNode =>
    nodes.map((node, index) => {
      const expandable = Boolean(node.children?.length);
      const isExpanded = expandable && expanded.has(node.value);
      return (
        // biome-ignore lint/a11y/useKeyWithClickEvents: parent tree owns single-tab-stop keyboard navigation.
        <div
          key={node.value}
          role="treeitem"
          aria-level={level}
          aria-posinset={index + 1}
          aria-setsize={nodes.length}
          aria-expanded={expandable ? isExpanded : undefined}
          aria-selected={selected === node.value}
          aria-labelledby={`${labelPrefix}-${encodeURIComponent(node.value)}`}
          tabIndex={activeValue === node.value ? 0 : -1}
          ref={(row) => {
            if (row) rows.current.set(node.value, row);
            else rows.current.delete(node.value);
          }}
          className={FOCUS_RING_INSET_CLASS}
          onFocus={(event) => {
            if (event.target === event.currentTarget) setActive(node.value);
          }}
          onClick={(event) => {
            if (
              !(event.target instanceof Element) ||
              event.target.closest('[role="treeitem"]') !== event.currentTarget
            )
              return;
            event.stopPropagation();
            focus(node.value);
            select(node.value);
            if (expandable) toggle(node.value);
          }}
        >
          <div
            className={LIST_ROW_CLASS}
            data-highlighted={activeValue === node.value ? "" : undefined}
            data-selected={selected === node.value ? "" : undefined}
          >
            <span
              aria-hidden="true"
              className="inline-flex size-4 shrink-0 items-center justify-center"
            >
              {expandable && (
                <svg
                  aria-hidden="true"
                  className={`size-4 ${isExpanded ? "rotate-90" : ""}`}
                  viewBox="0 0 16 16"
                  fill="none"
                  stroke="currentColor"
                  strokeWidth="1.5"
                >
                  <path d="m6 4 4 4-4 4" />
                </svg>
              )}
            </span>
            <span
              id={`${labelPrefix}-${encodeURIComponent(node.value)}`}
              className="min-w-0 [overflow-wrap:anywhere]"
            >
              {node.label}
            </span>
          </div>
          {isExpanded && (
            // biome-ignore lint/a11y/useSemanticElements: WAI-ARIA tree nested groups require role="group".
            <div role="group" className="pl-4">
              {draw(node.children ?? [], level + 1)}
            </div>
          )}
        </div>
      );
    });
  return (
    <div
      {...props}
      role="tree"
      className={["min-w-0", className].filter(Boolean).join(" ")}
      onKeyDown={(event) => {
        onKeyDown?.(event);
        if (event.defaultPrevented) return;
        const index = visible.findIndex(({ node }) => node.value === activeValue);
        const row = visible[index];
        if (!row) return;
        switch (event.key) {
          case "ArrowDown":
            focus(visible[Math.min(index + 1, visible.length - 1)]?.node.value);
            break;
          case "ArrowUp":
            focus(visible[Math.max(index - 1, 0)]?.node.value);
            break;
          case "Home":
            focus(visible[0]?.node.value);
            break;
          case "End":
            focus(visible[visible.length - 1]?.node.value);
            break;
          case "ArrowRight":
            if (row.node.children?.length) {
              if (expanded.has(row.node.value)) focus(row.node.children[0]?.value);
              else toggle(row.node.value);
            }
            break;
          case "ArrowLeft":
            if (row.node.children?.length && expanded.has(row.node.value)) toggle(row.node.value);
            else focus(row.parent);
            break;
          case " ":
          case "Enter":
            select(row.node.value);
            break;
          default:
            return;
        }
        event.preventDefault();
      }}
    >
      {draw(items)}
    </div>
  );
}
