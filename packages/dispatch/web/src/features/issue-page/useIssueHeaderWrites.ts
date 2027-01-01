import { useQuery, useQueryClient } from "@tanstack/react-query";
import { createContext, createElement, memo, type ReactNode, useContext } from "react";

import {
  api,
  apiErrorCodeIn,
  apiErrorMessage,
  claimReleaseRequest,
  issuePatchRequest,
} from "../../api/client";
import { landIssueWrite, mergeIssue } from "../../api/issue-cache";
import { useKeyedMutationState } from "../../api/pending-writes";
import { userStateQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { Issue, IssueDetails, UserIssueState, UserState } from "../../api/types";
import { type SubmitGuard, useSubmitGuard } from "../../hooks/useSubmitGuard";
import {
  type IssueStatusMove,
  useIssueStatusMove,
} from "../issue/parent-status/useIssueStatusMove";
import { stateForIssue } from "../issue/pins";
import { type IssueDrafts, type IssueUpdateInput, useIssueDrafts } from "../issue/useIssueDrafts";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import {
  type KeyedPress,
  type KeyedWriteOptions,
  type KeyedWriteResult,
  useKeyedWrite,
} from "../writes/useKeyedWrite";
import { CONTROL_LABELS, issueStatusWord } from "./page-words";
import { PROPERTY_LABELS } from "./property-labels";

const titleRefusals = new Set(["CAP_EXCEEDED", "ISSUE_CLOSED"]);

export function statusPickOnly(input: IssueUpdateInput | undefined): boolean {
  return input !== undefined && Object.keys(input).length === 1 && input.status !== undefined;
}

const WRITTEN_FIELD_NAMES: Readonly<Record<keyof IssueUpdateInput, string>> = {
  parent: PROPERTY_LABELS.parent,
  route: CONTROL_LABELS.route,
  status: PROPERTY_LABELS.status,
  title: PROPERTY_LABELS.title,
};

export function issueUpdateLabel(key: string, input: IssueUpdateInput): string {
  if (input.status !== undefined) return `${key} set to ${issueStatusWord(input.status)}`;
  const fields = (Object.keys(input) as (keyof IssueUpdateInput)[]).map(
    (field) => WRITTEN_FIELD_NAMES[field]
  );
  return fields.length === 0 ? `${key} saved` : `${fields.join(" and ")} of ${key} saved`;
}

export interface IssueHeaderWrites {
  readonly drafts: IssueDrafts;
  readonly updateIssue: KeyedWriteResult<Issue, IssueFieldsSave, unknown>;
  readonly labels: KeyedWriteResult<Issue, IssueLabelsSave, unknown>;
  readonly pin: KeyedWriteResult<UserIssueState, IssuePinSave, PinRollback>;
  readonly pinGuard: SubmitGuard;
  readonly togglePin: () => void;
  readonly releaseClaim: KeyedWriteResult<Issue, string, unknown>;
  readonly pendingStatus: string | undefined;
  readonly statusSaving: boolean;
  readonly pickStatus: (next: string) => void;
  readonly requestStatus: (next: string) => void;
  readonly statusMove: Pick<IssueStatusMove, "question" | "refusal">;
  readonly parentSaveFailed: boolean;
  readonly parentError: string;
  readonly titleRefusal: string | null;
}

export interface IssueFieldsSave {
  readonly input: IssueUpdateInput;
  readonly issueKey: string;
}

export interface IssueLabelsSave {
  readonly issueKey: string;
  readonly labels: string[];
}

export interface IssuePinSave {
  readonly issueKey: string;
  readonly pinned: boolean;
}

interface PinRollback {
  readonly previous: UserState | undefined;
}

export function useIssueHeaderWrites(
  issue: IssueDetails,
  state: UserIssueState
): IssueHeaderWrites {
  const queryClient = useQueryClient();
  const releaseClaim = useKeyedWrite({
    request: (issueKey: string) => claimReleaseRequest(issueKey),
    target: () => undefined,
    write: (issueKey, bounds) => api.releaseIssueClaim(issueKey, bounds),
    inline: true,
    label: (issueKey) => `Claim on ${issueKey} released`,
    onSuccess: (next) => {
      if (next !== null) mergeIssue(queryClient, next);
      void queryClient.invalidateQueries({ queryKey: ["issues"] });
    },
  });
  const mutationKey = ["issue-update", issue.key];
  const fieldWrite: KeyedWriteOptions<Issue, IssueFieldsSave, unknown> = {
    mutationKey,
    label: ({ input, issueKey }) => issueUpdateLabel(issueKey, input),
    target: ({ issueKey }) => `issue:${issueKey}`,
    request: ({ input, issueKey }) => issuePatchRequest(issueKey, input),
    onSuccess: (next, { input, issueKey }) => {
      landIssueWrite(queryClient, issueKey, next);
      drafts.onIssueSuccess(next ?? issue, input);
    },
  };
  const statusMove = useIssueStatusMove(issue);
  const updateIssue = useKeyedWrite({
    ...fieldWrite,
    inline: ({ input }) => !statusPickOnly(input),
    onError: (error, { input, issueKey }) => {
      statusMove.onError(error, issueKey, input);
    },
    onSettled: (_data, error) => {
      drafts.onIssueSettled(error);
    },
  });
  const statusWrite = useKeyedWrite({
    ...fieldWrite,
    inline: false,
    onError: (error, { input, issueKey }) => {
      statusMove.onError(error, issueKey, input);
    },
  });
  const labels = useKeyedWrite({
    label: ({ issueKey }: IssueLabelsSave) => `Labels of ${issueKey}`,
    target: ({ issueKey }) => `issue:${issueKey}`,
    request: ({ issueKey, labels: next }) => issuePatchRequest(issueKey, { labels: next.slice(1) }),
    onSuccess: (next, { issueKey }) => {
      landIssueWrite(queryClient, issueKey, next);
    },
  });
  const drafts = useIssueDrafts(issue, {
    mutate: (input) => updateIssue.mutate({ input, issueKey: issue.key }),
    retry: updateIssue.retry,
    variables: updateIssue.variables?.input,
  });
  const pinGuard = useSubmitGuard();
  const pin = useKeyedWrite({
    holds: () => ({ keys: [userStateQuery().queryKey] }),
    label: ({ issueKey, pinned }: IssuePinSave) => `${issueKey} ${pinned ? "pinned" : "unpinned"}`,
    method: "PUT",
    write: ({ issueKey, pinned }, bounds) => api.putIssueState(issueKey, { pinned }, bounds),
    onSettled: () => {
      pinGuard.release();
      void queryClient.invalidateQueries({ queryKey: userStateQuery().queryKey });
      void queryClient.invalidateQueries({ exact: true, queryKey: ["issues", "pinned"] });
    },
    onMutate: async ({ issueKey, pinned }) => {
      await queryClient.cancelQueries({ queryKey: userStateQuery().queryKey });
      const previous = queryClient.getQueryData<UserState>(userStateQuery().queryKey);
      const shown = issueKey === issue.key ? state : stateForIssue(previous, issueKey);
      queryClient.setQueryData<UserState>(userStateQuery().queryKey, (current) => ({
        ...current,
        [issueKey]: { ...shown, pinned },
      }));
      return { previous };
    },
    onError: (_error, { issueKey }, context) => {
      queryClient.setQueryData<UserState>(userStateQuery().queryKey, (current) => ({
        ...current,
        [issueKey]: stateForIssue(context?.previous, issueKey),
      }));
    },
    onSuccess: (next, { issueKey }) => {
      if (next === null) return;
      replaceQueryData<UserState>(queryClient, userStateQuery().queryKey, (current) => ({
        ...current,
        [issueKey]: next,
      }));
    },
  });

  const pendingStatuses = useKeyedMutationState({
    filters: { exact: true, mutationKey, status: "pending" },
    select: (mutation) => {
      const press = mutation.state.variables as KeyedPress<IssueFieldsSave> | undefined;
      return press?.variables.input.status;
    },
  });
  const pickStatus = (next: string) => {
    statusMove.move(next, () =>
      statusWrite.mutate({ input: { status: next }, issueKey: issue.key })
    );
  };
  const requestStatus = (next: string) => {
    statusMove.move(next, () => drafts.requestStatusSubmit(next));
  };
  const pendingStatus =
    statusMove.pending ?? pendingStatuses.filter((status) => status !== undefined).at(-1);
  const statusSaving = pendingStatus !== undefined;
  return {
    drafts,
    labels,
    parentError:
      updateIssue.error instanceof SendStoppedError
        ? stoppedWriteNote("the new parent", "saved", {
            anew: "Saving it again sends it as a new write.",
          })
        : apiErrorMessage(updateIssue.error, "Could not save parent."),
    parentSaveFailed: updateIssue.isError && updateIssue.variables?.input.parent !== undefined,
    pendingStatus,
    pickStatus,
    pin,
    pinGuard,
    releaseClaim,
    requestStatus,
    statusMove,
    statusSaving,
    togglePin: () =>
      pinGuard.guard(() => pin.mutate({ issueKey: issue.key, pinned: !state.pinned })),
    titleRefusal:
      updateIssue.isError &&
      updateIssue.variables?.input.title !== undefined &&
      apiErrorCodeIn(updateIssue.error, titleRefusals)
        ? updateIssue.error.message
        : null,
    updateIssue,
  };
}

const IssueWritesContext = createContext<IssueHeaderWrites | null>(null);

const IssueWritesChildren = createContext<ReactNode>(null);

export function IssueWritesProvider({
  children,
  issue,
}: {
  readonly children: ReactNode;
  readonly issue: IssueDetails;
}): ReactNode {
  return createElement(
    IssueWritesChildren.Provider,
    { value: children },
    createElement(IssueWritesHost, { issue })
  );
}

const IssueWritesHost = memo(function IssueWritesHost({
  issue,
}: {
  readonly issue: IssueDetails;
}): ReactNode {
  const state = useQuery({ ...userStateQuery(), enabled: false }).data;
  const writes = useIssueHeaderWrites(issue, stateForIssue(state, issue.key));
  return createElement(IssueWritesContext.Provider, { value: writes }, createElement(HeldChildren));
});

function HeldChildren(): ReactNode {
  return useContext(IssueWritesChildren);
}

export function useIssueWrites(): IssueHeaderWrites {
  const writes = useContext(IssueWritesContext);
  if (writes === null) throw new Error("useIssueWrites needs an IssueWritesProvider above it");
  return writes;
}
