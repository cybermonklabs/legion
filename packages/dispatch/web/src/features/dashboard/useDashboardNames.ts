import { keepPreviousData, useQueries, useQuery } from "@tanstack/react-query";
import { useEffect, useMemo, useRef, useState } from "react";

import { referenceTargetsQuery } from "../../api/queries";
import type { DisplayTree, ReferenceTarget } from "../../api/types";
import { addAskedReference, citedReferences } from "../issue-page/row-references";
import type { PageIssue } from "../issue-page/slot-props";
import { chipNaming, NO_TARGET_NAMING, treeContext } from "../issue-page/target-naming";
import { type PublishedReferences, usePublishReferenceNames } from "../refs/reference-names";
import { EVENT_FRESH } from "../refs/reference-target";

/** What Dashboard names, and is asked to name, by its one batched read. */
export interface DashboardNameSources {
  /** Every stored text Dashboard draws: each reference it cites is named. */
  readonly texts: readonly string[];
  /** The references Dashboard draws as links by their names: a tile's entries, and the
   *  statements a decision shaped. */
  readonly references: readonly string[];
  /** Whether every read that adds a text or a reference has answered, so the batched read asks
   *  for them all at once rather than once for each read that lands. */
  readonly settled: boolean;
}

/** What the batched read answers for one reference beside its published name. */
export interface DashboardNames {
  /** The stored excerpt the read names `reference`'s target by, a typed block's directive left
   *  out (`treeContext`'s `excerptOf`), and `""` until the read answers for it. */
  readonly excerptOf: (reference: string) => string;
  /** The server's reading beside that excerpt, for a statement's first line. */
  readonly treeOf: (reference: string) => DisplayTree | undefined;
  /** What Dashboard publishes, which its own subtree reads in the render that draws it
   *  (`PublishedReferenceNames`), so a text drawn in the commit that publishes a reference waits
   *  on this read for it and reads it no other way. */
  readonly published: PublishedReferences;
}

const NO_REFERENCES: readonly string[] = [];

/**
 * Dashboard's names (dispatch://INFRA-5702/spec#b-r-chunk, choice 4): every reference its texts
 * cite and every reference it draws as a link, read in one batched `GET /api/v1/reference-targets`
 * and published into the provider the app mounts around the router
 * (`refs/reference-names.tsx`), each answered target named by its chip, as the page names it
 * (`targetNaming`), and each issue published with the status the read answered for it, which
 * its chip carries and a `RowText` draws as the mark before the issue's key. Every reference is
 * published as asked from the first render that holds it, so `RowText` and the plain-text
 * projection wait on this read rather than reading each reference themselves (R8). A spec named
 * whole is titled by its issue, which is asked for beside it, as the tree asks for it
 * (`useIssueTree.ts`).
 *
 * The read asks for the set held once every read that adds to it has answered (`settled`), and
 * keeps that set while the reads it waits on run again, so a text that lands later is one more
 * read and no read is asked for a set about to grow. The names in hand stand while a new set is
 * read.
 */
export function useDashboardNames(
  issue: PageIssue | undefined,
  { references, settled, texts }: DashboardNameSources
): DashboardNames {
  const cited = useMemo(() => {
    const refs = new Set<string>();
    // Each text is a whole stored text, read past the byte order mark it may start with.
    for (const text of texts) {
      for (const reference of citedReferences(text, { wholeText: true })) {
        addAskedReference(refs, reference);
      }
    }
    for (const reference of references) addAskedReference(refs, reference);
    return [...refs].sort();
  }, [references, texts]);
  // The set the read was last given while every read it waits on had answered, written during
  // render, so the read's key changes only with what the settled reads hold.
  const asked = useRef<readonly string[]>(NO_REFERENCES);
  if (settled) asked.current = cited;
  const targets = useQuery({
    ...referenceTargetsQuery(asked.current),
    ...EVENT_FRESH,
    placeholderData: keepPreviousData,
  }).data?.targets;
  return usePublishedNames(issue, cited, targets);
}

/**
 * The names of what an act of the reader drew: `drawn` is every
 * address the page draws that its first load did not name - the entries of a tile as it opens,
 * and its next twenty at the press under it (`ProgressTiles.tsx`). Each draw that brings
 * addresses no earlier one asked for reads them in a batch of its own, under that batch's key
 * (`referenceTargetsQuery`), so an act reads the names of its own rows and never those a read
 * before it holds; a batch read once is kept, so a list closed and opened again draws its names
 * from the cache and reads nothing. The names are published beside the page's own
 * (`useDashboardNames`), which every surface under the store draws them from
 * (`useKnownReferences`).
 */
export function useActNames(issue: PageIssue | undefined, drawn: readonly string[]): void {
  const [batches, setBatches] = useState<readonly (readonly string[])[]>([]);
  // In an effect, after the draw that brings them: a set written while this renders would tell
  // the components that read it to render again, which React refuses.
  useEffect(() => {
    setBatches((held) => {
      const asked = new Set(held.flat());
      const fresh = [...new Set(drawn)].filter((reference) => !asked.has(reference)).sort();
      return fresh.length === 0 ? held : [...held, fresh];
    });
  }, [drawn]);
  const targets = useQueries({
    combine: (answers) => answers.flatMap((answer) => answer.data?.targets ?? []),
    queries: batches.map((refs) => ({ ...referenceTargetsQuery(refs), ...EVENT_FRESH })),
  });
  const cited = useMemo(() => [...new Set(batches.flat())].sort(), [batches]);
  usePublishedNames(issue, cited, batches.length === 0 ? undefined : targets);
}

/** `targets`, the answers of the reads that named `cited`, as Dashboard publishes them, and
 *  every reference asked for published from the first render that holds it, answered or not. */
function usePublishedNames(
  issue: PageIssue | undefined,
  cited: readonly string[],
  targets: readonly ReferenceTarget[] | undefined
): DashboardNames {
  // Each answered target named by its chip, as the page names it (`targetNaming`), with the
  // status the read answered for each issue, from the one context the excerpts are read from too.
  const naming = useMemo(() => {
    if (issue === undefined || targets === undefined) return undefined;
    const context = treeContext({ issue, targets });
    return { context, names: chipNaming(targets.map((target) => context.chipOf(target.ref))) };
  }, [issue, targets]);
  const published = useMemo(
    (): PublishedReferences => ({ ...(naming?.names ?? NO_TARGET_NAMING), asked: new Set(cited) }),
    [cited, naming]
  );
  usePublishReferenceNames(published);
  return useMemo(
    () => ({
      excerptOf: (reference: string) => naming?.context.excerptOf(reference) ?? "",
      treeOf: (reference: string) => naming?.context.treeOf(reference),
      published,
    }),
    [naming, published]
  );
}
