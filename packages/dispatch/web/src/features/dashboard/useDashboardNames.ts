import type { IssueDetails } from "@legion/contracts";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useMemo, useRef } from "react";
import type { IssueDecisions } from "../../api/node-list";
import { referenceTargetsQuery } from "../../api/queries";
import { citedReferences } from "../issue-page/row-references";
import { chipNaming, NO_TARGET_NAMING, treeContext } from "../issue-page/target-naming";
import { addAskedReference } from "../refs/asked-references";
import { type PublishedReferences, usePublishReferenceNames } from "../refs/reference-names";
import { EVENT_FRESH } from "../refs/reference-queries";

export interface DashboardNameSources {
  readonly decisions: IssueDecisions | undefined;
  readonly texts: readonly string[];
  readonly references: readonly string[];
  readonly settled: boolean;
}

export interface DashboardNames {
  readonly excerptOf: (reference: string) => string;
  readonly published: PublishedReferences;
}

const NO_REFERENCES: readonly string[] = [];

export function useDashboardNames(
  issue: IssueDetails | undefined,
  { decisions, references, settled, texts }: DashboardNameSources
): DashboardNames {
  const cited = useMemo(() => {
    const refs = new Set<string>();
    for (const text of texts) {
      for (const reference of citedReferences(text, { wholeText: true })) {
        addAskedReference(refs, reference);
      }
    }
    for (const reference of references) addAskedReference(refs, reference);
    return [...refs].sort();
  }, [references, texts]);
  const asked = useRef<readonly string[]>(NO_REFERENCES);
  if (settled) asked.current = cited;
  const targets = useQuery({
    ...referenceTargetsQuery(asked.current),
    ...EVENT_FRESH,
    placeholderData: keepPreviousData,
  }).data?.targets;
  const naming = useMemo(() => {
    if (issue === undefined || targets === undefined) return undefined;
    const context = treeContext({ decisions, issue, targets });
    return { context, names: chipNaming(targets.map((target) => context.chipOf(target.ref))) };
  }, [decisions, issue, targets]);
  const published = useMemo(
    (): PublishedReferences => ({ ...(naming?.names ?? NO_TARGET_NAMING), asked: new Set(cited) }),
    [cited, naming]
  );
  usePublishReferenceNames(published);
  return useMemo(
    () => ({
      excerptOf: (reference: string) => naming?.context.excerptOf(reference) ?? "",
      published,
    }),
    [naming, published]
  );
}
