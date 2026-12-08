import { spyOn } from "bun:test";
import type {
  ArtifactBriefRow,
  IssueBriefDetail,
  IssueCoverageWordsOmitted,
  Version,
} from "@legion/contracts";

import { api } from "../../api/client";
import type { IssueCoverage, IssueDetails } from "../../api/types";
import { addressPath } from "../../lib/page-address";
import type { Preset } from "./page-words";
import { type ViewReads, viewReads } from "./view-reads";

/**
 * The reads the issue's tree is built from, in every shape a view reads them in
 * (`view-reads.ts`), answered for a unit test and recorded: what the outline's, the view row's
 * and the stage's tests share, so a case can answer a view's reads and say which it sent.
 */

/** What each of the tree's reads answers, in the whole read's shape; a narrowed read answers the
 *  same, which the tree reads as it reads the whole one. */
export interface TreeReadAnswers {
  readonly asks?: unknown;
  readonly comments?: unknown;
  readonly coverage?: unknown;
  readonly decisions?: unknown;
  readonly messages?: unknown;
  readonly results?: unknown;
}

/** A whole issue fixture in the brief read's shape: documents keep their newest version without
 *  authors; images and files keep only identity, the newest version number and the version count.
 *  Handler-output tests independently hold this projection to the wire answer. */
export function briefIssue(details: IssueDetails): IssueBriefDetail {
  return {
    ...details,
    artifacts: (details.artifacts ?? []).map((artifact): ArtifactBriefRow => {
      const newest = (artifact.versions ?? []).reduce<Version | undefined>(
        (held, version) => (held === undefined || version.number > held.number ? version : held),
        undefined
      );
      if (artifact.kind === "image" || artifact.kind === "file") {
        return {
          id: artifact.id,
          slug: artifact.slug,
          name: artifact.name,
          kind: artifact.kind,
          primary: artifact.primary,
          version_count: artifact.versions?.length ?? 0,
          versions: newest === undefined ? [] : [{ number: newest.number }],
        };
      }
      if (artifact.kind !== "doc")
        throw new Error(`Unknown fixture artifact kind: ${artifact.kind}`);
      const { created_by: _creator, versions: _versions, ...document } = artifact;
      const versions: Omit<Version, "authors">[] = [];
      if (newest !== undefined) {
        const { authors: _authors, ...version } = newest;
        versions.push(version);
      }
      return {
        ...document,
        kind: "doc",
        version_count: artifact.versions?.length ?? 0,
        versions,
      };
    }),
  };
}

/** `coverage` as `coverage?words=none` answers it: each requirement
 *  without `text` and `text_tree`, marked `words_omitted`. */
export function coverageWithoutWords(coverage: IssueCoverage): IssueCoverageWordsOmitted {
  return {
    ...coverage,
    requirements: (coverage.requirements ?? []).map(
      ({ text: _text, text_tree: _tree, ...requirement }) => ({
        ...requirement,
        words_omitted: true as const,
      })
    ),
  };
}

/** The spies of every read of the tree, by what each reads, without the `restore` that
 *  `spyTreeReads` gives beside them. */
export type TreeReadSpies = Omit<ReturnType<typeof spyTreeReads>, "restore">;

/** Spies on every read the issue's tree is built from, each shape of it, each answering
 *  `answers` (an empty read where a case gives none); a case changes the answer of the read it
 *  holds out or fails. `restore` gives the client's own methods back. */
export function spyTreeReads(answers: TreeReadAnswers = {}) {
  const coverage = answers.coverage ?? {
    gaps: [],
    has_plan: false,
    issue: "",
    requirements: [],
    spec_artifact_id: "",
  };
  const results = answers.results ?? { checks: [], issue: "", verification_artifact_id: "" };
  const spies = {
    asks: spyOn(api, "listIssueAsks").mockResolvedValue((answers.asks ?? []) as never),
    asksWithoutWords: spyOn(api, "listIssueAsksWithoutWords").mockResolvedValue(
      (answers.asks ?? []) as never
    ),
    comments: spyOn(api, "listComments").mockResolvedValue((answers.comments ?? []) as never),
    coverage: spyOn(api, "getIssueCoverage").mockResolvedValue(coverage as never),
    coverageWithoutWords: spyOn(api, "getIssueCoverageWithoutWords").mockResolvedValue(
      coverage as never
    ),
    decisions: spyOn(api, "getIssueDecisionsOutline").mockResolvedValue(
      (answers.decisions ?? { entries: [] }) as never
    ),
    messages: spyOn(api, "listIssueMessages").mockResolvedValue((answers.messages ?? []) as never),
    narrowedResults: spyOn(api, "getNarrowedIssueResults").mockResolvedValue(results as never),
    results: spyOn(api, "getIssueResults").mockResolvedValue(results as never),
  };
  return {
    ...spies,
    restore: () => {
      for (const spy of Object.values(spies)) spy.mockRestore();
    },
  };
}

/** Each request `spies` were sent, as its route and the option it sends, one entry for each
 *  request, sorted: `asks`, `asks?words=none`, `comments`, `comments?artifact=<id>`, `coverage`,
 *  `coverage?words=none`, `results`, `results?results=<mode>[&check_words=none]`, `messages`
 *  and `messages?outline=true`. */
export function sentTreeReads(spies: TreeReadSpies): string[] {
  const calls = (spy: { readonly mock: { readonly calls: readonly (readonly unknown[])[] } }) =>
    spy.mock.calls;
  return [
    ...calls(spies.asks).map(() => "asks"),
    ...calls(spies.asksWithoutWords).map(() => "asks?words=none"),
    ...calls(spies.comments).map(([, artifact]) =>
      artifact === undefined ? "comments" : `comments?artifact=${String(artifact)}`
    ),
    ...calls(spies.coverage).map(() => "coverage"),
    ...calls(spies.coverageWithoutWords).map(() => "coverage?words=none"),
    ...calls(spies.results).map(() => "results"),
    ...calls(spies.narrowedResults).map(([, options]) => {
      const { check_words: words, results } = options as {
        readonly check_words?: string;
        readonly results?: string;
      };
      const query = new URLSearchParams({ results: results ?? "" });
      if (words !== undefined) query.set("check_words", words);
      return addressPath("results", query);
    }),
    ...calls(spies.messages).map(([, , query]) =>
      query === undefined ? "messages" : "messages?outline=true"
    ),
  ].sort();
}

/** The reads of `preset`'s own address of issue `key` (`viewReads`), with no document the
 *  decisions stand in named: what a case hands a part that observes its view's keys beside the
 *  tree - the box's writer (`OutlineWriterProvider`'s `view`), the Spec and Verification bodies. */
export function viewOf(key: string, preset: Preset): ViewReads {
  return viewReads(
    { changeDocuments: [], key },
    { filter: "", item: undefined, preset, target: undefined }
  );
}
