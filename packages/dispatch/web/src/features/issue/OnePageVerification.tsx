import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useLayoutEffect, useRef } from "react";
import { Link } from "react-router-dom";

import { heldIssueQuery, standingResultsQuery } from "../../api/queries";
import { CopiedRun } from "../../components/CopiedRun";
import { focusLost, focusOwnStop } from "../../components/focus-place";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import { checkWhenWords } from "../issue-page/attribute-words";
import type { RoleDocumentTabProps } from "../issue-page/role-document-tab";
import { FramedReference } from "../refs/DispatchPicture";
import { buildIssuePath } from "../refs/page-routes";
import {
  Check,
  type ChecksPlace,
  type ScreenshotProps,
  type UnreadableProps,
  VerificationTab,
  type WhenProps,
} from "../verification/VerificationTab";

function WhenWords({ when }: WhenProps): ReactNode {
  return checkWhenWords(when);
}

function ScreenshotPicture({ reference }: ScreenshotProps): ReactNode {
  return (
    <span className="block w-full" data-testid="verification-result-picture">
      <FramedReference reference={reference} />
    </span>
  );
}

function RetryLine({ error, failure, held, retry, retrying }: UnreadableProps): ReactNode {
  const line = useCallback((element: HTMLDivElement | null) => {
    if (element === null) return undefined;
    return () => {
      const holder = element.parentElement;
      if (holder === null || !element.contains(document.activeElement)) return;
      queueMicrotask(() => {
        if (!holder.isConnected || !focusLost()) return;
        const landing = holder.querySelector(":scope > ul > li") ?? holder;
        if (landing instanceof HTMLElement) focusOwnStop(landing);
      });
    };
  }, []);
  return (
    <div data-testid="verification-error" ref={line}>
      <QueryError
        error={error}
        failure={failure}
        message={held ? "Could not refresh the checks." : "Could not load the checks."}
        onRetry={retry}
        retrying={retrying}
      />
    </div>
  );
}

function useLandOnFirstCheck({ active, pending, rows }: ChecksPlace): void {
  const owed = useRef(false);
  useLayoutEffect(() => {
    owed.current = active;
  }, [active]);
  useLayoutEffect(() => {
    if (!owed.current || pending) return;
    owed.current = false;
    const first = rows.current?.firstElementChild;
    const hidden = document.activeElement?.closest("[hidden]") ?? null;
    if (first instanceof HTMLElement && (focusLost() || hidden !== null)) focusOwnStop(first);
  });
}

function ChildChecks({ active, childKey }: { active: boolean; childKey: string }): ReactNode {
  const results = useQuery({ ...standingResultsQuery(childKey, true), enabled: active });
  const checks = results.data?.checks ?? [];
  if (checks.length === 0 && !results.isError) return null;
  return (
    <div className="space-y-3" data-testid="verification-child">
      <div className="flex flex-wrap items-baseline gap-x-2">
        <Link
          className={`dispatch-inline-link text-xs font-medium ${textMutedOnCanvas}`}
          data-testid="verification-child-key"
          to={buildIssuePath({ key: childKey, kind: "verification" })}
        >
          {childKey}
        </Link>
      </div>
      {results.isError ? (
        <QueryError
          error={results.error}
          failure={results.errorUpdateCount}
          message={`Could not load the checks of ${childKey}.`}
          onRetry={() => results.refetch()}
          retrying={results.fetchStatus !== "idle"}
        />
      ) : null}
      {checks.length === 0 ? null : (
        <ul aria-label={`Checks of ${childKey}`} className="space-y-3">
          {checks.map((check) => (
            <Check
              Run={CopiedRun}
              Screenshot={ScreenshotPicture}
              When={WhenWords}
              active={active}
              check={check}
              issueKey={childKey}
              key={check.block_id}
            />
          ))}
        </ul>
      )}
    </div>
  );
}

function ChildrenChecks({ active, issueKey }: { active: boolean; issueKey: string }): ReactNode {
  const client = useQueryClient();
  const children = useQuery({ ...heldIssueQuery(client, issueKey), enabled: false }).data?.children;
  return (children ?? []).map((child) => (
    <ChildChecks active={active} childKey={child.key} key={child.key} />
  ));
}

export function OnePageVerification(props: RoleDocumentTabProps): ReactNode {
  return (
    <>
      <VerificationTab
        {...props}
        Run={CopiedRun}
        Screenshot={ScreenshotPicture}
        Unreadable={RetryLine}
        When={WhenWords}
        useLanding={useLandOnFirstCheck}
      />
      <ChildrenChecks active={props.active ?? true} issueKey={props.issueKey} />
    </>
  );
}
