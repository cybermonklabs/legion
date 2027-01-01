import { relatedCheckFormOf, relatedCheckSearchWords } from "@legion/contracts/related-forms";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useEffect, useState } from "react";

import { api } from "../../api/client";
import { usePageRead } from "../../api/page-error";
import type { SearchOwner, Suggestions, WriteSuggestion } from "../../api/types";
import { StatusWord } from "../../components/list/status";
import { QueryError } from "../../components/QueryError";
import { badgeLow } from "../../theme/classes";
import {
  linkHoverText,
  linkText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { kindLabel, searchResultKind } from "../search/search-model";
import { RELATED_DEBOUNCE_MS, RELATED_TITLE_MIN } from "./related-timing";

function useRelatedItems(project: string, title: string) {
  const trimmed = title.trim();
  const [debounced, setDebounced] = useState("");
  useEffect(() => {
    const timeout = window.setTimeout(() => setDebounced(trimmed), RELATED_DEBOUNCE_MS);
    return () => window.clearTimeout(timeout);
  }, [trimmed]);
  const enabled = project !== "" && debounced.length >= RELATED_TITLE_MIN;
  const shown = project !== "" && trimmed.length >= RELATED_TITLE_MIN;
  const queryKey = ["related", project, debounced];
  const query = useQuery({
    enabled,
    gcTime: 0,
    queryFn: ({ signal }) => api.relatedItems(project, debounced, { signal }),
    queryKey,
    staleTime: 0,
  });
  const read = usePageRead(queryKey, query);
  return { query, read, shown, trimmed, waiting: debounced !== trimmed };
}

export function RelatedItems({ project, title }: { project: string; title: string }): ReactNode {
  const { query, read, shown, trimmed, waiting } = useRelatedItems(project, title);
  const failed = shown && !waiting && read.replaced;
  const answer = failed || waiting ? undefined : query.data;
  const checking = shown && !failed && answer === undefined;
  let body: ReactNode;
  if (!shown) {
    body = null;
  } else if (failed) {
    body = (
      <QueryError
        message="Could not check for related items."
        onRetry={() => void query.refetch()}
        reads={[query]}
      />
    );
  } else if (answer === undefined) {
    body = <p className={textMutedOnSurface}>Checking for related items…</p>;
  } else {
    body = <RelatedForm suggestions={answer} title={trimmed} />;
  }
  return (
    <section
      aria-busy={checking}
      aria-label="Related items"
      aria-live="polite"
      className="space-y-2 text-sm"
    >
      {body}
    </section>
  );
}

function RelatedForm({
  suggestions,
  title,
}: {
  suggestions: Suggestions;
  title: string;
}): ReactNode {
  const check = relatedCheckFormOf(suggestions);
  if (check.form === "not_made") {
    return (
      <p className={textMutedOnSurface}>{notMadeText(check.reason, title, check.searchQuery)}</p>
    );
  }
  if (check.form === "items") {
    return (
      <>
        <p className={`font-medium ${textSecondaryOnSurface}`}>
          {}
          {check.mode === undefined
            ? "Related items:"
            : `Related items (searched by ${check.mode}):`}
        </p>
        <ul className="space-y-2">
          {check.related.map((item) => (
            <RelatedItemRow item={item} key={`${item.kind}:${item.id}`} />
          ))}
        </ul>
      </>
    );
  }
  return (
    <p className={textMutedOnSurface}>
      {check.mode === undefined
        ? "Related-item check searched and found nothing."
        : `Related-item check searched (${check.mode}) and found nothing.`}
    </p>
  );
}

function itemKindLabel(kind: string): string {
  const known = searchResultKind(kind);
  return known === undefined ? kind : kindLabel(known);
}

const STANDING_CLASS = "min-w-0 [overflow-wrap:anywhere]";

function ownerStanding(owner: SearchOwner): ReactNode {
  const status = owner.status;
  if (status !== undefined) {
    return <StatusWord className={STANDING_CLASS} status={status} wording="plain" />;
  }
  const { project, slug } = owner;
  return (
    <span className={STANDING_CLASS}>
      {project === undefined || slug === undefined ? "" : `${project}/${slug}`}
    </span>
  );
}

function ownerLabel(owner: SearchOwner): string {
  const { key, title } = owner;
  if (key !== undefined) {
    return title === undefined ? key : `${key} ${title}`;
  }
  return owner.name ?? owner.kind;
}

function RelatedItemRow({ item }: { item: WriteSuggestion }): ReactNode {
  const { owner } = item;
  return (
    <li className="min-w-0">
      <div
        // biome-ignore lint/plugin/literal-style: a header without a reviewed design keeps its spacing (INFRA-8370 R3)
        className={`flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5 text-xs ${textMutedOnSurface}`}
      >
        <span
          className={`inline-flex min-h-5 items-center rounded-full px-2 font-medium ${badgeLow.bg} ${badgeLow.text}`}
        >
          {itemKindLabel(item.kind)}
        </span>
        {ownerStanding(owner)}
      </div>
      <a
        className={`block min-w-0 [overflow-wrap:anywhere] ${linkText} ${linkHoverText}`}
        href={item.href}
        rel="noreferrer"
        target="_blank"
      >
        {ownerLabel(owner)}
      </a>
      {item.kind === "ask" ? (
        <p className={`text-xs ${textMutedOnSurface}`}>{relatedAskStanding(item.ask?.state)}</p>
      ) : null}
    </li>
  );
}

function relatedAskStanding(state: string | undefined): string {
  switch (state) {
    case "open":
      return "Open";
    case "answered":
      return "Answered";
    case "resolved":
      return "Closed";
    default:
      return "Answer state not reported";
  }
}

function notMadeText(reason: string, title: string, searchQuery?: string): string {
  const found = searchQuery?.trim() || relatedCheckSearchWords(title);
  const words = found === "" ? "two or three of its words" : `“${found}”`;
  return `No related-item check was made: ${reason}. Search Dispatch for ${words} before you rely on this being new.`;
}
