import type { GitHubAccountStatus } from "@legion/contracts";
import { queryOptions, useQueryClient } from "@tanstack/react-query";
import { useEffect, useEffectEvent, useRef } from "react";

import { invalidateGitHubSnippets } from "../features/refs/github-snippets";
import { api } from "./client";
import { backgroundRead, readingAs } from "./read-purpose";

export const githubAccountQuery = (principalKey: string | undefined) =>
  queryOptions({
    queryKey: ["github-account", principalKey],
    queryFn: () => api.getGitHubAccount(),
    enabled: principalKey !== undefined,
  });

export function useGitHubAccountSharing(
  principalKey: string | undefined,
  account: GitHubAccountStatus | undefined
): void {
  const queryClient = useQueryClient();
  const changedElsewhere = useEffectEvent(
    (partition: unknown) => account !== undefined && partition !== accountPartition(account)
  );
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
      if (!changedElsewhere(data.partition)) return;
      invalidateGitHubSnippets();
      void readingAs(backgroundRead(), () =>
        queryClient.invalidateQueries({ queryKey: githubAccountQuery(principalKey).queryKey })
      );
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
