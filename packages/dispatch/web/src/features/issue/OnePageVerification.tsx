import { useQuery } from "@tanstack/react-query";
import { lazy, type ReactNode, Suspense, useCallback, useLayoutEffect, useRef } from "react";

import { issueCoverageQuery } from "../../api/queries";
import { CopiedRun } from "../../components/CopiedRun";
import { focusLost, focusOwnStop } from "../../components/focus-place";
import { QueryError } from "../../components/QueryError";
import { checkWhenWords } from "../issue-page/attribute-words";
import type { RoleDocumentTabProps } from "../issue-page/role-document-tab";
import { FramedReference } from "../refs/DispatchPicture";
import {
  type ChecksPlace,
  type ScreenshotProps,
  type UnreadableProps,
  VerificationTab,
  type WhenProps,
} from "../verification/VerificationTab";
import { BelowDocument } from "./below-document";

const ServedChecks = lazy(() => import("./ServedChecks"));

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

export function OnePageVerification(props: RoleDocumentTabProps): ReactNode {
  const active = props.active ?? true;
  const coverage = useQuery({ ...issueCoverageQuery(props.issueKey), enabled: active });
  const here = coverage.data?.requirements?.map((statement) => statement.ref) ?? [];
  const settled = props.documentSettled && !coverage.isPending;
  return (
    <BelowDocument settled={settled}>
      <VerificationTab
        {...props}
        Run={CopiedRun}
        Screenshot={ScreenshotPicture}
        Unreadable={RetryLine}
        When={WhenWords}
        documentSettled={settled}
        placed={(check) => check.serves?.some((ref) => here.includes(ref)) === true}
        useLanding={useLandOnFirstCheck}
      />
      <Suspense fallback={null}>
        <ServedChecks
          Run={CopiedRun}
          Screenshot={ScreenshotPicture}
          When={WhenWords}
          active={active}
          issueKey={props.issueKey}
        />
      </Suspense>
    </BelowDocument>
  );
}
