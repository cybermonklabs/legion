import type { Issue, IssueDetails, UserIssueState, UserState } from "@legion/contracts";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  createContext,
  createElement,
  memo,
  type ReactNode,
  useContext,
  useEffect,
  useRef,
  useState,
} from "react";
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
import { type SubmitGuard, useSubmitGuard } from "../../hooks/useSubmitGuard";
import {
  type IssueStatusMove,
  useIssueStatusMove,
} from "../issue/parent-status/useIssueStatusMove";
import { stateForIssue } from "../issue/pins";
import { type IssueDrafts, type IssueUpdateInput, useIssueDrafts } from "../issue/useIssueDrafts";
import { doubtedNote } from "../writes/keyed-write";
import {
  type KeyedPress,
  type KeyedWriteOptions,
  type KeyedWriteResult,
  useKeyedWrite,
} from "../writes/useKeyedWrite";
import { writesOf } from "../writes/useWrites";
import type { RowWrite } from "./details-error";
import { CONTROL_LABELS, issueStatusWord } from "./page-words";
import { PROPERTY_LABELS } from "./property-labels";

const titleRefusals = new Set(["CAP_EXCEEDED", "ISSUE_CLOSED"]);

const ISSUE_OUT_OF_REACH: ReadonlySet<string> = new Set([
  "ISSUE_NOT_FOUND",
  "PROJECT_NOT_FOUND",
  "PROJECT_SCOPE",
]);

export type DraftField = "parent" | "route" | "title";

const DRAFT_FIELDS: readonly DraftField[] = ["title", "route", "parent"];

export type FieldWrite = RowWrite<IssueFieldsSave>;

const NO_FIELD_WRITE: FieldWrite = {
  error: null,
  isError: false,
  isPending: false,
  submittedAt: 0,
  variables: undefined,
};

type FieldEnds = Readonly<Partial<Record<DraftField, FieldWrite>>>;

function withoutFields(ends: FieldEnds, input: IssueUpdateInput): FieldEnds {
  const dropped = DRAFT_FIELDS.filter((field) => input[field] !== undefined && field in ends);
  if (dropped.length === 0) return ends;
  return Object.fromEntries(
    Object.entries(ends).filter(([field]) => !dropped.includes(field as DraftField))
  );
}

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
  readonly statusesOut: readonly string[];
  readonly requestStatus: (next: string) => void;
  readonly statusWrite: KeyedWriteResult<Issue, IssueFieldsSave, unknown>;
  readonly statusMove: Pick<IssueStatusMove, "question" | "refusal">;
  readonly parentSaveFailed: boolean;
  readonly parentError: string;
  readonly titleRefusal: string | null;
  readonly fieldWrites: Readonly<Record<DraftField, FieldWrite>>;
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
  const [fieldEnds, setFieldEnds] = useState<FieldEnds>({});
  const shownWrite = useRef<FieldWrite>(NO_FIELD_WRITE);
  const updateIssue = useKeyedWrite({
    ...fieldWrite,
    inline: ({ input }) => !statusPickOnly(input),
    onError: (error, { input, issueKey }) => {
      statusMove.onError(error, issueKey, input);
    },
    onSettled: (_data, error, save) => {
      const ended = DRAFT_FIELDS.filter((field) => save.input[field] !== undefined);
      if (error !== null && ended.length > 0) {
        const { method, repeatActsAgain, submittedAt } = shownWrite.current;
        const end: FieldWrite = {
          error,
          isError: true,
          isPending: false,
          method,
          repeatActsAgain,
          submittedAt,
          variables: save,
        };
        setFieldEnds((ends) => ({
          ...ends,
          ...Object.fromEntries(ended.map((field) => [field, end])),
        }));
      }
      drafts.onIssueSettled(error);
    },
  });
  shownWrite.current = updateIssue;
  const statusWrite = useKeyedWrite({
    ...fieldWrite,
    inline: false,
    onError: (error, { input, issueKey }) => {
      statusMove.onError(error, issueKey, input);
    },
  });
  const statusOwns = statusWrite.owns;
  useEffect(() => {
    const writes = writesOf(queryClient);
    const target = `issue:${issue.key}`;
    const waiting = () =>
      writes
        .rows()
        .filter(
          (write) =>
            write.status === "queued" &&
            !write.sent &&
            write.target === target &&
            statusOwns(write.pressedKey)
        );
    let left = false;
    const stop = writes.onOutcome((outcome) => {
      if (
        outcome.kind === "refused" &&
        outcome.write.target === target &&
        apiErrorCodeIn(outcome.refusal, ISSUE_OUT_OF_REACH)
      ) {
        for (const write of waiting()) writes.discard(write.id);
      }
      if (left && waiting().length === 0) stop();
    });
    return () => {
      left = true;
      if (waiting().length === 0) stop();
    };
  }, [issue.key, queryClient, statusOwns]);
  const labels = useKeyedWrite({
    label: ({ issueKey }: IssueLabelsSave) => `Labels of ${issueKey}`,
    target: ({ issueKey }) => `issue:${issueKey}`,
    request: ({ issueKey, labels: next }) => issuePatchRequest(issueKey, { labels: next }),
    onSuccess: (next, { issueKey }) => {
      landIssueWrite(queryClient, issueKey, next);
    },
  });
  const drafts = useIssueDrafts(
    issue,
    {
      mutate: (input) => {
        setFieldEnds((ends) => withoutFields(ends, input));
        updateIssue.mutate({ input, issueKey: issue.key });
      },
      retry: updateIssue.retry,
      variables: updateIssue.variables?.input,
    },
    { sendQueuedAfterFailure: true }
  );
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
  const requestStatus = (next: string) => {
    statusMove.move(next, () =>
      statusWrite.mutate({ input: { status: next }, issueKey: issue.key })
    );
  };
  const statusesOut = [
    ...pendingStatuses.filter((status) => status !== undefined),
    ...statusMove.statusesOut,
  ];
  const pendingStatus = statusesOut.at(-1);
  const statusSaving = pendingStatus !== undefined;
  const newestInput = updateIssue.variables?.input;
  const fieldWriteOf = (field: DraftField): FieldWrite =>
    fieldEnds[field] ?? (newestInput?.[field] === undefined ? NO_FIELD_WRITE : updateIssue);
  const fieldWrites = {
    parent: fieldWriteOf("parent"),
    route: fieldWriteOf("route"),
    title: fieldWriteOf("title"),
  };
  return {
    drafts,
    fieldWrites,
    labels,
    parentError:
      doubtedNote(
        fieldWrites.parent.error,
        "the new parent",
        "saved",
        "Saving it again sends it as a new write."
      ) ?? apiErrorMessage(fieldWrites.parent.error, "Could not save parent."),
    parentSaveFailed: fieldWrites.parent.isError,
    pendingStatus,
    pin,
    pinGuard,
    releaseClaim,
    requestStatus,
    statusMove,
    statusWrite,
    statusSaving,
    statusesOut,
    togglePin: () =>
      pinGuard.guard(() => pin.mutate({ issueKey: issue.key, pinned: !state.pinned })),
    titleRefusal:
      fieldWrites.title.isError && apiErrorCodeIn(fieldWrites.title.error, titleRefusals)
        ? fieldWrites.title.error.message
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
