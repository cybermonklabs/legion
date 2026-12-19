import type { GitHubAccountStatus } from "@legion/contracts";
import { queryOptions, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef } from "react";

import { invalidateGitHubSnippets } from "../features/refs/github-snippets";
import { readerOf } from "./read-purpose";

export const githubAccountQuery = (principalKey: string | undefined) =>
  queryOptions({
    queryKey: ["github-account", principalKey],
    queryFn: (context) => readerOf(context).getGitHubAccount(),
    enabled: principalKey !== undefined,
  });

/** A change hint only. Each tab reads account state from Dispatch before it uses a new partition.
 * The late-answer browser row changes the link in another tab while this tab retains source. */
export function useGitHubAccountSharing(
  principalKey: string | undefined,
  account: GitHubAccountStatus | undefined
): void {
  const queryClient = useQueryClient();
  const current = useRef(account);
  current.current = account;
  const channel = useRef<BroadcastChannel | undefined>(undefined);
  useEffect(() => {
    if (principalKey === undefined || typeof BroadcastChannel === "undefined") return;
    const messages = new BroadcastChannel("dispatch-github-account");
    channel.current = messages;
    messages.onmessage = ({ data }: MessageEvent<unknown>) => {
      if (
        typeof data !== "object" ||
        data === null ||
        !("principalKey" in data) ||
        data.principalKey !== principalKey ||
        !("partition" in data)
      )
        return;
      const known = current.current;
      if (known === undefined || data.partition === accountPartition(known)) return;
      invalidateGitHubSnippets();
      void queryClient.invalidateQueries({ queryKey: githubAccountQuery(principalKey).queryKey });
    };
    return () => {
      channel.current = undefined;
      messages.close();
    };
  }, [principalKey, queryClient]);
  useEffect(() => {
    if (account !== undefined)
      channel.current?.postMessage({ principalKey, partition: accountPartition(account) });
  }, [principalKey, account]);
}

function accountPartition(account: GitHubAccountStatus): string {
  return JSON.stringify([account.github_user_id, account.connection_generation, account.state]);
}
