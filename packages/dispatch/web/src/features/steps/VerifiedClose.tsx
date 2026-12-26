import type { VerifiedCloseRecord } from "@legion/contracts/dispatch-api-v2";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { issueVerifiedCloseQuery } from "../../api/queries";
import { QueryError } from "../../components/QueryError";
import { card, textMutedOnSurface } from "../../theme/shell-classes";
import { Timestamp } from "../../components/list/age";

const outcomes = {
  refused: "Refused",
  closed: "Accepted",
  already_closed: "Accepted (already closed)",
} satisfies Record<VerifiedCloseRecord["outcome"], string>;

const dispositions = {
  verified: "Closed with verification",
  ordinary: "Closed without verification",
} as const;

export function PendingVerification({ issueKey }: { issueKey: string }): ReactNode {
  const { data, isSuccess } = useQuery(issueVerifiedCloseQuery(issueKey));
  if (!isSuccess || data?.state !== "open") return null;
  const checks = data.blockers.find(({ rule }) => rule === "CLOSE_CHECK_PENDING")?.keys;
  if (!checks?.length) return null;
  return (
    <section aria-label="Verification pending" className="space-y-1 text-xs">
      <h3 className="font-semibold">Verification pending</h3>
      <ul className="break-words">
        {checks.map((check) => (
          <li key={check}>{check}</li>
        ))}
      </ul>
    </section>
  );
}

export function VerifiedClose({ issueKey }: { issueKey: string }): ReactNode {
  const query = useQuery(issueVerifiedCloseQuery(issueKey));
  if (query.isError) {
    return (
      <QueryError
        message="Verified close is unavailable."
        onRetry={() => void query.refetch()}
        retrying={query.isFetching}
      />
    );
  }
  if (query.data == null) return null;
  const { blockers, disposition, request, revision, state } = query.data;
  const status =
    state === "open" ? "Open" : disposition === null ? "Closed" : dispositions[disposition];
  return (
    <section
      aria-label="Verified close"
      className={`min-w-0 space-y-3 rounded-xl border p-3 text-sm [overflow-wrap:anywhere] ${card}`}
    >
      <h2 className="font-semibold">Verified close</h2>
      <p>
        <span>{status}</span>{" "}
        <span className={`text-xs ${textMutedOnSurface}`}>· Revision {revision}</span>
      </p>
      {(state === "open" || blockers.length > 0) && (
        <section aria-label="Current blockers" className="space-y-1">
          <h3 className="font-semibold">Current blockers</h3>
          {blockers.length === 0 ? (
            <p className={textMutedOnSurface}>None recorded</p>
          ) : (
            <ul>
              {blockers.map(({ rule, count, keys }) => (
                <li key={rule}>
                  {`${rule} · Count ${count}${keys.length === 0 ? "" : ` · ${keys.join(", ")}`}`}
                </li>
              ))}
            </ul>
          )}
        </section>
      )}
      {request !== null && (
        <section aria-label="Latest close request" className="space-y-1">
          <h3 className="font-semibold">Latest close request</h3>
          <p>
            {outcomes[request.outcome]}
            {request.code !== null && (
              <>
                {" · "}
                <code>{request.code}</code>
              </>
            )}
          </p>
          {request.reason !== "" && <p className="whitespace-pre-wrap">{request.reason}</p>}
          <p className={`text-xs ${textMutedOnSurface}`}>
            Actor{" "}
            <code>
              {request.actor.kind} {request.actor.id}
            </code>
            {" · Request "}
            <code>{request.request_id}</code>
            {" · Revision "}
            {request.revision} (expected {request.expected_revision}){" · "}
            <Timestamp at={request.answered_at} exact />
          </p>
        </section>
      )}
    </section>
  );
}
