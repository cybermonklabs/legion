import { Button } from "@legion/design/ui";
import { type Ref, useEffect, useState } from "react";
import { type Coverage, type Receipt, replicaStatusUnavailable } from "../../shared/contract";
import { dataAge } from "./data-age";

/** The UTC day and minute a receipt's times are shown with, such as "27 Dec, 02:16". */
export const receiptTime = new Intl.DateTimeFormat("en-GB", {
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
 * older than the generation; and from which time it is complete, while earlier data loads.
 */
export function surfaceDataText(data: Receipt["surfaceData"]) {
  if (!data) return { age: null, loading: null };
  const age =
    data.reason === null
      ? null
      : data.dataFrom === null
        ? `This page has no data yet: ${data.reason}.`
        : `This page's data is from ${receiptTime.format(Date.parse(data.dataFrom))} UTC: ${data.reason}.`;
  if (data.completeFrom === null) return { age, loading: null };
  const at = Date.parse(data.completeFrom);
  const from =
    at % 86_400_000 === 0
      ? surfaceDay.format(at)
      : `${receiptTime.format(Math.ceil(at / 60_000) * 60_000)} UTC`;
  const loading = data.historyError
    ? `Data from ${from}. Earlier days could not be loaded: ${data.historyError}.`
    : `Data from ${from}; earlier days are loading.`;
  return { age, loading };
}

const coverageLabels: Record<Coverage["state"], string> = {
  complete: "Complete",
  partial: "Partial",
  unknown: "Unknown",
};

const issueMembershipSources = ["issue links", "memberships"];
const experimentMembershipSource = "experiment membership";

export function sessionMembershipGaps(receipt: Receipt) {
  const experiments = receipt.scope.kind === "experiments";
  return receipt.coverage.filter(
    ({ source, state }) =>
      state !== "complete" &&
      (experiments
        ? source === experimentMembershipSource || source === "legacy trial membership"
        : issueMembershipSources.includes(source))
  );
}

export function sessionMembershipGapReason(receipt: Receipt) {
  const gaps = sessionMembershipGaps(receipt);
  if (gaps.length > 0)
    return gaps
      .map(({ source, detail }) => detail || `Coverage for ${source} is incomplete.`)
      .join(" ");
  const required =
    receipt.scope.kind === "experiments" ? [experimentMembershipSource] : issueMembershipSources;
  if (!required.every((source) => receipt.coverage.some((row) => row.source === source)))
    return "This receipt does not establish session membership coverage.";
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

/** The clock, read again every `intervalMs`, so an age on the page grows while it is open. */
export function useNow(intervalMs: number) {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), intervalMs);
    return () => clearInterval(timer);
  }, [intervalMs]);
  return now;
}

/** The data's age against the limit the server states for its generation. */
function DataAge({ receipt }: { receipt: Receipt }) {
  const age = dataAge(receipt, useNow(30_000));
  if (!age) return null;
  return age.old ? (
    <strong className="data-old">{age.text}</strong>
  ) : (
    <span className="data-age">{age.text}</span>
  );
}

export function ReplicaStatusNotice({ coverage }: Pick<Receipt, "coverage">) {
  const unchecked = coverage.filter(
    ({ detail, state }) => state === "unknown" && detail === replicaStatusUnavailable
  );
  if (unchecked.length === 0) return null;
  return (
    <span>
      {[...new Set(unchecked.map(({ source }) => source))].join(", ")}. {replicaStatusUnavailable}
    </span>
  );
}

export function CoverageNotice({
  receipt,
  selectionIncomplete,
  id,
  panelRef,
  notices,
}: {
  receipt: Receipt;
  selectionIncomplete?: boolean;
  id?: string;
  panelRef?: Ref<HTMLDetailsElement>;
  notices?: readonly string[];
}) {
  const unknown =
    selectionIncomplete === undefined && receipt.coverage.every((item) => item.state === "unknown");
  const partial = selectionIncomplete ?? receipt.coverage.some((item) => item.state !== "complete");
  const surface = surfaceDataText(receipt.surfaceData);
  return (
    <details className="coverage" id={id} ref={panelRef}>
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
        <DataAge receipt={receipt} />
        <ReplicaStatusNotice coverage={receipt.coverage} />
      </summary>
      <div className="coverage-detail">
        {receipt.refreshError && (
          <p className="form-error">Refresh failed: {receipt.refreshError}</p>
        )}
        {notices && notices.length > 0 && (
          <ul className="coverage-notices">
            {notices.map((notice) => (
              <li key={notice}>{notice}</li>
            ))}
          </ul>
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
