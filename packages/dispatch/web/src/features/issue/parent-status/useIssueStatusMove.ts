import type { IssueDetails } from "@legion/contracts";
import {
  isParentStatusConflict,
  issueClosesOverOpenChild,
  type ParentStatusQuestion,
  useParentStatusMove,
} from "./useParentStatusMove";

export interface IssueStatusMove {
  readonly move: (status: string, patch: () => unknown) => void;
  readonly onError: (
    error: unknown,
    key: string,
    input: { readonly status?: string | undefined }
  ) => void;
  readonly pending: string | undefined;
  readonly statusesOut: readonly string[];
  readonly question: ParentStatusQuestion | undefined;
  readonly refusal: unknown;
}

export function useIssueStatusMove(issue: Pick<IssueDetails, "children" | "key">): IssueStatusMove {
  const parentStatus = useParentStatusMove();
  return {
    move: (status, patch) => {
      void parentStatus.move({
        key: issue.key,
        patch,
        refusable: issueClosesOverOpenChild(issue, status),
        status,
      });
    },
    onError: (error, key, input) => {
      if (input.status !== undefined && isParentStatusConflict(error)) {
        void parentStatus.ask({ key, status: input.status }, error);
      }
    },
    pending: parentStatus.pending?.status,
    question: parentStatus.question,
    refusal: parentStatus.refusal,
    statusesOut: parentStatus.picks.map(({ status }) => status),
  };
}
