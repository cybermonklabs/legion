import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { api } from "../../api/client";
import type { ApproverGrantResp } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { textSecondaryOnSurface } from "../../theme/shell-classes";
import { credentialGrantsQuery } from "./logic/grants";
import { type RevocableColumn, RevocableList } from "./RevocableList";

/**
 * How a grant came to be, for its Live grants row: the policy's, or who decided it. The broker
 * writes which of the two on every grant (`granted`, "automatic" or "approval"), so that field
 * is what this reads, and a grant the policy gave was nobody's decision.
 *
 * Who decided it is `decided_by` and not `approver`. The two are the same person for a grant a
 * person approved, and they differ for one the broker's model judge approved: the judge decides
 * in the record's approver's stead, so the grant records that approver — the secret's owner, or
 * `anyone` for a shared secret — while `decided_by` names the judge, `judge:<model id>`. Reading
 * `approver` here named a person who never saw the request. A broker older than `decided_by`
 * sends none, and such a broker runs no judge, so its grants read as they did: by their
 * approver.
 */
function grantedBy(grant: ApproverGrantResp): string {
  if (grant.granted === "automatic") {
    return "Automatically";
  }
  return `Approved by ${grant.decided_by ?? grant.approver}`;
}

/**
 * Why nobody may revoke this grant, or null where somebody may. This is the broker's `mayRevoke`
 * condition, which is why it reads the two fields that decide it rather than `granted`: the
 * broker allows the grant's approver or the person its session acts for, and refuses a grant that
 * names neither — one the policy gave without asking, on a session that acts for nobody — to every
 * signed-in person, `NOT_APPROVER`. Such a grant ends when the machine login that enrolled that
 * session is revoked, which ends every session under it, or when it expires: anyone signed in may
 * revoke a service's login, and only the person a pod's login names may revoke that pod's login:
 * the person `BROKER_POD_OPERATORS` now maps the pod's account to, or, for a pod of a role
 * namespace (`BROKER_PERSON_ROSTER_GROUPS`), the person its owner label named at its login.
 *
 * `enrollment.operator` is the person the session acts for as the broker decides it
 * (`operatorOf`), not the enrollment's record. A person's pod that stops acting for its person
 * acts for nobody, so its grants arrive with an empty operator: one whose account the broker's
 * `BROKER_POD_OPERATORS` stops mapping to its person, or a role namespace's pod whose person the
 * namespace's roster group no longer lists. An older broker can still list a grant that names
 * neither an approver nor an operator, so the section renders such a row read-only, as one that
 * ends with its machine login, which is how it ends.
 *
 * The wire says "nobody" two ways and both arrive here: an absent approver is `null`
 * (`approverGrantResp.Approver` is a `*string`), and an enrollment with no operator is `""`
 * (`recordEnrollmentResp.Operator` is a Go `string`, so it is never null), which Dispatch relays
 * unchanged. `mayRevoke` reads both as nobody, since a login that canonicalizes to the empty
 * string matches no person, so this reads both as nobody too.
 */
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

/**
 * The viewer's live credential grants. A pod enrollment's slot shows under its enrollment, so
 * the grants of two roles in one pod read apart. Rendered on the Settings page.
 */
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
        void queryClient.invalidateQueries({ queryKey: credentialGrantsQuery().queryKey })
      }
      query={grants}
      revoke={(grant, bounds) => api.revokeCredentialGrant(grant.grant_id, bounds)}
      rowKey={(grant) => grant.grant_id}
      rowName={({ enrollment, names }) => {
        // As the row's Enrollment and Names read.
        const to = [enrollment.kind, enrollment.runtime_id, enrollment.operator || "—"].join(" · ");
        return `the grant of ${(names ?? []).join(", ")} to ${to}`;
      }}
      unrevocable={unrevocable}
    />
  );
}
