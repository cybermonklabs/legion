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
 *
 * A per-key grant (`decision_mode` "per-key") is decided key by key: its `approver` is
 * `broker:per-key`, which names nobody, and its `decided_by` is the one actor of every key this
 * viewer sees, or `broker:aggregate` where they differ. So its row lists each key the broker shows
 * this viewer (`keys`) with its result and, where the key has one, its actor; a key whose result
 * the broker leaves out reads "automatic".
 */
function grantedBy(grant: ApproverGrantResp): string {
  if (grant.granted === "automatic") {
    return "Automatically";
  }
  if (grant.decision_mode === "per-key") {
    return (grant.keys ?? [])
      .map((key) => {
        const actor = key.actor ? ` by ${key.actor}` : "";
        return `${key.name}: ${key.result ?? "automatic"}${actor}`;
      })
      .join("; ");
  }
  return `Approved by ${grant.decided_by ?? grant.approver}`;
}

/**
 * Why nobody may revoke this grant, or null where somebody may. This is the broker's `mayRevoke`
 * condition, which is why it reads the two fields that decide it rather than `granted`: the
 * broker allows the grant's approver or the person its session acts for, and refuses a grant that
 * names neither — one the policy gave without asking, on a session that acts for nobody — to every
 * signed-in person, `NOT_APPROVER`. Such a grant is listed to everyone who may see it, so that
 * what a pod took is on somebody's page, and it ends when the machine login that enrolled that
 * session is revoked, which ends every session under it, or when it expires: anyone signed in may
 * revoke a service's login, and only the person `BROKER_POD_OPERATORS` now maps a pod's account
 * to may revoke that pod's login.
 *
 * `enrollment.operator` is the person the session acts for as the broker decides it
 * (`operatorOf`), not the enrollment's record. A person's pod that the broker's
 * `BROKER_POD_OPERATORS` stops mapping to its person acts for nobody, so its grants arrive with an
 * empty operator, though their former person still finds them on their own list, which the broker
 * selects by the record. A grant the policy gave such a pod without asking then names nobody: it
 * is listed to everyone who may see it, as a service's pod's is, and reads as one that ends with
 * its machine login, which is how it ends.
 *
 * The wire says "nobody" two ways and both arrive here: an absent approver is `null`
 * (`approverGrantResp.Approver` is a `*string`), and an enrollment with no operator is `""`
 * (`recordEnrollmentResp.Operator` is a Go `string`, so it is never null), which Dispatch relays
 * unchanged. `mayRevoke` reads both as nobody, since a login that canonicalizes to the empty
 * string matches no person, so this reads both as nobody too.
 *
 * A per-key grant is read from the two fields the broker works out for this viewer instead:
 * `revoke_whole`, true where the viewer is the operator of the grant's session, who may revoke
 * all of it, and `revoke_names`, the keys this viewer may revoke as their approver. A per-key
 * grant with neither has no key this viewer may revoke.
 */
function unrevocable(grant: ApproverGrantResp): string | null {
  if (grant.decision_mode === "per-key") {
    return grant.revoke_whole === true || (grant.revoke_names ?? []).length > 0
      ? null
      : "No admitted key to revoke";
  }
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
 * The viewer's live credential grants: every grant of a session the viewer operates, whether the
 * policy gave it without asking or someone approved it, and every grant the viewer approved on
 * anyone's session. Each row names how it was granted, and a row somebody may revoke is revocable
 * with one click: Dispatch sends the broker the viewer's own login, and the broker allows the
 * revoke only when that login is the grant's approver or the person its session acts for, or, for
 * a grant the model judge approved in anyone's stead, anyone who may see it. An automatic grant
 * of a session that acts for a person is on that person's page alone, and revoking one also ends
 * that session's other automatic grants of those secrets and makes it ask before it gets them
 * again. A pod enrollment's slot shows under its enrollment, so the grants of two roles in one
 * pod read apart.
 *
 * It also lists, to every signed-in person who may see it, every live grant that belongs to no
 * person: one the policy gave a session a service's machine login enrolled, or a person's pod the
 * broker's `BROKER_POD_OPERATORS` no longer maps, which has neither an approver nor an operator.
 * Nobody may revoke one of those (`unrevocable`), so each is read-only and says what ends it:
 * revoking that machine login, which ends every session under it. Rendered on the Settings page.
 */
export function GrantsSection(): ReactNode {
  const queryClient = useQueryClient();
  const grants = useQuery({ ...credentialGrantsQuery(), select: (data) => data.grants ?? [] });

  return (
    <RevocableList
      className="mt-10"
      columns={columns}
      description="Every live grant of your sessions, given automatically or on approval, and the grants you approved. Revoking one ends its access immediately; after you revoke an automatic grant, that session asks before it gets those secrets again. Grants that belong to no person — the ones a service's machine login, or a person's pod the broker no longer maps, took without asking — are listed here to everyone who may see them and cannot be revoked one at a time: revoke that machine login to end every session under it."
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
