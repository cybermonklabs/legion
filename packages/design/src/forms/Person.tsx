import { Tooltip } from "../ui/Tooltip";
import { useTooltipsOn } from "../ui/TooltipsOff";
import { Kind } from "./Kind";
import { Link } from "./Link";
import { Status } from "./Status";
import type { PersonValue, StatusValue } from "./types";

const AGENT_KIND = { kind: "agent", word: "Agent" };
const WRAP_NAME = "max-w-full [overflow-wrap:anywhere]";

function Avatar({
  value,
  name,
  lead,
}: {
  readonly value: PersonValue;
  readonly name: string | undefined;
  readonly lead: boolean;
}) {
  const agent = name !== undefined && value.kind === "agent";
  const photo = name !== undefined && !agent ? value.avatarUrl : undefined;
  return (
    <span
      aria-hidden="true"
      className={`inline-flex shrink-0 items-center justify-center overflow-hidden bg-surface-hover font-semibold text-text-muted ${lead ? "size-9 text-sm" : "size-5 text-xs"} ${agent ? "rounded-md" : "rounded-full"}`}
    >
      {photo ? (
        <img alt="" className="size-full object-cover" src={photo} />
      ) : agent && lead ? (
        <Kind markOnly value={AGENT_KIND} />
      ) : (
        (name?.slice(0, 1).toUpperCase() ?? "?")
      )}
    </span>
  );
}

/** The compact row's 36 px lead; the row or its byline supplies the writer's name. */
export function PersonAvatar({ value }: { readonly value: PersonValue }) {
  const name = value.kind === "unknown" ? undefined : value.name?.trim() || undefined;
  return <Avatar lead name={name} value={value} />;
}

function LiveMark({
  status,
  description,
}: {
  readonly status: StatusValue;
  readonly description: string | undefined;
}) {
  if (description === undefined) return <Status value={status} />;
  return (
    <Tooltip label={description}>
      {/* biome-ignore lint/a11y/noNoninteractiveTabindex: The named live mark keeps its keyboard stop so readers can reach its status description. */}
      <span
        aria-label={description}
        className="inline-flex"
        data-design-focus=""
        role="img"
        tabIndex={0}
      >
        <span aria-hidden="true">
          <Status value={status} />
        </span>
      </span>
    </Tooltip>
  );
}

export interface PersonProps {
  readonly value: PersonValue;
  readonly className?: string;
  readonly prefix?: string;
  readonly suffix?: string;
  readonly avatar?: boolean;
  readonly truncate?: boolean;
}

/** The writer's avatar, live state, name and attribution. The name itself links to the profile. */
export function Person({ value, className, prefix, suffix, avatar = true, truncate = false }: PersonProps) {
  const tooltips = useTooltipsOn();
  const name = value.kind === "unknown" ? undefined : value.name?.trim() || undefined;
  const word = name ?? "Author unknown";
  const href = name === undefined ? undefined : value.href;
  const nameClass = truncate ? "block truncate" : WRAP_NAME;
  return (
    <span
      {...value.containerDataAttributes}
      className={`inline-flex min-w-0 max-w-full items-center gap-1 text-xs text-text-muted ${className ?? ""}`}
    >
      {avatar ? <Avatar lead={false} name={name} value={value} /> : null}
      <span className={`min-w-0 ${WRAP_NAME}`}>
        {prefix}
        {value.status === undefined ? null : (
          <>
            <LiveMark status={value.status} description={value.statusDescription} />{" "}
          </>
        )}
        <Tooltip label={value.tooltip ?? word}>
          {href === undefined ? (
            // biome-ignore lint/a11y/noNoninteractiveTabindex: The full unlinked name is still reachable when the byline clips it.
            <span
              {...value.dataAttributes}
              className={nameClass}
              data-design-focus=""
              tabIndex={tooltips ? 0 : undefined}
            >
              {word}
            </span>
          ) : (
            <Link
              {...value.dataAttributes}
              className={nameClass}
              href={href}
              onClick={value.onNavigate}
            >
              {word}
            </Link>
          )}
        </Tooltip>
        {value.attribution === undefined ? null : (
          <>
            {" "}
            <span {...value.attribution.dataAttributes}>{value.attribution.text}</span>
          </>
        )}
        {suffix}
      </span>
    </span>
  );
}
