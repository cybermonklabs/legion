import type { ComponentPropsWithoutRef, ReactNode } from "react";
import { Person } from "./Person";
import { Time } from "./Time";
import type { PersonValue, TimeValue } from "./types";

export type AttributionProps =
  | {
      person: PersonValue;
      time: TimeValue;
      prefix?: string;
      className?: string;
      children?: never;
    }
  | ({
      children: ReactNode;
      className?: string;
      person?: never;
      time?: never;
      prefix?: never;
    } & Omit<ComponentPropsWithoutRef<"span">, "children" | "className">);

/** Prefix, person, separator and time form one line of attribution, not a card header. */
export function Attribution(props: AttributionProps) {
  if (props.person === undefined) {
    const { children, className, person: _person, time: _time, prefix: _prefix, ...rest } = props;
    return (
      <span {...rest} className={className}>
        {children}
      </span>
    );
  }
  const { person, time, prefix, className } = props;
  return (
    <span
      className={[
        "inline-flex items-center gap-1 whitespace-nowrap type-meta text-text-muted",
        className,
      ]
        .filter(Boolean)
        .join(" ")}
    >
      {prefix && <span>{prefix}</span>}
      <Person value={person} />
      <span aria-hidden="true">·</span>
      <Time value={time} />
    </span>
  );
}
