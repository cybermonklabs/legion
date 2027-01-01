import { type FetchStatus, useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { useLocation } from "react-router-dom";

import { issueQuery, referenceTargetsQuery } from "../../api/queries";
import type { DisplayTree, IssueDetails } from "../../api/types";
import { keptConversationSwitch } from "../issue/conversation-switch";
import { addAskedReference } from "../refs/asked-references";
import { buildIssuePath } from "../refs/page-routes";
import { type PublishedReferences, usePublishReferenceNames } from "../refs/reference-names";
import { EVENT_FRESH } from "../refs/reference-queries";
import { buildDispatchReference } from "../refs/routes";
import { wordsOf } from "../refs/tree-fragment";
import { IssueThreeThings } from "./IssueThreeThings";
import { type BriefCounts, inShortCounts, type TreeCheck } from "./in-short-counts";
import { useInShortReads } from "./in-short-reads";
import { useIssueNames } from "./one-line";
import { citedReferences } from "./row-references";
import { NO_TARGET_NAMING, targetNaming } from "./target-naming";

export interface InShort {
  readonly counts: BriefCounts | undefined;
  /** The issue the section is drawn for; undefined while the page holds no read of it, and then
   *  the section is not drawn. */
  readonly issue: IssueDetails | undefined;
  /** Every read the section is drawn from has answered, failed or is not asked: from here on, what
   *  it draws keeps its height. */
  readonly settled: boolean;
  readonly summary: DisplayTree | undefined;
}

const NO_REFERENCES: readonly string[] = [];

function answered(read: {
  readonly data: unknown;
  readonly failureCount: number;
  readonly fetchStatus: FetchStatus;
}): boolean {
  return read.data !== undefined || read.failureCount > 0 || read.fetchStatus !== "fetching";
}

/** "In short" for a page that draws the conversation tree: the spec's summary as the same reading
 *  the other page draws (the spec's first callout, read as a reference target), the names of what
 *  it cites, and the counts of the checks the Verification tab shows. `treeChecks` are the tree's
 *  checks, undefined while part of the tree is unread. */
export function useInShort(
  issueKey: string,
  treeChecks: readonly TreeCheck[] | undefined
): InShort {
  const issueRead = useQuery({ ...issueQuery(issueKey), enabled: false });
  const issue = issueRead.data;
  const reads = useInShortReads(issue, true);
  const { spec } = reads;
  const callout = reads.specBlocks.data?.find((block) => block.type === "callout");
  const reference =
    issue === undefined || spec === undefined || callout === undefined
      ? undefined
      : buildDispatchReference({
          block: { id: callout.id },
          key: issue.key,
          kind: "artifact",
          slug: spec.slug,
        });
  const summaryRead = useQuery({
    ...referenceTargetsQuery(reference === undefined ? NO_REFERENCES : [reference]),
    ...EVENT_FRESH,
  });
  const summary = summaryRead.data?.targets?.find((target) => target.ref === reference)?.text_tree;
  const words = summary === undefined ? "" : wordsOf(summary);
  const cited = useMemo(() => {
    const refs = new Set<string>();
    for (const cite of citedReferences(words)) addAskedReference(refs, cite);
    return [...refs].sort();
  }, [words]);
  const namesRead = useQuery({ ...referenceTargetsQuery(cited), ...EVENT_FRESH });
  const specBlocks = reads.specBlocks.data;
  const planBlocks = reads.planBlocks.data;
  const published = useMemo((): PublishedReferences | undefined => {
    if (issue === undefined || cited.length === 0) return undefined;
    const targets = namesRead.data?.targets;
    const documents =
      spec === undefined || specBlocks === undefined
        ? []
        : [{ artifactId: spec.id, blocks: specBlocks }];
    const naming =
      targets === undefined ? NO_TARGET_NAMING : targetNaming({ documents, issue, targets });
    return { ...naming, asked: new Set(cited) };
  }, [cited, issue, namesRead.data, spec, specBlocks]);
  usePublishReferenceNames(published);
  const results = reads.results.data;
  const counts = useMemo(
    () =>
      issue === undefined ? undefined : inShortCounts({ issue, planBlocks, results, treeChecks }),
    [issue, planBlocks, results, treeChecks]
  );
  const settled =
    answered(issueRead) &&
    [reads.specBlocks, reads.planBlocks, reads.results, summaryRead, namesRead].every(answered);
  return { counts, issue, settled, summary };
}

/** "In short" where the issue page draws it from `useInShort`: its two rows open the page's own
 *  Plan and Verification tabs, keeping the page's switch as the tab row does. */
export function InShortSection({
  inShort,
  issue,
}: {
  readonly inShort: InShort;
  readonly issue: IssueDetails;
}): ReactNode {
  const { search } = useLocation();
  const lineNames = useIssueNames(issue.key);
  return (
    <IssueThreeThings
      counts={inShort.counts}
      lineNames={lineNames}
      look="contents"
      summary={inShort.summary}
      to={(filter) => ({
        pathname: buildIssuePath({ key: issue.key, kind: filter }),
        search: keptConversationSwitch(search),
      })}
    />
  );
}
