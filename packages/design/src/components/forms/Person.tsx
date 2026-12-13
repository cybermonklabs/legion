import { PanelRootTrigger } from "../PanelTrigger";
import { FOCUS_RING_CLASS } from "../recipes";
import { useTooltips } from "../surface";
import { Tooltip } from "../Tooltip";
import { Link } from "./Link";
import { Status } from "./Status";
import type { PersonValue } from "./types";

/** A name that opens a panel (`PersonValue.disclosure`): the muted name a reader acts on, with
 *  its chevron, shrinking and wrapping with the name. */
const DISCLOSURE_CLASS = `inline-flex min-w-0 max-w-full items-center gap-1 rounded-control text-start text-text-muted hover:text-text ${FOCUS_RING_CLASS}`;

export interface PersonProps {
  value: PersonValue;
  className?: string;
  prefix?: string;
  suffix?: string;
  /** A text-only byline omits the avatar but keeps its name, link and live state. */
  avatar?: boolean;
}

/** Avatar, live mark, wrapping name and attribution, in that order: an agent reads as its state
 *  mark, its name and its attribution, as every agent of the app reads, and a person, who has no
 *  live mark, as its avatar and name; absent attribution stays explicit. The person's tooltip is
 *  its name's own, after the mark's. A name that opens a panel is that panel's trigger, and the
 *  person's destination is then the arrow after the attribution. */
export function Person({ value, className, prefix, suffix, avatar = true }: PersonProps) {
  const tooltips = useTooltips();
  const missing = value.kind === "unknown" || !value.name?.trim();
  const name = missing ? "Author unknown" : value.name?.trim();
  const agent = !missing && value.kind === "agent";
  const photo = !missing && !agent && value.avatarUrl;
  const disclosure = missing ? undefined : value.disclosure;
  const linked = value.href !== undefined && !missing && disclosure === undefined;
  const inlineSuffix =
    !linked && disclosure === undefined && value.attribution === undefined ? suffix : undefined;
  const hrefLabel = value.href === undefined ? undefined : disclosure?.hrefLabel;
  const liveMark = value.status && (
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
  );
  return (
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
        // The initial is the name's own first letter, so it carries the name's marks.
        <span
          {...value.dataAttributes}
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
        {liveMark}
        {disclosure !== undefined ? (
          <PanelRootTrigger
            appearance={{ kind: "class", className: DISCLOSURE_CLASS }}
            chevron
            tooltip={value.tooltip}
          >
            <span {...value.dataAttributes} className="min-w-0 max-w-full [overflow-wrap:anywhere]">
              {name}
            </span>
          </PanelRootTrigger>
        ) : linked ? (
          <Tooltip content={value.tooltip}>
            <Link
              {...value.dataAttributes}
              className="max-w-full [overflow-wrap:anywhere]"
              href={value.href}
              onClick={value.onNavigate}
            >
              {name}
            </Link>
          </Tooltip>
        ) : (
          <Tooltip content={value.tooltip}>
            <span {...value.dataAttributes} className="max-w-full [overflow-wrap:anywhere]">
              <span data-person-part="name">{name}</span>
              {inlineSuffix === undefined ? null : (
                <span data-person-part="inline-suffix">{inlineSuffix}</span>
              )}
            </span>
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
        {hrefLabel === undefined ? null : (
          <Tooltip content={hrefLabel}>
            <Link
              aria-label={hrefLabel}
              className="px-1"
              href={value.href}
              onClick={value.onNavigate}
            >
              <span aria-hidden="true">↗</span>
            </Link>
          </Tooltip>
        )}
        {inlineSuffix === undefined ? suffix : null}
      </span>
    </span>
  );
}
