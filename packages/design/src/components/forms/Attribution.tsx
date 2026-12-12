import { Person } from "./Person";
import { Time } from "./Time";
import type { PersonValue, TimeValue } from "./types";

export interface AttributionProps {
  person: PersonValue;
  time: TimeValue;
  prefix?: string;
  className?: string;
}

/** Prefix, person, separator and time form one line of attribution, not a card header. */
export function Attribution({ person, time, prefix, className }: AttributionProps) {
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
