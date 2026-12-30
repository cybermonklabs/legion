import { useEffect, useState } from "react";

import type { DraftParties, draftParties, partyMentionSpan } from "./draft-party-markdown";
import { partyReferenceCandidates } from "./party-references";

export interface DraftPartyReader {
  readonly draftParties: typeof draftParties;
  readonly partyMentionSpan: typeof partyMentionSpan;
}

export const NO_DRAFT_PARTIES: DraftParties = { named: false, targets: [] };

let readyReader: DraftPartyReader | undefined;
let loadingReader: Promise<DraftPartyReader> | undefined;

export function loadDraftParties(): Promise<DraftPartyReader> {
  loadingReader ??= import("./draft-party-markdown").then(
    (reader) => {
      readyReader = reader;
      return reader;
    },
    (error: unknown) => {
      loadingReader = undefined;
      throw error;
    }
  );
  return loadingReader;
}

export function loadedDraftPartyReader(): DraftPartyReader | undefined {
  return readyReader;
}

export function useDraftPartyReader(needed: boolean): DraftPartyReader | undefined {
  const [, setReady] = useState(false);
  const reader = readyReader;
  useEffect(() => {
    if (!needed || reader !== undefined) return;
    let mounted = true;
    void loadDraftParties().then(
      () => {
        if (mounted) setReady(true);
      },
      () => undefined
    );
    return () => {
      mounted = false;
    };
  }, [needed, reader]);
  return reader;
}

export function readDraftParties(
  body: string,
  reader: DraftPartyReader | undefined,
  candidates = partyReferenceCandidates(body)
): DraftParties | undefined {
  return candidates.length === 0 ? NO_DRAFT_PARTIES : reader?.draftParties(body, candidates);
}
