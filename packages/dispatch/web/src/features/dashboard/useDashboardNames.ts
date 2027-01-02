import type { IssueDetails } from "@legion/contracts";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useCallback, useMemo, useRef } from "react";
import { referenceTargetsQuery } from "../../api/queries";
import { blockWords } from "../decision-card/block-words";
import { citedReferences } from "../issue-page/row-references";
import { NO_TARGET_NAMING, targetNaming } from "../issue-page/target-naming";
import { addAskedReference } from "../refs/asked-references";
import { type PublishedReferences, usePublishReferenceNames } from "../refs/reference-names";
import { EVENT_FRESH } from "../refs/reference-queries";

export interface DashboardNameSources {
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
  { references, settled, texts }: DashboardNameSources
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
  const naming = useMemo(
    () =>
      issue === undefined || targets === undefined
        ? NO_TARGET_NAMING
        : targetNaming({ issue, targets }),
    [issue, targets]
  );
  const published = useMemo(
    (): PublishedReferences => ({ ...naming, asked: new Set(cited) }),
    [cited, naming]
  );
  usePublishReferenceNames(published);
  const excerptOf = useCallback(
    (reference: string): string => {
      const target = targets?.find((one) => one.ref === reference);
      return target === undefined || target.gone ? "" : blockWords(target.name);
    },
    [targets]
  );
  return useMemo(() => ({ excerptOf, published }), [excerptOf, published]);
}
