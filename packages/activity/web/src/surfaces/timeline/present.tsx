import { Button } from "@legion/design/ui";
import type { Receipt } from "../../../../shared/contract";

const utc = new Intl.DateTimeFormat("en-GB", {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  timeZone: "UTC",
});
const count = new Intl.NumberFormat();
const decimal = new Intl.NumberFormat(undefined, { maximumFractionDigits: 1 });

export function stamp(value: string | number) {
  return utc.format(typeof value === "string" ? Date.parse(value) : value);
}

export function countLabel(value: number, singular: string) {
  return `${count.format(value)} ${singular}${value === 1 ? "" : "s"}`;
}

export function words(value: string) {
  return value
    .replace(/^pull\./, "pull request ")
    .replace(/[._-]+/g, " ")
    .replace(/^./, (first) => first.toUpperCase());
}

export function hours(ms: number) {
  return ms > 0 && ms < 360_000 ? "<0.1 h" : `${decimal.format(ms / 3_600_000)} h`;
}

export function measured(work: Record<string, number> | null) {
  return work === null ? null : Object.values(work).reduce((total, part) => total + part, 0);
}

export function LoadError({
  error,
  reload,
  action = "Retry",
}: {
  error: Error;
  reload: () => void;
  action?: string;
}) {
  return (
    <div className="load-error" role="alert">
      <span>{error.message}</span>
      <Button variant="secondary-compact" onClick={reload}>
        {action}
      </Button>
    </div>
  );
}

export function CoverageNotice({ receipt }: { receipt: Receipt }) {
  const unknown = receipt.coverage.every((item) => item.state === "unknown");
  const partial = receipt.coverage.some((item) => item.state !== "complete");
  return (
    <details className="coverage">
      <summary>
        <span className="coverage-toggle" data-incomplete={partial || undefined}>
          {unknown ? "Unknown coverage" : partial ? "Partial coverage" : "Coverage"}
        </span>
        <span>
          {receipt.refreshError ? "Last good data" : "Data published"}:{" "}
          <time dateTime={receipt.publishedAt}>{stamp(receipt.publishedAt)} UTC</time>
        </span>
      </summary>
      <div className="coverage-detail">
        {receipt.refreshError && (
          <p className="form-error">Refresh failed: {receipt.refreshError}</p>
        )}
        <ul>
          {receipt.coverage.map((item) => (
            <li key={JSON.stringify([item.source, item.host])}>
              <strong>{item.source}</strong> · {item.host ?? "All hosts"} · {words(item.state)}
              {item.through && (
                <>
                  {" "}
                  through <time dateTime={item.through}>{stamp(item.through)} UTC</time>
                </>
              )}
              {!item.through && " · latest time unknown"}
              {item.detail && <p>{item.detail}</p>}
            </li>
          ))}
        </ul>
      </div>
    </details>
  );
}
