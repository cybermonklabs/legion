import { Tooltip } from "../ui/Tooltip";
import { useTooltipsOn } from "../ui/TooltipsOff";
import { Link } from "./Link";
import { PersonAvatar, personName } from "./PersonAvatar";
import { Sign } from "./Sign";
import { Status } from "./Status";
import type { PersonValue, StatusValue } from "./types";

const WRAP_NAME = "max-w-full [overflow-wrap:anywhere]";

type AuthorName = "agent" | "person" | "unknown";

const SIGN_NAMES = {
  agent: "Written by an agent",
  person: "Written by a person",
  unknown: "Written by an author nobody recorded",
} as const satisfies Readonly<Record<AuthorName, string>>;

function AuthorSign({ author }: { readonly author: AuthorName }) {
  return (
    <Sign
      className="size-3 shrink-0 self-center"
      name={SIGN_NAMES[author]}
      sign={`author-${author}`}
    />
  );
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
      <span
        aria-label={description}
        className="inline-flex"
        data-design-focus=""
        role="img"
        // biome-ignore lint/a11y/noNoninteractiveTabindex: Keyboard users need this stop to open the live status tooltip.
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
  readonly prefix?: string;
  readonly suffix?: string;
  readonly mark?: "avatar" | "sign" | "none";
  readonly truncate?: boolean;
}

export function Person({ value, prefix, suffix, mark = "avatar", truncate = false }: PersonProps) {
  const tooltips = useTooltipsOn();
  const name = personName(value);
  const word = name ?? "Author unknown";
  const href = name === undefined ? undefined : value.href;
  const nameClass = `${truncate ? "block truncate" : WRAP_NAME} ${value.reader ? "font-semibold text-page-ink" : ""}`;
  const author = name === undefined ? "unknown" : value.kind === "person" ? "person" : "agent";
  const drawn =
    href === undefined ? (
      <span
        {...value.dataAttributes}
        className={nameClass}
        {...(tooltips ? { "data-design-focus": "", tabIndex: 0 } : {})}
      >
        {word}
      </span>
    ) : (
      <Link {...value.dataAttributes} className={nameClass} href={href} onClick={value.onNavigate}>
        {word}
      </Link>
    );
  return (
    <span
      {...value.containerDataAttributes}
      className={`inline-flex min-w-0 max-w-full gap-1 ${mark === "sign" ? "items-baseline" : "items-center"}`}
    >
      {mark === "avatar" ? <PersonAvatar value={value} /> : null}
      {mark === "sign" ? <AuthorSign author={author} /> : null}
      <span className={`min-w-0 ${WRAP_NAME}`}>
        {prefix}
        {value.status === undefined ? null : (
          <>
            <LiveMark status={value.status} description={value.statusDescription} />{" "}
          </>
        )}
        {tooltips || value.tooltip !== undefined ? (
          <Tooltip label={value.tooltip ?? word}>{drawn}</Tooltip>
        ) : (
          drawn
        )}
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
