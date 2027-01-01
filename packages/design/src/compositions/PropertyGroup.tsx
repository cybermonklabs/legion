import { type ReactNode, useId } from "react";
import { CollapsibleTrigger } from "../ui/Collapsible";

export interface PropertyGroupFold {
  readonly open: boolean;
  readonly onOpenChange: (open: boolean) => void;
}

export interface PropertyGroupProps {
  readonly title: string;
  readonly children: ReactNode;
  readonly fold?: PropertyGroupFold;
  readonly id?: string;
  readonly marks?: Readonly<Record<`data-${string}`, string>>;
}

export interface PropertyProps {
  readonly label: string;
  readonly children: ReactNode;
  readonly labelShown?: boolean;
  readonly marks?: Readonly<Record<`data-${string}`, string>>;
}

// From 1280 px a control keeps the height of its line by touch too, and its press area of 44 px goes
// 12 px past it, so the first and the last line of a row stand 12 px from the next row.
const ROW =
  "grid min-h-9 min-w-0 grid-cols-1 content-center items-baseline gap-2 py-1 md:min-h-7 any-pointer-coarse:min-h-11 xl:any-pointer-coarse:py-3 @2xs/property-group:grid-cols-[7.8125rem_minmax(0,1fr)]";

const LONE_ROW =
  "flex min-h-9 min-w-0 flex-col justify-center py-1 md:min-h-7 any-pointer-coarse:min-h-11";

export function PropertyGroup({ children, fold, id, marks, title }: PropertyGroupProps) {
  const heading = useId();
  const list = useId();
  return (
    <section
      {...marks}
      aria-labelledby={heading}
      className="@container/property-group flex min-w-0 flex-col gap-1"
      id={id}
    >
      <h2
        className="flex min-h-9 min-w-0 items-center text-xs font-semibold text-text md:min-h-7"
        id={heading}
      >
        {fold === undefined ? (
          title
        ) : (
          <CollapsibleTrigger
            controls={list}
            label={title}
            onOpenChange={fold.onOpenChange}
            open={fold.open}
            variant="property"
          />
        )}
      </h2>
      <dl className="flex min-w-0 flex-col" hidden={fold !== undefined && !fold.open} id={list}>
        {children}
      </dl>
    </section>
  );
}

export function Property({ children, label, labelShown = true, marks }: PropertyProps) {
  return (
    <div {...marks} className={labelShown ? ROW : LONE_ROW}>
      <dt className={labelShown ? "min-w-0 text-xs wrap-break-word text-text-muted" : "sr-only"}>
        {label}
      </dt>
      <dd className="min-w-0 text-sm wrap-anywhere text-text">{children}</dd>
    </div>
  );
}
