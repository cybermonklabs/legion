import { Field, Icon, Input, ListboxAction } from "@legion/design/ui";
import {
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";

import { inputMethodKey } from "../hooks/inputMethodKey";
import { surfaceMutedHoverBg, textPrimaryOnSurface } from "../theme/classes";
import {
  borderDefault,
  focusVisibleRing,
  linkText,
  textMutedOnSurface,
} from "../theme/shell-classes";
import { FieldChoices } from "./FieldChoices";
import { FieldClear, useKeptFoot } from "./field-list";
import { type DayField, type FieldGroup, fieldValue, type MenuField } from "./field-menu";

const ROW = `grid w-full grid-cols-[88px_140px_16px] items-center gap-x-2 rounded-md px-2 text-left outline-none focus-visible:ring-2 ${focusVisibleRing} ${surfaceMutedHoverBg}`;

const OPEN_ROW = "bg-surface-muted";

const FIELD_ROW = "data-field-row";

interface ActedRow {
  readonly first: boolean;
  readonly row: HTMLElement;
  readonly rows: readonly HTMLElement[];
}

function rowsIn(root: HTMLElement | null): HTMLElement[] {
  return root === null ? [] : Array.from(root.querySelectorAll<HTMLElement>(`[${FIELD_ROW}]`));
}

function Face({
  children,
  label,
  value,
}: {
  readonly children: ReactNode;
  readonly label: string;
  readonly value: string | undefined;
}): ReactNode {
  return (
    <>
      <span className={`truncate text-xs ${textMutedOnSurface}`}>{label}</span>
      <span
        className={`truncate text-sm ${value === undefined ? textMutedOnSurface : `font-medium ${textPrimaryOnSurface}`}`}
        title={value}
      >
        {value ?? "Any"}
      </span>
      <span aria-hidden="true" className={`flex justify-center ${textMutedOnSurface}`}>
        {children}
      </span>
    </>
  );
}

function DayChoice({
  close,
  field,
  listId,
}: {
  readonly close: () => void;
  readonly field: DayField;
  readonly listId: string;
}): ReactNode {
  const input = useRef<HTMLInputElement>(null);
  const picked = field.day === "" ? 0 : 1;
  const drawsFoot = useKeptFoot(true, picked);
  useLayoutEffect(() => {
    input.current?.focus({ preventScroll: true });
  }, []);
  return (
    <div className="px-2 pt-1 pb-1" id={listId}>
      <Field label={field.label} labelHidden>
        <Input
          defaultValue={field.day}
          onChange={(event) => {
            const { value } = event.target;
            if (value === "" || Number(value.slice(0, 4)) >= 1000) field.onChange(value);
          }}
          onKeyDown={(event) => {
            if (event.key !== "Enter" || inputMethodKey(event)) return;
            event.preventDefault();
            close();
          }}
          ref={input}
          type="date"
        />
      </Field>
      {drawsFoot ? (
        <FieldClear
          disabled={false}
          label={field.label}
          onClickCapture={undefined}
          onPress={() => {
            if (input.current !== null) input.current.value = "";
            field.onChange("");
          }}
          picked={picked}
        />
      ) : null}
    </div>
  );
}

function FieldRow({
  field,
  listId,
  onActed,
  onToggle,
  onType,
  open,
  rowRefs,
}: {
  readonly field: MenuField;
  readonly listId: string;
  readonly onActed: (row: HTMLElement) => void;
  readonly onToggle: () => void;
  readonly onType: (key: string) => void;
  readonly open: boolean;
  readonly rowRefs: RefObject<Map<string, HTMLElement>>;
}): ReactNode {
  const keep = (element: HTMLElement | null) => {
    if (element === null) rowRefs.current.delete(field.id);
    else rowRefs.current.set(field.id, element);
  };
  const shown = fieldValue(field);
  if (field.kind === "link") {
    return (
      <Link
        aria-label={field.name ?? field.value}
        className={`${ROW} field-control`}
        data-field-row=""
        ref={keep}
        to={field.to}
      >
        <span />
        <span className={`truncate text-sm ${linkText}`}>{field.value}</span>
        <span aria-hidden="true" className={`flex justify-center ${linkText}`}>
          ↗
        </span>
      </Link>
    );
  }
  if (field.kind === "remove") {
    return (
      <ListboxAction
        aria-label={field.name ?? `Remove ${field.label}`}
        className={ROW}
        data-field-row=""
        onClick={(event) => {
          onActed(event.currentTarget);
          field.onRemove();
        }}
        ref={keep}
      >
        <Face label={field.label} value={shown}>
          ×
        </Face>
      </ListboxAction>
    );
  }
  return (
    <ListboxAction
      aria-controls={open ? listId : undefined}
      aria-expanded={open}
      aria-label={field.name ?? field.label}
      className={`${ROW} ${open ? OPEN_ROW : ""}`}
      data-field-row=""
      data-field={field.id}
      onClick={onToggle}
      onKeyDown={(event) => {
        if (open || inputMethodKey(event)) return;
        if (event.key === "ArrowRight") {
          event.preventDefault();
          onToggle();
          return;
        }
        const searchable = field.kind === "many" && field.searchLabel !== undefined;
        const letter = event.key.length === 1 && event.key !== " ";
        if (!searchable || !letter || event.altKey || event.ctrlKey || event.metaKey) return;
        event.preventDefault();
        onType(event.key);
      }}
      ref={keep}
    >
      <Face
        label={field.label}
        value={field.kind === "many" && shown === undefined ? field.none : shown}
      >
        <Icon name={open ? "chevron-up" : "chevron-down"} />
      </Face>
    </ListboxAction>
  );
}

export interface FieldMenuProps {
  readonly children?: ReactNode;
  readonly groups: readonly FieldGroup[];
}

const TOUCH_ROWS =
  "any-pointer-coarse:grid any-pointer-coarse:grid-cols-1 any-pointer-coarse:gap-2 any-pointer-coarse:pointer-fine:gap-4";

function GroupBox({
  children,
  heading,
  headingId,
  ruled,
}: {
  readonly children: ReactNode;
  readonly heading: string | undefined;
  readonly headingId: string;
  readonly ruled: boolean;
}): ReactNode {
  const className = ruled ? `mt-1 border-t pt-1 ${borderDefault}` : "";
  const rows = <div className={TOUCH_ROWS}>{children}</div>;
  if (heading === undefined) return <div className={className}>{rows}</div>;
  return (
    <fieldset aria-labelledby={headingId} className={`min-w-0 ${className}`}>
      <p
        className={`flex h-7 items-end px-2 pb-1 text-xs font-semibold ${textMutedOnSurface}`}
        id={headingId}
      >
        {heading}
      </p>
      {rows}
    </fieldset>
  );
}

export function FieldMenu({ children, groups }: FieldMenuProps): ReactNode {
  const id = useId();
  const root = useRef<HTMLDivElement>(null);
  const rowRefs = useRef(new Map<string, HTMLElement>());
  const [open, setOpen] = useState<string | undefined>(undefined);
  const [typed, setTyped] = useState<string | undefined>(undefined);
  const openNow = useRef(open);
  openNow.current = open;
  const closeField = () => {
    const was = openNow.current;
    setTyped(undefined);
    setOpen(undefined);
    if (was !== undefined) rowRefs.current.get(was)?.focus({ preventScroll: true });
  };
  const closeNow = useRef(closeField);
  closeNow.current = closeField;
  const acted = useRef<ActedRow | null>(null);
  const actOn = (row: HTMLElement, first: boolean) => {
    acted.current = { first, row, rows: rowsIn(root.current) };
  };
  useLayoutEffect(() => {
    const menu = root.current;
    const act = acted.current;
    if (menu === null || act === null) return;
    const rows = rowsIn(menu);
    const same =
      rows.length === act.rows.length && rows.every((row, index) => row === act.rows[index]);
    if (same && act.row.isConnected) return;
    acted.current = null;
    const held = document.activeElement;
    if (held !== null && held !== document.body && held !== act.row && held.isConnected) return;
    const standing = (row: HTMLElement) => row.isConnected && menu.contains(row);
    const at = act.rows.indexOf(act.row);
    const next = act.first
      ? rows[0]
      : (act.rows.slice(at + 1).find(standing) ?? act.rows.slice(0, at).reverse().find(standing));
    (next ?? menu.closest<HTMLElement>('[role="dialog"]') ?? menu).focus({ preventScroll: true });
  });
  const opened = open !== undefined;
  useEffect(() => {
    if (!opened) return;
    const closeOnEscape = (event: globalThis.KeyboardEvent) => {
      if (event.key !== "Escape" || inputMethodKey(event)) return;
      const { target } = event;
      if (!(target instanceof Node) || root.current?.contains(target) !== true) return;
      event.preventDefault();
      event.stopPropagation();
      closeNow.current();
    };
    window.addEventListener("keydown", closeOnEscape, true);
    return () => window.removeEventListener("keydown", closeOnEscape, true);
  }, [opened]);
  const walk = (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.defaultPrevented || inputMethodKey(event)) return;
    const { target } = event;
    if (event.key === "Tab" && event.shiftKey) {
      const was = openNow.current;
      const row = was === undefined ? undefined : rowRefs.current.get(was);
      const from = row?.parentElement;
      if (row === undefined || !(target instanceof Node) || row.contains(target)) return;
      if (from?.contains(target) !== true) return;
      const back = () => closeNow.current();
      row.addEventListener("focus", back, { once: true });
      setTimeout(() => row.removeEventListener("focus", back));
      return;
    }
    if (!(target instanceof HTMLElement) || !target.hasAttribute(FIELD_ROW)) return;
    const rows = rowsIn(root.current);
    const at = rows.indexOf(target);
    const next =
      event.key === "ArrowDown"
        ? rows[at + 1]
        : event.key === "ArrowUp"
          ? rows[at - 1]
          : event.key === "Home"
            ? rows[0]
            : event.key === "End"
              ? rows[rows.length - 1]
              : undefined;
    if (next === undefined) return;
    event.preventDefault();
    next.focus({ preventScroll: true });
  };
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the handler only moves the focus between the menu's own rows, each a button or a link of its own.
    <div
      className="flex flex-col"
      data-field-menu=""
      onKeyDown={walk}
      onPointerDown={() => {
        acted.current = null;
      }}
      ref={root}
    >
      {children}
      {groups.map((group, index) => {
        const headingId = `${id}-${group.id}`;
        return (
          <GroupBox
            heading={group.heading}
            headingId={headingId}
            key={group.id}
            ruled={index > 0 || children !== undefined}
          >
            {group.fields.map((field) => {
              const listId = `${id}-${field.id}-choices`;
              const isOpen = open === field.id;
              return (
                <div key={field.id}>
                  <FieldRow
                    field={field}
                    listId={listId}
                    onActed={(row) => actOn(row, false)}
                    onToggle={() => {
                      setTyped(undefined);
                      setOpen(isOpen ? undefined : field.id);
                    }}
                    onType={(key) => {
                      if (field.kind === "many") field.onQueryChange?.(key);
                      setTyped(key);
                      setOpen(field.id);
                    }}
                    open={isOpen}
                    rowRefs={rowRefs}
                  />
                  {isOpen && (field.kind === "many" || field.kind === "one") ? (
                    <FieldChoices close={closeField} field={field} listId={listId} typed={typed} />
                  ) : null}
                  {isOpen && field.kind === "day" ? (
                    <DayChoice close={closeField} field={field} listId={listId} />
                  ) : null}
                </div>
              );
            })}
            {group.foot === undefined ? null : (
              <div className={`mt-1 border-t pt-1 ${borderDefault}`}>
                <ListboxAction
                  className={`${ROW} text-sm ${textMutedOnSurface}`}
                  data-field-row=""
                  onClick={(event) => {
                    actOn(event.currentTarget, true);
                    setOpen(undefined);
                    group.foot?.onPress();
                  }}
                >
                  <span className="col-span-3">{group.foot.label}</span>
                </ListboxAction>
              </div>
            )}
          </GroupBox>
        );
      })}
    </div>
  );
}
