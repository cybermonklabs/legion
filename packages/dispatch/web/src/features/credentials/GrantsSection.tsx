import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { api, revokeCredentialGrantRequest } from "../../api/client";
import type { ApproverGrantResp } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { textSecondaryOnSurface } from "../../theme/shell-classes";
import { credentialGrantsQuery } from "./logic/grants";
import { type RevocableColumn, RevocableList } from "./RevocableList";

function grantedBy(grant: ApproverGrantResp): string {
  if (grant.granted === "automatic") {
    return "Automatically";
  }
  return `Approved by ${grant.decided_by ?? grant.approver}`;
}

function unrevocable(grant: ApproverGrantResp): string | null {
  const approver = (grant.approver ?? "").trim();
  const operator = (grant.enrollment.operator ?? "").trim();
  return approver === "" && operator === "" ? "Ends with its machine login" : null;
}

const columns: readonly RevocableColumn<ApproverGrantResp>[] = [
  {
    cell: (grant) => (
      <>
        {grant.enrollment.kind} · {grant.enrollment.runtime_id} · {grant.enrollment.operator || "—"}
        {grant.enrollment.slot ? (
          <span className={`block text-xs font-normal ${textSecondaryOnSurface}`}>
            slot {grant.enrollment.slot}
          </span>
        ) : null}
      </>
    ),
    header: "Enrollment",
  },
  { cell: (grant) => (grant.names ?? []).join(", "), header: "Names" },
  { cell: grantedBy, header: "Granted" },
  { cell: (grant) => <Timestamp at={grant.created_at} />, header: "Created" },
  {
    cell: (grant) =>
      grant.expires_at === null ? "When the session ends" : <Timestamp at={grant.expires_at} />,
    header: "Expires",
  },
];

export function GrantsSection(): ReactNode {
  const queryClient = useQueryClient();
  const grants = useQuery({ ...credentialGrantsQuery(), select: (data) => data.grants ?? [] });

  return (
    <RevocableList
      className="mt-10"
      columns={columns}
      description="This list shows the live grants of your current sessions, automatic or approved. It also shows the live grants that you or one of your groups approved, including the ones that the judge approved in your place. Revoking one ends its access immediately; after you revoke an automatic grant, that session asks before it gets those secrets again."
      empty="No live grants."
      heading="Live grants"
      headingId="credential-grants-heading"
      noun="grants"
      onRevoked={() =>
        queryClient.invalidateQueries({ queryKey: credentialGrantsQuery().queryKey })
      }
      query={grants}
      request={(grant) => revokeCredentialGrantRequest(grant.grant_id)}
      revoke={(grant, bounds) => api.revokeCredentialGrant(grant.grant_id, bounds)}
      rowKey={(grant) => grant.grant_id}
      rowName={({ enrollment, names }) => {
        const to = [enrollment.kind, enrollment.runtime_id, enrollment.operator || "—"].join(" · ");
        return `the grant of ${(names ?? []).join(", ")} to ${to}`;
      }}
      unrevocable={unrevocable}
    />
  );
}
