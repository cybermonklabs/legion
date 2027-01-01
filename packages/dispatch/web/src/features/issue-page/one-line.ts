import { useMemo } from "react";

import { type AgentText, useAgentText } from "../refs/AgentName";
import { type KnownReferences, useKnownReferences } from "../refs/reference-names";
import { withoutDirectiveLines } from "./RowText";
import {
  knownIssueKeys,
  plainReferenceWords,
  rowReferenceNames,
  rowReferences,
} from "./row-references";

export interface ReferenceStandIns {
  readonly named: (line: string) => string;
  readonly standIn: (text: string) => string;
}

const STAND_IN = 0xe000;

const STAND_INS = 0xf8ff - STAND_IN + 1;

const PRIVATE_USE = /[\ue000-\uf8ff]/gu;

const TOKEN = /(([\ue000-\uf8ff])\2*)(…$)?/gu;

const NAME_END = /…$/u;

const NO_TOKEN = "\ufffd";

export interface LineNames
  extends Pick<KnownReferences, "ambiguous" | "cited" | "deleted" | "edited" | "lines" | "names"> {
  readonly author: AgentText["author"];
  readonly issue: string | undefined;
  readonly issues: readonly string[];
  readonly unread: ReadonlySet<string>;
}

export function referenceStandIns({
  ambiguous,
  author,
  cited,
  deleted,
  edited,
  issue,
  issues,
  lines,
  names: published,
  unread,
}: LineNames): ReferenceStandIns {
  const names: string[] = [];
  const owned = new Map<string, string>();
  const tokenOf = (name: string): string => {
    const token = String.fromCharCode(STAND_IN + names.length);
    names.push(name);
    return token;
  };
  const ownStandIns = (words: string): string =>
    words.replace(PRIVATE_USE, (character) => {
      let token = owned.get(character);
      if (token === undefined && names.length < STAND_INS) {
        token = tokenOf(character);
        owned.set(character, token);
      }
      return token ?? NO_TOKEN;
    });
  return {
    named: (line) =>
      names.length === 0
        ? line
        : line.replace(TOKEN, (whole: string, token: string, character: string, cut?: string) => {
            const name = names[character.charCodeAt(0) - STAND_IN];
            if (name === undefined) return whole;
            const drawn = name.repeat(Math.ceil(token.length / name.length));
            return cut === undefined || NAME_END.test(name) ? drawn : `${drawn}${cut}`;
          }),
    standIn: (text) => {
      const words = withoutDirectiveLines(text);
      const found = rowReferences(words, issues, ambiguous);
      const known = rowReferenceNames(
        found,
        { cited, deleted, lines },
        (reference) => published.get(reference),
        issue,
        author
      );
      let held = "";
      let at = 0;
      for (const one of found) {
        held += ownStandIns(words.slice(at, one.start));
        held += plainReferenceWords(one, { edited, names: known, unread }, issue)
          .split(" ")
          .map((word) =>
            names.length < STAND_INS ? tokenOf(word).repeat(word.length) : ownStandIns(word)
          )
          .join(" ");
        at = one.end;
      }
      return `${held}${ownStandIns(words.slice(at))}`;
    },
  };
}

function useNamedActorsAuthor(
  cited: LineNames["cited"],
  deleted: LineNames["deleted"]
): AgentText["author"] {
  const { author, cached, generation } = useAgentText(cited, deleted);
  const actors = useMemo(
    () =>
      JSON.stringify([
        ...[...cited.values()].map((post) =>
          post.author === undefined ? null : cached.author(post.author)
        ),
        ...[...deleted.values()].map(({ by }) => (by === null ? null : cached.author(by))),
      ]),
    [cached, cited, deleted]
  );
  // biome-ignore lint/correctness/useExhaustiveDependencies: `author` is kept while its generation, `cited`, `deleted` and `actors` stand: `actors` is everything `author` is read for here, and `generation` is the set `author` names in
  return useMemo(() => author, [actors, cited, deleted, generation]);
}

export function useIssueNames(issueKey: string | undefined): LineNames {
  const { ambiguous, asked, cited, deleted, edited, gone, lines, names, unnamed } =
    useKnownReferences();
  const author = useNamedActorsAuthor(cited, deleted);
  const issues = useMemo(() => knownIssueKeys(names), [names]);
  const unread = useMemo(
    () =>
      new Set(
        [...asked].filter(
          (reference) => !names.has(reference) && !gone.has(reference) && !unnamed.has(reference)
        )
      ),
    [asked, gone, names, unnamed]
  );
  return useMemo(
    () => ({
      ambiguous,
      author,
      cited,
      deleted,
      edited,
      issue: issueKey,
      issues,
      lines,
      names,
      unread,
    }),
    [ambiguous, author, cited, deleted, edited, issueKey, issues, lines, names, unread]
  );
}
