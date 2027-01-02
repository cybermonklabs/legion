import type { ComponentPropsWithRef, MouseEvent, ReactNode, Ref } from "react";
import { Icon } from "./Icon";
import { usePaletteMark } from "./PaletteScope";

const TOUCH_ROOM =
  "any-pointer-coarse:grid any-pointer-coarse:grid-cols-1 any-pointer-coarse:gap-2 any-pointer-coarse:pt-2 any-pointer-coarse:pb-1 any-pointer-coarse:pointer-fine:gap-4 any-pointer-coarse:pointer-fine:pt-4 any-pointer-coarse:pointer-fine:pb-2";

export type ListboxProps = Omit<
  ComponentPropsWithRef<"div">,
  "role" | "aria-multiselectable" | "onMouseDown"
> & {
  readonly grouped?: boolean;
  readonly multiple?: boolean;
};

const keepFocus = (event: MouseEvent) => event.preventDefault();

export function Listbox({
  className = "",
  grouped = false,
  multiple = false,
  tabIndex = -1,
  ...props
}: ListboxProps) {
  return (
    <div
      {...props}
      aria-multiselectable={multiple ? "true" : undefined}
      className={grouped ? className : `${TOUCH_ROOM} ${className}`}
      onMouseDown={keepFocus}
      role="listbox"
      tabIndex={tabIndex}
    />
  );
}

export type ListboxGroupProps = Omit<ComponentPropsWithRef<"fieldset">, "className">;

export function ListboxGroup(props: ListboxGroupProps) {
  return <fieldset {...props} className={`min-w-0 p-1 ${TOUCH_ROOM}`} />;
}

export type ListboxSearchProps = Omit<
  ComponentPropsWithRef<"input">,
  "aria-autocomplete" | "aria-expanded" | "className" | "role" | "type"
> & {
  readonly "aria-controls": string;
  readonly "aria-label": string;
};

const SEARCH =
  "block min-h-7! w-full rounded-md border border-border-strong bg-bg px-2 text-sm text-text placeholder:text-empty-state focus-visible:-outline-offset-1 any-pointer-fine:text-sm! pointer-coarse:min-h-9!";

export function ListboxSearch(props: ListboxSearchProps) {
  return (
    <input
      {...props}
      {...usePaletteMark()}
      aria-autocomplete="list"
      aria-expanded="true"
      className={SEARCH}
      data-design-focus=""
      role="combobox"
      type="search"
    />
  );
}

const HEAD_STUCK = "sticky -top-1 z-(--layer-popup) bg-surface";

const HEAD_IN_POPUP = `${HEAD_STUCK} -mx-1 -mt-1 px-1`;

export function ListboxHead({
  children,
  htmlFor,
  inline = false,
  ref,
}: {
  readonly children: ReactNode;
  readonly htmlFor: string;
  readonly inline?: boolean;
  readonly ref?: Ref<HTMLLabelElement>;
}) {
  return (
    <label
      {...usePaletteMark()}
      className={`block py-1 any-pointer-coarse:pointer-fine:py-2 ${inline ? HEAD_STUCK : HEAD_IN_POPUP}`}
      htmlFor={htmlFor}
      ref={ref}
    >
      {children}
    </label>
  );
}

export function ListboxNote({
  children,
  failed = false,
  id,
}: {
  readonly children: ReactNode;
  readonly failed?: boolean;
  readonly id?: string;
}) {
  return (
    <p
      {...usePaletteMark()}
      className={`py-1 pr-2 pl-8 text-sm ${failed ? "text-danger" : "text-text-muted"}`}
      id={id}
      role={failed ? "alert" : undefined}
    >
      {children}
    </p>
  );
}

export function ListboxStatus({ children }: { readonly children: string | undefined }) {
  return (
    <div role="status">{children === undefined ? null : <ListboxNote>{children}</ListboxNote>}</div>
  );
}

export type ListboxMark = "check" | "box" | "plus";

export type ListboxOptionProps = Omit<
  ComponentPropsWithRef<"button">,
  "aria-selected" | "children" | "className" | "role" | "type"
> & {
  readonly active: boolean;
  readonly children: ReactNode;
  readonly detail?: string;
  readonly mark: ListboxMark;
  readonly selected: boolean;
  readonly shortcut?: string;
};

const OPTION =
  "group/option flex w-full items-center gap-2 rounded-md px-2 py-1 text-left text-sm text-text hover:bg-surface-hover data-[active]:bg-surface-hover data-[active]:ring-1 data-[active]:ring-focus data-[active]:ring-inset forced-colors:data-[active]:outline forced-colors:data-[active]:-outline-offset-1 aria-disabled:cursor-default aria-disabled:text-text-disabled";

const ROW =
  "relative isolate min-h-7! pointer-coarse:min-h-9! any-pointer-coarse:after:absolute any-pointer-coarse:after:inset-x-0 any-pointer-coarse:after:inset-y-[min(0px,calc(50%_-_22px))] any-pointer-coarse:after:-z-1";

export type ListboxRowProps = Omit<
  ComponentPropsWithRef<"div">,
  "aria-selected" | "role" | "tabIndex"
> & {
  readonly active: boolean;
};

export function ListboxRow({ active, className, ...props }: ListboxRowProps) {
  return (
    <div
      {...props}
      aria-selected={active}
      className={`${ROW} ${className ?? `${OPTION} cursor-pointer`}`}
      data-active={active ? "" : undefined}
      data-design-focus=""
      role="option"
      tabIndex={-1}
    />
  );
}

export type ListboxActionProps = Omit<ComponentPropsWithRef<"button">, "children" | "type"> & {
  readonly afterMark?: boolean;
  readonly children: ReactNode;
};

export function ListboxAction({
  afterMark = false,
  children,
  className,
  ...props
}: ListboxActionProps) {
  return (
    <button
      {...props}
      {...usePaletteMark()}
      className={`${ROW} ${className ?? OPTION}`}
      data-design-focus=""
      type="button"
    >
      {afterMark ? <span className="w-4 shrink-0" /> : null}
      {children}
    </button>
  );
}

const FOOT =
  "sticky -bottom-1 -mx-1 -mb-1 border-t border-border bg-surface p-1 any-pointer-coarse:pointer-fine:py-2";

export function ListboxFoot({
  children,
  ref,
}: {
  readonly children: ReactNode;
  readonly ref?: Ref<HTMLDivElement>;
}) {
  return (
    <div {...usePaletteMark()} className={FOOT} ref={ref}>
      {children}
    </div>
  );
}

function markClass(mark: ListboxMark, selected: boolean): string {
  if (mark !== "box") return "w-4 shrink-0 text-center text-accent";
  return `grid size-4 shrink-0 place-items-center rounded-xs border [&>svg]:-m-px ${
    selected ? "border-primary bg-primary text-on-primary" : "border-border-choice"
  }`;
}

export function ListboxOption({
  active,
  children,
  detail,
  mark,
  selected,
  shortcut,
  ...props
}: ListboxOptionProps) {
  const palette = usePaletteMark();
  return (
    <button
      {...props}
      {...palette}
      aria-keyshortcuts={shortcut ?? props["aria-keyshortcuts"]}
      aria-selected={selected}
      className={`${ROW} ${OPTION}`}
      data-active={active ? "" : undefined}
      data-design-focus=""
      role="option"
      type="button"
    >
      <span {...palette} aria-hidden="true" className={markClass(mark, selected)}>
        {mark === "plus" ? "+" : selected ? <Icon name="check" /> : ""}
      </span>
      {children}
      {detail === undefined && shortcut === undefined ? null : (
        <span {...palette} className="ml-auto shrink-0 text-xs tabular-nums text-text-muted">
          {detail}
          {shortcut === undefined ? null : (
            <span aria-hidden="true" className={detail === undefined ? undefined : "ml-2"}>
              {shortcut}
            </span>
          )}
        </span>
      )}
    </button>
  );
}
