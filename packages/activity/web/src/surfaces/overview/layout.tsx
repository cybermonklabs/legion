import { EmptyState } from "@legion/design/compositions";
import { Button, Popover, PopoverPopup, PopoverTrigger } from "@legion/design/ui";
import { type FormEvent, type ReactNode, useState } from "react";
import { checkpointFromInput, formatUtc } from "./present";

const number = new Intl.NumberFormat("en-GB");
export const formatCount = (value: number | null) =>
  value === null ? "Unknown" : number.format(value);

export function Timestamp({ at }: { at: string }) {
  return <time dateTime={at}>{formatUtc(at)}</time>;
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
  attention = false,
}: {
  label: string;
  value: ReactNode;
  detail?: ReactNode;
  href?: string;
  attention?: boolean;
}) {
  return (
    <div className={`overview-kpi${attention ? " overview-kpi-attention" : ""}`}>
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
    <div className="overview-section-note">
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
