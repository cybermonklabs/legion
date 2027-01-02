import type { OpenPage } from "@legion/contracts/dispatch-api-v2";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { projectsQuery } from "../../api/queries";
import { LoadingLine } from "../../components/LoadingLine";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  surfaceBg,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { ActivityHeader, ActivityShell } from "../activity-shell/ActivityShell";
import { type ActivityScope, useActivityScope } from "../activity-shell/activity-address";
import { clockWords } from "../activity-shell/activity-words";
import { OpenGroups, TONE_TEXT } from "./OpenGroups";
import { openItems } from "./open-groups";
import { openPageQuery } from "./open-read";
import { countParts, OPEN_LOADING, OPEN_READ_FAILED, progressWords } from "./open-words";

function ScopeTitle({ scope, page }: { readonly page: OpenPage; readonly scope: ActivityScope }) {
  const projects = useQuery(projectsQuery());
  const project = projects.data?.find((one) => one.key === scope.project);
  const title = page.root?.title ?? project?.name ?? scope.project;
  return (
    <h1
      className={`min-w-0 flex-1 basis-3/5 truncate text-xl font-semibold @min-[40rem]/activity:basis-0 ${textPrimaryOnCanvas}`}
      title={title}
    >
      {title}
    </h1>
  );
}

function Head({ page, scope }: { readonly page: OpenPage; readonly scope: ActivityScope }) {
  const progress = progressWords(page);
  return (
    <>
      <ScopeTitle page={page} scope={scope} />
      {progress === "" ? null : (
        <span className={`whitespace-nowrap text-sm ${textMutedOnCanvas}`}>{progress}</span>
      )}
      <span
        className={`whitespace-nowrap text-xs @min-[40rem]/activity:ml-auto ${textMutedOnCanvas}`}
      >
        Data to <time dateTime={page.as_of}>{clockWords(page.as_of)}</time>
      </span>
    </>
  );
}

function CountLine({ from, page }: { readonly from: string; readonly page: OpenPage }): ReactNode {
  return (
    <p className={`mt-2 mb-3 text-sm ${textSecondaryOnCanvas}`}>
      {countParts(page, from).map((part, index) => (
        <span key={part.text}>
          {index === 0 ? null : " · "}
          <span
            className={`whitespace-nowrap ${part.tone === "bad" || part.tone === "still" ? TONE_TEXT[part.tone] : ""}`}
          >
            {part.figure === "" ? null : (
              <span
                className={`font-semibold ${part.tone === "plain" || part.tone === "work" ? textPrimaryOnCanvas : ""}`}
              >
                {part.figure}
              </span>
            )}
            {part.figure === "" ? part.text : ` ${part.text}`}
          </span>
        </span>
      ))}
    </p>
  );
}

function Work({ scope }: { readonly scope: ActivityScope }): ReactNode {
  const read = useQuery(openPageQuery(scope));
  if (read.isPending) return <LoadingLine>{OPEN_LOADING}</LoadingLine>;
  if (read.isError) {
    return (
      <QueryError
        error={read.error}
        message={`${OPEN_READ_FAILED} ${read.error.message}`}
        onRetry={() => read.refetch()}
        retrying={read.isFetching}
      />
    );
  }
  const { items, open: page, window } = read.data;
  return (
    <>
      <CountLine from={window.from} page={page} />
      <div className={`rounded-lg border ${borderDefault} ${surfaceBg}`}>
        <OpenGroups from={window.from} items={openItems(items)} page={page} />
      </div>
    </>
  );
}

function HeadOf({ scope }: { readonly scope: ActivityScope }): ReactNode {
  const page = useQuery(openPageQuery(scope)).data?.open;
  return page === undefined ? (
    <h1 className="sr-only">Activity</h1>
  ) : (
    <Head page={page} scope={scope} />
  );
}

export function ActivityOpenPage(): ReactNode {
  const [scope] = useActivityScope();
  const finishedSince = useQuery(openPageQuery(scope)).data?.window.from;
  return (
    <ActivityShell>
      <ActivityHeader finishedSince={finishedSince}>
        <HeadOf scope={scope} />
      </ActivityHeader>
      <Work scope={scope} />
    </ActivityShell>
  );
}
