import { type RefObject, useLayoutEffect, useMemo, useState } from "react";

import { remPixels } from "../../lib/rem-pixels";
import { type AgentText, useAgentText } from "../refs/AgentName";
import { type KnownReferences, useKnownReferences } from "../refs/reference-names";
import { drawnLine, firstLineOf } from "./first-line";
import { withoutDirectiveLines } from "./RowText";
import {
  knownIssueKeys,
  plainReferenceWords,
  rowReferenceNames,
  rowReferences,
} from "./row-references";

export interface OneLineBox {
  readonly family: string;
  readonly rem: number;
  readonly width: number;
  readonly widthOf: (text: string, size: number, weight?: number) => number;
}

export function useOneLineBox(tree: RefObject<HTMLElement | null>): OneLineBox | undefined {
  const [box, setBox] = useState<OneLineBox | undefined>(undefined);
  useLayoutEffect(() => {
    const element = tree.current;
    if (element === null) return;
    const context = document.createElement("canvas").getContext("2d");
    if (context === null) return;
    let width = element.getBoundingClientRect().width;
    const read = (faces: boolean) => {
      const family = window.getComputedStyle(element).fontFamily;
      const rem = remPixels();
      if (!(width > 0 && rem > 0)) return;
      setBox((held) => {
        if (!faces && held?.width === width && held.rem === rem && held.family === family) {
          return held;
        }
        let set = "";
        return {
          family,
          rem,
          width,
          widthOf: (text, size, weight) => {
            const font = `${weight === undefined ? "" : `${weight} `}${size * rem}px ${family}`;
            if (font !== set) {
              context.font = font;
              set = font;
            }
            return context.measureText(text).width;
          },
        };
      });
    };
    read(false);
    const fonts = "fonts" in document ? document.fonts : undefined;
    const loaded = () => read(true);
    fonts?.addEventListener("loadingdone", loaded);
    const observer =
      typeof ResizeObserver === "undefined"
        ? undefined
        : new ResizeObserver((entries) => {
            const entry = entries[entries.length - 1];
            if (entry === undefined) return;
            width = entry.contentRect.width;
            read(false);
          });
    observer?.observe(element);
    return () => {
      fonts?.removeEventListener("loadingdone", loaded);
      observer?.disconnect();
    };
  }, [tree]);
  return box;
}

export interface OneLineCut {
  readonly cut: boolean;
  readonly line: string;
  readonly sentence: boolean;
  readonly under: boolean;
  readonly wraps: boolean;
}

const ROUNDING = 1;

export function oneLineCut({
  after,
  before,
  room,
  text,
  widthOf,
}: {
  after: number;
  before: number;
  room: number;
  text: string;
  widthOf: (text: string) => number;
}): OneLineCut {
  const first = firstLineOf(text);
  if (first.line === "") return { ...first, under: false, wraps: false };
  const ends: number[] = [];
  for (let at = first.line.indexOf(" "); at > 0; at = first.line.indexOf(" ", at + 1)) {
    ends.push(at);
  }
  const fitting = (
    budget: number
  ): { cut: boolean; line: string; sentence: boolean } | undefined => {
    if (widthOf(drawnLine(first)) <= budget) return first;
    let found: number | undefined;
    let low = 0;
    let high = ends.length - 1;
    while (low <= high) {
      const middle = Math.floor((low + high) / 2);
      const end = ends[middle] ?? 0;
      if (
        widthOf(drawnLine({ cut: true, line: first.line.slice(0, end), sentence: false })) <= budget
      ) {
        found = end;
        low = middle + 1;
      } else {
        high = middle - 1;
      }
    }
    return found === undefined
      ? undefined
      : { cut: true, line: first.line.slice(0, found), sentence: false };
  };
  const beside = fitting(room - before - after - ROUNDING);
  if (beside !== undefined) return { ...beside, under: false, wraps: false };
  const under = fitting(room - after - ROUNDING);
  if (under !== undefined) return { ...under, under: true, wraps: false };
  const word = ends[0];
  return word === undefined
    ? { ...first, under: true, wraps: true }
    : { cut: true, line: first.line.slice(0, word), sentence: false, under: true, wraps: true };
}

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
  const [kept, setKept] = useState({ actors, author, cited, deleted, generation });
  if (
    kept.actors === actors &&
    kept.cited === cited &&
    kept.deleted === deleted &&
    kept.generation === generation
  ) {
    return kept.author;
  }
  setKept({ actors, author, cited, deleted, generation });
  return author;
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
