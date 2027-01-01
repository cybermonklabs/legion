import type { IssueComponents, IssueComponentsInput, IssueDetails } from "@legion/contracts";
import type { ArchitectureTree } from "@legion/contracts/dispatch-api-v2";
import { useQueryClient } from "@tanstack/react-query";
import { issuePatchRequest } from "../../api/client";
import { componentsWritten } from "../../api/write-events";
import { predictTree } from "../architecture/logic/architecture-model";
import type { IssueStatus } from "../project/board-model";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";

export interface IssueComponentsWrite {
  error: string | null;
  pending: boolean;
  stopped: boolean;
  submit: (input: IssueComponentsInput) => Promise<boolean>;
}

interface Snapshot {
  details: readonly (readonly [IssueDetailKey, IssueDetails | undefined])[];
  tree: ArchitectureTree | undefined;
}

type IssueDetailKey = readonly [string, string] | readonly [string, string, string];

function predictComponents(input: IssueComponentsInput): IssueComponents | undefined {
  if (input.mode === "explicit") {
    return {
      ids: input.ids ?? [],
      inherited_from: null,
      mode: "explicit",
      reason: null,
      unknown: [],
    };
  }
  if (input.mode === "none") {
    return { ids: [], inherited_from: null, mode: "none", reason: input.reason ?? "", unknown: [] };
  }
  return undefined;
}

export function useIssueComponents(
  issue: Pick<IssueDetails, "key" | "project" | "status" | "title">
): IssueComponentsWrite {
  const queryClient = useQueryClient();
  const detailKeys: readonly IssueDetailKey[] = [
    ["issue", issue.key],
    ["issue", issue.key, "full"],
  ];
  const treeKey = ["architecture", issue.project] as const;
  const mutation = useKeyedWrite({
    holds: () => ({ endsOn: componentsWritten(issue.key), keys: [...detailKeys, treeKey] }),
    inline: true,
    label: () => `Components of ${issue.key}`,
    target: () => `issue:${issue.key}`,
    request: (input: IssueComponentsInput) => issuePatchRequest(issue.key, { components: input }),
    onMutate: async (input): Promise<Snapshot> => {
      await Promise.all([
        ...detailKeys.map((key) => queryClient.cancelQueries({ exact: true, queryKey: key })),
        queryClient.cancelQueries({ exact: true, queryKey: treeKey }),
      ]);
      const snapshot: Snapshot = {
        details: detailKeys.map((key) => [key, queryClient.getQueryData<IssueDetails>(key)]),
        tree: queryClient.getQueryData<ArchitectureTree>(treeKey),
      };
      const components = predictComponents(input);
      if (components !== undefined) {
        for (const key of detailKeys) {
          queryClient.setQueryData<IssueDetails>(key, (current) =>
            current === undefined ? undefined : { ...current, components }
          );
        }
      }
      queryClient.setQueryData<ArchitectureTree>(treeKey, (current) =>
        current === undefined
          ? undefined
          : predictTree(
              current,
              { ...issue, status: issue.status as IssueStatus },
              input,
              new Date().toISOString()
            )
      );
      return snapshot;
    },
    onError: (_error, _input, snapshot) => {
      for (const [key, details] of snapshot?.details ?? []) {
        if (details !== undefined) queryClient.setQueryData<IssueDetails>(key, details);
      }
      if (snapshot?.tree !== undefined) {
        queryClient.setQueryData<ArchitectureTree>(treeKey, snapshot.tree);
      }
    },
    onSettled: () =>
      Promise.all([
        queryClient.invalidateQueries({ queryKey: treeKey }),
        queryClient.invalidateQueries({ queryKey: ["issue"] }),
      ]),
  });
  return {
    error:
      mutation.error === null
        ? null
        : mutation.error instanceof SendStoppedError
          ? stoppedWriteNote(`the components of ${issue.key}`, "saved", {
              anew: "They are read again from Dispatch, and saving them again sends a new write.",
            })
          : mutation.error.message,
    pending: mutation.isPending,
    stopped: mutation.error instanceof SendStoppedError,
    submit: async (input) => {
      try {
        await mutation.mutateAsync(input);
        return true;
      } catch {
        return false;
      }
    },
  };
}
