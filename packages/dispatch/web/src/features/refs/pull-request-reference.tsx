import { queryOptions, useQueries, useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";

import { api } from "../../api/client";
import { GITHUB } from "../../api/queries";
import { StatusGlyph } from "../../components/StatusGlyph";

/** A pull request's address and its source span. One parser serves Markdown and list projections. */
export interface PullRequestReference {
  readonly start: number;
  readonly end: number;
  readonly href: string;
  readonly key: string;
  readonly path: string;
}

/** The fields read from GitHub's own pull-request response, not a Dispatch wire shape. */
interface PullRequestDetails {
  readonly state?: string;
  readonly merged?: boolean;
  readonly body?: string | null;
  readonly title?: string;
}

export interface PullRequestReading extends PullRequestReference {
  readonly status: string | undefined;
  readonly title: string | undefined;
}

const PULL_REQUEST =
  /(?:https:\/\/github\.com\/([^/\s]+)\/([^/\s]+)\/pull\/(\d+)|([\w.-]+)\/([\w.-]+)#(\d+))/gu;
const NO_REFERENCES: readonly PullRequestReference[] = [];
const NO_READINGS: readonly PullRequestReading[] = [];

/** Full URLs and owner/repo#N name the same cache entry. A bare #N names no repository. */
export function pullRequestReferences(text: string): readonly PullRequestReference[] {
  let found: PullRequestReference[] | undefined;
  for (const match of text.matchAll(PULL_REQUEST)) {
    const repository = `${match[1] ?? match[4]}/${match[2] ?? match[5]}`;
    const number = match[3] ?? match[6];
    const start = match.index ?? 0;
    found ??= [];
    found.push({
      start,
      end: start + match[0].length,
      href: `https://github.com/${repository}/pull/${number}`,
      key: `${repository}#${number}`,
      path: `repos/${repository}/pulls/${number}`,
    });
  }
  return found ?? NO_REFERENCES;
}

export const pullRequestQuery = (reference: PullRequestReference) =>
  queryOptions({
    ...GITHUB,
    // Preserve the row's existing cache name, now shared by its unit in every surface.
    queryKey: ["github-link", reference.href],
    queryFn: async (): Promise<PullRequestDetails> => (await api.githubRest(reference.path)).json(),
    retry: false,
  });

function reading(
  reference: PullRequestReference,
  details: PullRequestDetails | undefined
): PullRequestReading {
  return {
    ...reference,
    status:
      details === undefined
        ? undefined
        : details.merged
          ? "done"
          : details.state === "closed"
            ? "cancelled"
            : "in_progress",
    title: details?.title,
  };
}

/** A list reads once per distinct PR, never once per appearance, and reads nothing without one. */
export function usePullRequestReferences(text: string): readonly PullRequestReading[] {
  const references = useMemo(() => pullRequestReferences(text), [text]);
  const distinct = useMemo(
    () =>
      references.length === 0
        ? NO_REFERENCES
        : [...new Map(references.map((reference) => [reference.href, reference])).values()],
    [references]
  );
  const queries = useQueries({ queries: distinct.map(pullRequestQuery) });
  if (references.length === 0) return NO_READINGS;
  const answers = new Map(
    distinct.map((reference, index) => [reference.href, queries[index]?.data])
  );
  return references.map((reference) => reading(reference, answers.get(reference.href)));
}

/** The shared unit: an unbroken state mark and repository key, followed by a wrapping title
 * in the full form. A row keeps only the prefix. The surrounding host owns the link. */
export function PullRequestUnit({
  reference,
  form,
}: {
  readonly reference: PullRequestReading;
  readonly form: "row" | "full";
}): ReactNode {
  const title = form === "full" ? reference.title : undefined;
  return (
    <>
      <span className="whitespace-nowrap">
        {reference.status === undefined ? null : (
          <>
            <StatusGlyph status={reference.status} />
            {"\u00a0"}
          </>
        )}
        {reference.key}
        {title === undefined ? "" : "\u00a0"}
      </span>
      {title}
    </>
  );
}

/** A Markdown portal reads by the same key and draws the same unit as a row. */
export function ReadPullRequest({
  reference,
}: {
  readonly reference: PullRequestReference;
}): ReactNode {
  const query = useQuery(pullRequestQuery(reference));
  return <PullRequestUnit form="full" reference={reading(reference, query.data)} />;
}

export interface PullRequestAnchor {
  readonly anchor: HTMLElement;
  readonly reference: PullRequestReference;
  readonly written: string;
  readonly key: string;
}

const REFERENCE = "data-pull-request-reference";
const WRITTEN = "data-pull-request-written";

/** Find PRs outside code and keep a worded Markdown link's own words. This runs only in the
 * opted-in full mode, before the shared host pass removes links from a control's contents. */
export function linkifyPullRequests(root: HTMLElement): void {
  for (const link of root.querySelectorAll<HTMLAnchorElement>("a[href]")) {
    if (link.closest("code, pre") !== null) continue;
    const reference = pullRequestReferences(link.getAttribute("href") ?? "")[0];
    if (reference === undefined) continue;
    const written = link.textContent ?? "";
    if (written !== reference.href && written !== reference.key) continue;
    link.setAttribute(REFERENCE, reference.href);
    link.setAttribute(WRITTEN, written);
  }
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  const texts: Text[] = [];
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    if (
      node instanceof Text &&
      node.parentElement?.closest("a, code, pre, [data-row-reference]") == null
    )
      texts.push(node);
  }
  for (const node of texts) {
    const references = pullRequestReferences(node.data);
    if (references.length === 0) continue;
    const pieces: (string | HTMLElement)[] = [];
    let at = 0;
    for (const reference of references) {
      pieces.push(node.data.slice(at, reference.start));
      const link = document.createElement("a");
      link.href = reference.href;
      const written = node.data.slice(reference.start, reference.end);
      link.textContent = written;
      link.setAttribute(REFERENCE, reference.href);
      link.setAttribute(WRITTEN, written);
      pieces.push(link);
      at = reference.end;
    }
    pieces.push(node.data.slice(at));
    node.replaceWith(...pieces);
  }
}

/** Portal hosts are collected after the normal host pass, so an inert host remains a span. */
export function collectPullRequestAnchors(root: HTMLElement): readonly PullRequestAnchor[] {
  const anchors: PullRequestAnchor[] = [];
  for (const anchor of root.querySelectorAll<HTMLElement>(`[${REFERENCE}]`)) {
    const reference = pullRequestReferences(anchor.getAttribute(REFERENCE) ?? "")[0];
    if (reference === undefined) continue;
    anchors.push({
      anchor,
      reference,
      written: anchor.getAttribute(WRITTEN) ?? reference.key,
      key: `${anchors.length}-${reference.href}`,
    });
    anchor.replaceChildren();
  }
  return anchors;
}
