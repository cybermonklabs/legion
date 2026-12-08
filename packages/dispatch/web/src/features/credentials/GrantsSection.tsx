import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { api } from "../../api/client";
import type { ApproverGrantResp } from "../../api/types";
import { textSecondaryOnSurface } from "../../theme/shell-classes";
import { Timestamp } from "../refs/Timestamp";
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
 * revoke a service's login, and only the person `BROKER_POD_OPERATORS` now maps a pod's account
 * to may revoke that pod's login.
 *
 * `enrollment.operator` is the person the session acts for as the broker decides it
 * (`operatorOf`), not the enrollment's record. A person's pod that the broker's
 * `BROKER_POD_OPERATORS` stops mapping to its person acts for nobody, so its grants arrive with an
 * empty operator. The broker puts a grant that names neither an approver nor an operator on no
 * person's list, and lists a grant of a former person's pod only where that person or one of
 * their groups approved it, so such a listed grant has an approver. The section needs this check
 * because it renders what its broker answers, and an older broker still lists every grant that
 * names nobody to everyone who may see it: such a row stays read-only and reads as one that ends
 * with its machine login, which is how it ends.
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
 * The viewer's live credential grants: every grant of a session that acts for the viewer now,
 * whether the policy gave it without asking or someone approved it, and every grant the viewer or
 * one of their groups approved, the ones the model judge approved in the viewer's place included.
 * Each row names how it was granted, and a row somebody may revoke is revocable with one click:
 * Dispatch sends the broker the viewer's own login, and the broker allows the revoke only when
 * that login is the grant's approver, a member of the group that is its approver, or the person
 * its session acts for now, or, for a grant the model judge approved in anyone's stead, anyone
 * who may see it. An automatic grant of a session that acts for a person is on that person's page
 * alone, and their revoke of one also ends that session's other automatic grants of those secrets
 * and makes it ask before it gets them again. A pod enrollment's slot shows under its enrollment,
 * so the grants of two roles in one pod read apart.
 *
 * A grant that belongs to no person, one the policy gave without asking to a service's session or
 * to a person's pod the broker's `BROKER_POD_OPERATORS` no longer maps, is on no person's list. A
 * row with neither an approver nor an operator, which an older broker can still send, renders
 * read-only through `unrevocable`. Rendered on the Settings page.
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
