import { useQueryClient } from "@tanstack/react-query";

import { issuePatchRequest } from "../../api/client";
import type {
  ArchitectureTree,
  ArchitectureTreeIssueRef,
  IssueComponents,
  IssueComponentsInput,
  IssueDetails,
} from "../../api/types";
import { componentsWritten } from "../../api/write-events";
import { predictTree } from "../architecture/logic/architecture-model";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";

export interface IssueComponentsWrite {
  error: string | null;
  pending: boolean;
  stopped: boolean;
  /** Saves the attachment; resolves once the save and the reads after it have ended, `true` where
   *  the server accepted it. */
  submit: (input: IssueComponentsInput) => Promise<boolean>;
}

interface Snapshot {
  details: IssueDetails | undefined;
  tree: ArchitectureTree | undefined;
}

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
  issue: ArchitectureTreeIssueRef & { project: string }
): IssueComponentsWrite {
  const queryClient = useQueryClient();
  const detailKey = ["issue", issue.key] as const;
  const treeKey = ["architecture", issue.project] as const;
  const mutation = useKeyedWrite({
    holds: () => ({ endsOn: componentsWritten(issue.key), keys: [detailKey, treeKey] }),
    inline: true,
    label: () => `Components of ${issue.key}`,
    target: () => `issue:${issue.key}`,
    request: (input: IssueComponentsInput) => issuePatchRequest(issue.key, { components: input }),
    onMutate: async (input): Promise<Snapshot> => {
      await Promise.all([
        queryClient.cancelQueries({ exact: true, queryKey: detailKey }),
        queryClient.cancelQueries({ exact: true, queryKey: treeKey }),
      ]);
      const snapshot: Snapshot = {
        details: queryClient.getQueryData<IssueDetails>(detailKey),
        tree: queryClient.getQueryData<ArchitectureTree>(treeKey),
      };
      const components = predictComponents(input);
      if (components !== undefined) {
        queryClient.setQueryData<IssueDetails>(detailKey, (current) =>
          current === undefined ? undefined : { ...current, components }
        );
      }
      queryClient.setQueryData<ArchitectureTree>(treeKey, (current) =>
        current === undefined
          ? undefined
          : predictTree(current, issue, input, new Date().toISOString())
      );
      return snapshot;
    },
    onError: (_error, _input, snapshot) => {
      if (snapshot?.details !== undefined) {
        queryClient.setQueryData<IssueDetails>(detailKey, snapshot.details);
      }
      if (snapshot?.tree !== undefined) {
        queryClient.setQueryData<ArchitectureTree>(treeKey, snapshot.tree);
      }
    },
    // Returned, so the press stays the reader's until both reads have drawn what the save did,
    // whatever it ended with.
    onSettled: () =>
      Promise.all([
        queryClient.invalidateQueries({ queryKey: treeKey }),
        // Every open issue, this one included: descendants inherit the change with no event of
        // their own.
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
