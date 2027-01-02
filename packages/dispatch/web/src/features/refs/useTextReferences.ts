import { useQueries, useQueryClient } from "@tanstack/react-query";
import { useContext, useMemo } from "react";

import { dispatchOrigins } from "../../api/origins";
import type { TextExtent } from "./code-ranges";
import { keyMayNameIssue, useProjectKeys } from "./project-keys";
import type { ReferenceLinking } from "./RefLink";
import {
  answerStillOut,
  issueSummaryQuery,
  questionReferences,
  REFERENCE_READ,
  readTogetherOptions,
  referenceNodeQuery,
  resolvedPrefixItems,
  useQuestionMap,
} from "./reference-queries";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { useHoldReadsTogether, useReadsTogether } from "./reference-reads-together";
import {
  readTextCandidates,
  readTextReferences,
  type TextReading,
  type TextReferenceFacts,
  type TextSource,
} from "./text-references";

function readText(
  text: string | readonly string[],
  facts: TextReferenceFacts,
  extent: TextExtent
): TextReading {
  return typeof text === "string"
    ? readTextReferences(text, facts, extent)
    : readTextCandidates(text, facts);
}

const NO_MAP: Readonly<Record<string, string>> = {};
const NO_ISSUES: readonly string[] = [];

export interface TextReferences extends ReferenceLinking {
  readonly reading: TextReading;
  readonly written: TextReading;
}

export function useTextReferences(
  text: string | readonly string[],
  source?: TextSource,
  { fetchProjectKeys = false, wholeText = false }: TextExtent & { fetchProjectKeys?: boolean } = {},
  knownIssues: readonly string[] = NO_ISSUES
): TextReferences {
  const origins = dispatchOrigins();
  const written = useMemo(
    () => readText(text, { origins }, { wholeText }),
    [origins, text, wholeText]
  );
  const { keys: writtenKeys, prefixes, questions } = written.needs;

  const projects = useProjectKeys(fetchProjectKeys);
  const client = useQueryClient();
  const keys = useMemo(
    () =>
      writtenKeys.filter(
        (key) =>
          !knownIssues.includes(key) &&
          (keyMayNameIssue(key, projects) ||
            client.getQueryState(issueSummaryQuery(key).queryKey)?.status === "success")
      ),
    [client, knownIssues, projects, writtenKeys]
  );

  const subscribed = !useContext(ReferenceReadsHeld);
  const together = useReadsTogether();
  const issues = useQueries({
    queries: keys.map((key) =>
      readTogetherOptions(
        {
          ...issueSummaryQuery(key),
          ...REFERENCE_READ,
          enabled: keyMayNameIssue(key, projects),
          retry: false,
        },
        together
      )
    ),
    combine: (summaries): readonly string[] =>
      keys.filter((_, index) => summaries[index]?.isSuccess === true),
    subscribed,
  });

  const { answer: questionMap, awaiting: mapAwaited } = useQuestionMap(source, questions);
  const askedQuestions = useMemo(() => questionReferences(questionMap) ?? NO_MAP, [questionMap]);

  const items = useQueries({
    queries: prefixes.map((reference) => ({
      ...referenceNodeQuery(reference),
      ...REFERENCE_READ,
      retry: false,
    })),
    combine: (resolutions) => {
      const resolved: Record<string, string> = {};
      for (const answer of resolutions) {
        Object.assign(resolved, resolvedPrefixItems(answer.data));
      }
      return { awaiting: resolutions.some(answerStillOut), resolved };
    },
    subscribed,
  });
  useHoldReadsTogether(subscribed && (mapAwaited || items.awaiting));

  const facts = useMemo(
    () => ({
      issues: [...knownIssues, ...issues],
      items: items.resolved,
      origins,
      questions: askedQuestions,
    }),
    [askedQuestions, issues, items.resolved, knownIssues, origins]
  );
  const reading: TextReading = useMemo(
    () =>
      keys.length === 0 && knownIssues.length === 0 && prefixes.length === 0 && !questions
        ? written
        : readText(text, facts, { wholeText }),
    [facts, keys.length, knownIssues.length, prefixes.length, questions, text, wholeText, written]
  );
  return useMemo(() => {
    const cited = new Set<string>();
    for (const reference of reading.references) {
      if (reference.reference !== undefined) {
        cited.add(reference.reference);
      }
    }
    return { cited, facts, reading, written };
  }, [facts, reading, written]);
}
