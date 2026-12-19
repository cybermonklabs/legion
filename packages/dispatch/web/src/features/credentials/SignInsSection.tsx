import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { api } from "../../api/client";
import type { PersonSignInResp } from "../../api/types";
import { textSecondaryOnSurface } from "../../theme/shell-classes";
import { Timestamp } from "../refs/Timestamp";
import { shortThumbprint, signInsQuery } from "./logic/signins";
import { type RevocableColumn, RevocableList } from "./RevocableList";

const columns: readonly RevocableColumn<PersonSignInResp>[] = [
  {
    cell: (signIn) => (
      <>
        {signIn.machine}
        <span
          className={`block font-mono text-xs font-normal ${textSecondaryOnSurface}`}
          title={signIn.thumbprint}
        >
          key {shortThumbprint(signIn.thumbprint)}
        </span>
      </>
    ),
    header: "Machine",
  },
  { cell: (signIn) => <Timestamp at={signIn.created_at} />, header: "Signed in" },
  { cell: (signIn) => <Timestamp at={signIn.last_used_at} />, header: "Last used" },
  { cell: (signIn) => (signIn.approve ? "approve" : null), header: "Approve scope" },
];

/**
 * The viewer's own sign-ins: one row per machine they ran `agent-secrets login` on and have not
 * revoked. Nobody sees anyone else's — Dispatch names the viewer from its own session, and the
 * broker lists that person's alone. Each row names the machine by the account its fleet signs in
 * as, the box key the sign-in is bound to, which is what tells two boxes of one fleet apart, when
 * the person signed in there and when that box last used the sign-in.
 * The Approve scope column marks which sign-ins can act on approvals for the person.
 *
 * Revoke ends one: that box trades no token for the viewer again and every access token already
 * minted under it ends with it, so the sessions running on it lose Dispatch and its secrets at
 * once. The viewer's sign-ins on their other machines keep working, and the box signs in again
 * with `agent-secrets login`, which makes a key of its own. Rendered on the Settings page, beside
 * Live grants, because it is where a person manages what they have given, and because it must
 * stay reachable on a deployment whose broker serves no machine-code page at all.
 */
export function SignInsSection(): ReactNode {
  const queryClient = useQueryClient();
  const signIns = useQuery({ ...signInsQuery(), select: (data) => data.signins ?? [] });

  return (
    <RevocableList
      className="mt-10"
      columns={columns}
      // The browser draws a confirm question as plain text, so the command is in quotes there.
      confirm={(signIn) =>
        `Revoke your sign-in on ${signIn.machine}? Every agent session running there loses Dispatch and its secrets at once, and the machine needs you to run “agent-secrets login” again.`
      }
      description={
        <>
          Every machine you have signed in on with <code>agent-secrets login</code>. Revoking one
          ends it now: that machine gets nothing more as you, and the sessions running on it lose
          their access. Your sign-ins on other machines are untouched.
        </>
      }
      empty="No sign-ins."
      heading="Sign-ins"
      headingId="signins-heading"
      noun="sign-ins"
      onRevoked={() => void queryClient.invalidateQueries({ queryKey: signInsQuery().queryKey })}
      query={signIns}
      queryKey={signInsQuery().queryKey}
      revoke={(signIn, bounds) => api.revokeSignIn(signIn.signin_id, bounds)}
      rowKey={(signIn) => signIn.signin_id}
      rowName={(signIn) => `your sign-in on ${signIn.machine}`}
    />
  );
}
