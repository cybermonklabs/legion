import { signInScopes } from "@legion/contracts/dispatch-api-constants";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { api, revokeMachineLoginRequest } from "../../api/client";
import type { LauncherCredentialResp } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { textSecondaryOnSurface } from "../../theme/shell-classes";
import { signInScopesText } from "../settings/dispatch-scope-choices";
import { credentialGrantsQuery } from "./logic/grants";
import { machineLoginsQuery, machineName } from "./logic/machineLogins";
import { type RevocableColumn, RevocableList } from "./RevocableList";

function approvedBy(login: LauncherCredentialResp): string {
  if (login.subject == null) return login.approved_by;
  if (login.person != null) return `No one: your pod's token login, as ${login.subject}`;
  return `No one: ${login.subject}`;
}

function loginKind(login: LauncherCredentialResp): string {
  return signInScopes(login) === null ? "machine login" : "Dispatch sign-in";
}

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
              {}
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

export function MachineLoginsSection(): ReactNode {
  const queryClient = useQueryClient();
  const logins = useQuery(machineLoginsQuery());

  return (
    <RevocableList
      className="pt-4"
      columns={columns}
      confirm={(login) =>
        `Revoke the ${loginKind(login)} for ${machineName(login)}? ${revokeOutcome(login)}`
      }
      description="Every machine and every pod logged in as you, every service's login and your Dispatch sign-ins. A pod logs in as you when the broker lets it act for you: the broker maps the pod's Kubernetes account to you, or the pod runs in the namespace of a role you hold and its owner label names you. A Dispatch sign-in writes in Dispatch and works on Envoy as its own session within your projects, with the scopes you approved; it starts no agent session and reads no secret. The list shows a login while it is unexpired or a session it started still runs: a session outlives its login's expiry. Only you may revoke the logins of your machines and your pods, and your Dispatch sign-ins. Anyone signed in may revoke a service's login. Revoking a login ends it now: it starts no more sessions, and every session it started loses its secrets. Revoking a Dispatch sign-in ends it and every token it was given."
      empty="No live machine logins."
      heading="Machine logins"
      headingId="machine-logins-heading"
      noun="machine logins"
      onRevoked={() => {
        void queryClient.invalidateQueries({ queryKey: credentialGrantsQuery().queryKey });
        return queryClient.invalidateQueries({ queryKey: machineLoginsQuery().queryKey });
      }}
      query={logins}
      request={(login) => revokeMachineLoginRequest(login.credential_id)}
      revoke={(login, bounds) => api.revokeMachineLogin(login.credential_id, bounds)}
      rowKey={(login) => login.credential_id}
      rowName={(login) => `the ${loginKind(login)} for ${machineName(login)}`}
    />
  );
}
