import { Link } from "./Link";
import { Status } from "./Status";
import type { PersonValue } from "./types";

export interface PersonProps {
  value: PersonValue;
  className?: string;
}

/** Avatar, name and optional live mark, in that order; absent attribution stays explicit. */
export function Person({ value, className }: PersonProps) {
  const missing = value.kind === "unknown" || !value.name?.trim();
  const name = missing ? "Author unknown" : value.name?.trim();
  const agent = !missing && value.kind === "agent";
  const photo = !missing && !agent && value.avatarUrl;
  return (
    <span
      className={["inline-flex items-center gap-1 type-meta text-text-muted", className]
        .filter(Boolean)
        .join(" ")}
    >
      <span
        aria-hidden="true"
        className={[
          "inline-flex size-[var(--size-avatar)] shrink-0 items-center justify-center overflow-hidden bg-surface type-meta font-semibold text-text-muted",
          agent ? "rounded-control" : "rounded-full",
        ].join(" ")}
      >
        {photo ? (
          <img src={photo} alt="" className="size-full object-cover" />
        ) : missing ? (
          "?"
        ) : (
          name?.slice(0, 1).toUpperCase()
        )}
      </span>
      {value.href !== undefined && !missing ? (
        <Link {...value.dataAttributes} href={value.href}>
          {name}
        </Link>
      ) : (
        <span {...value.dataAttributes}>{name}</span>
      )}
      {value.status && <Status value={value.status} compact />}
    </span>
  );
}
