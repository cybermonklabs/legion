import {
  type ComponentPropsWithoutRef,
  type ComponentPropsWithRef,
  type ReactNode,
  useRef,
  useState,
} from "react";
import { FOCUS_RING_INSET_CLASS, LIST_ROW_CLASS } from "./recipes";

export type ListboxProps = ComponentPropsWithRef<"div">;

/** A composed list whose host owns active-descendant navigation, grouping and selection. */
export function Listbox({ className, ...props }: ListboxProps) {
  return (
    <div
      {...props}
      role="listbox"
      className={["flex min-w-0 flex-col gap-1", className].filter(Boolean).join(" ")}
    />
  );
}

export type ListOptionProps = ComponentPropsWithRef<"div">;

/** The option node keeps the host's stable id, selection state and activation handlers. */
export function ListOption({ className, tabIndex = -1, ...props }: ListOptionProps) {
  return (
    <div
      {...props}
      role="option"
      tabIndex={tabIndex}
      className={className ?? `${LIST_ROW_CLASS} ${FOCUS_RING_INSET_CLASS}`}
    />
  );
}

export interface ListItem<Value extends string = string> {
  value: Value;
  label: ReactNode;
}
export type ListProps<Value extends string = string> = Omit<
  ComponentPropsWithoutRef<"div">,
  "children" | "defaultValue" | "onChange"
> & {
  items: readonly ListItem<Value>[];
  value?: Value;
  defaultValue?: Value;
  onValueChange?: (value: Value) => void;
};

/** A single-selection listbox with one active row; arrows wrap without changing selection. */
export function List<Value extends string = string>({
  items,
  value,
  defaultValue,
  onValueChange,
  className,
  onKeyDown,
  ...props
}: ListProps<Value>) {
  const [selection, setSelection] = useState(defaultValue);
  const selected = value ?? selection;
  const [active, setActive] = useState(selected ?? items[0]?.value);
  const activeValue = items.some((item) => item.value === active) ? active : items[0]?.value;
  const rows = useRef(new Map<Value, HTMLDivElement>());
  const select = (next: Value) => {
    if (value === undefined) setSelection(next);
    onValueChange?.(next);
  };
  return (
    <Listbox
      {...props}
      className={className}
      onKeyDown={(event) => {
        onKeyDown?.(event);
        if (event.defaultPrevented || items.length === 0) return;
        const index = items.findIndex((item) => item.value === activeValue);
        let next: number;
        switch (event.key) {
          case "ArrowDown":
            next = (index + 1) % items.length;
            break;
          case "ArrowUp":
            next = (index - 1 + items.length) % items.length;
            break;
          case "Home":
            next = 0;
            break;
          case "End":
            next = items.length - 1;
            break;
          case " ":
          case "Enter":
            event.preventDefault();
            if (activeValue !== undefined) select(activeValue);
            return;
          default:
            return;
        }
        event.preventDefault();
        const item = items[next];
        if (item) {
          setActive(item.value);
          rows.current.get(item.value)?.focus();
        }
      }}
    >
      {items.map((item) => (
        // biome-ignore lint/a11y/useKeyWithClickEvents: parent listbox owns keyboard activation per APG.
        <ListOption
          key={item.value}
          ref={(row) => {
            if (row) rows.current.set(item.value, row);
            else rows.current.delete(item.value);
          }}
          aria-selected={selected === item.value}
          tabIndex={activeValue === item.value ? 0 : -1}
          data-highlighted={activeValue === item.value ? "" : undefined}
          data-selected={selected === item.value ? "" : undefined}
          className={`${LIST_ROW_CLASS} ${FOCUS_RING_INSET_CLASS}`}
          onFocus={() => setActive(item.value)}
          onClick={(event) => {
            event.currentTarget.focus();
            select(item.value);
          }}
        >
          <span className="inline-flex size-4 shrink-0 items-center justify-center">
            {selected === item.value && (
              <svg
                data-selected-mark=""
                aria-hidden="true"
                className="size-4"
                viewBox="0 0 16 16"
                fill="none"
                stroke="currentColor"
                strokeWidth="2"
              >
                <path d="m3 8 3 3 7-7" />
              </svg>
            )}
          </span>
          <span className="min-w-0 [overflow-wrap:anywhere]">{item.label}</span>
        </ListOption>
      ))}
    </Listbox>
  );
}
