import { Button } from "@legion/design/ui";
import type { Coverage, Receipt } from "../../shared/contract";

const receiptTime = new Intl.DateTimeFormat("en-GB", {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  timeZone: "UTC",
});
const surfaceDay = new Intl.DateTimeFormat("en-GB", {
  month: "short",
  day: "numeric",
  timeZone: "UTC",
});

/**
 * The sentences that say how a surface page's own data stands: from when and why, when it is
 * older than the generation; and from when it is complete, while earlier records load.
 */
export function surfaceDataText(data: Receipt["surfaceData"]) {
  if (!data) return { age: null, loading: null };
  const age =
    data.reason === null
      ? null
      : data.dataFrom === null
        ? `This page has no data yet: ${data.reason}.`
        : `This page's data is from ${receiptTime.format(Date.parse(data.dataFrom))} UTC: ${data.reason}.`;
  const completeFrom = data.completeFrom === null ? null : Date.parse(data.completeFrom);
  const loading =
    completeFrom === null
      ? null
      : completeFrom % 86_400_000 === 0
        ? `Data from ${surfaceDay.format(completeFrom)}; earlier days are loading.`
        : `Data from ${receiptTime.format(completeFrom)} UTC; earlier hours are loading.`;
  return { age, loading };
}

const coverageLabels: Record<Coverage["state"], string> = {
  complete: "Complete",
  partial: "Partial",
  unknown: "Unknown",
};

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

export function CoverageNotice({
  receipt,
  selectionIncomplete,
}: {
  receipt: Receipt;
  selectionIncomplete?: boolean;
}) {
  const unknown =
    selectionIncomplete === undefined && receipt.coverage.every((item) => item.state === "unknown");
  const partial = selectionIncomplete ?? receipt.coverage.some((item) => item.state !== "complete");
  const surface = surfaceDataText(receipt.surfaceData);
  return (
    <details className="coverage">
      <summary>
        <span className="coverage-toggle" data-incomplete={partial || undefined}>
          {unknown ? "Unknown coverage" : partial ? "Partial coverage" : "Source coverage"}
        </span>
        {surface.age ? (
          <span className="surface-age">{surface.age}</span>
        ) : (
          <span>
            {receipt.refreshError ? "Last good data" : "Data published"}:{" "}
            <time dateTime={receipt.publishedAt}>
              {receiptTime.format(Date.parse(receipt.publishedAt))} UTC
            </time>
          </span>
        )}
        {surface.loading && <span className="surface-loading">{surface.loading}</span>}
      </summary>
      <div className="coverage-detail">
        {receipt.refreshError && (
          <p className="form-error">Refresh failed: {receipt.refreshError}</p>
        )}
        {receipt.workRule && <p className="coverage-rule">{receipt.workRule}</p>}
        <ul>
          {receipt.coverage.map((item) => (
            <li key={JSON.stringify([item.source, item.host, item.detail])}>
              <strong>{item.source}</strong> ·{" "}
              {item.host ??
                (item.source === "legacy trial membership" ? "Not configured" : "Source-wide")}{" "}
              · {coverageLabels[item.state]}
              {item.through && (
                <>
                  {" "}
                  through{" "}
                  <time dateTime={item.through}>
                    {receiptTime.format(Date.parse(item.through))} UTC
                  </time>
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
