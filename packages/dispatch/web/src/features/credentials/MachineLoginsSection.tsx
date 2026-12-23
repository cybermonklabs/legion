import { signInScopes } from "@legion/contracts/dispatch-api-constants";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { api } from "../../api/client";
import type { LauncherCredentialResp } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { textSecondaryOnSurface } from "../../theme/shell-classes";
import { signInScopesText } from "../settings/dispatch-scope-choices";
import { credentialGrantsQuery } from "./logic/grants";
import { machineLoginsQuery, machineName } from "./logic/machineLogins";
import { type RevocableColumn, RevocableList } from "./RevocableList";

/** Who approved a login, as its "Approved by" cell says: the approver of a login a person
 *  approved, and no one for a token login. A person's pod login (`person` set) says it is the
 *  viewer's pod's token login, naming its Kubernetes account, and no setting: the row cannot tell
 *  whether the broker's BROKER_POD_OPERATORS maps the account to the viewer or the pod is one of a
 *  role namespace whose owner label named them. A service's token login names the Kubernetes
 *  account that logged in. `== null`: a broker older than this Dispatch sends no `subject` and no
 *  `person` at all. */
function approvedBy(login: LauncherCredentialResp): string {
  if (login.subject == null) return login.approved_by;
  if (login.person != null) return `No one: your pod's token login, as ${login.subject}`;
  return `No one: ${login.subject}`;
}

/** What a login is called in its Revoke's question and its button's name. */
function loginKind(login: LauncherCredentialResp): string {
  return signInScopes(login) === null ? "machine login" : "Dispatch sign-in";
}

/** What revoking a login ends, and what logs in again after it, as its Revoke asks before it
 *  sends: a person's pod login, one of the viewer's machines, a service's login a person
 *  approved, and a service's token login. A person's pod logs in again while the broker still
 *  lets it act for the viewer, which for either kind of person's pod is the broker's decision,
 *  so the question names no setting. */
function revokeOutcome(login: LauncherCredentialResp): string {
  if (signInScopes(login) !== null) {
    return "Its Dispatch sign-in ends at once. The session or tool needs a new approval.";
  }
  if (login.person != null) {
    return "Every session it started ends at once. The pod logs in again with its token, under a new login, while the broker still lets it act for you, and that new login is yours.";
  }
  if (!login.service) {
    return "Every agent session it started loses its secrets at once, and the machine needs a new login.";
  }
  if (login.subject == null) {
    return "Every session it started, its worker pods included, ends at once.";
  }
  return `Every session it started, its worker pods included, ends at once, and a running pod stays without secrets until it is replaced; ${login.service} logs in again with its Kubernetes token, for the pods it launches next, unless ${login.subject} is removed from the broker's BROKER_SERVICE_LOGINS.`;
}

const columns: readonly RevocableColumn<LauncherCredentialResp>[] = [
  {
    cell: (login) => {
      const approved = signInScopes(login);
      return (
        <>
          {machineName(login)}
          {approved === null ? null : (
            <span className={`block text-xs font-normal ${textSecondaryOnSurface}`}>
              Dispatch sign-in: {signInScopesText(approved)}
            </span>
          )}
          {approved === null || login.reason === "" ? null : (
            <span className={`block text-xs font-normal ${textSecondaryOnSurface}`}>
              {/* The reason the sign-in's request gave, as it typed it: the reading list's
                  `credential-request-reason`. */}
              {login.reason}
            </span>
          )}
          {login.expired ? (
            <span className={`block text-xs font-normal ${textSecondaryOnSurface}`}>
              expired, sessions still running
            </span>
          ) : null}
        </>
      );
    },
    header: "Machine",
  },
  {
    cell: (login) => <span className="font-mono text-xs">{login.credential_id}</span>,
    header: "Credential",
  },
  { cell: approvedBy, header: "Approved by" },
  { cell: (login) => <Timestamp at={login.issued_at} />, header: "Issued" },
  { cell: (login) => <Timestamp at={login.expires_at} />, header: "Expires" },
];

/**
 * The machine logins the viewer may revoke that can still reach a secret. There is one row per
 * machine logged in as them, one per pod logged in as them, and one per service's login, whoever
 * approved it. A pod logs in as the viewer in one of two ways: the broker's BROKER_POD_OPERATORS
 * maps its Kubernetes account to them, or it is a pod of a role namespace (the broker's
 * BROKER_PERSON_ROSTER_GROUPS) whose owner label named them at its login. Either way the broker
 * names the viewer as the row's `person`, lists the row to them alone and lets them alone revoke
 * it, and the row reads `<host> (your pod)`. The row does not say which way, so its words name
 * neither setting. A service's
 * login (the Legion daemon's, labelled `legion-daemon on <host>`) is listed to everyone signed in,
 * and anyone signed in revokes it. Each row says which credential it is (the broker's
 * `credential_id`, which every enrollment the login made names, while its machine name is the
 * machine's own claim), who approved it, when it was issued and when it expires. No one approves
 * a token login: a pod's row says it is the viewer's pod's token login, and a service's row names
 * the Kubernetes ServiceAccount that logged in. A login's sessions outlive its
 * expiry, since each renews with its own key, so an expired login stays listed, marked `expired,
 * sessions still running`, until its last session ends.
 * Revoke ends a login, expired or not: it enrolls no more sessions, and every session it enrolled
 * (a service's worker pods, or the viewer's pod) loses the broker at once, its grants with it, so
 * Live grants is refreshed too. A pod or a service logging in with its token logs in again under
 * a new login: a pod while the broker still lets it act for the viewer, that login being the
 * viewer's, and a service for
 * the pods it launches next, while a pod it launched before stays without secrets until it is
 * replaced. Dispatch names the viewer as the person revoking, and the broker refuses anyone but
 * the approver of a person's machine login and anyone but the person of a person's pod login.
 * Rendered on the machine-login page.
 *
 * A Dispatch sign-in is also listed, marked with its approved scopes and the reason its request
 * gave, and its Revoke names it as a sign-in: it writes in Dispatch and works on Envoy as its own
 * session within the viewer's projects, starts no agent session and reads no secret, and only the
 * person who approved it may revoke it, as with a machine login.
 */
export function MachineLoginsSection(): ReactNode {
  const queryClient = useQueryClient();
  const logins = useQuery({ ...machineLoginsQuery(), select: (data) => data.credentials ?? [] });

  return (
    <RevocableList
      className="pt-4"
      columns={columns}
      // A login's subject is the Kubernetes identity its token names, not a writer's text.
      confirm={(login) =>
        `Revoke the ${loginKind(login)} for ${machineName(login)}? ${revokeOutcome(login)}`
      }
      description="Every machine and every pod logged in as you, every service's login and your Dispatch sign-ins. A pod logs in as you when the broker lets it act for you: the broker maps the pod's Kubernetes account to you, or the pod runs in the namespace of a role you hold and its owner label names you. A Dispatch sign-in writes in Dispatch and works on Envoy as its own session within your projects, with the scopes you approved; it starts no agent session and reads no secret. The list shows a login while it is unexpired or a session it started still runs: a session outlives its login's expiry. Only you may revoke the logins of your machines and your pods, and your Dispatch sign-ins. Anyone signed in may revoke a service's login. Revoking a login ends it now: it starts no more sessions, and every session it started loses its secrets. Revoking a Dispatch sign-in ends it and every token it was given."
      empty="No live machine logins."
      heading="Machine logins"
      headingId="machine-logins-heading"
      noun="machine logins"
      onRevoked={() => {
        void queryClient.invalidateQueries({ queryKey: machineLoginsQuery().queryKey });
        void queryClient.invalidateQueries({ queryKey: credentialGrantsQuery().queryKey });
      }}
      query={logins}
      revoke={(login, bounds) => api.revokeMachineLogin(login.credential_id, bounds)}
      rowKey={(login) => login.credential_id}
      rowName={(login) => `the ${loginKind(login)} for ${machineName(login)}`}
    />
  );
}
