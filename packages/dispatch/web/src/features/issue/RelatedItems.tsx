import { relatedCheckFormOf, relatedCheckSearchWords } from "@legion/contracts/related-forms";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect, useRef, useState } from "react";

import { standsFailed } from "../../api/read-failure";
import { readerOf, requestQueryRead } from "../../api/read-purpose";
import { useReadRetry } from "../../api/read-retry";
import type { SearchOwner, Suggestions, WriteSuggestion } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { badgeLow } from "../../theme/classes";
import {
  linkHoverText,
  linkText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { statusText } from "../project/board-model";
import { kindLabel, searchResultKind } from "../search/search-model";
import { RELATED_DEBOUNCE_MS, RELATED_TITLE_MIN } from "./related-timing";

/**
 * The check's answer for the title in the box, and whether that answer is still out. The query
 * key holds the title it answers, so react-query aborts a superseded check's request (its
 * `signal`) and an answer to an older title can never be stored under the key this title makes.
 * Typing opens no scope of a person's read (`read-purpose.ts`), so the debounce asks for the
 * check of the title it settles, under the project the dialog holds as it ends, before the update
 * that enables it (`requestQueryRead`): the check answers the person typing. A title typed away
 * from and back to before the debounce settles another keeps its check mounted, so the debounce
 * also promotes a background refresh of that check already out.
 */
function useRelatedItems(project: string, title: string) {
  const queryClient = useQueryClient();
  const trimmed = title.trim();
  const [debounced, setDebounced] = useState("");
  const currentProject = useRef(project);
  currentProject.current = project;
  useEffect(() => {
    const timeout = window.setTimeout(() => {
      requestQueryRead(queryClient, ["related", currentProject.current, trimmed]);
      setDebounced(trimmed);
    }, RELATED_DEBOUNCE_MS);
    return () => window.clearTimeout(timeout);
  }, [queryClient, trimmed]);
  const enabled = project !== "" && debounced.length >= RELATED_TITLE_MIN;
  // What is shown follows the same floor over the title in the box rather than the debounced
  // copy, so the section empties the moment the reader clears the box and nothing restates the
  // rule outside this hook.
  const shown = project !== "" && trimmed.length >= RELATED_TITLE_MIN;
  const queryKey = ["related", project, debounced];
  const query = useQuery({
    enabled,
    // This check opts out of the app's `staleTime: 30_000` (`web/src/main.tsx`) and of
    // react-query's five-minute `gcTime`: nothing invalidates this key, and the answer is
    // advice about what exists right now, so an answer kept from before an issue was filed
    // would tell the reader the opposite of the truth. Every settled title is asked fresh, and
    // the debounce bounds how often that is.
    gcTime: 0,
    queryFn: (context) =>
      readerOf(context).relatedItems(project, debounced, { signal: context.signal }),
    queryKey,
    staleTime: 0,
  });
  // A failed check keeps its failure and Retry while it is read again (`standsFailed`).
  const retry = useReadRetry(query, queryKey);
  // The answer on screen is always the answer to the title in the box: while the debounced copy
  // lags the box, what the query holds answers a title the reader has already left.
  return { query, retry, shown, trimmed, waiting: debounced !== trimmed };
}

/**
 * The related-item check over the title being typed, shown beside the draft so a duplicate is
 * seen before it is filed. The check's three forms are worded as the CLI words them
 * (`packages/envoy-client/src/related-check.ts`), so a check that never ran cannot be read as
 * one that found nothing. The section is always in the tree and polite, so each new answer is
 * announced rather than silently replacing the one a screen reader just read; while a check is
 * out it is `aria-busy`, so a reader hears the answer alone and not "Checking for related
 * items…" at every pause in their typing.
 */
export function RelatedItems({ project, title }: { project: string; title: string }): ReactNode {
  const { query, retry, shown, trimmed, waiting } = useRelatedItems(project, title);
  const failed = shown && !waiting && (query.isError || standsFailed(query));
  // The answer to the title in the box, once there is one: while a check is out, or while the
  // box has moved past the title the query answers, there is none to show.
  const answer = failed || waiting ? undefined : query.data;
  const checking = shown && !failed && answer === undefined;
  let body: ReactNode;
  if (!shown) {
    body = null;
  } else if (failed) {
    body = (
      <QueryError
        message="Could not check for related items."
        onRetry={() => void retry.retry()}
        retrying={retry.retrying}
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

/**
 * Exactly one of the check's three forms. Which form the answer holds is the contract's
 * judgement (`relatedCheckFormOf`), the same one the CLI reads; this only renders it.
 * `title_matches` is not shown: this route writes nothing, so no title overlap was forced past.
 */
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
          {/* A server predating the forms names no search mode, so the heading names none. */}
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

/** A suggestion's kind as the badge says it. The kind reaches the browser as the string the route
 *  table declares, so one this build has no word for is shown as the server wrote it rather than
 *  dropped. */
function itemKindLabel(kind: string): string {
  const known = searchResultKind(kind);
  return known === undefined ? kind : kindLabel(known);
}

/** Where a suggestion's owner stands: an issue's lifecycle status, a document's `project/slug`.
 *  `SearchOwner` is one flat shape whose issue fields are absent on a document and the other way
 *  round, so each is read where it is and an owner carrying neither reads as nothing. */
function ownerStanding(owner: SearchOwner): string {
  const status = owner.status;
  if (status !== undefined) {
    return statusText(status);
  }
  const { project, slug } = owner;
  return project === undefined || slug === undefined ? "" : `${project}/${slug}`;
}

/** The owner as the link names it: an issue's `KEY Title`, a document's name. An owner missing
 *  the fields its kind carries names itself by its kind, which is all the row then knows. */
function ownerLabel(owner: SearchOwner): string {
  const { key, title } = owner;
  if (key !== undefined) {
    return title === undefined ? key : `${key} ${title}`;
  }
  return owner.name ?? owner.kind;
}

/**
 * One item: its kind, where it stands, and a link whose whole text is the owner's label, so a
 * screen reader's link list names the item and nothing else. It opens in a new tab, since the
 * draft in the dialog would be lost by navigating away from it.
 */
function RelatedItemRow({ item }: { item: WriteSuggestion }): ReactNode {
  const { owner } = item;
  return (
    <li className="min-w-0">
      <div
        className={`flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5 text-xs ${textMutedOnSurface}`}
      >
        <span className={`rounded-full px-2 py-0.5 font-medium ${badgeLow.bg} ${badgeLow.text}`}>
          {itemKindLabel(item.kind)}
        </span>
        <span className="min-w-0 [overflow-wrap:anywhere]">{ownerStanding(owner)}</span>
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

/**
 * `No related-item check was made: <reason>.` and the words to search by hand: `searchQuery`
 * when the server chose them, else the first three words of four or more letters in the title.
 * It names words rather than a search, because the palette cannot be opened without losing the
 * draft; with no such word it says what to search for instead of guessing.
 */
function notMadeText(reason: string, title: string, searchQuery?: string): string {
  const found = searchQuery?.trim() || relatedCheckSearchWords(title);
  const words = found === "" ? "two or three of its words" : `“${found}”`;
  return `No related-item check was made: ${reason}. Search Dispatch for ${words} before you rely on this being new.`;
}
