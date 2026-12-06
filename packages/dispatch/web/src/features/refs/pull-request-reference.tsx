import { parseGitHubAddress } from "@legion/contracts/github-addresses";
import { referenceSpans } from "@legion/contracts/reference-spans";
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

/** A repository's pull request written short, `owner/repo#N`. */
const SHORT_FORM = /([\w.-]+)\/([\w.-]+)#(\d+)/gu;
const NO_REFERENCES: readonly PullRequestReference[] = [];
const NO_READINGS: readonly PullRequestReading[] = [];

/** The pull request `number` of `owner/name` written at `[start, end)`, under the one address
 *  every form of it shares. */
function pullRequestAt(
  start: number,
  end: number,
  owner: string,
  name: string,
  number: string | number
): PullRequestReference {
  const repository = `${owner}/${name}`;
  return {
    start,
    end,
    href: `https://github.com/${repository}/pull/${number}`,
    key: `${repository}#${number}`,
    path: `repos/${repository}/pulls/${number}`,
  };
}

/**
 * Every pull request `text` names, in its order. Full URLs and owner/repo#N name the same cache
 * entry. A URL names one wherever the issue card's own reader reads one (`Unfurl.tsx`'s
 * `referenceWords`): an `http://` or `https://` span of the one span reader (`referenceSpans`)
 * that the web app's one reading of a GitHub address (`parseGitHubAddress`) reads as a pull
 * request, its host in any letter case, and its span is what the reader cuts it to. owner/repo#N
 * counts only outside every span, so no part of an address is a reference of its own. A bare #N
 * names no repository.
 */
export function pullRequestReferences(text: string): readonly PullRequestReference[] {
  let found: PullRequestReference[] | undefined;
  const spans = referenceSpans(text);
  for (const span of spans) {
    const address = span.value.startsWith("http") ? parseGitHubAddress(span.value) : undefined;
    if (address?.kind !== "pull") continue;
    found ??= [];
    found.push(
      pullRequestAt(
        span.start,
        span.start + span.value.length,
        address.owner,
        address.name,
        address.number
      )
    );
  }
  // The spans stand in order and never overlap, so one pass over them meets every short form.
  let next = 0;
  for (const match of text.matchAll(SHORT_FORM)) {
    const [written, owner, name, number] = match;
    if (owner === undefined || name === undefined || number === undefined) continue;
    const start = match.index ?? 0;
    const end = start + written.length;
    while ((spans[next]?.end ?? Number.POSITIVE_INFINITY) <= start) next += 1;
    if ((spans[next]?.start ?? Number.POSITIVE_INFINITY) < end) continue;
    found ??= [];
    found.push(pullRequestAt(start, end, owner, name, number));
  }
  return found === undefined ? NO_REFERENCES : found.sort((one, other) => one.start - other.start);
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

/** Find PRs outside code and keep a worded Markdown link's own words. A link whose words are its
 * own address, in whatever form the body wrote it, or the PR's key, draws the PR's unit. This runs
 * only in the opted-in full mode, before the shared host pass removes links from a control's
 * contents. */
export function linkifyPullRequests(root: HTMLElement): void {
  for (const link of root.querySelectorAll<HTMLAnchorElement>("a[href]")) {
    if (link.closest("code, pre") !== null) continue;
    const address = link.getAttribute("href") ?? "";
    const reference = pullRequestReferences(address)[0];
    if (reference === undefined) continue;
    const written = link.textContent ?? "";
    if (written !== address && written !== reference.href && written !== reference.key) continue;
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
