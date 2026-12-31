import { Button } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { api, apiErrorMessage } from "../../api/client";
import { githubAccountQuery } from "../../api/github-account";
import { usePageRead } from "../../api/page-error";
import { whoAmIQuery } from "../../api/queries";
import { invalidateWaitingForPaused, replaceQueryData } from "../../api/query-client";
import { useReadBound } from "../../api/read-bound";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { PageError } from "../../components/PageError";
import { QueryError } from "../../components/QueryError";
import { RefreshFailed } from "../../components/RefreshFailed";
import { addressPath, copyAddress } from "../../lib/page-address";
import { textPrimaryOnCanvas, textSecondaryOnCanvas } from "../../theme/shell-classes";
import { invalidateGitHubSnippets } from "../refs/github-snippets";
import { endedWithoutVerdict, stoppedWriteNote } from "../writes/keyed-write";
import { endedStopped, useKeyedWrite } from "../writes/useKeyedWrite";

function signInAgainAddress(): string {
  const query = copyAddress();
  query.set("next", "/settings");
  return addressPath("/auth/start", query);
}

export function GitHubAccountSection(): ReactNode {
  const queryClient = useQueryClient();
  const user = useQuery(whoAmIQuery());
  const principalKey = user.data?.principal_key;
  const query = githubAccountQuery(principalKey);
  const account = useQuery(query);
  const read = usePageRead(query.queryKey, account);
  const [, holdThroughRead] = useReadBound(query.queryKey);
  const disconnect = useKeyedWrite({
    inline: true,
    label: () => "Disconnect GitHub",
    method: "DELETE",
    write: (_variables, bounds) => api.disconnectGitHubAccount(bounds),
    onMutate: pressOfWrite,
    onSuccess: (status, _input, press: WritePress) => {
      invalidateGitHubSnippets();
      if (status === null) {
        return holdThroughRead(invalidateWaitingForPaused(queryClient, query.queryKey), press);
      }
      replaceQueryData(queryClient, query.queryKey, () => status);
      void queryClient.invalidateQueries({ queryKey: query.queryKey });
    },
    onError: (error, _input, press) =>
      endedWithoutVerdict(error)
        ? holdThroughRead(invalidateWaitingForPaused(queryClient, query.queryKey), press ?? null)
        : undefined,
  });
  const status = account.data;
  return (
    <section aria-labelledby="github-account-heading">
      <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`} id="github-account-heading">
        GitHub account
      </h2>
      {user.isPending ? null : principalKey === undefined ? (
        <a className="font-medium underline" href={signInAgainAddress()}>
          Sign in again
        </a>
      ) : read.replaced ? (
        <PageError
          message={apiErrorMessage(read.error, "Couldn't read the GitHub account.")}
          reads={[read]}
        />
      ) : status === undefined ? null : (
        <div className="mt-3 space-y-3">
          <RefreshFailed reads={[read]} what="the GitHub account" />
          {status.github_login === null ? null : (
            <p className={`break-words text-sm ${textSecondaryOnCanvas}`}>{status.github_login}</p>
          )}
          <div className="flex flex-wrap items-center gap-3">
            {status.state === "connected" ? null : (
              <form action="/auth/github/start" method="post">
                <input name="principal_key" type="hidden" value={principalKey} />
                <Button type="submit" variant="primary">
                  {status.state === "reconnect_required" ? "Reconnect GitHub" : "Connect GitHub"}
                </Button>
              </form>
            )}
            {status.state === "unlinked" ? null : (
              <Button
                onClick={heldPress(disconnect.isPending, () => disconnect.mutate()).onClick}
                pending={disconnect.isPending}
                variant="primary"
              >
                Disconnect GitHub
              </Button>
            )}
          </div>
          {disconnect.isError ? (
            <QueryError
              message={
                endedStopped(disconnect)
                  ? stoppedWriteNote("the disconnect", "made", {
                      anew: "Pressing Disconnect GitHub again sends a new disconnect, so check first which account is connected now.",
                      stopped: disconnect.error,
                    })
                  : apiErrorMessage(disconnect.error, "Couldn't disconnect GitHub.")
              }
            />
          ) : null}
        </div>
      )}
    </section>
  );
}
