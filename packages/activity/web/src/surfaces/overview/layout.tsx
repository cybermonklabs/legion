import { EmptyState } from "@legion/design/compositions";
import { Button, Popover, PopoverPopup, PopoverTrigger } from "@legion/design/ui";
import { type FormEvent, type ReactNode, useState } from "react";
import type { Coverage } from "../../../../shared/contract";
import { checkpointFromInput, formatUtc, formatUtcFull, formatUtcTime, pageGaps } from "./present";

const number = new Intl.NumberFormat("en-GB");
export const formatCount = (value: number) => number.format(value);
/** A count and its noun, in the singular for one: "1 issue", "2 issues". */
export const countOf = (value: number, one: string, many: string) =>
  `${formatCount(value)} ${value === 1 ? one : many}`;

/** A UTC time to the minute; its title gives the time to the second. */
export function Timestamp({ at }: { at: string }) {
  return (
    <time dateTime={at} title={formatUtcFull(at)}>
      {formatUtc(at)}
    </time>
  );
}

/** A UTC period to the minute, such as "16 Dec 21:00 to 23 Dec 21:00 UTC". */
export function Period({ from, to }: { from: string; to: string }) {
  return (
    <>
      <time dateTime={from} title={formatUtcFull(from)}>
        {formatUtcTime(from)}
      </time>{" "}
      to <Timestamp at={to} />
    </>
  );
}

/** Whether `Claimed` shows a figure's value: its claim is not unknown and the value is there. */
export function claimShown<T>(claim: Coverage, value: T | null | undefined): value is T {
  return claim.state !== "unknown" && value !== null && value !== undefined;
}

/**
 * One Overview figure as the server's claim for it allows. An unknown claim shows "Unknown" and
 * its reason, and nothing of the figure. A partial or complete one shows the figure alone: the
 * page states each gap once, in the line under its figures (`Gaps`). A `quiet` figure is one that
 * another figure of the page already states: it shows nothing for an unknown claim.
 */
export function Claimed<T>({
  figure,
  claim,
  value,
  quiet = false,
  block = false,
  children,
}: {
  figure: string;
  claim: Coverage;
  value: T | null | undefined;
  quiet?: boolean;
  block?: boolean;
  children: (value: T) => ReactNode;
}) {
  const Element = block ? "div" : "span";
  if (!claimShown(claim, value))
    return quiet ? null : (
      <Element data-figure={figure} data-claim="unknown">
        Unknown
        {claim.detail && <span className="overview-gap">{claim.detail}</span>}
      </Element>
    );
  return (
    <Element data-figure={figure} data-claim={claim.state} data-quiet={quiet || undefined}>
      {children(value)}
    </Element>
  );
}

/** The one line under the figures that states each gap of the page's partial figures once. */
export function Gaps({ claims }: { claims: readonly Coverage[] }) {
  const gaps = pageGaps(claims);
  if (gaps.length === 0) return null;
  return (
    <p className="overview-gaps overview-muted" data-gaps={gaps.length}>
      {gaps.join(" ")}
    </p>
  );
}

/** The one line of a block that says through when its lists are read. */
export function ReadThrough({ figure, claim }: { figure: string; claim: Coverage }) {
  return (
    <p className="overview-muted">
      <Claimed figure={figure} claim={claim} value={claim.through}>
        {(at) => (
          <>
            {claim.code === "no_coverage_record" ? "Last read" : "Read through"}{" "}
            <Timestamp at={at} />.
          </>
        )}
      </Claimed>
    </p>
  );
}

export function Card({
  id,
  title,
  aside,
  children,
}: {
  id?: string;
  title: string;
  aside?: ReactNode;
  children: ReactNode;
}) {
  return (
    <section id={id} className="overview-card" aria-label={title}>
      <div className="overview-card-head">
        <h2>{title}</h2>
        {aside}
      </div>
      {children}
    </section>
  );
}

export function Kpi({
  label,
  value,
  detail,
  href,
}: {
  label: string;
  value: ReactNode;
  detail?: ReactNode;
  href?: string;
}) {
  return (
    <div className="overview-kpi">
      <dt className="overview-muted">
        {href ? (
          <a className="text-link" href={href}>
            {label}
          </a>
        ) : (
          label
        )}
      </dt>
      <dd>
        <strong>{value}</strong>
        {detail && <div className="overview-muted">{detail}</div>}
      </dd>
    </div>
  );
}

export function NoRows({ label, message }: { label: string; message?: string }) {
  return (
    <div className="overview-section-note" data-empty="">
      <EmptyState label={label} message={message ?? label} />
    </div>
  );
}

export function CheckpointControl({
  at,
  end,
  selected,
  apply,
}: {
  at: string;
  end: string;
  selected: boolean;
  apply: (since: string | null) => void;
}) {
  const [open, setOpen] = useState(false);
  const [error, setError] = useState("");
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const input = new FormData(event.currentTarget).get("since");
    const since = typeof input === "string" ? checkpointFromInput(input) : null;
    if (since === null || Date.parse(since) >= Date.parse(end)) {
      setError("Enter a UTC time before the end of the selected window.");
      return;
    }
    apply(since);
    setOpen(false);
  }
  return (
    <Popover
      open={open}
      onOpenChange={(value) => {
        setOpen(value);
        setError("");
      }}
    >
      <PopoverTrigger className="control">Edit checkpoint</PopoverTrigger>
      <PopoverPopup className="picker-popup" align="end">
        <form onSubmit={submit}>
          <label>
            Checkpoint (UTC)
            <input
              name="since"
              type="datetime-local"
              step="0.001"
              defaultValue={at.slice(0, 23).replace(/Z$/, "")}
              required
            />
          </label>
          {error && (
            <p className="form-error" role="alert">
              {error}
            </p>
          )}
          <div className="overview-actions">
            <Button type="submit" variant="primary">
              Apply checkpoint
            </Button>
            {selected && (
              <Button
                type="button"
                variant="secondary-compact"
                onClick={() => {
                  apply(null);
                  setOpen(false);
                }}
              >
                Use default
              </Button>
            )}
          </div>
        </form>
      </PopoverPopup>
    </Popover>
  );
}
