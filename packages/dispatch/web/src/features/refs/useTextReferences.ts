import { useQueries, useQueryClient } from "@tanstack/react-query";
import { useContext, useMemo } from "react";

import { dispatchOrigins } from "../../api/origins";
import type { TextExtent } from "./code-ranges";
import { keyMayNameIssue, useProjectKeys } from "./project-keys";
import type { ReferenceLinking } from "./RefLink";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { useHoldReadsTogether, useReadsTogether } from "./reference-reads-together";
import {
  answerStillOut,
  issueSummaryQuery,
  questionReferences,
  REFERENCE_READ,
  readTogetherOptions,
  referencesQuery,
  resolvedPrefixItems,
  useQuestionMap,
} from "./reference-target";
import {
  readTextCandidates,
  readTextReferences,
  type TextReading,
  type TextReferenceFacts,
  type TextSource,
} from "./text-references";

/** The one reading of what a caller handed over: a body's markdown, read as one text, whole or a
 *  piece as `extent` says, or the distinct candidates a document editor reported, each read as
 *  the whole mention it is and each a piece. */
function readText(
  text: string | readonly string[],
  facts: TextReferenceFacts,
  extent: TextExtent
): TextReading {
  return typeof text === "string"
    ? readTextReferences(text, facts, extent)
    : readTextCandidates(text, facts);
}

/** The empty question map, shared so a body that needs none keeps one identity across renders
 *  and the link pass it is a dependency of never re-runs for a fresh empty object. */
const NO_MAP: Readonly<Record<string, string>> = {};
const NO_ISSUES: readonly string[] = [];

/** Everything a rendered body needs to link what it cites, and the two readings it was found
 *  in: the one reader's pass over the body once every fact it waits on is in (`reading`), and
 *  its first pass, over the text alone (`written`). A caller that needs the references
 *  themselves - the cards under a body, the editor's decorations - reads them rather than
 *  parsing the same text again, and one that needs only the shape a text is written in reads
 *  `written`, which is the same pass whatever the queries answer. */
export interface TextReferences extends ReferenceLinking {
  readonly reading: TextReading;
  readonly written: TextReading;
}

/**
 * Everything a rendered body needs to link what it cites: the one reader says what the body's
 * source cites and what it would have to ask (`text-references.ts`), this starts exactly those
 * queries and no others, and the link pass over the painted text is held to the answer
 * (`linkifyDispatchRefs`).
 *
 * A bare issue key links only while its issue exists, which is its summary read answering: the
 * same read the link's own title comes from, so a key costs one request and a 404 for it is
 * final (`api/event-refresh.ts` re-asks it on `issue.created` alone): no body that mounts later
 * naming the same key asks it again, and neither does a later body asking a question map or a
 * prefix Dispatch answered does not exist (`REFERENCE_READ`). A `#id` resolves against the
 * question map of the document the text's own source belongs to: the server says which document
 * that is, in the read that answered the record (`TextSource.document`), or, for a text no read
 * named, in the source's own binding (`questionsQuery`), and every text bound to it draws from
 * that document's one read (`useQuestionMap`); a text naming no source, or one whose text belongs
 * to no document, links no `#id`. An id written as a prefix is resolved by the graph read of the
 * reference as written (`referencesQuery`), and the item is then read under the whole id the
 * answer carries, so nothing is ever cached under a prefix.
 *
 * `text` is a body's markdown, or the distinct candidates a document editor's own reader found,
 * which are read one by one rather than joined into a text (`readTextCandidates`). `extent` says
 * whether a body's markdown is a whole stored text, read past the byte order mark it may start
 * with (`TextExtent.wholeText`); the candidates are pieces whatever it says.
 *
 * A body that writes no key, no `#id` and no prefix - almost every body - starts no query at all
 * and is read once. A body drawn under a hold (`ReferenceReadsHeld`) asks none of its queries
 * until the hold ends: it links what the cache already answers, and the rest as the words stand.
 */
export function useTextReferences(
  text: string | readonly string[],
  source?: TextSource,
  { wholeText = false }: TextExtent = {},
  knownIssues: readonly string[] = NO_ISSUES
): TextReferences {
  const origins = dispatchOrigins();
  // The first reading: it resolves every `dispatch://` reference and dashboard address on its
  // own, and says which keys, question and prefixes the rest waits on. It is read again when the
  // origins whoami names change (`dispatchOrigins` keeps one list while they do not).
  const written = useMemo(
    () => readText(text, { origins }, { wholeText }),
    [origins, text, wholeText]
  );
  const { keys: writtenKeys, prefixes, questions } = written.needs;

  // A word shaped like an issue key whose prefix is no project the page holds is asked nothing
  // (`project-keys.ts`).
  const projects = useProjectKeys();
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

  // `combine` is held to its last answer by structural sharing, so these keep one identity
  // while the set of issues that exist is unchanged, however often the queries report. On a page
  // that gathers its reads (`ReadTogether`), these go with the page's others
  // (`readTogetherOptions`); a prefix's graph read below is a read of its own on every page.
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

  // Only a text that writes a `#id` asks for the map (`needs.questions`), and only one that
  // names the record its text is can: the route answers for a source, not for a page. The map
  // drawn is the one read of the document that source belongs to (`useQuestionMap`): the one its
  // read named, else the one the source's binding names. A `#id` typed after the text mounted is
  // such a read made late (`useReferenceQuery`).
  const { answer: questionMap, awaiting: mapAwaited } = useQuestionMap(source, questions);
  const askedQuestions = useMemo(() => questionReferences(questionMap) ?? NO_MAP, [questionMap]);

  const items = useQueries({
    queries: prefixes.map((reference) => ({
      ...referencesQuery(reference),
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
  // On a page that gathers its reads, the asks a `#id` names and the records behind the prefixes
  // are read once the map and the graph reads answer, so the page's reads wait for them: the
  // render they answer in links those references, and the reads it mounts join the page's last
  // request, which this held back (`useHoldReadsTogether`).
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
