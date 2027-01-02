import {
  type ReferenceReading,
  referenceReading,
  type WordsFormatting,
} from "@legion/contracts/dispatch-mentions";
import { useEffect, useState } from "react";

import {
  linkMarkOf,
  linkWordsAt,
  loadedEngine,
  type MarkdownEngine,
  warmMarkdownRenderer,
} from "./markdown-engine";
import { isPartyRoute, linkOf } from "./party-references";
import type { DispatchReferenceRoute } from "./routes";
import type { TextReference } from "./text-references";

export interface LoadedEngine {
  readonly engine: MarkdownEngine | undefined;
  readonly failed: boolean;
}

export function useLoadedEngine(): LoadedEngine {
  const [loaded, setLoaded] = useState<LoadedEngine>(() => ({
    engine: loadedEngine(),
    failed: false,
  }));
  useEffect(() => {
    if (loaded.engine !== undefined || loaded.failed) {
      return;
    }
    let live = true;
    warmMarkdownRenderer().then(
      () => {
        if (live) setLoaded({ engine: loadedEngine(), failed: false });
      },
      () => {
        if (live) setLoaded({ engine: undefined, failed: true });
      }
    );
    return () => {
      live = false;
    };
  }, [loaded]);
  return loaded;
}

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

export interface DraftReading {
  readonly picture: boolean;
  readonly reads: ReferenceReading;
  readonly words: string;
}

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
