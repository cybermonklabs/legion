import {
  type ComponentPropsWithoutRef,
  type ComponentPropsWithRef,
  type ReactNode,
  useId,
  useRef,
  useState,
} from "react";
import { FOCUS_RING_INSET_CLASS, LIST_ROW_CLASS } from "./recipes";

/** Foundation semantics for a Row that is also the host's focusable tree item. */
export const TREE_ITEM = { role: "treeitem" } as const;

export type TreeRootProps = Omit<ComponentPropsWithRef<"div">, "role">;

/** The composed tree keeps the host's refs, grouping and product-specific key adapters. */
export function TreeRoot({ className, ...props }: TreeRootProps) {
  return (
    <div
      {...props}
      role="tree"
      className={["min-w-0", className].filter(Boolean).join(" ")}
    />
  );
}

export type TreeItemProps = Omit<ComponentPropsWithRef<"div">, "role">;

/** A composed item uses the same semantics as a rich Row that spreads TREE_ITEM. */
export function TreeItem({ className = FOCUS_RING_INSET_CLASS, ...props }: TreeItemProps) {
  return <div {...props} {...TREE_ITEM} className={className} />;
}

export type TreeNavigationKey =
  | "ArrowDown"
  | "ArrowUp"
  | "Home"
  | "End"
  | "ArrowRight"
  | "ArrowLeft";

export interface TreeNavigationItem {
  readonly level: number;
  readonly expanded?: boolean;
  /** Context rows can remain reachable by Tab or a link without becoming traversal stops. */
  readonly traversable?: boolean;
}

export type TreeNavigationAction =
  | { readonly kind: "focus"; readonly index: number }
  | { readonly kind: "expand"; readonly index: number; readonly expanded: boolean };

function stepInTree(
  rows: readonly TreeNavigationItem[],
  from: number,
  by: 1 | -1,
  fallback = -1
): TreeNavigationAction | undefined {
  for (let index = from + by; index >= 0 && index < rows.length; index += by) {
    if (rows[index]?.traversable !== false) return { kind: "focus", index };
  }
  return fallback >= 0 && fallback < rows.length
    ? { kind: "focus", index: fallback }
    : undefined;
}

/** The single visible-row navigation contract, shared by data and ordinary-children trees.
 *  A host supplies product facts and applies expansion or focus through its existing hand-off. */
export function treeNavigationAction(
  key: string,
  rows: readonly TreeNavigationItem[],
  at: number
): TreeNavigationAction | undefined {
  switch (key) {
    case "ArrowDown":
      return stepInTree(rows, at, 1, at);
    case "ArrowUp":
      return at === -1 ? stepInTree(rows, -1, 1) : stepInTree(rows, at, -1, at);
    case "Home":
      return stepInTree(rows, -1, 1);
    case "End":
      return stepInTree(rows, rows.length, -1);
    case "ArrowRight": {
      const row = rows[at];
      if (row?.expanded === false) return { kind: "expand", index: at, expanded: true };
      if (row?.expanded === true && (rows[at + 1]?.level ?? 0) > row.level)
        return { kind: "focus", index: at + 1 };
      return undefined;
    }
    case "ArrowLeft": {
      const row = rows[at];
      if (row === undefined) return undefined;
      if (row.expanded === true) return { kind: "expand", index: at, expanded: false };
      for (let index = at - 1; index >= 0; index -= 1) {
        const parent = rows[index];
        if (parent?.level === row.level - 1) return { kind: "focus", index };
      }
      return undefined;
    }
    default:
      return undefined;
  }
}

export interface TreeNode<Value extends string = string> {
  value: Value;
  label: string;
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

interface VisibleNode<Value extends string> extends TreeNavigationItem {
  readonly node: TreeNode<Value>;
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
  const collect = (nodes: readonly TreeNode<Value>[], level: number) => {
    for (const node of nodes) {
      const expandable = Boolean(node.children?.length);
      visible.push({
        node,
        level,
        expanded: expandable ? expanded.has(node.value) : undefined,
      });
      if (node.children && expanded.has(node.value)) collect(node.children, level + 1);
    }
  };
  collect(items, 1);
  const [active, setActive] = useState(selected ?? items[0]?.value);
  // A controlled collapse keeps the stop on the closest visible ancestor.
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
        <TreeItem
          key={node.value}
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
        </TreeItem>
      );
    });
  return (
    <TreeRoot
      {...props}
      className={className}
      onKeyDown={(event) => {
        onKeyDown?.(event);
        if (event.defaultPrevented) return;
        const index = visible.findIndex(({ node }) => node.value === activeValue);
        const row = visible[index];
        if (!row) return;
        const action = treeNavigationAction(event.key, visible, index);
        if (action?.kind === "focus") focus(visible[action.index]?.node.value);
        else if (action?.kind === "expand") toggle(row.node.value);
        else if (event.key === " " || event.key === "Enter") select(row.node.value);
        else if (event.key !== "ArrowRight" && event.key !== "ArrowLeft") return;
        event.preventDefault();
      }}
    >
      {draw(items)}
    </TreeRoot>
  );
}
