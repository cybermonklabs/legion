import {
  createContext,
  type HTMLAttributes,
  type ReactNode,
  type TdHTMLAttributes,
  type ThHTMLAttributes,
  useCallback,
  useContext,
  useMemo,
  useRef,
} from "react";

import { successText, textPrimaryOnSurface } from "../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  surfaceBg,
  surfaceMutedBg,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../theme/shell-classes";
import { CONTROL } from "./control-names";
import { useNamedScrollers } from "./scroll-box-names";
import { useScrollEnds } from "./useScrollEnds";

interface TableRecipe {
  readonly body: string;
  readonly cell: string;
  readonly empty: string;
  readonly head: string;
  readonly headCell: string;
  readonly row: string;
  readonly stickyHead: string;
  readonly table: string;
  readonly wrapper: string;
}

export type TableDensity = "comfortable" | "compact" | "dense" | "snug";

const RECIPE: Record<TableDensity, TableRecipe> = {
  comfortable: {
    body: "",
    cell: "px-4 py-3",
    empty: `px-4 py-5 ${textMutedOnSurface}`,
    head: `border-b ${surfaceMutedBg} ${borderDefault} ${textSecondaryOnSurface}`,
    headCell: "px-4 py-3 font-semibold",
    row: `border-b last:border-0 ${borderDefault}`,
    stickyHead: "sticky top-0",
    table: "w-full text-left text-sm",
    wrapper: `relative overflow-x-auto rounded-xl border ${card}`,
  },
  compact: {
    body: textSecondaryOnSurface,
    cell: "px-2 py-1",
    empty: `px-2 py-1 ${textMutedOnSurface}`,
    head: textMutedOnSurface,
    headCell: "px-2 py-1 font-normal",
    row: `border-t ${borderDefault}`,
    stickyHead: `sticky top-0 ${surfaceBg}`,
    table: "w-full text-xs tabular-nums",
    wrapper: "relative overflow-x-auto",
  },
  dense: {
    body: "",
    cell: "px-1.5 py-1.5",
    empty: `px-1.5 py-1.5 ${textMutedOnSurface}`,
    head: `border-b ${surfaceMutedBg} ${borderDefault} ${textSecondaryOnSurface}`,
    headCell: "px-1.5 py-1.5 font-semibold whitespace-nowrap",
    row: `border-b last:border-0 ${borderDefault}`,
    stickyHead: "sticky top-0",
    table: "w-full text-left text-xs",
    wrapper: "relative overflow-x-auto",
  },
  snug: {
    body: "",
    cell: "px-2 first:pl-3 last:pr-3",
    empty: `h-11 px-3 ${textMutedOnSurface}`,
    head: `border-b ${surfaceMutedBg} ${borderDefault} ${textSecondaryOnSurface}`,
    headCell: "h-9 px-2 font-semibold whitespace-nowrap first:pl-3 last:pr-3",
    row: `h-11 border-b last:border-0 ${borderDefault}`,
    stickyHead: "sticky top-0",
    table: "w-full text-left text-sm",
    wrapper: `relative overflow-x-auto rounded-xl border ${card}`,
  },
};

export type TableTone = "danger" | "default" | "muted" | "primary" | "secondary" | "success";

const TONE: Record<TableTone, string> = {
  danger: dangerText,
  default: "",
  muted: textMutedOnSurface,
  primary: textPrimaryOnSurface,
  secondary: textSecondaryOnSurface,
  success: successText,
};

export type TableWeight = "medium" | "normal" | "semibold";

const WEIGHT: Record<TableWeight, string> = {
  medium: "font-medium",
  normal: "",
  semibold: "font-semibold",
};

export type TableAlign = "left" | "right";

const ALIGN: Record<TableAlign, string> = { left: "text-left", right: "text-right" };

export type TableWrap = "nowrap" | "text" | "words";

const WRAP: Record<TableWrap, string> = {
  nowrap: "whitespace-nowrap",
  text: "",
  words: "break-words",
};

function joined(...parts: readonly string[]): string {
  return parts.filter((part) => part !== "").join(" ");
}

interface TableStyle {
  readonly size: TableDensity;
  readonly stickyHead: boolean;
}

const TableStyleContext = createContext<TableStyle>({ size: "comfortable", stickyHead: false });

export interface TableShellProps {
  readonly children: ReactNode;
  readonly className?: string;
  readonly label: string;
  readonly size?: TableDensity;
  readonly stickyHead?: boolean;
  readonly fadeTrailing?: boolean;
  readonly holdsControls?: boolean;
}

export function TableShell({
  children,
  className,
  fadeTrailing = false,
  holdsControls = false,
  label,
  size = "comfortable",
  stickyHead = false,
}: TableShellProps): ReactNode {
  const recipe = RECIPE[size];
  const style = useMemo(() => ({ size, stickyHead }), [size, stickyHead]);
  const ends = useScrollEnds();
  const box = useRef<HTMLDivElement | null>(null);
  const attach = useCallback(
    (node: HTMLDivElement | null) => {
      box.current = node;
      if (fadeTrailing) ends.ref(node);
    },
    [ends.ref, fadeTrailing]
  );
  useNamedScrollers(box, { enabled: !holdsControls, selfOnly: true });
  return (
    <div
      className={joined(recipe.wrapper, className ?? "", fadeTrailing ? ends.fade : "")}
      data-control={CONTROL.tableShell}
      ref={attach}
      tabIndex={holdsControls ? -1 : undefined}
    >
      <table aria-label={label} className={recipe.table}>
        <TableStyleContext value={style}>{children}</TableStyleContext>
      </table>
    </div>
  );
}

export interface TableHeadProps {
  readonly children: ReactNode;
}

export function TableHead({ children }: TableHeadProps): ReactNode {
  const { size, stickyHead } = useContext(TableStyleContext);
  const recipe = RECIPE[size];
  return (
    <thead className={stickyHead ? `${recipe.stickyHead} ${recipe.head}` : recipe.head}>
      <tr>{children}</tr>
    </thead>
  );
}

export interface TableHeadCellProps
  extends Omit<ThHTMLAttributes<HTMLTableCellElement>, "className"> {
  readonly align?: TableAlign;
}

export function TableHeadCell({
  align = "left",
  children,
  scope = "col",
  ...rest
}: TableHeadCellProps): ReactNode {
  const { size } = useContext(TableStyleContext);
  return (
    <th className={joined(RECIPE[size].headCell, ALIGN[align])} scope={scope} {...rest}>
      {children}
    </th>
  );
}

export interface TableBodyProps {
  readonly children: ReactNode;
}

export function TableBody({ children }: TableBodyProps): ReactNode {
  const { size } = useContext(TableStyleContext);
  const body = RECIPE[size].body;
  return <tbody className={body === "" ? undefined : body}>{children}</tbody>;
}

export interface TableRowProps extends Omit<HTMLAttributes<HTMLTableRowElement>, "className"> {
  readonly tone?: TableTone;
}

export function TableRow({ children, tone = "default", ...rest }: TableRowProps): ReactNode {
  const { size } = useContext(TableStyleContext);
  return (
    <tr className={joined(RECIPE[size].row, TONE[tone])} {...rest}>
      {children}
    </tr>
  );
}

export interface TableCellProps extends Omit<TdHTMLAttributes<HTMLTableCellElement>, "className"> {
  readonly align?: TableAlign;
  readonly wrap?: TableWrap;
  readonly top?: boolean;
  readonly tabular?: boolean;
  readonly mono?: boolean;
  readonly tone?: TableTone;
  readonly weight?: TableWeight;
}

export function TableCell({
  align = "left",
  children,
  mono = false,
  tabular = false,
  tone = "default",
  top = false,
  weight = "normal",
  wrap = "text",
  ...rest
}: TableCellProps): ReactNode {
  const { size } = useContext(TableStyleContext);
  return (
    <td
      className={joined(
        RECIPE[size].cell,
        ALIGN[align],
        mono ? "font-mono" : "",
        WEIGHT[weight],
        TONE[tone],
        WRAP[wrap],
        top ? "align-top" : "",
        tabular ? "tabular-nums" : ""
      )}
      {...rest}
    >
      {children}
    </td>
  );
}

export interface TableEmptyProps {
  readonly children: ReactNode;
  readonly colSpan: number;
}

export function TableEmpty({ children, colSpan }: TableEmptyProps): ReactNode {
  const { size } = useContext(TableStyleContext);
  return (
    <tr>
      <td className={RECIPE[size].empty} colSpan={colSpan}>
        {children}
      </td>
    </tr>
  );
}
