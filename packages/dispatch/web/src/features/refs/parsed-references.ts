import {
  type ReferenceReading,
  referenceReading,
  type WordsFormatting,
} from "@legion/contracts/dispatch-mentions";
import { useEffect, useState } from "react";

import { useLoadedMarkdownEngine } from "./engine-state";
import {
  linkMarkOf,
  linkWordsAt,
  type MarkdownEngine,
  warmMarkdownRenderer,
} from "./markdown-engine";
import { isPartyRoute, linkOf } from "./party-references";
import type { DispatchReferenceRoute } from "./routes";
import type { TextReference } from "./text-references";

/** The shared Markdown engine as a component reads it (`useLoadedEngine`). */
export interface LoadedEngine {
  /** The engine once it has loaded; undefined while it loads, and where its load failed. */
  readonly engine: MarkdownEngine | undefined;
  /** Whether the load failed. The page keeps a failed load (`markdown-engine.ts`'s
   *  `loadEngine`), so the engine never comes after it, and a component that waits for it to
   *  draw a text draws that text without it instead. */
  readonly failed: boolean;
}

/** Loads the parser only when the caller has text to parse. A server tree or an empty draft
 * needs no parser; a missing tree or a nonempty draft starts the shared load. */
export function useLoadedEngine(needed: boolean): LoadedEngine {
  const engine = useLoadedMarkdownEngine();
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    if (!needed || engine !== undefined || failed) return;
    let live = true;
    void warmMarkdownRenderer().catch(() => {
      if (live) setFailed(true);
    });
    return () => {
      live = false;
    };
  }, [engine, failed, needed]);
  return { engine, failed };
}

/**
 * The words of the inline link `written` - the link's own source, `[words](address)` - and how
 * they are formatted, as every reader of a parsed text reads them (`markdown-engine.ts`'s
 * `linkWordsAt`, by `@legion/contracts`'s `wordsFormatting`): the parser undoes each escape,
 * decodes each entity and pairs formatting as CommonMark pairs it, so a draft reads a link the
 * way the record written from it will. A link's syntax is local to its paragraph, so the link
 * alone parses as it does inside the whole text, but for words that run onto a line a container
 * prefixes (`> `), whose prefix the link alone keeps. Undefined where the parse holds no link.
 */
export function parsedLinkWords(
  engine: MarkdownEngine,
  written: string
): { words: string; formatting: WordsFormatting } | undefined {
  let read: { words: string; formatting: WordsFormatting } | undefined;
  engine.parse(written)?.descendants((node, _position, parent, index) => {
    if (read !== undefined) {
      return false;
    }
    const link = linkMarkOf(node);
    if (link !== undefined && parent !== null) {
      read = linkWordsAt(parent, index, link);
    }
    return read === undefined;
  });
  return read;
}

/** A reference of a text nothing has parsed yet - a draft - as the record written from it will
 *  read it: `words`, the words of the link whose address it is (`party-references.ts`'s
 *  `linkOf`) read through the parse (`parsedLinkWords`), or its address where it stands on its
 *  own; what they read as, by the one rule every reader takes (`@legion/contracts`'s
 *  `referenceReading`); and whether the link is a picture's syntax, which the record draws as the
 *  picture rather than as a link. */
export interface DraftReading {
  readonly picture: boolean;
  readonly reads: ReferenceReading;
  readonly words: string;
}

/** How `reference`, read out of `body` by the shared reader (`readTextReferences`), reads in the
 *  record written from `body` (`DraftReading`): what a draft's pill draws. */
export function draftReading(
  engine: MarkdownEngine,
  body: string,
  reference: Pick<TextReference, "end" | "start" | "text"> & {
    readonly route: DispatchReferenceRoute;
  }
): DraftReading {
  const link = linkOf(body, reference);
  const parsed = link === undefined ? undefined : parsedLinkWords(engine, link.markdown);
  return {
    picture: link?.picture === true,
    reads: referenceReading({
      address: reference.text,
      party: isPartyRoute(reference.route),
      words: parsed?.words,
      wordsFormatting: parsed?.formatting,
    }),
    words: parsed?.words ?? reference.text,
  };
}
