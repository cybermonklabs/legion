import { useTooltips } from "../surface";
import { Tooltip } from "../Tooltip";
import { Link } from "./Link";
import { Status } from "./Status";
import type { PersonValue } from "./types";

export interface PersonProps {
  value: PersonValue;
  className?: string;
  prefix?: string;
  suffix?: string;
  /** A text-only byline omits the avatar but keeps its name, link and live state. */
  avatar?: boolean;
}

/** Avatar, wrapping name and optional live mark, in that order; absent attribution stays explicit. */
export function Person({ value, className, prefix, suffix, avatar = true }: PersonProps) {
  const tooltips = useTooltips();
  const missing = value.kind === "unknown" || !value.name?.trim();
  const name = missing ? "Author unknown" : value.name?.trim();
  const agent = !missing && value.kind === "agent";
  const photo = !missing && !agent && value.avatarUrl;
  const linked = value.href !== undefined && !missing;
  const inlineSuffix = !linked && value.attribution === undefined ? suffix : undefined;
  return (
    <Tooltip content={value.tooltip}>
      <span
        {...value.containerDataAttributes}
        className={[
          "inline-flex min-w-0 max-w-full items-center gap-1 type-meta text-text-muted",
          className,
        ]
          .filter(Boolean)
          .join(" ")}
      >
        {avatar ? (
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
        ) : null}
        <span className="min-w-0 [overflow-wrap:anywhere]">
          {prefix}
          {linked ? (
            <Link
              {...value.dataAttributes}
              className="max-w-full [overflow-wrap:anywhere]"
              href={value.href}
              onClick={value.onNavigate}
            >
              {name}
            </Link>
          ) : (
            <span {...value.dataAttributes} className="max-w-full [overflow-wrap:anywhere]">
              {name}
              {inlineSuffix}
            </span>
          )}
          {value.status && (
            <Tooltip content={value.statusDescription}>
              {!tooltips && value.statusDescription !== undefined ? (
                // biome-ignore lint/a11y/noNoninteractiveTabindex: The named live-status mark keeps its keyboard stop so readers can reach its state description.
                <span aria-label={value.statusDescription} role="img" tabIndex={0}>
                  <span aria-hidden="true">
                    <Status value={value.status} compact />
                  </span>
                </span>
              ) : (
                <span tabIndex={value.statusDescription === undefined ? undefined : 0}>
                  <Status value={value.status} compact />
                </span>
              )}
            </Tooltip>
          )}
          {value.attribution !== undefined && (
            <span
              {...value.attribution.dataAttributes}
              className="max-w-full [overflow-wrap:anywhere]"
            >
              {value.attribution.text}
            </span>
          )}
          {inlineSuffix === undefined ? suffix : null}
        </span>
      </span>
    </Tooltip>
  );
}
